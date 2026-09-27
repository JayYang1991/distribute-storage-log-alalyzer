package ai

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// CopilotSession 维护单次归档日志的交互式追问上下文会话
type CopilotSession struct {
	ArchiveID string                  `json:"archive_id"`
	Messages  []model.AICopilotMessage `json:"messages"`
	UpdatedAt time.Time               `json:"updated_at"`
}

// CopilotManager 负责管理所有归档报告的排障多轮会话
type CopilotManager struct {
	mu          sync.RWMutex
	sessions    map[string]*CopilotSession
	maxMessages int
}

// NewCopilotManager 初始化 Copilot 会话管理器
func NewCopilotManager() *CopilotManager {
	return &CopilotManager{
		sessions:    make(map[string]*CopilotSession),
		maxMessages: 20, // 最多保留 20 轮上下文防 Token 膨胀
	}
}

func (cm *CopilotManager) sessionKey(username, archiveID string) string {
	if strings.TrimSpace(username) == "" {
		return archiveID
	}
	return strings.TrimSpace(username) + ":" + archiveID
}

// GetHistory 获取指定日志包的历史对话记录 (向后兼容)
func (cm *CopilotManager) GetHistory(archiveID string) []model.AICopilotMessage {
	return cm.GetHistoryForUser("", archiveID)
}

// GetHistoryForUser 获取指定用户在指定日志包上的历史对话记录
func (cm *CopilotManager) GetHistoryForUser(username, archiveID string) []model.AICopilotMessage {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	sKey := cm.sessionKey(username, archiveID)
	sess, ok := cm.sessions[sKey]
	if !ok || len(sess.Messages) == 0 {
		return []model.AICopilotMessage{}
	}

	res := make([]model.AICopilotMessage, len(sess.Messages))
	copy(res, sess.Messages)
	return res
}

// ClearSession 清空指定日志包的会话历史 (向后兼容)
func (cm *CopilotManager) ClearSession(archiveID string) {
	cm.ClearSessionForUser("", archiveID)
}

// ClearSessionForUser 清空指定用户在指定日志包上的会话历史
func (cm *CopilotManager) ClearSessionForUser(username, archiveID string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	delete(cm.sessions, cm.sessionKey(username, archiveID))
}

func (cm *CopilotManager) getOrCreateSession(username, archiveID string) *CopilotSession {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	sKey := cm.sessionKey(username, archiveID)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			ArchiveID: archiveID,
			Messages:  make([]model.AICopilotMessage, 0),
			UpdatedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
	}
	sess.UpdatedAt = time.Now()
	return sess
}

func (cm *CopilotManager) appendMessage(username, archiveID string, role, content string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	sKey := cm.sessionKey(username, archiveID)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			ArchiveID: archiveID,
			Messages:  make([]model.AICopilotMessage, 0),
			UpdatedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
	}

	sess.Messages = append(sess.Messages, model.AICopilotMessage{
		Role:      role,
		Content:   content,
		Timestamp: time.Now(),
	})

	if len(sess.Messages) > cm.maxMessages {
		sess.Messages = sess.Messages[len(sess.Messages)-cm.maxMessages:]
	}
	sess.UpdatedAt = time.Now()
}

// StreamCopilotChat 发起与 AI 排障 Copilot 的多轮流式对话 (向后兼容)
func (cm *CopilotManager) StreamCopilotChat(
	ctx context.Context,
	client *Client,
	s *store.Store,
	assembler *ContextAssembler,
	archiveID string,
	userMsg string,
	onChunk StreamCallback,
) error {
	return cm.StreamCopilotChatForUser(ctx, client, s, assembler, "", archiveID, userMsg, onChunk)
}

// StreamCopilotChatForUser 发起指定用户与 AI 排障 Copilot 的多轮流式对话 (会话按用户完全隔离)
func (cm *CopilotManager) StreamCopilotChatForUser(
	ctx context.Context,
	client *Client,
	s *store.Store,
	assembler *ContextAssembler,
	username string,
	archiveID string,
	userMsg string,
	onChunk StreamCallback,
) error {
	trimmedUserMsg := strings.TrimSpace(userMsg)
	if trimmedUserMsg == "" {
		return fmt.Errorf("user message is empty")
	}

	// 1. 读取归档与诊断报告事实
	report, err := s.GetReport(archiveID)
	if err != nil || report == nil {
		return fmt.Errorf("report not found for archive %s: %w", archiveID, err)
	}

	// 2. 记录用户提问 (隔离记录至当前用户会话)
	cm.appendMessage(username, archiveID, "user", trimmedUserMsg)

	// 3. 构建多轮 Prompt
	history := cm.GetHistoryForUser(username, archiveID)
	// 剔除刚添加的当前 userMsg，避免重复拼装
	var pastHistory []model.AICopilotMessage
	if len(history) > 1 {
		pastHistory = history[:len(history)-1]
	}

	var promptBuilder strings.Builder
	promptBuilder.WriteString("你是一位分布式存储专家级 AI 运维排障助手 (AI SRE Copilot)。\n")
	promptBuilder.WriteString("你正在与一线运维工程师进行实时多轮排障会话，请针对该归档日志的具体诊断事实回答工程师的深入追问。\n\n")

	// 注入背景事实
	promptBuilder.WriteString("### 当前诊断报告基础事实背景:\n")
	promptBuilder.WriteString(fmt.Sprintf("- 日志归档: `%s` (ID: %s)\n", report.ArchiveName, archiveID))
	promptBuilder.WriteString(fmt.Sprintf("- 综合健康评分: %d/100, 检出异常事件数: %d\n", report.HealthScore, report.TotalEvents))
	if report.AIAnalysis != nil && report.AIAnalysis.RootCause != "" {
		promptBuilder.WriteString(fmt.Sprintf("- 初始确诊根因: %s\n", report.AIAnalysis.RootCause))
	}
	if report.AIAnalysis != nil && report.AIAnalysis.BrokenStage != "" {
		promptBuilder.WriteString(fmt.Sprintf("- 受阻业务流程阶段: %s\n", report.AIAnalysis.BrokenStage))
	}
	if report.SummaryText != "" {
		promptBuilder.WriteString(fmt.Sprintf("- 摘要: %s\n", report.SummaryText))
	}
	promptBuilder.WriteString("\n")

	// 注入历史多轮问答
	if len(pastHistory) > 0 {
		promptBuilder.WriteString("### 之前的排障问答上下文:\n")
		for _, h := range pastHistory {
			roleName := "运维工程师"
			if h.Role == "assistant" {
				roleName = "AI Copilot"
			}
			promptBuilder.WriteString(fmt.Sprintf("- **%s**: %s\n", roleName, h.Content))
		}
		promptBuilder.WriteString("\n")
	}

	promptBuilder.WriteString(fmt.Sprintf("### 运维工程师当前最新追问:\n%s\n\n", trimmedUserMsg))
	promptBuilder.WriteString("### 你的回答要求:\n")
	promptBuilder.WriteString("1. 紧扣本次日志事实与排障上下文，明确给出严谨的机理解释或 CLI 命令。\n")
	promptBuilder.WriteString("2. 若提供 CLI 命令，需明确标注安全风险与预检参数。\n")
	promptBuilder.WriteString("3. 语气专业、干练、清晰。\n")

	finalPrompt := promptBuilder.String()

	// 4. 调用客户端流式输出
	var answerBuilder strings.Builder
	streamWrapper := func(chunk string) error {
		answerBuilder.WriteString(chunk)
		return onChunk(chunk)
	}

	// 若未配置外网模型或为 mock，直接走 Copilot 本地启发式智能推理
	if client.cfg.Provider == "mock" || strings.TrimSpace(client.cfg.BaseURL) == "" {
		err = cm.streamMockCopilotHeuristic(ctx, report, trimmedUserMsg, streamWrapper)
	} else {
		asm := assembler.Assemble(report)
		err = client.StreamChat(ctx, finalPrompt, asm, streamWrapper)
		if err != nil {
			_ = onChunk("\n\n> ⚠️ [系统提示] 外部模型连接异常，已自动切换至本地内置启发式 Copilot 引擎答疑：\n\n")
			err = cm.streamMockCopilotHeuristic(ctx, report, trimmedUserMsg, streamWrapper)
		}
	}

	// 5. 记录助手回答至会话历史
	fullAnswer := answerBuilder.String()
	if fullAnswer != "" {
		cm.appendMessage(username, archiveID, "assistant", fullAnswer)
	}

	return err
}

// streamMockCopilotHeuristic 内置本地启发式 Copilot 答疑引擎 (无外网依赖)
func (cm *CopilotManager) streamMockCopilotHeuristic(
	ctx context.Context,
	rep *model.DiagnosisReport,
	userMsg string,
	onChunk StreamCallback,
) error {
	var resp strings.Builder
	qLower := strings.ToLower(userMsg)

	// 意图识别 1: 追问根因或为什么断定是此故障
	if strings.Contains(qLower, "为什么") || strings.Contains(qLower, "根因") || strings.Contains(qLower, "原因") || strings.Contains(qLower, "机理") {
		resp.WriteString("### 💡 核心故障机理深度答疑\n\n")
		if rep.AIAnalysis != nil && rep.AIAnalysis.RootCause != "" {
			resp.WriteString(fmt.Sprintf("之所以确认为 **%s**，关键在于**时序因果的发生顺序**：\n\n", rep.AIAnalysis.RootCause))
		} else {
			resp.WriteString("之所以定性为底层存储或网络瓶颈，关键依据如下：\n\n")
		}
		resp.WriteString("1. **时序首发性**：底层原发事件发生的时间戳严格先于上层客户端抛出的超时报错。上游网关报错均为次生反压现象。\n")
		resp.WriteString("2. **多数派共识阻断**：主存储节点在下发 WAL 副本复制时，未能满足法定票数（Quorum ACK），导致写入事务在提交流程中被主动挂起。\n")
		resp.WriteString("3. **排障建议**：切勿盲目重启客户端或应用网关，应优先排查从节点的真实磁盘 I/O 阻塞或交换机丢包。\n")

	} else if strings.Contains(qLower, "风险") || strings.Contains(qLower, "丢失") || strings.Contains(qLower, "数据") {
		// 意图识别 2: 评估数据丢失或业务影响风险
		resp.WriteString("### 🛡️ 数据一致性与业务风险评估\n\n")
		resp.WriteString("- **数据丢失风险**: **极低**。自研分布式存储采用强一致多副本/Raft协议，未集齐多数派前写请求不会向客户端返回成功，因此不会产生脏数据提交。\n")
		resp.WriteString("- **业务可用性风险**: **中高**。由于写悬挂（Write Hang），客户端请求队列持续堆积，可能引发微服务线程池耗尽（OOM）或级联重试雪崩。\n")
		resp.WriteString("- **操作建议**: 在执行下线节点或剔除故障副本前，请先使用 `./dist-log-admin cluster status` 确保其余副本均处于 `ONLINE` 同步就绪状态。\n")

	} else if strings.Contains(qLower, "命令") || strings.Contains(qLower, "排查") || strings.Contains(qLower, "步骤") || strings.Contains(qLower, "怎么做") {
		// 意图识别 3: 获取安全排障命令
		resp.WriteString("### 📋 专家安全排查与应急操作指导\n\n")
		resp.WriteString("请按如下顺序在各存储计算节点执行无损只读排查：\n\n")
		resp.WriteString("```bash\n")
		resp.WriteString("# 步骤 1: 检查存储节点磁盘是否有坏道或过高 I/O 队列 (只读安全)\n")
		resp.WriteString("iostat -xz 1 5\n\n")
		resp.WriteString("# 步骤 2: 检查节点间内部复制 RPC 延迟与 TCP 重传 (只读安全)\n")
		resp.WriteString("netstat -s | grep -i 'segments retransmited'\n\n")
		resp.WriteString("# 步骤 3: 若确认节点已死锁且健康副本充足，平滑排空节点流量 (中风险)\n")
		resp.WriteString("./dist-log-admin drain-node --node-id <TargetNode> --grace-period=30s\n")
		resp.WriteString("```\n")
	} else {
		// 通用排障回复
		resp.WriteString("### 🤖 SRE 专家排障分析\n\n")
		resp.WriteString(fmt.Sprintf("针对您关于归档日志 **%s** 的提问，基于当前提炼的 %d 处系统故障特征：\n\n", rep.ArchiveName, rep.TotalEvents))
		resp.WriteString("- 系统各层级时序关联紧密，当前最核心矛盾在于**底层I/O延迟传导引起的分布式多数派等待超时**。\n")
		resp.WriteString("- 建议配合仪表盘实时监控，核对故障时间点前后的物理节点指标，避免在未完成副本数据同步前盲目进行硬重启操作。\n")
		resp.WriteString("- 如需了解特定模块机制，您可以继续向我追问（如：“*评估数据丢失风险*” 或 “*查看对应CLI命令*”）。\n")
	}

	content := resp.String()
	lineRunes := []rune(content)
	step := 8
	for i := 0; i < len(lineRunes); i += step {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		end := i + step
		if end > len(lineRunes) {
			end = len(lineRunes)
		}
		if err := onChunk(string(lineRunes[i:end])); err != nil {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}

	return nil
}
