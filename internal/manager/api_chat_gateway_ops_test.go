package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

func TestChatGatewayAdminDeleteTaskConfirmWithoutQuoteAndUnicodeMention(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-confirm-loop-fix"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
		RoutingMode:  "builtin",
		AllowedMCPTools: []string{
			"delete_task",
		},
	}
	_ = st.SaveUser(&model.User{
		Username: "admin", Role: model.RoleAdmin, Status: "active",
	})

	createDoneJob := func(id string) {
		j := &model.DiagnosisJob{
			ID:      id,
			Owner:   "admin",
			Kind:    "squad",
			Symptom: "测试任务 " + id,
			Issues: []model.DiagnosisIssue{
				{ID: "iss-root-" + id, Kind: "root", Title: "root", Status: "done"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		}
		if err := st.CreateDiagnosis(j); err != nil {
			t.Fatalf("CreateDiagnosis %s failed: %v", id, err)
		}
	}

	var targetJobID string
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return fmt.Sprintf(`{"action":"mcp_tool","tool_name":"delete_task","tool_args":{"job_id":%q}}`, targetJobID), nil
	}

	// Verify unit helpers directly for Unicode spaces and natural confirm/cancel phrases.
	if got := stripLeadingMentions("@BotName\u2005确认删除！"); got != "确认删除！" {
		t.Fatalf("stripLeadingMentions failed on U+2005: got %q", got)
	}
	if got := stripLeadingMentions("@Bot1\u00a0@Bot2\u3000确认。"); got != "确认。" {
		t.Fatalf("stripLeadingMentions failed on U+00A0/U+3000: got %q", got)
	}
	for _, yes := range []string{"确认", "确认。", "确认删除", "确认执行！", "同意", "confirm", "OK."} {
		if !isConfirmText(yes) {
			t.Fatalf("expected isConfirmText(%q) == true", yes)
		}
	}
	for _, no := range []string{"等等看", "确认不删", "确认取消", "暂不确认", "取消"} {
		if isConfirmText(no) {
			t.Fatalf("expected isConfirmText(%q) == false", no)
		}
	}
	if !isCancelWord("取消。") {
		t.Fatal("expected isCancelWord('取消。') == true")
	}

	// 1. DM direct "确认" without ReplyToMessageID and Mentioned=false.
	targetJobID = "task-del-dm-1"
	createDoneJob(targetJobID)
	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "dm:admin", ChatType: "direct", MessageID: "m-dm-1", SenderID: "admin",
		Text: "删除任务 " + targetJobID, Mentioned: false,
	})
	var r1 model.ChatInboundResponse
	_ = json.Unmarshal(w1.Body.Bytes(), &r1)
	if r1.Action != "confirm_action" || r1.DraftID == "" {
		t.Fatalf("case 1: expected confirm_action draft, got %+v", r1)
	}
	w1c := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "dm:admin", ChatType: "direct", MessageID: "m-dm-2", SenderID: "admin",
		Text: "确认", Mentioned: false,
	})
	var r1c model.ChatInboundResponse
	_ = json.Unmarshal(w1c.Body.Bytes(), &r1c)
	if r1c.Action != "mcp_tool" || !strings.Contains(r1c.ReplyText, targetJobID) {
		t.Fatalf("case 1: expected task deleted without re-prompting, got %+v", r1c)
	}
	if _, err := st.GetDiagnosis(targetJobID); err == nil {
		t.Fatalf("case 1: expected %s deleted from store", targetJobID)
	}

	// 2. Group @bot\u2005确认删除 without quote-reply (and without /ack).
	targetJobID = "task-del-grp-1"
	createDoneJob(targetJobID)
	w2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-uni", MessageID: "m-uni-1", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	var r2 model.ChatInboundResponse
	_ = json.Unmarshal(w2.Body.Bytes(), &r2)
	if r2.Action != "confirm_action" {
		t.Fatalf("case 2: expected confirm_action draft, got %+v", r2)
	}
	w2c := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-uni", MessageID: "m-uni-2", SenderID: "admin",
		Text: "@bot\u2005确认删除！", Mentioned: true,
	})
	var r2c model.ChatInboundResponse
	_ = json.Unmarshal(w2c.Body.Bytes(), &r2c)
	if r2c.Action != "mcp_tool" {
		t.Fatalf("case 2: expected task deleted via Unicode mention, got %+v", r2c)
	}
	if _, err := st.GetDiagnosis(targetJobID); err == nil {
		t.Fatalf("case 2: expected %s deleted from store", targetJobID)
	}

	// 3. Group quote-reply when /ack never bound BotMessageID and QuotedMessage contains task-... ID.
	targetJobID = "task-del-quote-1"
	createDoneJob(targetJobID)
	w3 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-quote", MessageID: "m-q-1", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	var r3 model.ChatInboundResponse
	_ = json.Unmarshal(w3.Body.Bytes(), &r3)
	if r3.Action != "confirm_action" {
		t.Fatalf("case 3: expected confirm_action draft, got %+v", r3)
	}
	w3c := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-quote", MessageID: "m-q-2", SenderID: "admin",
		Text: "确认", ReplyToMessageID: "unbound-bot-msg-1", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "unbound-bot-msg-1",
			Text:      r3.ReplyText,
		},
	})
	var r3c model.ChatInboundResponse
	_ = json.Unmarshal(w3c.Body.Bytes(), &r3c)
	if r3c.Action != "mcp_tool" {
		t.Fatalf("case 3: expected Tier 2 quote-text match to hit draft and delete task, got %+v", r3c)
	}
	if _, err := st.GetDiagnosis(targetJobID); err == nil {
		t.Fatalf("case 3: expected %s deleted from store", targetJobID)
	}

	// 4. Thread reply (ThreadID set, no ReplyToMessageID) resolves DraftID binding in Tier 3.
	targetJobID = "task-del-thr-1"
	createDoneJob(targetJobID)
	w4 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-thr", ThreadID: "thr-del-1", MessageID: "m-t-1", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	var r4 model.ChatInboundResponse
	_ = json.Unmarshal(w4.Body.Bytes(), &r4)
	if r4.Action != "confirm_action" {
		t.Fatalf("case 4: expected confirm_action draft, got %+v", r4)
	}
	w4c := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-thr", ThreadID: "thr-del-1", MessageID: "m-t-2", SenderID: "admin",
		Text: "确认", Mentioned: true,
	})
	var r4c model.ChatInboundResponse
	_ = json.Unmarshal(w4c.Body.Bytes(), &r4c)
	if r4c.Action != "mcp_tool" {
		t.Fatalf("case 4: expected Tier 3 thread binding to delete task, got %+v", r4c)
	}
	if _, err := st.GetDiagnosis(targetJobID); err == nil {
		t.Fatalf("case 4: expected %s deleted from store", targetJobID)
	}

	// 5. Duplicate confirm_action drafts for the same delete_task deduplicate & clean up on confirm.
	targetJobID = "task-del-dup-1"
	createDoneJob(targetJobID)
	w5a := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-dup", MessageID: "m-dup-1", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	w5b := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-dup", MessageID: "m-dup-2", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	var r5a, r5b model.ChatInboundResponse
	_ = json.Unmarshal(w5a.Body.Bytes(), &r5a)
	_ = json.Unmarshal(w5b.Body.Bytes(), &r5b)
	if r5a.Action != "confirm_action" || r5b.Action != "confirm_action" {
		t.Fatalf("case 5: expected two duplicate confirm_action drafts, got %+v / %+v", r5a, r5b)
	}
	w5c := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-dup", MessageID: "m-dup-3", SenderID: "admin",
		Text: "确认", Mentioned: true,
	})
	var r5c model.ChatInboundResponse
	_ = json.Unmarshal(w5c.Body.Bytes(), &r5c)
	if r5c.Action != "mcp_tool" {
		t.Fatalf("case 5: expected duplicate drafts to resolve cleanly and delete task, got %+v", r5c)
	}
	if _, err := st.GetDiagnosis(targetJobID); err == nil {
		t.Fatalf("case 5: expected %s deleted from store", targetJobID)
	}
	if rem, _ := st.ListPendingChatDrafts("im", "grp-del-dup", "admin", time.Now().UTC()); len(rem) != 0 {
		t.Fatalf("case 5: expected duplicate drafts cleaned up, remaining=%+v", rem)
	}

	// 6. Two distinct pending confirm_action drafts -> ambiguous "确认" returns clarify instead of looping or deleting wrong one.
	targetJobID = "task-del-amb-1"
	createDoneJob(targetJobID)
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-amb", MessageID: "m-amb-1", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	targetJobID = "task-del-amb-2"
	createDoneJob(targetJobID)
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-amb", MessageID: "m-amb-2", SenderID: "admin",
		Text: "@bot 删除任务 " + targetJobID, Mentioned: true,
	})
	w6 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del-amb", MessageID: "m-amb-3", SenderID: "admin",
		Text: "确认", Mentioned: true,
	})
	var r6 model.ChatInboundResponse
	_ = json.Unmarshal(w6.Body.Bytes(), &r6)
	if r6.Action != "clarify" {
		t.Fatalf("case 6: expected clarify for 2 distinct pending drafts, got %+v", r6)
	}
	if _, err := st.GetDiagnosis("task-del-amb-1"); err != nil {
		t.Fatal("case 6: task-del-amb-1 must not be deleted on ambiguous confirm")
	}
	if _, err := st.GetDiagnosis("task-del-amb-2"); err != nil {
		t.Fatal("case 6: task-del-amb-2 must not be deleted on ambiguous confirm")
	}
}
