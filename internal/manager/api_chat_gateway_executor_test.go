package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func doMCPReq(srv *Server, token string, body interface{}) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(w, req)
	return w
}

func TestChatGatewayEphemeralMCPTokenIsolationAndRBAC(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	alice, err := st.GetUserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}

	plain, _, revoke, err := srv.issueChatEphemeralMCPToken(alice, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-1", MessageID: "m1", SenderID: "alice",
	}, []string{"list_archives", "import_system_config"}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "dlim_") {
		t.Fatalf("expected dlim_ prefix, got %q", plain)
	}

	// 1. Rejected on non-MCP endpoints (/api/chat/config).
	cfgReq := httptest.NewRequest(http.MethodGet, "/api/chat/config", nil)
	cfgReq.Header.Set("Authorization", "Bearer "+plain)
	cfgW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(cfgW, cfgReq)
	if cfgW.Code != http.StatusUnauthorized {
		t.Fatalf("ephemeral dlim_ token must be rejected on /api/chat/config, got %d", cfgW.Code)
	}

	// 2. tools/list enforces AllowedMCPTools AND blocks import_system_config for non-admin.
	wList := doMCPReq(srv, plain, map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if wList.Code != http.StatusOK {
		t.Fatalf("tools/list failed: %d %s", wList.Code, wList.Body.String())
	}
	if !strings.Contains(wList.Body.String(), `"name":"list_archives"`) {
		t.Fatalf("expected list_archives in filtered tools/list, got %s", wList.Body.String())
	}
	if strings.Contains(wList.Body.String(), `"name":"import_system_config"`) {
		t.Fatalf("non-admin ephemeral session must not see import_system_config: %s", wList.Body.String())
	}
	if strings.Contains(wList.Body.String(), `"name":"delete_task"`) {
		t.Fatalf("unlisted tool must be filtered out: %s", wList.Body.String())
	}

	// 3. tools/call denies disallowed tools cleanly.
	wDeny := doMCPReq(srv, plain, map[string]interface{}{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]interface{}{"name": "import_system_config", "arguments": map[string]interface{}{}},
	})
	if !strings.Contains(wDeny.Body.String(), `"isError":true`) {
		t.Fatalf("expected import_system_config denied, got %s", wDeny.Body.String())
	}

	// 4. Allowed tool works with alice's identity.
	wOk := doMCPReq(srv, plain, map[string]interface{}{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]interface{}{"name": "list_archives", "arguments": map[string]interface{}{}},
	})
	if wOk.Code != http.StatusOK || !strings.Contains(wOk.Body.String(), `"isError":false`) {
		t.Fatalf("expected list_archives ok, got %d %s", wOk.Code, wOk.Body.String())
	}

	// 5. After revoke, token immediately fails with 401.
	revoke()
	wRevoked := doMCPReq(srv, plain, map[string]interface{}{"jsonrpc": "2.0", "id": 4, "method": "tools/list"})
	if wRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoke, got %d %s", wRevoked.Code, wRevoked.Body.String())
	}
}

func TestChatGatewayExecutorRoutingPromptsAndFallback(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-exec-sec"
	fbTrue := true
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                   true,
		Secret:                    gwSecret,
		PublicWebURL:              "https://analyzer.test",
		RoutingMode:               "executor_mcp",
		ExecutorRuntimeGroup:      "im-router",
		ExecutorID:                "opencode",
		ExecutorTimeoutSec:        30,
		ExecutorFallbackToBuiltin: &fbTrue,
		CustomSystemPrompt:        "优先推荐存储专家小队 sq-1。",
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})

	// 1. L0 fast path still bypasses executor completely (0 executor calls).
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		t.Fatal("L0 fast path must NOT invoke bound executor")
		return "", nil
	}
	wL0 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "e-l0", SenderID: "alice", Text: "@bot /health", Mentioned: true,
	})
	if wL0.Code != http.StatusOK || !strings.Contains(wL0.Body.String(), `"action":"quick_query"`) {
		t.Fatalf("expected L0 quick_query, got %d %s", wL0.Code, wL0.Body.String())
	}

	// 2. Complex message invokes executor with two-layer prompt, <untrusted_im_content>, and ephemeral MCP env.
	var capturedReq model.ExecutionModelRequest
	var capturedCfg model.AIConfig
	var tokenValidInside bool
	srv.chatExecutorCompleter = func(_ context.Context, cfg model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		capturedCfg = cfg
		capturedReq = req
		wCheck := doMCPReq(srv, req.ExtraEnv["DLA_MCP_TOKEN"], map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"})
		tokenValidInside = wCheck.Code == http.StatusOK
		return "已为您查询最近归档，共发现 1 条超时记录。", nil
	}
	wExec := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "e-mcp-1", SenderID: "alice",
		Text: "@bot 帮我排查下昨天那个慢盘问题", Mentioned: true,
	})
	if wExec.Code != http.StatusOK || !strings.Contains(wExec.Body.String(), `"action":"executor_mcp"`) || !strings.Contains(wExec.Body.String(), "共发现 1 条超时记录") {
		t.Fatalf("expected executor_mcp response, got %d %s", wExec.Code, wExec.Body.String())
	}
	if !tokenValidInside {
		t.Fatal("expected ephemeral DLA_MCP_TOKEN to be valid during executor turn")
	}
	if capturedCfg.RuntimeGroup != "im-router" || capturedCfg.ExecutorID != "opencode" {
		t.Fatalf("unexpected executor config: %+v", capturedCfg)
	}
	if capturedReq.ExtraEnv["DLA_IM_READONLY_SANDBOX"] != "1" || capturedReq.ExtraEnv["DLA_MCP_URL"] != "https://analyzer.test/api/mcp" {
		t.Fatalf("unexpected extra env: %+v", capturedReq.ExtraEnv)
	}
	coreIdx := strings.Index(capturedReq.System, "不可覆盖的安全内核红线")
	overlayIdx := strings.Index(capturedReq.System, "优先推荐存储专家小队 sq-1")
	if coreIdx < 0 || overlayIdx < 0 || overlayIdx <= coreIdx {
		t.Fatalf("expected immutable core prompt before customer overlay:\n%s", capturedReq.System)
	}
	if !strings.Contains(capturedReq.Prompt, "<untrusted_im_content>") {
		t.Fatalf("expected untrusted_im_content wrapper in user prompt:\n%s", capturedReq.Prompt)
	}
	// Ephemeral token must be revoked immediately after turn ends.
	wAfter := doMCPReq(srv, capturedReq.ExtraEnv["DLA_MCP_TOKEN"], map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if wAfter.Code != http.StatusUnauthorized {
		t.Fatalf("expected ephemeral token revoked after turn, got %d", wAfter.Code)
	}

	// 3. When executor fails and fallback=true, seamlessly falls back to builtin router.
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		return "", errors.New("executor offline")
	}
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"quick_query","query_kind":"health"}`, nil
	}
	wFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "e-fb-1", SenderID: "alice",
		Text: "@bot 帮我看看今天有什么异常", Mentioned: true,
	})
	if wFB.Code != http.StatusOK || !strings.Contains(wFB.Body.String(), `"action":"quick_query"`) {
		t.Fatalf("expected seamless fallback to builtin quick_query, got %d %s", wFB.Code, wFB.Body.String())
	}

	// 4. When fallback=false, returns explicit executor error.
	fbFalse := false
	srv.cfg.ChatGateway.ExecutorFallbackToBuiltin = &fbFalse
	wNoFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "e-nofb-1", SenderID: "alice",
		Text: "@bot 帮我看看今天有什么异常", Mentioned: true,
	})
	if wNoFB.Code != http.StatusOK || !strings.Contains(wNoFB.Body.String(), `"action":"error"`) || !strings.Contains(wNoFB.Body.String(), "executor offline") {
		t.Fatalf("expected explicit executor error when fallback disabled, got %d %s", wNoFB.Code, wNoFB.Body.String())
	}
}
