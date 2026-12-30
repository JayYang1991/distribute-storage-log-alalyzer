package manager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func doChatReq(srv *Server, method, path, secret string, headers map[string]string, body interface{}) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		req.Header.Set("X-Chat-Gateway-Secret", secret)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(w, req)
	return w
}

func TestChatGatewayAuthAndUserRBAC(t *testing.T) {
	srv, st, _, _, scopedTok := newAgentGatewayTestServer(t)

	// Unconfigured secret -> 503.
	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "anything", nil, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m0", SenderID: "admin", Text: "hi", Mentioned: true,
	})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when disabled, got %d: %s", w.Code, w.Body.String())
	}

	const gwSecret = "test-gw-secret-xyz"
	srv.cfg.ChatGateway.Secret = gwSecret

	// Wrong secret -> 401.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "wrong", nil, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m1", SenderID: "admin", Text: "hi", Mentioned: true,
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong secret, got %d", w.Code)
	}

	// Ordinary dlat_* API token cannot impersonate sender_id -> 401.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "", map[string]string{
		"Authorization": "Bearer " + scopedTok,
	}, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m2", SenderID: "admin", Text: "/health", Mentioned: true,
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when using ordinary API token on chat gateway, got %d", w.Code)
	}

	// Noise ignore: not mentioned and no reply_to_message_id.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m-noise", SenderID: "admin", Text: "just chatting", Mentioned: false,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ignored":true`) {
		t.Fatalf("expected ignored response, got %d: %s", w.Code, w.Body.String())
	}

	// Unknown / guest / disabled users rejected cleanly.
	_ = st.SaveUser(&model.User{Username: "disabled_u", Role: model.RoleUser, Status: "disabled"})
	for _, sender := range []string{"nonexistent", "guest", "disabled_u"} {
		w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
			GroupID: "g1", MessageID: "m-deny-" + sender, SenderID: sender, Text: "/health", Mentioned: true,
		})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"action":"denied"`) {
			t.Fatalf("expected denied for %s, got %d: %s", sender, w.Code, w.Body.String())
		}
	}

	// Valid user mapped by Email.
	_ = st.SaveUser(&model.User{
		Username: "alice", Email: "alice@example.com", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m-alice-health", SenderID: "alice@example.com", Text: "@bot /health", Mentioned: true,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"action":"quick_query"`) {
		t.Fatalf("expected quick_query for alice email, got %d: %s", w.Code, w.Body.String())
	}
	// Idempotent replay on same message_id.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		GroupID: "g1", MessageID: "m-alice-health", SenderID: "alice@example.com", Text: "@bot /health", Mentioned: true,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deduplicated":true`) {
		t.Fatalf("expected deduplicated replay, got %d: %s", w.Code, w.Body.String())
	}
}

func TestChatGatewayNLPRoutingConfirmClarifyAndReplyFlows(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	const gwSecret = "test-gw-secret-nlp"
	zero := 0
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                true,
		Secret:                 gwSecret,
		PublicWebURL:           "https://analyzer.test",
		MaxActiveTasksPerUser:  2,
		MaxActiveTasksPerGroup: &zero,
		RequireConfirmForSquad: true,
		DraftTTLMinutes:        15,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})

	// 1. NLP -> quick_query (search_logs).
	srv.chatIntentCompleter = func(_ context.Context, username, _, _ string) (string, error) {
		if username != "alice" {
			t.Errorf("expected router username alice, got %s", username)
		}
		return `{"action":"quick_query","query_kind":"search_logs","archive_id":"arc-b","query":"timeout"}`, nil
	}
	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-q1", SenderID: "alice", Text: "@bot 查一下 arc-b 里 timeout 报错", Mentioned: true,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "disk write timeout") {
		t.Fatalf("expected search_logs hit in quick_query reply, got %d: %s", w.Code, w.Body.String())
	}

	// 2. NLP -> create_squad_task with RequireConfirmForSquad -> pending draft.
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"create_squad_task","squad_id":"sq-1","archive_id":"arc-b","title":"Quorum lost triage","description":"Investigate quorum lost"}`, nil
	}
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-sq1", SenderID: "alice", Text: "@bot 用存储小队排查 arc-b 丢仲裁", Mentioned: true,
	})
	var confirmResp model.ChatInboundResponse
	if err := json.Unmarshal(w.Body.Bytes(), &confirmResp); err != nil {
		t.Fatal(err)
	}
	if confirmResp.Action != "confirm_squad" || confirmResp.BindingID == "" || confirmResp.DraftID == "" {
		t.Fatalf("expected confirm_squad draft with binding, got %+v", confirmResp)
	}

	// Ack bot message ID for confirm draft.
	ackW := doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-confirm-1", BindingID: confirmResp.BindingID,
	})
	if ackW.Code != http.StatusOK {
		t.Fatalf("ack failed: %d %s", ackW.Code, ackW.Body.String())
	}

	// Bob tries to confirm Alice's draft -> forbidden friendly reply.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-sq1-bob", ReplyToMessageID: "bot-confirm-1", SenderID: "bob", Text: "确认", Mentioned: false,
	})
	if !strings.Contains(w.Body.String(), `"action":"forbidden"`) || !strings.Contains(w.Body.String(), "@alice") {
		t.Fatalf("expected bob forbidden on alice draft, got %s", w.Body.String())
	}

	// Alice confirms -> squad job created owned by alice.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-sq1-alice-ok", ReplyToMessageID: "bot-confirm-1", SenderID: "alice", Text: "确认", Mentioned: false,
	})
	var createdResp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &createdResp)
	if createdResp.Action != "task_created" || createdResp.JobID == "" {
		t.Fatalf("expected task_created, got %+v", createdResp)
	}
	job, err := st.GetDiagnosis(createdResp.JobID)
	if err != nil || job == nil || job.Owner != "alice" || job.ExternalChannel != "im" || job.ExternalGroupID != "g1" {
		t.Fatalf("unexpected job metadata: %+v err=%v", job, err)
	}
	ackW = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-job-1", BindingID: createdResp.BindingID,
	})
	if ackW.Code != http.StatusOK {
		t.Fatalf("job ack failed: %d", ackW.Code)
	}

	// 3. Move job to blocked -> verify outbound event + owner-only answer resume.
	_ = st.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		j.Issues[0].Result = &model.DiagnosisFinding{
			Summary: "Need target time range",
			BlockingQuestions: []model.DiagnosisBlockingQuestion{
				{ID: "q1", Prompt: "Which node failed first?"},
			},
		}
		return nil
	})
	updated, _ := st.GetDiagnosis(job.ID)
	srv.publishChatJobEvent(updated, "blocked", nil)

	// Bob tries to answer -> forbidden.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "bob-ans", ReplyToMessageID: "bot-job-1", SenderID: "bob", Text: "node-2", Mentioned: false,
	})
	if !strings.Contains(w.Body.String(), `"action":"forbidden"`) {
		t.Fatalf("expected bob forbidden answering alice blocked task, got %s", w.Body.String())
	}

	// Alice replies -> resumed!
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "alice-ans", ReplyToMessageID: "bot-job-1", SenderID: "alice", Text: "node-2", Mentioned: false,
	})
	if !strings.Contains(w.Body.String(), `"action":"task_resumed"`) {
		t.Fatalf("expected task_resumed for alice reply, got %s", w.Body.String())
	}

	// 4. Verify SSE outbound stream & after_seq cursor replay.
	srv.publishChatJobEvent(updated, "done", nil)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/chat/v1/outbound/stream?after_seq=0&channel=im", nil).WithContext(ctx)
	req.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	sseRec := httptest.NewRecorder()
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		srv.buildMux().ServeHTTP(sseRec, req)
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-doneCh
	rawSSE := sseRec.Body.String()
	if !strings.Contains(rawSSE, "Which node failed first?") || !strings.Contains(rawSSE, `"status":"done"`) {
		t.Fatalf("expected blocked and done events in SSE stream, got:\n%s", rawSSE)
	}
	var seqs []string
	sc := bufio.NewScanner(strings.NewReader(rawSSE))
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "id: ") {
			seqs = append(seqs, strings.TrimPrefix(sc.Text(), "id: "))
		}
	}
	if len(seqs) < 2 {
		t.Fatalf("expected >=2 SSE events, got %v", seqs)
	}

	// Replay after first event -> only second event.
	ctx2, cancel2 := context.WithCancel(context.Background())
	req2 := httptest.NewRequest(http.MethodGet, "/api/chat/v1/outbound/stream?channel=im", nil).WithContext(ctx2)
	req2.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	req2.Header.Set("Last-Event-ID", seqs[0])
	sseRec2 := httptest.NewRecorder()
	doneCh2 := make(chan struct{})
	go func() {
		defer close(doneCh2)
		srv.buildMux().ServeHTTP(sseRec2, req2)
	}()
	time.Sleep(100 * time.Millisecond)
	cancel2()
	<-doneCh2
	if strings.Contains(sseRec2.Body.String(), "Which node failed first?") || !strings.Contains(sseRec2.Body.String(), `"status":"done"`) {
		t.Fatalf("expected Last-Event-ID replay to omit blocked and include done, got:\n%s", sseRec2.Body.String())
	}

	// 5. Clarify numbered option flow -> creates solo task.
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"clarify","question":"请选择执行专家：","options":[{"label":"Worker","kind":"solo","value":"worker"}]}`, nil
	}
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-clarify-1", SenderID: "alice", Text: "@bot 帮我看一下异常", Mentioned: true,
	})
	var clarResp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &clarResp)
	if clarResp.Action != "clarify" || clarResp.BindingID == "" {
		t.Fatalf("expected clarify response, got %+v", clarResp)
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-clar-1", BindingID: clarResp.BindingID,
	})
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "nlp-clarify-opt1", ReplyToMessageID: "bot-clar-1", SenderID: "alice", Text: "1", Mentioned: false,
	})
	var soloResp model.ChatInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &soloResp)
	if soloResp.Action != "task_created" || soloResp.JobID == "" {
		t.Fatalf("expected solo task created from clarify option 1, got %+v", soloResp)
	}

	// 6. Reply to completed solo job -> follow-up turn.
	_ = st.UpdateDiagnosis(soloResp.JobID, func(j *model.DiagnosisJob) error {
		for i := range j.Issues {
			j.Issues[i].Status = "done"
		}
		return nil
	})
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-solo-1", BindingID: soloResp.BindingID,
	})
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "solo-turn-2", ReplyToMessageID: "bot-solo-1", SenderID: "alice", Text: "再核查一下磁盘 SMART", Mentioned: false,
	})
	if !strings.Contains(w.Body.String(), `"action":"solo_turn_sent"`) {
		t.Fatalf("expected solo_turn_sent, got %s", w.Body.String())
	}

	// 7. MaxActiveTasksPerUser enforcement (alice currently has 2 active: squad + solo turn 2).
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "alice-over-limit", SenderID: "alice", Text: "@bot /solo worker 第三个任务", Mentioned: true,
	})
	if !strings.Contains(w.Body.String(), `"action":"rate_limited"`) {
		t.Fatalf("expected rate_limited on 3rd active task, got %s", w.Body.String())
	}
}

func TestAgentV1UploadAnswerAndComments(t *testing.T) {
	srv, st, adminTok, _, scopedTok := newAgentGatewayTestServer(t)
	srv.cfg.ChatGateway.Secret = "gw-upload-sec"

	// Create a squad task to test /comments and /answer.
	w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks", adminTok, nil, map[string]interface{}{
		"kind": "squad", "squad_id": "sq-1", "archive_id": "arc-b", "title": "Need answer",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create task failed: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	jobID := created.JobID
	if jobID == "" {
		t.Fatalf("expected non-empty job_id, got %s", w.Body.String())
	}

	// POST /comments
	w = doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks/"+jobID+"/comments", adminTok, nil, map[string]string{
		"content": "Check nvme0 SMART logs first.",
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mode":"comment"`) {
		t.Fatalf("expected comment posted, got %d: %s", w.Code, w.Body.String())
	}

	// Set blocked and call POST /answer.
	_ = st.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		return nil
	})
	w = doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks/"+jobID+"/answer", adminTok, nil, map[string]interface{}{
		"guidance": "Use UTC window",
		"answers": []map[string]interface{}{
			{"id": "q1", "prompt": "Node", "values": []string{"node-1"}},
		},
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mode":"answer"`) {
		t.Fatalf("expected answer accepted, got %d: %s", w.Code, w.Body.String())
	}

	// POST /api/agent/v1/archives/upload rejects readonly token (missing archive:upload) with JSON error.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "sample.tar.gz")
	_, _ = fw.Write([]byte("not-a-real-tar"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/agent/v1/archives/upload", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Authorization", "Bearer "+scopedTok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	uw := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(uw, req)
	if uw.Code != http.StatusForbidden || !strings.Contains(uw.Body.String(), `"code":"forbidden"`) {
		t.Fatalf("expected JSON 403 for readonly upload, got %d: %s", uw.Code, uw.Body.String())
	}

	// POST /api/chat/v1/archives/upload rejects missing/bad secret with 401.
	req2 := httptest.NewRequest(http.MethodPost, "/api/chat/v1/archives/upload", bytes.NewReader(buf.Bytes()))
	req2.Header.Set("X-Chat-Gateway-Secret", "wrong")
	req2.Header.Set("Content-Type", mw.FormDataContentType())
	uw2 := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(uw2, req2)
	if uw2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad chat upload secret, got %d", uw2.Code)
	}
	// Admin upload with no worker returns JSON 400 (proves auto-tag bypasses missing_tag and JSON errors work).
	req3 := httptest.NewRequest(http.MethodPost, "/api/chat/v1/archives/upload", bytes.NewReader(buf.Bytes()))
	req3.Header.Set("X-Chat-Gateway-Secret", "gw-upload-sec")
	req3.Header.Set("X-Chat-Sender-ID", "admin")
	req3.Header.Set("Content-Type", mw.FormDataContentType())
	uw3 := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(uw3, req3)
	if uw3.Code != http.StatusBadRequest || !strings.Contains(uw3.Body.String(), `"code":"no_worker_available"`) {
		t.Fatalf("expected JSON 400 no_worker_available after auto-tag, got %d: %s", uw3.Code, uw3.Body.String())
	}
}

func TestChatGatewayConfigAPI(t *testing.T) {
	srv, _, adminTok, userTok, _ := newAgentGatewayTestServer(t)
	mux := srv.buildMux()

	doCfgReq := func(method, tok string, body interface{}) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "/api/chat/config", rdr)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// 1. Unauthenticated -> 401, non-admin -> 403.
	if w := doCfgReq(http.MethodGet, "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated GET, got %d", w.Code)
	}
	if w := doCfgReq(http.MethodGet, userTok, nil); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 non-admin GET, got %d", w.Code)
	}
	if w := doCfgReq(http.MethodPut, userTok, map[string]interface{}{"enabled": true, "secret": "x"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 non-admin PUT, got %d", w.Code)
	}

	// 2. Enabling without secret -> 400.
	if w := doCfgReq(http.MethodPut, adminTok, map[string]interface{}{"enabled": true}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when enabling without secret, got %d %s", w.Code, w.Body.String())
	}

	// 3. Before configuring, inbound returns 503 chat_gateway_disabled.
	wIn := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "ui-secret-1234", nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m0", SenderID: "admin", Text: "ping", Mentioned: false,
	})
	if wIn.Code != http.StatusServiceUnavailable || !strings.Contains(wIn.Body.String(), "chat_gateway_disabled") {
		t.Fatalf("expected 503 chat_gateway_disabled before config, got %d %s", wIn.Code, wIn.Body.String())
	}

	// 4. Admin saves config -> immediately active, secret masked (never leaked in plaintext).
	wPut := doCfgReq(http.MethodPut, adminTok, map[string]interface{}{
		"enabled":                   true,
		"secret":                    "ui-secret-1234",
		"public_web_url":            "https://log.internal.example.com/",
		"max_active_tasks_per_user": 4,
		"require_confirm_for_squad": true,
		"draft_ttl_minutes":         30,
	})
	if wPut.Code != http.StatusOK {
		t.Fatalf("expected 200 on admin PUT, got %d %s", wPut.Code, wPut.Body.String())
	}
	if strings.Contains(wPut.Body.String(), "ui-secret-1234") {
		t.Fatalf("response must never expose plaintext secret: %s", wPut.Body.String())
	}
	if !strings.Contains(wPut.Body.String(), `"active":true`) || !strings.Contains(wPut.Body.String(), `"secret_source":"database"`) {
		t.Fatalf("unexpected PUT response: %s", wPut.Body.String())
	}

	// Inbound now accepts ui-secret-1234 immediately without restart!
	wIn = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "ui-secret-1234", nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m1", SenderID: "admin", Text: "ping", Mentioned: false,
	})
	if wIn.Code != http.StatusOK {
		t.Fatalf("expected 200 on inbound after UI config, got %d %s", wIn.Code, wIn.Body.String())
	}

	// 5. Updating non-secret fields with blank secret preserves existing secret.
	wPut2 := doCfgReq(http.MethodPut, adminTok, map[string]interface{}{
		"enabled":                   true,
		"secret":                    "",
		"public_web_url":            "https://log2.internal.example.com",
		"max_active_tasks_per_user": 3,
		"require_confirm_for_squad": false,
		"draft_ttl_minutes":         20,
	})
	if wPut2.Code != http.StatusOK || !strings.Contains(wPut2.Body.String(), `"secret_configured":true`) {
		t.Fatalf("expected secret preserved on blank update, got %d %s", wPut2.Code, wPut2.Body.String())
	}
	wIn = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "ui-secret-1234", nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m2", SenderID: "admin", Text: "ping", Mentioned: false,
	})
	if wIn.Code != http.StatusOK {
		t.Fatalf("expected preserved secret to still work, got %d %s", wIn.Code, wIn.Body.String())
	}

	// 6. Explicit disable turns inbound back to 503.
	if w := doCfgReq(http.MethodPut, adminTok, map[string]interface{}{"enabled": false}); w.Code != http.StatusOK {
		t.Fatalf("expected 200 on disable PUT, got %d %s", w.Code, w.Body.String())
	}
	wIn = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", "ui-secret-1234", nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m3", SenderID: "admin", Text: "ping", Mentioned: false,
	})
	if wIn.Code != http.StatusServiceUnavailable || !strings.Contains(wIn.Body.String(), "chat_gateway_disabled") {
		t.Fatalf("expected 503 after explicit disable, got %d %s", wIn.Code, wIn.Body.String())
	}

	// 7. Environment override is reported cleanly.
	t.Setenv("CHAT_GATEWAY_SECRET", "env-secret-9999")
	wGet := doCfgReq(http.MethodGet, adminTok, nil)
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), `"env_secret_override":true`) || !strings.Contains(wGet.Body.String(), `"secret_source":"env"`) {
		t.Fatalf("expected env_secret_override=true, got %d %s", wGet.Code, wGet.Body.String())
	}
	if strings.Contains(wGet.Body.String(), "env-secret-9999") {
		t.Fatalf("GET must never expose env plaintext secret: %s", wGet.Body.String())
	}
}

func TestChatGatewayQuickQueryNaturalLanguageFormats(t *testing.T) {
	health := formatChatHealthSummary(map[string]interface{}{
		"status":  "ok",
		"version": "v1.1.8",
		"ha":      map[string]interface{}{"mode": "standalone", "role": "active"},
		"nodes":   map[string]interface{}{"total": 2, "online": 2, "offline": 0},
		"runtimes": map[string]interface{}{
			"total": 1, "online": 1, "approved": 1, "executors": []string{"codex", "claude"},
		},
		"jobs": map[string]interface{}{"total": 5, "active": 1, "blocked": 0},
	})
	if strings.Contains(health, "{") || !strings.Contains(health, "系统健康状态：正常") || !strings.Contains(health, "2 / 2 在线") || !strings.Contains(health, "codex、claude") {
		t.Fatalf("unexpected health summary: %s", health)
	}

	archives := formatChatArchivesSummary(map[string]interface{}{
		"total": 2,
		"items": []map[string]interface{}{
			{"id": "arc-1", "filename": "osd.tar.gz", "remark": "主节点抖动日志", "category": "ceph", "size": int64(2048), "file_count": 3, "tags": []string{"prod"}},
		},
	})
	if strings.Contains(archives, "{") || !strings.Contains(archives, "主节点抖动日志") || !strings.Contains(archives, "2.0 KB") {
		t.Fatalf("unexpected archives summary: %s", archives)
	}

	report := formatChatReportSummary("arc-1", map[string]interface{}{
		"archive_name":     "osd.tar.gz",
		"health_score":     65,
		"total_events":     12,
		"severity_summary": map[string]int{"FATAL": 1, "CRITICAL": 2},
		"summary_text":     "发现 OSD 心跳超时",
		"root_causes":      []model.DiagnosisEvent{{RuleName: "OSD_HB_TIMEOUT"}},
	})
	if strings.Contains(report, "{") || !strings.Contains(report, "健康分：65") || !strings.Contains(report, "FATAL 1 / CRITICAL 2") || !strings.Contains(report, "OSD_HB_TIMEOUT") {
		t.Fatalf("unexpected report summary: %s", report)
	}

	search := formatChatSearchSummary("arc-1", "timeout", &model.SearchResponse{
		TotalHits: 1,
		Hits:      []model.SearchHit{{FilePath: "osd.0.log", LineNumber: 42, Content: "heartbeat timeout"}},
	})
	if strings.Contains(search, "{") || !strings.Contains(search, "osd.0.log:42 heartbeat timeout") {
		t.Fatalf("unexpected search summary: %s", search)
	}

	logkb := formatChatLogKBSummary("quorum", map[string]interface{}{
		"hits": []model.LogKBSearchHit{{CardID: "c1", Components: []string{"mon"}, DirectTrigger: "Quorum lost"}},
	})
	if strings.Contains(logkb, "{") || !strings.Contains(logkb, "[mon] Quorum lost") {
		t.Fatalf("unexpected logkb summary: %s", logkb)
	}
}

func TestChatGatewayUploadOnlyIntent(t *testing.T) {
	srv, _, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-upload-intent-sec"
	srv.cfg.ChatGateway.Secret = gwSecret

	// 1. Upload-only intent with NO attachment -> explicit missing_attachment guidance.
	wMissing := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "u-miss-1", SenderID: "admin",
		Text: "@bot 帮我上传这个日志包", Mentioned: true,
	})
	if wMissing.Code != http.StatusOK || !strings.Contains(wMissing.Body.String(), `"action":"missing_attachment"`) || !strings.Contains(wMissing.Body.String(), "未检测到可上传的日志包附件") {
		t.Fatalf("expected missing_attachment reply, got %d: %s", wMissing.Code, wMissing.Body.String())
	}

	// 2. Upload-only intent WITH uploaded attachment -> immediate upload_ack confirmation.
	wAck := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "u-ack-1", SenderID: "admin",
		Text: "@bot 帮我上传这个日志包", Mentioned: true,
		Attachments: []model.ChatAttachment{{Name: "node1.tar.gz", ArchiveID: "arc-uploaded-1"}},
	})
	if wAck.Code != http.StatusOK || !strings.Contains(wAck.Body.String(), `"action":"upload_ack"`) || !strings.Contains(wAck.Body.String(), "arc-uploaded-1") {
		t.Fatalf("expected upload_ack reply with archive id, got %d: %s", wAck.Code, wAck.Body.String())
	}

	// 3. Upload + diagnose phrase must NOT be swallowed by upload-only shortcut.
	if isUploadOnlyIntent("帮我上传并分析这个日志包的报错") {
		t.Fatalf("expected upload+analyze phrase to route to intent router")
	}
}

func TestChatGatewayIntentFallbackReasons(t *testing.T) {
	srv, _, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-fallback-reason-sec"
	srv.cfg.ChatGateway.Secret = gwSecret

	// 1. ai_call_failed surfaces concise error detail.
	srv.chatIntentCompleter = func(ctx context.Context, username, systemPrompt, userPrompt string) (string, error) {
		return "", fmt.Errorf("upstream 502 bad gateway")
	}
	wErr := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "fb-err", SenderID: "admin", Text: "@bot 测试", Mentioned: true,
	})
	if !strings.Contains(wErr.Body.String(), "AI 推理模型调用失败（upstream 502 bad gateway）") {
		t.Fatalf("expected ai_call_failed hint with detail, got: %s", wErr.Body.String())
	}

	// 2. ai_timeout surfaces timeout hint.
	srv.chatIntentCompleter = func(ctx context.Context, username, systemPrompt, userPrompt string) (string, error) {
		return "", context.DeadlineExceeded
	}
	wTimeout := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "fb-timeout", SenderID: "admin", Text: "@bot 测试", Mentioned: true,
	})
	if !strings.Contains(wTimeout.Body.String(), "AI 意图识别超时") {
		t.Fatalf("expected ai_timeout hint, got: %s", wTimeout.Body.String())
	}

	// 3. ai_invalid_json surfaces format error hint.
	srv.chatIntentCompleter = func(ctx context.Context, username, systemPrompt, userPrompt string) (string, error) {
		return "not json at all", nil
	}
	wBadJSON := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "fb-json", SenderID: "admin", Text: "@bot 测试", Mentioned: true,
	})
	if !strings.Contains(wBadJSON.Body.String(), "AI 模型返回格式异常") {
		t.Fatalf("expected ai_invalid_json hint, got: %s", wBadJSON.Body.String())
	}

	// 4. missing_target surfaces target-selection hint.
	srv.chatIntentCompleter = func(ctx context.Context, username, systemPrompt, userPrompt string) (string, error) {
		return `{"action":"create_squad_task"}`, nil
	}
	wMissingTarget := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "fb-target", SenderID: "admin", Text: "@bot 测试", Mentioned: true,
	})
	if !strings.Contains(wMissingTarget.Body.String(), "AI 模型未能确定具体要执行的小队或专家") {
		t.Fatalf("expected missing_target hint, got: %s", wMissingTarget.Body.String())
	}

	// 5. ai_unavailable header formatter.
	if h := formatChatFallbackHeader("ai_unavailable", nil); !strings.Contains(h, "当前未配置可用的 AI 推理模型") {
		t.Fatalf("unexpected ai_unavailable header: %s", h)
	}
}

func TestChatGatewayPhase1QuotedUploadAndDedup(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-phase1-sec"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                true,
		Secret:                 gwSecret,
		PublicWebURL:           "https://analyzer.test",
		MaxActiveTasksPerUser:  2,
		RequireConfirmForSquad: true,
		DraftTTLMinutes:        15,
		MaxUploadSizeMB:        10,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})

	// 1. L0 fast path: quoted log archive with colloquial synonym (0 LLM call).
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		t.Fatal("LLM must not be called for short quoted upload L0 fast path")
		return "", nil
	}
	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "q-up-1", ReplyToMessageID: "m-file-1",
		SenderID: "alice", Text: "@bot 传一下", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "m-file-1",
			SenderID:  "bob",
			Text:      "node3 日志包",
			FileRefs: []model.ChatFileRef{
				{RefID: "f-1", IMFileKey: "imk-node3", Name: "node3.tar.gz", Size: 2048, Kind: "archive"},
			},
		},
	})
	var resp1 model.ChatInboundResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Action != "upload_pending" || len(resp1.BridgeActions) != 1 || resp1.BridgeActions[0].Type != "upload_files" {
		t.Fatalf("expected upload_pending with bridge_actions, got %+v", resp1)
	}

	// 2. Negated analysis phrase ("不用分析，只上传这个报错包") also routes via L0 fast path.
	if !isShortQuotedUploadIntent("不用分析，只上传这个报错包") {
		t.Fatal("expected negated-analysis upload phrase to match isShortQuotedUploadIntent")
	}

	// 3. Unsupported non-log file returns clear unsupported_file guidance.
	wBad := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "q-bad-1", ReplyToMessageID: "m-bad-1",
		SenderID: "alice", Text: "@bot 上传", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "m-bad-1",
			FileRefs: []model.ChatFileRef{
				{RefID: "f-doc", IMFileKey: "imk-doc", Name: "report.docx", Size: 1024},
			},
		},
	})
	if !strings.Contains(wBad.Body.String(), `"action":"unsupported_file"`) {
		t.Fatalf("expected unsupported_file, got %s", wBad.Body.String())
	}

	// 4. Oversize file rejected before bridge fetch.
	wBig := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "q-big-1", ReplyToMessageID: "m-big-1",
		SenderID: "alice", Text: "@bot 上传", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "m-big-1",
			FileRefs: []model.ChatFileRef{
				{RefID: "f-big", IMFileKey: "imk-big", Name: "huge.tar.gz", Size: 20 * 1024 * 1024},
			},
		},
	})
	if !strings.Contains(wBig.Body.String(), `"action":"file_too_large"`) {
		t.Fatalf("expected file_too_large, got %s", wBig.Body.String())
	}

	// 5. Simulate /api/chat/v1/uploads/complete -> saves dedup record & emits upload_done SSE event.
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-im-1", Filename: "node3.tar.gz", Status: "ready", Username: "alice"})
	wComp := doChatReq(srv, http.MethodPost, "/api/chat/v1/uploads/complete", gwSecret, nil, model.ChatUploadCompleteRequest{
		ActionID:         resp1.BridgeActions[0].ActionID,
		Channel:          "im",
		GroupID:          "g1",
		ReplyToMessageID: "q-up-1",
		SenderID:         "alice",
		ArchiveIDs:       []string{"arc-im-1"},
		UploadedFiles: []model.ChatUploadedFileRecord{
			{RefID: "f-1", IMFileKey: "imk-node3", Name: "node3.tar.gz", SHA256: "deadbeef", ArchiveID: "arc-im-1"},
		},
	})
	if wComp.Code != http.StatusOK || !strings.Contains(wComp.Body.String(), `"status":"upload_done"`) {
		t.Fatalf("expected upload_done from complete callback, got %d %s", wComp.Code, wComp.Body.String())
	}

	// 6. Second quote upload of the SAME im_file_key hits dedup -> instant upload_ack without bridge_actions.
	wDup := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "q-up-2", ReplyToMessageID: "m-file-1",
		SenderID: "alice", Text: "@bot 传一下", Mentioned: true,
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "m-file-1",
			FileRefs: []model.ChatFileRef{
				{RefID: "f-1", IMFileKey: "imk-node3", Name: "node3.tar.gz", Size: 2048, Kind: "archive"},
			},
		},
	})
	var respDup model.ChatInboundResponse
	_ = json.Unmarshal(wDup.Body.Bytes(), &respDup)
	if respDup.Action != "upload_ack" || len(respDup.BridgeActions) != 0 || !strings.Contains(respDup.ReplyText, "arc-im-1") {
		t.Fatalf("expected dedup upload_ack reusing arc-im-1, got %+v", respDup)
	}

	// 7. Ack upload_ack binding and reply "分析" -> injects arc-im-1 as attached_archive_id into LLM router.
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-arc-1", BindingID: respDup.BindingID,
	})
	sawArcID := ""
	srv.chatIntentCompleter = func(_ context.Context, _, _, prompt string) (string, error) {
		if strings.Contains(prompt, `"attached_archive_id":"arc-im-1"`) {
			sawArcID = "arc-im-1"
		}
		return `{"action":"help"}`, nil
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "q-ana-1", ReplyToMessageID: "bot-arc-1",
		SenderID: "alice", Text: "分析", Mentioned: false,
	})
	if sawArcID != "arc-im-1" {
		t.Fatalf("expected reply to archive binding to inject attached_archive_id=arc-im-1")
	}

	// 8. Multi-file confirm_upload draft selection ("1,2 合并").
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"upload_archive"}`, nil
	}
	wMulti := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m-multi-1", SenderID: "alice", Text: "@bot 把刚才日志传上去", Mentioned: true,
		CandidateFiles: []model.ChatFileRef{
			{RefID: "f-a", IMFileKey: "imk-a", Name: "a.tar.gz", Size: 100, Kind: "archive", Source: "recent"},
			{RefID: "f-b", IMFileKey: "imk-b", Name: "b.tar.gz", Size: 200, Kind: "archive", Source: "recent"},
		},
	})
	var multiDraft model.ChatInboundResponse
	_ = json.Unmarshal(wMulti.Body.Bytes(), &multiDraft)
	if multiDraft.Action != "confirm_upload" || multiDraft.BindingID == "" {
		t.Fatalf("expected confirm_upload draft, got %+v", multiDraft)
	}
	_ = doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "g1", BotMessageID: "bot-pick-1", BindingID: multiDraft.BindingID,
	})
	wPick := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g1", MessageID: "m-multi-pick", ReplyToMessageID: "bot-pick-1",
		SenderID: "alice", Text: "1,2 合并", Mentioned: false,
	})
	var pickResp model.ChatInboundResponse
	_ = json.Unmarshal(wPick.Body.Bytes(), &pickResp)
	if pickResp.Action != "upload_pending" || len(pickResp.BridgeActions) != 1 || !pickResp.BridgeActions[0].MergeArchives || len(pickResp.BridgeActions[0].FileRefs) != 2 {
		t.Fatalf("expected merged upload_pending for 2 files, got %+v", pickResp)
	}
}

func TestChatGatewayPhase2ContextAndIncidentSummary(t *testing.T) {
	// 1. PII redaction and head+tail truncation.
	rawText := "password=superSecret123 Bearer abcdefghijklmnop phone 13812345678\nCookie: sid=xyz123\n-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----\n" + strings.Repeat("x", 1500)
	redacted := sanitizeChatTextForLLM(rawText)
	if strings.Contains(redacted, "superSecret123") || strings.Contains(redacted, "abcdefghijklmnop") || strings.Contains(redacted, "13812345678") || strings.Contains(redacted, "sid=xyz123") || strings.Contains(redacted, "BEGIN RSA PRIVATE KEY") {
		t.Fatalf("PII not fully redacted: %s", redacted)
	}
	if !strings.Contains(redacted, "[...已省略中间内容...]") {
		t.Fatalf("expected head+tail truncation marker, got len=%d", len([]rune(redacted)))
	}

	// 2. Low-signal filler drop + 30s same-sender merge.
	now := time.Now().UTC()
	filtered := filterAndMergeContextMessages([]model.ChatContextMessage{
		{MessageID: "m1", SenderID: "alice", Text: "收到", Timestamp: now.Add(-5 * time.Minute)},
		{MessageID: "m2", SenderID: "alice", Text: "osd.12 出现 slow ops", Timestamp: now.Add(-2 * time.Minute)},
		{MessageID: "m3", SenderID: "alice", Text: "node-03 延迟 800ms", Timestamp: now.Add(-110 * time.Second)},
		{MessageID: "m4", SenderID: "bob", Text: "好的", Timestamp: now.Add(-100 * time.Second), FileRefs: []model.ChatFileRef{{RefID: "f1", Name: "node03.tar.gz"}}},
	}, 120, 20)
	if len(filtered) != 2 {
		t.Fatalf("expected 2 merged/kept messages, got %d: %+v", len(filtered), filtered)
	}
	if !strings.Contains(filtered[0].Text, "osd.12") || !strings.Contains(filtered[0].Text, "node-03") {
		t.Fatalf("expected merged alice text, got %q", filtered[0].Text)
	}
	if filtered[1].MessageID != "m4" {
		t.Fatalf("expected filler message WITH FileRef to be preserved, got %+v", filtered[1])
	}

	// 3. End-to-end summarize_and_upload with anti-hallucination validation & semantic metadata propagation.
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-phase2-sec"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled: true,
		Secret:  gwSecret,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleAdmin, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})
	callCount := 0
	srv.chatIntentCompleter = func(_ context.Context, _, systemPrompt, _ string) (string, error) {
		callCount++
		if callCount == 1 {
			return `{"action":"summarize_and_upload","target_ref_ids":["f-node3"],"merge_archives":false}`, nil
		}
		// Second call (L2 incident extractor) intentionally includes hallucinated msg_id and ref_id.
		return `{
			"incident_title": "node-03 osd.12 心跳超时",
			"severity_hint": "high",
			"time_window": {"start": "14:10", "end": "14:30", "evidence_msgs": ["m-real-1", "m-fake-99"]},
			"affected_scope": {"nodes": ["node-03"], "components": ["osd.12"], "software_version": "v4.2.1"},
			"symptoms": [{"fact": "IO 延迟飙升", "by": "alice", "msg_id": "m-real-1"}, {"fact": "幻觉证据", "msg_id": "m-hallucinated"}],
			"related_files": [
				{"ref_id": "f-node3", "filename": "node03.tar.gz", "role": "主节点日志", "msg_id": "m-real-2"},
				{"ref_id": "f-fake-ref", "filename": "fake.tar.gz", "role": "幻觉"}
			]
		}`, nil
	}
	wSum := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "sum-1", SenderID: "alice",
		Text: "@bot 总结刚才故障并把日志包传上去", Mentioned: true,
		RecentMessages: []model.ChatContextMessage{
			{MessageID: "m-real-1", SenderID: "alice", Text: "14:10 node-03 osd.12 心跳超时", Timestamp: now.Add(-2 * time.Minute)},
			{MessageID: "m-real-2", SenderID: "bob", Text: "日志包放这里", Timestamp: now.Add(-1 * time.Minute), FileRefs: []model.ChatFileRef{{RefID: "f-node3", IMFileKey: "k-n3", Name: "node03.tar.gz", Size: 1024, Kind: "archive"}}},
		},
		CandidateFiles: []model.ChatFileRef{
			{RefID: "f-node3", IMFileKey: "k-n3", Name: "node03.tar.gz", Size: 1024, Kind: "archive", Source: "recent"},
		},
	})
	var sumResp model.ChatInboundResponse
	if err := json.Unmarshal(wSum.Body.Bytes(), &sumResp); err != nil {
		t.Fatal(err)
	}
	if sumResp.Action != "upload_pending" || len(sumResp.BridgeActions) != 1 {
		t.Fatalf("expected upload_pending with bridge action, got %+v", sumResp)
	}
	act := sumResp.BridgeActions[0]
	if act.SoftwareVersion != "v4.2.1" || !strings.Contains(act.Remark, "node-03") || len(act.Tags) == 0 || !strings.Contains(act.Tags[0], "node-03") {
		t.Fatalf("expected semantic tag/remark/version on bridge action, got %+v", act)
	}
	if strings.Contains(sumResp.ReplyText, "m-fake-99") || strings.Contains(sumResp.ReplyText, "m-hallucinated") || strings.Contains(sumResp.ReplyText, "f-fake-ref") {
		t.Fatalf("hallucinated msg_id/ref_id leaked into reply:\n%s", sumResp.ReplyText)
	}

	// 4. Deterministic fallback summary on LLM error.
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return "", fmt.Errorf("llm down")
	}
	wFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-ops", MessageID: "sum-fb", SenderID: "alice",
		Text: "@bot /summary", Mentioned: true,
		RecentMessages: []model.ChatContextMessage{
			{MessageID: "m-fb-1", SenderID: "alice", Text: "15:02 node-05 osd.7 fatal panic v4.3.0", Timestamp: now.Add(-1 * time.Minute)},
		},
	})
	if !strings.Contains(wFB.Body.String(), "node-05") || !strings.Contains(wFB.Body.String(), "v4.3.0") || !strings.Contains(wFB.Body.String(), "HIGH") {
		t.Fatalf("expected deterministic fallback summary with node-05/v4.3.0/HIGH, got %s", wFB.Body.String())
	}

	// 5. Admin config API round-trip + allowed_groups enforcement.
	putW := httptest.NewRequest(http.MethodPut, "/api/chat/config", strings.NewReader(`{
		"enabled": true,
		"secret": "gw-phase2-sec",
		"max_active_tasks_per_user": 3,
		"draft_ttl_minutes": 20,
		"group_context_enabled": false,
		"context_window_minutes": 90,
		"max_upload_size_mb": 512,
		"auto_push_precheck_alerts": true,
		"allowed_groups": ["grp-allowed"]
	}`))
	putW.Header.Set("Authorization", "Bearer "+adminTok)
	putW.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.buildMux().ServeHTTP(rec, putW)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/config failed: %d %s", rec.Code, rec.Body.String())
	}
	saved := srv.effectiveChatGatewayConfig()
	if saved.IsGroupContextEnabled() || saved.ContextWindowMinutes != 90 || saved.MaxUploadSizeMB != 512 || !saved.IsPrecheckAlertsEnabled() || len(saved.AllowedGroups) != 1 || saved.AllowedGroups[0] != "grp-allowed" {
		t.Fatalf("unexpected persisted config: %+v", saved)
	}
	wDeniedGrp := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-blocked", MessageID: "blk-1", SenderID: "alice", Text: "@bot /health", Mentioned: true,
	})
	if !strings.Contains(wDeniedGrp.Body.String(), `"ignored":true`) {
		t.Fatalf("expected non-allowlisted group ignored, got %s", wDeniedGrp.Body.String())
	}
}

func TestChatGatewaySmartLatestReportQuery(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-smart-rep-sec"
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
		Username: "viewer_none", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermSearchQuery},
	})

	// 1. User with no accessible reports -> friendly message (never "请提供要查看报告的归档 ID。").
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return `{"action":"quick_query","query_kind":"report","archive_id":""}`, nil
	}
	wEmpty := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rep", MessageID: "rep-empty", SenderID: "viewer_none",
		Text: "@bot 查询最近AI分析报告", Mentioned: true,
	})
	if wEmpty.Code != http.StatusOK || strings.Contains(wEmpty.Body.String(), "请提供要查看报告的归档 ID") || !strings.Contains(wEmpty.Body.String(), "还没有可查看") {
		t.Fatalf("expected friendly empty report message, got %d %s", wEmpty.Code, wEmpty.Body.String())
	}

	// 2. Seed a completed AI diagnosis job AND an archive with report.
	now := time.Now().UTC()
	if err := st.CreateDiagnosis(&model.DiagnosisJob{
		ID: "job-ai-latest", Owner: "alice", Kind: "squad", Symptom: "OSD 写入慢盘根因排查",
		CreatedAt: now.Add(-10 * time.Minute), UpdatedAt: now,
		Issues: []model.DiagnosisIssue{{
			ID: "iss-root", Kind: "root", Title: "root", Status: "done",
			Result: &model.DiagnosisFinding{
				Summary:            "定位到 NVMe 盘 IO 队列饱和导致写延迟飙升。",
				Verdict:            "confirmed",
				RootCauseComponent: "osd.7",
				Report:             "详细报告：建议立即检查 nvme0n1 健康度并迁移 PG。",
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveArchive(&model.LogArchive{
		ID: "arc-rep-1", UserID: "alice", Username: "alice", Filename: "cluster-a.tar.gz",
		Status: "ready", HasReport: true, UploadTime: now.Add(1 * time.Minute), Tags: []string{"rep-a"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReport(&model.DiagnosisReport{
		ArchiveID: "arc-rep-1", HealthScore: 68, TotalEvents: 12,
		Events: []model.DiagnosisEvent{{ID: "ev-1", ArchiveID: "arc-rep-1", RuleName: "DiskSlowIO", Severity: "CRITICAL"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Query "查询最近AI分析报告" -> returns latest AI diagnosis report + numbered clarify draft.
	wAI := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rep", MessageID: "rep-ai-1", SenderID: "alice",
		Text: "@bot 查询最近AI分析报告", Mentioned: true,
	})
	var rAI model.ChatInboundResponse
	if err := json.Unmarshal(wAI.Body.Bytes(), &rAI); err != nil {
		t.Fatal(err)
	}
	if rAI.Action != "clarify" || rAI.DraftID == "" || rAI.BindingID == "" {
		t.Fatalf("expected clarify draft with numbered options, got %+v", rAI)
	}
	if !strings.Contains(rAI.ReplyText, "job-ai-latest") || !strings.Contains(rAI.ReplyText, "osd.7") || !strings.Contains(rAI.ReplyText, "2. [归档报告]") {
		t.Fatalf("expected latest AI report + option 2 archive report, got %q", rAI.ReplyText)
	}

	// Ack bot message ID and reply "2" -> switches cleanly to archive rule report.
	ackW := doChatReq(srv, http.MethodPost, "/api/chat/v1/ack", gwSecret, nil, model.ChatAckRequest{
		Channel: "im", GroupID: "grp-rep", BotMessageID: "bot-rep-1", BindingID: rAI.BindingID,
	})
	if ackW.Code != http.StatusOK {
		t.Fatalf("ack failed: %d %s", ackW.Code, ackW.Body.String())
	}
	wSwitch := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rep", MessageID: "rep-pick-2", ReplyToMessageID: "bot-rep-1",
		SenderID: "alice", Text: "2", Mentioned: true,
	})
	if wSwitch.Code != http.StatusOK || !strings.Contains(wSwitch.Body.String(), "arc-rep-1") || !strings.Contains(wSwitch.Body.String(), "68") {
		t.Fatalf("expected switching to archive report arc-rep-1, got %d %s", wSwitch.Code, wSwitch.Body.String())
	}

	// Fallback route on LLM error also resolves "查询最近AI分析报告" automatically.
	srv.chatIntentCompleter = func(_ context.Context, _, _, _ string) (string, error) {
		return "", fmt.Errorf("llm temporary failure")
	}
	wFB := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "grp-rep", MessageID: "rep-fb-1", SenderID: "alice",
		Text: "@bot 查询最近AI分析报告", Mentioned: true,
	})
	if wFB.Code != http.StatusOK || !strings.Contains(wFB.Body.String(), "job-ai-latest") {
		t.Fatalf("expected fallback route to return latest AI report, got %d %s", wFB.Code, wFB.Body.String())
	}
}
