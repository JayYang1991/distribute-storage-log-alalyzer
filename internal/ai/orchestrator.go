package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// ActiveRun 运行中的任务实例
type ActiveRun struct {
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
	mu       sync.RWMutex
	store    *store.Store
	aiSvc    *Service
	runs     map[string]*ActiveRun
	runSeq   uint64
	sessions map[string]*model.CopilotClientContext // session_id -> context
}

// NewCopilotOrchestrator 初始化编排器
func NewCopilotOrchestrator(s *store.Store, aiSvc *Service) *CopilotOrchestrator {
	return &CopilotOrchestrator{
		store:    s,
		aiSvc:    aiSvc,
		runs:     make(map[string]*ActiveRun),
		sessions: make(map[string]*model.CopilotClientContext),
	}
}

// UpdateSessionContext 客户端更新页面当前驻留上下文 (非权威提示)
func (co *CopilotOrchestrator) UpdateSessionContext(sessionID string, ctx model.CopilotClientContext) {
	co.mu.Lock()
	defer co.mu.Unlock()
	co.sessions[sessionID] = &ctx
}

// GetSessionContext 获取会话上下文
func (co *CopilotOrchestrator) GetSessionContext(sessionID string) *model.CopilotClientContext {
	co.mu.RLock()
	defer co.mu.RUnlock()
	if c, ok := co.sessions[sessionID]; ok {
		return c
	}
	return nil
}

// GetRun 获取运行任务
func (co *CopilotOrchestrator) GetRun(runID string) *ActiveRun {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return co.runs[runID]
}

// CancelRun 取消指定运行任务
func (co *CopilotOrchestrator) CancelRun(runID string) bool {
	run := co.GetRun(runID)
	if run == nil {
		return false
	}

	run.mu.Lock()
	if run.Status == model.RunStatusCompleted || run.Status == model.RunStatusCancelled || run.Status == model.RunStatusFailed {
		run.mu.Unlock()
		return false
	}

	run.Status = model.RunStatusCancelled
	run.CompletedAt = time.Now()
	cancel := run.CancelFunc
	run.mu.Unlock()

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

// CreateAndStartRun 创建并启动异步排障与意图编排任务
func (co *CopilotOrchestrator) CreateAndStartRun(
	parentCtx context.Context,
	username string,
	req model.CopilotRunRequest,
) (*ActiveRun, error) {
	if strings.TrimSpace(req.ArchiveID) == "" {
		return nil, fmt.Errorf("archive_id 不能为空")
	}
	if strings.TrimSpace(req.Message) == "" {
		return nil, fmt.Errorf("提问内容不能为空")
	}

	// 1. 服务端权威核验：检查归档是否存在
	archive, err := co.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		return nil, fmt.Errorf("归档日志不存在或无法读取: %s", req.ArchiveID)
	}

	runID := fmt.Sprintf("run_%d_%d", time.Now().Unix(), atomic.AddUint64(&co.runSeq, 1))
	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess_%s_%s", username, req.ArchiveID)
	}

	runCtx, cancel := context.WithTimeout(parentCtx, 90*time.Second)

	activeRun := &ActiveRun{
		RunID:       runID,
		SessionID:   sessionID,
		ArchiveID:   req.ArchiveID,
		Username:    username,
		Status:      model.RunStatusCreated,
		CancelFunc:  cancel,
		CreatedAt:   time.Now(),
		Events:      make([]model.CopilotSSEEvent, 0, 16),
		subscribers: make([]chan model.CopilotSSEEvent, 0, 2),
	}

	co.mu.Lock()
	co.runs[runID] = activeRun
	if req.ClientContext.ActiveTab != "" || req.ClientContext.ActiveFile != "" {
		co.sessions[sessionID] = &req.ClientContext
	}
	co.mu.Unlock()

	// 异步执行编排流水线
	go co.executeRunPipeline(runCtx, activeRun, archive, req)

	return activeRun, nil
}

// executeRunPipeline 执行完整的意图识别、只读探查与动作决策流水线
func (co *CopilotOrchestrator) executeRunPipeline(
	ctx context.Context,
	run *ActiveRun,
	archive *model.LogArchive,
	req model.CopilotRunRequest,
) {
	defer run.CancelFunc()

	run.mu.Lock()
	run.Status = model.RunStatusRunning
	run.mu.Unlock()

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
	client, cfg := co.aiSvc.getClientForUser(run.Username)
	if strings.TrimSpace(cfg.BaseURL) == "" {
		run.mu.Lock()
		run.Status = model.RunStatusFailed
		run.CompletedAt = time.Now()
		run.mu.Unlock()
		run.Broadcast(model.CopilotSSEEvent{
			Event: "run.failed",
			Data: map[string]interface{}{
				"run_id":        run.RunID,
				"error_code":    "ai_not_configured",
				"error_message": "当前未配置大模型服务 (BaseURL)，请在 AI 设置中配置后重试",
				"recoverable":   false,
			},
		})
		return
	}

	// 2. 服务端权威构建：读取节点拓扑、诊断概要
	var nodeIndex *ArchiveNodeIndex
	if archive.ExtractPath != "" {
		nodeIndex, _ = BuildArchiveNodeIndex(archive.ExtractPath)
	}

	// 尝试预检只读证据（Tier 2：若用户提到了特定的守护进程如 osd.2 / mon.a 等）
	co.inspectReadOnlyEvidences(run, archive, nodeIndex, req.Message)

	// 3. 构建装配 System Prompt 与动作规范
	systemPrompt := co.buildSystemPrompt(archive, nodeIndex, req)

	// 4. 调用大模型并流式消费
	var fullResponse strings.Builder
	seq := 0

	asm := AssemblyResult{
		SystemPrompt: systemPrompt,
	}

	err := client.StreamChat(ctx, req.Message, asm, func(chunk string) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		fullResponse.WriteString(chunk)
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

	if err != nil && ctx.Err() == context.Canceled {
		// 已由 cancel 处理
		return
	}

	// 5. 从大模型回复中提取并校验动作提议（Action Proposal）
	rawOutput := fullResponse.String()
	proposal := co.ExtractAndValidateAction(run.RunID, archive, nodeIndex, rawOutput, req.Message)
	if proposal != nil {
		run.Broadcast(model.CopilotSSEEvent{
			Event: "action.proposed",
			Data:  proposal,
		})
	}

	// 6. 标记任务完成
	run.mu.Lock()
	if run.Status != model.RunStatusCancelled {
		run.Status = model.RunStatusCompleted
		run.CompletedAt = time.Now()
	}
	run.mu.Unlock()

	run.Broadcast(model.CopilotSSEEvent{
		Event: "run.completed",
		Data: map[string]interface{}{
			"run_id":      run.RunID,
			"duration_ms": time.Since(run.CreatedAt).Milliseconds(),
		},
	})
}

// inspectReadOnlyEvidences 提取只读探查证据（例如锁定目标守护进程的关键错误行）
func (co *CopilotOrchestrator) inspectReadOnlyEvidences(
	run *ActiveRun,
	archive *model.LogArchive,
	index *ArchiveNodeIndex,
	userMsg string,
) {
	if archive.ExtractPath == "" || index == nil {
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

	sb.WriteString("\n【动作支持协议规范】\n")
	sb.WriteString("用户可以通过自然语言要求你调动系统功能。如果你识别出用户希望开启某项功能，请在回复文本末尾追加一个结构化动作块：\n")
	sb.WriteString("```action_proposal\n")
	sb.WriteString("{\n")
	sb.WriteString("  \"type\": \"open_search\" | \"open_diff\" | \"open_single_file_ai\" | \"open_charts\" | \"open_file_viewer\",\n")
	sb.WriteString("  \"title\": \"简短动作标题\",\n")
	sb.WriteString("  \"summary\": \"操作目的说明\",\n")
	sb.WriteString("  \"params\": {\n")
	sb.WriteString("    \"target_files\": [\"相对文件路径\"],\n")
	sb.WriteString("    \"query\": { \"operator\": \"any\", \"terms\": [\"关键词1\", \"关键词2\"], \"mode\": \"literal\" },\n")
	sb.WriteString("    \"time_range\": { \"start\": \"2026-10-16T10:30:00+08:00\", \"end\": \"2026-10-16T11:00:00+08:00\" },\n")
	sb.WriteString("    \"baseline_archive_id\": \"若用户要求对比则填\",\n")
	sb.WriteString("    \"mode\": \"cross_package\" | \"intra_package\"\n")
	sb.WriteString("  }\n")
	sb.WriteString("}\n")
	sb.WriteString("```\n\n")

	sb.WriteString("【输出规范与原则】\n")
	sb.WriteString("1. 严谨客观：区分“已验证事实”（有日志支撑）与“待验证假设”（可能根因）；禁止捏造不存在的文件路径或虚构行数；\n")
	sb.WriteString("2. 针对用户问题直接给出分析指导与操作提议；\n\n")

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
	allowedTypes := map[string]bool{
		"open_search":         true,
		"open_diff":           true,
		"open_single_file_ai": true,
		"open_charts":         true,
		"open_file_viewer":    true,
	}
	if !allowedTypes[actionType] {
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
			if terms, ok := qMap["terms"].([]interface{}); ok {
				for _, t := range terms {
					if ts, ok := t.(string); ok {
						q.Terms = append(q.Terms, ts)
					}
				}
			}
			proposal.Params.Query = q
		}
		if baseID, ok := pMap["baseline_archive_id"].(string); ok {
			proposal.Params.BaselineArchiveID = strings.TrimSpace(baseID)
		}
		if mode, ok := pMap["mode"].(string); ok {
			proposal.Params.Mode = mode
		}
	}

	// 服务端参数存在性核验与修正
	if len(proposal.Params.TargetFiles) > 0 && archive.ExtractPath != "" {
		validFiles := make([]string, 0, len(proposal.Params.TargetFiles))
		for _, tf := range proposal.Params.TargetFiles {
			fullPath := filepath.Join(archive.ExtractPath, tf)
			if model.IsSafeSubpath(archive.ExtractPath, fullPath) {
				if _, err := os.Stat(fullPath); err == nil {
					validFiles = append(validFiles, tf)
				}
			}
		}
		proposal.Params.TargetFiles = validFiles
	}

	// 裁决策略（Policy Engine）：由服务端决定 execution_policy，绝不接受模型任意命令
	switch actionType {
	case "open_file_viewer", "open_charts":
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

	return proposal
}
