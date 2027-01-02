package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func callMCPToolTest(t *testing.T, srv *Server, tok, name string, args map[string]interface{}) (string, bool) {
	t.Helper()
	w := doMCPReq(srv, tok, map[string]interface{}{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]interface{}{"name": name, "arguments": args},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("MCP %s HTTP %d: %s", name, w.Code, w.Body.String())
	}
	var env struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode MCP %s: %v (%s)", name, err, w.Body.String())
	}
	txt := ""
	if len(env.Result.Content) > 0 {
		txt = env.Result.Content[0].Text
	}
	return txt, env.Result.IsError
}

func TestMCPPlatformToolsArchivesRuntimesBindingsAndRBAC(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		PasswordHash: "$2a$10$secret-hash-should-never-leak",
		Permissions:  []string{model.PermArchiveView, model.PermSearchQuery},
	})
	bobTok := "bob-mcp-tok"
	srv.sessions.Store(bobTok, "bob")

	// Seed an archive owned by bob and a pinned archive owned by admin.
	if err := st.SaveArchive(&model.LogArchive{
		ID: "arc-bob-1", UserID: "bob", Username: "bob", Filename: "bob.tar.gz", Status: "ready", Tags: []string{"bob-tag-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveArchive(&model.LogArchive{
		ID: "arc-pin-1", UserID: "admin", Username: "admin", Filename: "pinned.tar.gz", Status: "ready", Pinned: true, Tags: []string{"pin-tag-1"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Archive metadata update, pin, unpin, share, and delete (with pinned protection & RBAC).
	if _, isErr := callMCPToolTest(t, srv, bobTok, "delete_archive", map[string]interface{}{"archive_id": "arc-pin-1"}); !isErr {
		t.Fatal("bob must not delete admin's archive")
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "delete_archive", map[string]interface{}{"archive_id": "arc-pin-1"}); !isErr || !strings.Contains(txt, "锁定") {
		t.Fatalf("expected pinned archive refusal, got err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "update_archive_meta", map[string]interface{}{
		"archive_id": "arc-bob-1", "tags": []string{"updated-tag-1"}, "remark": "mcp-remark", "software_version": "v4.5",
	}); isErr || !strings.Contains(txt, "updated-tag-1") {
		t.Fatalf("update_archive_meta failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "create_share_link", map[string]interface{}{"archive_id": "arc-bob-1"}); isErr || !strings.Contains(txt, "sh_") {
		t.Fatalf("create_share_link failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "delete_archive", map[string]interface{}{"archive_id": "arc-pin-1", "force_unpin": true}); isErr || !strings.Contains(txt, "arc-pin-1") {
		t.Fatalf("force_unpin delete_archive failed: err=%v txt=%s", isErr, txt)
	}
	if _, err := st.GetArchive("arc-pin-1"); err == nil {
		t.Fatal("expected arc-pin-1 to be deleted")
	}

	// 2. Runtime list/update, secret redaction, bind_agent_executor, delete_runtime guard.
	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:            "rt-1",
		Name:          "Node Runtime 1",
		Approved:      false,
		TokenHash:     "secret-hash-rt",
		ApprovedToken: "secret-tok-rt",
		LastSeen:      time.Now().UTC(),
		Agents:        []model.DiagnosisCapability{{ID: "opencode", Name: "OpenCode", Available: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if txt, isErr := callMCPToolTest(t, srv, bobTok, "update_runtime", map[string]interface{}{"runtime_id": "rt-1", "approved": true}); !isErr {
		t.Fatalf("bob without runtime:manage must be denied update_runtime: %s", txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "update_runtime", map[string]interface{}{
		"runtime_id": "rt-1", "approved": true, "groups": []string{"im-router", "IM-ROUTER"}, "tags": []string{"gpu"},
	}); isErr || !strings.Contains(txt, "im-router") || strings.Contains(txt, "secret-hash-rt") {
		t.Fatalf("update_runtime failed or leaked secret: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_runtimes", map[string]interface{}{"online_only": true, "group": "im-router"}); isErr || !strings.Contains(txt, "rt-1") || strings.Contains(txt, "secret-tok-rt") {
		t.Fatalf("list_runtimes failed or leaked secret: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "bind_agent_executor", map[string]interface{}{
		"agent_id": "lead", "executor": "remote", "executor_id": "opencode", "runtime_ids": []string{"rt-1"}, "runtime_group": "im-router",
	}); isErr || !strings.Contains(txt, `"executor_id":"opencode"`) {
		t.Fatalf("bind_agent_executor failed: err=%v txt=%s", isErr, txt)
	}
	// Referenced runtime cannot be deleted until unbound.
	if _, isErr := callMCPToolTest(t, srv, adminTok, "delete_runtime", map[string]interface{}{"runtime_id": "rt-1"}); !isErr {
		t.Fatal("expected delete_runtime blocked while referenced by agent")
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "bind_agent_executor", map[string]interface{}{
		"agent_id": "lead", "executor": "builtin", "clear_runtime_binding": true,
	}); isErr {
		t.Fatal("failed to clear agent runtime binding")
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "delete_runtime", map[string]interface{}{"runtime_id": "rt-1"}); isErr {
		t.Fatal("expected unreferenced runtime delete to succeed")
	}

	// 3. bind_chat_gateway_executor preserves secret and persists routing mode.
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{Enabled: true, Secret: "gw-super-secret"})
	if _, isErr := callMCPToolTest(t, srv, bobTok, "bind_chat_gateway_executor", map[string]interface{}{"routing_mode": "executor_mcp", "executor_runtime_group": "im-router"}); !isErr {
		t.Fatal("non-admin must be denied bind_chat_gateway_executor")
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "bind_chat_gateway_executor", map[string]interface{}{
		"routing_mode": "executor_mcp", "executor_runtime_group": "im-router", "executor_id": "opencode",
	}); isErr || !strings.Contains(txt, `"routing_mode":"executor_mcp"`) || strings.Contains(txt, "gw-super-secret") {
		t.Fatalf("bind_chat_gateway_executor failed or leaked secret: err=%v txt=%s", isErr, txt)
	}
	if savedGW, _ := st.GetChatGatewayConfig(); savedGW == nil || savedGW.Secret != "gw-super-secret" || savedGW.ExecutorRuntimeGroup != "im-router" {
		t.Fatalf("expected secret preserved and runtime group persisted, got %+v", savedGW)
	}

	// 4. Task delete guard (refuses active task, allows cancelled task).
	job, _, err := srv.agentCreateTask(
		&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"},
		agentCreateTaskRequest{Kind: "squad", SquadID: "sq-1", Title: "Guard Test Task"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "delete_task", map[string]interface{}{"job_id": job.ID}); !isErr {
		t.Fatal("expected active task delete refused")
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "cancel_task", map[string]interface{}{"job_id": job.ID}); isErr {
		t.Fatal("cancel_task failed")
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "delete_task", map[string]interface{}{"job_id": job.ID}); isErr {
		t.Fatal("expected cancelled task delete allowed")
	}

	// 5. list_users redacts password hashes and denies non-admin.
	if _, isErr := callMCPToolTest(t, srv, bobTok, "list_users", nil); !isErr {
		t.Fatal("bob must be denied list_users")
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_users", nil); isErr || strings.Contains(txt, "secret-hash-should-never-leak") {
		t.Fatalf("list_users failed or leaked password hash: err=%v txt=%s", isErr, txt)
	}

	// 6. Nodes, alarms, rules, audit logs, skills, analytics.
	_ = st.SaveNode(&model.Node{ID: "w-1", Name: "worker-1", Status: "online"})
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "set_node_maintenance", map[string]interface{}{"node_id": "w-1", "maintenance": true}); isErr || !strings.Contains(txt, `"status":"maintenance"`) {
		t.Fatalf("set_node_maintenance failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_audit_logs", map[string]interface{}{"limit": 10}); isErr || !strings.Contains(txt, `"logs"`) {
		t.Fatalf("list_audit_logs failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "get_analytics", map[string]interface{}{"range": "7d"}); isErr || !strings.Contains(txt, `"total_jobs"`) {
		t.Fatalf("get_analytics failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_skills", nil); isErr || !strings.Contains(txt, `"skills"`) {
		t.Fatalf("list_skills failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_alarms", nil); isErr || !strings.Contains(txt, `"summary"`) {
		t.Fatalf("list_alarms failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_rules", nil); isErr || !strings.Contains(txt, `"rules"`) {
		t.Fatalf("list_rules failed: err=%v txt=%s", isErr, txt)
	}
	// 7. upsert_squad configures report delivery fields & preserves them on partial update.
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "upsert_squad", map[string]interface{}{
		"id":                   "sq-1",
		"name":                 "Squad 1",
		"leader_agent_id":      "lead",
		"member_ids":           []string{"lead"},
		"report_template":      "## Custom Report Template",
		"report_delivery_mode": "custom",
		"report_delivery": map[string]interface{}{
			"enabled":           true,
			"reporter_agent_id": "lead",
			"formats":           []string{"docx", "md"},
			"im_delivery_mode":  "file_attachment",
		},
	}); isErr || !strings.Contains(txt, `"report_delivery_mode":"custom"`) || !strings.Contains(txt, `## Custom Report Template`) {
		t.Fatalf("upsert_squad report delivery config failed: err=%v txt=%s", isErr, txt)
	}
	// Partial update omitting report fields must preserve existing report configuration.
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "upsert_squad", map[string]interface{}{
		"id":              "sq-1",
		"name":            "Squad 1 Renamed",
		"leader_agent_id": "lead",
		"member_ids":      []string{"lead"},
	}); isErr || !strings.Contains(txt, `"report_delivery_mode":"custom"`) || !strings.Contains(txt, `## Custom Report Template`) || !strings.Contains(txt, `"im_delivery_mode":"file_attachment"`) {
		t.Fatalf("partial upsert_squad wiped report delivery fields: err=%v txt=%s", isErr, txt)
	}

	// 8. get_report_policy / update_report_policy RBAC, partial merge, validation, and list_agents_and_squads exposure.
	if _, isErr := callMCPToolTest(t, srv, bobTok, "update_report_policy", map[string]interface{}{"style_instructions": "unauthorized"}); !isErr {
		t.Fatal("bob must be denied update_report_policy")
	}
	if _, isErr := callMCPToolTest(t, srv, adminTok, "update_report_policy", map[string]interface{}{
		"solo_delivery": map[string]interface{}{
			"enabled":           true,
			"reporter_agent_id": "nonexistent-agent",
		},
	}); !isErr {
		t.Fatal("expected update_report_policy to reject invalid reporter_agent_id")
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "update_report_policy", map[string]interface{}{
		"style_instructions": "concise SRE style",
		"summary_max_chars":  600,
		"solo_delivery": map[string]interface{}{
			"enabled":           true,
			"reporter_agent_id": "lead",
			"formats":           []string{"md"},
		},
	}); isErr || !strings.Contains(txt, `"concise SRE style"`) || !strings.Contains(txt, `"summary_max_chars":600`) {
		t.Fatalf("update_report_policy failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "update_report_policy", map[string]interface{}{
		"summary_guidance": "highlight root cause first",
	}); isErr || !strings.Contains(txt, `"concise SRE style"`) || !strings.Contains(txt, `"highlight root cause first"`) {
		t.Fatalf("partial update_report_policy failed to merge: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "get_report_policy", nil); isErr || !strings.Contains(txt, `"concise SRE style"`) || !strings.Contains(txt, `"reporter_agent_id":"lead"`) {
		t.Fatalf("get_report_policy failed: err=%v txt=%s", isErr, txt)
	}
	if txt, isErr := callMCPToolTest(t, srv, adminTok, "list_agents_and_squads", nil); isErr || !strings.Contains(txt, `"report_policy"`) || !strings.Contains(txt, `"concise SRE style"`) {
		t.Fatalf("list_agents_and_squads must include report_policy: err=%v txt=%s", isErr, txt)
	}
	// Ensure context parameter isn't flagged unused if expanded later.
	_ = context.Background()
}
