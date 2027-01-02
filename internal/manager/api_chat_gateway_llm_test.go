package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

func TestChatGatewayLLMConfigAPIAndMCPBindingNoSecretLeak(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-secret-keep-me"
	apiKeySecret := "sk-super-secret-llm-key-999"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled: true,
		Secret:  gwSecret,
	}

	// Seed global AI config with multiple profiles including an API key that MUST NOT leak.
	globalAI := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "prof-fast-1",
		Models: []model.AIModelProfile{
			{
				ID:           "prof-fast-1",
				Name:         "Fast Qwen",
				Provider:     "openai",
				BaseURL:      "http://127.0.0.1:19999/v1",
				APIKey:       apiKeySecret,
				Model:        "qwen-plus",
				Group:        "im-fast",
				Capabilities: []string{"tool_calling"},
			},
			{
				ID:       "prof-deep-1",
				Name:     "Deep R1",
				Provider: "openai",
				BaseURL:  "http://127.0.0.1:19998/v1",
				APIKey:   "sk-another-secret",
				Model:    "deepseek-r1",
				Group:    "reasoning",
			},
		},
	}
	if err := st.SaveAIConfig(&globalAI); err != nil {
		t.Fatal(err)
	}
	srv.aiSvc.UpdateConfig(globalAI)

	// 1. PUT /api/chat/config with llm_gateway_mcp (no executor_runtime_id required) + clamping check.
	body, _ := json.Marshal(map[string]interface{}{
		"enabled":               true,
		"routing_mode":          "llm_gateway_mcp",
		"gateway_model_id":      "prof-fast-1",
		"gateway_model_group":   "im-fast",
		"gateway_max_steps":     99, // clamped to 16
		"gateway_tool_protocol": "react_json",
		"custom_system_prompt":  "优先用简短要点回复。",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/chat/config", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChatGatewayConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/config llm_gateway_mcp failed: %d %s", w.Code, w.Body.String())
	}
	rawResp := w.Body.String()
	if strings.Contains(rawResp, apiKeySecret) || strings.Contains(rawResp, "sk-another-secret") || strings.Contains(rawResp, gwSecret) {
		t.Fatalf("response must not leak api keys or chat secret: %s", rawResp)
	}
	var view map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["routing_mode"] != "llm_gateway_mcp" || view["gateway_model_id"] != "prof-fast-1" || view["gateway_model_group"] != "im-fast" {
		t.Fatalf("unexpected gateway fields: %+v", view)
	}
	if view["gateway_max_steps"] != float64(16) || view["gateway_tool_protocol"] != "react_json" {
		t.Fatalf("expected clamped gateway_max_steps=16 and protocol=react_json, got %+v", view)
	}
	if view["gateway_ai_enabled"] != true {
		t.Fatalf("expected gateway_ai_enabled=true, got %+v", view)
	}
	modelsList, _ := view["available_gateway_models"].([]interface{})
	if len(modelsList) != 2 {
		t.Fatalf("expected 2 available_gateway_models, got %+v", view["available_gateway_models"])
	}
	groupsList, _ := view["available_gateway_groups"].([]interface{})
	if len(groupsList) != 2 {
		t.Fatalf("expected 2 available_gateway_groups, got %+v", view["available_gateway_groups"])
	}

	// 2. Invalid gateway_tool_protocol rejected with 400.
	badBody, _ := json.Marshal(map[string]interface{}{
		"enabled":               true,
		"routing_mode":          "llm_gateway_mcp",
		"gateway_tool_protocol": "bogus",
	})
	badReq := httptest.NewRequest(http.MethodPut, "/api/chat/config", bytes.NewReader(badBody))
	badReq.Header.Set("Authorization", "Bearer "+adminTok)
	badW := httptest.NewRecorder()
	srv.handleChatGatewayConfig(badW, badReq)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid gateway_tool_protocol, got %d", badW.Code)
	}

	// 3. MCP bind_chat_gateway_executor switches model group and preserves secret.
	txt, isErr := callMCPToolTest(t, srv, adminTok, "bind_chat_gateway_executor", map[string]interface{}{
		"routing_mode":          "llm_gateway_mcp",
		"gateway_model_id":      "",
		"gateway_model_group":   "reasoning",
		"gateway_max_steps":     1, // clamped to 2
		"gateway_tool_protocol": "auto",
	})
	if isErr || strings.Contains(txt, gwSecret) || strings.Contains(txt, apiKeySecret) {
		t.Fatalf("bind_chat_gateway_executor failed or leaked secret: err=%v txt=%s", isErr, txt)
	}
	eff := srv.effectiveChatGatewayConfig()
	if eff.RoutingMode != "llm_gateway_mcp" || eff.GatewayModelGroup != "reasoning" || eff.GatewayModelID != "" || eff.GatewayMaxSteps != 2 || eff.Secret != gwSecret {
		t.Fatalf("unexpected persisted config after MCP bind: %+v", eff)
	}
}

func TestChatGatewayLLMGatewayMultiStepAndHAAndModelSelector(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-multistep-secret"
	srv.cfg.HAMode = "active" // Verify llm_gateway_mcp works natively in HA mode (no standalone restriction).
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:            true,
		Secret:             gwSecret,
		PublicWebURL:       "https://analyzer.test",
		RoutingMode:        "llm_gateway_mcp",
		GatewayModelID:     "prof-im-fast",
		GatewayModelGroup:  "im-pool",
		GatewayMaxSteps:    6,
		CustomSystemPrompt: "回答请控制在 3 行内。",
	}

	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-bob-ha", UserID: "bob", Username: "bob",
		Filename: "osd-hang.tar.gz", Status: "ready",
	})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID:   "arc-bob-ha",
		HealthScore: 42,
		TotalEvents: 7,
		Events: []model.DiagnosisEvent{{
			ID:        "ev-osd-1",
			ArchiveID: "arc-bob-ha",
			RuleName:  "OSD Slow Ops",
			Severity:  "CRITICAL",
		}},
	})

	var mu sync.Mutex
	step := 0
	var seenUsers []string
	var seenSelectors []ai.ModelSelector
	var seenPrompts []string
	srv.chatGatewayLLMCompleter = func(_ context.Context, username string, selector ai.ModelSelector, sysPrompt, usrPrompt string) (string, model.AIConfig, ai.TokenUsage, error) {
		mu.Lock()
		step++
		cur := step
		seenUsers = append(seenUsers, username)
		seenSelectors = append(seenSelectors, selector)
		seenPrompts = append(seenPrompts, usrPrompt)
		mu.Unlock()

		if !strings.Contains(sysPrompt, "回答请控制在 3 行内。") || !strings.Contains(sysPrompt, "discover_platform_tools") {
			t.Fatalf("expected custom prompt and discover_platform_tools in system prompt, got: %s", sysPrompt)
		}
		switch cur {
		case 1:
			return `<think>先列出归档</think>{"thought":"查询归档列表","tool":{"name":"list_archives","args":{"limit":5}}}`, model.AIConfig{}, ai.TokenUsage{}, nil
		case 2:
			return `{"thought":"获取归档报告","tool":{"name":"get_archive_report","args":{"archive_id":"arc-bob-ha"}}}`, model.AIConfig{}, ai.TokenUsage{}, nil
		default:
			return `{"reply":"归档 osd-hang.tar.gz（arc-bob-ha）健康分为 42，命中 7 条严重 OSD Slow Ops 告警。"}`, model.AIConfig{}, ai.TokenUsage{}, nil
		}
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ha", MessageID: "msg-ha-1", SenderID: "bob",
		Text: "@bot 帮我看看最新归档的健康分和主要故障", Mentioned: true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("inbound failed: %d %s", w.Code, w.Body.String())
	}
	var resp model.ChatInboundResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Action != "llm_gateway_mcp" || !strings.Contains(resp.ReplyText, "arc-bob-ha") || !strings.Contains(resp.ReplyText, "42") {
		t.Fatalf("unexpected llm_gateway_mcp reply: %+v", resp)
	}
	if len(seenUsers) != 3 {
		t.Fatalf("expected 3 ReAct LLM calls, got %d", len(seenUsers))
	}
	// When GatewayModelID is bound, lookupUser must be "" (system global AI config), even for non-admin bob.
	for i, u := range seenUsers {
		if u != "" {
			t.Fatalf("call %d expected global lookupUser=\"\", got %q", i, u)
		}
	}
	if len(seenSelectors[0].ModelIDs) != 1 || seenSelectors[0].ModelIDs[0] != "prof-im-fast" || seenSelectors[0].SessionKey != "chat:grp-ha" {
		t.Fatalf("unexpected selector: %+v", seenSelectors[0])
	}
	if !strings.Contains(seenPrompts[2], "OSD Slow Ops") {
		t.Fatalf("expected step 3 prompt to carry get_archive_report tool output, got: %s", seenPrompts[2])
	}
}

func TestChatGatewayLLMGatewayDiscoverToolsAndAllowlist(t *testing.T) {
	_, _, _, _, _ = newAgentGatewayTestServer(t)
	all := mcpToolDefinitions()

	// Filter with allowlist to verify discover_platform_tools never exposes disallowed tools.
	sess := &chatEphemeralMCPSession{
		User:            &model.User{Username: "alice", Role: model.RoleAdmin},
		AllowedMCPTools: []string{"list_archives", "list_alarms", "list_nodes"},
	}
	filtered := filterMCPToolsForIMSession(all, sess.User, sess)
	res := executeDiscoverPlatformTools(filtered, map[string]interface{}{"domain": "alarms_nodes"})
	tools, _ := res["tools"].([]map[string]interface{})
	if len(tools) != 2 {
		t.Fatalf("expected 2 discovered tools (list_alarms, list_nodes), got %+v", res)
	}
	resEmpty := executeDiscoverPlatformTools(filtered, map[string]interface{}{"domain": "runtimes_im"})
	if resEmpty["count"] != 0 {
		t.Fatalf("expected 0 runtimes_im tools under allowlist, got %+v", resEmpty)
	}
	resBad := executeDiscoverPlatformTools(filtered, map[string]interface{}{"domain": "invalid_domain"})
	if resBad["ok"] != false {
		t.Fatalf("expected ok=false for unknown domain, got %+v", resBad)
	}

	// Verify progressive catalog exposes core subset + discover when full list is allowed.
	initial, includeDiscover := selectInitialChatGatewayTools(all, model.ChatGatewayConfig{})
	if !includeDiscover || len(initial) == 0 || len(initial) >= len(all) {
		t.Fatalf("expected progressive core subset + discover=true, got initial=%d total=%d discover=%v", len(initial), len(all), includeDiscover)
	}
}

func TestChatGatewayLLMGatewayHardInterceptsDestructiveTool(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-confirm-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:         true,
		Secret:          gwSecret,
		PublicWebURL:    "https://analyzer.test",
		RoutingMode:     "llm_gateway_mcp",
		GatewayMaxSteps: 6,
	}

	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})
	arcDir := filepath.Join(t.TempDir(), "extracted", "arc-llm-del")
	if err := os.MkdirAll(arcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-llm-del", UserID: "alice", Username: "alice",
		Filename: "llm-del.tar.gz", ExtractPath: arcDir, Status: "ready",
	})

	// Model tries to execute delete_archive AND pin_archive in the same batch; both must be intercepted/aborted.
	var llmCalls atomic.Int32
	srv.chatGatewayLLMCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _, _ string) (string, model.AIConfig, ai.TokenUsage, error) {
		llmCalls.Add(1)
		return `{"tools":[{"name":"delete_archive","args":{"archive_id":"arc-llm-del"}},{"name":"pin_archive","args":{"archive_id":"arc-llm-del","pinned":true}}]}`, model.AIConfig{}, ai.TokenUsage{}, nil
	}

	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del", MessageID: "msg-del-llm-1", SenderID: "alice",
		Text: "@bot 帮我把 arc-llm-del 删除掉", Mentioned: true,
	})
	if w1.Code != http.StatusOK {
		t.Fatalf("inbound failed: %d %s", w1.Code, w1.Body.String())
	}
	var r1 model.ChatInboundResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &r1); err != nil {
		t.Fatal(err)
	}
	if r1.Action != "confirm_action" || r1.DraftID == "" || r1.BindingID == "" {
		t.Fatalf("expected hard-intercepted confirm_action draft, got %+v", r1)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected loop to stop immediately after destructive intercept (1 call), got %d", llmCalls.Load())
	}
	arc, err := st.GetArchive("arc-llm-del")
	if err != nil {
		t.Fatalf("archive must NOT be deleted before confirmation: %v", err)
	}
	if arc.Pinned {
		t.Fatalf("subsequent tool in batch (pin_archive) must NOT execute after destructive intercept")
	}

	// Ack and confirm -> archive gets deleted.
	ackW := doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "grp-del", BotMessageID: "bot-llm-confirm-1", BindingID: r1.BindingID,
	})
	if ackW.Code != http.StatusOK {
		t.Fatalf("ack failed: %d %s", ackW.Code, ackW.Body.String())
	}
	w2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-del", MessageID: "msg-del-llm-2", SenderID: "alice",
		Text: "确认", ReplyToMessageID: "bot-llm-confirm-1", Mentioned: true,
	})
	if w2.Code != http.StatusOK {
		t.Fatalf("confirm failed: %d %s", w2.Code, w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), `"action":"mcp_tool"`) {
		t.Fatalf("expected action=mcp_tool after confirmation, got %s", w2.Body.String())
	}
	if _, err := st.GetArchive("arc-llm-del"); err == nil {
		t.Fatalf("expected archive arc-llm-del to be deleted after user confirmation")
	}
}

func TestChatGatewayLLMGatewayFastAckAsyncAndCancelAndFallback(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-async-secret"
	srv.chatAsyncFastAckWait = 80 * time.Millisecond
	fbTrue := true
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                   true,
		Secret:                    gwSecret,
		RoutingMode:               "llm_gateway_mcp",
		ExecutorTimeoutSec:        30,
		ExecutorFallbackToBuiltin: &fbTrue,
		MaxActiveTasksPerUser:     2,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})

	// 1. Slow completion switches to executor_pending and delivers final answer via outbound SSE event.
	releaseCh := make(chan struct{})
	srv.chatGatewayLLMCompleter = func(ctx context.Context, _ string, _ ai.ModelSelector, _, _ string) (string, model.AIConfig, ai.TokenUsage, error) {
		select {
		case <-releaseCh:
			return `{"reply":"异步分析完成：一切正常"}`, model.AIConfig{}, ai.TokenUsage{}, nil
		case <-ctx.Done():
			return "", model.AIConfig{}, ai.TokenUsage{}, ctx.Err()
		}
	}

	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-async", MessageID: "msg-async-1", SenderID: "alice",
		Text: "@bot 请做个深度巡检", Mentioned: true,
	})
	var r1 model.ChatInboundResponse
	_ = json.Unmarshal(w1.Body.Bytes(), &r1)
	if r1.Action != "executor_pending" || r1.BindingID == "" {
		t.Fatalf("expected executor_pending on slow LLM call, got %+v", r1)
	}
	close(releaseCh)

	deadline := time.Now().Add(2 * time.Second)
	var delivered *model.ChatOutboundEvent
	for time.Now().Before(deadline) {
		evs, _ := st.ListChatOutboundEventsAfter(0, "im", 10)
		for i := range evs {
			if evs[i].ReplyToMessageID == "msg-async-1" {
				evCopy := evs[i]
				delivered = &evCopy
				break
			}
		}
		if delivered != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if delivered == nil || delivered.Status != "llm_gateway_mcp" || !strings.Contains(delivered.Text, "异步分析完成") {
		t.Fatalf("expected async outbound delivery, got %+v", delivered)
	}

	// 2. Quote-reply "取消" aborts an in-flight llm_gateway_mcp run.
	blockCh := make(chan struct{})
	defer close(blockCh)
	var cancelled atomic.Bool
	srv.chatGatewayLLMCompleter = func(ctx context.Context, _ string, _ ai.ModelSelector, _, _ string) (string, model.AIConfig, ai.TokenUsage, error) {
		select {
		case <-blockCh:
			return `{"reply":"不应返回"}`, model.AIConfig{}, ai.TokenUsage{}, nil
		case <-ctx.Done():
			cancelled.Store(true)
			return "", model.AIConfig{}, ai.TokenUsage{}, ctx.Err()
		}
	}
	w2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-async", MessageID: "msg-async-2", SenderID: "alice",
		Text: "@bot 跑个很慢的分析", Mentioned: true,
	})
	var r2 model.ChatInboundResponse
	_ = json.Unmarshal(w2.Body.Bytes(), &r2)
	if r2.Action != "executor_pending" || r2.BindingID == "" {
		t.Fatalf("expected executor_pending, got %+v", r2)
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "grp-async", BotMessageID: "bot-pending-2", BindingID: r2.BindingID,
	})
	wCancel := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-async", MessageID: "msg-cancel-2", SenderID: "alice",
		Text: "取消", ReplyToMessageID: "bot-pending-2", Mentioned: true,
	})
	if wCancel.Code != http.StatusOK {
		t.Fatalf("cancel request failed: %d %s", wCancel.Code, wCancel.Body.String())
	}
	if !strings.Contains(wCancel.Body.String(), `"action":"executor_cancelled"`) {
		t.Fatalf("expected executor_cancelled, got %s", wCancel.Body.String())
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !cancelled.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if !cancelled.Load() {
		t.Fatal("expected quote-reply cancel to abort in-flight llm_gateway_mcp context")
	}
	for time.Now().Before(deadline) && srv.countActiveChatAsyncExecsForUser("alice") > 0 {
		time.Sleep(15 * time.Millisecond)
	}

	// 3. LLM error falls back to builtin with explicit notice when fallback=true.
	srv.chatGatewayLLMCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _, _ string) (string, model.AIConfig, ai.TokenUsage, error) {
		return "", model.AIConfig{}, ai.TokenUsage{}, errors.New("upstream 503 overloaded")
	}
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		return `{"action":"help"}`, nil
	}
	wFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-async", MessageID: "msg-fb-1", SenderID: "alice",
		Text: "@bot 帮我看看系统怎么了", Mentioned: true,
	})
	var rFB model.ChatInboundResponse
	_ = json.Unmarshal(wFB.Body.Bytes(), &rFB)
	if !strings.Contains(rFB.ReplyText, "已自动回退内置轻量路由") || !strings.Contains(rFB.ReplyText, "upstream 503") {
		t.Fatalf("expected explicit fallback notice, got %+v", rFB)
	}

	// 4. With fallback=false, LLM error returns Action=error directly.
	fbFalse := false
	srv.cfg.ChatGateway.ExecutorFallbackToBuiltin = &fbFalse
	wErr := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-async", MessageID: "msg-err-1", SenderID: "alice",
		Text: "@bot 帮我看看系统怎么了", Mentioned: true,
	})
	var rErr model.ChatInboundResponse
	_ = json.Unmarshal(wErr.Body.Bytes(), &rErr)
	if rErr.Action != "error" || !strings.Contains(rErr.ReplyText, "upstream 503") {
		t.Fatalf("expected direct error when fallback=false, got %+v", rErr)
	}
}

func TestChatGatewaySimulateLLMGatewayMode(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	globalAI := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "prof-sim-1",
		Models: []model.AIModelProfile{
			{
				ID:       "prof-sim-1",
				Name:     "Sim Fast",
				Provider: "openai",
				BaseURL:  "http://127.0.0.1:19999/v1",
				APIKey:   "sk-hidden",
				Model:    "gpt-4o-mini",
				Group:    "im-fast",
			},
		},
	}
	if err := st.SaveAIConfig(&globalAI); err != nil {
		t.Fatal(err)
	}
	srv.aiSvc.UpdateConfig(globalAI)

	body, _ := json.Marshal(map[string]interface{}{
		"text":                "@bot 帮我查一下最近的告警",
		"routing_mode":        "llm_gateway_mcp",
		"gateway_model_group": "im-fast",
		"gateway_max_steps":   10,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/simulate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChatGatewaySimulate(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/chat/simulate failed: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-hidden") {
		t.Fatal("simulate response must not leak API key")
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["stage"] != "l1_llm_gateway_mcp" || resp["gateway_ready"] != true || resp["effective_routing_mode"] != "llm_gateway_mcp" {
		t.Fatalf("unexpected simulate response: %+v", resp)
	}
	gwModels, _ := resp["gateway_models"].([]interface{})
	if len(gwModels) != 1 {
		t.Fatalf("expected 1 matched gateway model, got %+v", resp["gateway_models"])
	}
	sysPrompt, _ := resp["compiled_system_prompt"].(string)
	if !strings.Contains(sysPrompt, "llm_gateway_mcp") || !strings.Contains(sysPrompt, "discover_platform_tools") {
		t.Fatalf("expected ReAct instructions in compiled_system_prompt, got: %s", sysPrompt)
	}
}

func TestChatGatewayLLMGatewayNativeToolsDynamicDiscover(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-fc-discover"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "auto",
		GatewayMaxSteps:     6,
	}
	_ = st.SaveUser(&model.User{
		Username: "admin", Role: model.RoleAdmin, Status: "active",
	})

	var turn atomic.Int32
	var sawListAlarmsTool atomic.Bool
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, msgs []ai.ChatMessage, tools []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		switch turn.Add(1) {
		case 1:
			return &ai.ChatToolTurnResponse{
				ToolCalls: []ai.ChatToolCall{{
					ID:   "tc-1",
					Type: "function",
					Function: ai.ChatToolCallFunction{
						Name:      "discover_platform_tools",
						Arguments: `{"domain":"alarms_nodes"}`,
					},
				}},
			}, model.AIConfig{}, nil
		case 2:
			for _, td := range tools {
				if td.Function.Name == "list_alarms" {
					sawListAlarmsTool.Store(true)
				}
			}
			return &ai.ChatToolTurnResponse{
				ToolCalls: []ai.ChatToolCall{{
					ID:   "tc-2",
					Type: "function",
					Function: ai.ChatToolCallFunction{
						Name:      "list_alarms",
						Arguments: `{"status":"active"}`,
					},
				}},
			}, model.AIConfig{}, nil
		default:
			if len(msgs) < 5 {
				t.Fatalf("expected tool outputs accumulated in messages, got %d", len(msgs))
			}
			return &ai.ChatToolTurnResponse{
				Content: "当前无活跃严重告警。",
			}, model.AIConfig{}, nil
		}
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fc", MessageID: "fc-1", SenderID: "admin",
		Text: "@bot 帮我看看当前活跃告警", Mentioned: true,
	})
	var resp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Action != "llm_gateway_mcp" || !strings.Contains(resp.ReplyText, "无活跃严重告警") {
		t.Fatalf("unexpected native FC response: %+v", resp)
	}
	if !sawListAlarmsTool.Load() {
		t.Fatal("expected list_alarms schema to be dynamically loaded after discover_platform_tools")
	}
}

func TestChatGatewayLLMGatewayNativeToolsHardIntercept(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-fc-del"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "native_tools",
		GatewayMaxSteps:     6,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})
	arcDir := filepath.Join(t.TempDir(), "extracted", "arc-fc-del")
	_ = os.MkdirAll(arcDir, 0o700)
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-fc-del", UserID: "alice", Username: "alice",
		Filename: "fc-del.tar.gz", ExtractPath: arcDir, Status: "ready",
	})

	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _ []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		return &ai.ChatToolTurnResponse{
			ToolCalls: []ai.ChatToolCall{
				{ID: "tc-del", Type: "function", Function: ai.ChatToolCallFunction{Name: "delete_archive", Arguments: `{"archive_id":"arc-fc-del"}`}},
				{ID: "tc-pin", Type: "function", Function: ai.ChatToolCallFunction{Name: "pin_archive", Arguments: `{"archive_id":"arc-fc-del","pinned":true}`}},
			},
		}, model.AIConfig{}, nil
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fc-del", MessageID: "fc-del-1", SenderID: "alice",
		Text: "@bot 删除 arc-fc-del", Mentioned: true,
	})
	var resp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Action != "confirm_action" || resp.DraftID == "" {
		t.Fatalf("expected hard-intercepted confirm_action draft from native FC, got %+v", resp)
	}
	arc, err := st.GetArchive("arc-fc-del")
	if err != nil {
		t.Fatalf("archive must NOT be deleted before confirmation: %v", err)
	}
	if arc.Pinned {
		t.Fatal("subsequent pin_archive in batch must NOT execute after destructive intercept")
	}
}

func TestChatGatewayLLMGatewayNativeToolsAutoFallbackToReAct(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-fc-fb"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "auto",
		GatewayMaxSteps:     4,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
	})

	var nativeCalled, reactCalled atomic.Bool
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _ []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		nativeCalled.Store(true)
		return nil, model.AIConfig{}, ai.ErrNativeToolsUnsupported
	}
	srv.chatGatewayLLMCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _, _ string) (string, model.AIConfig, ai.TokenUsage, error) {
		reactCalled.Store(true)
		return `{"reply":"已自动降级到 ReAct JSON 完成回复。"}`, model.AIConfig{}, ai.TokenUsage{}, nil
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fc-fb", MessageID: "fc-fb-1", SenderID: "alice",
		Text: "@bot 检查一下系统状态", Mentioned: true,
	})
	var resp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !nativeCalled.Load() || !reactCalled.Load() {
		t.Fatalf("expected nativeCalled=true and reactCalled=true, got native=%v react=%v", nativeCalled.Load(), reactCalled.Load())
	}
	if resp.Action != "llm_gateway_mcp" || !strings.Contains(resp.ReplyText, "已自动降级到 ReAct JSON") {
		t.Fatalf("unexpected fallback response: %+v", resp)
	}
}

func TestChatGatewayLLMGatewaySoloTaskCompletionNotification(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-llm-solo-notify"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		PublicWebURL:        "https://analyzer.test",
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "native_tools",
		GatewayMaxSteps:     4,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})

	step := 0
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _ []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		step++
		if step == 1 {
			return &ai.ChatToolTurnResponse{
				ToolCalls: []ai.ChatToolCall{{
					ID:   "call-solo-1",
					Type: "function",
					Function: ai.ChatToolCallFunction{
						Name:      "create_solo_task",
						Arguments: `{"agent_id":"worker","archive_id":"arc-a","title":"Solo 检查磁盘延迟","description":"检查 arc-a 中的磁盘高延迟原因"}`,
					},
				}},
			}, model.AIConfig{}, nil
		}
		return &ai.ChatToolTurnResponse{
			Content: "已将任务派送给 worker 专家，完成后将自动回传结果。",
		}, model.AIConfig{}, nil
	}

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-llm-solo", ThreadID: "thr-llm-1", MessageID: "msg-llm-solo-1", SenderID: "alice",
		Text: "@bot 派给 worker 专家分析 arc-a", Mentioned: true,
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
	job, err := st.GetDiagnosis(resp.JobID)
	if err != nil || job == nil || !job.IsSolo() {
		t.Fatalf("expected persisted solo job, got %+v err=%v", job, err)
	}
	if job.ExternalChannel != "im" || job.ExternalGroupID != "grp-llm-solo" || job.ExternalThreadID != "thr-llm-1" || job.ExternalMessageID != "msg-llm-solo-1" || job.TriggerSource != "chat_gateway" {
		t.Fatalf("unexpected solo job IM metadata: channel=%q group=%q thread=%q msg=%q src=%q",
			job.ExternalChannel, job.ExternalGroupID, job.ExternalThreadID, job.ExternalMessageID, job.TriggerSource)
	}
	if bindRec, bErr := st.BindChatBotMessage(resp.BindingID, "im", "grp-llm-solo", "bot-llm-solo-1"); bErr != nil || bindRec == nil || bindRec.JobID != job.ID {
		t.Fatalf("expected chat binding %q -> %q, got %+v err=%v", resp.BindingID, job.ID, bindRec, bErr)
	}
	if gotRec, bErr := st.GetChatBindingByBotMessage("im", "grp-llm-solo", "bot-llm-solo-1"); bErr != nil || gotRec == nil || gotRec.JobID != job.ID {
		t.Fatalf("expected bot message lookup -> %q, got %+v err=%v", job.ID, gotRec, bErr)
	}

	_ = st.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		j.Issues[0].Result = &model.DiagnosisFinding{
			Summary:            "检测到磁盘队列深度打满导致写入延迟",
			RootCauseComponent: "nvme1n1",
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
	if doneEv == nil || doneEv.ReplyToMessageID != "msg-llm-solo-1" || doneEv.ThreadID != "thr-llm-1" ||
		!strings.Contains(doneEv.Text, "检测到磁盘队列深度打满") || !strings.Contains(doneEv.Text, "nvme1n1") || !strings.Contains(doneEv.WebURL, job.ID) {
		t.Fatalf("expected solo completion outbound event with summary and web_url, got %+v", doneEv)
	}
}

func TestChatGatewayGroupScopedArchivesAndJobsIsolation(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-group-iso-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:         true,
		Secret:          gwSecret,
		RoutingMode:     "llm_gateway_mcp",
		GatewayMaxSteps: 3,
	}

	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	// Two archives owned by bob: one bound to grp-a, one bound to grp-b.
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-grp-a", UserID: "bob", Username: "bob",
		Filename: "ceph-a.tar.gz", Status: "ready", UploadTime: time.Now().UTC().Add(-2 * time.Minute),
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-grp-b", UserID: "bob", Username: "bob",
		Filename: "minio-b.tar.gz", Status: "ready", UploadTime: time.Now().UTC().Add(-1 * time.Minute),
	})
	_ = st.SaveChatGroupArchive(&model.ChatGroupArchiveRecord{
		Channel: "im", GroupID: "grp-a", ArchiveID: "arc-grp-a", Owner: "bob",
	})
	_ = st.SaveChatFileUpload(&model.ChatFileUploadRecord{
		Channel: "im", GroupID: "grp-b", ArchiveID: "arc-grp-b", Owner: "bob", Filename: "minio-b.tar.gz",
	})

	// Two jobs owned by bob: one bound to grp-a, one bound to grp-b.
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "job-grp-a", Owner: "bob", Symptom: "Ceph A OSD hang", Kind: "solo",
		Issues: []model.DiagnosisIssue{{Status: "done"}}, UpdatedAt: time.Now().UTC().Add(-2 * time.Minute),
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "job-grp-b", Owner: "bob", Symptom: "MinIO B timeout", Kind: "solo",
		Issues: []model.DiagnosisIssue{{Status: "done"}}, UpdatedAt: time.Now().UTC().Add(-1 * time.Minute),
	})
	_ = st.SaveChatBinding(&model.ChatBindingRecord{
		ID: "bind-a", Channel: "im", GroupID: "grp-a", JobID: "job-grp-a", Owner: "bob",
	})
	_ = st.SaveChatBinding(&model.ChatBindingRecord{
		ID: "bind-b", Channel: "im", GroupID: "grp-b", JobID: "job-grp-b", Owner: "bob",
	})

	var mu sync.Mutex
	var capturedPrompt string
	srv.chatGatewayLLMCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _, usrPrompt string) (string, model.AIConfig, ai.TokenUsage, error) {
		mu.Lock()
		capturedPrompt = usrPrompt
		mu.Unlock()
		return `{"reply":"ok"}`, model.AIConfig{}, ai.TokenUsage{}, nil
	}

	reqBody, _ := json.Marshal(map[string]interface{}{
		"channel":    "im",
		"group_id":   "grp-b",
		"message_id": "msg-iso-b1",
		"sender_id":  "bob",
		"text":       "@bot 刚才的包情况如何",
		"mentioned":  true,
		"recent_messages": []map[string]interface{}{
			{"message_id": "prev-a1", "sender_id": "assistant", "role": "assistant", "text": "上一轮发现 MinIO 连接池耗尽"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/inbound", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", w.Code, w.Body.String())
	}

	mu.Lock()
	got := capturedPrompt
	mu.Unlock()
	if strings.Contains(got, "arc-grp-a") || strings.Contains(got, "job-grp-a") || strings.Contains(got, "Ceph A OSD hang") {
		t.Fatalf("grp-a asset leaked into grp-b prompt: %s", got)
	}
	if !strings.Contains(got, "arc-grp-b") || !strings.Contains(got, "job-grp-b") {
		t.Fatalf("expected grp-b archive and job in prompt, got: %s", got)
	}
	if !strings.Contains(got, `"role":"assistant"`) || !strings.Contains(got, "MinIO 连接池耗尽") {
		t.Fatalf("expected assistant role preserved in recent_messages, got: %s", got)
	}
}

func TestChatGatewayNativeToolsMultiTurnSessionMemoryAndDedup(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-multiturn-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "native_tools",
		GatewayMaxSteps:     3,
	}

	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveChatSession(&model.ChatSessionState{
		Channel:         "wecom",
		GroupID:         "grp-mt",
		ActiveArchiveID: "arc-mt-1",
		ActiveJobID:     "job-mt-1",
		RollingSummary:  "- 早期排查确认 osd.9 心跳超时",
		Turns: []model.ChatSessionTurn{
			{
				TurnID:        "t1",
				MessageID:     "m-covered-1",
				SenderID:      "bob",
				SenderName:    "Bob",
				UserText:      "先看看 osd.9 的日志",
				AssistantText: "发现 2 条 slow ops 告警，位于 nvme0n1。",
				ArchiveID:     "arc-mt-1",
			},
		},
	})

	var mu sync.Mutex
	var capturedMsgs []ai.ChatMessage
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, msgs []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		mu.Lock()
		capturedMsgs = append([]ai.ChatMessage(nil), msgs...)
		mu.Unlock()
		return &ai.ChatToolTurnResponse{Content: "nvme0n1 存在队列打满现象。"}, model.AIConfig{}, nil
	}

	reqBody, _ := json.Marshal(map[string]interface{}{
		"channel":    "wecom",
		"group_id":   "grp-mt",
		"message_id": "m-mt-2",
		"sender_id":  "bob",
		"text":       "@bot 展开讲讲那个慢盘问题",
		"mentioned":  true,
		"recent_messages": []map[string]interface{}{
			{"message_id": "m-covered-1", "sender_id": "bob", "text": "先看看 osd.9 的日志"},
			{"message_id": "m-fresh-1", "sender_id": "carol", "text": "我也看到 I/O wait 飙高"},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/inbound", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", w.Code, w.Body.String())
	}

	mu.Lock()
	msgs := capturedMsgs
	mu.Unlock()
	if len(msgs) != 4 {
		t.Fatalf("expected [system, user(history), assistant(history), user(current)], got %d: %+v", len(msgs), msgs)
	}
	// Static system prefix comes first, followed by dynamic working memory & rolling summary.
	if msgs[0].Role != "system" || !strings.HasPrefix(msgs[0].Content, "你是分布式存储日志分析平台的 IM 智能助理") {
		t.Fatalf("expected static immutable prefix at start of system prompt, got: %s", msgs[0].Content)
	}
	if !strings.Contains(msgs[0].Content, "arc-mt-1") || !strings.Contains(msgs[0].Content, "job-mt-1") || !strings.Contains(msgs[0].Content, "osd.9 心跳超时") {
		t.Fatalf("expected working memory & rolling summary in system prompt, got: %s", msgs[0].Content)
	}
	if msgs[1].Role != "user" || !strings.Contains(msgs[1].Content, "[Bob] 先看看 osd.9 的日志") {
		t.Fatalf("unexpected history user msg: %+v", msgs[1])
	}
	if msgs[2].Role != "assistant" || !strings.Contains(msgs[2].Content, "nvme0n1") {
		t.Fatalf("unexpected history assistant msg: %+v", msgs[2])
	}
	// m-covered-1 must be deduplicated from current user recent_messages; m-fresh-1 must stay.
	if msgs[3].Role != "user" || strings.Contains(msgs[3].Content, "m-covered-1") || !strings.Contains(msgs[3].Content, "m-fresh-1") {
		t.Fatalf("expected m-covered-1 deduplicated and m-fresh-1 retained in current user prompt, got: %s", msgs[3].Content)
	}
}
