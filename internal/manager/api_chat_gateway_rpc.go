package manager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) registerChatRPCSubscriber(channel string) (chan model.ChatBridgeRPCRequest, func()) {
	ch := strings.TrimSpace(channel)
	sub := make(chan model.ChatBridgeRPCRequest, 16)
	s.chatRPCMu.Lock()
	if s.chatRPCSubs == nil {
		s.chatRPCSubs = make(map[string]map[chan model.ChatBridgeRPCRequest]struct{})
	}
	if s.chatRPCSubs[ch] == nil {
		s.chatRPCSubs[ch] = make(map[chan model.ChatBridgeRPCRequest]struct{})
	}
	s.chatRPCSubs[ch][sub] = struct{}{}
	s.chatRPCMu.Unlock()

	unsub := func() {
		s.chatRPCMu.Lock()
		if m, ok := s.chatRPCSubs[ch]; ok {
			delete(m, sub)
			if len(m) == 0 {
				delete(s.chatRPCSubs, ch)
			}
		}
		s.chatRPCMu.Unlock()
	}
	return sub, unsub
}

func (s *Server) callChatBridgeRPC(ctx context.Context, req model.ChatBridgeRPCRequest) (model.ChatBridgeRPCReply, error) {
	req.Channel = strings.TrimSpace(req.Channel)
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.Method = strings.TrimSpace(req.Method)
	if req.GroupID == "" || req.Method == "" {
		return model.ChatBridgeRPCReply{}, errors.New("group_id and method are required for bridge RPC")
	}
	if req.RPCID == "" {
		req.RPCID = diagnosis.ID("crpc-")
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now().UTC()
	}

	replyCh := make(chan model.ChatBridgeRPCReply, 1)

	s.chatRPCMu.Lock()
	if s.chatRPCPending == nil {
		s.chatRPCPending = make(map[string]chan model.ChatBridgeRPCReply)
	}
	var targets []chan model.ChatBridgeRPCRequest
	if req.Channel != "" {
		for sub := range s.chatRPCSubs[req.Channel] {
			targets = append(targets, sub)
		}
	}
	if len(targets) == 0 {
		// Fall back to wildcard SSE subscribers (connected without channel filter).
		for sub := range s.chatRPCSubs[""] {
			targets = append(targets, sub)
		}
	}
	if len(targets) == 0 && req.Channel == "" {
		for _, m := range s.chatRPCSubs {
			for sub := range m {
				targets = append(targets, sub)
			}
		}
	}
	if len(targets) == 0 {
		s.chatRPCMu.Unlock()
		return model.ChatBridgeRPCReply{}, fmt.Errorf("当前没有在线的 chat-bridge SSE 连接（channel=%s）", firstNonEmpty(req.Channel, "any"))
	}
	s.chatRPCPending[req.RPCID] = replyCh
	dispatched := 0
	for _, sub := range targets {
		select {
		case sub <- req:
			dispatched++
		default:
		}
	}
	if dispatched == 0 {
		delete(s.chatRPCPending, req.RPCID)
		s.chatRPCMu.Unlock()
		return model.ChatBridgeRPCReply{}, errors.New("chat-bridge RPC 发送缓冲区已满")
	}
	s.chatRPCMu.Unlock()

	defer func() {
		s.chatRPCMu.Lock()
		delete(s.chatRPCPending, req.RPCID)
		s.chatRPCMu.Unlock()
	}()

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	select {
	case rep := <-replyCh:
		if strings.TrimSpace(rep.Error) != "" {
			return rep, errors.New(rep.Error)
		}
		return rep, nil
	case <-waitCtx.Done():
		return model.ChatBridgeRPCReply{}, fmt.Errorf("等待 chat-bridge RPC 响应超时 (%s)", req.Method)
	}
}

func (s *Server) handleChatBridgeRPCReply(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	var rep model.ChatBridgeRPCReply
	if err := decodeAgentJSON(w, r, &rep); err != nil {
		writeAgentError(w, err)
		return
	}
	rpcID := strings.TrimSpace(rep.RPCID)
	if rpcID == "" {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "rpc_id is required"})
		return
	}

	s.chatRPCMu.Lock()
	ch := s.chatRPCPending[rpcID]
	if ch != nil {
		delete(s.chatRPCPending, rpcID)
	}
	s.chatRPCMu.Unlock()

	if ch == nil {
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "delivered": false})
		return
	}
	select {
	case ch <- rep:
	default:
	}
	writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "delivered": true})
}

func (s *Server) mcpIMGetContext(ctx context.Context, _ *model.User, args map[string]interface{}) (interface{}, error) {
	sess := chatMCPSessionFromContext(ctx)
	channel := strings.TrimSpace(mcpArgString(args, "channel"))
	groupID := strings.TrimSpace(mcpArgString(args, "group_id"))
	messageID := strings.TrimSpace(mcpArgString(args, "message_id"))
	keyword := strings.ToLower(strings.TrimSpace(mcpArgString(args, "keyword")))
	windowMinutes := mcpArgInt(args, "window_minutes", s.effectiveChatGatewayConfig().ContextWindowMinutes)
	if windowMinutes <= 0 {
		windowMinutes = 120
	}
	limit := mcpArgInt(args, "limit", 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	refresh := mcpArgBool(args, "refresh_from_bridge")

	var msgs []model.ChatContextMessage
	var quoted *model.ChatQuotedMessage
	if sess != nil {
		if channel == "" {
			channel = sess.InboundReq.Channel
		}
		if groupID == "" {
			groupID = sess.InboundReq.GroupID
		}
		msgs = append(msgs, sess.InboundReq.RecentMessages...)
		quoted = sess.InboundReq.QuotedMessage
	}
	if groupID == "" {
		return nil, errors.New("group_id is required when outside an IM session")
	}

	source := "session"
	if messageID != "" {
		rep, err := s.callChatBridgeRPC(ctx, model.ChatBridgeRPCRequest{
			Channel:   channel,
			GroupID:   groupID,
			Method:    "fetch_message",
			MessageID: messageID,
		})
		if err != nil {
			return nil, err
		}
		if rep.QuotedMessage != nil {
			q := *rep.QuotedMessage
			q.Text = sanitizeChatTextForLLM(q.Text)
			return map[string]interface{}{
				"channel":        channel,
				"group_id":       groupID,
				"source":         "bridge_rpc",
				"quoted_message": q,
			}, nil
		}
		return map[string]interface{}{
			"channel":        channel,
			"group_id":       groupID,
			"source":         "bridge_rpc",
			"quoted_message": nil,
		}, nil
	}

	threadID := strings.TrimSpace(mcpArgString(args, "thread_id"))
	if threadID == "" && sess != nil {
		threadID = strings.TrimSpace(sess.InboundReq.ThreadID)
	}
	var sessionMem map[string]interface{}
	if s.store != nil {
		if chatSess, err := s.store.GetChatSession(channel, groupID, threadID); err == nil && chatSess != nil {
			sessionMem = compactChatSessionMemoryData(chatSess)
		}
	}

	if refresh || len(msgs) == 0 {
		rep, err := s.callChatBridgeRPC(ctx, model.ChatBridgeRPCRequest{
			Channel:       channel,
			GroupID:       groupID,
			Method:        "fetch_history",
			WindowMinutes: windowMinutes,
			Limit:         limit,
			Keyword:       keyword,
		})
		if err != nil {
			if len(msgs) == 0 && sessionMem == nil {
				return nil, err
			}
			if len(msgs) == 0 && sessionMem != nil {
				source = "session_memory"
			} else {
				source = "session_fallback"
			}
		} else {
			msgs = rep.Messages
			source = "bridge_rpc"
			if sess != nil && len(rep.Files) > 0 {
				sess.mu.Lock()
				seen := make(map[string]struct{}, len(sess.FilePool))
				for _, r := range sess.FilePool {
					seen[firstNonEmpty(r.IMFileKey, r.RefID)] = struct{}{}
				}
				for _, rf := range rep.Files {
					k := firstNonEmpty(rf.IMFileKey, rf.RefID)
					if _, dup := seen[k]; !dup {
						seen[k] = struct{}{}
						sess.FilePool = append(sess.FilePool, normalizeChatFileRef(rf, "recent", rf.MessageID, rf.SenderID, len(sess.FilePool)+1))
					}
				}
				sess.mu.Unlock()
			}
		}
	}

	filtered := filterAndMergeContextMessages(msgs, windowMinutes, limit)
	if keyword != "" {
		var matched []model.ChatContextMessage
		for _, m := range filtered {
			if strings.Contains(strings.ToLower(m.Text), keyword) || strings.Contains(strings.ToLower(m.SenderID), keyword) {
				matched = append(matched, m)
			}
		}
		filtered = matched
	}
	res := map[string]interface{}{
		"channel":  channel,
		"group_id": groupID,
		"source":   source,
		"count":    len(filtered),
		"messages": filtered,
	}
	if sessionMem != nil {
		res["session_memory"] = sessionMem
	}
	if quoted != nil {
		qc := *quoted
		qc.Text = sanitizeChatTextForLLM(qc.Text)
		res["quoted_message"] = qc
	}
	return res, nil
}

func (s *Server) mcpIMListFiles(ctx context.Context, _ *model.User, args map[string]interface{}) (interface{}, error) {
	sess := chatMCPSessionFromContext(ctx)
	channel := strings.TrimSpace(mcpArgString(args, "channel"))
	groupID := strings.TrimSpace(mcpArgString(args, "group_id"))
	onlyUploadable := mcpArgBool(args, "only_uploadable")
	refresh := mcpArgBool(args, "refresh_from_bridge")

	var pool []model.ChatFileRef
	if sess != nil {
		if channel == "" {
			channel = sess.InboundReq.Channel
		}
		if groupID == "" {
			groupID = sess.InboundReq.GroupID
		}
		sess.mu.Lock()
		pool = append([]model.ChatFileRef(nil), sess.FilePool...)
		sess.mu.Unlock()
	}
	if groupID == "" {
		return nil, errors.New("group_id is required when outside an IM session")
	}

	source := "session"
	if refresh || len(pool) == 0 {
		rep, err := s.callChatBridgeRPC(ctx, model.ChatBridgeRPCRequest{
			Channel: channel,
			GroupID: groupID,
			Method:  "list_files",
		})
		if err != nil {
			if len(pool) == 0 {
				return nil, err
			}
		} else {
			source = "bridge_rpc"
			seen := make(map[string]struct{}, len(pool))
			for _, r := range pool {
				seen[firstNonEmpty(r.IMFileKey, r.RefID)] = struct{}{}
			}
			for _, r := range rep.Files {
				norm := normalizeChatFileRef(r, "recent", r.MessageID, r.SenderID, len(pool)+1)
				k := firstNonEmpty(norm.IMFileKey, norm.RefID)
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					pool = append(pool, norm)
				}
			}
			if sess != nil {
				sess.mu.Lock()
				sess.FilePool = append([]model.ChatFileRef(nil), pool...)
				sess.mu.Unlock()
			}
		}
	}

	items := make([]map[string]interface{}, 0, len(pool))
	for _, r := range pool {
		uploadable := isUploadableChatFile(r)
		if onlyUploadable && !uploadable {
			continue
		}
		entry := map[string]interface{}{
			"ref_id":      r.RefID,
			"im_file_key": r.IMFileKey,
			"name":        r.Name,
			"kind":        r.Kind,
			"uploadable":  uploadable,
			"size":        r.Size,
			"sender_id":   r.SenderID,
			"source":      r.Source,
			"message_id":  r.MessageID,
		}
		if r.Snippet != "" {
			entry["snippet"] = r.Snippet
		}
		if ex := s.findExistingUploadedArchive(channel, groupID, r); ex != nil {
			entry["already_uploaded_archive_id"] = ex.ArchiveID
		}
		items = append(items, entry)
	}
	return map[string]interface{}{
		"channel":  channel,
		"group_id": groupID,
		"source":   source,
		"count":    len(items),
		"files":    items,
	}, nil
}

func (s *Server) mcpIMTriggerUpload(ctx context.Context, u *model.User, args map[string]interface{}) (interface{}, error) {
	sess := chatMCPSessionFromContext(ctx)
	if sess == nil {
		return nil, errors.New("im_trigger_upload 仅可在 IM 会话执行器上下文中调用")
	}
	targetIDs := mcpArgStringSlice(args, "target_ref_ids")
	if len(targetIDs) == 0 {
		return nil, errors.New("target_ref_ids 不能为空，请先调用 im_list_files 获取真实 ref_id")
	}
	sess.mu.Lock()
	pool := append([]model.ChatFileRef(nil), sess.FilePool...)
	sess.mu.Unlock()

	byID := make(map[string]model.ChatFileRef, len(pool))
	for _, r := range pool {
		byID[r.RefID] = r
	}
	var chosen []model.ChatFileRef
	seen := make(map[string]struct{})
	for _, id := range targetIDs {
		id = strings.TrimSpace(id)
		r, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("未找到 ref_id=%q 对应的文件，禁止编造 ID", id)
		}
		if _, dup := seen[r.RefID]; !dup {
			seen[r.RefID] = struct{}{}
			chosen = append(chosen, r)
		}
	}

	merge := mcpArgBool(args, "merge_archives")
	remark := mcpArgString(args, "remark")
	swVersion := mcpArgString(args, "software_version")
	incidentSummary := mcpArgString(args, "incident_summary")
	tags := mcpArgStringSlice(args, "tags")
	tagBase := ""
	if len(tags) > 0 {
		tagBase = tags[0]
	}

	followUpMode := strings.ToLower(strings.TrimSpace(mcpArgString(args, "follow_up_mode")))
	var fu *model.ChatBridgeUploadFollowUp
	if sqID := mcpArgString(args, "follow_up_squad_id"); sqID != "" {
		fu = &model.ChatBridgeUploadFollowUp{
			Kind:        "squad",
			SquadID:     sqID,
			Title:       mcpArgString(args, "follow_up_title"),
			Description: firstNonEmpty(incidentSummary, remark),
		}
	} else if agID := mcpArgString(args, "follow_up_agent_id"); agID != "" {
		fu = &model.ChatBridgeUploadFollowUp{
			Kind:        "solo",
			AgentID:     agID,
			Title:       mcpArgString(args, "follow_up_title"),
			Description: firstNonEmpty(incidentSummary, remark),
		}
	} else if followUpMode == "report" || followUpMode == "upload_and_report" || followUpMode == "auto_report" {
		fu = &model.ChatBridgeUploadFollowUp{
			Kind:        "report",
			Title:       mcpArgString(args, "follow_up_title"),
			Description: firstNonEmpty(incidentSummary, remark),
		}
	}

	resp := s.planChatFileUpload(u, sess.InboundReq, chosen, merge, tagBase, remark, swVersion, incidentSummary, fu, "")
	if resp.Action == "forbidden" || resp.Action == "unsupported_file" || resp.Action == "file_too_large" || resp.Action == "quota_exceeded" || resp.Action == "missing_attachment" || resp.Action == "rate_limited" {
		return nil, errors.New(resp.ReplyText)
	}
	if resp.Action == "require_upload_tag" {
		sess.setDraft(resp.DraftID, resp.BindingID)
		return map[string]interface{}{
			"status":     "require_upload_tag",
			"draft_id":   resp.DraftID,
			"binding_id": resp.BindingID,
			"reply_hint": resp.ReplyText,
			"message":    "私聊上传不会自动生成标签，请直接向用户转述 reply_hint，引导用户回复归档标签（不要自行编造标签重试）。",
		}, nil
	}
	if resp.Action == "upload_ack" {
		sess.addArchiveIDs(resp.ArchiveIDs)
		out := map[string]interface{}{
			"status":      "reused",
			"archive_ids": resp.ArchiveIDs,
			"web_url":     resp.WebURL,
			"reply_hint":  resp.ReplyText,
		}
		if fu != nil && fu.Kind == "report" && len(resp.ArchiveIDs) > 0 {
			if p, pErr := s.createChatPipeline(u, chatPipelineStartParams{
				SourceMode:       "executor_mcp",
				Preset:           "upload_and_report",
				Channel:          firstNonEmpty(sess.InboundReq.Channel, "im"),
				GroupID:          sess.InboundReq.GroupID,
				ThreadID:         sess.InboundReq.ThreadID,
				ReplyToMessageID: sess.InboundReq.MessageID,
				ArchiveIDs:       resp.ArchiveIDs,
				IncidentSummary:  incidentSummary,
				AlreadyUploaded:  true,
			}); pErr == nil && p != nil {
				out["pipeline_id"] = p.ID
				out["pipeline_status"] = p.Status
			}
		}
		return out, nil
	}
	sess.addBridgeActions(resp.BridgeActions)
	sess.addArchiveIDs(resp.ArchiveIDs)
	actionID := ""
	if len(resp.BridgeActions) > 0 {
		actionID = resp.BridgeActions[0].ActionID
	}
	out := map[string]interface{}{
		"status":             "accepted",
		"action_id":          actionID,
		"reused_archive_ids": resp.ArchiveIDs,
		"queued_files_count": len(chosen),
		"merge_archives":     merge && len(chosen) > 1,
		"reply_hint":         resp.ReplyText,
	}
	if fu != nil && fu.Kind == "report" && actionID != "" {
		if p, pErr := s.createChatPipeline(u, chatPipelineStartParams{
			SourceMode:       "executor_mcp",
			Preset:           "upload_and_report",
			Channel:          firstNonEmpty(sess.InboundReq.Channel, "im"),
			GroupID:          sess.InboundReq.GroupID,
			ThreadID:         sess.InboundReq.ThreadID,
			ReplyToMessageID: sess.InboundReq.MessageID,
			UploadActionID:   actionID,
			ArchiveIDs:       resp.ArchiveIDs,
			IncidentSummary:  incidentSummary,
		}); pErr == nil && p != nil {
			out["pipeline_id"] = p.ID
			out["pipeline_status"] = p.Status
		}
	}
	return out, nil
}
