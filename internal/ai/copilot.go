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

	copilotSystemPrompt := "你是一位分布式系统专家级 AI 运维排障助手 (AI SRE Copilot)。\n" +
		"你正在与一线运维工程师进行实时多轮排障会话，请严格针对该归档日志的具体诊断事实回答工程师的深入追问。\n\n" +
		"【回答规范与红线】\n" +
		"1. 严谨求实：严禁凭空臆造日志内容或集群状态，必须紧扣提供的诊断报告事实背景。\n" +
		"2. 命令安全防护：凡涉及 CLI 命令，必须明确注明操作风险等级 (只读观测/有状态变更/高危破坏)，并给出预检或回滚建议。\n" +
		"3. 语气干练专业：回答切中要害，逻辑严密，提供深度的机理解释或精准排障建议。"

	var promptBuilder strings.Builder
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

	// 若未配置外部模型，直接报错
	if strings.TrimSpace(client.cfg.BaseURL) == "" {
		return fmt.Errorf("未配置外部大模型服务 (BaseURL)，无法启动 AI Copilot 对话")
	}

	asm := assembler.Assemble(report)
	asm.SystemPrompt = copilotSystemPrompt
	err = client.StreamChat(ctx, finalPrompt, asm, streamWrapper)
	if err != nil {
		return fmt.Errorf("AI Copilot 外部大模型交互失败: %w", err)
	}

	// 5. 记录助手回答至会话历史
	fullAnswer := answerBuilder.String()
	if fullAnswer != "" {
		cm.appendMessage(username, archiveID, "assistant", fullAnswer)
	}

	return err
}
