package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

var (
	ErrIdempotencyConflict = errors.New("幂等键冲突: 相同 Idempotency-Key 对应不同的分析参数")
	ErrRunNotFound         = store.ErrRunNotFound
	ErrTooManySubscribers  = errors.New("任务订阅通道数已达上限")
)

const (
	maxRetainedEventsCount  = 500                     // 内存中最多保留历史事件条数
	maxRetainedEventsBytes  = 2 * 1024 * 1024         // 内存中最多保留历史事件字节数 (2MB)
	maxSingleEventBytes     = 512 * 1024              // 单条事件驻留数据尺寸上限 (512KB)，超额将截断通知
	subscriberChanCapacity  = 64                      // 单个订阅者非阻塞缓冲通道容量
	maxRunSubscribersCount  = 32                      // 单个任务最大并发订阅者通道数
	defaultMaxRetainedBytes = int64(64 * 1024 * 1024) // 内存中终态任务总字节软预算 (64MiB)
)

type singleFileSubscriber struct {
	id      uint64
	ch      chan model.SingleFileSSEEvent
	closeCh chan struct{}
	dropped bool
	once    sync.Once
}

func (s *singleFileSubscriber) close() {
	s.once.Do(func() {
		close(s.closeCh)
	})
}

type retainedEventItem struct {
	event    model.SingleFileSSEEvent
	byteSize int64
}

type idempotencyEntry struct {
	runID           string
	dedupKey        string
	idemFingerprint string
	createdAt       time.Time
}

// singleFileActiveRun 活跃中的后台推演任务实体 (带事件广播与单调重放池)
type singleFileActiveRun struct {
	mgr                *SingleFileRunManager
	server             *Server
	run                *model.SingleFileAIRun
	mu                 sync.RWMutex
	saveMu             sync.Mutex // 串行化单任务持久化，杜绝乱序写覆盖
	cancelFunc         context.CancelFunc
	reservation        *AdmissionReservation // 任务持有的准入预留句柄
	lease              *AdmissionLease       // 真正执行期间持有的准入租约
	executionDone      chan struct{}         // 执行完成信号通道
	executionExited    atomic.Bool           // 执行协程已退出标记 (原子布尔，保证 completion prune 准确统计)
	isCancelPending    bool
	isShutdownPending  bool
	cancelReason       string
	subscribers        map[*singleFileSubscriber]struct{}
	nextSubID          uint64
	retainedEvents     []retainedEventItem
	minRetainedEventID int64
	maxEventID         int64
	retainedBytes      int64
	liveContent        strings.Builder
}

func (r *singleFileActiveRun) isTerminalLocked() bool {
	return r.run.Status.IsTerminal()
}

// Snapshot 获取并发安全的只读快照 (持有 RLock 保护并补全实时内容与游标)
func (r *singleFileActiveRun) Snapshot() *model.SingleFileAIRun {
	r.mu.RLock()
	defer r.mu.RUnlock()
	snap := r.run.Snapshot()
	snap.CurrentEventID = r.maxEventID
	snap.LiveContent = r.liveContent.String()
	return snap
}

func (r *singleFileActiveRun) persistSnapshot(snap *model.SingleFileAIRun) error {
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	if r.mgr == nil {
		return nil
	}
	return r.mgr.saveRun(snap)
}

func (r *singleFileActiveRun) transitionToTerminal(status model.SingleFileAIRunStatus, errMsg string, result *model.SingleFileAIAnalysisResult) bool {
	r.mu.Lock()
	if r.isTerminalLocked() {
		r.mu.Unlock()
		return false
	}

	now := time.Now()
	r.run.Status = status
	r.run.Stage = model.SingleFileStageDone
	r.run.CompletedAt = now
	r.run.UpdatedAt = now

	if errMsg != "" {
		r.run.Error = errMsg
		r.run.StatusMessage = errMsg
	}
	if result != nil {
		r.run.Result = result
		if len(result.Events) > 0 && len(r.run.Events) == 0 {
			r.run.Events = result.Events
		}
		if result.Stats.TotalLines > 0 && r.run.Stats == nil {
			r.run.Stats = &result.Stats
		}
		if len(result.CoverageWarnings) > 0 {
			r.run.CoverageWarnings = append(r.run.CoverageWarnings, result.CoverageWarnings...)
		}
	}

	// 保证中断/取消前生成的 liveContent 完整保存在 Result 中，绝不丢失已输出文本
	if r.run.Result == nil && r.liveContent.Len() > 0 {
		r.run.Result = &model.SingleFileAIAnalysisResult{
			Status:       string(status),
			FinalContent: r.liveContent.String(),
		}
		if r.run.Stats != nil {
			r.run.Result.Stats = *r.run.Stats
		}
		if len(r.run.Events) > 0 {
			r.run.Result.Events = r.run.Events
		}
	} else if r.run.Result != nil && r.run.Result.FinalContent == "" && r.liveContent.Len() > 0 {
		r.run.Result.FinalContent = r.liveContent.String()
	}

	if !r.run.StartedAt.IsZero() {
		r.run.TotalDurationMs = now.Sub(r.run.StartedAt).Milliseconds()
	}

	snap := r.run.Snapshot()
	r.mu.Unlock()

	// 保存持久化存储 (在 active.mu 锁外保存，使用 saveMu 串行化，不持有任何内存广域锁)
	if sErr := r.persistSnapshot(snap); sErr != nil {
		log.Printf("[SingleFileRun] 终态任务持久化失败 %s: %v", snap.RunID, sErr)
		r.mu.Lock()
		r.run.CoverageWarnings = append(r.run.CoverageWarnings, "持久化存储保存失败: "+sErr.Error())
		r.mu.Unlock()
	}

	// 记录单文件 AI 终态指标 (严格一次性观测，端到端耗时指标由 executionDone 统一记录)
	if r.server != nil {
		if sfm := r.server.getSingleFileMetrics(); sfm != nil {
			sfm.RecordRunTerminal(string(status))
		}
	}

	durMs := int64(0)
	if !snap.CreatedAt.IsZero() {
		durMs = time.Since(snap.CreatedAt).Milliseconds()
	}
	errClass := determineSafeErrorClass(snap.Status, snap.Error)
	log.Printf("[SingleFileRun] run_id=%s stage=%s status=%s duration_ms=%d error_class=%s",
		snap.RunID, snap.Stage, snap.Status, durMs, errClass)

	return true
}

func (r *singleFileActiveRun) publishEvent(eventType string, data interface{}) {
	r.mu.Lock()
	r.maxEventID++
	evID := r.maxEventID
	if r.minRetainedEventID == 0 {
		r.minRetainedEventID = evID
	}

	dataBytes, _ := json.Marshal(data)
	rawLen := int64(len(dataBytes))

	// 内存防膨胀策略: 对单条超大事件载荷下发显式 snapshot_reference 事件，引导客户端拉取权威快照
	pubEvent := eventType
	storeData := data
	if rawLen > maxSingleEventBytes {
		pubEvent = "snapshot_reference"
		storeData = map[string]interface{}{
			"type":           "snapshot_reference",
			"run_id":         r.run.RunID,
			"current_cursor": evID,
			"status":         string(r.run.Status),
			"original_event": eventType,
			"original_size":  rawLen,
			"message":        "事件载荷超过 512KB 单条限制，请通过 GET /api/reports/ai-single-file/runs/:id 获取权威快照完整结果",
		}
		dataBytes, _ = json.Marshal(storeData)
	}

	evSize := int64(len(dataBytes) + len(pubEvent) + 32)
	ev := model.SingleFileSSEEvent{
		ID:        evID,
		Event:     pubEvent,
		Data:      storeData,
		Timestamp: time.Now(),
	}

	r.retainedEvents = append(r.retainedEvents, retainedEventItem{
		event:    ev,
		byteSize: evSize,
	})
	r.retainedBytes += evSize

	// 有界滑动池淘汰 (按数量与精确字节双重约束)
	for len(r.retainedEvents) > maxRetainedEventsCount || r.retainedBytes > maxRetainedEventsBytes {
		if len(r.retainedEvents) == 0 {
			break
		}
		dropped := r.retainedEvents[0]
		r.retainedEvents = r.retainedEvents[1:]
		r.minRetainedEventID = dropped.event.ID + 1
		r.retainedBytes -= dropped.byteSize
		if r.retainedBytes < 0 {
			r.retainedBytes = 0
		}
	}

	// 实时广播给当前活跃订阅者 (与持久化保持一致的 snapshot_reference 约束)
	subEv := model.SingleFileSSEEvent{
		ID:        evID,
		Event:     pubEvent,
		Data:      storeData,
		Timestamp: ev.Timestamp,
	}
	for sub := range r.subscribers {
		select {
		case sub.ch <- subEv:
		default:
			// 慢订阅者淘汰: 关闭通道使客户端读取立即终止，不阻塞推演任务流水线
			sub.dropped = true
			close(sub.ch)
			sub.close()
			delete(r.subscribers, sub)
		}
	}
	r.mu.Unlock()
}

// Subscribe 订阅事件流 (支持从指定 Last-Event-ID 回放或 Reset 快照)
func (r *singleFileActiveRun) Subscribe(lastEventID int64) (<-chan model.SingleFileSSEEvent, []model.SingleFileSSEEvent, bool, *model.SingleFileAIRun, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	snap := r.run.Snapshot()
	snap.CurrentEventID = r.maxEventID
	snap.LiveContent = r.liveContent.String()

	// 如果任务已经终态结束，直接返回终态快照，不建立长连接通道
	if r.isTerminalLocked() {
		return nil, nil, false, snap, func() {}, nil
	}

	// 检查订阅者数量上限
	if len(r.subscribers) >= maxRunSubscribersCount {
		return nil, nil, false, snap, func() {}, ErrTooManySubscribers
	}

	var needReset bool
	var replays []model.SingleFileSSEEvent

	// 游标判定 (修复 off-by-one: 当 lastEventID == minRetainedEventID - 1 时可完全回放)
	if lastEventID > r.maxEventID || (lastEventID > 0 && r.minRetainedEventID > 0 && lastEventID < r.minRetainedEventID-1) {
		needReset = true
	} else if lastEventID > 0 {
		for _, item := range r.retainedEvents {
			if item.event.ID > lastEventID {
				replays = append(replays, item.event)
			}
		}
	}

	r.nextSubID++
	sub := &singleFileSubscriber{
		id:      r.nextSubID,
		ch:      make(chan model.SingleFileSSEEvent, subscriberChanCapacity),
		closeCh: make(chan struct{}),
	}
	r.subscribers[sub] = struct{}{}

	unsubscribe := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.subscribers[sub]; ok {
			delete(r.subscribers, sub)
			sub.close()
		}
	}

	return sub.ch, replays, needReset, snap, unsubscribe, nil
}

// Cancel 主动取消任务 (仅触发取消信号与设置 cancelled 终态，槽位由 execute 的 defer 释放)
func (r *singleFileActiveRun) Cancel(reason string) bool {
	r.mu.Lock()
	if r.isTerminalLocked() {
		r.mu.Unlock()
		return false
	}
	if reason == "" {
		reason = "用户已主动取消任务"
	}
	r.isCancelPending = true
	r.cancelReason = reason
	if r.cancelFunc != nil {
		r.cancelFunc()
	}
	r.mu.Unlock()

	if r.transitionToTerminal(model.SingleFileRunStatusCancelled, reason, nil) {
		r.publishEvent("stage.change", map[string]interface{}{
			"status": string(model.SingleFileRunStatusCancelled),
			"stage":  string(model.SingleFileStageDone),
			"error":  reason,
		})
		r.publishEvent("done", map[string]interface{}{
			"status": string(model.SingleFileRunStatusCancelled),
			"error":  reason,
		})
		return true
	}
	return false
}

// execute 后台协程执行核心推演流程
func (r *singleFileActiveRun) execute(runCtx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			if r.transitionToTerminal(model.SingleFileRunStatusFailed, fmt.Sprintf("内部异常 Panic: %v", rec), nil) {
				r.publishEvent("done", map[string]interface{}{
					"status": string(model.SingleFileRunStatusFailed),
					"error":  fmt.Sprintf("内部异常: %v", rec),
				})
			}
		}

		// 1. 严格在协程退出时释放已持有的执行租约
		r.mu.Lock()
		l := r.lease
		r.lease = nil
		r.mu.Unlock()
		if l != nil {
			l.Release()
		}

		// 2. 释放尚未转正的预留 (若有)
		if r.reservation != nil {
			r.reservation.Release()
		}

		// 3. 从活跃去重表中移除自己
		if r.mgr != nil {
			r.mgr.removeActiveDedup(r.run.DeduplicationKey, r.run.RunID)
		}

		// 4. 在释放资源后记录端到端耗时；完成信号与管理器清理在同一临界区发布。
		if r.server != nil {
			if sfm := r.server.getSingleFileMetrics(); sfm != nil {
				if snap := r.Snapshot(); snap != nil && !snap.CreatedAt.IsZero() {
					sfm.RecordStageDuration("total", time.Since(snap.CreatedAt).Seconds())
				}
			}
		}

		// 5. 在关闭 executionDone 并释放全部资源后，触发终态检查与完成淘汰 (此时本任务已被标记为非执行态，受 completion cap 约束)
		if r.mgr != nil {
			r.mgr.notifyRunCompleted(r)
		} else {
			close(r.executionDone)
		}
	}()

	// 阶段 1: Queue (等待并消费专属准入预留)
	r.publishEvent("stage.change", map[string]interface{}{
		"status": string(model.SingleFileRunStatusQueued),
		"stage":  string(model.SingleFileStageQueue),
		"msg":    "任务正在排队等待执行槽位...",
	})

	waitStart := time.Now()
	if r.reservation != nil && !r.reservation.createdAt.IsZero() {
		waitStart = r.reservation.createdAt
	}
	lease, aErr := r.reservation.Wait(runCtx)
	if r.server != nil {
		if sfm := r.server.getSingleFileMetrics(); sfm != nil {
			sfm.RecordStageDuration("queuewait", time.Since(waitStart).Seconds())
		}
	}
	if aErr != nil {
		r.mu.Lock()
		if r.isTerminalLocked() {
			r.mu.Unlock()
			return
		}
		status := model.SingleFileRunStatusFailed
		msg := fmt.Sprintf("任务准入排队失败: %v", aErr)
		if errors.Is(aErr, ErrQueueFull) || errors.Is(aErr, ErrQueueTimeout) {
			msg = fmt.Sprintf("排队已满或等待超时: %v", aErr)
		} else if errors.Is(aErr, context.Canceled) || runCtx.Err() != nil {
			status = model.SingleFileRunStatusCancelled
			msg = "任务在排队阶段已被取消"
			if r.isCancelPending && r.cancelReason != "" {
				msg = r.cancelReason
			}
		}
		r.mu.Unlock()

		if r.transitionToTerminal(status, msg, nil) {
			r.publishEvent("done", map[string]interface{}{
				"status": string(status),
				"error":  msg,
			})
		}
		return
	}

	// 关键生命周期保护: 获得租约后首先检查排队期间是否已被外部取消
	r.mu.Lock()
	if r.isTerminalLocked() {
		r.mu.Unlock()
		lease.Release()
		return
	}
	r.lease = lease
	r.run.Status = model.SingleFileRunStatusRunning
	r.run.Stage = model.SingleFileStageTransfer
	r.run.StartedAt = time.Now()
	r.run.UpdatedAt = r.run.StartedAt
	r.mu.Unlock()

	// 严格复核归档权限 (防止排队等待期间归档访问权限被管理员撤销或用户被禁用)
	var execUser *model.User
	if r.server.store != nil {
		execUser, _ = r.server.store.GetUserByUsername(r.run.Username)
	}
	if execUser == nil || !r.server.canUserAccessArchive(execUser, r.run.ArchiveID) {
		if r.transitionToTerminal(model.SingleFileRunStatusCancelled, "归档访问权限已被撤销", nil) {
			r.publishEvent("error", map[string]interface{}{
				"error": "归档访问权限已被撤销",
			})
			r.publishEvent("done", map[string]interface{}{
				"status": string(model.SingleFileRunStatusCancelled),
				"error":  "归档访问权限已被撤销",
			})
		}
		return
	}

	// 捕获推演身份执行前校验 (Captured Identity Enforcement)
	// 在准入后扫描与模型推演前，复测数据源与生效配置；若数据源/模型/规则被变更，安全拒绝并报 conflict
	if r.run.CapturedIdentity != "" {
		reVersion, reSize, probeErr := r.server.probeSourceIdentity(runCtx, r.run.ArchiveID, r.run.FilePath)
		if probeErr != nil {
			conflictErr := fmt.Sprintf("数据源在排队后不可用或被删除: %v", probeErr)
			if r.transitionToTerminal(model.SingleFileRunStatusFailed, conflictErr, nil) {
				r.publishEvent("error", map[string]interface{}{"error": conflictErr})
				r.publishEvent("done", map[string]interface{}{"status": string(model.SingleFileRunStatusFailed), "error": conflictErr})
			}
			return
		}
		reOpts := r.run.Options
		reOpts.FileVersion = reVersion
		reOpts.FileSize = reSize
		currentIdentity := r.server.aiSvc.BuildInferenceCacheIdentity(
			r.run.Username,
			r.run.ArchiveID,
			r.run.FilePath,
			reVersion,
			r.run.NormalizedLevels,
			reOpts,
		)
		if currentIdentity != r.run.CapturedIdentity {
			conflictErr := "推演环境或数据源在排队期间发生变更 (模型/配置/规则/日志已被修改)，已安全拒绝执行"
			if r.transitionToTerminal(model.SingleFileRunStatusFailed, conflictErr, nil) {
				r.publishEvent("error", map[string]interface{}{"error": conflictErr})
				r.publishEvent("done", map[string]interface{}{"status": string(model.SingleFileRunStatusFailed), "error": conflictErr})
			}
			return
		}
	}

	r.publishEvent("stage.change", map[string]interface{}{
		"status": string(model.SingleFileRunStatusRunning),
		"stage":  string(model.SingleFileStageTransfer),
		"msg":    "正在定位数据源与元数据...",
	})

	callbacks := SingleFileExecutionCallbacks{
		OnStart: func(info SingleFileStartInfo) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.run.Model = info.Model
			r.run.Provider = info.Provider
			r.mu.Unlock()
			r.publishEvent("start", info)
			return nil
		},
		OnStageChange: func(stage model.SingleFileAIRunStage, message string) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.run.Stage = stage
			r.run.StatusMessage = message
			r.run.UpdatedAt = time.Now()
			r.mu.Unlock()
			r.publishEvent("stage.change", map[string]interface{}{
				"status": string(model.SingleFileRunStatusRunning),
				"stage":  string(stage),
				"msg":    message,
			})
			return nil
		},
		OnStats: func(stats model.SingleFileAIScanStats) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.run.Stats = &stats
			r.run.UpdatedAt = time.Now()
			r.mu.Unlock()
			r.publishEvent("stats", map[string]interface{}{
				"stats": stats,
			})
			return nil
		},
		OnEvents: func(events []ai.SingleFileEvent) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.run.Events = events
			r.run.UpdatedAt = time.Now()
			r.mu.Unlock()
			r.publishEvent("events", map[string]interface{}{
				"events": events,
			})
			return nil
		},
		OnLLMStart: func(info ai.SingleFileLLMStartInfo) error {
			r.publishEvent("llm_start", map[string]interface{}{
				"is_external":   info.IsExternal,
				"provider":      info.Provider,
				"model":         info.Model,
				"base_url":      info.BaseURL,
				"system_prompt": info.SystemPrompt,
				"prompt":        info.Prompt,
				"start_time":    time.Now().Format("15:04:05.000"),
				"from_cache":    info.FromCache,
			})
			return nil
		},
		OnAgentThought: func(thought string, hop int) error {
			r.publishEvent("agent_thought", map[string]interface{}{
				"thought": thought,
				"hop":     hop,
			})
			return nil
		},
		OnAgentAction: func(action, input string, hop int) error {
			r.publishEvent("agent_action", map[string]interface{}{
				"action": action,
				"input":  input,
				"hop":    hop,
			})
			return nil
		},
		OnAgentObservation: func(observation string, hop int) error {
			r.publishEvent("agent_observation", map[string]interface{}{
				"observation": observation,
				"hop":         hop,
			})
			return nil
		},
		OnChunk: func(chunk string) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.liveContent.WriteString(chunk)
			r.mu.Unlock()
			r.publishEvent("chunk", map[string]interface{}{
				"chunk": chunk,
			})
			return nil
		},
		OnCoverageWarning: func(warning string) error {
			r.mu.Lock()
			if r.isTerminalLocked() {
				r.mu.Unlock()
				return context.Canceled
			}
			r.run.CoverageWarnings = append(r.run.CoverageWarnings, warning)
			r.mu.Unlock()
			r.publishEvent("coverage_warning", map[string]interface{}{
				"warning": warning,
			})
			return nil
		},
	}

	result, err := r.server.executeSingleFileAnalysisSeam(
		runCtx,
		r.run.Username,
		r.run.ArchiveID,
		r.run.FilePath,
		r.run.NormalizedLevels,
		r.run.Options,
		callbacks,
	)

	if result != nil && result.AIAnalysis != nil && r.server != nil && !result.FromCache {
		totTokens := result.AIAnalysis.PromptTokens + result.AIAnalysis.CompletionTokens
		if totTokens > 0 {
			kind := "actual"
			if result.AIAnalysis.UsageEstimated {
				kind = "estimated"
			}
			if sfm := r.server.getSingleFileMetrics(); sfm != nil {
				sfm.RecordTokens(kind, totTokens)
			}
		}
		if result.AIAnalysis.ContinuationCount > 0 {
			if sfm := r.server.getSingleFileMetrics(); sfm != nil {
				sfm.RecordContinuations(result.AIAnalysis.ContinuationCount)
			}
		}
	}

	// 若在推演期间已由于 Cancel 或 Shutdown 发生终态跃迁
	r.mu.Lock()
	isTerm := r.isTerminalLocked()
	isShutdown := r.isShutdownPending
	isCancel := r.isCancelPending
	cancelMsg := r.cancelReason
	r.mu.Unlock()

	if isTerm {
		// Cancel 已经终态化并发布了 done 事件
		// 严禁重复发布 done 事件！完整合并真实产物 (Usage, Traces, Evidences, Analysis, Stats, Content) 并落库持久化
		r.mu.Lock()
		if result != nil {
			if r.run.Result == nil {
				r.run.Result = result
			} else {
				if result.AIAnalysis != nil {
					r.run.Result.AIAnalysis = result.AIAnalysis
				}
				if result.SystemPrompt != "" {
					r.run.Result.SystemPrompt = result.SystemPrompt
				}
				if result.Prompt != "" {
					r.run.Result.Prompt = result.Prompt
				}
				if result.RawResponse != "" {
					r.run.Result.RawResponse = result.RawResponse
				}
				if len(result.AgentTraces) > 0 {
					r.run.Result.AgentTraces = result.AgentTraces
				}
				if len(result.PeerEvidences) > 0 {
					r.run.Result.PeerEvidences = result.PeerEvidences
				}
				if result.Stats.TotalLines > 0 {
					r.run.Result.Stats = result.Stats
				}
				if len(result.Events) > 0 && len(r.run.Result.Events) == 0 {
					r.run.Result.Events = result.Events
				}
				if len(result.CoverageWarnings) > 0 {
					r.run.CoverageWarnings = append(r.run.CoverageWarnings, result.CoverageWarnings...)
				}
			}
		}
		if r.run.Result != nil && r.liveContent.Len() > 0 && r.run.Result.FinalContent == "" {
			r.run.Result.FinalContent = r.liveContent.String()
		}
		snap := r.run.Snapshot()
		r.mu.Unlock()

		if pErr := r.persistSnapshot(snap); pErr != nil {
			log.Printf("[SingleFileRun] 持久化保存快照失败 %s: %v", snap.RunID, pErr)
			r.mu.Lock()
			r.run.CoverageWarnings = append(r.run.CoverageWarnings, "持久化保存失败: "+pErr.Error())
			r.mu.Unlock()
		}
		return
	}

	if err != nil {
		status := model.SingleFileRunStatusFailed
		errMsg := err.Error()
		if isShutdown {
			status = model.SingleFileRunStatusInterrupted
			errMsg = "服务停机关闭，任务已中断"
		} else if isCancel {
			status = model.SingleFileRunStatusCancelled
			errMsg = cancelMsg
			if errMsg == "" {
				errMsg = "用户已主动终止推演"
			}
		} else if errors.Is(err, context.DeadlineExceeded) || (runCtx.Err() == context.DeadlineExceeded) {
			status = model.SingleFileRunStatusFailed
			errMsg = "推演全生命周期超时"
		} else if errors.Is(err, context.Canceled) || runCtx.Err() != nil {
			status = model.SingleFileRunStatusCancelled
			errMsg = "推演任务已取消"
		}

		if r.transitionToTerminal(status, errMsg, result) {
			r.publishEvent("error", map[string]interface{}{
				"error": errMsg,
			})
			r.publishEvent("done", map[string]interface{}{
				"status": string(status),
				"error":  errMsg,
			})
		}
		return
	}

	status := model.SingleFileRunStatusCompleted
	if result != nil && result.Status == "partial" {
		status = model.SingleFileRunStatusPartial
	}

	if r.transitionToTerminal(status, "", result) {
		donePayload := map[string]interface{}{
			"type":   "done",
			"status": string(status),
			"result": result,
		}
		if result != nil {
			donePayload["is_external"] = result.IsExternal
			donePayload["system_prompt"] = result.SystemPrompt
			donePayload["prompt"] = result.Prompt
			donePayload["raw_response"] = result.RawResponse
			donePayload["final_content"] = result.FinalContent
			donePayload["events"] = result.Events
			donePayload["from_cache"] = result.FromCache
			donePayload["rule_outdated"] = result.RuleOutdated
			donePayload["rule_version"] = result.RuleVersion
			donePayload["citation_report"] = result.CitationReport
			donePayload["agent_traces"] = result.AgentTraces
			donePayload["peer_evidences"] = result.PeerEvidences
			donePayload["coverage_warnings"] = result.CoverageWarnings
			donePayload["analysis"] = result.AIAnalysis
		}
		r.publishEvent("done", donePayload)
	}
}

type SingleFileRunManager struct {
	server        *Server
	mu            sync.RWMutex
	activeRuns    map[string]*singleFileActiveRun
	activeDedup   map[string]string            // dedupKey -> runID
	idempotency   map[string]*idempotencyEntry // "username:idempotencyKey" -> entry
	nextRunID     uint64
	runStoreSaver func(run *model.SingleFileAIRun) error // 可选自定义持久化钩子 (用于故障注入回归测试)
}

func (m *SingleFileRunManager) saveRun(snap *model.SingleFileAIRun) error {
	saver := m.runStoreSaver
	if saver == nil && m.server != nil && m.server.store != nil {
		saver = m.server.store.SaveSingleFileRun
	}
	if saver != nil {
		return saver(snap)
	}
	return nil
}

func (m *SingleFileRunManager) notifyRunCompleted(run *singleFileActiveRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Waiters that observe executionDone and then read activeRuns cannot race
	// ahead of retention cleanup. Pruning also sees this run as non-executing.
	close(run.executionDone)
	m.pruneExpiredAndOverCapLocked()
}

// NewSingleFileRunManager 实例化管理器并从存储恢复 idempotency 索引与未完成中断任务
func NewSingleFileRunManager(srv *Server) *SingleFileRunManager {
	mgr := &SingleFileRunManager{
		server:      srv,
		activeRuns:  make(map[string]*singleFileActiveRun),
		activeDedup: make(map[string]string),
		idempotency: make(map[string]*idempotencyEntry),
	}
	if srv.store != nil {
		mgr.runStoreSaver = srv.store.SaveSingleFileRun
		limits := srv.getAdmissionController().Limits()
		var ttl time.Duration
		if limits.CompletedJobTTLSec > 0 {
			ttl = time.Duration(limits.CompletedJobTTLSec) * time.Second
		}
		srv.store.SetSingleFileRunLimits(store.SingleFileRunStoreLimits{
			MaxRetainedRuns: limits.MaxCompletedJobs,
			MaxTotalBytes:   defaultMaxRetainedBytes,
			TTL:             ttl,
		})
	}

	// 恢复持久化的 idempotency 映射
	if srv.store != nil {
		runs, err := srv.store.ListSingleFileRuns("", 1000)
		if err != nil {
			log.Printf("[SingleFileRun] 恢复历史任务列表失败: %v", err)
		} else {
			for _, r := range runs {
				if r.IdempotencyKey != "" && r.Username != "" {
					key := r.Username + ":" + r.IdempotencyKey
					mgr.idempotency[key] = &idempotencyEntry{
						runID:           r.RunID,
						dedupKey:        r.DeduplicationKey,
						idemFingerprint: r.IdemFingerprint,
						createdAt:       r.CreatedAt,
					}
				}
				// 若服务重启发现未完成历史任务，自动将其收敛为 interrupted 终态
				if !r.Status.IsTerminal() {
					r.Status = model.SingleFileRunStatusInterrupted
					r.Stage = model.SingleFileStageDone
					r.StatusMessage = "服务重启，前序未完成任务已中断"
					r.CompletedAt = time.Now()
					if sErr := srv.store.SaveSingleFileRun(r); sErr != nil {
						log.Printf("[SingleFileRun] 重启恢复任务持久化失败 %s: %v", r.RunID, sErr)
					}
				}
			}
		}
	}

	return mgr
}

// pruneExpiredAndOverCapLocked 清理内存中过期的任务及超额终态对象 (绝不清理 active 运行中任务)
func (m *SingleFileRunManager) pruneExpiredAndOverCapLocked() {
	now := time.Now()
	ttl := 24 * time.Hour
	maxRetained := 1000
	maxBytes := defaultMaxRetainedBytes
	if m.server != nil {
		limits := m.server.getAdmissionController().Limits()
		if limits.CompletedJobTTLSec > 0 {
			ttl = time.Duration(limits.CompletedJobTTLSec) * time.Second
		}
		if limits.MaxCompletedJobs > 0 {
			maxRetained = limits.MaxCompletedJobs
		}
	}

	// 1. 清理过期 idempotency 条目并限制总量
	for k, entry := range m.idempotency {
		if now.Sub(entry.createdAt) > ttl {
			delete(m.idempotency, k)
		}
	}
	if len(m.idempotency) > 2000 {
		var keys []string
		for k := range m.idempotency {
			keys = append(keys, k)
		}
		for i := 0; i < len(keys)-2000; i++ {
			delete(m.idempotency, keys[i])
		}
	}

	// 2. 统计并清理 activeRuns 中的终态过期条目 (按 CompletedAt TTL，绝不清理执行中任务)
	var terminalRunIDs []string
	terminalBytesMap := make(map[string]int64)
	var totalTerminalBytes int64 = 0

	for id, active := range m.activeRuns {
		active.mu.RLock()
		isTerm := active.isTerminalLocked()
		compAt := active.run.CompletedAt
		if compAt.IsZero() {
			compAt = active.run.CreatedAt
		}
		snap := active.run.Snapshot()
		retBytes := active.retainedBytes
		liveLen := int64(active.liveContent.Len())
		active.mu.RUnlock()

		// 严格生命周期保护: 只要执行协程未退出 (executionDone 未关闭且未标记 exited)，即使已标记 terminal 也绝不能被淘汰
		var isExecuting bool
		if active.executionExited.Load() {
			isExecuting = false
		} else {
			select {
			case <-active.executionDone:
				isExecuting = false
			default:
				isExecuting = true
			}
		}

		if isTerm && !isExecuting {
			snapBytes, _ := json.Marshal(snap)
			resBytes := int64(len(snapBytes)) + retBytes + liveLen
			if now.Sub(compAt) > ttl {
				delete(m.activeRuns, id)
			} else {
				terminalRunIDs = append(terminalRunIDs, id)
				terminalBytesMap[id] = resBytes
				totalTerminalBytes += resBytes
			}
		}
	}

	// 3. 若内存终态任务数量仍超过 maxRetained 或总字节超过 maxBytes，淘汰最老的终态任务
	if len(terminalRunIDs) > maxRetained || totalTerminalBytes > maxBytes {
		sort.Slice(terminalRunIDs, func(i, j int) bool {
			r1 := m.activeRuns[terminalRunIDs[i]]
			r2 := m.activeRuns[terminalRunIDs[j]]
			if r1 == nil || r2 == nil {
				return false
			}
			c1 := r1.run.CompletedAt
			if c1.IsZero() {
				c1 = r1.run.CreatedAt
			}
			c2 := r2.run.CompletedAt
			if c2.IsZero() {
				c2 = r2.run.CreatedAt
			}
			return c1.Before(c2)
		})

		retainedCount := len(terminalRunIDs)
		for _, id := range terminalRunIDs {
			if retainedCount <= maxRetained && totalTerminalBytes <= maxBytes {
				break
			}
			if _, ok := m.activeRuns[id]; ok {
				resBytes := terminalBytesMap[id]
				totalTerminalBytes -= resBytes
				retainedCount--
				delete(m.activeRuns, id)
			}
		}
	}
}

// CreateOrDedupRun 创建或复用单文件 AI 推演后台任务
func (m *SingleFileRunManager) CreateOrDedupRun(
	ctx context.Context,
	username string,
	req model.SingleFileAIRunRequest,
) (*model.SingleFileAIRun, bool, error) {
	if username == "" {
		return nil, false, errors.New("username cannot be empty")
	}
	if req.ArchiveID == "" {
		return nil, false, errors.New("缺少 archive_id 参数")
	}
	cleanRelPath := filepath.Clean(req.FilePath)
	for strings.HasPrefix(cleanRelPath, "/") || strings.HasPrefix(cleanRelPath, "\\") || strings.HasPrefix(cleanRelPath, "./") {
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "/")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "\\")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "./")
		cleanRelPath = filepath.Clean(cleanRelPath)
	}
	if cleanRelPath == "" || cleanRelPath == "." || strings.HasPrefix(cleanRelPath, "..") || filepath.IsAbs(cleanRelPath) {
		return nil, false, ErrInvalidFilePath
	}

	// 严格独立校验起始与结束时间格式与逻辑关系
	if req.StartTime != "" {
		if _, err := parseAnySingleFileTime(req.StartTime); err != nil {
			return nil, false, fmt.Errorf("起始时间格式非法: %w", err)
		}
	}
	if req.EndTime != "" {
		if _, err := parseAnySingleFileTime(req.EndTime); err != nil {
			return nil, false, fmt.Errorf("结束时间格式非法: %w", err)
		}
	}
	if req.StartTime != "" && req.EndTime != "" {
		st, _ := parseAnySingleFileTime(req.StartTime)
		et, _ := parseAnySingleFileTime(req.EndTime)
		if st.After(et) {
			return nil, false, errors.New("起始时间不能晚于结束时间")
		}
	}

	if req.TailLines < 0 {
		return nil, false, errors.New("tail_lines 不能为负数")
	}
	if req.MaxHops < 0 || req.MaxHops > 5 {
		return nil, false, errors.New("max_hops 必须在 0 到 5 之间")
	}

	// 严格校验日志级别
	targetLevels := req.Levels
	if len(targetLevels) == 0 {
		targetLevels = []string{"WARN", "WARNING", "ERROR", "CRITICAL", "FATAL"}
	}
	var normLevels []string
	seenLevel := make(map[string]struct{})
	for _, l := range targetLevels {
		tr := strings.ToUpper(strings.TrimSpace(l))
		if tr == "" {
			continue
		}
		if !isAllowedSingleFileLogLevel(tr) {
			return nil, false, fmt.Errorf("包含不支持的日志级别: %s", l)
		}
		if _, seen := seenLevel[tr]; !seen {
			seenLevel[tr] = struct{}{}
			normLevels = append(normLevels, tr)
		}
	}
	if len(normLevels) == 0 {
		normLevels = []string{"WARN", "WARNING", "ERROR", "CRITICAL", "FATAL"}
	}
	sort.Strings(normLevels)

	options := model.SingleFileAIScanOptions{
		ArchiveID:       req.ArchiveID,
		StartTime:       req.StartTime,
		EndTime:         req.EndTime,
		TailLines:       req.TailLines,
		BypassCache:     req.ForceRefresh,
		EnableAgentHops: req.EnableAgentHops,
		MaxHops:         req.MaxHops,
	}

	ctrl := m.server.getAdmissionController()

	// 提前计算并贯穿整个生命周期的 context deadline (包含排队、探测、DB及执行全流程)
	analysisTimeout := time.Duration(ctrl.Limits().TotalAnalysisTimeoutSec) * time.Second
	if analysisTimeout <= 0 {
		analysisTimeout = 600 * time.Second
	}
	jobCtx, cancelFunc := context.WithTimeout(m.server.ServerContext(), analysisTimeout)
	var runStarted bool
	defer func() {
		if !runStarted {
			cancelFunc()
		}
	}()

	// 计算稳定的请求幂等指纹 (由入参决定，不依赖可变的底层探测元数据)
	idemPayload := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%v|%d|%v|%s",
		req.ArchiveID, cleanRelPath, strings.Join(normLevels, ","),
		req.StartTime, req.EndTime, req.TailLines,
		req.EnableAgentHops, req.MaxHops, req.ForceRefresh,
		strings.TrimSpace(req.IdempotencyKey),
	)
	idemFingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(idemPayload)))

	// 1. 准入控制器排队容量原子预留 (在执行任何网络/文件/持久化操作前获取拥有权句柄)
	res, rErr := ctrl.Reserve(username)
	if rErr != nil {
		return nil, false, rErr
	}
	reserved := true
	defer func() {
		if reserved {
			res.Release()
		}
	}()

	// 2. 探测数据源真实版本与文件大小 (使用包含总超时的 jobCtx)
	fileVersion, fileSize, probeErr := m.server.probeSourceIdentity(jobCtx, req.ArchiveID, cleanRelPath)
	if probeErr != nil {
		if errors.Is(probeErr, ErrLogFileNotFound) {
			return nil, false, probeErr
		}
		// 其他探测错误视为源不可用，不中断旧版本兼容执行
	}

	if fileSize > ctrl.Limits().MaxInputBytes {
		return nil, false, fmt.Errorf("%w: 日志文件大小 (%d 字节) 超过最大限制 (%d 字节)", ErrInputTooLarge, fileSize, ctrl.Limits().MaxInputBytes)
	}

	options.FileVersion = fileVersion
	options.FileSize = fileSize

	cfg, _ := m.server.aiSvc.GetEffectiveConfig(username)
	ruleVer := m.server.aiSvc.GetEffectiveRuleVersion()

	var capturedIdentity string
	var dedupKey string
	if fileVersion != "" {
		capturedIdentity = m.server.aiSvc.BuildInferenceCacheIdentity(username, req.ArchiveID, cleanRelPath, fileVersion, normLevels, options)
		dedupKey = capturedIdentity
	} else {
		// 若源身份未知，生成唯一 activeDedup Key 避免错误去重，但保持 idemFingerprint 幂等复用
		seq := atomic.AddUint64(&m.nextRunID, 1)
		dedupKey = fmt.Sprintf("uniq_src_%d_%d", time.Now().UnixNano(), seq)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// 周期清理过期与超额终态对象
	m.pruneExpiredAndOverCapLocked()

	// 3. 幂等性冲突检测 (按 username + ":" + idempotencyKey 严格隔离)
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	var idemScopedKey string
	if idempotencyKey != "" {
		idemScopedKey = username + ":" + idempotencyKey
		if entry, exists := m.idempotency[idemScopedKey]; exists {
			if entry.idemFingerprint != idemFingerprint {
				return nil, false, ErrIdempotencyConflict
			}
			// 幂等命中: 归还预留并直接复用已有任务
			reserved = false
			res.Release()

			if active, ok := m.activeRuns[entry.runID]; ok {
				snap := active.Snapshot()
				snap.Reused = true
				return snap, true, nil
			}
			if m.server.store != nil {
				if saved, err := m.server.store.GetSingleFileRun(entry.runID); err == nil && saved != nil {
					saved.Reused = true
					return saved, true, nil
				}
			}
		}
	}

	// 4. 同用户活跃推演去重 (Active Job Deduplication，仅在源身份已知且未指定 ForceRefresh 时允许)
	if !req.ForceRefresh && fileVersion != "" {
		if activeRunID, exists := m.activeDedup[dedupKey]; exists {
			if active, ok := m.activeRuns[activeRunID]; ok {
				active.mu.RLock()
				isTerm := active.isTerminalLocked()
				active.mu.RUnlock()
				if !isTerm {
					reserved = false
					res.Release()

					if idemScopedKey != "" {
						m.idempotency[idemScopedKey] = &idempotencyEntry{
							runID:           activeRunID,
							dedupKey:        dedupKey,
							idemFingerprint: idemFingerprint,
							createdAt:       time.Now(),
						}
					}
					snap := active.Snapshot()
					snap.Reused = true
					return snap, true, nil
				}
			}
		}
	}

	// 5. 创建新 Run 实体并持久化
	seq := atomic.AddUint64(&m.nextRunID, 1)
	runID := fmt.Sprintf("sfr_%d_%d", time.Now().UnixNano(), seq)

	run := &model.SingleFileAIRun{
		RunID:            runID,
		Username:         username,
		ArchiveID:        req.ArchiveID,
		FilePath:         cleanRelPath,
		NormalizedLevels: normLevels,
		Options:          options,
		Status:           model.SingleFileRunStatusQueued,
		Stage:            model.SingleFileStageQueue,
		StatusMessage:    "任务已创建，排队等待执行槽位",
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
		IdempotencyKey:   idempotencyKey,
		IdemFingerprint:  idemFingerprint,
		CapturedIdentity: capturedIdentity,
		DeduplicationKey: dedupKey,
		Model:            cfg.Model,
		Provider:         cfg.Provider,
		RuleVersion:      ruleVer,
	}

	if err := m.saveRun(run); err != nil {
		return nil, false, fmt.Errorf("任务持久化初始化失败: %w", err)
	}

	active := &singleFileActiveRun{
		mgr:            m,
		server:         m.server,
		run:            run,
		cancelFunc:     cancelFunc,
		reservation:    res,
		executionDone:  make(chan struct{}),
		subscribers:    make(map[*singleFileSubscriber]struct{}),
		retainedEvents: make([]retainedEventItem, 0, 100),
	}

	// 拥有权交接给 active 任务
	reserved = false
	runStarted = true

	m.activeRuns[runID] = active
	if fileVersion != "" {
		m.activeDedup[dedupKey] = runID
	}
	if idemScopedKey != "" {
		m.idempotency[idemScopedKey] = &idempotencyEntry{
			runID:           runID,
			dedupKey:        dedupKey,
			idemFingerprint: idemFingerprint,
			createdAt:       time.Now(),
		}
	}

	createdSnap := run.Snapshot()

	model.SafeGo("SingleFileRun_"+runID, func() {
		active.execute(jobCtx)
	})

	return createdSnap, false, nil
}

func (m *SingleFileRunManager) removeActiveDedup(dedupKey string, runID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if currentID, ok := m.activeDedup[dedupKey]; ok && currentID == runID {
		delete(m.activeDedup, dedupKey)
	}
}

// GetRun 获取指定任务实体 (优先活跃内存，回退持久化存储，并受 CompletedAt TTL 约束)
func (m *SingleFileRunManager) GetRun(runID string) (*model.SingleFileAIRun, error) {
	m.mu.Lock()
	m.pruneExpiredAndOverCapLocked()
	if active, ok := m.activeRuns[runID]; ok {
		snap := active.Snapshot()
		m.mu.Unlock()
		return snap, nil
	}
	m.mu.Unlock()

	if m.server.store != nil {
		run, err := m.server.store.GetSingleFileRun(runID)
		if err != nil {
			return nil, err
		}
		ttl := 24 * time.Hour
		if m.server != nil {
			limits := m.server.getAdmissionController().Limits()
			if limits.CompletedJobTTLSec > 0 {
				ttl = time.Duration(limits.CompletedJobTTLSec) * time.Second
			}
		}
		expiryTime := run.CompletedAt
		if expiryTime.IsZero() {
			expiryTime = run.CreatedAt
		}
		if time.Since(expiryTime) > ttl {
			return nil, ErrRunNotFound
		}
		return run, nil
	}
	return nil, ErrRunNotFound
}

// ListRuns 查询指定用户的历史任务列表 (统一使用 CompletedAt 过滤已超期记录)
func (m *SingleFileRunManager) ListRuns(username string, limit int) ([]*model.SingleFileAIRun, error) {
	m.mu.Lock()
	m.pruneExpiredAndOverCapLocked()
	m.mu.Unlock()

	if m.server.store == nil {
		return nil, nil
	}

	runs, err := m.server.store.ListSingleFileRuns(username, limit)
	if err != nil {
		return nil, err
	}

	ttl := 24 * time.Hour
	if m.server != nil {
		limits := m.server.getAdmissionController().Limits()
		if limits.CompletedJobTTLSec > 0 {
			ttl = time.Duration(limits.CompletedJobTTLSec) * time.Second
		}
	}

	var valid []*model.SingleFileAIRun
	for _, r := range runs {
		expiryTime := r.CompletedAt
		if expiryTime.IsZero() {
			expiryTime = r.CreatedAt
		}
		if time.Since(expiryTime) <= ttl {
			valid = append(valid, r)
		}
	}
	return valid, nil
}

// GetActiveRun 获取指定活跃任务对象以供 SSE 订阅
func (m *SingleFileRunManager) GetActiveRun(runID string) *singleFileActiveRun {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeRuns[runID]
}

// CancelRun 取消指定推演任务
func (m *SingleFileRunManager) CancelRun(runID string, operator string, isAdmin bool) (*model.SingleFileAIRun, error) {
	m.mu.RLock()
	active, hasActive := m.activeRuns[runID]
	m.mu.RUnlock()

	if hasActive {
		active.mu.RLock()
		owner := active.run.Username
		active.mu.RUnlock()
		if !isAdmin && owner != operator {
			return nil, errors.New("无权取消他人任务")
		}
		active.Cancel("用户已主动终止推演")
		return active.Snapshot(), nil
	}

	// 若不在活跃内存中，检查持久化
	if m.server.store != nil {
		run, err := m.server.store.GetSingleFileRun(runID)
		if err != nil {
			return nil, err
		}
		if !isAdmin && run.Username != operator {
			return nil, errors.New("无权取消他人任务")
		}
		if !run.Status.IsTerminal() {
			run.Status = model.SingleFileRunStatusCancelled
			run.Stage = model.SingleFileStageDone
			run.Error = "用户已主动终止推演"
			run.CompletedAt = time.Now()
			if sErr := m.server.store.SaveSingleFileRun(run); sErr != nil {
				log.Printf("[SingleFileRun] 取消任务落盘失败 %s: %v", run.RunID, sErr)
				return nil, fmt.Errorf("取消任务持久化失败: %w", sErr)
			}
		}
		return run, nil
	}

	return nil, ErrRunNotFound
}

// Shutdown 服务优雅停机，取消所有活跃任务并有界等待协程退出
func (m *SingleFileRunManager) Shutdown() {
	m.mu.Lock()
	activeList := make([]*singleFileActiveRun, 0, len(m.activeRuns))
	for _, active := range m.activeRuns {
		activeList = append(activeList, active)
	}
	m.mu.Unlock()

	// 1. 发出停机中断信号 (设置 isShutdownPending，而不是普通用户取消)
	for _, active := range activeList {
		active.mu.Lock()
		active.isShutdownPending = true
		active.cancelReason = "服务停机关闭，任务已中断"
		if active.cancelFunc != nil {
			active.cancelFunc()
		}
		active.mu.Unlock()
	}

	// 2. 有界等待活跃任务退出 (等待 executionDone 通道，最多 3 秒)
	shutdownDeadline := time.Now().Add(3 * time.Second)
	for _, active := range activeList {
		remaining := time.Until(shutdownDeadline)
		if remaining <= 0 {
			log.Printf("[SingleFileRun] 停机等待超时，跳过等待剩余任务 %s", active.run.RunID)
			break
		}
		select {
		case <-active.executionDone:
			// 协程已正常优雅退出并释放租约
		case <-time.After(remaining):
			log.Printf("[SingleFileRun] 非协作 Worker 协程 %s 未在停机超时前退出", active.run.RunID)
			// 严格生命周期契约: 绝不强制释放 active.lease！执行协程依然在运行中持有该租约
		}
	}

	// 3. 对已退出的任务进行终态标记并持久化 (在 m.mu 锁外执行，绝不持锁做磁盘 I/O！)
	for _, active := range activeList {
		if active.transitionToTerminal(model.SingleFileRunStatusInterrupted, "服务停机关闭，任务已中断", nil) {
			active.publishEvent("stage.change", map[string]interface{}{
				"status": string(model.SingleFileRunStatusInterrupted),
				"stage":  string(model.SingleFileStageDone),
				"error":  "服务停机关闭，任务已中断",
			})
			active.publishEvent("done", map[string]interface{}{
				"status": string(model.SingleFileRunStatusInterrupted),
				"error":  "服务停机关闭，任务已中断",
			})
		}
	}

	// 4. 清空活跃映射表
	m.mu.Lock()
	m.activeRuns = make(map[string]*singleFileActiveRun)
	m.activeDedup = make(map[string]string)
	m.mu.Unlock()
}

func parseAnySingleFileTime(s string) (time.Time, error) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间格式: %s", s)
}

func sanitizeLogMessage(msg string) string {
	if msg == "" {
		return ""
	}
	cleaned := strings.ReplaceAll(msg, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = strings.Join(strings.Fields(cleaned), " ")

	if len(cleaned) > 256 {
		cleaned = cleaned[:256] + "..."
	}
	return cleaned
}

func determineSafeErrorClass(status model.SingleFileAIRunStatus, errMsg string) string {
	if status == model.SingleFileRunStatusCompleted {
		return "none"
	}
	if status == model.SingleFileRunStatusInterrupted {
		return "interrupted"
	}
	if status == model.SingleFileRunStatusCancelled {
		return "cancelled"
	}
	lower := strings.ToLower(errMsg)
	switch {
	case strings.Contains(lower, "429") || strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests"):
		return "rate_limit_429"
	case strings.Contains(lower, "503") || strings.Contains(lower, "unavailable") || strings.Contains(lower, "service unavailable"):
		return "service_unavailable_503"
	case strings.Contains(lower, "401") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "凭证"):
		return "auth_401"
	case strings.Contains(lower, "403") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "越权") || strings.Contains(lower, "权限"):
		return "forbidden_403"
	case strings.Contains(lower, "404") || strings.Contains(lower, "not found") || strings.Contains(lower, "不存在"):
		return "not_found_404"
	case strings.Contains(lower, "409") || strings.Contains(lower, "conflict") || strings.Contains(lower, "冲突"):
		return "conflict_409"
	case strings.Contains(lower, "413") || strings.Contains(lower, "too large") || strings.Contains(lower, "超出最大"):
		return "payload_too_large_413"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "超时"):
		return "timeout"
	case strings.Contains(lower, "queue") || strings.Contains(lower, "排队"):
		return "queue_rejection"
	case strings.Contains(lower, "context window") || strings.Contains(lower, "上下文预算"):
		return "context_window_exceeded"
	default:
		return "internal_error"
	}
}
