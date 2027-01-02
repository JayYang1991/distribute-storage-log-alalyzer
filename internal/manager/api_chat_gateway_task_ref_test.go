package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

func TestChatGatewayTaskNumberResolutionSearchAndSlashCommands(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-task-num-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled: true,
		Secret:  gwSecret,
	}

	bob := &model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	}
	_ = st.SaveUser(bob)

	now := time.Now().UTC()
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-alpha-1111", Owner: "bob", Kind: "solo", Symptom: "Alpha OSD hang",
		Issues:    []model.DiagnosisIssue{{ID: "iss-a", Status: "in_progress"}},
		CreatedAt: now.Add(-3 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-beta-2222", Owner: "bob", Kind: "solo", Symptom: "Beta MON quorum lost",
		Issues:    []model.DiagnosisIssue{{ID: "iss-b", Status: "in_progress"}},
		CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute),
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-gamma-3333", Owner: "bob", Kind: "solo", Symptom: "Gamma disk slow",
		Issues:    []model.DiagnosisIssue{{ID: "iss-c", Status: "done"}},
		CreatedAt: now.Add(-1 * time.Minute), UpdatedAt: now.Add(-3 * time.Minute),
	})

	reqA := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-task-a", MessageID: "m-s1", SenderID: "bob", Mentioned: true}
	imSessA := &chatEphemeralMCPSession{InboundReq: reqA, User: bob}

	// 1. MCP search_tasks inside IM session annotates display_index and persists LastListedTasks.
	rawRes, err := srv.executeMCPTool(withChatMCPSession(context.Background(), imSessA), bob, "search_tasks", map[string]interface{}{"limit": 10})
	if err != nil {
		t.Fatalf("search_tasks failed: %v", err)
	}
	items := rawRes.(map[string]interface{})["items"].([]map[string]interface{})
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	// CreateDiagnosis stamps UpdatedAt=now on insert, so the most recently inserted job (gamma) is index 1.
	if items[0]["id"] != "task-gamma-3333" || items[0]["display_index"] != 1 ||
		items[1]["id"] != "task-beta-2222" || items[1]["display_index"] != 2 ||
		items[2]["id"] != "task-alpha-1111" || items[2]["display_index"] != 3 {
		t.Fatalf("unexpected search_tasks ordering/indices: %+v", items)
	}

	// 2. /status 2 targets task-beta-2222; /cancel 9 returns not_found instead of cancelling latest.
	stResp := srv.handleNewChatRequest(context.Background(), bob, reqA, "/status 2")
	if stResp.Action != "task_status" || stResp.JobID != "task-beta-2222" {
		t.Fatalf("expected /status 2 -> task-beta-2222, got %+v", stResp)
	}
	badCancel := srv.handleNewChatRequest(context.Background(), bob, reqA, "/cancel 9")
	if badCancel.Action != "not_found" {
		t.Fatalf("expected /cancel 9 -> not_found, got %+v", badCancel)
	}
	badReport := srv.handleNewChatRequest(context.Background(), bob, reqA, "/report 9")
	if badReport.Action != "not_found" {
		t.Fatalf("expected /report 9 -> not_found (never silently fall back to latest), got %+v", badReport)
	}

	// 3. /cancel 2 cancels task-beta-2222 and leaves task-alpha-1111 running.
	cancelResp := srv.handleNewChatRequest(context.Background(), bob, reqA, "/cancel 2")
	if cancelResp.Action != "task_cancelled" || cancelResp.JobID != "task-beta-2222" {
		t.Fatalf("expected /cancel 2 -> task_cancelled on task-beta-2222, got %+v", cancelResp)
	}
	jobAlpha, _ := st.GetDiagnosis("task-alpha-1111")
	jobBeta, _ := st.GetDiagnosis("task-beta-2222")
	if jobAlpha.Issues[0].Status != "in_progress" || jobBeta.Issues[0].Status != "cancelled" {
		t.Fatalf("unexpected statuses alpha=%s beta=%s", jobAlpha.Issues[0].Status, jobBeta.Issues[0].Status)
	}

	// 4. Cross-group isolation: grp-task-b does not inherit grp-task-a's numbered list.
	reqB := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-task-b", MessageID: "m-b1", SenderID: "bob", Mentioned: true}
	isoResp := srv.handleNewChatRequest(context.Background(), bob, reqB, "/status 2")
	if isoResp.Action != "not_found" {
		t.Fatalf("expected grp-task-b /status 2 -> not_found, got %+v", isoResp)
	}

	// 5. /tasks shortcut lists tasks and persists LastListedTasks; /new clears it.
	listResp := srv.handleNewChatRequest(context.Background(), bob, reqB, "/tasks")
	if listResp.Action != "list_tasks" || !strings.Contains(listResp.ReplyText, "task-beta-2222") {
		t.Fatalf("expected /tasks list_tasks, got %+v", listResp)
	}
	// Cancelling task-beta-2222 bumped its UpdatedAt to #1, so /tasks now lists beta=#1, gamma=#2, alpha=#3.
	stRespB := srv.handleNewChatRequest(context.Background(), bob, reqB, "/status 2")
	if stRespB.JobID != "task-gamma-3333" {
		t.Fatalf("expected grp-task-b /status 2 -> task-gamma-3333 after /tasks, got %+v", stRespB)
	}
	_ = srv.handleChatSessionReset(bob, reqB)
	afterReset, _ := st.GetChatSession("wecom", "grp-task-b", "")
	if afterReset == nil || len(afterReset.LastListedTasks) != 0 {
		t.Fatalf("expected /new to clear LastListedTasks, got %+v", afterReset)
	}
}

func TestChatGatewayMultiTaskQuotedReplyDoesNotHijackFirstTask(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	bob := &model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	}
	_ = st.SaveUser(bob)
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-first-1111", Owner: "bob", Kind: "solo", Symptom: "First task",
		Issues: []model.DiagnosisIssue{{ID: "i1", Status: "in_progress"}},
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-second-2222", Owner: "bob", Kind: "solo", Symptom: "Second task",
		Issues: []model.DiagnosisIssue{{ID: "i2", Status: "in_progress"}},
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-third-3333", Owner: "bob", Kind: "solo", Symptom: "Third task",
		Issues: []model.DiagnosisIssue{{ID: "i3", Status: "done"}},
	})

	quotedList := "📋 最近任务：\n1. task-first-1111 [in_progress] First task\n2. task-second-2222 [in_progress] Second task\n3. task-third-3333 [done] Third task"

	// Quoting a multi-task list without a number must NOT auto-bind to task-first-1111.
	noNumReq := model.ChatInboundRequest{
		Channel: "wecom", GroupID: "grp-q", MessageID: "mq-0", ReplyToMessageID: "bot-list-1", SenderID: "bob", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{MessageID: "bot-list-1", Text: quotedList},
	}
	if b, _, _ := srv.resolveChatJobBinding(bob, noNumReq, "帮我看看哪个失败了"); b != nil {
		t.Fatalf("expected nil binding for multi-task quote without number, got %+v", b)
	}

	// Quoting a multi-task list with "取消 2" binds strictly to task-second-2222 and cancels it.
	cancel2Req := model.ChatInboundRequest{
		Channel: "wecom", GroupID: "grp-q", MessageID: "mq-1", ReplyToMessageID: "bot-list-1", SenderID: "bob", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{MessageID: "bot-list-1", Text: quotedList},
	}
	b, auto, _ := srv.resolveChatJobBinding(bob, cancel2Req, "取消 2")
	if b == nil || b.JobID != "task-second-2222" {
		t.Fatalf("expected binding to task-second-2222, got %+v", b)
	}
	resp := srv.handleBoundJobReply(context.Background(), bob, cancel2Req, b, "取消 2", auto)
	if resp.Action != "task_cancelled" || resp.JobID != "task-second-2222" {
		t.Fatalf("expected task_cancelled on task-second-2222, got %+v", resp)
	}
	j1, _ := st.GetDiagnosis("task-first-1111")
	j2, _ := st.GetDiagnosis("task-second-2222")
	if j1.Issues[0].Status != "in_progress" || j2.Issues[0].Status != "cancelled" {
		t.Fatalf("expected task-first untouched and task-second cancelled, got j1=%s j2=%s", j1.Issues[0].Status, j2.Issues[0].Status)
	}
}

func TestChatGatewayClarifyListSupportsNumberedActionsAndRetainsDraft(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	bob := &model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	}
	_ = st.SaveUser(bob)
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-rep-1111", Owner: "bob", Kind: "solo", Symptom: "Report one",
		Issues: []model.DiagnosisIssue{{ID: "r1", Status: "done", Result: &model.DiagnosisFinding{Summary: "ok-1"}}},
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "task-rep-2222", Owner: "bob", Kind: "solo", Symptom: "Report two",
		Issues: []model.DiagnosisIssue{{ID: "r2", Status: "in_progress"}},
	})

	draft := &model.ChatPendingDraft{
		ID:      "cdraft-rep-list",
		Channel: "wecom",
		GroupID: "grp-cl",
		Owner:   "bob",
		Kind:    "clarify",
		Title:   "切换查看分析报告",
		Options: []model.ChatClarifyOption{
			{Index: 1, Label: "[AI诊断] Report one (task-rep-1111)", Kind: "task_result", Value: "task-rep-1111"},
			{Index: 2, Label: "[AI诊断] Report two (task-rep-2222)", Kind: "task_result", Value: "task-rep-2222"},
		},
	}
	_ = st.SaveChatDraft(draft)
	binding := &model.ChatBindingRecord{
		ID: "cbind-rep-list", Channel: "wecom", GroupID: "grp-cl", DraftID: draft.ID, Owner: "bob",
	}
	_ = st.SaveChatBinding(binding)

	req := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-cl", MessageID: "mcl-1", SenderID: "bob", Mentioned: true}
	resp := srv.handleBoundChatReplyWithMatch(context.Background(), bob, req, binding, "取消 2", false)
	if resp.Action != "task_cancelled" || resp.JobID != "task-rep-2222" {
		t.Fatalf("expected clarify reply '取消 2' to cancel task-rep-2222, got %+v", resp)
	}
	// Draft must remain reusable for subsequent operations on option 1.
	if gotDraft, _ := st.GetChatDraft(draft.ID); gotDraft == nil {
		t.Fatal("expected report switcher clarify draft to remain reusable")
	}
	resp2 := srv.handleBoundChatReplyWithMatch(context.Background(), bob, req, binding, "1 状态", false)
	if resp2.Action != "task_status" || resp2.JobID != "task-rep-1111" {
		t.Fatalf("expected second clarify reply '1 状态' to inspect task-rep-1111, got %+v", resp2)
	}
}

func TestChatGatewayLLMSystemPromptIncludesRecentTaskList(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-tasklist-prompt-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:             true,
		Secret:              gwSecret,
		RoutingMode:         "llm_gateway_mcp",
		GatewayToolProtocol: "native_tools",
		GatewayMaxSteps:     2,
	}
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	srv.recordChatSessionTaskList("wecom", "grp-llm-tl", "", []model.ChatTaskListEntry{
		{Index: 1, JobID: "task-one-1111", Title: "Cluster A hang", Status: "done"},
		{Index: 2, JobID: "task-two-2222", Title: "Cluster B slow", Status: "in_progress"},
	})

	var mu sync.Mutex
	var sysContent string
	srv.chatGatewayToolCompleter = func(_ context.Context, _ string, _ ai.ModelSelector, msgs []ai.ChatMessage, _ []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error) {
		mu.Lock()
		if len(msgs) > 0 {
			sysContent = msgs[0].Content
		}
		mu.Unlock()
		return &ai.ChatToolTurnResponse{Content: "ok"}, model.AIConfig{}, nil
	}

	reqBody, _ := json.Marshal(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-llm-tl", "message_id": "m-tl-1", "sender_id": "bob",
		"text": "@bot 把第2个任务取消", "mentioned": true,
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
	got := sysContent
	mu.Unlock()
	if !strings.Contains(got, "2. task-two-2222 [in_progress] Cluster B slow") {
		t.Fatalf("expected recent_task_list mapping in system prompt, got: %s", got)
	}
}
