package ai

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
	"dist-log-analyzer/internal/store"
)

var (
	// ErrIdempotencyConflict 同一幂等键提交了不同请求内容
	ErrIdempotencyConflict = errors.New("idempotency conflict: key exists with different payload")
	// ErrSessionBusy 当前会话已有任务处于运行中
	ErrSessionBusy = errors.New("session is busy: a run is already executing")
)

// IdempotencyRecord 幂等记录实体
type IdempotencyRecord struct {
	RecordKey   string    `json:"record_key"`
	Fingerprint string    `json:"fingerprint"`
	RunID       string    `json:"run_id"`
	CreatedAt   time.Time `json:"created_at"`
}

// ActiveRun 运行中的任务实例
type ActiveRun struct {
	memoryTicket copilotSessionTicket
	sessionKey   string
	mu           sync.RWMutex
	RunID        string
	SessionID    string
	ArchiveID    string
	Username     string
	Status       model.CopilotRunStatus
	CancelFunc   context.CancelFunc
	CreatedAt    time.Time
	CompletedAt  time.Time
	Events       []model.CopilotSSEEvent
	subscribers  []chan model.CopilotSSEEvent
	closed       bool
	lastActionID string
}

// ActiveRunSnapshot 任务实例的并发安全只读快照
type ActiveRunSnapshot struct {
	RunID       string                 `json:"run_id"`
	SessionID   string                 `json:"session_id"`
	ArchiveID   string                 `json:"archive_id"`
	Username    string                 `json:"username"`
	Status      model.CopilotRunStatus `json:"status"`
	CreatedAt   time.Time              `json:"created_at"`
	CompletedAt time.Time              `json:"completed_at"`
	EventCount  int                    `json:"event_count"`
}

// Snapshot 获取当前任务的并发安全只读快照
func (r *ActiveRun) Snapshot() ActiveRunSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return ActiveRunSnapshot{
		RunID:       r.RunID,
		SessionID:   r.SessionID,
		ArchiveID:   r.ArchiveID,
		Username:    r.Username,
		Status:      r.Status,
		CreatedAt:   r.CreatedAt,
		CompletedAt: r.CompletedAt,
		EventCount:  len(r.Events),
	}
}

// GetStatus 并发安全获取当前状态
func (r *ActiveRun) GetStatus() model.CopilotRunStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.Status
}

// SetStatus 并发安全变更任务状态
func (r *ActiveRun) SetStatus(status model.CopilotRunStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Status = status
}

// TransitionToFinal 原子转换任务至终态，如果已处于终态则返回 false (不可逆状态机)
func (r *ActiveRun) TransitionToFinal(status model.CopilotRunStatus) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Status == model.RunStatusCompleted || r.Status == model.RunStatusFailed ||
		r.Status == model.RunStatusCancelled || r.Status == model.RunStatusInterrupted {
		return false
	}
	r.Status = status
	r.CompletedAt = time.Now()
	return true
}

// IsFinal 检查当前任务是否已进入不可逆终态
func (r *ActiveRun) IsFinal() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.Status == model.RunStatusCompleted || r.Status == model.RunStatusFailed ||
		r.Status == model.RunStatusCancelled || r.Status == model.RunStatusInterrupted
}

// Fail 原子转换任务至 failed 终态并广播标准 run.failed 事件
func (r *ActiveRun) Fail(errorCode, errorMessage string, recoverable bool) bool {
	if !r.TransitionToFinal(model.RunStatusFailed) {
		return false
	}
	r.Broadcast(model.CopilotSSEEvent{
		Event: "run.failed",
		Data: map[string]interface{}{
			"run_id":        r.RunID,
			"error_code":    errorCode,
			"error_message": errorMessage,
			"recoverable":   recoverable,
		},
	})
	return true
}

// Complete 原子转换任务至 completed 终态并广播标准 run.completed 事件
func (r *ActiveRun) Complete(meta map[string]interface{}) bool {
	if !r.TransitionToFinal(model.RunStatusCompleted) {
		return false
	}
	data := map[string]interface{}{
		"run_id": r.RunID,
	}
	for k, v := range meta {
		data[k] = v
	}
	r.Broadcast(model.CopilotSSEEvent{
		Event: "run.completed",
		Data:  data,
	})
	return true
}

func (r *ActiveRun) Broadcast(event model.CopilotSSEEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.Events = append(r.Events, event)
	for _, ch := range r.subscribers {
		select {
		case ch <- event:
		default:
			// 避免慢消费阻塞
		}
	}
}

func (r *ActiveRun) Subscribe() (<-chan model.CopilotSSEEvent, []model.CopilotSSEEvent, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	ch := make(chan model.CopilotSSEEvent, 64)
	r.subscribers = append(r.subscribers, ch)

	// 复制已有历史事件
	history := make([]model.CopilotSSEEvent, len(r.Events))
	copy(history, r.Events)

	unsubscribe := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i, sub := range r.subscribers {
			if sub == ch {
				r.subscribers = append(r.subscribers[:i], r.subscribers[i+1:]...)
				break
			}
		}
	}

	return ch, history, unsubscribe
}

// CopilotOrchestrator 服务端统一编排与控制层
type CopilotOrchestrator struct {
	mu             sync.RWMutex
	store          *store.Store
	aiSvc          *Service
	runs           map[string]*ActiveRun
	runSeq         uint64
	sessions       map[string]*model.CopilotClientContext // session_id -> context
	idempotencyMap map[string]*IdempotencyRecord          // recordKey -> record
	activeSessions map[string]string                      // session_id -> running runID
	registry       *ToolRegistry                          // 统一契约化工具注册表
	diffService    DiffService                            // 真实差分比对服务
	searchService  ArchiveSearchService
	catalogService ArchiveCatalogService
}

// NewCopilotOrchestrator 初始化编排器
func NewCopilotOrchestrator(s *store.Store, aiSvc *Service) *CopilotOrchestrator {
	if aiSvc != nil && aiSvc.archiveCopilot == nil {
		aiSvc.archiveCopilot = newScopedCopilotManager("archive", s)
	}
	return &CopilotOrchestrator{
		store:          s,
		aiSvc:          aiSvc,
		runs:           make(map[string]*ActiveRun),
		sessions:       make(map[string]*model.CopilotClientContext),
		idempotencyMap: make(map[string]*IdempotencyRecord),
		activeSessions: make(map[string]string),
		registry:       NewDefaultToolRegistry(),
	}
}

// SetDiffService 挂载外部真实差分分析服务
func (co *CopilotOrchestrator) SetDiffService(ds DiffService) {
	co.mu.Lock()
	defer co.mu.Unlock()
	co.diffService = ds
}

// GetDiffService 获取已挂载的真实差分分析服务
func (co *CopilotOrchestrator) GetDiffService() DiffService {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return co.diffService
}

func (co *CopilotOrchestrator) SetArchiveSearchService(service ArchiveSearchService) {
	co.mu.Lock()
	defer co.mu.Unlock()
	co.searchService = service
}

func (co *CopilotOrchestrator) getArchiveSearchService() ArchiveSearchService {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return co.searchService
}

func (co *CopilotOrchestrator) SetArchiveCatalogService(service ArchiveCatalogService) {
	co.mu.Lock()
	defer co.mu.Unlock()
	co.catalogService = service
}

func (co *CopilotOrchestrator) getArchiveCatalogService() ArchiveCatalogService {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return co.catalogService
}

func remoteCopilotArchive(archive *model.LogArchive) bool {
	return archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary"
}

// ComputeRequestFingerprint 计算规范化请求内容的 SHA-256 指纹
func ComputeRequestFingerprint(archiveID, sessionID, message string, ctx model.CopilotClientContext) string {
	raw, _ := json.Marshal(struct {
		ArchiveID string                     `json:"archive_id"`
		SessionID string                     `json:"session_id"`
		Message   string                     `json:"message"`
		Context   model.CopilotClientContext `json:"context"`
	}{
		ArchiveID: strings.TrimSpace(archiveID),
		SessionID: strings.TrimSpace(sessionID),
		Message:   strings.TrimSpace(message),
		Context:   ctx,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// RecoverInterruptedRuns 服务启动或重启时，将未完结的 Run 恢复为 interrupted 状态并清理忙碌会话
func (co *CopilotOrchestrator) RecoverInterruptedRuns() {
	co.mu.Lock()
	defer co.mu.Unlock()
	for _, run := range co.runs {
		st := run.GetStatus()
		if st == model.RunStatusCreated || st == model.RunStatusRunning {
			run.SetStatus(model.RunStatusInterrupted)
			run.mu.Lock()
			run.CompletedAt = time.Now()
			run.mu.Unlock()
			run.Broadcast(model.CopilotSSEEvent{
				Event: "run.failed",
				Data: map[string]interface{}{
					"run_id":        run.RunID,
					"error_code":    "server_interrupted",
					"error_message": "服务重启中断，任务已终止",
					"recoverable":   true,
				},
			})
		}
	}
	co.activeSessions = make(map[string]string)
}

func (co *CopilotOrchestrator) releaseSession(sessionID, runID string) {
	co.mu.Lock()
	defer co.mu.Unlock()
	if co.activeSessions[sessionID] == runID {
		delete(co.activeSessions, sessionID)
	}
}

// UpdateSessionContext 客户端更新页面当前驻留上下文 (非权威提示)
func (co *CopilotOrchestrator) UpdateSessionContext(sessionID string, ctx model.CopilotClientContext) {
	co.UpdateSessionContextForUser("", sessionID, ctx)
}

func (co *CopilotOrchestrator) UpdateSessionContextForUser(username, sessionID string, ctx model.CopilotClientContext) {
	sessionID = copilotContextScopeKey(username, sessionID)
	co.mu.Lock()
	defer co.mu.Unlock()
	co.sessions[sessionID] = &ctx
}

// GetSessionContext 获取会话上下文
func (co *CopilotOrchestrator) GetSessionContext(sessionID string) *model.CopilotClientContext {
	return co.GetSessionContextForUser("", sessionID)
}

func (co *CopilotOrchestrator) GetSessionContextForUser(username, sessionID string) *model.CopilotClientContext {
	sessionID = copilotContextScopeKey(username, sessionID)
	co.mu.RLock()
	defer co.mu.RUnlock()
	if c, ok := co.sessions[sessionID]; ok {
		copy := *c
		return &copy
	}
	return nil
}

// GetRun 获取运行任务
func (co *CopilotOrchestrator) GetRun(runID string) *ActiveRun {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return co.runs[runID]
}

// CancelRun 取消指定运行任务 (created 状态亦可取消)
func (co *CopilotOrchestrator) CancelRun(runID string) bool {
	run := co.GetRun(runID)
	if run == nil {
		return false
	}

	if !run.TransitionToFinal(model.RunStatusCancelled) {
		return false
	}

	co.releaseSession(run.internalSessionKey(), run.RunID)

	run.mu.RLock()
	cancel := run.CancelFunc
	run.mu.RUnlock()

	if cancel != nil {
		cancel()
	}

	run.Broadcast(model.CopilotSSEEvent{
		Event: "run.failed",
		Data: map[string]interface{}{
			"run_id":        runID,
			"error_code":    "cancelled_by_user",
			"error_message": "任务已被用户主动取消",
			"recoverable":   true,
		},
	})
	return true
}

// CreateAndStartRun 保持向后兼容的创建入口
func (co *CopilotOrchestrator) CreateAndStartRun(
	parentCtx context.Context,
	username string,
	req model.CopilotRunRequest,
) (*ActiveRun, error) {
	run, _, err := co.CreateAndStartRunWithOptions(parentCtx, username, req, "")
	return run, err
}

// CreateAndStartRunWithOptions 支持幂等控制与会话排他锁的排障任务创建入口
func (co *CopilotOrchestrator) CreateAndStartRunWithOptions(
	parentCtx context.Context,
	username string,
	req model.CopilotRunRequest,
	idempotencyKey string,
) (*ActiveRun, bool, error) {
	if strings.TrimSpace(req.ArchiveID) == "" {
		return nil, false, fmt.Errorf("archive_id 不能为空")
	}
	if strings.TrimSpace(req.Message) == "" {
		return nil, false, fmt.Errorf("提问内容不能为空")
	}

	// 1. 服务端权威核验：检查归档是否存在
	archive, err := co.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		return nil, false, fmt.Errorf("归档日志不存在或无法读取: %s", req.ArchiveID)
	}

	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess_%s_%s", username, req.ArchiveID)
	}
	req.SessionID = sessionID
	scopeKey := copilotRunScopeKey(username, req.ArchiveID, sessionID)

	fingerprint := ComputeRequestFingerprint(req.ArchiveID, sessionID, req.Message, req.ClientContext)

	co.mu.Lock()
	// 幂等优先判定：如果携带了幂等键
	if idempotencyKey != "" {
		recKey := username + ":" + idempotencyKey
		if rec, exists := co.idempotencyMap[recKey]; exists {
			if rec.Fingerprint == fingerprint {
				// 指纹一致，安全返回原 Run
				existingRun := co.runs[rec.RunID]
				co.mu.Unlock()
				if existingRun != nil {
					return existingRun, true, nil
				}
			} else {
				// 键相同但指纹不同，冲突
				co.mu.Unlock()
				return nil, false, ErrIdempotencyConflict
			}
		}
	}

	// 会话排他锁检查：同一个会话在同一时刻只允许一个运行中任务
	if activeRunID, busy := co.activeSessions[scopeKey]; busy && activeRunID != "" {
		if existingRun, ok := co.runs[activeRunID]; ok && existingRun != nil {
			st := existingRun.GetStatus()
			if st == model.RunStatusCreated || st == model.RunStatusRunning {
				co.mu.Unlock()
				return nil, false, ErrSessionBusy
			}
		}
	}

	runID := fmt.Sprintf("run_%d_%d", time.Now().Unix(), atomic.AddUint64(&co.runSeq, 1))
	client, cfg := co.aiSvc.getClientForUser(username)
	// Share the configured budget across exploration and final synthesis.
	runCtx, cancel := context.WithTimeout(parentCtx, time.Duration(client.getTimeoutSec())*time.Second)

	activeRun := &ActiveRun{
		RunID:       runID,
		SessionID:   sessionID,
		sessionKey:  scopeKey,
		ArchiveID:   req.ArchiveID,
		Username:    username,
		Status:      model.RunStatusCreated,
		CancelFunc:  cancel,
		CreatedAt:   time.Now(),
		Events:      make([]model.CopilotSSEEvent, 0, 16),
		subscribers: make([]chan model.CopilotSSEEvent, 0, 2),
	}

	if co.aiSvc.archiveCopilot != nil {
		activeRun.memoryTicket, _ = co.aiSvc.archiveCopilot.captureSession(username, req.ArchiveID, "")
	}
	co.runs[runID] = activeRun
	co.activeSessions[scopeKey] = runID
	if idempotencyKey != "" {
		co.idempotencyMap[username+":"+idempotencyKey] = &IdempotencyRecord{
			RecordKey:   username + ":" + idempotencyKey,
			Fingerprint: fingerprint,
			RunID:       runID,
			CreatedAt:   time.Now(),
		}
	}
	if req.ClientContext.ActiveTab != "" || req.ClientContext.ActiveFile != "" {
		co.sessions[copilotContextScopeKey(username, sessionID)] = &req.ClientContext
	}
	co.mu.Unlock()

	// 异步执行编排流水线
	go co.executeRunPipeline(runCtx, activeRun, archive, req, client, cfg)

	return activeRun, false, nil
}

// executeRunPipeline 执行完整的意图识别、只读探查与动作决策流水线
func (co *CopilotOrchestrator) executeRunPipeline(
	ctx context.Context,
	run *ActiveRun,
	archive *model.LogArchive,
	req model.CopilotRunRequest,
	client *Client,
	cfg model.AIConfig,
) {
	defer run.CancelFunc()
	defer co.releaseSession(run.internalSessionKey(), run.RunID)

	if run.GetStatus() == model.RunStatusCreated {
		run.SetStatus(model.RunStatusRunning)
	}

	run.Broadcast(model.CopilotSSEEvent{
		Event: "run.started",
		Data: map[string]interface{}{
			"run_id":     run.RunID,
			"session_id": run.SessionID,
			"archive_id": run.ArchiveID,
			"created_at": run.CreatedAt.Format(time.RFC3339),
		},
	})

	// 检查模型客户端配置
	if !cfg.IsConfigured() {
		if run != nil {
			run.Fail("ai_not_configured", "当前未配置大模型服务 (BaseURL)，请在 AI 设置中配置后重试", false)
		}
		return
	}

	// 2. 服务端权威构建：读取节点拓扑、诊断概要
	var nodeIndex *ArchiveNodeIndex
	if !remoteCopilotArchive(archive) && archive.ExtractPath != "" {
		nodeIndex, _ = BuildArchiveNodeIndex(archive.ExtractPath)
	}

	// 尝试预检只读证据（Tier 2：若用户提到了特定的守护进程如 osd.2 / mon.a 等）
	co.inspectReadOnlyEvidences(run, archive, nodeIndex, req.Message)

	// 3. 构建装配 System Prompt 与动作规范
	systemPrompt := co.buildSystemPrompt(archive, nodeIndex, req)

	// 4. 调用大模型并流式消费 (支持多步 ReAct 自主探查循环与平滑收敛)
	var report *model.DiagnosisReport
	if co.store != nil {
		report, _ = co.store.GetReport(archive.ID)
	}

	var currentUser *model.User
	if co.store != nil && run.Username != "" {
		currentUser, _ = co.store.GetUserByUsername(run.Username)
	}
	if currentUser == nil {
		if run != nil {
			run.Fail("user_identity_invalid", "无法验证当前用户身份上下文，执行已被安全拦截", false)
		}
		return
	}

	canAccessArchive := func(u *model.User, targetArchiveID string) bool {
		if u == nil {
			return false
		}
		if u.Role == "admin" {
			return true
		}
		if co.store == nil {
			return false
		}
		targetArc, err := co.store.GetArchive(targetArchiveID)
		if err != nil || targetArc == nil {
			return false
		}
		if targetArc.Username != "" && targetArc.Username != u.Username && (targetArc.UserID == "" || targetArc.UserID != u.ID) {
			return false
		}
		return true
	}

	if actor := InvestigationActor(ctx); actor != nil && (actor.IsAPIToken || actor.Role == model.RoleToken) {
		currentUser = actor
	}
	env := &ToolEnvironment{
		ArchiveID:        archive.ID,
		ExtractDir:       archive.ExtractPath,
		Store:            co.store,
		CurrentUser:      currentUser,
		Report:           report,
		DiffService:      co.GetDiffService(),
		SearchService:    co.getArchiveSearchService(),
		CatalogService:   co.getArchiveCatalogService(),
		CanAccessArchive: canAccessArchive,
	}

	if co.aiSvc != nil {
		ctx = co.aiSvc.investigationContext(ctx, run.Username, archive.ID, "")
	}
	if prompt := investigationPrompt(ctx); prompt != "" {
		systemPrompt = strings.Replace(systemPrompt, co.registry.GeneratePromptCatalog(), prompt, 1)
		systemPrompt += "\nArchive navigation extensions: list_archive_files {name}, list_archive_charts {filter}, read_diagnosis_report {}, analyze_business_workflow {}.\n"
	}
	maxExploreTurns := 3
	conversationLog := co.conversationWithMemory(run.Username, archive.ID, req.Message)
	var finalOutput string
	seq := 0

	invoker := func(ctx context.Context, system, prompt string) (string, error) {
		var turnResponse strings.Builder
		asm := AssemblyResult{
			SystemPrompt: systemPrompt,
		}

		err := client.StreamChat(ctx, prompt, asm, func(chunk string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			turnResponse.WriteString(chunk)
			seq++
			run.Broadcast(model.CopilotSSEEvent{
				Event: "message.delta",
				Data: map[string]interface{}{
					"seq":        seq,
					"delta_text": chunk,
				},
			})
			return nil
		})

		if err != nil {
			if ctx.Err() == context.Canceled {
				return "", ctx.Err()
			}
			if run != nil {
				run.Fail("model_invocation_failed", err.Error(), false)
			}
			return "", err
		}
		return turnResponse.String(), nil
	}

	toolExec := func(ctx context.Context, call react.ToolCall) react.ToolOutcome {
		run.Broadcast(model.CopilotSSEEvent{
			Event: "tool.status",
			Data: map[string]interface{}{
				"tool_name": call.Name,
				"status":    "running",
				"summary":   fmt.Sprintf("正在调用工具 [%s] 查证中...", call.Name),
			},
		})

		toolRes := &model.ToolResult{}
		sharedCtx := ctx
		switch strings.ToLower(call.Name) {
		case "list_archive_nodes", "listarchivenodes", "list_archive_charts", "list_archive_files", "read_diagnosis_report", "analyze_business_workflow":
			sharedCtx = context.WithValue(ctx, investigationKey{}, (*investigationSession)(nil))
		}
		if observation, handled := executeInvestigation(sharedCtx, call.Name, call.InputRaw); handled {
			toolRes = investigationResult(observation)
		} else {
			toolRes = co.registry.Execute(ctx, env, call.Name, call.InputRaw)
		}

		for _, ev := range toolRes.Evidence {
			run.Broadcast(model.CopilotSSEEvent{
				Event: "evidence.added",
				Data:  ev,
			})
		}

		run.Broadcast(model.CopilotSSEEvent{
			Event: "tool.status",
			Data: map[string]interface{}{
				"tool_name": call.Name,
				"status":    toolRes.Status,
				"summary":   fmt.Sprintf("工具 [%s] 执行完成 (%s)", call.Name, toolRes.Status),
			},
		})

		return react.ToolOutcome{
			Name:       call.Name,
			InputRaw:   call.InputRaw,
			Output:     []byte(toolRes.RawText),
			OutputText: toolRes.RawText,
			Status:     toolRes.Status,
		}
	}

	engine := react.NewEngine()
	runRes, err := engine.Run(ctx, react.RunRequest{
		SystemPrompt: systemPrompt,
		BasePrompt:   conversationLog,
		SliceLimit:   maxExploreTurns,
		Policy:       cfg.EffectiveCopilotReActPolicy(),
		Codec:        &orchestratorCodec{maxSteps: maxExploreTurns},
		ModelInvoker: invoker,
		ToolExecutor: toolExec,
	})

	if err != nil {
		if ctx.Err() == context.Canceled {
			return
		}
		if run != nil && !run.IsFinal() {
			run.Fail("react_execution_failed", err.Error(), false)
		}
		return
	}
	if runRes != nil && runRes.FinalStep != nil {
		finalOutput = runRes.FinalStep.Raw
	}

	// 5. 从大模型回复中提取并校验动作提议（Action Proposal）
	if remoteCopilotArchive(archive) && (strings.Contains(finalOutput, "target_files") || strings.Contains(finalOutput, "file_name")) {
		if service := co.getArchiveCatalogService(); service != nil {
			if files, err := service.ListArchiveFiles(ctx, currentUser, archive.ID); err == nil {
				nodeIndex = BuildArchiveNodeIndexFromFiles(files)
			}
		}
	}
	proposal := co.ExtractAndValidateAction(run.RunID, archive, nodeIndex, finalOutput, co.navigationMessage(run.Username, archive.ID, req.Message))
	if proposal != nil {
		run.Broadcast(model.CopilotSSEEvent{
			Event: "action.proposed",
			Data:  proposal,
		})
	}
	run.mu.Lock()
	if ctx.Err() != nil || run.Status != model.RunStatusRunning {
		run.mu.Unlock()
		return
	}
	if co.aiSvc.archiveCopilot != nil {
		memoryAnswer := finalOutput
		if proposal != nil {
			validated, _ := json.Marshal(proposal)
			memoryAnswer += "\n[服务端核验动作与候选目录] " + string(validated)
		}
		co.aiSvc.archiveCopilot.appendTurnIfCurrent(run.memoryTicket, run.Username, archive.ID, "", CopilotTurn{
			UserMessage: req.Message, AssistantAnswer: memoryAnswer,
		})
	}
	run.mu.Unlock()

	// 6. 标记任务完成
	if run != nil {
		run.Complete(map[string]interface{}{
			"duration_ms": time.Since(run.CreatedAt).Milliseconds(),
		})
	}
}

type orchestratorCodec struct {
	react.HybridReActCodec
	maxSteps int
}

func (c *orchestratorCodec) Decode(raw string) (*react.ParsedStep, error) {
	actionName, _ := extractReActAction(raw)
	if actionName == "" || strings.Contains(raw, "Final Answer:") {
		return &react.ParsedStep{
			IsFinal:   true,
			Raw:       raw,
			FinalText: raw,
		}, nil
	}
	return c.HybridReActCodec.Decode(raw)
}

func (c *orchestratorCodec) FormatBudgetLimitWarning() string {
	return "\n[System Directive: 自主探查预算已耗尽。请综合上述全部步骤获取的客观 [Observation] 证据，直接给出面向运维工程师的最终排障结论与操作建议，必须以 Final Answer: 开头，切勿再次调用工具。]"
}

// extractReActAction 从文本中解析 ReAct 格式的 Action 与 Action Input
func extractReActAction(text string) (string, string) {
	reAction := regexp.MustCompile(`(?i)(?:^|\n)Action:\s*([a-zA-Z0-9_-]+)`)
	mAction := reAction.FindStringSubmatch(text)
	if len(mAction) < 2 {
		return "", ""
	}
	actionName := strings.TrimSpace(mAction[1])

	reInput := regexp.MustCompile(`(?is)(?:^|\n)Action\s*Input:\s*(\{.*?\}|\[.*?\]|"[^"]*"|[^\n]+)`)
	mInput := reInput.FindStringSubmatch(text)
	actionInput := "{}"
	if len(mInput) >= 2 {
		actionInput = strings.TrimSpace(mInput[1])
	}
	return actionName, actionInput
}

// inspectReadOnlyEvidences 提取只读探查证据（例如锁定目标守护进程的关键错误行）
func (co *CopilotOrchestrator) inspectReadOnlyEvidences(
	run *ActiveRun,
	archive *model.LogArchive,
	index *ArchiveNodeIndex,
	userMsg string,
) {
	if remoteCopilotArchive(archive) || archive.ExtractPath == "" || index == nil {
		return
	}

	// 寻找消息中出现的守护进程标识，如 osd.0, mon.a, mds.a 等
	reTarget := regexp.MustCompile(`(?i)\b(osd\.\d+|mon\.[a-z0-9_-]+|mds\.[a-z0-9_-]+|mgr\.[a-z0-9_-]+)\b`)
	targets := reTarget.FindAllString(userMsg, 2)
	if len(targets) == 0 {
		return
	}

	target := targets[0]
	relPath, score := index.ResolveTargetToFile(target, "")
	if relPath == "" || score <= 0 {
		return
	}

	fullPath := filepath.Join(archive.ExtractPath, relPath)
	if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
		return
	}

	run.Broadcast(model.CopilotSSEEvent{
		Event: "tool.status",
		Data: map[string]interface{}{
			"tool_name": "resolve_and_sample",
			"status":    "running",
			"summary":   fmt.Sprintf("正在探查目标守护进程 %s 对应的日志文件 %s", target, relPath),
		},
	})

	// 采样读取最近 3 条错误行
	evidences := sampleRecentErrorLines(fullPath, relPath, 3)
	for _, ev := range evidences {
		run.Broadcast(model.CopilotSSEEvent{
			Event: "evidence.added",
			Data:  ev,
		})
	}
}

// sampleRecentErrorLines 仅只读读取目标文件的关键异常行
func sampleRecentErrorLines(fullPath, relPath string, limit int) []model.CopilotEvidenceItem {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	var results []model.CopilotEvidenceItem
	scanner := bufio.NewScanner(f)
	var lineNum int64 = 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "ERROR") || strings.Contains(upper, "FAILED") || strings.Contains(upper, "TIMEOUT") {
			results = append(results, model.CopilotEvidenceItem{
				EvidenceID: fmt.Sprintf("ev_%s_L%d", filepath.Base(relPath), lineNum),
				FilePath:   relPath,
				LineStart:  lineNum,
				LineEnd:    lineNum,
				RawText:    []string{line},
				IsSample:   true,
				Confidence: "verified_fact",
			})
			if len(results) >= limit {
				break
			}
		}
	}
	return results
}

// buildSystemPrompt 构建系统提示词与确定性上下文
func (co *CopilotOrchestrator) buildSystemPrompt(
	archive *model.LogArchive,
	index *ArchiveNodeIndex,
	req model.CopilotRunRequest,
) string {
	var sb strings.Builder
	sb.WriteString("你是一位分布式存储领域的专家级 AI 排障与分析副驾驶 (AI Copilot)。\n")
	sb.WriteString("你正在辅助一线运维工程师分析特定的分布式日志归档包。\n\n")

	sb.WriteString("【当前排障日志包上下文 (权威事实)】\n")
	sb.WriteString(fmt.Sprintf("- 日志包ID: %s\n", archive.ID))
	sb.WriteString(fmt.Sprintf("- 文件名: %s\n", archive.Filename))
	sb.WriteString(fmt.Sprintf("- 存储分类/格式: %s / .%s\n", archive.Category, archive.Format))
	sb.WriteString(fmt.Sprintf("- 文件总数: %d\n", archive.FileCount))
	sb.WriteString(fmt.Sprintf("- 日志总行数: %d\n", archive.TotalLines))
	sb.WriteString(fmt.Sprintf("- 采集/上传时间: %s\n", archive.UploadTime.Format(time.RFC3339)))

	if req.ClientContext.ActiveFile != "" {
		sb.WriteString(fmt.Sprintf("- 客户端当前聚焦文件: %s\n", req.ClientContext.ActiveFile))
	}
	if req.ClientContext.ActiveTab != "" {
		sb.WriteString(fmt.Sprintf("- 客户端当前所在视图: %s\n", req.ClientContext.ActiveTab))
	}

	sb.WriteString("\n")
	sb.WriteString(co.registry.GeneratePromptCatalog())
	sb.WriteString(copilotNavigationPrompt())
	sb.WriteString("\n")

	sb.WriteString("【页面动作卡片支持协议规范】\n")
	sb.WriteString("除自主调用工具外，若用户希望打开前端交互页面（如检索视图、单文件分析弹窗、图表、差分比对），请在回复末尾追加结构化动作提议块：\n")
	sb.WriteString("```action_proposal\n")
	sb.WriteString("{\n")
	sb.WriteString("  \"type\": \"open_search\",\n")
	sb.WriteString("  \"title\": \"简短动作标题\",\n")
	sb.WriteString("  \"summary\": \"操作目的说明\",\n")
	sb.WriteString("  \"params\": {\n")
	sb.WriteString("    \"target_files\": [\"相对文件路径\"],\n")
	sb.WriteString("    \"query\": { \"operator\": \"any\", \"terms\": [\"关键词1\", \"关键词2\"], \"mode\": \"literal\" },\n")
	sb.WriteString("    \"time_range\": { \"start\": \"2026-10-16T10:30:00+08:00\", \"end\": \"2026-10-16T11:00:00+08:00\" },\n")
	sb.WriteString("    \"baseline_archive_id\": \"若用户要求对比则填\",\n")
	sb.WriteString("    \"mode\": \"cross_package\"\n")
	sb.WriteString("  }\n")
	sb.WriteString("}\n")
	sb.WriteString("```\n\n")
	sb.WriteString("以上为格式示例，只传与动作相关的参数。type 使用功能目录中的准确名称。可选参数：file_name（文件名/路径片段）、chart_filter（perf/iostat 等）、rule_id（图表规则）、jump_to_line（行号）。\n")

	sb.WriteString("【输出规范与原则】\n")
	sb.WriteString("1. 严谨客观：区分“已验证事实”（有日志支撑）与“待验证假设”（可能根因）；禁止捏造不存在的文件路径或虚构行数；\n")
	sb.WriteString("2. 针对用户问题直接给出分析指导与操作提议；\n\n")
	sb.WriteString("3. 查看图表时优先调用 list_archive_charts 获取真实可用图表，随后生成 open_charts 动作；图表文件不应通过日志频次或本地目录探测工具验证。\n")

	sb.WriteString(fmt.Sprintf("用户输入: %s\n", req.Message))
	return sb.String()
}

// ExtractAndValidateAction 提取并进行服务端的严格 Schema、白名单与存在性核验
func (co *CopilotOrchestrator) ExtractAndValidateAction(
	runID string,
	archive *model.LogArchive,
	index *ArchiveNodeIndex,
	rawOutput string,
	userMsg string,
) *model.CopilotActionProposal {
	re := regexp.MustCompile("(?s)```(?:action_proposal|action_directive)?\\s*(\\{.+?\\})\\s*```")
	matches := re.FindStringSubmatch(rawOutput)
	if len(matches) < 2 {
		return nil
	}

	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(matches[1]), &raw); err != nil {
		return nil
	}

	actionType, _ := raw["type"].(string)
	title, _ := raw["title"].(string)
	summary, _ := raw["summary"].(string)

	// 白名单校验
	if _, allowed := copilotPages[actionType]; !allowed {
		return nil
	}

	proposal := &model.CopilotActionProposal{
		SchemaVersion: "1.0",
		ActionID:      fmt.Sprintf("act_%d", time.Now().UnixNano()),
		RunID:         runID,
		Type:          actionType,
		Title:         title,
		Summary:       summary,
		Params: model.CopilotActionParams{
			ArchiveID: archive.ID,
		},
	}

	// 解析 params 载荷
	if pMap, ok := raw["params"].(map[string]interface{}); ok {
		if name, ok := pMap["file_name"].(string); ok {
			proposal.Params.FileName = strings.TrimSpace(name)
		}
		if ruleID, ok := pMap["rule_id"].(string); ok {
			proposal.Params.RuleID = strings.TrimSpace(ruleID)
		}
		if tFiles, ok := pMap["target_files"].([]interface{}); ok {
			for _, tf := range tFiles {
				if s, ok := tf.(string); ok && strings.TrimSpace(s) != "" {
					proposal.Params.TargetFiles = append(proposal.Params.TargetFiles, strings.TrimSpace(s))
				}
			}
		}
		if qMap, ok := pMap["query"].(map[string]interface{}); ok {
			q := &model.CopilotActionQuery{
				Operator: "any",
				Mode:     "literal",
			}
			if op, ok := qMap["operator"].(string); ok {
				q.Operator = op
			}
			if m, ok := qMap["mode"].(string); ok {
				q.Mode = m
			}
			if kw, ok := qMap["keyword"].(string); ok {
				q.Keyword = strings.TrimSpace(kw)
			}
			if lvl, ok := qMap["level"].(string); ok {
				q.Level = strings.ToUpper(strings.TrimSpace(lvl))
			}
			if cs, ok := qMap["case_sensitive"].(bool); ok {
				q.CaseSensitive = cs
			}
			if st, ok := qMap["start_time"].(string); ok {
				q.StartTime = strings.TrimSpace(st)
			}
			if et, ok := qMap["end_time"].(string); ok {
				q.EndTime = strings.TrimSpace(et)
			}
			if terms, ok := qMap["terms"].([]interface{}); ok {
				for _, t := range terms {
					if ts, ok := t.(string); ok {
						q.Terms = append(q.Terms, ts)
					}
				}
			}
			proposal.Params.Query = q
		}
		if lvl, ok := pMap["level"].(string); ok {
			proposal.Params.Level = strings.ToUpper(strings.TrimSpace(lvl))
		}
		if st, ok := pMap["start_time"].(string); ok {
			proposal.Params.StartTime = strings.TrimSpace(st)
		}
		if et, ok := pMap["end_time"].(string); ok {
			proposal.Params.EndTime = strings.TrimSpace(et)
		}
		if cs, ok := pMap["case_sensitive"].(bool); ok {
			proposal.Params.CaseSensitive = &cs
		}
		if baseID, ok := pMap["baseline_archive_id"].(string); ok {
			proposal.Params.BaselineArchiveID = strings.TrimSpace(baseID)
		}
		if mode, ok := pMap["mode"].(string); ok {
			proposal.Params.Mode = mode
		}
		if jtl, ok := pMap["jump_to_line"].(float64); ok {
			proposal.Params.JumpToLine = int64(jtl)
		} else if jtlInt, ok := pMap["jump_to_line"].(int64); ok {
			proposal.Params.JumpToLine = jtlInt
		}
		if cf, ok := pMap["chart_filter"].(string); ok {
			proposal.Params.ChartFilter = strings.TrimSpace(cf)
		}
		if trMap, ok := pMap["time_range"].(map[string]interface{}); ok {
			tr := &model.CopilotTimeRange{}
			if st, ok := trMap["start"].(string); ok && strings.TrimSpace(st) != "" {
				tr.Start = strings.TrimSpace(st)
			} else if st2, ok := trMap["start_time"].(string); ok && strings.TrimSpace(st2) != "" {
				tr.Start = strings.TrimSpace(st2)
			}
			if et, ok := trMap["end"].(string); ok && strings.TrimSpace(et) != "" {
				tr.End = strings.TrimSpace(et)
			} else if et2, ok := trMap["end_time"].(string); ok && strings.TrimSpace(et2) != "" {
				tr.End = strings.TrimSpace(et2)
			}
			tr.StartTime = tr.Start
			tr.EndTime = tr.End
			if raw, ok := trMap["raw_text"].(string); ok {
				tr.RawText = strings.TrimSpace(raw)
			}
			proposal.Params.TimeRange = tr
			if proposal.Params.StartTime == "" {
				proposal.Params.StartTime = tr.Start
			}
			if proposal.Params.EndTime == "" {
				proposal.Params.EndTime = tr.End
			}
		}
	}

	// Resolve descriptive file names before existence validation. Ambiguous names
	// become an explicit directory choice; never silently open the first result.
	if actionType == "open_single_file_ai" || actionType == "open_file_viewer" {
		if index == nil && !remoteCopilotArchive(archive) && archive.ExtractPath != "" {
			index, _ = BuildArchiveNodeIndex(archive.ExtractPath)
		}
		names := proposal.Params.TargetFiles
		if proposal.Params.FileName != "" {
			names = []string{proposal.Params.FileName}
		} else if len(names) == 1 && strings.Contains(strings.ToLower(userMsg), strings.ToLower(filepath.Base(names[0]))) {
			// A model may guess one full path after listing a duplicated basename.
			// Only narrow to a directory when the user actually named that directory.
			qualified := strings.Contains(strings.ToLower(userMsg), strings.ToLower(names[0]))
			for _, segment := range strings.Split(filepath.ToSlash(filepath.Dir(names[0])), "/") {
				if len(segment) > 3 && strings.Contains(strings.ToLower(userMsg), strings.ToLower(segment)) {
					qualified = true
				}
			}
			if !qualified {
				names = []string{filepath.Base(names[0])}
			}
		}
		if len(names) > 0 {
			files := resolveCopilotFiles(index, names)
			explicitFiles := make([]string, 0)
			for _, path := range files {
				if strings.Contains(strings.ToLower(userMsg), strings.ToLower(path)) {
					explicitFiles = append(explicitFiles, path)
				}
			}
			if len(explicitFiles) > 0 {
				files = explicitFiles
			}
			if len(files) == 0 {
				return nil
			}
			proposal.Params.TargetFiles = files
			if len(files) > 1 {
				proposal.Params.FileCandidates = files
				proposal.Params.TargetFiles = nil
			}
		}
		if actionType == "open_single_file_ai" && len(proposal.Params.TargetFiles) == 0 && len(proposal.Params.FileCandidates) == 0 {
			return nil
		}
	}

	// 服务端参数存在性核验与修正
	if len(proposal.Params.TargetFiles) > 0 && archive.ExtractPath != "" {
		validFiles := make([]string, 0, len(proposal.Params.TargetFiles))
		remoteFiles := make(map[string]bool)
		if remoteCopilotArchive(archive) && index != nil {
			for _, rel := range index.AllFiles {
				remoteFiles[filepath.ToSlash(filepath.Clean(rel))] = true
			}
		}
		for _, tf := range proposal.Params.TargetFiles {
			fullPath := filepath.Join(archive.ExtractPath, tf)
			if model.IsSafeSubpath(archive.ExtractPath, fullPath) {
				if remoteCopilotArchive(archive) {
					if remoteFiles[filepath.ToSlash(filepath.Clean(tf))] {
						validFiles = append(validFiles, tf)
					}
				} else if _, err := os.Stat(fullPath); err == nil {
					validFiles = append(validFiles, tf)
				}
			}
		}
		proposal.Params.TargetFiles = validFiles
	}

	// 裁决策略（Policy Engine）：由服务端决定 execution_policy，绝不接受模型任意命令
	switch actionType {
	case "open_file_viewer", "open_charts", "open_diagnosis", "open_extract_logs", "open_archive_error", "open_archive_metadata":
		// 若用户在 Prompt 中有明确直接指令（如 "打开图表" / "看第10行"）
		proposal.Tier = "tier_1"
		proposal.ExecutionPolicy = "direct_execute"
	case "open_search", "open_diff", "open_single_file_ai":
		proposal.Tier = "tier_3"
		proposal.ExecutionPolicy = "user_confirm"
	default:
		proposal.Tier = "tier_3"
		proposal.ExecutionPolicy = "user_confirm"
	}
	if len(proposal.Params.FileCandidates) > 0 {
		proposal.ExecutionPolicy = "user_confirm"
	}

	return proposal
}

func copilotRunScopeKey(username, archiveID, sessionID string) string {
	data, _ := json.Marshal([]string{username, archiveID, sessionID})
	return string(data)
}
func copilotContextScopeKey(username, sessionID string) string {
	data, _ := json.Marshal([]string{username, sessionID})
	return string(data)
}
func (r *ActiveRun) internalSessionKey() string {
	if r.sessionKey != "" {
		return r.sessionKey
	}
	return r.SessionID
}
