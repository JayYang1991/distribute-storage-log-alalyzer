package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

func TestChatGatewayStrictL0BoundaryInLLMDrivenMode(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-strict-l0-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "native_tools",
		GatewayMaxSteps:     2,
	}

	bob := &model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	}
	_ = st.SaveUser(bob)

	var llmCalls atomic.Int32
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, _ []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		llmCalls.Add(1)
		return &ai.ChatToolTurnResponse{Content: "llm_routed_ok"}, model.AIConfig{}, nil
	}

	sendInbound := func(payload map[string]interface{}) model.ChatInboundResponse {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/inbound", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Chat-Gateway-Secret", gwSecret)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("unexpected HTTP %d: %s", w.Code, w.Body.String())
		}
		var resp model.ChatInboundResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode failed: %v (%s)", err, w.Body.String())
		}
		return resp
	}

	// 1. Natural language with "上传", bare Chinese phrases, and unbound report requests MUST hit LLM.
	shouldHitLLM := []string{
		"@bot 为什么昨天上传失败了？",
		"@bot 怎么上传大文件？",
		"@bot 我之前上传过哪些包？",
		"@bot 系统状态",
		"@bot 任务列表",
		"@bot 告警列表",
		"@bot 怎么重新生成报告？",
		"@bot 给第2个任务生成docx报告",
	}
	for i, text := range shouldHitLLM {
		before := llmCalls.Load()
		resp := sendInbound(map[string]interface{}{
			"channel": "wecom", "group_id": "grp-l0", "message_id": "m-llm-" + string(rune('a'+i)),
			"sender_id": "bob", "text": text, "mentioned": true,
		})
		if resp.Action != "llm_gateway_mcp" || llmCalls.Load() != before+1 {
			t.Fatalf("expected %q to route to llm_gateway_mcp, got action=%s llmCalls=%d reply=%s", text, resp.Action, llmCalls.Load()-before, resp.ReplyText)
		}
	}

	// 2. Explicit "/" slash commands MUST stay on L0 with zero LLM calls.
	beforeSlash := llmCalls.Load()
	for i, cmd := range []string{"@bot /help", "@bot /new", "@bot /health"} {
		resp := sendInbound(map[string]interface{}{
			"channel": "wecom", "group_id": "grp-l0", "message_id": "m-slash-" + string(rune('a'+i)),
			"sender_id": "bob", "text": cmd, "mentioned": true,
		})
		if resp.Action == "llm_gateway_mcp" {
			t.Fatalf("expected slash command %q to stay on L0, got %+v", cmd, resp)
		}
	}
	if llmCalls.Load() != beforeSlash {
		t.Fatalf("slash commands must not invoke LLM, calls delta=%d", llmCalls.Load()-beforeSlash)
	}

	// 3. Pure attachment with empty text or exact "上传" MUST hit L0 direct upload with zero LLM calls.
	beforeUp := llmCalls.Load()
	upResp := sendInbound(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-l0", "message_id": "m-up-direct",
		"sender_id": "bob", "text": "@bot", "mentioned": true,
		"file_refs": []map[string]interface{}{
			{"ref_id": "f-direct-1", "name": "node1.tar.gz", "kind": "archive", "size": 1024},
		},
	})
	if upResp.Action != "upload_pending" || len(upResp.BridgeActions) == 0 || llmCalls.Load() != beforeUp {
		t.Fatalf("expected pure attachment direct upload on L0, got %+v (llmDelta=%d)", upResp, llmCalls.Load()-beforeUp)
	}

	// 4. Unquoted @bot question with a blocked task in the same group MUST NOT be hijacked by Tier 4b;
	//    exact quote of the blocked task card with "1" MUST still resume on L0.
	blkJob := makeInteractSquadJob("task-l0-blk", "bob", "wecom", "grp-l0-blk", "", "blocked")
	blkJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "q1", Prompt: "选节点", Options: []string{"n1", "n2"}}},
	}
	_ = st.CreateDiagnosis(blkJob)
	_ = st.SaveChatBinding(&model.ChatBindingRecord{
		ID: "cbind-l0-blk", Channel: "wecom", GroupID: "grp-l0-blk", BotMessageID: "bot-blk-msg-1", JobID: blkJob.ID, Owner: "bob",
	})

	beforeBlk := llmCalls.Load()
	qResp := sendInbound(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-l0-blk", "message_id": "m-blk-q",
		"sender_id": "bob", "text": "@bot 现在告警多吗？", "mentioned": true,
	})
	if qResp.Action != "llm_gateway_mcp" || llmCalls.Load() != beforeBlk+1 {
		t.Fatalf("expected unquoted question with blocked task to reach LLM (Tier 4b disabled), got %+v", qResp)
	}

	beforeQuote := llmCalls.Load()
	resumeResp := sendInbound(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-l0-blk", "message_id": "m-blk-r",
		"reply_to_message_id": "bot-blk-msg-1", "sender_id": "bob", "text": "1", "mentioned": true,
	})
	if resumeResp.Action != "task_resumed" || resumeResp.JobID != blkJob.ID || llmCalls.Load() != beforeQuote {
		t.Fatalf("expected exact quote on blocked task card to resume on L0, got %+v", resumeResp)
	}

	// 5. Unique pending confirm_action draft + exact "确认" MUST still hit Tier 4a L0 (no confirmation loop).
	draft := &model.ChatPendingDraft{
		ID: "cdraft-l0-confirm", Channel: "wecom", GroupID: "grp-l0-cfm", Owner: "bob",
		Kind: "confirm_action", ToolName: "delete_archive", ToolArgs: map[string]interface{}{"archive_id": "arc-nope"},
		Title: "删除归档 arc-nope", ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
	}
	_ = st.SaveChatDraft(draft)
	beforeCfm := llmCalls.Load()
	cfmResp := sendInbound(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-l0-cfm", "message_id": "m-cfm-1",
		"sender_id": "bob", "text": "@bot 取消", "mentioned": true,
	})
	if cfmResp.Action != "draft_cancelled" || llmCalls.Load() != beforeCfm {
		t.Fatalf("expected Tier 4a exact cancel on unique confirm_action draft, got %+v (llmDelta=%d)", cfmResp, llmCalls.Load()-beforeCfm)
	}

	// 6. Tier 3 unquoted thread sticky job MUST NOT hijack natural-language questions in LLM-driven mode.
	thrJob := &model.DiagnosisJob{
		ID: "task-l0-thr", Owner: "bob", Kind: "solo", Symptom: "Old done thread task",
		ExternalChannel: "wecom", ExternalGroupID: "grp-l0-thr", ExternalThreadID: "thr-1",
		Issues: []model.DiagnosisIssue{{ID: "iss-t", Status: "done"}},
	}
	_ = st.CreateDiagnosis(thrJob)
	_ = st.SaveChatBinding(&model.ChatBindingRecord{
		ID: "cbind-l0-thr", Channel: "wecom", GroupID: "grp-l0-thr", ThreadID: "thr-1", JobID: thrJob.ID, Owner: "bob",
	})
	beforeThr := llmCalls.Load()
	thrResp := sendInbound(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-l0-thr", "thread_id": "thr-1", "message_id": "m-thr-q",
		"sender_id": "bob", "text": "@bot 顺便查下节点状态", "mentioned": true,
	})
	if thrResp.Action != "llm_gateway_mcp" || llmCalls.Load() != beforeThr+1 {
		t.Fatalf("expected unquoted thread question to reach LLM in llm_gateway_mcp mode, got %+v", thrResp)
	}
}

func TestBuiltinFastPathQuestionAndNegationGuardsAndSimulator(t *testing.T) {
	// Question and negation cues must never trigger upload or report shortcuts even in builtin mode.
	for _, q := range []string{"为什么昨天上传失败了？", "怎么上传大文件？", "别上传，先看下状态", "我之前上传过哪些包？"} {
		if isUploadOnlyIntent(q) {
			t.Fatalf("isUploadOnlyIntent(%q) = true, want false", q)
		}
	}
	for _, q := range []string{"怎么重新生成报告？", "能把报告发群里吗？", "为什么报告发送失败?"} {
		if isUnboundHistoricalTaskReportRequest(q) {
			t.Fatalf("isUnboundHistoricalTaskReportRequest(%q) = true, want false", q)
		}
	}
	if !isUploadOnlyIntent("上传") || !isUploadOnlyIntent("帮我上传这个包") {
		t.Fatal("expected legitimate short upload intents to still match in builtin mode")
	}

	// Simulator L0 matcher must stay aligned with LLM-driven strictness.
	if matched, _, _ := matchChatDeterministicL0("@bot 系统状态", false, true); matched {
		t.Fatal("expected bare '系统状态' NOT to match L0 in llmDriven simulator")
	}
	if matched, _, _ := matchChatDeterministicL0("@bot 为什么上传失败？", true, true); matched {
		t.Fatal("expected question with '上传' NOT to match L0 in llmDriven simulator")
	}
	if matched, act, _ := matchChatDeterministicL0("@bot /tasks", false, true); !matched || act != "list_tasks" {
		t.Fatalf("expected '/tasks' to match L0 list_tasks in llmDriven simulator, got matched=%v action=%s", matched, act)
	}
	if matched, act, _ := matchChatDeterministicL0("@bot", true, true); !matched || act != "upload_archive" {
		t.Fatalf("expected empty text with direct attachment to match L0 upload_archive in llmDriven simulator, got matched=%v action=%s", matched, act)
	}
	if matched, act, _ := matchChatDeterministicL0("@bot 系统状态", false, false); !matched || act != "quick_query" {
		t.Fatalf("expected bare '系统状态' to still match L0 in builtin simulator, got matched=%v action=%s", matched, act)
	}

	// Sanity check helper avoids matching unintended longer strings containing exact upload tokens.
	if isExactUploadCommand("请帮我看看为什么上传失败") || !strings.EqualFold("upload", "upload") {
		t.Fatal("isExactUploadCommand matched a non-exact sentence")
	}
}
