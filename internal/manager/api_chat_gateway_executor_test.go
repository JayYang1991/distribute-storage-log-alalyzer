package manager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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

func TestChatGatewayIMMCPToolsAndBridgeRPC(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-rpc-sec"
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
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})
	_ = st.SaveUser(&model.User{
		Username: "viewer", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})
	_ = st.SaveChatFileUpload(&model.ChatFileUploadRecord{
		Channel:   "im",
		GroupID:   "grp-rpc",
		Owner:     "alice",
		IMFileKey: "imk-dup-1",
		Filename:  "already.tar.gz",
		ArchiveID: "arc-a",
		CreatedAt: time.Now().UTC(),
	})

	// Spin up a real HTTP server so a simulated chat-bridge SSE client receives event: bridge_rpc.
	ts := httptest.NewServer(srv.buildMux())
	defer ts.Close()

	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/chat/v1/outbound/stream?channel=im&since=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	sseResp, err := ts.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("failed to connect SSE stream: %v", err)
	}
	defer sseResp.Body.Close()

	rpcSeen := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		var curEvent string
		var curData strings.Builder
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				ev := strings.TrimSpace(curEvent)
				data := strings.TrimSpace(curData.String())
				curEvent = ""
				curData.Reset()
				if ev == "bridge_rpc" && data != "" {
					var req model.ChatBridgeRPCRequest
					if json.Unmarshal([]byte(data), &req) == nil && req.RPCID != "" {
						rpcSeen <- req.Method
						reply := model.ChatBridgeRPCReply{
							RPCID:   req.RPCID,
							Channel: req.Channel,
							GroupID: req.GroupID,
						}
						if req.Method == "fetch_history" {
							reply.Messages = []model.ChatContextMessage{
								{MessageID: "m-rpc-1", SenderID: "bob", Text: "nvme0 write timeout 报错", Timestamp: time.Now().UTC()},
							}
							reply.Files = []model.ChatFileRef{
								{RefID: "r-new", IMFileKey: "imk-new-1", Name: "node1.tar.gz", Size: 1024, Kind: "archive"},
								{RefID: "r-dup", IMFileKey: "imk-dup-1", Name: "already.tar.gz", Size: 2048, Kind: "archive"},
							}
						}
						raw, _ := json.Marshal(reply)
						postReq, _ := http.NewRequestWithContext(sseCtx, http.MethodPost, ts.URL+"/api/chat/v1/rpc/reply", bytes.NewReader(raw))
						postReq.Header.Set("Content-Type", "application/json")
						postReq.Header.Set("X-Chat-Gateway-Secret", gwSecret)
						if resp, pErr := ts.Client().Do(postReq); pErr == nil {
							_, _ = io.Copy(io.Discard, resp.Body)
							_ = resp.Body.Close()
						}
					}
				}
				continue
			}
			if strings.HasPrefix(line, "event:") {
				curEvent = strings.TrimPrefix(line, "event:")
			} else if strings.HasPrefix(line, "data:") {
				if curData.Len() > 0 {
					curData.WriteByte('\n')
				}
				curData.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
	}()

	// Wait until the SSE subscriber is registered on the server.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.chatRPCMu.Lock()
		n := len(srv.chatRPCSubs["im"])
		srv.chatRPCMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	callTool := func(tok, name string, args map[string]interface{}) (map[string]interface{}, bool) {
		w := doMCPReq(srv, tok, map[string]interface{}{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]interface{}{"name": name, "arguments": args},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("MCP tool %s HTTP %d: %s", name, w.Code, w.Body.String())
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
			t.Fatalf("decode MCP response for %s: %v (%s)", name, err, w.Body.String())
		}
		var parsed map[string]interface{}
		if len(env.Result.Content) > 0 {
			_ = json.Unmarshal([]byte(env.Result.Content[0].Text), &parsed)
		}
		return parsed, env.Result.IsError
	}

	// 1. Authorized turn: im_get_context (via live bridge RPC) -> im_list_files (dedup annotation) -> im_trigger_upload (accepted, reused, hallucinated).
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		ctxRes, isErr := callTool(tok, "im_get_context", map[string]interface{}{"refresh_from_bridge": true, "limit": 10})
		if isErr {
			t.Fatalf("im_get_context failed: %+v", ctxRes)
		}
		if ctxRes["source"] != "bridge_rpc" {
			t.Fatalf("expected im_get_context source=bridge_rpc, got %+v", ctxRes)
		}
		msgs, _ := ctxRes["messages"].([]interface{})
		if len(msgs) != 1 {
			t.Fatalf("expected 1 message from bridge RPC, got %+v", ctxRes)
		}

		filesRes, isErr := callTool(tok, "im_list_files", map[string]interface{}{"only_uploadable": true})
		if isErr {
			t.Fatalf("im_list_files failed: %+v", filesRes)
		}
		files, _ := filesRes["files"].([]interface{})
		if len(files) != 2 {
			t.Fatalf("expected 2 merged files in im_list_files, got %+v", filesRes)
		}
		var newRefID, dupRefID string
		var sawDedup bool
		for _, rawF := range files {
			fm, _ := rawF.(map[string]interface{})
			switch fm["name"] {
			case "node1.tar.gz":
				newRefID, _ = fm["ref_id"].(string)
			case "already.tar.gz":
				dupRefID, _ = fm["ref_id"].(string)
				if fm["already_uploaded_archive_id"] == "arc-a" {
					sawDedup = true
				}
			}
		}
		if !sawDedup || newRefID == "" || dupRefID == "" {
			t.Fatalf("expected dedup annotation on already.tar.gz and valid ref_ids, got %+v", files)
		}

		// Hallucinated ref_id must fail.
		if _, badErr := callTool(tok, "im_trigger_upload", map[string]interface{}{"target_ref_ids": []string{"fake-ref-999"}}); !badErr {
			t.Fatal("expected hallucinated ref_id to be rejected")
		}

		// Already uploaded file returns status=reused.
		reusedRes, rErr := callTool(tok, "im_trigger_upload", map[string]interface{}{"target_ref_ids": []string{dupRefID}})
		if rErr || reusedRes["status"] != "reused" {
			t.Fatalf("expected reused status for already uploaded file, got err=%v res=%+v", rErr, reusedRes)
		}

		// Valid new file queues async BridgeAction.
		upRes, uErr := callTool(tok, "im_trigger_upload", map[string]interface{}{
			"target_ref_ids": []string{newRefID},
			"remark":         "nvme0 timeout",
		})
		if uErr || upRes["status"] != "accepted" {
			t.Fatalf("expected accepted upload action, got err=%v res=%+v", uErr, upRes)
		}
		return "已触发 node1.tar.gz 上传，复用 already.tar.gz。", nil
	}

	wUp := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rpc", MessageID: "rpc-up-1", SenderID: "alice",
		Text: "@bot 帮我把刚才群里的日志包上传一下", Mentioned: true,
	})
	if wUp.Code != http.StatusOK {
		t.Fatalf("inbound failed: %d %s", wUp.Code, wUp.Body.String())
	}
	var upResp model.ChatInboundResponse
	if err := json.Unmarshal(wUp.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	if upResp.Action != "upload_pending" || len(upResp.BridgeActions) != 1 || len(upResp.ArchiveIDs) != 1 || upResp.ArchiveIDs[0] != "arc-a" {
		t.Fatalf("unexpected upload_pending response: %+v", upResp)
	}
	select {
	case m := <-rpcSeen:
		if m != "fetch_history" {
			t.Fatalf("expected fetch_history RPC, got %q", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected live SSE fetch_history RPC event")
	}

	// 2. Unauthorized user (viewer without archive:upload) is denied by im_trigger_upload.
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		_, isErr := callTool(tok, "im_trigger_upload", map[string]interface{}{"target_ref_ids": []string{"f-v1"}})
		if !isErr {
			t.Fatal("expected viewer without archive:upload to be denied")
		}
		return "权限不足", nil
	}
	wDeny := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rpc", MessageID: "rpc-deny-1", SenderID: "viewer",
		Text: "@bot 上传这个日志", Mentioned: true,
		FileRefs: []model.ChatFileRef{{RefID: "f-v1", IMFileKey: "imk-v1", Name: "v1.tar.gz", Size: 100, Kind: "archive"}},
	})
	if wDeny.Code != http.StatusOK {
		t.Fatalf("viewer inbound failed: %d %s", wDeny.Code, wDeny.Body.String())
	}
	var denyResp model.ChatInboundResponse
	_ = json.Unmarshal(wDeny.Body.Bytes(), &denyResp)
	if len(denyResp.BridgeActions) != 0 {
		t.Fatalf("unauthorized user must not produce BridgeActions: %+v", denyResp)
	}

	// 3. create_squad_task inside IM ephemeral MCP session records sess.JobID, BindingID, external IM fields, and emits done summary.
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		res, isErr := callTool(tok, "create_squad_task", map[string]interface{}{
			"squad_id":    "sq-1",
			"archive_id":  "arc-a",
			"title":       "排查 nvme0 超时",
			"description": "群聊上报 nvme0 写入超时",
		})
		if isErr {
			t.Fatalf("create_squad_task failed: %+v", res)
		}
		return "已发起小队排查任务。", nil
	}
	wTask := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rpc", MessageID: "rpc-task-1", SenderID: "alice",
		Text: "@bot 用 sq-1 排查 arc-a", Mentioned: true,
	})
	if wTask.Code != http.StatusOK {
		t.Fatalf("task inbound failed: %d %s", wTask.Code, wTask.Body.String())
	}
	var taskResp model.ChatInboundResponse
	_ = json.Unmarshal(wTask.Body.Bytes(), &taskResp)
	if taskResp.Action != "task_created" || taskResp.JobID == "" || taskResp.BindingID == "" || !strings.Contains(taskResp.WebURL, taskResp.JobID) {
		t.Fatalf("expected task_created with JobID, BindingID, and WebURL, got %+v", taskResp)
	}
	squadJob, err := st.GetDiagnosis(taskResp.JobID)
	if err != nil || squadJob == nil {
		t.Fatalf("get squad job failed: %v", err)
	}
	if squadJob.ExternalChannel != "im" || squadJob.ExternalGroupID != "grp-rpc" || squadJob.ExternalMessageID != "rpc-task-1" || squadJob.TriggerSource != "chat_gateway" {
		t.Fatalf("unexpected squad job IM metadata: channel=%q group=%q msg=%q src=%q",
			squadJob.ExternalChannel, squadJob.ExternalGroupID, squadJob.ExternalMessageID, squadJob.TriggerSource)
	}
	if bindRec, bErr := st.BindChatBotMessage(taskResp.BindingID, "im", "grp-rpc", "bot-squad-rpc-1"); bErr != nil || bindRec == nil || bindRec.JobID != squadJob.ID {
		t.Fatalf("expected chat binding %q -> %q, got %+v err=%v", taskResp.BindingID, squadJob.ID, bindRec, bErr)
	}
	if gotRec, bErr := st.GetChatBindingByBotMessage("im", "grp-rpc", "bot-squad-rpc-1"); bErr != nil || gotRec == nil || gotRec.JobID != squadJob.ID {
		t.Fatalf("expected bot message lookup -> %q, got %+v err=%v", squadJob.ID, gotRec, bErr)
	}
	_ = st.UpdateDiagnosis(squadJob.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		j.Issues[0].Result = &model.DiagnosisFinding{
			Summary:            "定位到 nvme0 队列超时导致 IO 卡顿",
			RootCauseComponent: "nvme0",
		}
		return nil
	})
	updatedSquad, _ := st.GetDiagnosis(squadJob.ID)
	srv.onDiagnosisJobStateUpdated("in_progress", updatedSquad, nil)
	evs, _ := st.ListChatOutboundEventsAfter(0, "im", 50)
	var squadDone *model.ChatOutboundEvent
	for i := range evs {
		if evs[i].JobID == squadJob.ID && evs[i].Status == "done" {
			squadDone = &evs[i]
			break
		}
	}
	if squadDone == nil || !strings.Contains(squadDone.Text, "定位到 nvme0 队列超时") || !strings.Contains(squadDone.Text, squadJob.ID) {
		t.Fatalf("expected squad done outbound summary event, got %+v (all=%+v)", squadDone, evs)
	}

	// 4. create_solo_task inside IM ephemeral MCP session persists IM metadata and emits completion summary.
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		tok := req.ExtraEnv["DLA_MCP_TOKEN"]
		res, isErr := callTool(tok, "create_solo_task", map[string]interface{}{
			"agent_id":    "worker",
			"archive_id":  "arc-a",
			"title":       "Solo 排查 osd 抖动",
			"description": "检查 osd 心跳超时原因",
		})
		if isErr {
			t.Fatalf("create_solo_task failed: %+v", res)
		}
		return "已派送给 worker 专家处理。", nil
	}
	wSolo := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rpc", ThreadID: "thr-solo-1", MessageID: "rpc-solo-1", SenderID: "alice",
		Text: "@bot 让 worker 专家排查 arc-a", Mentioned: true,
	})
	if wSolo.Code != http.StatusOK {
		t.Fatalf("solo inbound failed: %d %s", wSolo.Code, wSolo.Body.String())
	}
	var soloResp model.ChatInboundResponse
	_ = json.Unmarshal(wSolo.Body.Bytes(), &soloResp)
	if soloResp.Action != "task_created" || soloResp.JobID == "" || soloResp.BindingID == "" || !strings.Contains(soloResp.WebURL, soloResp.JobID) {
		t.Fatalf("expected solo task_created with JobID, BindingID, and WebURL, got %+v", soloResp)
	}
	soloJob, err := st.GetDiagnosis(soloResp.JobID)
	if err != nil || soloJob == nil || !soloJob.IsSolo() {
		t.Fatalf("expected solo job, got %+v err=%v", soloJob, err)
	}
	if soloJob.ExternalChannel != "im" || soloJob.ExternalGroupID != "grp-rpc" || soloJob.ExternalThreadID != "thr-solo-1" || soloJob.ExternalMessageID != "rpc-solo-1" || soloJob.TriggerSource != "chat_gateway" {
		t.Fatalf("unexpected solo job IM metadata: channel=%q group=%q thread=%q msg=%q src=%q",
			soloJob.ExternalChannel, soloJob.ExternalGroupID, soloJob.ExternalThreadID, soloJob.ExternalMessageID, soloJob.TriggerSource)
	}
	_ = st.UpdateDiagnosis(soloJob.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		j.Issues[0].Result = &model.DiagnosisFinding{
			Summary:            "OSD 心跳超时由网络丢包引发",
			RootCauseComponent: "osd.12",
		}
		return nil
	})
	updatedSolo, _ := st.GetDiagnosis(soloJob.ID)
	srv.onDiagnosisJobStateUpdated("in_progress", updatedSolo, nil)
	evs, _ = st.ListChatOutboundEventsAfter(0, "im", 50)
	var soloDone *model.ChatOutboundEvent
	for i := range evs {
		if evs[i].JobID == soloJob.ID && evs[i].Status == "done" {
			soloDone = &evs[i]
			break
		}
	}
	if soloDone == nil || soloDone.ReplyToMessageID != "rpc-solo-1" || soloDone.ThreadID != "thr-solo-1" ||
		!strings.Contains(soloDone.Text, "OSD 心跳超时由网络丢包引发") || !strings.Contains(soloDone.Text, "osd.12") {
		t.Fatalf("expected solo done outbound summary event, got %+v", soloDone)
	}

	// 5. Direct non-IM MCP create_solo_task keeps empty ExternalChannel/ExternalGroupID and TriggerSource="mcp".
	aliceUser, _ := st.GetUserByUsername("alice")
	rawDirectRes, err := srv.executeMCPTool(context.Background(), aliceUser, "create_solo_task", map[string]interface{}{
		"agent_id":    "worker",
		"title":       "Direct MCP Solo",
		"description": "non-IM invocation",
	})
	if err != nil {
		t.Fatalf("direct executeMCPTool create_solo_task failed: %v", err)
	}
	var directJob struct {
		ID string `json:"id"`
	}
	rawBytes, _ := json.Marshal(rawDirectRes)
	_ = json.Unmarshal(rawBytes, &directJob)
	nonIMJob, err := st.GetDiagnosis(directJob.ID)
	if err != nil || nonIMJob == nil {
		t.Fatalf("get non-IM solo job failed: %v", err)
	}
	if nonIMJob.ExternalChannel != "" || nonIMJob.ExternalGroupID != "" || nonIMJob.TriggerSource != "mcp" {
		t.Fatalf("non-IM MCP task must not gain IM metadata: channel=%q group=%q src=%q",
			nonIMJob.ExternalChannel, nonIMJob.ExternalGroupID, nonIMJob.TriggerSource)
	}
}

func TestChatGatewayConfigExecutorFieldsAndSimulate(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveUser(&model.User{Username: "alice", Role: model.RoleUser, Status: "active"})
	aliceTok := "alice-sim-tok"
	srv.sessions.Store(aliceTok, "alice")

	doAdminJSON := func(method, path, tok string, body interface{}) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		srv.buildMux().ServeHTTP(w, req)
		return w
	}

	// 1. GET defaults.
	wGetDef := doAdminJSON(http.MethodGet, "/api/chat/config", adminTok, nil)
	if wGetDef.Code != http.StatusOK {
		t.Fatalf("GET /api/chat/config failed: %d %s", wGetDef.Code, wGetDef.Body.String())
	}
	var defView map[string]interface{}
	if err := json.Unmarshal(wGetDef.Body.Bytes(), &defView); err != nil {
		t.Fatal(err)
	}
	if defView["routing_mode"] != "builtin" {
		t.Fatalf("expected default routing_mode=builtin, got %+v", defView["routing_mode"])
	}
	if int(defView["executor_timeout_sec"].(float64)) != 180 {
		t.Fatalf("expected default executor_timeout_sec=180, got %+v", defView["executor_timeout_sec"])
	}
	if defView["executor_fallback_to_builtin"] != true {
		t.Fatalf("expected default executor_fallback_to_builtin=true, got %+v", defView["executor_fallback_to_builtin"])
	}
	if preview, _ := defView["immutable_core_prompt_preview"].(string); !strings.Contains(preview, "不可覆盖的安全内核红线") {
		t.Fatalf("expected immutable_core_prompt_preview populated, got %q", preview)
	}

	// 2. PUT validation rejects unknown routing_mode and executor_mcp without runtime ID/group.
	if w := doAdminJSON(http.MethodPut, "/api/chat/config", adminTok, map[string]interface{}{
		"routing_mode": "unknown_mode",
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid routing_mode, got %d %s", w.Code, w.Body.String())
	}
	if w := doAdminJSON(http.MethodPut, "/api/chat/config", adminTok, map[string]interface{}{
		"routing_mode": "executor_mcp",
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for executor_mcp without runtime id/group, got %d %s", w.Code, w.Body.String())
	}

	// 3. PUT round-trip with clamping (timeout > 600 -> 600, prompt > 8192 runes -> 8192) and deduped allowed_mcp_tools.
	longPrompt := strings.Repeat("规", maxCustomSystemPrompt+120)
	fbFalse := false
	wPut := doAdminJSON(http.MethodPut, "/api/chat/config", adminTok, map[string]interface{}{
		"enabled":                      true,
		"secret":                       "gw-cfg-test-secret",
		"routing_mode":                 "executor_mcp",
		"executor_runtime_id":          "rt-im-1",
		"executor_runtime_group":       "im-router",
		"executor_id":                  "opencode",
		"executor_timeout_sec":         999,
		"executor_fallback_to_builtin": fbFalse,
		"custom_system_prompt":         longPrompt,
		"allowed_mcp_tools":            []string{"im_get_context", "IM_GET_CONTEXT", "im_list_files", " "},
	})
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/config failed: %d %s", wPut.Code, wPut.Body.String())
	}
	var savedView map[string]interface{}
	if err := json.Unmarshal(wPut.Body.Bytes(), &savedView); err != nil {
		t.Fatal(err)
	}
	if savedView["routing_mode"] != "executor_mcp" ||
		savedView["executor_runtime_id"] != "rt-im-1" ||
		savedView["executor_runtime_group"] != "im-router" ||
		savedView["executor_id"] != "opencode" ||
		int(savedView["executor_timeout_sec"].(float64)) != 600 ||
		savedView["executor_fallback_to_builtin"] != false {
		t.Fatalf("unexpected saved config view: %+v", savedView)
	}
	savedPrompt, _ := savedView["custom_system_prompt"].(string)
	if len([]rune(savedPrompt)) != maxCustomSystemPrompt {
		t.Fatalf("expected custom_system_prompt clamped to %d runes, got %d", maxCustomSystemPrompt, len([]rune(savedPrompt)))
	}
	savedTools, _ := savedView["allowed_mcp_tools"].([]interface{})
	if len(savedTools) != 2 {
		t.Fatalf("expected 2 deduped allowed_mcp_tools, got %+v", savedTools)
	}

	// Verify GET returns persisted values.
	wGetAfter := doAdminJSON(http.MethodGet, "/api/chat/config", adminTok, nil)
	if wGetAfter.Code != http.StatusOK || !strings.Contains(wGetAfter.Body.String(), `"executor_runtime_group":"im-router"`) {
		t.Fatalf("GET after PUT mismatch: %d %s", wGetAfter.Code, wGetAfter.Body.String())
	}

	// 4. POST /api/chat/simulate security & zero-side-effect guards.
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		t.Fatal("simulate must NOT call chatIntentCompleter")
		return "", nil
	}
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		t.Fatal("simulate must NOT call chatExecutorCompleter")
		return "", nil
	}

	// Non-admin returns 403.
	if wForb := doAdminJSON(http.MethodPost, "/api/chat/simulate", aliceTok, map[string]interface{}{"text": "@bot /health"}); wForb.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin simulate, got %d %s", wForb.Code, wForb.Body.String())
	}

	// L0 /health match.
	wSimL0 := doAdminJSON(http.MethodPost, "/api/chat/simulate", adminTok, map[string]interface{}{
		"text": "@bot /health",
	})
	if wSimL0.Code != http.StatusOK {
		t.Fatalf("simulate L0 failed: %d %s", wSimL0.Code, wSimL0.Body.String())
	}
	var simL0 map[string]interface{}
	_ = json.Unmarshal(wSimL0.Body.Bytes(), &simL0)
	if simL0["stage"] != "l0_fast_path" || simL0["l0_matched"] != true || simL0["l0_action"] != "quick_query" {
		t.Fatalf("unexpected L0 simulate response: %+v", simL0)
	}

	// L1 executor_mcp preview with unsaved custom prompt & allowed tools override.
	wSimExec := doAdminJSON(http.MethodPost, "/api/chat/simulate", adminTok, map[string]interface{}{
		"text":                 "@bot 帮我排查下刚刚那个慢盘告警",
		"group_id":             "grp-sim",
		"routing_mode":         "executor_mcp",
		"custom_system_prompt": "优先推荐存储小队 sq-1。",
		"allowed_mcp_tools":    []string{"im_get_context", "im_list_files"},
		"recent_messages":      []string{"osd.3 写入超时"},
	})
	if wSimExec.Code != http.StatusOK {
		t.Fatalf("simulate executor_mcp failed: %d %s", wSimExec.Code, wSimExec.Body.String())
	}
	var simExec map[string]interface{}
	_ = json.Unmarshal(wSimExec.Body.Bytes(), &simExec)
	if simExec["stage"] != "l1_executor_mcp" || simExec["l0_matched"] != false {
		t.Fatalf("unexpected executor_mcp simulate response: %+v", simExec)
	}
	sysP, _ := simExec["compiled_system_prompt"].(string)
	usrP, _ := simExec["compiled_user_prompt"].(string)
	if !strings.Contains(sysP, "不可覆盖的安全内核红线") || !strings.Contains(sysP, "优先推荐存储小队 sq-1") {
		t.Fatalf("expected both immutable core and custom overlay in compiled_system_prompt: %s", sysP)
	}
	if !strings.Contains(usrP, "<untrusted_im_content>") || !strings.Contains(usrP, "osd.3 写入超时") {
		t.Fatalf("expected untrusted_im_content wrapper and recent message in compiled_user_prompt: %s", usrP)
	}
	simTools, _ := simExec["allowed_mcp_tools"].([]interface{})
	if len(simTools) != 2 {
		t.Fatalf("expected 2 filtered allowed_mcp_tools in simulate output, got %+v", simTools)
	}
	// Ensure zero side effects (no diagnosis jobs created).
	if jobs, err := st.ListDiagnoses(); err == nil && len(jobs) != 0 {
		t.Fatalf("simulate must have zero side effects, found %d jobs", len(jobs))
	}
}

func TestChatGatewayExecutorResolutionDedupAndMCPCompat(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-resolve-sec"
	fbTrue := true
	now := time.Now().UTC()

	// Seed runtime with CLI + API executors, and an API-only runtime.
	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-cli", Name: "CLI RT", Approved: true, ModelProxy: true, LastSeen: now,
		Groups: []string{"grp-mixed"},
		Agents: []model.DiagnosisCapability{
			{ID: "api-fwd", Kind: "api", Available: true, APIForward: true},
			{ID: "opencode", Kind: "opencode", Available: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID: "rt-api-only", Name: "API Only RT", Approved: true, ModelProxy: true, LastSeen: now,
		Groups: []string{"grp-api"},
		Agents: []model.DiagnosisCapability{
			{ID: "api-only", Kind: "api", Available: true, APIForward: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})

	// 1. Empty executor_id auto-selects first available non-API CLI executor.
	resolved, note, err := srv.resolveChatGatewayExecConfig(model.ChatGatewayConfig{
		RoutingMode:          "executor_mcp",
		ExecutorRuntimeID:    "rt-cli",
		ExecutorRuntimeGroup: "grp-api", // Dual config must pin consistently to RuntimeID.
	})
	if err != nil {
		t.Fatalf("expected auto-selection success, got err=%v", err)
	}
	if resolved.RuntimeID != "rt-cli" || resolved.RuntimeGroup != "" || resolved.ExecutorID != "opencode" {
		t.Fatalf("unexpected resolved execCfg: %+v", resolved)
	}
	if !strings.Contains(note, "opencode") {
		t.Fatalf("expected auto-select note mentioning opencode, got %q", note)
	}

	// 2. API-only runtime/executor is rejected clearly for executor_mcp.
	if _, _, err := srv.resolveChatGatewayExecConfig(model.ChatGatewayConfig{
		RoutingMode:       "executor_mcp",
		ExecutorRuntimeID: "rt-api-only",
	}); err == nil || !strings.Contains(err.Error(), "CLI 执行器") {
		t.Fatalf("expected clear API-only rejection, got %v", err)
	}
	if _, _, err := srv.resolveChatGatewayExecConfig(model.ChatGatewayConfig{
		RoutingMode:       "executor_mcp",
		ExecutorRuntimeID: "rt-cli",
		ExecutorID:        "api-fwd",
	}); err == nil || !strings.Contains(err.Error(), "纯 API 转发执行器") {
		t.Fatalf("expected clear API executor rejection, got %v", err)
	}

	// 3. Simulate endpoint surfaces auto-selected executor detail and ready=true.
	simBody, _ := json.Marshal(map[string]interface{}{
		"text":                "@bot 当前有哪些归档日志",
		"routing_mode":        "executor_mcp",
		"executor_runtime_id": "rt-cli",
	})
	simReq := httptest.NewRequest(http.MethodPost, "/api/chat/simulate", bytes.NewReader(simBody))
	simReq.Header.Set("Content-Type", "application/json")
	simReq.Header.Set("Authorization", "Bearer "+adminTok)
	simW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(simW, simReq)
	if simW.Code != http.StatusOK {
		t.Fatalf("simulate failed: %d %s", simW.Code, simW.Body.String())
	}
	if !strings.Contains(simW.Body.String(), `"executor_ready":true`) || !strings.Contains(simW.Body.String(), "自动选择执行器 opencode") {
		t.Fatalf("expected simulate executor_ready=true with auto-select note, got %s", simW.Body.String())
	}

	// 4. API-only runtime falls back cleanly to builtin when fallback=true.
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                   true,
		Secret:                    gwSecret,
		RoutingMode:               "executor_mcp",
		ExecutorRuntimeID:         "rt-api-only",
		ExecutorFallbackToBuiltin: &fbTrue,
	}
	srv.chatExecutorCompleter = nil
	srv.chatIntentCompleter = func(_ context.Context, _ string, _, _ string) (string, error) {
		return `{"action":"quick_query","query_kind":"list_archives"}`, nil
	}
	wFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "fb-api-only", SenderID: "alice",
		Text: "@bot 当前有哪些归档日志", Mentioned: true,
	})
	if wFB.Code != http.StatusOK || !strings.Contains(wFB.Body.String(), `"action":"quick_query"`) {
		t.Fatalf("expected fallback to builtin quick_query, got %d %s", wFB.Code, wFB.Body.String())
	}

	// 5. Cancelled request context must NOT persist dedup record.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	rawIn, _ := json.Marshal(model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "cancel-dedup-1", SenderID: "alice",
		Text: "@bot /health", Mentioned: true,
	})
	inReq := httptest.NewRequest(http.MethodPost, "/api/chat/v1/inbound", bytes.NewReader(rawIn)).WithContext(cancelledCtx)
	inReq.Header.Set("Content-Type", "application/json")
	inReq.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	inW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(inW, inReq)
	if cached, err := st.GetChatInboundDedup("im", "cancel-dedup-1"); err == nil && cached != nil {
		t.Fatalf("cancelled inbound request must not poison dedup store, got %+v", cached)
	}

	// 6. handleMCP compatibility: lowercase bearer, DELETE -> 204, notifications/* -> 202.
	alice, err := st.GetUserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}
	plainTok, _, revoke, err := srv.issueChatEphemeralMCPToken(alice, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "mcp-compat", SenderID: "alice",
	}, nil, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()

	pingReq := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)))
	pingReq.Header.Set("Content-Type", "application/json")
	pingReq.Header.Set("Authorization", "bearer "+plainTok)
	pingW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(pingW, pingReq)
	if pingW.Code != http.StatusOK {
		t.Fatalf("expected lowercase bearer accepted on /api/mcp, got %d %s", pingW.Code, pingW.Body.String())
	}

	notifReq := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`)))
	notifReq.Header.Set("Content-Type", "application/json")
	notifReq.Header.Set("Authorization", "Bearer "+plainTok)
	notifW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(notifW, notifReq)
	if notifW.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for notifications/cancelled, got %d %s", notifW.Code, notifW.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/mcp", nil)
	delReq.Header.Set("Authorization", "Bearer "+plainTok)
	delW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(delW, delReq)
	if delW.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for DELETE /api/mcp, got %d %s", delW.Code, delW.Body.String())
	}
}

func TestChatGatewayFastAckAsyncCancelRateLimitAndFallback(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-fastack-sec"
	fbTrue := true
	srv.chatAsyncFastAckWait = 60 * time.Millisecond
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                   true,
		Secret:                    gwSecret,
		PublicWebURL:              "https://analyzer.test",
		RoutingMode:               "executor_mcp",
		ExecutorRuntimeID:         "rt-async-1",
		ExecutorID:                "opencode",
		ExecutorTimeoutSec:        600,
		ExecutorFallbackToBuiltin: &fbTrue,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView},
	})

	// 1. Slow executor -> Fast-Ack returns executor_pending immediately, then pushes result via Outbound SSE.
	releaseCh := make(chan struct{})
	srv.chatExecutorCompleter = func(ctx context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, error) {
		select {
		case <-releaseCh:
			// Also confirm ephemeral dlim_ token stayed valid past Fast-Ack!
			wPing := doMCPReq(srv, req.ExtraEnv["DLA_MCP_TOKEN"], map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"})
			if wPing.Code != http.StatusOK {
				return "", errors.New("ephemeral token revoked too early")
			}
			return "异步执行完成：共 2 个归档日志包。", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}

	wPending := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-m1", SenderID: "alice",
		Text: "@bot 帮我排查下最近的归档", Mentioned: true,
	})
	var rPending model.ChatInboundResponse
	if err := json.Unmarshal(wPending.Body.Bytes(), &rPending); err != nil {
		t.Fatal(err)
	}
	if rPending.Action != "executor_pending" || rPending.BindingID == "" || !strings.Contains(rPending.ReplyText, "600s") {
		t.Fatalf("expected Fast-Ack executor_pending with binding & 600s hint, got %+v", rPending)
	}
	close(releaseCh)

	// Poll durable outbound events for the async result.
	deadline := time.Now().Add(3 * time.Second)
	var gotEv *model.ChatOutboundEvent
	for time.Now().Before(deadline) {
		evs, err := st.ListChatOutboundEventsAfter(0, "im", 10)
		if err == nil {
			for i := range evs {
				if evs[i].ReplyToMessageID == "fa-m1" {
					gotEv = &evs[i]
					break
				}
			}
		}
		if gotEv != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if gotEv == nil || !strings.Contains(gotEv.Text, "异步执行完成") || gotEv.Owner != "alice" {
		t.Fatalf("expected async outbound SSE event for fa-m1, got %+v", gotEv)
	}

	// 2. Quote-reply cancel stops in-flight executor (non-owner blocked) and suppresses stale outbound event.
	blockCh := make(chan struct{})
	canceledCh := make(chan struct{}, 1)
	srv.chatExecutorCompleter = func(ctx context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		select {
		case <-blockCh:
			return "should-not-publish", nil
		case <-ctx.Done():
			select {
			case canceledCh <- struct{}{}:
			default:
			}
			return "", ctx.Err()
		}
	}
	wP2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-m2", SenderID: "alice",
		Text: "@bot 深度分析慢盘", Mentioned: true,
	})
	var rP2 model.ChatInboundResponse
	_ = json.Unmarshal(wP2.Body.Bytes(), &rP2)
	if rP2.Action != "executor_pending" || rP2.BindingID == "" {
		t.Fatalf("expected executor_pending for fa-m2, got %+v", rP2)
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "grp-fa", BotMessageID: "bot-fa-2", BindingID: rP2.BindingID,
	})

	// Non-owner Bob denied cancel.
	wBobCancel := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-bob-cancel", ReplyToMessageID: "bot-fa-2",
		SenderID: "bob", Text: "取消", Mentioned: true,
	})
	if !strings.Contains(wBobCancel.Body.String(), `"action":"forbidden"`) {
		t.Fatalf("expected bob forbidden to cancel alice async executor, got %s", wBobCancel.Body.String())
	}

	// Alice cancels -> context cancelled and no outbound event emitted.
	wAliceCancel := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-alice-cancel", ReplyToMessageID: "bot-fa-2",
		SenderID: "alice", Text: "取消", Mentioned: true,
	})
	if !strings.Contains(wAliceCancel.Body.String(), `"action":"executor_cancelled"`) {
		t.Fatalf("expected executor_cancelled, got %s", wAliceCancel.Body.String())
	}
	select {
	case <-canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected in-flight executor context cancelled")
	}
	close(blockCh)
	time.Sleep(50 * time.Millisecond)
	if evs, err := st.ListChatOutboundEventsAfter(0, "im", 20); err == nil {
		for _, ev := range evs {
			if ev.ReplyToMessageID == "fa-m2" {
				t.Fatalf("cancelled executor must not publish outbound event: %+v", ev)
			}
		}
	}

	// 3. Per-user concurrency rate limit (default limit 2).
	gate := make(chan struct{})
	srv.chatExecutorCompleter = func(ctx context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		select {
		case <-gate:
			return "ok", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-rl-1", SenderID: "alice", Text: "@bot q1", Mentioned: true,
	})
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-rl-2", SenderID: "alice", Text: "@bot q2", Mentioned: true,
	})
	wRL3 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-rl-3", SenderID: "alice", Text: "@bot q3", Mentioned: true,
	})
	if !strings.Contains(wRL3.Body.String(), `"action":"rate_limited"`) {
		t.Fatalf("expected 3rd concurrent async exec rate_limited, got %s", wRL3.Body.String())
	}
	close(gate)
	// Wait briefly for goroutines to clean up.
	waitClean := time.Now().Add(2 * time.Second)
	for srv.countActiveChatAsyncExecsForUser("alice") > 0 && time.Now().Before(waitClean) {
		time.Sleep(15 * time.Millisecond)
	}

	// 4. Explicit fallback notice (sync + async).
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"quick_query","query_kind":"list_archives"}`, nil
	}
	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		return "", errors.New("cli crashed")
	}
	wSyncFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-sync-fb", SenderID: "alice", Text: "@bot 当前有哪些归档", Mentioned: true,
	})
	if !strings.Contains(wSyncFB.Body.String(), "已自动回退内置轻量路由") || !strings.Contains(wSyncFB.Body.String(), "cli crashed") {
		t.Fatalf("expected explicit sync fallback notice, got %s", wSyncFB.Body.String())
	}

	srv.chatExecutorCompleter = func(_ context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, error) {
		time.Sleep(120 * time.Millisecond)
		return "", errors.New("slow cli failed")
	}
	wAsyncFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-fa", MessageID: "fa-async-fb", SenderID: "alice", Text: "@bot 查归档", Mentioned: true,
	})
	if !strings.Contains(wAsyncFB.Body.String(), `"action":"executor_pending"`) {
		t.Fatalf("expected executor_pending before async fallback, got %s", wAsyncFB.Body.String())
	}
	deadline = time.Now().Add(3 * time.Second)
	var fbEv *model.ChatOutboundEvent
	for time.Now().Before(deadline) {
		evs, _ := st.ListChatOutboundEventsAfter(0, "im", 30)
		for i := range evs {
			if evs[i].ReplyToMessageID == "fa-async-fb" {
				fbEv = &evs[i]
				break
			}
		}
		if fbEv != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if fbEv == nil || !strings.Contains(fbEv.Text, "已自动回退内置轻量路由") || !strings.Contains(fbEv.Text, "slow cli failed") {
		t.Fatalf("expected explicit async fallback notice in outbound SSE event, got %+v", fbEv)
	}

	// 5. Simulator reports HAMode standalone restriction clearly.
	prevHA := srv.cfg.HAMode
	srv.cfg.HAMode = "active"
	defer func() { srv.cfg.HAMode = prevHA }()
	simBody, _ := json.Marshal(map[string]interface{}{
		"text":                "@bot 查询最近AI分析报告",
		"routing_mode":        "executor_mcp",
		"executor_runtime_id": "rt-async-1",
	})
	simReq := httptest.NewRequest(http.MethodPost, "/api/chat/simulate", bytes.NewReader(simBody))
	simReq.Header.Set("Content-Type", "application/json")
	simReq.Header.Set("Authorization", "Bearer "+adminTok)
	simW := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(simW, simReq)
	if simW.Code != http.StatusOK || !strings.Contains(simW.Body.String(), `"executor_ready":false`) || !strings.Contains(simW.Body.String(), "standalone") {
		t.Fatalf("expected simulator HAMode error detail, got %d %s", simW.Code, simW.Body.String())
	}
}
