package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

var (
	chatTaskIDRe       = regexp.MustCompile(`\btask-[a-zA-Z0-9_-]{4,80}\b`)
	chatHybridChoiceRe = regexp.MustCompile(`^(?:选|选择|第)?\s*(\d+(?:\s*[,，、/\s]\s*\d+)*)\s*(?:个|项|号)?(?:\s*[:：,，。.!！;；-]\s*(.*)|\s+(.*))?$`)
	chatMultiQLineRe   = regexp.MustCompile(`^(?:[Qq]?\s*(\d+))\s*[:：.、)\]]\s*(.+)$`)
	chatMentionHeadRe  = regexp.MustCompile(`^@([a-zA-Z0-9_.-]+)\s+([\s\S]+)$`)
	chatOptionSplitRe  = regexp.MustCompile(`[,，、/\s]+`)
)

func extractTaskIDFromText(s string) string {
	return chatTaskIDRe.FindString(strings.TrimSpace(s))
}

func extractTaskIDsFromText(s string) []string {
	matches := chatTaskIDRe.FindAllString(strings.TrimSpace(s), -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

var (
	chatTaskTokenRe       = regexp.MustCompile(`^(?:第\s*(\d+)\s*(?:个|项|号)?(?:\s*任务)?|#(\d+)|(\d+)\s*(?:号|个|项)?(?:\s*任务)?)$`)
	chatTaskLeadNumRe     = regexp.MustCompile(`^(?:(?:第\s*(\d+)\s*(?:个|项|号)(?:任务)?)|(?:第\s*(\d+)\s*(?:任务))|(?:#(\d+)(?:\s*号)?)|(?:(\d+)\s*(?:号|个|项)(?:任务)?)|(\d+))(?:[\s:：,，。.!！;；-]+([\s\S]*)|)$`)
	chatTaskInlineNumRe   = regexp.MustCompile(`(?:^|[\s给把将看查对删取消重试跑])(第\s*(\d+)\s*(?:个|项|号)(?:任务)?|#(\d+)|(\d+)\s*(?:号|个|项)(?:任务)?|\s(\d+))($|[\s:：,，。.!！;；的生发查状态进度重试取消删])`)
	chatTaskActionWordRe  = regexp.MustCompile(`(?i)(取消|删除|删掉|终止|停止|重试|重跑|再试|状态|进度|报告|生成|重写|发送|发群|发我|查看|看下|看看|详情|追问|回复|补充|纠偏|升级|cancel|delete|retry|rerun|status|report|send|regen)`)
	chatQuotedIndexedLine = regexp.MustCompile(`^\s*(?:[-*•]\s*)?(?:\*\*)?(\d+)\s*[.、)）:：\]]`)
)

func parseTaskNumberToken(tok string) (int, bool) {
	t := strings.TrimSpace(tok)
	if t == "" {
		return 0, false
	}
	m := chatTaskTokenRe.FindStringSubmatch(t)
	if len(m) == 0 {
		return 0, false
	}
	numStr := firstNonEmpty(m[1], m[2], m[3])
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 1 || n > 50 {
		return 0, false
	}
	return n, true
}

func isSafeTaskNumBoundary(s string, start, end int) bool {
	if start > 0 {
		prev := s[start-1]
		if prev == '.' || prev == '-' || prev == '_' || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') {
			return false
		}
	}
	if end < len(s) {
		next := s[end]
		if next == '.' || next == '-' || next == '_' || (next >= 'a' && next <= 'z') || (next >= 'A' && next <= 'Z') || (next >= '0' && next <= '9') {
			return false
		}
	}
	return true
}

func extractTaskIndexFromReply(text string) (idx int, cleaned string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, "", false
	}
	if m := chatTaskLeadNumRe.FindStringSubmatch(trimmed); len(m) > 0 {
		numStr := firstNonEmpty(m[1], m[2], m[3], m[4], m[5])
		n, err := strconv.Atoi(numStr)
		if err == nil && n >= 1 && n <= 50 {
			rest := strings.TrimSpace(m[6])
			// Reject bare leading numbers like "2 nodes" unless pure number or followed by task action.
			if m[5] != "" && rest != "" && !chatTaskActionWordRe.MatchString(rest) {
				// Fall through to inline action+number check.
			} else {
				return n, rest, true
			}
		}
	}
	if !chatTaskActionWordRe.MatchString(trimmed) {
		return 0, "", false
	}
	locs := chatTaskInlineNumRe.FindAllStringSubmatchIndex(trimmed, -1)
	for _, loc := range locs {
		tokStart, tokEnd := loc[2], loc[3]
		if tokStart < 0 || tokEnd <= tokStart {
			continue
		}
		// Compute actual digit submatch span.
		numStr := ""
		for g := 2; g <= 5; g++ {
			gs, ge := loc[g*2], loc[g*2+1]
			if gs >= 0 && ge > gs {
				numStr = strings.TrimSpace(trimmed[gs:ge])
				if g == 5 {
					// Keep leading whitespace out of stripped span.
					tokStart = gs
					tokEnd = ge
				}
				break
			}
		}
		n, err := strconv.Atoi(numStr)
		if err != nil || n < 1 || n > 50 {
			continue
		}
		if !isSafeTaskNumBoundary(trimmed, tokStart, tokEnd) {
			continue
		}
		left := trimmed[:tokStart]
		right := trimmed[tokEnd:]
		cl := strings.TrimSpace(left + " " + right)
		cl = strings.Join(strings.Fields(cl), " ")
		cl = strings.TrimSpace(strings.TrimLeft(cl, ":：,，"))
		return n, cl, true
	}
	return 0, "", false
}

func extractIndexedTaskFromQuotedText(quoted string, idx int) string {
	if idx < 1 || strings.TrimSpace(quoted) == "" {
		return ""
	}
	for _, line := range strings.Split(quoted, "\n") {
		m := chatQuotedIndexedLine.FindStringSubmatch(line)
		if len(m) != 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n != idx {
			continue
		}
		if id := extractTaskIDFromText(line); id != "" {
			return id
		}
	}
	allIDs := extractTaskIDsFromText(quoted)
	if idx >= 1 && idx <= len(allIDs) {
		return allIDs[idx-1]
	}
	return ""
}

func (s *Server) resolveChatTaskRef(u *model.User, req model.ChatInboundRequest, rawToken string) (jobID string, isRef bool, errMsg string) {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return "", false, ""
	}
	if strings.HasPrefix(tok, "task-") {
		return tok, true, ""
	}
	idx, ok := parseTaskNumberToken(tok)
	if !ok {
		return "", false, ""
	}
	if req.QuotedMessage != nil {
		qText := req.QuotedMessage.Text
		if qText == "" && req.QuotedMessage.ParentQuote != nil {
			qText = req.QuotedMessage.ParentQuote.Text
		}
		if id := extractIndexedTaskFromQuotedText(qText, idx); id != "" {
			if s.store != nil {
				if job, err := s.store.GetDiagnosis(id); err == nil && job != nil && s.canViewDiagnosis(u, job) {
					return job.ID, true, ""
				}
			} else {
				return id, true, ""
			}
		}
	}
	if s.store != nil {
		if sess, err := s.store.GetChatSession(req.Channel, req.GroupID, req.ThreadID); err == nil && sess != nil {
			for _, e := range sess.LastListedTasks {
				if e.Index == idx && strings.TrimSpace(e.JobID) != "" {
					if job, jErr := s.store.GetDiagnosis(e.JobID); jErr == nil && job != nil && s.canViewDiagnosis(u, job) {
						return job.ID, true, ""
					}
					return "", true, fmt.Sprintf("编号 %d 对应的任务 %s 已不存在或无权访问。", idx, e.JobID)
				}
			}
		}
	}
	return "", true, fmt.Sprintf("未找到编号 %d 对应的任务，请先发送 /tasks 查看当前任务编号列表。", idx)
}

// extractSquadMemberMention parses a leading "@memberID <instruction>" (skipping any
// preceding non-member bot mention such as "@bot @worker ...") using the raw IM text
// so stripLeadingMentions does not erase Squad member routing targets.
func extractSquadMemberMention(rawText string, memberIDs []string) (memberID, instr string, ok bool) {
	if len(memberIDs) == 0 {
		return "", "", false
	}
	cur := strings.TrimSpace(rawText)
	for cur != "" {
		m := chatMentionHeadRe.FindStringSubmatch(cur)
		if len(m) != 3 {
			return "", "", false
		}
		mention, rest := m[1], strings.TrimSpace(m[2])
		if slices.Contains(memberIDs, mention) && rest != "" {
			return mention, rest, true
		}
		// Skip non-member leading mention (e.g. @bot) and check the next token.
		cur = rest
	}
	return "", "", false
}

func isGlobalChatShortcut(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "/") {
		return true
	}
	switch strings.ToLower(t) {
	case "help", "帮助", "系统状态", "健康检查", "运行端列表", "执行器列表", "告警列表", "系统告警", "集群节点":
		return true
	}
	return false
}

func isRetryWord(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "重试", "重新执行", "再试一次", "重跑", "retry", "rerun":
		return true
	}
	return false
}

func isStatusWord(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "状态", "进度", "进展", "status", "progress":
		return true
	}
	return false
}

func isCancelTurnWord(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "取消本轮", "停止本轮", "中止本轮", "cancel turn", "stop turn":
		return true
	}
	return false
}

func stripPrefixAny(text string, prefixes ...string) (rest string, matched bool) {
	trimmed := strings.TrimSpace(text)
	low := strings.ToLower(trimmed)
	for _, p := range prefixes {
		if strings.HasPrefix(low, strings.ToLower(p)) {
			return strings.TrimSpace(trimmed[len(p):]), true
		}
	}
	return trimmed, false
}

func looksLikeNewChatTaskOrQuery(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"帮我查", "查一下", "查看归档", "有哪些日志", "列出归档", "上传", "新建任务", "创建任务",
		"用小队", "用专家", "用存储", "启动小队", "删除归档", "总结", "summarize",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func collectJobBlockingQuestions(job *model.DiagnosisJob) []model.DiagnosisBlockingQuestion {
	if job == nil || len(job.Issues) == 0 {
		return nil
	}
	if job.Issues[0].Result != nil && len(job.Issues[0].Result.BlockingQuestions) > 0 {
		return job.Issues[0].Result.BlockingQuestions
	}
	for i := len(job.Issues) - 1; i >= 1; i-- {
		iss := job.Issues[i]
		if iss.Result != nil && len(iss.Result.BlockingQuestions) > 0 && (iss.Status == "blocked" || iss.Phase == "member_blocked" || iss.Phase == "expert_blocked") {
			return iss.Result.BlockingQuestions
		}
	}
	return nil
}

func parseOptionIndicesFromList(raw string, maxOpt int) ([]int, bool) {
	if maxOpt <= 0 {
		return nil, false
	}
	parts := chatOptionSplitRe.Split(strings.TrimSpace(raw), -1)
	if len(parts) == 0 {
		return nil, false
	}
	seen := map[int]bool{}
	var out []int
	for _, p := range parts {
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > maxOpt {
			return nil, false
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, len(out) > 0
}

// parseChatBlockingAnswers maps numeric option replies (single, multi, hybrid note) or
// line-by-line Q1/1: replies onto structured agentBlockingAnswer entries.
func parseChatBlockingAnswers(job *model.DiagnosisJob, rawText string) (guidance string, answers []agentBlockingAnswer, echoSummary string) {
	text := strings.TrimSpace(rawText)
	if text == "" {
		return "", nil, ""
	}
	qs := collectJobBlockingQuestions(job)
	if len(qs) == 0 {
		return text, nil, ""
	}

	if len(qs) == 1 && len(qs[0].Options) > 0 {
		q := qs[0]
		if m := chatHybridChoiceRe.FindStringSubmatch(text); len(m) == 4 {
			idxs, ok := parseOptionIndicesFromList(m[1], len(q.Options))
			if ok {
				vals := make([]string, 0, len(idxs))
				for _, idx := range idxs {
					vals = append(vals, q.Options[idx-1])
				}
				note := strings.TrimSpace(firstNonEmpty(m[2], m[3]))
				ans := agentBlockingAnswer{
					ID:     q.ID,
					Prompt: q.Prompt,
					Values: vals,
				}
				echo := "已选择选项：" + strings.Join(vals, "、")
				if note != "" {
					echo += "（附注：" + truncateChatText(note, 80) + "）"
				}
				return note, []agentBlockingAnswer{ans}, echo
			}
		}
		return text, nil, ""
	}

	if len(qs) >= 2 {
		lines := strings.Split(text, "\n")
		var parsed []agentBlockingAnswer
		var leftover []string
		var echoParts []string
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			m := chatMultiQLineRe.FindStringSubmatch(ln)
			if len(m) != 3 {
				leftover = append(leftover, ln)
				continue
			}
			qIdx, err := strconv.Atoi(m[1])
			if err != nil || qIdx < 1 || qIdx > len(qs) {
				leftover = append(leftover, ln)
				continue
			}
			q := qs[qIdx-1]
			valRaw := strings.TrimSpace(m[2])
			var vals []string
			if len(q.Options) > 0 {
				if idxs, ok := parseOptionIndicesFromList(valRaw, len(q.Options)); ok {
					for _, idx := range idxs {
						vals = append(vals, q.Options[idx-1])
					}
				}
			}
			if len(vals) == 0 && valRaw != "" {
				vals = []string{valRaw}
			}
			if len(vals) == 0 {
				leftover = append(leftover, ln)
				continue
			}
			parsed = append(parsed, agentBlockingAnswer{
				ID:     q.ID,
				Prompt: q.Prompt,
				Values: vals,
			})
			echoParts = append(echoParts, fmt.Sprintf("Q%d=%s", qIdx, strings.Join(vals, "、")))
		}
		if len(parsed) > 0 {
			return strings.Join(leftover, "\n"), parsed, "已记录回答：" + strings.Join(echoParts, "；")
		}
	}

	return text, nil, ""
}

func (s *Server) saveChatJobReplyBinding(req model.ChatInboundRequest, job *model.DiagnosisJob) string {
	if s.store == nil || job == nil {
		return ""
	}
	bindingID := diagnosis.ID("cbind-")
	if err := s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   req.Channel,
		GroupID:   req.GroupID,
		ThreadID:  req.ThreadID,
		JobID:     job.ID,
		Owner:     job.Owner,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return ""
	}
	return bindingID
}

func (s *Server) refreshJobChatOrigin(jobID string, req model.ChatInboundRequest) {
	if s.store == nil || strings.TrimSpace(jobID) == "" {
		return
	}
	_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		if strings.TrimSpace(req.Channel) != "" && strings.TrimSpace(j.ExternalChannel) == "" {
			j.ExternalChannel = strings.TrimSpace(req.Channel)
		}
		if strings.TrimSpace(req.GroupID) != "" && strings.TrimSpace(j.ExternalGroupID) == "" {
			j.ExternalGroupID = strings.TrimSpace(req.GroupID)
		}
		if strings.TrimSpace(req.ThreadID) != "" && strings.TrimSpace(j.ExternalThreadID) == "" {
			j.ExternalThreadID = strings.TrimSpace(req.ThreadID)
		}
		if strings.TrimSpace(req.MessageID) != "" {
			j.ExternalMessageID = strings.TrimSpace(req.MessageID)
		}
		return nil
	})
}

func canUserConfirmDraft(u *model.User, d model.ChatPendingDraft) bool {
	return u != nil && (u.Role == model.RoleAdmin || u.Username == d.Owner)
}

func confirmDraftTargetKey(d model.ChatPendingDraft) string {
	switch d.Kind {
	case "confirm_action":
		argsJSON, _ := json.Marshal(d.ToolArgs)
		return d.Kind + "\x00" + strings.ToLower(strings.TrimSpace(d.ToolName)) + "\x00" + string(argsJSON)
	case "confirm_squad":
		return d.Kind + "\x00" + strings.TrimSpace(d.SquadID) + "\x00" + strings.TrimSpace(d.ArchiveID) + "\x00" + strings.TrimSpace(d.Title)
	default:
		return d.Kind + "\x00" + d.ID
	}
}

func draftMatchesQuotedText(d model.ChatPendingDraft, quoted string) bool {
	q := strings.TrimSpace(quoted)
	if q == "" {
		return false
	}
	if d.ID != "" && strings.Contains(q, d.ID) {
		return true
	}
	if desc := strings.TrimSpace(d.Description); desc != "" && strings.Contains(q, desc) {
		return true
	}
	if title := strings.TrimSpace(d.Title); title != "" && strings.Contains(q, title) {
		return true
	}
	if d.Kind == "confirm_action" && (strings.Contains(q, "高危操作") || strings.Contains(q, "需你确认") || strings.Contains(q, "需确认")) {
		for _, k := range []string{"job_id", "archive_id", "runtime_id", "id", "alarm_id", "node_id"} {
			if id := strings.TrimSpace(mcpArgString(d.ToolArgs, k)); id != "" && strings.Contains(q, id) {
				return true
			}
		}
	}
	return false
}

func (s *Server) deleteDuplicatePendingDrafts(draft *model.ChatPendingDraft) {
	if s.store == nil || draft == nil {
		return
	}
	if draft.Kind != "confirm_action" && draft.Kind != "confirm_squad" {
		return
	}
	targetKey := confirmDraftTargetKey(*draft)
	drafts, err := s.store.ListPendingChatDrafts(draft.Channel, draft.GroupID, draft.Owner, time.Now().UTC())
	if err != nil {
		return
	}
	for _, d := range drafts {
		if d.ID == draft.ID {
			continue
		}
		if d.Kind == draft.Kind && confirmDraftTargetKey(d) == targetKey {
			_ = s.store.DeleteChatDraft(d.ID)
		}
	}
}

func (s *Server) resolveChatJobBinding(u *model.User, req model.ChatInboundRequest, text string) (binding *model.ChatBindingRecord, autoMatched bool, disambiguate *model.ChatInboundResponse) {
	now := time.Now().UTC()
	llmDriven := s.isChatGatewayLLMDrivenMode()

	// Tier 1: exact quote-reply bot message binding.
	if req.ReplyToMessageID != "" && s.store != nil {
		if b, err := s.store.GetChatBindingByBotMessage(req.Channel, req.GroupID, req.ReplyToMessageID); err == nil && b != nil {
			return b, false, nil
		}
	}

	// Tier 2: quoted message text fallback — check pending drafts BEFORE task IDs so
	// quoting a delete_task confirmation message (without /ack binding) hits the draft, not the job.
	if req.ReplyToMessageID != "" && req.QuotedMessage != nil && s.store != nil {
		quotedTexts := []string{req.QuotedMessage.Text}
		if req.QuotedMessage.ParentQuote != nil {
			quotedTexts = append(quotedTexts, req.QuotedMessage.ParentQuote.Text)
		}
		if drafts, dErr := s.store.ListPendingChatDrafts(req.Channel, req.GroupID, "", now); dErr == nil && len(drafts) > 0 {
			for _, d := range drafts {
				if !canUserConfirmDraft(u, d) {
					continue
				}
				matched := false
				for _, qt := range quotedTexts {
					if draftMatchesQuotedText(d, qt) {
						matched = true
						break
					}
				}
				if matched {
					return &model.ChatBindingRecord{
						Channel:  req.Channel,
						GroupID:  req.GroupID,
						ThreadID: req.ThreadID,
						DraftID:  d.ID,
						Owner:    d.Owner,
					}, true, nil
				}
			}
		}

		quotedTaskText := req.QuotedMessage.Text
		allIDs := extractTaskIDsFromText(quotedTaskText)
		if len(allIDs) == 0 && req.QuotedMessage.ParentQuote != nil {
			quotedTaskText = req.QuotedMessage.ParentQuote.Text
			allIDs = extractTaskIDsFromText(quotedTaskText)
		}
		targetTaskID := ""
		if len(allIDs) == 1 {
			targetTaskID = allIDs[0]
		} else if len(allIDs) > 1 {
			if idx, _, ok := extractTaskIndexFromReply(text); ok {
				targetTaskID = extractIndexedTaskFromQuotedText(quotedTaskText, idx)
			}
		}
		if targetTaskID != "" {
			if job, err := s.store.GetDiagnosis(targetTaskID); err == nil && job != nil && s.canViewDiagnosis(u, job) {
				return &model.ChatBindingRecord{
					Channel:  req.Channel,
					GroupID:  req.GroupID,
					ThreadID: req.ThreadID,
					JobID:    job.ID,
					Owner:    job.Owner,
				}, true, nil
			}
		}
	}

	// Tier 3: dedicated IM thread binding (when not issuing global shortcuts or uploading files).
	if req.ThreadID != "" && req.ThreadID != req.GroupID && !isGlobalChatShortcut(text) && len(req.Attachments) == 0 && len(req.FileRefs) == 0 && s.store != nil {
		if b, err := s.store.GetLatestChatBindingByThread(req.Channel, req.GroupID, req.ThreadID); err == nil && b != nil {
			if b.DraftID != "" {
				if d, dErr := s.store.GetChatDraft(b.DraftID); dErr == nil && d != nil {
					if (d.ExpiresAt.IsZero() || !now.After(d.ExpiresAt)) && canUserConfirmDraft(u, *d) {
						if d.Kind == "confirm_action" || d.Kind == "confirm_squad" {
							if isConfirmText(text) || isCancelWord(text) {
								return b, true, nil
							}
						} else {
							return b, true, nil
						}
					}
				}
			}
			if !llmDriven && b.JobID != "" {
				if job, gErr := s.store.GetDiagnosis(b.JobID); gErr == nil && job != nil && s.canViewDiagnosis(u, job) {
					st := ""
					if len(job.Issues) > 0 {
						st = job.Issues[0].Status
					}
					if st != "cancelled" {
						return b, true, nil
					}
				}
			}
		}
	}

	// Tier 4a: direct/group confirm or cancel auto-match against unexpired confirmation drafts.
	if (req.Mentioned || req.IsDirectChat()) && text != "" && (isConfirmText(text) || isCancelWord(text)) && len(req.Attachments) == 0 && len(req.FileRefs) == 0 && s.store != nil {
		candidates, _ := s.store.ListPendingChatDrafts(req.Channel, req.GroupID, u.Username, now)
		confirmDrafts := make([]model.ChatPendingDraft, 0, len(candidates))
		for _, d := range candidates {
			if d.Kind == "confirm_action" || d.Kind == "confirm_squad" {
				confirmDrafts = append(confirmDrafts, d)
			}
		}
		if len(confirmDrafts) == 0 && u.Role == model.RoleAdmin {
			allDrafts, _ := s.store.ListPendingChatDrafts(req.Channel, req.GroupID, "", now)
			for _, d := range allDrafts {
				if d.Kind == "confirm_action" || d.Kind == "confirm_squad" {
					confirmDrafts = append(confirmDrafts, d)
				}
			}
		}
		seen := make(map[string]bool, len(confirmDrafts))
		unique := make([]model.ChatPendingDraft, 0, len(confirmDrafts))
		for _, d := range confirmDrafts {
			key := confirmDraftTargetKey(d)
			if seen[key] {
				continue
			}
			seen[key] = true
			unique = append(unique, d)
		}
		if len(unique) == 1 {
			d := unique[0]
			return &model.ChatBindingRecord{
				Channel:  req.Channel,
				GroupID:  req.GroupID,
				ThreadID: req.ThreadID,
				DraftID:  d.ID,
				Owner:    d.Owner,
			}, true, nil
		}
		if len(unique) >= 2 {
			lines := []string{fmt.Sprintf("当前会话有 %d 个待确认的高危/任务操作，请直接引用对应确认消息回复“确认”或“取消”：", len(unique))}
			for idx, d := range unique {
				if idx >= 5 {
					break
				}
				label := firstNonEmpty(strings.TrimSpace(d.Title), strings.TrimSpace(d.Description), d.ToolName, d.ID)
				lines = append(lines, fmt.Sprintf("%d. [%s] %s", idx+1, d.ID, truncateChatText(label, 60)))
			}
			resp := model.ChatInboundResponse{
				OK:             true,
				Action:         "clarify",
				ReplyText:      strings.Join(lines, "\n"),
				MentionUserIDs: []string{req.SenderID},
			}
			return nil, false, &resp
		}
	}

	// Tier 4b: direct @bot message auto-match against user's pending blocked tasks in the same group.
	// Skipped in LLM-driven modes so natural-language questions are never hijacked by unrelated blocked tasks.
	if !llmDriven && req.Mentioned && req.ReplyToMessageID == "" && text != "" && !isGlobalChatShortcut(text) && len(req.Attachments) == 0 && len(req.FileRefs) == 0 && s.store != nil {
		if looksLikeNewChatTaskOrQuery(text) {
			return nil, false, nil
		}
		jobs, err := s.store.ListDiagnoses()
		if err != nil {
			return nil, false, nil
		}
		var blocked []model.DiagnosisJob
		for _, j := range jobs {
			if j.Owner != u.Username || j.ExternalChannel != req.Channel || j.ExternalGroupID != req.GroupID {
				continue
			}
			if len(j.Issues) > 0 && j.Issues[0].Status == "blocked" {
				blocked = append(blocked, j)
			}
		}
		if len(blocked) == 1 {
			job := blocked[0]
			return &model.ChatBindingRecord{
				Channel:  req.Channel,
				GroupID:  req.GroupID,
				ThreadID: req.ThreadID,
				JobID:    job.ID,
				Owner:    job.Owner,
			}, true, nil
		}
		if len(blocked) >= 2 && (parseOptionIndex(text) > 0 || len([]rune(text)) <= 120) {
			sort.Slice(blocked, func(i, j int) bool { return blocked[i].UpdatedAt.After(blocked[j].UpdatedAt) })
			var lines []string
			lines = append(lines, fmt.Sprintf("你在当前群有 %d 个待人工介入（blocked）的任务，请指定任务 ID 回复以避免答错：", len(blocked)))
			for idx, j := range blocked {
				if idx >= 5 {
					break
				}
				lines = append(lines, fmt.Sprintf("%d. [%s] %s", idx+1, j.ID, truncateChatText(firstNonEmpty(j.Symptom, j.ID), 40)))
			}
			lines = append(lines, fmt.Sprintf("用法：/reply %s <选项编号或答复内容>", blocked[0].ID))
			resp := model.ChatInboundResponse{
				OK:             true,
				Action:         "clarify",
				ReplyText:      strings.Join(lines, "\n"),
				MentionUserIDs: []string{req.SenderID},
			}
			return nil, false, &resp
		}
	}

	return nil, false, nil
}

func (s *Server) formatLiveChatJobStatus(job *model.DiagnosisJob) string {
	if job == nil {
		return "任务不存在。"
	}
	st, phase := jobRootStatusPhase(job)
	title := firstNonEmpty(job.Symptom, job.ID)
	kindLabel := "小队任务"
	if job.IsSolo() {
		kindLabel = "Solo 专家任务"
	}
	durMs := job.ComputeDurationMs()
	lines := []string{
		fmt.Sprintf("[%s] %s · 状态：%s%s", job.ID, kindLabel, st, func() string {
			if phase != "" {
				return " (" + phase + ")"
			}
			return ""
		}()),
		fmt.Sprintf("标题：%s", title),
	}
	if durMs > 0 {
		lines = append(lines, fmt.Sprintf("已耗时：%s", (time.Duration(durMs)*time.Millisecond).Round(time.Second)))
	}
	for i := len(job.Issues) - 1; i >= 1; i-- {
		iss := job.Issues[i]
		if iss.Status == "in_progress" || iss.Status == "blocked" {
			lines = append(lines, fmt.Sprintf("当前阶段：%s（%s / %s）", firstNonEmpty(iss.Title, iss.ID), firstNonEmpty(iss.AgentID, iss.Kind), iss.Status))
			break
		}
	}
	if st == "blocked" {
		if qs := collectJobBlockingQuestions(job); len(qs) > 0 {
			lines = append(lines, "待确认问题：")
			lines = append(lines, formatBlockingQuestionsLines(qs)...)
		} else if len(job.Issues) > 0 && strings.TrimSpace(job.Issues[0].Error) != "" {
			lines = append(lines, "阻塞原因："+truncateChatText(job.Issues[0].Error, 300))
		}
	} else if len(job.Issues) > 0 && job.Issues[0].Result != nil && strings.TrimSpace(job.Issues[0].Result.Summary) != "" {
		lines = append(lines, "最新摘要："+truncateChatText(job.Issues[0].Result.Summary, 400))
	}
	if webURL := s.chatWebURL("job", job.ID); webURL != "" {
		lines = append(lines, "详情："+webURL)
	}
	return strings.Join(lines, "\n")
}

func formatBlockingQuestionsLines(qs []model.DiagnosisBlockingQuestion) []string {
	var lines []string
	for i, q := range qs {
		if i >= 5 {
			break
		}
		var flags []string
		if q.MultiSelect {
			flags = append(flags, "可多选")
		}
		if q.AllowCustom {
			flags = append(flags, "可自定义")
		}
		suffix := ""
		if len(flags) > 0 {
			suffix = " [" + strings.Join(flags, "/") + "]"
		}
		lines = append(lines, fmt.Sprintf("%d. %s%s", i+1, q.Prompt, suffix))
		if len(q.Options) > 0 {
			optParts := make([]string, 0, len(q.Options))
			for j, opt := range q.Options {
				optParts = append(optParts, fmt.Sprintf("(%d) %s", j+1, opt))
			}
			lines = append(lines, "   选项："+strings.Join(optParts, " / "))
		}
	}
	return lines
}

func (s *Server) pickSteerTargetIssueID(job *model.DiagnosisJob, preempt bool) string {
	if job == nil || len(job.Issues) == 0 {
		return ""
	}
	if preempt {
		for i := len(job.Issues) - 1; i >= 1; i-- {
			if job.Issues[i].Kind == "squad_leader" && job.Issues[i].Status == "in_progress" {
				return job.Issues[i].ID
			}
		}
		for i := len(job.Issues) - 1; i >= 1; i-- {
			if job.Issues[i].Kind == "squad_member" && job.Issues[i].Status == "in_progress" {
				return job.Issues[i].ID
			}
		}
		return job.Issues[0].ID
	}
	for i := len(job.Issues) - 1; i >= 1; i-- {
		if job.Issues[i].Kind == "squad_leader" && (job.Issues[i].Status == "in_progress" || job.Issues[i].Status == "todo") {
			return job.Issues[i].ID
		}
	}
	for i := len(job.Issues) - 1; i >= 1; i-- {
		if job.Issues[i].Kind == "squad_member" && job.Issues[i].Status == "in_progress" {
			return job.Issues[i].ID
		}
	}
	return job.Issues[0].ID
}

func (s *Server) handleBoundJobReply(ctx context.Context, u *model.User, req model.ChatInboundRequest, binding *model.ChatBindingRecord, text string, autoMatched bool) model.ChatInboundResponse {
	_ = ctx
	job, err := s.store.GetDiagnosis(binding.JobID)
	if err != nil || job == nil {
		return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: fmt.Sprintf("关联任务 %s 不存在。", binding.JobID), MentionUserIDs: []string{req.SenderID}}
	}
	if !s.canViewDiagnosis(u, job) {
		return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("你没有任务 %s 的访问权限。", job.ID), MentionUserIDs: []string{req.SenderID}}
	}

	rootStatus := ""
	if len(job.Issues) > 0 {
		rootStatus = job.Issues[0].Status
	}
	prefix := ""
	if autoMatched {
		prefix = fmt.Sprintf("（已自动关联任务 %s）\n", job.ID)
	}
	webURL := s.chatWebURL("job", job.ID)

	if autoMatched && req.QuotedMessage != nil {
		qText := req.QuotedMessage.Text
		if len(extractTaskIDsFromText(qText)) == 0 && req.QuotedMessage.ParentQuote != nil {
			qText = req.QuotedMessage.ParentQuote.Text
		}
		if len(extractTaskIDsFromText(qText)) > 1 {
			if _, cleaned, ok := extractTaskIndexFromReply(text); ok && cleaned != "" {
				text = cleaned
			}
		}
	}

	// Live status shortcut.
	if isStatusWord(text) {
		newBind := s.saveChatJobReplyBinding(req, job)
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "task_status",
			ReplyText:      prefix + s.formatLiveChatJobStatus(job),
			JobID:          job.ID,
			BindingID:      firstNonEmpty(newBind, binding.ID),
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// Cancel whole task.
	if isCancelWord(text) {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该任务由 @%s 发起，请由 @%s 或管理员操作取消。", job.Owner, job.Owner), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		if err := s.store.UpdateDiagnosis(job.ID, diagnosis.Cancel); err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "取消任务失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		if updated, e := s.store.GetDiagnosis(job.ID); e == nil {
			s.syncAutopilotRunForJob(updated)
			s.dispatchJobCallbackAsync(updated, "cancelled")
			s.publishChatJobEvent(updated, "cancelled", nil)
		}
		return model.ChatInboundResponse{OK: true, Action: "task_cancelled", ReplyText: fmt.Sprintf("[%s] 任务已取消。", job.ID), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
	}

	// Regenerate formal report via bound reporter agent (strictly without re-diagnosing).
	if reqFmt, ok := parseRegenerateReportCommand(text); ok {
		return s.handleRegenerateReportReply(ctx, u, req, job, binding, rootStatus, reqFmt, prefix, webURL)
	}

	// On-demand report delivery to IM group chat.
	if reqFmt, ok := parseSendReportCommand(text); ok {
		return s.handleSendReportReply(ctx, req, job, binding, rootStatus, reqFmt, prefix, webURL)
	}

	// Cancel only the active Solo turn.
	if job.IsSolo() && rootStatus == "in_progress" && isCancelTurnWord(text) {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该 Solo 任务由 @%s 发起，请由 @%s 或管理员操作。", job.Owner, job.Owner), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
			return diagnosis.CancelSoloTurn(j, time.Now().UTC(), u.Username)
		}); err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "取消当前轮次失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		newBind := s.saveChatJobReplyBinding(req, job)
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "solo_turn_cancelled",
			ReplyText:      prefix + fmt.Sprintf("[%s] 已停止当前轮次，已完成的历史轮次仍保留。", job.ID),
			JobID:          job.ID,
			BindingID:      firstNonEmpty(newBind, binding.ID),
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	now := time.Now().UTC()

	// Blocked state: answer structured questions or retry.
	if rootStatus == "blocked" {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该任务由 @%s 发起，请由 @%s 或管理员回复确认。", job.Owner, job.Owner), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		if isRetryWord(text) {
			if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
				if j.IsSolo() {
					return diagnosis.ResumeSolo(j, "", now, u.Username)
				}
				return diagnosis.RetrySquadJob(j, "", now, u.Username)
			}); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "重试任务失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			s.notifyTaskAvailable()
			newBind := s.saveChatJobReplyBinding(req, job)
			return model.ChatInboundResponse{OK: true, Action: "task_resumed", ReplyText: prefix + fmt.Sprintf("[%s] 已触发重试并恢复执行。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
		guidance, answers, echo := parseChatBlockingAnswers(job, text)
		if err := s.agentAnswerBlockingQuestion(u, job.ID, guidance, answers, true); err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "恢复任务失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		s.refreshJobChatOrigin(job.ID, req)
		newBind := s.saveChatJobReplyBinding(req, job)
		reply := prefix + fmt.Sprintf("[%s] 已收到你的答复，任务已恢复执行。", job.ID)
		if echo != "" {
			reply += "\n" + echo
		}
		return model.ChatInboundResponse{OK: true, Action: "task_resumed", ReplyText: reply, JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
	}

	// Completed state: allow follow-up turns for both Solo and Squad.
	if rootStatus == "done" {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该任务由 @%s 发起，请由 @%s 或管理员继续追问（你也可以直接 @我 发起新任务）。", job.Owner, job.Owner), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		if job.IsSolo() {
			prompt, reset := stripPrefixAny(text, "重置会话：", "重置会话:", "重置会话 ", "/reset ")
			if _, err := s.agentSendSoloTurn(u, job.ID, prompt, reset); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "追问发送失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			newBind := s.saveChatJobReplyBinding(req, job)
			note := "已提交新一轮追问，结果出来后我会回传。"
			if reset {
				note = "已重置专家会话上下文并提交新问题，结果出来后我会回传。"
			}
			return model.ChatInboundResponse{OK: true, Action: "solo_turn_sent", ReplyText: prefix + fmt.Sprintf("[%s] %s", job.ID, note), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
		if job.Kind == "squad" {
			memberID, instr, ok := extractSquadMemberMention(text, func() []string {
				if job.Squad == nil {
					return nil
				}
				return job.Squad.MemberIDs
			}())
			if !ok && job.Squad != nil {
				memberID, instr, ok = extractSquadMemberMention(req.Text, job.Squad.MemberIDs)
			}
			if ok {
				if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
					_, e := diagnosis.InjectSquadStage(j, model.SquadInjectStageRequest{
						AgentID:      memberID,
						Title:        "IM 定向追问：" + truncateChatText(instr, 48),
						Instructions: instr,
						Author:       u.Username,
					}, now)
					return e
				}); err != nil {
					return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "指派专家追问失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
				}
				s.refreshJobChatOrigin(job.ID, req)
				s.notifyTaskAvailable()
				newBind := s.saveChatJobReplyBinding(req, job)
				return model.ChatInboundResponse{OK: true, Action: "stage_injected", ReplyText: prefix + fmt.Sprintf("[%s] 已重新唤醒小队并定向指派 @%s 执行追问，完成后我会回传结果。", job.ID, memberID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
			}
			if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
				return diagnosis.SteerSquadStage(j, j.Issues[0].ID, text, false, now, u.Username)
			}); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "小队追问失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			s.notifyTaskAvailable()
			newBind := s.saveChatJobReplyBinding(req, job)
			return model.ChatInboundResponse{OK: true, Action: "squad_followup_sent", ReplyText: prefix + fmt.Sprintf("[%s] 已将你的追问/新线索交给小队继续推进，结果出来后我会回传。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
	}

	// Failed state: retry or retry with new clues.
	if rootStatus == "failed" {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该任务由 @%s 发起，请由 @%s 或管理员重试。", job.Owner, job.Owner), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
		}
		retryOnly := isRetryWord(text)
		if job.IsSolo() {
			prompt, reset := stripPrefixAny(text, "重置会话：", "重置会话:", "重置会话 ", "/reset ")
			if retryOnly {
				prompt = ""
			}
			if _, err := s.agentSendSoloTurn(u, job.ID, prompt, reset); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "重试失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			newBind := s.saveChatJobReplyBinding(req, job)
			action := "solo_turn_sent"
			msg := fmt.Sprintf("[%s] 已携带新线索重新发起 Solo 任务，结果出来后我会回传。", job.ID)
			if retryOnly {
				action = "task_retried"
				msg = fmt.Sprintf("[%s] 已触发 Solo 任务重试，结果出来后我会回传。", job.ID)
			}
			return model.ChatInboundResponse{OK: true, Action: action, ReplyText: prefix + msg, JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
		if job.Kind == "squad" {
			guidance := text
			if retryOnly {
				guidance = ""
			}
			if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
				return diagnosis.RetrySquadJob(j, guidance, now, u.Username)
			}); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "重试小队任务失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			s.notifyTaskAvailable()
			newBind := s.saveChatJobReplyBinding(req, job)
			return model.ChatInboundResponse{OK: true, Action: "task_retried", ReplyText: prefix + fmt.Sprintf("[%s] 已重新触发小队任务执行，完成后我会回传结果。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
	}

	// Active/queued state: steer, preempt, directive, inject, or post comment.
	if (rootStatus == "in_progress" || rootStatus == "todo" || rootStatus == "queued") && canManageSquadTask(u, job) {
		if job.Kind == "squad" {
			if clue, preempt := stripPrefixAny(text, "抢占：", "抢占:", "抢占 ", "立即改查：", "立即改查:", "/preempt "); preempt && clue != "" {
				stageID := s.pickSteerTargetIssueID(job, true)
				if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
					return diagnosis.SteerSquadStage(j, stageID, clue, true, now, u.Username)
				}); err != nil {
					return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "抢占纠偏失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
				}
				s.refreshJobChatOrigin(job.ID, req)
				s.notifyTaskAvailable()
				newBind := s.saveChatJobReplyBinding(req, job)
				return model.ChatInboundResponse{OK: true, Action: "task_steered", ReplyText: prefix + fmt.Sprintf("[%s] 已抢占当前阶段并按新指令重新入队执行。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
			}
			if dirText, isDir := stripPrefixAny(text, "强指令：", "强指令:", "必派 ", "强制排查 "); isDir && dirText != "" {
				var reqAgents []string
				if job.Squad != nil {
					for _, mid := range job.Squad.MemberIDs {
						if strings.Contains(dirText, mid) {
							reqAgents = append(reqAgents, mid)
						}
					}
				}
				if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
					_, e := diagnosis.AddSquadLeaderDirective(j, dirText, reqAgents, nil, nil, u.Username, now)
					return e
				}); err != nil {
					return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "下达强指令失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
				}
				s.refreshJobChatOrigin(job.ID, req)
				newBind := s.saveChatJobReplyBinding(req, job)
				note := fmt.Sprintf("[%s] 已下达队长调度强指令。", job.ID)
				if len(reqAgents) > 0 {
					note += "（必派成员：" + strings.Join(reqAgents, ", ") + "）"
				}
				return model.ChatInboundResponse{OK: true, Action: "directive_added", ReplyText: prefix + note, JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
			}
			var squadMembers []string
			if job.Squad != nil {
				squadMembers = job.Squad.MemberIDs
			}
			memberID, instr, ok := extractSquadMemberMention(text, squadMembers)
			if !ok {
				memberID, instr, ok = extractSquadMemberMention(req.Text, squadMembers)
			}
			if ok {
				if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
					_, e := diagnosis.InjectSquadStage(j, model.SquadInjectStageRequest{
						AgentID:      memberID,
						Title:        "IM 插入排查：" + truncateChatText(instr, 48),
						Instructions: instr,
						Author:       u.Username,
					}, now)
					return e
				}); err != nil {
					return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "插入专家阶段失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
				}
				s.refreshJobChatOrigin(job.ID, req)
				s.notifyTaskAvailable()
				newBind := s.saveChatJobReplyBinding(req, job)
				return model.ChatInboundResponse{OK: true, Action: "stage_injected", ReplyText: prefix + fmt.Sprintf("[%s] 已直接插单指派 @%s 执行补充排查。", job.ID, memberID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
			}
			stageID := s.pickSteerTargetIssueID(job, false)
			if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
				return diagnosis.SteerSquadStage(j, stageID, text, false, now, u.Username)
			}); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "注入线索失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			newBind := s.saveChatJobReplyBinding(req, job)
			return model.ChatInboundResponse{OK: true, Action: "task_steered", ReplyText: prefix + fmt.Sprintf("[%s] 已将新线索注入当前小队任务（如需中断重跑可使用“抢占：<新指令>”）。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
		if job.IsSolo() {
			appendedQueued := false
			if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
				if err := diagnosis.PostHumanGuidance(j, u.Username, "", text, now); err != nil {
					return err
				}
				for i := len(j.Issues) - 1; i >= 1; i-- {
					if j.Issues[i].Kind == "solo_expert" && j.Issues[i].Status == "todo" {
						j.Issues[i].Question += fmt.Sprintf("\n\n【IM 补充线索】(%s):\n%s", u.Username, text)
						appendedQueued = true
						break
					}
				}
				return nil
			}); err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "补充线索失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
			}
			s.refreshJobChatOrigin(job.ID, req)
			newBind := s.saveChatJobReplyBinding(req, job)
			msg := fmt.Sprintf("[%s] 已记录补充线索，当前 Solo 轮次完成后可继续追问。", job.ID)
			if appendedQueued {
				msg = fmt.Sprintf("[%s] 已将补充线索附加到排队中的 Solo 轮次。", job.ID)
			}
			return model.ChatInboundResponse{OK: true, Action: "task_steered", ReplyText: prefix + msg, JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
		}
	}

	if err := s.agentPostTaskComment(u, job.ID, "", text); err != nil {
		return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "追加说明失败：" + err.Error(), JobID: job.ID, MentionUserIDs: []string{req.SenderID}}
	}
	newBind := s.saveChatJobReplyBinding(req, job)
	return model.ChatInboundResponse{OK: true, Action: "comment_posted", ReplyText: prefix + fmt.Sprintf("[%s] 已将你的补充说明记录到任务中。", job.ID), JobID: job.ID, BindingID: firstNonEmpty(newBind, binding.ID), WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
}

func (s *Server) handleChatJobSlashCommand(ctx context.Context, u *model.User, req model.ChatInboundRequest, op, rawArg string) model.ChatInboundResponse {
	arg := strings.TrimSpace(rawArg)
	jobID := ""
	rest := arg
	if fields := strings.Fields(arg); len(fields) > 0 {
		resolvedID, isRef, errMsg := s.resolveChatTaskRef(u, req, fields[0])
		if isRef {
			if errMsg != "" {
				return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: errMsg, MentionUserIDs: []string{req.SenderID}}
			}
			jobID = resolvedID
			rest = strings.TrimSpace(arg[len(fields[0]):])
		}
	}
	if op == "steer" {
		if r2, ok := stripPrefixAny(rest, "--preempt "); ok {
			rest = "抢占：" + r2
		}
	}
	if op == "retry" && rest == "" {
		rest = "重试"
	}
	if op == "report" {
		reqFmt := extractRequestedReportFormat(rest)
		if reqFmt != "" {
			rest = "重新生成 " + reqFmt + " 报告"
		} else {
			rest = "重新生成报告"
		}
	}
	if op == "send_report" {
		reqFmt := extractRequestedReportFormat(rest)
		if reqFmt != "" {
			rest = "把 " + reqFmt + " 报告发群里"
		} else {
			rest = "把报告发群里"
		}
	}
	if jobID == "" && s.store != nil {
		jobs, _ := s.store.ListDiagnoses()
		sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
		// Prefer done jobs in this group (then any viewable/manageable done job) for report regeneration/delivery.
		if op == "report" || op == "send_report" {
			allow := func(j *model.DiagnosisJob) bool {
				if !s.canViewDiagnosis(u, j) {
					return false
				}
				if op == "report" {
					return canManageSquadTask(u, j)
				}
				return true
			}
			for i := range jobs {
				j := &jobs[i]
				if j.ExternalChannel == req.Channel && j.ExternalGroupID == req.GroupID && len(j.Issues) > 0 && j.Issues[0].Status == "done" && allow(j) {
					jobID = j.ID
					break
				}
			}
			if jobID == "" {
				for i := range jobs {
					j := &jobs[i]
					if len(j.Issues) > 0 && j.Issues[0].Status == "done" && allow(j) {
						jobID = j.ID
						break
					}
				}
			}
		}
		// Prefer blocked jobs in this group for reply/retry.
		if jobID == "" && (op == "reply" || op == "retry") {
			for _, j := range jobs {
				if j.Owner == u.Username && j.ExternalChannel == req.Channel && j.ExternalGroupID == req.GroupID && len(j.Issues) > 0 && j.Issues[0].Status == "blocked" {
					jobID = j.ID
					break
				}
			}
		}
		if jobID == "" && op != "report" && op != "send_report" {
			for _, j := range jobs {
				if j.Owner == u.Username && j.ExternalChannel == req.Channel && j.ExternalGroupID == req.GroupID && len(j.Issues) > 0 && j.Issues[0].Status != "cancelled" {
					jobID = j.ID
					break
				}
			}
		}
		if jobID == "" && op != "report" && op != "send_report" {
			for _, j := range jobs {
				if j.Owner == u.Username && len(j.Issues) > 0 && j.Issues[0].Status != "cancelled" {
					jobID = j.ID
					break
				}
			}
		}
	}
	if jobID == "" {
		msg := "没有找到可交互的诊断任务，请显式指定任务 ID，例如：/reply task-xxx <内容>。"
		if op == "report" || op == "send_report" {
			msg = "没有找到已完成（done）的可操作诊断任务，请显式指定任务 ID，例如：/report task-xxx [docx|html|md]。"
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "not_found",
			ReplyText:      msg,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	if rest == "" {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "help",
			ReplyText:      fmt.Sprintf("用法：/%s [task-xxx] <答复、追问或新线索>", op),
			MentionUserIDs: []string{req.SenderID},
		}
	}
	binding := &model.ChatBindingRecord{
		Channel:  req.Channel,
		GroupID:  req.GroupID,
		ThreadID: req.ThreadID,
		JobID:    jobID,
		Owner:    u.Username,
	}
	return s.handleBoundJobReply(ctx, u, req, binding, rest, false)
}
