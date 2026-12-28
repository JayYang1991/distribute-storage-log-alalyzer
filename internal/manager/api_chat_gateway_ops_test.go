package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestChatGatewayBuiltinDeleteArchiveConfirmFlowAndIsolation(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-ops-secret-preserve"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
		RoutingMode:  "builtin",
	}

	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})

	// Create a real extracted directory on disk to confirm delete_archive removes both store & disk data.
	arcDir := filepath.Join(t.TempDir(), "extracted", "arc-alice-del")
	if err := os.MkdirAll(arcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	arcFile := filepath.Join(arcDir, "alice-secret-crash.log")
	if err := os.WriteFile(arcFile, []byte("log-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveArchive(&model.LogArchive{
		ID: "arc-alice-del", UserID: "alice", Username: "alice",
		Filename: "alice-secret-crash.tar.gz", ExtractPath: arcDir,
		Status: "ready", Tags: []string{"alice-del-1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a runtime so we can verify router ctxPayload carries compact runtimes.
	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-ops-1", Name: "Ops Runtime", Approved: true,
		LastSeen: time.Now().UTC(), Groups: []string{"im-router"},
		Agents: []model.DiagnosisCapability{{ID: "opencode", Name: "OpenCode", Available: true}},
	}); err != nil {
		t.Fatal(err)
	}

	var capturedCtx string
	srv.chatIntentCompleter = func(_ context.Context, _ string, sysPrompt, usrPrompt string) (string, error) {
		capturedCtx = usrPrompt
		if !strings.Contains(sysPrompt, `"mcp_tool"`) || !strings.Contains(sysPrompt, "delete_archive") {
			t.Fatalf("expected mcp_tool and delete_archive in builtin systemPrompt, got %s", sysPrompt)
		}
		return `{"action":"mcp_tool","tool_name":"delete_archive","tool_args":{"archive_id":"arc-alice-del"}}`, nil
	}

	// 1. Alice requests delete via natural language -> confirm_action draft created, NOT yet deleted.
	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "msg-del-1", SenderID: "alice",
		Text: "@bot 帮我删除归档包 arc-alice-del", Mentioned: true,
	})
	if w1.Code != http.StatusOK {
		t.Fatalf("inbound delete request failed: %d %s", w1.Code, w1.Body.String())
	}
	var r1 model.ChatInboundResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &r1); err != nil {
		t.Fatal(err)
	}
	if r1.Action != "confirm_action" || r1.DraftID == "" || r1.BindingID == "" {
		t.Fatalf("expected confirm_action draft, got %+v", r1)
	}
	if !strings.Contains(r1.ReplyText, "alice-secret-crash.tar.gz") {
		t.Fatalf("owner confirmation prompt should include filename, got %q", r1.ReplyText)
	}
	if !strings.Contains(capturedCtx, "rt-ops-1") {
		t.Fatalf("expected runtimes in router ctxPayload, got %s", capturedCtx)
	}
	if _, err := st.GetArchive("arc-alice-del"); err != nil {
		t.Fatalf("archive must still exist before confirmation: %v", err)
	}

	// 2. Bind bot reply message ID via /api/chat/v1/ack so quote-reply resolves the draft.
	ackW := doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "grp-ops", BotMessageID: "bot-confirm-1", BindingID: r1.BindingID,
	})
	if ackW.Code != http.StatusOK {
		t.Fatalf("ack failed: %d %s", ackW.Code, ackW.Body.String())
	}

	// 3. Non-owner Bob tries to confirm -> forbidden, archive stays intact.
	wBob := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "msg-del-bob", SenderID: "bob",
		Text: "确认", ReplyToMessageID: "bot-confirm-1", Mentioned: true,
	})
	var rBob model.ChatInboundResponse
	_ = json.Unmarshal(wBob.Body.Bytes(), &rBob)
	if rBob.Action != "forbidden" {
		t.Fatalf("expected bob forbidden on alice's confirm_action draft, got %+v", rBob)
	}
	if _, err := st.GetArchive("arc-alice-del"); err != nil {
		t.Fatalf("archive must still exist after non-owner confirm attempt: %v", err)
	}

	// 4. Owner Alice replies non-confirm text -> confirm_prompt retry.
	wRetry := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "msg-del-retry", SenderID: "alice",
		Text: "等等看", ReplyToMessageID: "bot-confirm-1", Mentioned: true,
	})
	var rRetry model.ChatInboundResponse
	_ = json.Unmarshal(wRetry.Body.Bytes(), &rRetry)
	if rRetry.Action != "confirm_prompt" {
		t.Fatalf("expected confirm_prompt retry for ambiguous reply, got %+v", rRetry)
	}

	// 5. Owner Alice confirms -> archive deleted from store and disk.
	wConfirm := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "msg-del-ok", SenderID: "alice",
		Text: "确认", ReplyToMessageID: "bot-confirm-1", Mentioned: true,
	})
	var rConfirm model.ChatInboundResponse
	_ = json.Unmarshal(wConfirm.Body.Bytes(), &rConfirm)
	if rConfirm.Action != "mcp_tool" || !strings.Contains(rConfirm.ReplyText, "已彻底删除归档包") {
		t.Fatalf("expected confirmed delete success, got %+v", rConfirm)
	}
	if _, err := st.GetArchive("arc-alice-del"); err == nil {
		t.Fatal("expected arc-alice-del deleted from store")
	}
	if _, err := os.Stat(arcFile); !os.IsNotExist(err) {
		t.Fatalf("expected archive file removed from disk, stat err=%v", err)
	}
}

func TestChatGatewayBuiltinBindingsRBACAndSecretPreservation(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "super-secret-keep-me"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
		RoutingMode:  "builtin",
	}
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-bind-1", Name: "Bind Runtime", Approved: true,
		LastSeen: time.Now().UTC(), Groups: []string{"im-router"},
		Agents: []model.DiagnosisCapability{{ID: "opencode", Name: "OpenCode", Available: true}},
	})

	// Test bind_agent_executor: non-admin rejected, admin succeeds.
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		return `{"action":"mcp_tool","tool_name":"bind_agent_executor","tool_args":{"agent_id":"lead","executor":"remote","executor_id":"opencode","runtime_group":"im-router"}}`, nil
	}
	wBobAgent := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-bind", MessageID: "b-ag-1", SenderID: "bob",
		Text: "@bot 把 lead 绑定到 opencode", Mentioned: true,
	})
	var rBobAgent model.ChatInboundResponse
	_ = json.Unmarshal(wBobAgent.Body.Bytes(), &rBobAgent)
	if rBobAgent.Action != "forbidden" {
		t.Fatalf("expected non-admin denied bind_agent_executor, got %+v", rBobAgent)
	}

	wAdmAgent := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-bind", MessageID: "a-ag-1", SenderID: "admin",
		Text: "@bot 把 lead 绑定到 opencode", Mentioned: true,
	})
	var rAdmAgent model.ChatInboundResponse
	_ = json.Unmarshal(wAdmAgent.Body.Bytes(), &rAdmAgent)
	if rAdmAgent.Action != "mcp_tool" || !strings.Contains(rAdmAgent.ReplyText, "opencode") {
		t.Fatalf("expected admin bind_agent_executor success, got %+v", rAdmAgent)
	}

	// Test bind_chat_gateway_executor: non-admin rejected, admin persists and preserves existing Secret.
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		return `{"action":"mcp_tool","tool_name":"bind_chat_gateway_executor","tool_args":{"routing_mode":"executor_mcp","executor_runtime_id":"rt-bind-1","executor_id":"opencode","executor_fallback_to_builtin":true}}`, nil
	}
	wBobGW := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-bind", MessageID: "b-gw-1", SenderID: "bob",
		Text: "@bot 把 IM 网关绑定到 rt-bind-1", Mentioned: true,
	})
	var rBobGW model.ChatInboundResponse
	_ = json.Unmarshal(wBobGW.Body.Bytes(), &rBobGW)
	if rBobGW.Action != "forbidden" {
		t.Fatalf("expected non-admin denied bind_chat_gateway_executor, got %+v", rBobGW)
	}

	wAdmGW := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-bind", MessageID: "a-gw-1", SenderID: "admin",
		Text: "@bot 把 IM 网关绑定到 rt-bind-1", Mentioned: true,
	})
	var rAdmGW model.ChatInboundResponse
	_ = json.Unmarshal(wAdmGW.Body.Bytes(), &rAdmGW)
	if rAdmGW.Action != "mcp_tool" || !strings.Contains(rAdmGW.ReplyText, "rt-bind-1") || strings.Contains(rAdmGW.ReplyText, gwSecret) {
		t.Fatalf("expected admin bind_chat_gateway_executor success without leaking secret, got %+v", rAdmGW)
	}
	persisted := srv.effectiveChatGatewayConfig()
	if persisted.RoutingMode != "executor_mcp" || persisted.ExecutorRuntimeID != "rt-bind-1" || persisted.Secret != gwSecret {
		t.Fatalf("expected persisted routing config and preserved secret, got mode=%s rt=%s secretMatch=%v",
			persisted.RoutingMode, persisted.ExecutorRuntimeID, persisted.Secret == gwSecret)
	}
}

func TestChatGatewayExecutorMCPDeleteArchiveAndBindAgent(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-exec-ops-sec"
	fbFalse := false
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                   true,
		Secret:                    gwSecret,
		PublicWebURL:              "https://analyzer.test",
		RoutingMode:               "executor_mcp",
		ExecutorRuntimeGroup:      "im-router",
		ExecutorID:                "opencode",
		ExecutorTimeoutSec:        30,
		ExecutorFallbackToBuiltin: &fbFalse,
	}
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-adm-mcp", UserID: "admin", Username: "admin",
		Filename: "admin-only.tar.gz", Status: "ready", Tags: []string{"adm-mcp-1"},
	})
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-emcp-1", Name: "EMCP Runtime", Approved: true,
		LastSeen: time.Now().UTC(), Groups: []string{"im-router"},
		Agents: []model.DiagnosisCapability{{ID: "opencode", Name: "OpenCode", Available: true}},
	})

	// 1. Non-admin Bob via executor_mcp: delete_archive & bind_agent_executor denied by ephemeral dlim_ token RBAC.
	var bobDelErr, bobBindErr bool
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		_, bobDelErr = callMCPToolTest(t, srv, tok, "delete_archive", map[string]interface{}{"archive_id": "arc-adm-mcp"})
		_, bobBindErr = callMCPToolTest(t, srv, tok, "bind_agent_executor", map[string]interface{}{
			"agent_id": "lead", "executor": "remote", "executor_id": "opencode", "runtime_group": "im-router",
		})
		return "无权执行上述操作。", nil
	}
	wBob := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-emcp", MessageID: "emcp-bob-1", SenderID: "bob",
		Text: "@bot 删除 arc-adm-mcp 并绑定 lead 执行器", Mentioned: true,
	})
	if wBob.Code != http.StatusOK {
		t.Fatalf("bob executor_mcp inbound failed: %d %s", wBob.Code, wBob.Body.String())
	}
	if !bobDelErr || !bobBindErr {
		t.Fatalf("expected non-admin dlim_ calls denied: delErr=%v bindErr=%v", bobDelErr, bobBindErr)
	}
	if _, err := st.GetArchive("arc-adm-mcp"); err != nil {
		t.Fatal("admin archive must remain after bob denial")
	}

	// 2. Admin via executor_mcp: both delete_archive & bind_agent_executor succeed; runtimes context injected.
	var admDelErr, admBindErr bool
	var sawRuntimeInPrompt bool
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		sawRuntimeInPrompt = strings.Contains(req.Prompt, "rt-emcp-1")
		_, admBindErr = callMCPToolTest(t, srv, tok, "bind_agent_executor", map[string]interface{}{
			"agent_id": "lead", "executor": "remote", "executor_id": "opencode", "runtime_group": "im-router",
		})
		_, admDelErr = callMCPToolTest(t, srv, tok, "delete_archive", map[string]interface{}{"archive_id": "arc-adm-mcp"})
		return "已绑定 lead 并删除 arc-adm-mcp。", nil
	}
	wAdm := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-emcp", MessageID: "emcp-adm-1", SenderID: "admin",
		Text: "@bot 绑定 lead 到 opencode 并删除 arc-adm-mcp", Mentioned: true,
	})
	if wAdm.Code != http.StatusOK || !strings.Contains(wAdm.Body.String(), "已绑定 lead") {
		t.Fatalf("admin executor_mcp inbound failed: %d %s", wAdm.Code, wAdm.Body.String())
	}
	if !sawRuntimeInPrompt {
		t.Fatal("expected compact runtimes included in executor_mcp prompt")
	}
	if admDelErr || admBindErr {
		t.Fatalf("expected admin dlim_ calls allowed: delErr=%v bindErr=%v", admDelErr, admBindErr)
	}
	if _, err := st.GetArchive("arc-adm-mcp"); err == nil {
		t.Fatal("expected arc-adm-mcp deleted via executor_mcp")
	}
}

func TestChatGatewayL0OperationalShortcutsAndSimulate(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-l0-ops-sec"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
		RoutingMode:  "builtin",
	}
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-priv-1", UserID: "admin", Username: "admin",
		Filename: "top-secret-customer.tar.gz", Status: "ready", Tags: []string{"priv-1"},
	})
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-l0-1", Name: "L0 Runtime", Approved: true,
		LastSeen: time.Now().UTC(), Groups: []string{"g1"},
		Agents: []model.DiagnosisCapability{{ID: "claude", Name: "Claude", Available: true}},
	})

	// Ensure L0 shortcuts NEVER invoke LLM router.
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		t.Fatal("L0 operational shortcut must not call LLM intent router")
		return "", nil
	}

	// /runtimes
	wRt := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-l0", MessageID: "l0-rt", SenderID: "admin", Text: "@bot /runtimes", Mentioned: true,
	})
	if wRt.Code != http.StatusOK || !strings.Contains(wRt.Body.String(), "rt-l0-1") {
		t.Fatalf("expected /runtimes output with rt-l0-1, got %d %s", wRt.Code, wRt.Body.String())
	}

	// /alarms
	wAl := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-l0", MessageID: "l0-al", SenderID: "admin", Text: "@bot /alarms", Mentioned: true,
	})
	if wAl.Code != http.StatusOK || !strings.Contains(wAl.Body.String(), `"action":"mcp_tool"`) {
		t.Fatalf("expected /alarms mcp_tool response, got %d %s", wAl.Code, wAl.Body.String())
	}

	// /nodes
	wNd := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-l0", MessageID: "l0-nd", SenderID: "admin", Text: "@bot /nodes", Mentioned: true,
	})
	if wNd.Code != http.StatusOK || !strings.Contains(wNd.Body.String(), `"action":"mcp_tool"`) {
		t.Fatalf("expected /nodes mcp_tool response, got %d %s", wNd.Code, wNd.Body.String())
	}

	// /delete <id> by unauthorized Bob creates confirm_action draft WITHOUT leaking admin's filename.
	wDel := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-l0", MessageID: "l0-del", SenderID: "bob", Text: "@bot /delete arc-priv-1", Mentioned: true,
	})
	var rDel model.ChatInboundResponse
	if err := json.Unmarshal(wDel.Body.Bytes(), &rDel); err != nil {
		t.Fatal(err)
	}
	if rDel.Action != "confirm_action" || rDel.DraftID == "" {
		t.Fatalf("expected /delete confirm_action draft, got %+v", rDel)
	}
	if strings.Contains(rDel.ReplyText, "top-secret-customer.tar.gz") {
		t.Fatalf("confirm prompt leaked private archive filename to bob: %s", rDel.ReplyText)
	}

	// /api/chat/simulate L0 detection for all new shortcuts.
	for _, sample := range []string{"@bot /runtimes", "@bot /alarms", "@bot /nodes", "@bot /delete arc-priv-1"} {
		body, _ := json.Marshal(map[string]interface{}{"text": sample})
		req := httptest.NewRequest(http.MethodPost, "/api/chat/simulate", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminTok)
		w := httptest.NewRecorder()
		srv.buildMux().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("simulate %q HTTP %d: %s", sample, w.Code, w.Body.String())
		}
		var sim struct {
			L0Matched bool   `json:"l0_matched"`
			L0Action  string `json:"l0_action"`
			Stage     string `json:"stage"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &sim); err != nil {
			t.Fatal(err)
		}
		if !sim.L0Matched || sim.L0Action != "mcp_tool" || sim.Stage != "l0_fast_path" {
			t.Fatalf("simulate %q unexpected result: %+v", sample, sim)
		}
	}
}

func TestChatGatewayBuiltinMCPToolSoloTaskCompletionNotification(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-ops-solo-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
		RoutingMode:  "builtin",
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		return `{"action":"mcp_tool","tool_name":"create_solo_task","tool_args":{"agent_id":"worker","archive_id":"arc-a","title":"Solo 巡检异常","description":"排查 arc-a 报错"}}`, nil
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops-solo", ThreadID: "thr-ops-1", MessageID: "msg-ops-solo-1", SenderID: "alice",
		Text: "@bot 帮我调工具派给 worker 专家排查 arc-a", Mentioned: true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("inbound failed: %d %s", w.Code, w.Body.String())
	}
	var resp model.ChatInboundResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Action != "task_created" || resp.JobID == "" || resp.BindingID == "" || !strings.Contains(resp.WebURL, resp.JobID) {
		t.Fatalf("expected task_created with JobID, BindingID, and WebURL, got %+v", resp)
	}
	if strings.Contains(resp.ReplyText, "{") || !strings.Contains(resp.ReplyText, "Solo 专家任务") {
		t.Fatalf("expected readable Chinese task reply, got %q", resp.ReplyText)
	}
	job, err := st.GetDiagnosis(resp.JobID)
	if err != nil || job == nil || !job.IsSolo() {
		t.Fatalf("expected solo job, got %+v err=%v", job, err)
	}
	if job.ExternalChannel != "im" || job.ExternalGroupID != "grp-ops-solo" || job.ExternalThreadID != "thr-ops-1" || job.ExternalMessageID != "msg-ops-solo-1" || job.TriggerSource != "chat_gateway" {
		t.Fatalf("unexpected solo job IM metadata: channel=%q group=%q thread=%q msg=%q src=%q",
			job.ExternalChannel, job.ExternalGroupID, job.ExternalThreadID, job.ExternalMessageID, job.TriggerSource)
	}

	_ = st.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		j.Issues[0].Result = &model.DiagnosisFinding{
			Summary: "已完成巡检，发现心跳偶发抖动",
		}
		return nil
	})
	updated, _ := st.GetDiagnosis(job.ID)
	srv.onDiagnosisJobStateUpdated("in_progress", updated, nil)

	evs, err := st.ListChatOutboundEventsAfter(0, "im", 20)
	if err != nil {
		t.Fatalf("list outbound failed: %v", err)
	}
	var doneEv *model.ChatOutboundEvent
	for i := range evs {
		if evs[i].JobID == job.ID && evs[i].Status == "done" {
			doneEv = &evs[i]
			break
		}
	}
	if doneEv == nil || doneEv.ReplyToMessageID != "msg-ops-solo-1" || !strings.Contains(doneEv.Text, "发现心跳偶发抖动") {
		t.Fatalf("expected solo done outbound event, got %+v", doneEv)
	}
}
