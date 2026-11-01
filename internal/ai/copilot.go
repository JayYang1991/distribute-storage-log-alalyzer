package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
	"dist-log-analyzer/internal/store"
)

// CopilotTurn 统一使用 model.AICopilotTurn
type CopilotTurn = model.AICopilotTurn

// CopilotSession 维护单次归档日志或具体文件的交互式追问上下文会话
type CopilotSession struct {
	memoryRevision uint64
	Key            string                             `json:"key"` // username:archiveID 或 username:archiveID:filePath
	ArchiveID      string                             `json:"archive_id"`
	FilePath       string                             `json:"file_path,omitempty"`
	Messages       []model.AICopilotMessage           `json:"messages"` // 向后兼容老接口
	Turns          []CopilotTurn                      `json:"turns,omitempty"`
	RollingSummary string                             `json:"rolling_summary,omitempty"` // 带物理证据锚点的滚雪球摘要
	StateMachine   *model.TroubleshootingStateMachine `json:"state_machine,omitempty"`   // 因果状态机实体
	UpdatedAt      time.Time                          `json:"updated_at"`
	LastAccessedAt time.Time                          `json:"last_accessed_at"`
}

// CopilotManager 负责管理所有归档与单文件排障多轮会话 (支持持久化、TTL、LRU 与全场景预算治理)
type CopilotManager struct {
	requestMu   sync.Mutex
	requests    map[string]*copilotRequestGate
	scope       string // Entry point namespace for archive-level sessions.
	mu          sync.RWMutex
	store       *store.Store
	sessions    map[string]*CopilotSession
	lruKeys     []string      // LRU 淘汰序列，最新访问在末尾，最旧在头部
	maxSessions int           // 默认 1000 个活跃会话
	ttl         time.Duration // 默认 24 小时闲置过期
	maxMessages int           // 老接口保底保留轮次
}

// NewCopilotManager 初始化 Copilot 会话管理器
func NewCopilotManager() *CopilotManager {
	return &CopilotManager{
		sessions:    make(map[string]*CopilotSession),
		lruKeys:     make([]string, 0),
		maxSessions: 1000,
		ttl:         24 * time.Hour,
		maxMessages: 20, // 最多保留 20 轮上下文防 Token 膨胀
	}
}

// AttachStore 关联底层持久化存储，支持会话落盘与冷启动唤醒
func (cm *CopilotManager) AttachStore(s *store.Store) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.store = s
}

func newScopedCopilotManager(scope string, s *store.Store) *CopilotManager {
	cm := NewCopilotManager()
	cm.scope = scope
	cm.AttachStore(s)
	return cm
}

// SessionKey 构建会话全局唯一键 (username:archiveID[:filePath])
func (cm *CopilotManager) SessionKey(username, archiveID string, filePath ...string) string {
	u := strings.TrimSpace(username)
	a := strings.TrimSpace(archiveID)
	fp := ""
	if len(filePath) > 0 {
		fp = strings.TrimSpace(filePath[0])
	}
	if cm.scope != "" && fp == "" {
		// Preserve old mixed histories without reusing them in either entry point.
		key, _ := json.Marshal([]string{"copilot-v2", cm.scope, u, a})
		return string(key)
	}

	parts := make([]string, 0, 3)
	if u != "" {
		parts = append(parts, u)
	}
	if a != "" {
		parts = append(parts, a)
	}
	if fp != "" {
		parts = append(parts, fp)
	}
	if len(parts) == 0 {
		return "default"
	}
	return strings.Join(parts, ":")
}

func (cm *CopilotManager) sessionKey(username, archiveID string) string {
	return cm.SessionKey(username, archiveID)
}

// touchKeyLocked 更新 LRU 顺序与驱逐超额会话 (需在持写锁环境下调用)
func (cm *CopilotManager) touchKeyLocked(key string) {
	// 从 lruKeys 中移除已存在的 key
	newLRU := make([]string, 0, len(cm.lruKeys))
	for _, k := range cm.lruKeys {
		if k != key {
			newLRU = append(newLRU, k)
		}
	}
	newLRU = append(newLRU, key)
	cm.lruKeys = newLRU

	// 若超出最大容量，淘汰内存中最旧的会话 (冷数据仍在 Store 中安全保存)
	if cm.maxSessions > 0 && len(cm.lruKeys) > cm.maxSessions {
		evictCount := len(cm.lruKeys) - cm.maxSessions
		for i := 0; i < evictCount; i++ {
			oldKey := cm.lruKeys[i]
			delete(cm.sessions, oldKey)
		}
		cm.lruKeys = cm.lruKeys[evictCount:]
	}
}

// SweepExpired 淘汰超过 TTL 闲置时间的会话
func (cm *CopilotManager) SweepExpired(maxAge time.Duration) int {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if maxAge <= 0 {
		maxAge = cm.ttl
	}
	now := time.Now()
	evicted := 0

	filteredLRU := make([]string, 0, len(cm.lruKeys))
	for _, k := range cm.lruKeys {
		sess, ok := cm.sessions[k]
		if !ok {
			continue
		}
		if now.Sub(sess.LastAccessedAt) > maxAge {
			delete(cm.sessions, k)
			evicted++
		} else {
			filteredLRU = append(filteredLRU, k)
		}
	}
	cm.lruKeys = filteredLRU
	return evicted
}

// GetHistory 获取指定日志包的历史对话记录 (向后兼容)
func (cm *CopilotManager) GetHistory(archiveID string) []model.AICopilotMessage {
	return cm.GetHistoryForUser("", archiveID)
}

// GetHistoryForUser 获取指定用户在指定日志包上的历史对话记录
func (cm *CopilotManager) GetHistoryForUser(username, archiveID string) []model.AICopilotMessage {
	sess := cm.GetOrCreateFileSession(username, archiveID, "")
	if sess == nil || (len(sess.Messages) == 0 && len(sess.Turns) == 0) {
		return []model.AICopilotMessage{}
	}

	cm.mu.Lock()
	defer cm.mu.Unlock()
	sess.LastAccessedAt = time.Now()
	cm.touchKeyLocked(sess.Key)

	if len(sess.Messages) > 0 {
		res := make([]model.AICopilotMessage, len(sess.Messages))
		copy(res, sess.Messages)
		return res
	}

	return cm.ConvertTurnsToMessages(sess.Turns)
}

// ClearSession 清空指定日志包的会话历史 (向后兼容)
func (cm *CopilotManager) ClearSession(archiveID string) {
	cm.ClearSessionForUser("", archiveID)
}

// ClearSessionForUser 清空指定用户在指定日志包上的会话历史
func (cm *CopilotManager) ClearSessionForUser(username, archiveID string) {
	cm.ClearFileSession(username, archiveID, "")
}

// ClearFileSession 清空指定单文件或归档的会话历史 (内存与 Store 同步清理)
func (cm *CopilotManager) ClearFileSession(username, archiveID, filePath string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	sKey := cm.SessionKey(username, archiveID, filePath)
	delete(cm.sessions, sKey)

	newLRU := make([]string, 0, len(cm.lruKeys))
	for _, k := range cm.lruKeys {
		if k != sKey {
			newLRU = append(newLRU, k)
		}
	}
	cm.lruKeys = newLRU

	if cm.store != nil {
		_ = cm.store.DeleteCopilotSession(sKey)
	}
}

// GetOrCreateFileSession 获取或创建单文件/全量会话 (支持 Store 冷启动唤醒)
func (cm *CopilotManager) GetOrCreateFileSession(username, archiveID, filePath string) *CopilotSession {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	return cloneCopilotSession(cm.getOrCreateFileSessionLocked(username, archiveID, filePath))
}

func (cm *CopilotManager) getOrCreateFileSessionLocked(username, archiveID, filePath string) *CopilotSession {

	sKey := cm.SessionKey(username, archiveID, filePath)
	sess, ok := cm.sessions[sKey]
	if !ok {
		// 尝试从 Store 中唤醒冷数据
		if cm.store != nil {
			if persisted, err := cm.store.GetCopilotSession(sKey); err == nil && persisted != nil {
				sess = &CopilotSession{
					Key:            persisted.Key,
					ArchiveID:      persisted.ArchiveID,
					FilePath:       persisted.FilePath,
					RollingSummary: persisted.RollingSummary,
					StateMachine:   persisted.StateMachine,
					Messages:       persisted.Messages,
					Turns:          persisted.Turns,
					UpdatedAt:      persisted.UpdatedAt,
					LastAccessedAt: time.Now(),
				}
				cm.sessions[sKey] = sess
			}
		}

		if sess == nil {
			sess = &CopilotSession{
				Key:            sKey,
				ArchiveID:      archiveID,
				FilePath:       filePath,
				Messages:       make([]model.AICopilotMessage, 0),
				Turns:          make([]CopilotTurn, 0),
				UpdatedAt:      time.Now(),
				LastAccessedAt: time.Now(),
			}
			cm.sessions[sKey] = sess
		}
	}
	sess.LastAccessedAt = time.Now()
	cm.touchKeyLocked(sKey)
	return sess
}

func (cm *CopilotManager) getOrCreateSession(username, archiveID string) *CopilotSession {
	return cm.GetOrCreateFileSession(username, archiveID, "")
}

func (cm *CopilotManager) appendMessage(username, archiveID string, role, content string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	sKey := cm.sessionKey(username, archiveID)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			Key:            sKey,
			ArchiveID:      archiveID,
			Messages:       make([]model.AICopilotMessage, 0),
			Turns:          make([]CopilotTurn, 0),
			UpdatedAt:      time.Now(),
			LastAccessedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
	}

	sess.Messages = append(sess.Messages, model.AICopilotMessage{
		Role:      role,
		Content:   content,
		Timestamp: time.Now(),
	})

	if len(sess.Messages) > cm.maxMessages*2 {
		sess.Messages = sess.Messages[len(sess.Messages)-cm.maxMessages*2:]
	}
	sess.UpdatedAt = time.Now()
	sess.LastAccessedAt = time.Now()
	cm.touchKeyLocked(sKey)

	// 同步持久化
	if cm.store != nil {
		sessData := &model.AICopilotSessionData{
			Key:            sKey,
			ArchiveID:      archiveID,
			RollingSummary: sess.RollingSummary,
			Messages:       sess.Messages,
			Turns:          sess.Turns,
			UpdatedAt:      sess.UpdatedAt,
		}
		_ = cm.store.SaveCopilotSession(sessData)
	}
}

// AppendTurn 向指定会话追加一轮完整的 Turn 原子单元，并触发持久化落盘
func (cm *CopilotManager) AppendTurn(username, archiveID, filePath string, turn CopilotTurn) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.appendTurnLocked(username, archiveID, filePath, turn)
}

func (cm *CopilotManager) appendTurnLocked(username, archiveID, filePath string, turn CopilotTurn) {

	sKey := cm.SessionKey(username, archiveID, filePath)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			Messages:       make([]model.AICopilotMessage, 0),
			Turns:          make([]CopilotTurn, 0),
			UpdatedAt:      time.Now(),
			LastAccessedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
	}

	if turn.TurnID == "" {
		turn.TurnID = fmt.Sprintf("turn-%d", time.Now().UnixNano())
	}
	if turn.Timestamp.IsZero() {
		turn.Timestamp = time.Now()
	}
	if turn.EstimatedTokens <= 0 {
		turn.EstimatedTokens = GetDefaultTokenSpecManager().EstimateTokens(turn.UserMessage + turn.AssistantAnswer + strings.Join(turn.ReActTraces, ""))
	}

	turn.ReActTraces = append([]string(nil), turn.ReActTraces...)
	sess.memoryRevision++
	sess.Turns = append(sess.Turns, turn)
	sess.Messages = append(sess.Messages, model.AICopilotMessage{
		Role:      "user",
		Content:   turn.UserMessage,
		Timestamp: turn.Timestamp,
	})
	sess.Messages = append(sess.Messages, model.AICopilotMessage{
		Role:      "assistant",
		Content:   turn.AssistantAnswer,
		Timestamp: turn.Timestamp,
	})
	if len(sess.Messages) > cm.maxMessages*2 {
		sess.Messages = sess.Messages[len(sess.Messages)-cm.maxMessages*2:]
	}

	sess.UpdatedAt = time.Now()
	sess.LastAccessedAt = time.Now()
	cm.touchKeyLocked(sKey)

	// 同步持久化到 Store (保障时序一致性，杜绝异步写竞争导致已清空会话被幽灵复活)
	if cm.store != nil {
		sessData := &model.AICopilotSessionData{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			RollingSummary: sess.RollingSummary,
			StateMachine:   sess.StateMachine,
			Messages:       sess.Messages,
			Turns:          sess.Turns,
			UpdatedAt:      sess.UpdatedAt,
		}
		_ = cm.store.SaveCopilotSession(sessData)
	}
}

// GetFileTurns 获取排障会话的全部 Turns 闭环列表
func (cm *CopilotManager) GetFileTurns(username, archiveID, filePath string) []CopilotTurn {
	sess := cm.GetOrCreateFileSession(username, archiveID, filePath)
	if sess == nil || len(sess.Turns) == 0 {
		return []CopilotTurn{}
	}

	cm.mu.RLock()
	defer cm.mu.RUnlock()
	res := make([]CopilotTurn, len(sess.Turns))
	copy(res, sess.Turns)
	return res
}

// GetRollingSummary 获取指定会话的滚雪球摘要
func (cm *CopilotManager) GetRollingSummary(username, archiveID, filePath string) string {
	sess := cm.GetOrCreateFileSession(username, archiveID, filePath)
	if sess != nil {
		cm.mu.RLock()
		defer cm.mu.RUnlock()
		return sess.RollingSummary
	}
	return ""
}

// SetRollingSummary 设置指定会话的滚雪球摘要并持久化
func (cm *CopilotManager) SetRollingSummary(username, archiveID, filePath, summary string) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.setRollingSummaryLocked(username, archiveID, filePath, summary)
}

func (cm *CopilotManager) setRollingSummaryLocked(username, archiveID, filePath, summary string) {

	sKey := cm.SessionKey(username, archiveID, filePath)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			Messages:       make([]model.AICopilotMessage, 0),
			Turns:          make([]CopilotTurn, 0),
			UpdatedAt:      time.Now(),
			LastAccessedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
		cm.touchKeyLocked(sKey)
	}
	sess.RollingSummary = summary
	sess.UpdatedAt = time.Now()

	if cm.store != nil {
		sessData := &model.AICopilotSessionData{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			RollingSummary: sess.RollingSummary,
			StateMachine:   sess.StateMachine,
			Messages:       sess.Messages,
			Turns:          sess.Turns,
			UpdatedAt:      sess.UpdatedAt,
		}
		_ = cm.store.SaveCopilotSession(sessData)
	}
}

// GetStateMachine 获取指定会话的排障因果状态机
func (cm *CopilotManager) GetStateMachine(username, archiveID, filePath string) *model.TroubleshootingStateMachine {
	sess := cm.GetOrCreateFileSession(username, archiveID, filePath)
	if sess != nil {
		cm.mu.RLock()
		defer cm.mu.RUnlock()
		return sess.StateMachine
	}
	return nil
}

// SetStateMachine 设置指定会话的排障因果状态机并触发持久化 (版本冲突静默丢弃)
func (cm *CopilotManager) SetStateMachine(username, archiveID, filePath string, sm *model.TroubleshootingStateMachine) {
	if sm == nil {
		return
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.setStateMachineLocked(username, archiveID, filePath, sm)
}

func (cm *CopilotManager) setStateMachineLocked(username, archiveID, filePath string, sm *model.TroubleshootingStateMachine) {
	if sm == nil {
		return
	}
	sKey := cm.SessionKey(username, archiveID, filePath)
	sess, ok := cm.sessions[sKey]
	if !ok {
		sess = &CopilotSession{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			Messages:       make([]model.AICopilotMessage, 0),
			Turns:          make([]CopilotTurn, 0),
			UpdatedAt:      time.Now(),
			LastAccessedAt: time.Now(),
		}
		cm.sessions[sKey] = sess
		cm.touchKeyLocked(sKey)
	}
	if sess.StateMachine != nil && sm.Version <= sess.StateMachine.Version {
		return
	}
	sess.StateMachine = cloneCopilotState(sm)
	sess.UpdatedAt = time.Now()

	if cm.store != nil {
		sessData := &model.AICopilotSessionData{
			Key:            sKey,
			ArchiveID:      archiveID,
			FilePath:       filePath,
			RollingSummary: sess.RollingSummary,
			StateMachine:   sess.StateMachine,
			Messages:       sess.Messages,
			Turns:          sess.Turns,
			UpdatedAt:      sess.UpdatedAt,
		}
		_ = cm.store.SaveCopilotSession(sessData)
	}
}

// FormatStateMachineCompact 将因果状态机格式化为极紧凑的上下文文本 (严格控制在 100~150 Tokens 预算内)
func FormatStateMachineCompact(sm *model.TroubleshootingStateMachine) string {
	if sm == nil {
		return ""
	}
	var sb strings.Builder
	hasContent := false

	if len(sm.ConfirmedFacts) > 0 {
		hasContent = true
		sb.WriteString("• 已确认事实: ")
		items := make([]string, 0, len(sm.ConfirmedFacts))
		for _, f := range sm.ConfirmedFacts {
			items = append(items, fmt.Sprintf("%s (%s)", f.Claim, f.Evidence))
		}
		sb.WriteString(strings.Join(items, "；") + "\n")
	}

	if len(sm.RuledOutCauses) > 0 {
		hasContent = true
		sb.WriteString("• 已排除项: ")
		items := make([]string, 0, len(sm.RuledOutCauses))
		for _, r := range sm.RuledOutCauses {
			items = append(items, fmt.Sprintf("%s (%s)", r.Claim, r.Evidence))
		}
		sb.WriteString(strings.Join(items, "；") + "\n")
	}

	if len(sm.ActiveHypotheses) > 0 {
		hasContent = true
		sb.WriteString("• 存疑聚焦: ")
		items := make([]string, 0, len(sm.ActiveHypotheses))
		for _, h := range sm.ActiveHypotheses {
			items = append(items, fmt.Sprintf("%s (%s)", h.Claim, h.Evidence))
		}
		sb.WriteString(strings.Join(items, "；") + "\n")
	}

	if len(sm.PendingActions) > 0 {
		hasContent = true
		sb.WriteString("• 待排查动作: ")
		sb.WriteString(strings.Join(sm.PendingActions, "；") + "\n")
	}

	if !hasContent {
		return ""
	}
	return "### 当前排障因果状态机 (物理证据与假设流转)\n" + strings.TrimSpace(sb.String()) + "\n\n"
}

// ConvertMessagesToTurns 将扁平 Messages 重组为具备原子闭环的 Turns 列表
func (cm *CopilotManager) ConvertMessagesToTurns(messages []model.AICopilotMessage) []CopilotTurn {
	turns := make([]CopilotTurn, 0)
	if len(messages) == 0 {
		return turns
	}

	var curUserMsg string
	var curUserTime time.Time
	var reactTraces []string

	for _, m := range messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "user" {
			curUserMsg = m.Content
			curUserTime = m.Timestamp
			reactTraces = nil
		} else if role == "assistant" && curUserMsg != "" {
			tokenEst := GetDefaultTokenSpecManager().EstimateTokens(curUserMsg + m.Content + strings.Join(reactTraces, ""))
			turns = append(turns, CopilotTurn{
				TurnID:          fmt.Sprintf("turn-%d", len(turns)+1),
				UserMessage:     curUserMsg,
				ReActTraces:     reactTraces,
				AssistantAnswer: m.Content,
				EstimatedTokens: tokenEst,
				Timestamp:       curUserTime,
			})
			curUserMsg = ""
			reactTraces = nil
		} else if role == "observation" || role == "thought" || role == "tool" {
			reactTraces = append(reactTraces, m.Content)
		}
	}

	return turns
}

// ConvertTurnsToMessages 将 Turns 列表展开为标准 model.AICopilotMessage 列表
func (cm *CopilotManager) ConvertTurnsToMessages(turns []CopilotTurn) []model.AICopilotMessage {
	msgs := make([]model.AICopilotMessage, 0, len(turns)*2)
	for _, t := range turns {
		msgs = append(msgs, model.AICopilotMessage{
			Role:      "user",
			Content:   t.UserMessage,
			Timestamp: t.Timestamp,
		})
		for _, trace := range t.ReActTraces {
			msgs = append(msgs, model.AICopilotMessage{
				Role:      "assistant",
				Content:   trace,
				Timestamp: t.Timestamp,
			})
		}
		msgs = append(msgs, model.AICopilotMessage{
			Role:      "assistant",
			Content:   t.AssistantAnswer,
			Timestamp: t.Timestamp,
		})
	}
	return msgs
}

// PruneTurns50Percent 以 Turn 为原子粒度进行半折裁剪 (丢弃较旧的前半部分，保障角色交替合法)
func (cm *CopilotManager) PruneTurns50Percent(turns []CopilotTurn) []CopilotTurn {
	n := len(turns)
	if n <= 1 {
		return turns
	}
	keepFrom := n / 2
	if keepFrom <= 0 {
		keepFrom = 1
	}
	return turns[keepFrom:]
}

var (
	physicalLineRegex = regexp.MustCompile(`(?i)(?:#L\d+|line\s+\d+|行\s*\d+)`)
	physicalDevRegex  = regexp.MustCompile(`(?i)(?:osd\.\d+|/dev/[a-zA-Z0-9_\-]+|node-?[a-zA-Z0-9_\-]+|[a-zA-Z0-9_\-]+\.log)`)
)

// AsyncUpdateRollingSummary 异步非阻塞生成/更新带物理证据锚点的滚雪球摘要
func (cm *CopilotManager) AsyncUpdateRollingSummary(username, archiveID, filePath string, turns []CopilotTurn) {
	if len(turns) < 3 {
		return
	}

	ticket, snapshot := cm.captureSession(username, archiveID, filePath)
	if len(snapshot.Turns) == 0 || len(snapshot.Turns) != len(turns) {
		return
	}
	turns = cloneCopilotTurns(turns)
	go func() {
		var excludedItems []string
		var suspectedItems []string

		for _, turn := range turns {
			ans := turn.AssistantAnswer
			lines := strings.Split(ans, "\n")
			for _, line := range lines {
				lineTrim := strings.TrimSpace(line)
				if lineTrim == "" {
					continue
				}

				hasLine := physicalLineRegex.MatchString(lineTrim)
				hasDev := physicalDevRegex.MatchString(lineTrim)

				lower := strings.ToLower(lineTrim)
				isExcluded := strings.Contains(lower, "排除") || strings.Contains(lower, "正常") || strings.Contains(lower, "未发现异常")
				isSuspected := strings.Contains(lower, "存疑") || strings.Contains(lower, "聚焦") || strings.Contains(lower, "异常") || strings.Contains(lower, "慢") || strings.Contains(lower, "timeout") || strings.Contains(lower, "hang") || strings.Contains(lower, "超时")

				if hasLine || hasDev {
					cleanText := strings.TrimLeft(lineTrim, "-*#0123456789. ")
					if len([]rune(cleanText)) > 60 {
						cleanText = string([]rune(cleanText)[:60]) + "..."
					}
					if isExcluded && len(excludedItems) < 4 {
						excludedItems = append(excludedItems, cleanText)
					} else if isSuspected && len(suspectedItems) < 4 {
						suspectedItems = append(suspectedItems, cleanText)
					}
				}
			}
		}

		if len(excludedItems) == 0 && len(suspectedItems) == 0 {
			return
		}

		var sb strings.Builder
		sb.WriteString("【前期排查事实与物理锚点摘要】\n")
		if len(excludedItems) > 0 {
			sb.WriteString("- [已排除]: " + strings.Join(excludedItems, "；") + "\n")
		}
		if len(suspectedItems) > 0 {
			sb.WriteString("- [存疑聚焦]: " + strings.Join(suspectedItems, "；") + "\n")
		}

		summary := strings.TrimSpace(sb.String())
		cm.setSummaryIfCurrent(ticket, username, archiveID, filePath, summary)
	}()
}

// clampCausalAnchors 截断列表并限制每条文本长度在 40 字以内
func clampCausalAnchors(anchors []model.CausalAnchor, maxCount int) []model.CausalAnchor {
	if len(anchors) == 0 {
		return make([]model.CausalAnchor, 0)
	}
	res := make([]model.CausalAnchor, 0, maxCount)
	for _, a := range anchors {
		claim := strings.TrimSpace(a.Claim)
		if len([]rune(claim)) > 40 {
			claim = string([]rune(claim)[:40]) + "..."
		}
		evidence := strings.TrimSpace(a.Evidence)
		if len([]rune(evidence)) > 40 {
			evidence = string([]rune(evidence)[:40]) + "..."
		}
		if claim != "" {
			res = append(res, model.CausalAnchor{Claim: claim, Evidence: evidence})
		}
		if len(res) >= maxCount {
			break
		}
	}
	return res
}

// isAnchorSimilar 判断两条断言是否指代同一故障线索
func isAnchorSimilar(a, b model.CausalAnchor) bool {
	claimA := strings.ToLower(strings.TrimSpace(a.Claim))
	claimB := strings.ToLower(strings.TrimSpace(b.Claim))
	if claimA != "" && (claimA == claimB || strings.Contains(claimA, claimB) || strings.Contains(claimB, claimA)) {
		return true
	}
	eviA := strings.ToLower(strings.TrimSpace(a.Evidence))
	eviB := strings.ToLower(strings.TrimSpace(b.Evidence))
	if eviA != "" && eviA != "已知日志" && eviB != "" && eviB != "已知日志" && (eviA == eviB || strings.Contains(eviA, eviB) || strings.Contains(eviB, eviA)) {
		return true
	}
	return false
}

// extractJSONFromText 从大模型输出文本中提取首尾完整的 JSON 字符串
func extractJSONFromText(text string) string {
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start != -1 && end != -1 && end > start {
		return text[start : end+1]
	}
	return text
}

// heuristicExtractStateMachine 确定性降级规则抽取器 (无外部模型或模型解析失败时的保底策略)
func (cm *CopilotManager) heuristicExtractStateMachine(prevSM *model.TroubleshootingStateMachine, turn CopilotTurn) *model.TroubleshootingStateMachine {
	sm := &model.TroubleshootingStateMachine{
		ConfirmedFacts:   make([]model.CausalAnchor, 0),
		RuledOutCauses:   make([]model.CausalAnchor, 0),
		ActiveHypotheses: make([]model.CausalAnchor, 0),
		PendingActions:   make([]string, 0),
	}
	if prevSM != nil {
		sm.ConfirmedFacts = append(sm.ConfirmedFacts, prevSM.ConfirmedFacts...)
		sm.RuledOutCauses = append(sm.RuledOutCauses, prevSM.RuledOutCauses...)
		sm.ActiveHypotheses = append(sm.ActiveHypotheses, prevSM.ActiveHypotheses...)
		sm.PendingActions = append(sm.PendingActions, prevSM.PendingActions...)
	}

	ans := turn.AssistantAnswer
	sentences := strings.FieldsFunc(ans, func(r rune) bool {
		return r == '\n' || r == '。' || r == ';' || r == '；'
	})
	for _, line := range sentences {
		lineTrim := strings.TrimSpace(line)
		if lineTrim == "" {
			continue
		}
		hasLine := physicalLineRegex.MatchString(lineTrim)
		hasDev := physicalDevRegex.MatchString(lineTrim)
		if !hasLine && !hasDev {
			continue
		}

		lineLoc := physicalLineRegex.FindString(lineTrim)
		devLoc := physicalDevRegex.FindString(lineTrim)
		evidence := devLoc
		if lineLoc != "" {
			if evidence != "" {
				evidence = evidence + "#" + lineLoc
			} else {
				evidence = lineLoc
			}
		}
		if evidence == "" {
			evidence = "已知日志"
		}

		cleanClaim := strings.TrimLeft(lineTrim, "-*#0123456789. ")
		if len([]rune(cleanClaim)) > 30 {
			cleanClaim = string([]rune(cleanClaim)[:30]) + "..."
		}

		lower := strings.ToLower(lineTrim)
		if strings.Contains(lower, "排除") || strings.Contains(lower, "正常") || strings.Contains(lower, "未发现异常") {
			sm.RuledOutCauses = append(sm.RuledOutCauses, model.CausalAnchor{Claim: cleanClaim, Evidence: evidence})
		} else if strings.Contains(lower, "确认为") || strings.Contains(lower, "根因是") || strings.Contains(lower, "证实") || strings.Contains(lower, "确定为") {
			sm.ConfirmedFacts = append(sm.ConfirmedFacts, model.CausalAnchor{Claim: cleanClaim, Evidence: evidence})
		} else if strings.Contains(lower, "存疑") || strings.Contains(lower, "聚焦") || strings.Contains(lower, "怀疑") || strings.Contains(lower, "异常") || strings.Contains(lower, "timeout") {
			sm.ActiveHypotheses = append(sm.ActiveHypotheses, model.CausalAnchor{Claim: cleanClaim, Evidence: evidence})
		}
	}
	return sm
}

// AsyncUpdateTroubleshootingStateMachine 异步提纯故障因果状态机 (零阻塞 TTFT，具备互斥流转与乐观锁冲突静默丢弃)
func (cm *CopilotManager) AsyncUpdateTroubleshootingStateMachine(
	username, archiveID, filePath string,
	client *Client,
	lastTurn CopilotTurn,
) {
	ticket, snapshot := cm.captureSession(username, archiveID, filePath)
	if n := len(snapshot.Turns); n == 0 || lastTurn.TurnID != "" && snapshot.Turns[n-1].TurnID != lastTurn.TurnID {
		return
	}
	prevSM := snapshot.StateMachine
	go func() {
		defer func() {
			if r := recover(); r != nil {
				// 静默兜底，保证后台协程绝对不影响主系统
			}
		}()

		// 1. 获取上一版状态机作为比对基准
		prevJSON := "{}"
		if prevSM != nil {
			if data, err := json.Marshal(prevSM); err == nil {
				prevJSON = string(data)
			}
		}

		// 2. 如果配置了可用的大模型，优先通过轻量请求调用模型执行因果互斥流转
		var nextSM *model.TroubleshootingStateMachine
		if client != nil && client.cfg.IsConfigured() {
			prompt := fmt.Sprintf(`你是一个分布式系统故障排查因果状态机更新器。请根据上轮排查问答，增量更新排障因果状态。

【上一版状态机基准 (JSON)】:
%s

【最新一轮问答】:
运维提问: %s
专家回答: %s

【更新与流转硬约束】:
1. 状态互斥流转：当 active_hypotheses 中的假设被证实或排除时，必须将其从 active_hypotheses 中移除，再移入 confirmed_facts 或 ruled_out_causes，严禁同一条线索同时存在于多个列表中。
2. 物理锚点要求：每一项必须带具体的物理锚点（例如文件名、行号、盘符、实体名，如 "osd.0#L120"、"/dev/sdb#L45"）。若无物理锚点请简要标注来源。
3. 数量硬上限：confirmed_facts 最多 3 条；ruled_out_causes 最多 3 条；active_hypotheses 最多 3 条；pending_actions 最多 2 条。每条文本不超过 40 字。
4. 输出格式：必须只输出严格合法的 JSON 对象，不包含任何 Markdown 格式以外的废话：
{
  "confirmed_facts": [{"claim": "...", "evidence": "..."}],
  "ruled_out_causes": [{"claim": "...", "evidence": "..."}],
  "active_hypotheses": [{"claim": "...", "evidence": "..."}],
  "pending_actions": ["..."]
}`, prevJSON, lastTurn.UserMessage, lastTurn.AssistantAnswer)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			var rawResp strings.Builder
			err := client.StreamChat(ctx, prompt, AssemblyResult{
				SystemPrompt: "你是一个专业的分布式系统因果状态机提纯器，输出严格合法的 JSON 对象。",
			}, func(chunk string) error {
				rawResp.WriteString(chunk)
				return nil
			})

			if err == nil {
				cleanJSON := extractJSONFromText(rawResp.String())
				var parsed model.TroubleshootingStateMachine
				if jErr := json.Unmarshal([]byte(cleanJSON), &parsed); jErr == nil {
					nextSM = &parsed
				}
			}
		}

		// 3. 模型失败或未配置时，走基于物理锚点规则的确定性降级抽取
		if nextSM == nil {
			nextSM = cm.heuristicExtractStateMachine(prevSM, lastTurn)
		}

		if nextSM == nil {
			return
		}

		// 4. 严格执行条数硬上限与互斥防御
		nextSM.ConfirmedFacts = clampCausalAnchors(nextSM.ConfirmedFacts, 3)
		nextSM.RuledOutCauses = clampCausalAnchors(nextSM.RuledOutCauses, 3)

		// 互斥流转兜底：从 active_hypotheses 中彻底剔除已确诊或已排除的线索
		filteredHypotheses := make([]model.CausalAnchor, 0, len(nextSM.ActiveHypotheses))
		for _, h := range nextSM.ActiveHypotheses {
			alreadyDecided := false
			for _, cf := range nextSM.ConfirmedFacts {
				if isAnchorSimilar(h, cf) {
					alreadyDecided = true
					break
				}
			}
			if !alreadyDecided {
				for _, ro := range nextSM.RuledOutCauses {
					if isAnchorSimilar(h, ro) {
						alreadyDecided = true
						break
					}
				}
			}
			if !alreadyDecided {
				filteredHypotheses = append(filteredHypotheses, h)
			}
		}
		nextSM.ActiveHypotheses = clampCausalAnchors(filteredHypotheses, 3)

		if len(nextSM.PendingActions) > 2 {
			nextSM.PendingActions = nextSM.PendingActions[:2]
		}
		for i := range nextSM.PendingActions {
			if len([]rune(nextSM.PendingActions[i])) > 40 {
				nextSM.PendingActions[i] = string([]rune(nextSM.PendingActions[i])[:40]) + "..."
			}
		}

		oldVersion := int64(0)
		if prevSM != nil {
			oldVersion = prevSM.Version
		}
		nextSM.Version = oldVersion + 1
		nextSM.UpdatedAt = time.Now()

		// 5. 保存到会话内存与 Store (版本冲突或异常时静默丢弃，零报错零阻塞)
		cm.setStateIfCurrent(ticket, username, archiveID, filePath, nextSM)
	}()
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

// StreamCopilotChatForUser 发起指定用户与 AI 排障 Copilot 的多轮流式对话 (全量架构归一: 瀑布流水池 + 400 熔断自愈)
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

	if !client.cfg.IsConfigured() {
		return fmt.Errorf("未配置外部大模型服务 (BaseURL)，无法启动 AI Copilot 对话")
	}

	release, acquireErr := cm.acquireConversation(ctx, username, archiveID, "")
	if acquireErr != nil {
		return acquireErr
	}
	defer release()
	ticket, _ := cm.captureSession(username, archiveID, "")
	// 1. 读取归档与诊断报告事实
	report, err := s.GetReport(archiveID)
	if err != nil || report == nil {
		return fmt.Errorf("report not found for archive %s: %w", archiveID, err)
	}

	// 2. Token 规格感知与安全配额计算
	tokenMgr := GetDefaultTokenSpecManager()
	spec := client.resolveModelSpec(ctx)

	maxOutput := client.effectiveOutput()
	contextWindow := spec.ContextWindow
	safeInputBudget := int(float64(contextWindow-maxOutput) * 0.85)
	if safeInputBudget < 1024 {
		safeInputBudget = 1024
	}

	// 3. 读取会话历史 Turns、因果状态机与滚雪球摘要
	pastTurns := cm.GetFileTurns(username, archiveID, "")
	rollingSummary := cm.GetRollingSummary(username, archiveID, "")
	stateMachine := cm.GetStateMachine(username, archiveID, "")
	stateMachineText := FormatStateMachineCompact(stateMachine)

	// 获取归档物理提取根目录 (用于 SRE 探针沙箱寻址)
	extractPath := ""
	if arc, aErr := s.GetArchive(archiveID); aErr == nil && arc != nil {
		extractPath = arc.ExtractPath
	}

	// 4. 瀑布流优先级动态水池装配函数 (全量归档场景：核心事实硬上限配置为 4,000 Tokens)
	const coreFactsHardCap = 4000
	assemblePrompt := func(turns []CopilotTurn, currentTraces []string, step int) (string, []CopilotTurn) {
		copilotSystemPrompt := "你是一位分布式系统专家级 AI 运维排障助手 (AI SRE Copilot)。\n" +
			"你正在与一线运维工程师进行实时多轮排障会话，请严格针对该归档日志的具体诊断事实回答工程师的深入追问。\n\n" +
			"【回答规范与红线】\n" +
			"1. 严谨求实：严禁凭空臆造日志内容或集群状态，必须紧扣提供的诊断报告事实背景。\n" +
			"2. 命令安全防护：凡涉及 CLI 命令，必须明确注明操作风险等级 (只读观测/有状态变更/高危破坏)，并给出预检或回滚建议。\n" +
			"3. 语气干练专业：回答切中要害，逻辑严密，提供深度的机理解释或精准排障建议。\n\n"

		var coreFactsBuilder strings.Builder
		coreFactsBuilder.WriteString("### 当前诊断报告基础事实背景:\n")
		coreFactsBuilder.WriteString(fmt.Sprintf("- 日志归档: `%s` (ID: %s)\n", report.ArchiveName, archiveID))
		coreFactsBuilder.WriteString(fmt.Sprintf("- 规则匹配评分: %d/100（不代表健康）, 规则事件数: %d\n", report.HealthScore, report.TotalEvents))
		if report.AIAnalysis != nil && report.AIAnalysis.RootCause != "" {
			coreFactsBuilder.WriteString(fmt.Sprintf("- 初始确诊根因: %s\n", report.AIAnalysis.RootCause))
		}
		if report.AIAnalysis != nil && report.AIAnalysis.BrokenStage != "" {
			coreFactsBuilder.WriteString(fmt.Sprintf("- 受阻业务流程阶段: %s\n", report.AIAnalysis.BrokenStage))
		}
		if report.TotalEvents == 0 {
			coreFactsBuilder.WriteString("- 未命中高危规则，不表示没有 ERROR/WARN。\n")
		} else if report.SummaryText != "" {
			coreFactsBuilder.WriteString(fmt.Sprintf("- 摘要: %s\n", report.SummaryText))
		}
		coreFactsBuilder.WriteString("\n规则零命中不等于系统健康。以下是有界采样的原始异常模式，不代表全量计数。\n")
		for i, pattern := range report.ObservedPatterns {
			if i >= 20 {
				break
			}
			level := strings.ToUpper(pattern.Level)
			if level == "INFO" || level == "DEBUG" || level == "TRACE" {
				continue
			}
			sample := []rune(pattern.Sample)
			if len(sample) > 400 {
				sample = sample[:400]
			}
			coreFactsBuilder.WriteString(fmt.Sprintf("- %s 采样计数=%d %s:L%d 原文=%s\n", level, pattern.Count, pattern.SampleFile, pattern.SampleLine, string(sample)))
		}

		coreFactsText := coreFactsBuilder.String()
		if tokenMgr.EstimateTokens(coreFactsText) > coreFactsHardCap {
			coreFactsText = tokenMgr.TruncateText(coreFactsText, coreFactsHardCap)
		}
		coreCost := tokenMgr.EstimateTokens(copilotSystemPrompt + coreFactsText)

		// 即时意图区
		curQuestionCost := tokenMgr.EstimateTokens(trimmedUserMsg)
		var immediateTurn *CopilotTurn
		var olderTurns []CopilotTurn
		if len(turns) > 0 {
			immediateTurn = &turns[len(turns)-1]
			olderTurns = turns[:len(turns)-1]
		}
		immediateCost := curQuestionCost
		if immediateTurn != nil {
			if immediateTurn.EstimatedTokens <= 0 {
				immediateTurn.EstimatedTokens = tokenMgr.EstimateTokens(immediateTurn.UserMessage + immediateTurn.AssistantAnswer + strings.Join(immediateTurn.ReActTraces, ""))
			}
			immediateCost += immediateTurn.EstimatedTokens
		}

		// 历史对话动态水池
		historyBudget := safeInputBudget - coreCost - immediateCost - tokenMgr.EstimateTokens(strings.Join(currentTraces, "\n"))
		historyBudget -= tokenMgr.EstimateTokens(renderSREToolsPrompt(ctx, step < 3))
		if stateMachineText != "" {
			historyBudget -= tokenMgr.EstimateTokens(stateMachineText)
		} else if rollingSummary != "" {
			historyBudget -= tokenMgr.EstimateTokens(rollingSummary)
		}
		if historyBudget < 0 {
			historyBudget = 0
		}

		var packedTurns []CopilotTurn
		truncatedOlder := false
		for i := len(olderTurns) - 1; i >= 0; i-- {
			turn := olderTurns[i]
			cost := turn.EstimatedTokens
			if cost <= 0 {
				cost = tokenMgr.EstimateTokens(turn.UserMessage + turn.AssistantAnswer + strings.Join(turn.ReActTraces, ""))
				turn.EstimatedTokens = cost
			}
			if cost <= historyBudget {
				packedTurns = append([]CopilotTurn{turn}, packedTurns...)
				historyBudget -= cost
			} else {
				truncatedOlder = true
				break
			}
		}

		if immediateTurn != nil {
			packedTurns = append(packedTurns, *immediateTurn)
		}

		// 拼装最终 Prompt
		var sb strings.Builder
		sb.WriteString(copilotSystemPrompt)
		sb.WriteString(coreFactsText)

		// 注入因果状态机 (控制在 100~150 Tokens 预算内)
		if stateMachineText != "" {
			sb.WriteString(stateMachineText)
		} else if rollingSummary != "" {
			sb.WriteString("### 前期排查已确认事实与物理证据锚点\n")
			sb.WriteString(rollingSummary)
			sb.WriteString("\n\n")
		}

		// 注入 SRE 工具箱协议说明 (若达到第 3 步则彻底移除 Tools 协议，引导输出最终结论)
		if extractPath != "" || investigationPrompt(ctx) != "" {
			if step < 3 {
				sb.WriteString(renderSREToolsPrompt(ctx, true))
			} else {
				sb.WriteString(renderSREToolsPrompt(ctx, false))
				sb.WriteString("\n【系统终局指令】已达到最大连续探针查证步数（3步）。请立即停止调用工具（严禁输出 Action），直接基于上述所有排查上下文与探针证据，输出最终清晰严谨的排查结论与处置方案。\n\n")
			}
		}

		if len(packedTurns) > 0 {
			sb.WriteString("### 此前的排障问答上下文:\n")
			if truncatedOlder {
				sb.WriteString("> *[更早之前的排障问答因上下文限制已自动平滑收起]*\n\n")
			}
			for _, t := range packedTurns {
				sb.WriteString(fmt.Sprintf("- **运维工程师**: %s\n", t.UserMessage))
				for _, tr := range t.ReActTraces {
					sb.WriteString(fmt.Sprintf("  > *[ReAct 轨迹]*: %s\n", tr))
				}
				sb.WriteString(fmt.Sprintf("- **AI Copilot**: %s\n", t.AssistantAnswer))
			}
			sb.WriteString("\n")
		}

		sb.WriteString(fmt.Sprintf("### 运维工程师当前最新追问:\n%s\n\n", trimmedUserMsg))

		if len(currentTraces) > 0 {
			sb.WriteString("### 本轮排查中已执行的 SRE 探针查证轨迹与事实:\n")
			for _, tr := range currentTraces {
				sb.WriteString(tr + "\n\n")
			}
		}

		sb.WriteString("### 你的回答要求:\n")
		sb.WriteString("1. 紧扣本次日志事实与排障上下文，明确给出严谨的机理解释或 CLI 命令。\n")
		sb.WriteString("2. 若提供 CLI 命令，需明确标注安全风险与预检参数。\n")
		sb.WriteString("3. 语气专业、干练、清晰。\n")

		return sb.String(), packedTurns
	}

	// 5. 调用外部大模型，驱动 ReAct 探针交互循环 (最多 3 步) 与 400 Context Exceeded 熔断自愈
	asm := AssemblyResult{SystemPrompt: "你是一位分布式系统专家级 AI 运维排障助手 (AI SRE Copilot)。直接回答最新追问，依据会话证据，不要重复生成固定格式的 RCA。"}

	var usedTurns []CopilotTurn
	var currentStep int

	invoker := func(ctx context.Context, system, prompt string) (string, error) {
		var roundOutput strings.Builder
		streamWrapper := func(chunk string) error {
			roundOutput.WriteString(chunk)
			if currentStep == 3 || isDirectAnswerStream(roundOutput.String()) {
				return onChunk(chunk)
			}
			return nil
		}

		err = client.StreamChat(ctx, prompt, asm, streamWrapper)
		if err != nil {
			errStr := err.Error()
			isContextExceeded := IsContextExceeded(err)

			if isContextExceeded && len(usedTurns) > 0 {
				if learnedLimit, ok := client.learnModelContext(errStr); ok {
					safeInputBudget = int(float64(learnedLimit-maxOutput) * 0.85)
				}
				prunedTurns := cm.PruneTurns50Percent(usedTurns)
				if len(prunedTurns) < len(usedTurns) {
					roundOutput.Reset()
					retryPrompt, _ := assemblePrompt(prunedTurns, nil, currentStep)
					_ = onChunk("> ⚠️ *[上下文自愈提示] 检测到全量排障历史超出模型限制，已自动为您优化早期历史并继续分析。*\n\n")
					err = client.StreamChat(ctx, retryPrompt, asm, streamWrapper)
				} else if len(usedTurns) == 1 {
					safeInputBudget = int(float64(safeInputBudget) * 0.7)
					roundOutput.Reset()
					retryPrompt, _ := assemblePrompt(usedTurns, nil, currentStep)
					err = client.StreamChat(ctx, retryPrompt, asm, streamWrapper)
				}
			}
		}

		if err != nil {
			return "", fmt.Errorf("AI Copilot 外部大模型交互失败: %w", err)
		}
		return roundOutput.String(), nil
	}

	toolExec := func(ctx context.Context, call react.ToolCall) react.ToolOutcome {
		if extractPath == "" && investigationPrompt(ctx) == "" {
			return react.ToolOutcome{Name: call.Name, Err: errors.New("tool execution not authorized")}
		}
		_ = onChunk(fmt.Sprintf("> 🔍 *[SRE 探针执行: `%s`]*\n\n", call.Name))
		obs := ExecuteSRETool(ctx, extractPath, report, call.Name, call.InputRaw)
		return react.ToolOutcome{
			Name:       call.Name,
			InputRaw:   call.InputRaw,
			Output:     []byte(obs),
			OutputText: obs,
		}
	}

	engine := react.NewEngine()
	runRes, err := engine.Run(ctx, react.RunRequest{
		SystemPrompt: asm.SystemPrompt,
		BasePrompt:   trimmedUserMsg,
		SliceLimit:   3,
		Codec:        &copilotCodec{currentStep: &currentStep, maxSteps: 3},
		GeneratePrompt: func(base string, traces []string, step int) string {
			p, uTurns := assemblePrompt(pastTurns, traces, step)
			usedTurns = uTurns
			return p
		},
		ModelInvoker: invoker,
		ToolExecutor: toolExec,
		EventSink:    copilotStepSink{step: &currentStep},
	})
	if err != nil {
		return err
	}

	var reactTraces []string
	var fullAnswer string
	if runRes != nil {
		reactTraces = runRes.Traces
		if runRes.FinalStep != nil {
			fullAnswer = extractFinalReport(runRes.FinalStep.Raw)
			if !isDirectAnswerStream(runRes.FinalStep.Raw) {
				_ = onChunk(fullAnswer)
			}
		}
	}

	// 6. 追加原子 Turn 到会话状态机并持久化，异步更新因果状态机与滚雪球摘要
	fullAnswer = strings.TrimSpace(fullAnswer)
	if fullAnswer != "" {
		newTurn := CopilotTurn{
			TurnID:          fmt.Sprintf("turn-%d", time.Now().UnixNano()),
			UserMessage:     trimmedUserMsg,
			ReActTraces:     reactTraces,
			AssistantAnswer: fullAnswer,
			EstimatedTokens: tokenMgr.EstimateTokens(trimmedUserMsg + fullAnswer + strings.Join(reactTraces, "")),
			Timestamp:       time.Now(),
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !cm.appendTurnIfCurrent(ticket, username, archiveID, "", newTurn) {
			return nil
		}
		allTurns := cm.GetFileTurns(username, archiveID, "")
		cm.AsyncUpdateTroubleshootingStateMachine(username, archiveID, "", client, newTurn)
		cm.AsyncUpdateRollingSummary(username, archiveID, "", allTurns)
	}

	return nil
}

type copilotStepSink struct {
	react.NopEventSink
	step *int
}

func (s copilotStepSink) OnStepStart(step int) {
	if s.step != nil {
		*(s.step) = step + 1
	}
}

type copilotCodec struct {
	react.HybridReActCodec
	currentStep *int
	maxSteps    int
}

func (c *copilotCodec) Decode(raw string) (*react.ParsedStep, error) {
	if c.currentStep != nil && *c.currentStep >= c.maxSteps {
		clean := extractFinalReport(raw)
		return &react.ParsedStep{
			IsFinal:   true,
			Raw:       raw,
			FinalText: clean,
			ResultFinding: &model.DiagnosisFinding{
				Summary: clean,
				Report:  clean,
			},
		}, nil
	}
	return c.HybridReActCodec.Decode(raw)
}

func isDirectAnswerStream(s string) bool {
	if len(s) > 120 && !reactActionRegex.MatchString(s) {
		return true
	}
	return isFinalAnswer(s)
}

func extractParamInput(s string) string {
	if m := reactActionInputRegex.FindStringSubmatch(s); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	idx := strings.Index(s, "Action Input:")
	if idx >= 0 {
		sub := strings.TrimSpace(s[idx+len("Action Input:"):])
		if end := strings.Index(sub, "\n"); end >= 0 {
			return strings.TrimSpace(sub[:end])
		}
		return sub
	}
	return "{}"
}

func extractParamThought(s string) string {
	if m := reactThoughtRegex.FindStringSubmatch(s); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ExportMarkdownReport 将指定排障会话格式化导出为标准 Markdown 故障复盘排查报告 (开头包含【故障排查复盘摘要卡片】)
func (cm *CopilotManager) ExportMarkdownReport(username, archiveID, filePath string, report *model.DiagnosisReport) string {
	var sb strings.Builder

	title := "分布式存储集群归档排障与 AI 复盘分析报告"
	targetName := archiveID
	if filePath != "" {
		title = fmt.Sprintf("单文件 `%s` AI 深度推演与排障复盘报告", filePath)
		targetName = fmt.Sprintf("%s (%s)", filePath, archiveID)
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	sb.WriteString(fmt.Sprintf("# 🛠️ %s\n\n", title))
	sb.WriteString(fmt.Sprintf("> **复盘导出时间**: `%s` | **操作专家**: `%s` | **诊断目标**: `%s`\n\n", nowStr, username, targetName))

	// 1. 【故障排查复盘摘要卡片】 (直接提纯因果事实与物理锚点，便于一线复盘)
	sb.WriteString("## 📋 【故障排查复盘摘要卡片】\n\n")
	sb.WriteString("| 评估维度 | 智能推演结论与物理证据锚点 |\n")
	sb.WriteString("| :--- | :--- |\n")
	if report != nil && filePath == "" {
		sb.WriteString(fmt.Sprintf("| **归档规则匹配** | 规则匹配评分（不代表健康）: `%d/100`，关联异常事件: `%d` 件 |\n", report.HealthScore, report.TotalEvents))
		if report.AIAnalysis != nil && report.AIAnalysis.RootCause != "" {
			sb.WriteString(fmt.Sprintf("| **历史 AI 根因推测 (RCA，需核验)** | %s (置信度: `%.0f%%`) |\n", report.AIAnalysis.RootCause, report.AIAnalysis.Confidence*100))
		}
		if report.AIAnalysis != nil && report.AIAnalysis.BrokenStage != "" {
			sb.WriteString(fmt.Sprintf("| **受阻核心业务流程** | `%s` |\n", report.AIAnalysis.BrokenStage))
		}
	}

	if filePath != "" {
		sb.WriteString("| **诊断范围** | 仅当前文件的对话与证据；归档评分及归档 AI 推测不作为单文件结论。 |\n")
	}

	// 优先从因果状态机渲染高密度物理锚点，若无则回退滚雪球摘要
	sm := cm.GetStateMachine(username, archiveID, filePath)
	if sm != nil && (len(sm.ConfirmedFacts) > 0 || len(sm.RuledOutCauses) > 0 || len(sm.ActiveHypotheses) > 0) {
		if len(sm.ConfirmedFacts) > 0 {
			items := make([]string, 0, len(sm.ConfirmedFacts))
			for _, f := range sm.ConfirmedFacts {
				items = append(items, fmt.Sprintf("%s (`%s`)", f.Claim, f.Evidence))
			}
			sb.WriteString(fmt.Sprintf("| **✅ 已确认客观事实** | %s |\n", strings.Join(items, "；")))
		}
		if len(sm.RuledOutCauses) > 0 {
			items := make([]string, 0, len(sm.RuledOutCauses))
			for _, r := range sm.RuledOutCauses {
				items = append(items, fmt.Sprintf("%s (`%s`)", r.Claim, r.Evidence))
			}
			sb.WriteString(fmt.Sprintf("| **🛡️ 已排查排除项** | %s |\n", strings.Join(items, "；")))
		}
		if len(sm.ActiveHypotheses) > 0 {
			items := make([]string, 0, len(sm.ActiveHypotheses))
			for _, h := range sm.ActiveHypotheses {
				items = append(items, fmt.Sprintf("%s (`%s`)", h.Claim, h.Evidence))
			}
			sb.WriteString(fmt.Sprintf("| **🔍 存疑/待证聚焦** | %s |\n", strings.Join(items, "；")))
		}
		if len(sm.PendingActions) > 0 {
			sb.WriteString(fmt.Sprintf("| **📋 建议后续操作** | %s |\n", strings.Join(sm.PendingActions, "；")))
		}
	} else if rollingSummary := cm.GetRollingSummary(username, archiveID, filePath); rollingSummary != "" {
		summaryLines := strings.Split(rollingSummary, "\n")
		for _, line := range summaryLines {
			lineTrim := strings.TrimSpace(line)
			if strings.HasPrefix(lineTrim, "- [已排除]:") {
				sb.WriteString(fmt.Sprintf("| **已排查排除假设** | %s |\n", strings.TrimPrefix(lineTrim, "- [已排除]: ")))
			} else if strings.HasPrefix(lineTrim, "- [存疑聚焦]:") {
				sb.WriteString(fmt.Sprintf("| **重点存疑聚焦** | %s |\n", strings.TrimPrefix(lineTrim, "- [存疑聚焦]: ")))
			}
		}
	} else {
		sb.WriteString("| **排查证据沉淀** | 暂无自动提取的因果状态机证据 |\n")
	}
	sb.WriteString("\n---\n\n")

	// 2. 详细多轮排障追问流水 (Turn by Turn 闭环呈现)
	turns := cm.GetFileTurns(username, archiveID, filePath)
	sb.WriteString("## 💬 【详细排障交互与推演流 (Turn-by-Turn)】\n\n")
	if len(turns) == 0 {
		sb.WriteString("> *注：当前排障会话暂无交互问答记录。*\n\n")
	} else {
		for i, t := range turns {
			timeStr := t.Timestamp.Format("15:04:05")
			sb.WriteString(fmt.Sprintf("### 🔹 第 %d 轮排障推演 (`%s`)\n\n", i+1, timeStr))
			sb.WriteString(fmt.Sprintf("**👤 运维工程师**:\n> %s\n\n", t.UserMessage))
			for _, tr := range t.ReActTraces {
				sb.WriteString(fmt.Sprintf("**🔍 ReAct 查证轨迹**:\n```\n%s\n```\n\n", tr))
			}
			sb.WriteString(fmt.Sprintf("**🤖 AI Copilot 专家**:\n%s\n\n", t.AssistantAnswer))
		}
	}

	sb.WriteString("---\n\n")

	// 3. 推荐执行的 CLI 处置与恢复建议
	if report != nil && len(report.AIAnalysis.SuggestedActions) > 0 {
		sb.WriteString("## 🛠️ 【推荐执行的 CLI 处置与恢复建议】\n\n")
		for _, act := range report.AIAnalysis.SuggestedActions {
			sb.WriteString(fmt.Sprintf("#### %s (风险等级: `%s`)\n", act.Title, act.RiskLevel))
			sb.WriteString(fmt.Sprintf("%s\n\n", act.Description))
			if act.Command != "" {
				sb.WriteString(fmt.Sprintf("```bash\n%s\n```\n\n", act.Command))
			}
		}
	}

	return sb.String()
}
