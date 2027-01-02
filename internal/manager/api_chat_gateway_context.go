package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

var (
	redactPEMRe    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----.*?-----END [A-Z0-9 ]+PRIVATE KEY-----`)
	redactBearerRe = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._\-+/=]{8,}`)
	redactKVRe     = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|ak|sk)\s*([:=])\s*([^\s,;'"&}]{3,})`)
	redactCookieRe = regexp.MustCompile(`(?im)\b(cookie\s*:\s*).+$`)
	redactPhoneRe  = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
)

// sanitizeChatTextForLLM redacts common credentials/PII and head+tail truncates oversized pasted stacks.
func sanitizeChatTextForLLM(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	s = redactPEMRe.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = redactCookieRe.ReplaceAllString(s, "${1}[REDACTED_COOKIE]")
	s = redactBearerRe.ReplaceAllString(s, "${1}[REDACTED_TOKEN]")
	s = redactKVRe.ReplaceAllString(s, "${1}${2}[REDACTED]")
	s = redactPhoneRe.ReplaceAllStringFunc(s, func(m string) string {
		return m[:3] + "****" + m[len(m)-4:]
	})
	runes := []rune(s)
	if len(runes) > 1200 {
		s = string(runes[:700]) + "\n[...已省略中间内容...]\n" + string(runes[len(runes)-400:])
	}
	return s
}

var fillerChatExact = map[string]struct{}{
	"收到": {}, "好的": {}, "好": {}, "行": {}, "嗯": {}, "嗯嗯": {}, "谢谢": {}, "多谢": {},
	"ok": {}, "okay": {}, "+1": {}, "1": {}, "👍": {}, "👌": {}, "哈哈": {}, "哈哈哈": {},
}

var fillerOnlyPunctRe = regexp.MustCompile(`^[\p{P}\p{S}\s]+$`)

func isLowSignalChatter(m model.ChatContextMessage, citedIDs map[string]struct{}) bool {
	if strings.EqualFold(strings.TrimSpace(m.Role), "assistant") {
		return false
	}
	if len(m.FileRefs) > 0 {
		return false
	}
	if _, cited := citedIDs[m.MessageID]; cited {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(m.Text))
	if t == "" {
		return true
	}
	if _, ok := fillerChatExact[t]; ok {
		return true
	}
	if fillerOnlyPunctRe.MatchString(t) {
		return true
	}
	return false
}

// filterAndMergeContextMessages removes expired/low-signal chatter, sanitizes PII, and merges
// consecutive messages from the same sender sent within 30 seconds.
func filterAndMergeContextMessages(msgs []model.ChatContextMessage, windowMinutes, maxCount int) []model.ChatContextMessage {
	if len(msgs) == 0 {
		return nil
	}
	if maxCount <= 0 {
		maxCount = 60
	}
	var cutoff time.Time
	if windowMinutes > 0 {
		cutoff = time.Now().UTC().Add(-time.Duration(windowMinutes) * time.Minute)
	}
	cited := make(map[string]struct{})
	for _, m := range msgs {
		if id := strings.TrimSpace(m.ReplyToMessageID); id != "" {
			cited[id] = struct{}{}
		}
	}

	var merged []model.ChatContextMessage
	for _, m := range msgs {
		if !cutoff.IsZero() && !m.Timestamp.IsZero() && m.Timestamp.Before(cutoff) && len(m.FileRefs) == 0 {
			continue
		}
		if isLowSignalChatter(m, cited) {
			continue
		}
		clean := m
		clean.Role = strings.ToLower(strings.TrimSpace(m.Role))
		if clean.Role == "" {
			clean.Role = "user"
		}
		clean.Text = sanitizeChatTextForLLM(m.Text)
		if len(merged) > 0 {
			prev := &merged[len(merged)-1]
			within30s := !prev.Timestamp.IsZero() && !clean.Timestamp.IsZero() &&
				clean.Timestamp.Sub(prev.Timestamp) >= 0 && clean.Timestamp.Sub(prev.Timestamp) <= 30*time.Second
			sameSender := strings.TrimSpace(prev.SenderID) != "" && prev.SenderID == clean.SenderID
			if sameSender && prev.Role == clean.Role && within30s && clean.ReplyToMessageID == "" {
				if clean.Text != "" {
					if prev.Text != "" {
						prev.Text += "\n" + clean.Text
					} else {
						prev.Text = clean.Text
					}
				}
				if len(clean.FileRefs) > 0 {
					prev.FileRefs = append(prev.FileRefs, clean.FileRefs...)
				}
				continue
			}
		}
		merged = append(merged, clean)
	}
	if len(merged) > maxCount {
		merged = merged[len(merged)-maxCount:]
	}
	return merged
}

// ChatIncidentEvidenceFact links one extracted incident fact to its source message ID.
type ChatIncidentEvidenceFact struct {
	Fact  string `json:"fact"`
	By    string `json:"by,omitempty"`
	MsgID string `json:"msg_id,omitempty"`
}

// ChatIncidentTimeWindow describes the detected incident timeframe grounded in group chat evidence.
type ChatIncidentTimeWindow struct {
	Start        string   `json:"start,omitempty"`
	End          string   `json:"end,omitempty"`
	EvidenceMsgs []string `json:"evidence_msgs,omitempty"`
}

// ChatIncidentAffectedScope summarizes cluster/node/component/version entities mentioned in chat.
type ChatIncidentAffectedScope struct {
	Cluster         string   `json:"cluster,omitempty"`
	Nodes           []string `json:"nodes,omitempty"`
	Components      []string `json:"components,omitempty"`
	SoftwareVersion string   `json:"software_version,omitempty"`
}

// ChatIncidentRelatedFile maps a relevant log archive to its role in the incident.
type ChatIncidentRelatedFile struct {
	RefID    string `json:"ref_id,omitempty"`
	Filename string `json:"filename,omitempty"`
	Role     string `json:"role,omitempty"`
	MsgID    string `json:"msg_id,omitempty"`
}

// ChatIncidentSummary is the grounded SRE incident card extracted from group chat messages.
type ChatIncidentSummary struct {
	IncidentTitle string                     `json:"incident_title"`
	SeverityHint  string                     `json:"severity_hint,omitempty"`
	TimeWindow    ChatIncidentTimeWindow     `json:"time_window,omitempty"`
	AffectedScope ChatIncidentAffectedScope  `json:"affected_scope,omitempty"`
	Symptoms      []ChatIncidentEvidenceFact `json:"symptoms,omitempty"`
	ErrorSignals  []string                   `json:"error_signals,omitempty"`
	ActionsTaken  []ChatIncidentEvidenceFact `json:"actions_taken,omitempty"`
	RelatedFiles  []ChatIncidentRelatedFile  `json:"related_files,omitempty"`
	OpenQuestions []string                   `json:"open_questions,omitempty"`
}

func validateIncidentSummary(sum *ChatIncidentSummary, validMsgIDs map[string]struct{}, validRefIDs map[string]struct{}) {
	if sum == nil {
		return
	}
	filterMsgIDs := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if _, ok := validMsgIDs[id]; ok {
				out = append(out, id)
			}
		}
		return out
	}
	sum.TimeWindow.EvidenceMsgs = filterMsgIDs(sum.TimeWindow.EvidenceMsgs)
	for i := range sum.Symptoms {
		id := strings.TrimSpace(sum.Symptoms[i].MsgID)
		if _, ok := validMsgIDs[id]; !ok {
			sum.Symptoms[i].MsgID = ""
		}
	}
	for i := range sum.ActionsTaken {
		id := strings.TrimSpace(sum.ActionsTaken[i].MsgID)
		if _, ok := validMsgIDs[id]; !ok {
			sum.ActionsTaken[i].MsgID = ""
		}
	}
	var validFiles []ChatIncidentRelatedFile
	for _, rf := range sum.RelatedFiles {
		rid := strings.TrimSpace(rf.RefID)
		if rid != "" {
			if _, ok := validRefIDs[rid]; !ok {
				continue // drop hallucinated file reference
			}
		}
		mid := strings.TrimSpace(rf.MsgID)
		if _, ok := validMsgIDs[mid]; !ok {
			rf.MsgID = ""
		}
		validFiles = append(validFiles, rf)
	}
	sum.RelatedFiles = validFiles
}

var (
	ipAddrRe    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	nodeNameRe  = regexp.MustCompile(`(?i)\b(?:node[-_]?\d+|osd\.\d+|mon\.[a-z0-9-]+|mds\.[a-z0-9-]+)\b`)
	versionRe   = regexp.MustCompile(`(?i)\bv?\d+\.\d+\.\d+(?:[-_][a-z0-9]+)?\b`)
	timeStampRe = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?\b`)
)

func fallbackIncidentSummary(req model.ChatInboundRequest, msgs []model.ChatContextMessage, filePool []model.ChatFileRef, imageNotes []string) *ChatIncidentSummary {
	sum := &ChatIncidentSummary{
		IncidentTitle: truncateChatText(firstNonEmpty(stripLeadingMentions(req.Text), "群聊故障摘要"), 60),
		SeverityHint:  "medium",
	}
	seenNode := make(map[string]struct{})
	seenErr := make(map[string]struct{})
	var times []string
	var timeEv []string

	inspect := func(msgID, sender, text string) {
		low := strings.ToLower(text)
		for _, ip := range ipAddrRe.FindAllString(text, -1) {
			if _, ok := seenNode[ip]; !ok {
				seenNode[ip] = struct{}{}
				sum.AffectedScope.Nodes = append(sum.AffectedScope.Nodes, ip)
			}
		}
		for _, nn := range nodeNameRe.FindAllString(text, -1) {
			if _, ok := seenNode[nn]; !ok {
				seenNode[nn] = struct{}{}
				sum.AffectedScope.Nodes = append(sum.AffectedScope.Nodes, nn)
			}
		}
		if sum.AffectedScope.SoftwareVersion == "" {
			if v := versionRe.FindString(text); v != "" {
				sum.AffectedScope.SoftwareVersion = v
			}
		}
		if ts := timeStampRe.FindString(text); ts != "" {
			times = append(times, ts)
			if msgID != "" {
				timeEv = append(timeEv, msgID)
			}
		}
		isFault := false
		for _, kw := range []string{"报错", "错误", "异常", "超时", "卡顿", "挂了", "宕机", "失败", "slow", "timeout", "error", "fatal", "critical", "down", "hung", "panic", "oom"} {
			if strings.Contains(low, kw) {
				isFault = true
				break
			}
		}
		if strings.Contains(low, "fatal") || strings.Contains(low, "panic") || strings.Contains(low, "宕机") || strings.Contains(low, "oom") {
			sum.SeverityHint = "high"
		}
		if isFault && len(sum.Symptoms) < 5 {
			sum.Symptoms = append(sum.Symptoms, ChatIncidentEvidenceFact{
				Fact:  truncateChatText(text, 120),
				By:    sender,
				MsgID: msgID,
			})
			if _, dup := seenErr[text]; !dup && len(sum.ErrorSignals) < 3 {
				seenErr[text] = struct{}{}
				sum.ErrorSignals = append(sum.ErrorSignals, truncateChatText(text, 100))
			}
		}
	}

	for _, m := range msgs {
		inspect(m.MessageID, firstNonEmpty(m.SenderName, m.SenderID), m.Text)
	}
	if req.QuotedMessage != nil {
		inspect(req.QuotedMessage.MessageID, firstNonEmpty(req.QuotedMessage.SenderName, req.QuotedMessage.SenderID), sanitizeChatTextForLLM(req.QuotedMessage.Text))
	}
	for _, note := range imageNotes {
		note = strings.TrimSpace(note)
		if note != "" {
			sum.ErrorSignals = append(sum.ErrorSignals, "[截图] "+truncateChatText(note, 120))
		}
	}
	if len(times) > 0 {
		sum.TimeWindow.Start = times[0]
		sum.TimeWindow.End = times[len(times)-1]
		sum.TimeWindow.EvidenceMsgs = timeEv
	}
	for _, r := range filePool {
		if isUploadableChatFile(r) {
			sum.RelatedFiles = append(sum.RelatedFiles, ChatIncidentRelatedFile{
				RefID:    r.RefID,
				Filename: r.Name,
				Role:     "关联日志包",
				MsgID:    r.MessageID,
			})
		}
	}
	if len(sum.Symptoms) > 0 && (sum.IncidentTitle == "群聊故障摘要" || isUploadOnlyIntent(sum.IncidentTitle) || strings.Contains(sum.IncidentTitle, "总结")) {
		sum.IncidentTitle = truncateChatText(sum.Symptoms[0].Fact, 50)
	}
	return sum
}

func (s *Server) extractChatIncidentSummary(
	ctx context.Context,
	u *model.User,
	req model.ChatInboundRequest,
	filteredMsgs []model.ChatContextMessage,
	filePool []model.ChatFileRef,
	imageNotes []string,
) *ChatIncidentSummary {
	validMsgIDs := make(map[string]struct{})
	var ctxItems []map[string]interface{}
	for _, m := range filteredMsgs {
		if m.MessageID != "" {
			validMsgIDs[m.MessageID] = struct{}{}
		}
		item := map[string]interface{}{
			"msg_id": m.MessageID,
			"sender": firstNonEmpty(m.SenderName, m.SenderID),
			"text":   m.Text,
		}
		if !m.Timestamp.IsZero() {
			item["time"] = m.Timestamp.Local().Format("2006-01-02 15:04:05")
		}
		if len(m.FileRefs) > 0 {
			var names []string
			for _, f := range m.FileRefs {
				names = append(names, f.Name)
			}
			item["files"] = names
		}
		ctxItems = append(ctxItems, item)
	}
	if req.QuotedMessage != nil && req.QuotedMessage.MessageID != "" {
		validMsgIDs[req.QuotedMessage.MessageID] = struct{}{}
		if req.QuotedMessage.ParentQuote != nil && req.QuotedMessage.ParentQuote.MessageID != "" {
			validMsgIDs[req.QuotedMessage.ParentQuote.MessageID] = struct{}{}
		}
	}
	validRefIDs := make(map[string]struct{})
	for _, r := range filePool {
		if r.RefID != "" {
			validRefIDs[r.RefID] = struct{}{}
		}
	}

	payload := map[string]interface{}{
		"user_request":       sanitizeChatTextForLLM(stripLeadingMentions(req.Text)),
		"messages":           ctxItems,
		"available_files":    compactFilesForRouter(filePool),
		"image_observations": imageNotes,
	}
	if req.QuotedMessage != nil {
		payload["quoted_message"] = map[string]interface{}{
			"msg_id": req.QuotedMessage.MessageID,
			"sender": firstNonEmpty(req.QuotedMessage.SenderName, req.QuotedMessage.SenderID),
			"text":   sanitizeChatTextForLLM(req.QuotedMessage.Text),
		}
	}
	userJSON, _ := json.Marshal(payload)

	systemPrompt := `你是分布式存储 SRE 故障摘要提取器。请根据群聊消息、关联文件与截图观察，严格只输出一个 JSON 对象，禁止 markdown 代码块或编造事实。
Schema:
{
  "incident_title": "一句话故障标题",
  "severity_hint": "low|medium|high|critical",
  "time_window": {"start":"", "end":"", "evidence_msgs":["msg_id"]},
  "affected_scope": {"cluster":"", "nodes":[], "components":[], "software_version":""},
  "symptoms": [{"fact":"", "by":"", "msg_id":""}],
  "error_signals": ["关键报错或截图信息"],
  "actions_taken": [{"fact":"", "by":"", "msg_id":""}],
  "related_files": [{"ref_id":"必须来自 available_files[].ref_id", "filename":"", "role":"", "msg_id":""}],
  "open_questions": []
}
强约束：每条 msg_id 必须来自输入 messages/quoted_message；每个 ref_id 必须来自 available_files[].ref_id；未提及的字段留空。`

	var raw string
	var llmErr error
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if s.chatIntentCompleter != nil {
		raw, llmErr = s.chatIntentCompleter(callCtx, u.Username, systemPrompt, string(userJSON))
	} else if s.aiSvc != nil {
		raw, _, llmErr = s.aiSvc.CompleteDiagnosis(callCtx, u.Username, systemPrompt, string(userJSON))
	} else {
		llmErr = fmt.Errorf("AI service unavailable")
	}

	if llmErr == nil {
		var sum ChatIncidentSummary
		if err := json.Unmarshal([]byte(extractFirstJSONObject(raw)), &sum); err == nil && strings.TrimSpace(sum.IncidentTitle) != "" {
			validateIncidentSummary(&sum, validMsgIDs, validRefIDs)
			return &sum
		} else {
			log.Printf("[ChatGateway] incident summary JSON invalid user=%s err=%v; using deterministic fallback", u.Username, err)
		}
	} else {
		log.Printf("[ChatGateway] incident summary LLM failed user=%s err=%v; using deterministic fallback", u.Username, llmErr)
	}
	return fallbackIncidentSummary(req, filteredMsgs, filePool, imageNotes)
}

func buildSemanticArchiveTag(groupID string, sum *ChatIncidentSummary, filename string) string {
	parts := []string{"im"}
	if sum != nil {
		if len(sum.AffectedScope.Nodes) > 0 {
			parts = append(parts, sanitizeTagToken(sum.AffectedScope.Nodes[0], 10))
		}
		if len(sum.AffectedScope.Components) > 0 {
			parts = append(parts, sanitizeTagToken(sum.AffectedScope.Components[0], 10))
		}
	}
	if len(parts) == 1 && groupID != "" {
		parts = append(parts, sanitizeTagToken(groupID, 10))
	}
	if len(parts) == 1 && filename != "" {
		parts = append(parts, sanitizeTagToken(filename, 14))
	}
	parts = append(parts, time.Now().Format("01021504"))
	return strings.Join(parts, "-")
}

func buildArchiveRemark(sum *ChatIncidentSummary, fallbackText string) string {
	if sum == nil {
		return truncateChatText(strings.TrimSpace(fallbackText), 240)
	}
	var parts []string
	if strings.TrimSpace(sum.IncidentTitle) != "" {
		parts = append(parts, sum.IncidentTitle)
	}
	if sum.TimeWindow.Start != "" || sum.TimeWindow.End != "" {
		parts = append(parts, fmt.Sprintf("时间:%s~%s", sum.TimeWindow.Start, sum.TimeWindow.End))
	}
	if len(sum.AffectedScope.Nodes) > 0 {
		parts = append(parts, "节点:"+strings.Join(sum.AffectedScope.Nodes, ","))
	}
	if len(sum.AffectedScope.Components) > 0 {
		parts = append(parts, "组件:"+strings.Join(sum.AffectedScope.Components, ","))
	}
	if len(sum.ErrorSignals) > 0 {
		parts = append(parts, "报错:"+truncateChatText(sum.ErrorSignals[0], 80))
	}
	return truncateChatText(strings.Join(parts, " | "), 320)
}

func formatChatIncidentCard(sum *ChatIncidentSummary, uploadNote string) string {
	if sum == nil {
		return uploadNote
	}
	lines := []string{
		fmt.Sprintf("📋 群聊故障摘要：%s", sum.IncidentTitle),
	}
	if sum.SeverityHint != "" {
		lines = append(lines, fmt.Sprintf("- 严重级别倾向：%s", strings.ToUpper(sum.SeverityHint)))
	}
	if sum.TimeWindow.Start != "" || sum.TimeWindow.End != "" {
		tw := fmt.Sprintf("- 时间窗口：%s ~ %s", firstNonEmpty(sum.TimeWindow.Start, "?"), firstNonEmpty(sum.TimeWindow.End, "?"))
		if len(sum.TimeWindow.EvidenceMsgs) > 0 {
			tw += fmt.Sprintf("（证据：%s）", strings.Join(sum.TimeWindow.EvidenceMsgs, ","))
		}
		lines = append(lines, tw)
	}
	var scope []string
	if sum.AffectedScope.Cluster != "" {
		scope = append(scope, "集群:"+sum.AffectedScope.Cluster)
	}
	if len(sum.AffectedScope.Nodes) > 0 {
		scope = append(scope, "节点:"+strings.Join(sum.AffectedScope.Nodes, "、"))
	}
	if len(sum.AffectedScope.Components) > 0 {
		scope = append(scope, "组件:"+strings.Join(sum.AffectedScope.Components, "、"))
	}
	if sum.AffectedScope.SoftwareVersion != "" {
		scope = append(scope, "版本:"+sum.AffectedScope.SoftwareVersion)
	}
	if len(scope) > 0 {
		lines = append(lines, "- 影响范围："+strings.Join(scope, " · "))
	}
	if len(sum.Symptoms) > 0 {
		lines = append(lines, "- 关键故障现象：")
		for i, f := range sum.Symptoms {
			if i >= 5 {
				break
			}
			line := fmt.Sprintf("  %d. %s", i+1, f.Fact)
			var meta []string
			if f.By != "" {
				meta = append(meta, f.By)
			}
			if f.MsgID != "" {
				meta = append(meta, "证据:"+f.MsgID)
			}
			if len(meta) > 0 {
				line += "（" + strings.Join(meta, " · ") + "）"
			}
			lines = append(lines, line)
		}
	}
	if len(sum.ErrorSignals) > 0 {
		lines = append(lines, "- 关键报错信号："+truncateChatText(strings.Join(sum.ErrorSignals, "；"), 260))
	}
	if len(sum.ActionsTaken) > 0 {
		var acts []string
		for _, a := range sum.ActionsTaken {
			acts = append(acts, a.Fact)
		}
		lines = append(lines, "- 已采取操作："+truncateChatText(strings.Join(acts, "；"), 220))
	}
	if len(sum.RelatedFiles) > 0 {
		var files []string
		for _, rf := range sum.RelatedFiles {
			lbl := firstNonEmpty(rf.Filename, rf.RefID)
			if rf.Role != "" {
				lbl += "(" + rf.Role + ")"
			}
			files = append(files, lbl)
		}
		lines = append(lines, "- 关联日志包："+strings.Join(files, "、"))
	}
	if len(sum.OpenQuestions) > 0 {
		lines = append(lines, "- 待确认信息："+truncateChatText(strings.Join(sum.OpenQuestions, "；"), 180))
	}
	if strings.TrimSpace(uploadNote) != "" {
		lines = append(lines, "", uploadNote)
	}
	return strings.Join(lines, "\n")
}

func (s *Server) executeChatIncidentSummary(
	ctx context.Context,
	u *model.User,
	req model.ChatInboundRequest,
	withUpload bool,
	merge bool,
	targetRefIDs []string,
	followUp *model.ChatBridgeUploadFollowUp,
) model.ChatInboundResponse {
	cfg := s.effectiveChatGatewayConfig()
	if !cfg.IsGroupContextEnabled() && len(req.RecentMessages) == 0 && req.QuotedMessage == nil && len(req.Images) == 0 {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "context_disabled",
			ReplyText:      "当前管理员未启用群聊上下文摘要功能，请引用包含故障描述的消息或联系管理员开启。",
			MentionUserIDs: []string{req.SenderID},
		}
	}

	filteredMsgs := filterAndMergeContextMessages(req.RecentMessages, cfg.ContextWindowMinutes, 60)
	filePool := collectChatFilePool(req)
	if len(filteredMsgs) == 0 && req.QuotedMessage == nil && len(filePool) == 0 && len(req.Images) == 0 {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "summary_empty",
			ReplyText:      "未检测到可用的群聊上下文消息或附件，请确认桥接端已开启 context_event 上报或直接引用故障消息。",
			MentionUserIDs: []string{req.SenderID},
		}
	}

	imageNotes := s.extractChatImageObservations(ctx, u, req)
	sum := s.extractChatIncidentSummary(ctx, u, req, filteredMsgs, filePool, imageNotes)
	card := formatChatIncidentCard(sum, "")
	remark := buildArchiveRemark(sum, req.Text)
	swVersion := ""
	if sum != nil {
		swVersion = strings.TrimSpace(sum.AffectedScope.SoftwareVersion)
	}

	if !withUpload {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "incident_summary",
			ReplyText:      card,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// Resolve target files from explicit planner targetRefIDs, grounded related_files, or direct attachments.
	var refIDs []string
	refIDs = append(refIDs, targetRefIDs...)
	if len(refIDs) == 0 && sum != nil {
		for _, rf := range sum.RelatedFiles {
			if strings.TrimSpace(rf.RefID) != "" {
				refIDs = append(refIDs, rf.RefID)
			}
		}
	}
	chosen := resolveDecisionTargetRefs(refIDs, filePool, req)
	if len(chosen) > 0 {
		tagBase := buildSemanticArchiveTag(req.GroupID, sum, chosen[0].Name)
		return s.planChatFileUpload(u, req, chosen, merge, tagBase, remark, swVersion, card, followUp, card)
	}
	if uploadable := filterUploadableRefs(filePool); len(uploadable) > 0 {
		header := card + "\n\n检测到多个候选日志包，请回复编号选择要上传的文件（支持多选如 `1,2` 或 `全部`）："
		return s.promptConfirmUpload(u, req, uploadable, merge, card, swVersion, followUp, header)
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "incident_summary",
		ReplyText:      card + "\n\n未检测到待上传的日志包附件。",
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) extractChatImageObservations(ctx context.Context, u *model.User, req model.ChatInboundRequest) []string {
	if len(req.Images) == 0 {
		return nil
	}
	var notes []string
	var visionImgs []ai.VisionImage
	for _, img := range req.Images {
		if ocr := strings.TrimSpace(img.OCRText); ocr != "" {
			notes = append(notes, sanitizeChatTextForLLM(ocr))
		}
		if len(visionImgs) < 3 && strings.TrimSpace(img.Base64Data) != "" {
			mime := strings.TrimSpace(img.MimeType)
			if mime == "" {
				mime = "image/png"
			}
			visionImgs = append(visionImgs, ai.VisionImage{
				Name:       img.Name,
				MimeType:   mime,
				Base64Data: img.Base64Data,
			})
		}
	}
	if len(visionImgs) == 0 || (s.chatVisionCompleter == nil && s.aiSvc == nil) {
		return notes
	}
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	sysPrompt := "你是分布式存储 SRE 专家。请精准提取截图中的报错码、异常栈、节点/IP、时间点与指标异常，输出简洁中文要点，严禁编造截图中不存在的内容。"
	userPrompt := "请识别并提取这些故障截图中的关键错误信息。"
	var out string
	var err error
	if s.chatVisionCompleter != nil {
		out, err = s.chatVisionCompleter(callCtx, u.Username, sysPrompt, userPrompt, visionImgs)
	} else {
		out, _, err = s.aiSvc.CompleteVisionAnalysis(callCtx, u.Username, sysPrompt, userPrompt, visionImgs)
	}
	if err != nil {
		log.Printf("[ChatGateway] vision extraction degraded gracefully user=%s msg=%s err=%v", u.Username, req.MessageID, err)
		return notes
	}
	if trimmed := strings.TrimSpace(out); trimmed != "" {
		notes = append(notes, sanitizeChatTextForLLM(trimmed))
	}
	return notes
}
