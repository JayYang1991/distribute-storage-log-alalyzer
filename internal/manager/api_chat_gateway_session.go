package manager

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const (
	chatSessionMaxHotTurns     = 8
	maxChatSessionTurnTextRune = 1000
	maxChatRollingSummaryRunes = 1600
	chatSessionCompactTimeout  = 20 * time.Second
)

func shouldSkipChatSessionAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "ignored", "help", "session_reset", "denied", "executor_pending":
		return true
	default:
		return false
	}
}

func (s *Server) recordChatSessionTurn(req model.ChatInboundRequest, userText string, resp model.ChatInboundResponse, toolsUsed []string) {
	if s.store == nil || strings.TrimSpace(req.GroupID) == "" || resp.Ignored || resp.Deduplicated {
		return
	}
	if shouldSkipChatSessionAction(resp.Action) {
		return
	}
	uText := truncateChatText(sanitizeChatTextForLLM(userText), maxChatSessionTurnTextRune)
	aText := truncateChatText(sanitizeChatTextForLLM(resp.ReplyText), maxChatSessionTurnTextRune)
	if uText == "" && aText == "" && resp.JobID == "" && resp.PipelineID == "" && len(resp.ArchiveIDs) == 0 {
		return
	}

	arcID := ""
	if len(resp.ArchiveIDs) > 0 {
		arcID = strings.TrimSpace(resp.ArchiveIDs[0])
	}
	if arcID == "" {
		for _, att := range req.Attachments {
			if id := strings.TrimSpace(att.ArchiveID); id != "" {
				arcID = id
				break
			}
		}
	}

	sessKey := store.ChatSessionKey(req.Channel, req.GroupID, req.ThreadID)
	unlock := s.chatSessionMu.Lock(sessKey)
	sess, err := s.store.GetChatSession(req.Channel, req.GroupID, req.ThreadID)
	if err != nil {
		unlock()
		log.Printf("[ChatSession] load failed key=%s err=%v", sessKey, err)
		return
	}
	if sess == nil {
		sess = &model.ChatSessionState{
			SessionKey: sessKey,
			Channel:    normalizeChatChannel(req.Channel),
			GroupID:    strings.TrimSpace(req.GroupID),
			ThreadID:   strings.TrimSpace(req.ThreadID),
		}
	}
	if arcID != "" {
		sess.ActiveArchiveID = arcID
	}
	if id := strings.TrimSpace(resp.JobID); id != "" {
		sess.ActiveJobID = id
	}
	if id := strings.TrimSpace(resp.PipelineID); id != "" {
		sess.ActivePipelineID = id
	}

	now := time.Now().UTC()
	turn := model.ChatSessionTurn{
		TurnID:           diagnosis.ID("cturn-"),
		MessageID:        strings.TrimSpace(req.MessageID),
		ReplyToMessageID: strings.TrimSpace(req.ReplyToMessageID),
		SenderID:         strings.TrimSpace(req.SenderID),
		SenderName:       strings.TrimSpace(req.SenderName),
		UserText:         uText,
		AssistantText:    aText,
		Action:           strings.TrimSpace(resp.Action),
		ToolsUsed:        dedupNonEmptyStrings(toolsUsed),
		ArchiveID:        arcID,
		JobID:            strings.TrimSpace(resp.JobID),
		PipelineID:       strings.TrimSpace(resp.PipelineID),
		CreatedAt:        now,
	}
	sess.Turns = append(sess.Turns, turn)

	var evicted []model.ChatSessionTurn
	var prevSummary string
	var expectedResetAt time.Time
	if len(sess.Turns) > chatSessionMaxHotTurns {
		overflow := len(sess.Turns) - chatSessionMaxHotTurns
		evicted = append([]model.ChatSessionTurn(nil), sess.Turns[:overflow]...)
		prevSummary = sess.RollingSummary
		expectedResetAt = sess.ResetAt
		sess.RollingSummary = appendDeterministicRollingSummary(sess.RollingSummary, evicted)
		sess.CompactedTurns += overflow
		sess.Turns = append([]model.ChatSessionTurn(nil), sess.Turns[overflow:]...)
	}

	if err := s.store.SaveChatSession(sess); err != nil {
		log.Printf("[ChatSession] save failed key=%s err=%v", sessKey, err)
	}
	unlock()

	if len(evicted) > 0 {
		s.triggerAsyncChatSessionCompaction(req.Channel, req.GroupID, req.ThreadID, req.SenderID, prevSummary, evicted, expectedResetAt)
	}
}

func (s *Server) recordChatSessionOutbound(channel, groupID, threadID, title, text, jobID, pipelineID, archiveID string) {
	if s.store == nil || strings.TrimSpace(groupID) == "" {
		return
	}
	body := strings.TrimSpace(text)
	t := strings.TrimSpace(title)
	if t != "" && !strings.HasPrefix(body, t) {
		if body != "" {
			body = t + "\n" + body
		} else {
			body = t
		}
	}
	aText := truncateChatText(sanitizeChatTextForLLM(body), maxChatSessionTurnTextRune)
	if aText == "" && strings.TrimSpace(jobID) == "" && strings.TrimSpace(pipelineID) == "" {
		return
	}

	sessKey := store.ChatSessionKey(channel, groupID, threadID)
	unlock := s.chatSessionMu.Lock(sessKey)
	sess, err := s.store.GetChatSession(channel, groupID, threadID)
	if err != nil {
		unlock()
		log.Printf("[ChatSession] load outbound failed key=%s err=%v", sessKey, err)
		return
	}
	if sess == nil {
		sess = &model.ChatSessionState{
			SessionKey: sessKey,
			Channel:    normalizeChatChannel(channel),
			GroupID:    strings.TrimSpace(groupID),
			ThreadID:   strings.TrimSpace(threadID),
		}
	}
	if id := strings.TrimSpace(archiveID); id != "" {
		sess.ActiveArchiveID = id
	}
	if id := strings.TrimSpace(jobID); id != "" {
		sess.ActiveJobID = id
	}
	if id := strings.TrimSpace(pipelineID); id != "" {
		sess.ActivePipelineID = id
	}
	sess.Turns = append(sess.Turns, model.ChatSessionTurn{
		TurnID:        diagnosis.ID("cturn-"),
		AssistantText: aText,
		Action:        "outbound_event",
		ArchiveID:     strings.TrimSpace(archiveID),
		JobID:         strings.TrimSpace(jobID),
		PipelineID:    strings.TrimSpace(pipelineID),
		CreatedAt:     time.Now().UTC(),
	})

	var evicted []model.ChatSessionTurn
	var prevSummary string
	var expectedResetAt time.Time
	if len(sess.Turns) > chatSessionMaxHotTurns {
		overflow := len(sess.Turns) - chatSessionMaxHotTurns
		evicted = append([]model.ChatSessionTurn(nil), sess.Turns[:overflow]...)
		prevSummary = sess.RollingSummary
		expectedResetAt = sess.ResetAt
		sess.RollingSummary = appendDeterministicRollingSummary(sess.RollingSummary, evicted)
		sess.CompactedTurns += overflow
		sess.Turns = append([]model.ChatSessionTurn(nil), sess.Turns[overflow:]...)
	}

	if err := s.store.SaveChatSession(sess); err != nil {
		log.Printf("[ChatSession] save outbound failed key=%s err=%v", sessKey, err)
	}
	unlock()

	if len(evicted) > 0 {
		s.triggerAsyncChatSessionCompaction(channel, groupID, threadID, "", prevSummary, evicted, expectedResetAt)
	}
}

func (s *Server) handleChatSessionReset(u *model.User, req model.ChatInboundRequest) model.ChatInboundResponse {
	if s.store == nil {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "会话存储不可用，无法重置上下文。",
			MentionUserIDs: []string{req.SenderID},
		}
	}
	sessKey := store.ChatSessionKey(req.Channel, req.GroupID, req.ThreadID)
	unlock := s.chatSessionMu.Lock(sessKey)
	_, err := s.store.ResetChatSession(req.Channel, req.GroupID, req.ThreadID)
	unlock()
	if err != nil {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "重置会话记忆失败：" + err.Error(),
			MentionUserIDs: []string{req.SenderID},
		}
	}
	scope := "当前会话"
	if strings.TrimSpace(req.ThreadID) != "" {
		scope = fmt.Sprintf("当前话题 (%s)", strings.TrimSpace(req.ThreadID))
	}
	_ = u
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "session_reset",
		ReplyText:      fmt.Sprintf("🆕 已开启新话题并清空%s的对话记忆与活跃上下文指针（历史日志归档与诊断任务均已保留，不会被删除）。", scope),
		MentionUserIDs: []string{req.SenderID},
	}
}

func isChatSessionResetIntent(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	for _, kw := range []string{
		"忘掉之前的对话",
		"忘记之前的对话",
		"清空会话记忆",
		"清空对话记忆",
		"清空聊天记忆",
		"清空记忆",
		"清除会话记忆",
		"开启新话题",
		"开个新话题",
		"重新开始话题",
		"重置上下文",
		"重置会话",
		"重置对话",
		"reset session",
		"new topic",
		"clear memory",
	} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

func appendDeterministicRollingSummary(prev string, evicted []model.ChatSessionTurn) string {
	var lines []string
	if p := strings.TrimSpace(prev); p != "" {
		lines = append(lines, p)
	}
	for _, tr := range evicted {
		var tags []string
		if tr.ArchiveID != "" {
			tags = append(tags, "归档:"+tr.ArchiveID)
		}
		if tr.JobID != "" {
			tags = append(tags, "任务:"+tr.JobID)
		}
		if tr.PipelineID != "" {
			tags = append(tags, "流水线:"+tr.PipelineID)
		}
		parts := []string{}
		if tr.UserText != "" {
			who := firstNonEmpty(tr.SenderName, tr.SenderID, "用户")
			parts = append(parts, fmt.Sprintf("%s: %s", who, truncateChatText(tr.UserText, 120)))
		}
		if tr.AssistantText != "" {
			parts = append(parts, "助理: "+truncateChatText(tr.AssistantText, 140))
		}
		if len(parts) == 0 && len(tags) == 0 {
			continue
		}
		line := strings.Join(parts, " => ")
		if len(tags) > 0 {
			if line != "" {
				line += " [" + strings.Join(tags, ", ") + "]"
			} else {
				line = "[" + strings.Join(tags, ", ") + "]"
			}
		}
		lines = append(lines, "- "+line)
	}
	joined := strings.Join(lines, "\n")
	runes := []rune(joined)
	if len(runes) > maxChatRollingSummaryRunes {
		joined = "…\n" + string(runes[len(runes)-(maxChatRollingSummaryRunes-2):])
	}
	return strings.TrimSpace(joined)
}

func (s *Server) triggerAsyncChatSessionCompaction(channel, groupID, threadID, username, prevSummary string, evicted []model.ChatSessionTurn, expectedResetAt time.Time) {
	if s.store == nil || len(evicted) == 0 {
		return
	}
	if s.chatSessionCompactor == nil && s.aiSvc == nil {
		return
	}
	sessKey := store.ChatSessionKey(channel, groupID, threadID)
	s.chatSessionCompactingMu.Lock()
	if s.chatSessionCompacting == nil {
		s.chatSessionCompacting = make(map[string]bool)
	}
	if s.chatSessionCompacting[sessKey] {
		s.chatSessionCompactingMu.Unlock()
		return
	}
	s.chatSessionCompacting[sessKey] = true
	s.chatSessionCompactingMu.Unlock()

	model.SafeGo("ChatSessionCompact", func() {
		defer func() {
			s.chatSessionCompactingMu.Lock()
			delete(s.chatSessionCompacting, sessKey)
			s.chatSessionCompactingMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(s.ServerContext(), chatSessionCompactTimeout)
		defer cancel()

		var refined string
		var err error
		if s.chatSessionCompactor != nil {
			refined, err = s.chatSessionCompactor(ctx, username, prevSummary, evicted)
		} else {
			refined, err = s.compactChatSessionWithLLM(ctx, username, prevSummary, evicted)
		}
		if err != nil || strings.TrimSpace(refined) == "" {
			if err != nil {
				log.Printf("[ChatSession] async compaction failed key=%s err=%v", sessKey, err)
			}
			return
		}
		refined = truncateChatText(sanitizeChatTextForLLM(refined), maxChatRollingSummaryRunes)

		unlock := s.chatSessionMu.Lock(sessKey)
		defer unlock()
		cur, gErr := s.store.GetChatSession(channel, groupID, threadID)
		if gErr != nil || cur == nil {
			return
		}
		// Abort if the session was reset while compaction was running so /new is never resurrected.
		if !cur.ResetAt.Equal(expectedResetAt) {
			return
		}
		cur.RollingSummary = refined
		if sErr := s.store.SaveChatSession(cur); sErr != nil {
			log.Printf("[ChatSession] save compacted summary failed key=%s err=%v", sessKey, sErr)
		}
	})
}

func (s *Server) compactChatSessionWithLLM(ctx context.Context, username, prevSummary string, evicted []model.ChatSessionTurn) (string, error) {
	if s.aiSvc == nil {
		return "", nil
	}
	sys := "你是 IM 会话记忆压缩器。请将已有摘要与新增历史轮次合并为简洁的中文要点摘要（不超过 600 字），务必原样保留所有 archive_id、job_id、pipeline_id、节点 IP/名、关键故障现象、已确认结论和未决问题，严禁编造任何未出现的信息。"
	var sb strings.Builder
	if strings.TrimSpace(prevSummary) != "" {
		sb.WriteString("【已有摘要】\n")
		sb.WriteString(prevSummary)
		sb.WriteString("\n\n")
	}
	sb.WriteString("【待压缩的历史轮次】\n")
	for _, tr := range evicted {
		var meta []string
		if tr.ArchiveID != "" {
			meta = append(meta, "archive="+tr.ArchiveID)
		}
		if tr.JobID != "" {
			meta = append(meta, "job="+tr.JobID)
		}
		if tr.PipelineID != "" {
			meta = append(meta, "pipeline="+tr.PipelineID)
		}
		if len(meta) > 0 {
			sb.WriteString("[" + strings.Join(meta, " ") + "] ")
		}
		if tr.UserText != "" {
			sb.WriteString(firstNonEmpty(tr.SenderName, tr.SenderID, "用户") + ": " + tr.UserText + "\n")
		}
		if tr.AssistantText != "" {
			sb.WriteString("助理: " + tr.AssistantText + "\n")
		}
	}
	out, _, err := s.aiSvc.CompleteDiagnosis(ctx, username, sys, sb.String())
	return strings.TrimSpace(out), err
}

func (s *Server) recordChatSessionTaskList(channel, groupID, threadID string, entries []model.ChatTaskListEntry) {
	if s.store == nil || strings.TrimSpace(groupID) == "" || len(entries) == 0 {
		return
	}
	const maxListed = 20
	now := time.Now().UTC()
	cleaned := make([]model.ChatTaskListEntry, 0, len(entries))
	for _, e := range entries {
		jid := strings.TrimSpace(e.JobID)
		if jid == "" {
			continue
		}
		listedAt := e.ListedAt
		if listedAt.IsZero() {
			listedAt = now
		}
		idx := e.Index
		if idx <= 0 {
			idx = len(cleaned) + 1
		}
		cleaned = append(cleaned, model.ChatTaskListEntry{
			Index:    idx,
			JobID:    jid,
			Title:    truncateChatText(strings.TrimSpace(e.Title), 60),
			Kind:     strings.TrimSpace(e.Kind),
			Status:   strings.TrimSpace(e.Status),
			ListedAt: listedAt,
		})
		if len(cleaned) >= maxListed {
			break
		}
	}
	if len(cleaned) == 0 {
		return
	}
	sessKey := store.ChatSessionKey(channel, groupID, threadID)
	unlock := s.chatSessionMu.Lock(sessKey)
	defer unlock()
	sess, err := s.store.GetChatSession(channel, groupID, threadID)
	if err != nil {
		log.Printf("[ChatSession] load for task list failed key=%s err=%v", sessKey, err)
		return
	}
	if sess == nil {
		sess = &model.ChatSessionState{
			SessionKey: sessKey,
			Channel:    normalizeChatChannel(channel),
			GroupID:    strings.TrimSpace(groupID),
			ThreadID:   strings.TrimSpace(threadID),
		}
	}
	sess.LastListedTasks = cleaned
	if err := s.store.SaveChatSession(sess); err != nil {
		log.Printf("[ChatSession] save task list failed key=%s err=%v", sessKey, err)
	}
}

func formatChatSessionMemoryBlock(sess *model.ChatSessionState) string {
	if sess == nil {
		return ""
	}
	var lines []string
	if sess.ActiveArchiveID != "" {
		lines = append(lines, "- 当前活跃归档："+sess.ActiveArchiveID)
	}
	if sess.ActiveJobID != "" {
		lines = append(lines, "- 当前活跃诊断任务："+sess.ActiveJobID)
	}
	if sess.ActivePipelineID != "" {
		lines = append(lines, "- 当前活跃流水线："+sess.ActivePipelineID)
	}
	if len(sess.LastListedTasks) > 0 {
		lines = append(lines, "- 最近展示的任务编号表（用户按编号操作时请直接映射为真实 job_id）：")
		limit := len(sess.LastListedTasks)
		if limit > 10 {
			limit = 10
		}
		for i := 0; i < limit; i++ {
			e := sess.LastListedTasks[i]
			statusPart := ""
			if e.Status != "" {
				statusPart = " [" + e.Status + "]"
			}
			titlePart := ""
			if e.Title != "" {
				titlePart = " " + e.Title
			}
			lines = append(lines, fmt.Sprintf("  %d. %s%s%s", e.Index, e.JobID, statusPart, titlePart))
		}
	}
	if strings.TrimSpace(sess.IncidentSummary) != "" {
		lines = append(lines, "- 故障背景摘要："+strings.TrimSpace(sess.IncidentSummary))
	}
	if strings.TrimSpace(sess.RollingSummary) != "" {
		lines = append(lines, "- 早期对话压缩摘要：\n"+strings.TrimSpace(sess.RollingSummary))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\n【当前会话工作记忆（仅限本群/私聊）】\n" + strings.Join(lines, "\n")
}

func buildChatSessionHistoryMessages(sess *model.ChatSessionState) ([]ai.ChatMessage, map[string]struct{}) {
	if sess == nil || len(sess.Turns) == 0 {
		return nil, nil
	}
	covered := make(map[string]struct{}, len(sess.Turns))
	var msgs []ai.ChatMessage
	for _, tr := range sess.Turns {
		if tr.MessageID != "" {
			covered[tr.MessageID] = struct{}{}
		}
		if u := strings.TrimSpace(tr.UserText); u != "" {
			who := firstNonEmpty(tr.SenderName, tr.SenderID, "user")
			msgs = append(msgs, ai.ChatMessage{
				Role:    "user",
				Content: fmt.Sprintf("[%s] %s", who, u),
			})
		}
		if a := strings.TrimSpace(tr.AssistantText); a != "" {
			msgs = append(msgs, ai.ChatMessage{
				Role:    "assistant",
				Content: a,
			})
		}
	}
	return msgs, covered
}

func compactChatSessionMemoryData(sess *model.ChatSessionState) map[string]interface{} {
	if sess == nil {
		return nil
	}
	if sess.ActiveArchiveID == "" && sess.ActiveJobID == "" && sess.ActivePipelineID == "" &&
		strings.TrimSpace(sess.IncidentSummary) == "" && strings.TrimSpace(sess.RollingSummary) == "" &&
		len(sess.Turns) == 0 && len(sess.LastListedTasks) == 0 {
		return nil
	}
	m := map[string]interface{}{}
	if sess.ActiveArchiveID != "" {
		m["active_archive_id"] = sess.ActiveArchiveID
	}
	if sess.ActiveJobID != "" {
		m["active_job_id"] = sess.ActiveJobID
	}
	if sess.ActivePipelineID != "" {
		m["active_pipeline_id"] = sess.ActivePipelineID
	}
	if len(sess.LastListedTasks) > 0 {
		tasks := make([]map[string]interface{}, 0, len(sess.LastListedTasks))
		for _, e := range sess.LastListedTasks {
			tasks = append(tasks, map[string]interface{}{
				"index":  e.Index,
				"job_id": e.JobID,
				"title":  e.Title,
				"status": e.Status,
				"kind":   e.Kind,
			})
		}
		m["recent_task_list"] = tasks
	}
	if strings.TrimSpace(sess.IncidentSummary) != "" {
		m["incident_summary"] = strings.TrimSpace(sess.IncidentSummary)
	}
	if strings.TrimSpace(sess.RollingSummary) != "" {
		m["rolling_summary"] = strings.TrimSpace(sess.RollingSummary)
	}
	if len(sess.Turns) > 0 {
		turns := make([]map[string]interface{}, 0, len(sess.Turns))
		for _, tr := range sess.Turns {
			item := map[string]interface{}{
				"sender": firstNonEmpty(tr.SenderName, tr.SenderID),
			}
			if tr.MessageID != "" {
				item["msg_id"] = tr.MessageID
			}
			if tr.UserText != "" {
				item["user"] = tr.UserText
			}
			if tr.AssistantText != "" {
				item["assistant"] = tr.AssistantText
			}
			if tr.ArchiveID != "" {
				item["archive_id"] = tr.ArchiveID
			}
			if tr.JobID != "" {
				item["job_id"] = tr.JobID
			}
			if tr.PipelineID != "" {
				item["pipeline_id"] = tr.PipelineID
			}
			turns = append(turns, item)
		}
		m["recent_turns"] = turns
	}
	return m
}

func filterOutCoveredContextMessages(msgs []model.ChatContextMessage, covered map[string]struct{}) []model.ChatContextMessage {
	if len(msgs) == 0 || len(covered) == 0 {
		return msgs
	}
	out := make([]model.ChatContextMessage, 0, len(msgs))
	for _, m := range msgs {
		if id := strings.TrimSpace(m.MessageID); id != "" {
			if _, ok := covered[id]; ok {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}
