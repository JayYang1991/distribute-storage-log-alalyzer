package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestIMActionAuditClassifiers(t *testing.T) {
	readOnlyInbound := []string{"ignored", "deduplicated", "help", "health", "quick_query", "report", "task_result", "list_archives", "search_logs", "pipeline_status"}
	for _, act := range readOnlyInbound {
		if _, _, ok := classifyIMInboundAction(act); ok {
			t.Errorf("expected read-only inbound action %q not to be audited", act)
		}
	}
	nonQueryInbound := map[string]string{
		"upload_pending":      "upload",
		"upload_ack":          "upload",
		"task_created":        "diagnosis",
		"report_regenerating": "diagnosis",
		"task_cancelled":      "control",
		"pipeline_started":    "pipeline",
		"pipeline_cancelled":  "pipeline",
		"confirm_squad":       "confirm",
		"forbidden":           "control",
	}
	for act, wantCat := range nonQueryInbound {
		cat, _, ok := classifyIMInboundAction(act)
		if !ok || cat != wantCat {
			t.Errorf("classifyIMInboundAction(%q) = (%q, %v), want (%q, true)", act, cat, ok, wantCat)
		}
	}
	if cat, status, ok := classifyIMInboundAction("session_reset"); !ok || cat != "control" || status != "success" {
		t.Errorf("classifyIMInboundAction(session_reset) = (%q, %q, %v), want (control, success, true)", cat, status, ok)
	}

	readOnlyTools := []string{"im_get_context", "im_list_files", "list_archives", "get_archive_report", "search_logs", "get_chat_pipeline", "wait_for_task", "list_archive_chat_media", "get_report_policy", "get_ha_status", "query_system_logs", "list_noise_proposals"}
	for _, tool := range readOnlyTools {
		if _, ok := classifyIMNonQueryMCPTool(tool); ok {
			t.Errorf("expected read-only MCP tool %q not to be audited", tool)
		}
	}
	nonQueryTools := map[string]string{
		"im_trigger_upload":      "upload",
		"submit_chat_pipeline":   "pipeline",
		"create_squad_task":      "diagnosis",
		"regenerate_task_report": "diagnosis",
		"send_task_report":       "diagnosis",
		"escalate_solo_task":     "diagnosis",
		"steer_task":             "diagnosis",
		"cancel_task":            "control",
		"reset_chat_session":     "control",
		"delete_archive":         "mcp_write",
		"upsert_agent":           "mcp_write",
		"update_report_policy":   "mcp_write",
		"review_noise_proposal":  "mcp_write",
		"set_node_maintenance":   "mcp_write",
	}
	for tool, wantCat := range nonQueryTools {
		cat, ok := classifyIMNonQueryMCPTool(tool)
		if !ok || cat != wantCat {
			t.Errorf("classifyIMNonQueryMCPTool(%q) = (%q, %v), want (%q, true)", tool, cat, ok, wantCat)
		}
	}
}

func TestIMActionAuditStoreIsolationAndHTTPAPI(t *testing.T) {
	srv, st, adminTok, bobTok, _ := newAgentGatewayTestServer(t)

	// Add a general system audit log entry to verify physical isolation.
	_ = st.SaveAuditLog(&model.AuditLog{
		ID:        "sys-aud-1",
		Timestamp: time.Now().UTC(),
		Username:  "admin",
		Module:    "用户管理",
		Action:    "创建用户",
		Status:    "success",
	})

	// Record IM non-query actions via helpers (including a skipped read-only MCP tool).
	sess := &chatEphemeralMCPSession{
		InboundReq: model.ChatInboundRequest{
			Channel:   "feishu",
			GroupID:   "grp-ops",
			MessageID: "msg-101",
			SenderID:  "bob",
		},
	}
	bob := &model.User{Username: "bob", Role: "operator", Status: "active"}
	srv.auditIMMCPToolCall(sess, bob, "executor_mcp", "list_archives", nil, nil, nil, 5)
	srv.auditIMMCPToolCall(sess, bob, "executor_mcp", "submit_chat_pipeline", map[string]interface{}{"preset": "upload_and_report"}, map[string]interface{}{"pipeline_id": "cpip-1"}, nil, 42)
	srv.auditIMInboundResponse(sess.InboundReq, bob, "l0_command", model.ChatInboundResponse{Action: "help"}, 1)
	srv.auditIMInboundResponse(sess.InboundReq, bob, "l0_command", model.ChatInboundResponse{Action: "forbidden", ReplyText: "no permission"}, 2)

	// Viewer/operator without audit:view is denied.
	badReq := httptest.NewRequest(http.MethodGet, "/api/audit/im-actions", nil)
	badReq.Header.Set("Authorization", "Bearer "+bobTok)
	badW := httptest.NewRecorder()
	srv.handleIMActionAuditLogs(badW, badReq)
	if badW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin without audit:view, got %d", badW.Code)
	}

	// Admin queries IM audits: expects only 2 non-query records (not list_archives, not help).
	getReq := httptest.NewRequest(http.MethodGet, "/api/audit/im-actions?page=1&page_size=20", nil)
	getReq.Header.Set("Authorization", "Bearer "+adminTok)
	getW := httptest.NewRecorder()
	srv.handleIMActionAuditLogs(getW, getReq)
	if getW.Code != http.StatusOK {
		t.Fatalf("GET /api/audit/im-actions failed: %d %s", getW.Code, getW.Body.String())
	}
	var resp struct {
		Logs  []model.IMActionAuditLog `json:"logs"`
		Total int                      `json:"total"`
		Stats model.IMActionAuditStats `json:"stats"`
	}
	if err := json.Unmarshal(getW.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.Total != 2 || resp.Stats.Success != 1 || resp.Stats.Denied != 1 {
		t.Fatalf("unexpected IM audit results: total=%d stats=%+v logs=%+v", resp.Total, resp.Stats, resp.Logs)
	}

	// Export CSV includes UTF-8 BOM and submit_chat_pipeline.
	expReq := httptest.NewRequest(http.MethodGet, "/api/audit/im-actions/export?category=pipeline", nil)
	expReq.Header.Set("Authorization", "Bearer "+adminTok)
	expW := httptest.NewRecorder()
	srv.handleIMActionAuditExport(expW, expReq)
	if expW.Code != http.StatusOK || !strings.Contains(expW.Body.String(), "submit_chat_pipeline") {
		t.Fatalf("export failed or missing expected row: %d %s", expW.Code, expW.Body.String())
	}

	// Clear IM audits and verify general system audit log stays intact.
	clrReq := httptest.NewRequest(http.MethodPost, "/api/audit/im-actions/clear", nil)
	clrReq.Header.Set("Authorization", "Bearer "+adminTok)
	clrW := httptest.NewRecorder()
	srv.handleIMActionAuditClear(clrW, clrReq)
	if clrW.Code != http.StatusOK {
		t.Fatalf("clear failed: %d %s", clrW.Code, clrW.Body.String())
	}
	after, afterTotal, _, _ := st.GetIMActionAudits(model.IMActionAuditFilter{Page: 1, PageSize: 20})
	if afterTotal != 0 || len(after) != 0 {
		t.Fatalf("expected 0 IM audit rows after clear, got %d", afterTotal)
	}
	sysLogs, sysTotal, _ := st.GetAuditLogs(model.AuditLogFilter{Page: 1, PageSize: 20})
	if sysTotal == 0 || len(sysLogs) == 0 {
		t.Fatal("expected general system audit logs to remain intact after clearing IM audit logs")
	}
}
