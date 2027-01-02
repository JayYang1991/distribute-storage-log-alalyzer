package manager

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) recordIMActionAudit(entry model.IMActionAuditLog) {
	if s.store == nil || strings.TrimSpace(entry.Action) == "" {
		return
	}
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = diagnosis.ID("imaud-")
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	entry.Summary = truncateChatText(strings.TrimSpace(entry.Summary), 600)
	entry.ErrorMsg = truncateChatText(strings.TrimSpace(entry.ErrorMsg), 300)
	if strings.TrimSpace(entry.Status) == "" {
		entry.Status = "success"
	}
	_ = s.store.SaveIMActionAudit(&entry)
}

// classifyIMInboundAction maps a ChatInboundResponse.Action to (category, status, shouldAudit).
// Read-only queries, help text, ignored/deduped messages are intentionally excluded.
func classifyIMInboundAction(action string) (category, status string, shouldAudit bool) {
	a := strings.ToLower(strings.TrimSpace(action))
	switch a {
	case "", "ignored", "deduplicated", "help", "health", "quick_query",
		"report", "task_result", "list_archives", "search_logs", "logkb",
		"pipeline_status", "task_status", "summarize_incident", "missing_attachment",
		"unsupported_file", "not_found", "clarify", "executor_done":
		return "", "", false
	case "upload_pending", "require_upload_tag":
		return "upload", "pending", true
	case "upload_ack":
		return "upload", "success", true
	case "upload_failed", "file_too_large", "quota_exceeded":
		return "upload", "failed", true
	case "confirm_upload", "confirm_squad", "confirm_action", "draft_created", "symptom_required":
		return "confirm", "pending", true
	case "draft_cancelled":
		return "confirm", "cancelled", true
	case "task_created", "create_squad_task", "create_solo_task":
		return "diagnosis", "success", true
	case "report_regenerating":
		return "diagnosis", "pending", true
	case "task_resumed", "solo_turn_sent", "squad_followup_sent", "task_steered", "task_retried", "stage_injected", "directive_added", "comment_posted":
		return "diagnosis", "success", true
	case "task_cancelled", "solo_turn_cancelled":
		return "control", "cancelled", true
	case "archive_rotated", "session_reset":
		return "control", "success", true
	case "pipeline_started":
		return "pipeline", "pending", true
	case "pipeline_cancelled":
		return "pipeline", "cancelled", true
	case "executor_cancelled":
		return "control", "cancelled", true
	case "forbidden":
		return "control", "denied", true
	case "error":
		return "control", "failed", true
	default:
		return "", "", false
	}
}

// classifyIMNonQueryMCPTool returns (category, shouldAudit) for MCP tool calls executed
// inside an IM session context. Pure read-only tools return shouldAudit=false.
func classifyIMNonQueryMCPTool(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "im_trigger_upload":
		return "upload", true
	case "submit_chat_pipeline", "cancel_chat_pipeline":
		return "pipeline", true
	case "create_squad_task", "create_solo_task", "send_solo_turn", "upload_task_artifact", "post_task_comment", "rerun_task", "regenerate_task_report", "send_task_report", "escalate_solo_task", "steer_task", "answer_blocking_question":
		return "diagnosis", true
	case "cancel_task", "delete_task", "reset_chat_session":
		return "control", true
	case "delete_archive", "update_archive_meta", "pin_archive", "rediagnose_archive", "reextract_archive", "create_share_link",
		"update_runtime", "delete_runtime", "bind_agent_executor", "clean_runtime_storage", "bind_chat_gateway_executor",
		"upsert_agent", "upsert_squad", "update_report_policy", "manage_alarm", "set_node_maintenance", "switch_ai_config", "toggle_rule", "review_noise_proposal",
		"trigger_autopilot", "manage_autopilot", "mark_inbox_read", "import_system_config":
		return "mcp_write", true
	default:
		return "", false
	}
}

func (s *Server) auditIMInboundResponse(req model.ChatInboundRequest, u *model.User, routingMode string, resp model.ChatInboundResponse, durationMs int64) {
	category, status, ok := classifyIMInboundAction(resp.Action)
	if !ok {
		return
	}
	username := req.SenderID
	userRole := ""
	if u != nil {
		username = u.Username
		userRole = u.Role
	}
	arcID := ""
	if len(resp.ArchiveIDs) > 0 {
		arcID = resp.ArchiveIDs[0]
	}
	targetID := firstNonEmpty(resp.PipelineID, resp.JobID, arcID, resp.DraftID)
	s.recordIMActionAudit(model.IMActionAuditLog{
		Channel:     firstNonEmpty(req.Channel, "im"),
		GroupID:     req.GroupID,
		ThreadID:    req.ThreadID,
		MessageID:   req.MessageID,
		SenderID:    req.SenderID,
		Username:    username,
		UserRole:    userRole,
		RoutingMode: firstNonEmpty(routingMode, "builtin"),
		Category:    category,
		Action:      resp.Action,
		TargetID:    targetID,
		ArchiveID:   arcID,
		JobID:       resp.JobID,
		PipelineID:  resp.PipelineID,
		Summary:     firstNonEmpty(resp.ReplyText, req.Text),
		Status:      status,
		DurationMs:  durationMs,
	})
}

func (s *Server) auditIMMCPToolCall(sess *chatEphemeralMCPSession, u *model.User, routingMode, toolName string, args map[string]interface{}, result interface{}, callErr error, durationMs int64) {
	category, ok := classifyIMNonQueryMCPTool(toolName)
	if !ok {
		return
	}
	channel, groupID, threadID, msgID, senderID := "im", "", "", "", ""
	if sess != nil {
		channel = firstNonEmpty(sess.InboundReq.Channel, "im")
		groupID = sess.InboundReq.GroupID
		threadID = sess.InboundReq.ThreadID
		msgID = sess.InboundReq.MessageID
		senderID = sess.InboundReq.SenderID
	}
	username, userRole := senderID, ""
	if u != nil {
		username = u.Username
		userRole = u.Role
	}
	status := "success"
	errMsg := ""
	if callErr != nil {
		errMsg = callErr.Error()
		if strings.Contains(errMsg, "无权") || strings.Contains(strings.ToLower(errMsg), "forbidden") || strings.Contains(errMsg, "权限") {
			status = "denied"
		} else {
			status = "failed"
		}
	}
	arcID := mcpArgString(args, "archive_id")
	if arcID == "" {
		if ids := mcpArgStringSlice(args, "archive_ids"); len(ids) > 0 {
			arcID = ids[0]
		}
	}
	jobID := mcpArgString(args, "job_id")
	pipeID := mcpArgString(args, "pipeline_id")
	if resMap, ok := result.(map[string]interface{}); ok {
		if jobID == "" {
			if v, ok := resMap["job_id"].(string); ok {
				jobID = v
			}
		}
		if pipeID == "" {
			if v, ok := resMap["pipeline_id"].(string); ok {
				pipeID = v
			}
		}
		if arcID == "" {
			if v, ok := resMap["archive_id"].(string); ok {
				arcID = v
			}
		}
	}
	argsJSON, _ := json.Marshal(args)
	targetID := firstNonEmpty(pipeID, jobID, arcID, mcpArgString(args, "runtime_id"), mcpArgString(args, "id"), mcpArgString(args, "rule_id"))
	s.recordIMActionAudit(model.IMActionAuditLog{
		Channel:     channel,
		GroupID:     groupID,
		ThreadID:    threadID,
		MessageID:   msgID,
		SenderID:    senderID,
		Username:    username,
		UserRole:    userRole,
		RoutingMode: firstNonEmpty(routingMode, "executor_mcp"),
		Category:    category,
		Action:      toolName,
		TargetID:    targetID,
		ArchiveID:   arcID,
		JobID:       jobID,
		PipelineID:  pipeID,
		ToolName:    toolName,
		Summary:     truncateChatText(string(argsJSON), 500),
		Status:      status,
		ErrorMsg:    errMsg,
		DurationMs:  durationMs,
	})
}

func (s *Server) parseIMActionAuditFilter(r *http.Request) model.IMActionAuditFilter {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	f := model.IMActionAuditFilter{
		Channel:     r.URL.Query().Get("channel"),
		GroupID:     r.URL.Query().Get("group_id"),
		Username:    r.URL.Query().Get("username"),
		RoutingMode: r.URL.Query().Get("routing_mode"),
		Category:    r.URL.Query().Get("category"),
		Action:      r.URL.Query().Get("action"),
		Status:      r.URL.Query().Get("status"),
		Keyword:     r.URL.Query().Get("keyword"),
		Page:        page,
		PageSize:    pageSize,
	}
	if startStr := r.URL.Query().Get("start_time"); startStr != "" {
		if t, err := parseFlexTime(startStr); err == nil {
			f.StartTime = &t
		}
	}
	if endStr := r.URL.Query().Get("end_time"); endStr != "" {
		if t, err := parseFlexTime(endStr); err == nil {
			f.EndTime = &t
		}
	}
	return f
}

// handleIMActionAuditLogs handles GET /api/audit/im-actions.
func (s *Server) handleIMActionAuditLogs(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil || u == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditView) {
		http.Error(w, "缺少查看审计日志权限 (audit:view)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	f := s.parseIMActionAuditFilter(r)
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 20
	}
	logs, total, stats, err := s.store.GetIMActionAudits(f)
	if err != nil {
		http.Error(w, "获取 IM 动作审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"logs":      logs,
		"total":     total,
		"page":      f.Page,
		"page_size": f.PageSize,
		"stats":     stats,
	})
}

// handleIMActionAuditExport handles GET /api/audit/im-actions/export (UTF-8 BOM CSV).
func (s *Server) handleIMActionAuditExport(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil || u == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditExport) {
		http.Error(w, "缺少导出审计日志权限 (audit:export)", http.StatusForbidden)
		return
	}
	f := s.parseIMActionAuditFilter(r)
	f.Page = 1
	f.PageSize = 200
	logs, _, _, err := s.store.GetIMActionAudits(f)
	if err != nil {
		http.Error(w, "导出 IM 动作审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"im_action_audit_%s.csv\"", time.Now().Format("20060102_150405")))
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"ID", "时间", "渠道", "群聊ID", "操作人", "路由模式", "分类", "动作", "归档ID", "任务ID", "流水线ID", "工具名", "状态", "耗时ms", "摘要", "错误"})
	for _, rec := range logs {
		_ = cw.Write([]string{
			rec.ID,
			rec.Timestamp.Local().Format("2006-01-02 15:04:05"),
			rec.Channel,
			rec.GroupID,
			rec.Username,
			rec.RoutingMode,
			rec.Category,
			rec.Action,
			rec.ArchiveID,
			rec.JobID,
			rec.PipelineID,
			rec.ToolName,
			rec.Status,
			strconv.FormatInt(rec.DurationMs, 10),
			rec.Summary,
			rec.ErrorMsg,
		})
	}
	cw.Flush()
}

// handleIMActionAuditClear handles POST /api/audit/im-actions/clear.
func (s *Server) handleIMActionAuditClear(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil || u == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditClear) {
		http.Error(w, "缺少清空审计日志权限 (audit:clear)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.store.ClearIMActionAudits(); err != nil {
		http.Error(w, "清空 IM 动作审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.RecordAuditLog(r, u, "IM审计", "清空IM动作审计", "im_audit_logs_v1", "IM动作审计日志", "管理员清空独立 IM 动作审计日志", "success", "", 0)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}
