package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func newPipelineTestServer(t *testing.T) (*Server, *model.User, *model.User) {
	t.Helper()
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:                true,
		Secret:                 "pipe-secret",
		AutoPushPrecheckAlerts: boolPtr(false),
	})
	admin := &model.User{Username: "admin", Role: "admin", Status: "active", Permissions: []string{"*"}}
	bob := &model.User{Username: "bob", Role: "operator", Status: "active", Permissions: []string{"archive:upload", "archive:read", "archive:view"}}
	_ = st.SaveUser(admin)
	_ = st.SaveUser(bob)
	return srv, admin, bob
}

func boolPtr(v bool) *bool { return &v }

func TestChatPipelineUploadAndReportEndToEnd(t *testing.T) {
	srv, _, bob := newPipelineTestServer(t)
	st := srv.store

	// Start upload_and_report pipeline waiting for bridge upload callback.
	p, err := srv.createChatPipeline(bob, chatPipelineStartParams{
		SourceMode:       "executor_mcp",
		Preset:           "upload_and_report",
		Channel:          "im",
		GroupID:          "grp-pipe-1",
		ReplyToMessageID: "msg-1",
		UploadActionID:   "act-upload-1",
	})
	if err != nil {
		t.Fatalf("createChatPipeline failed: %v", err)
	}
	if p.Status != "waiting_event" || p.CurrentStepIndex != 0 {
		t.Fatalf("expected waiting_event at step 0, got status=%s step=%d", p.Status, p.CurrentStepIndex)
	}

	// Simulate upload completion callback.
	srv.onChatPipelineUploadComplete("act-upload-1", []string{"arc-pipe-1"}, "")
	p, _ = st.GetChatPipeline(p.ID)
	if p.Status != "waiting_event" || p.CurrentStepIndex != 1 {
		t.Fatalf("expected waiting_event at step 1 (wait_archive_report), got status=%s step=%d", p.Status, p.CurrentStepIndex)
	}

	// Simulate Worker finishing rule-based report even with AutoPushPrecheckAlerts=false.
	arc := &model.LogArchive{ID: "arc-pipe-1", Filename: "node.tar.gz", Status: "ready", HasReport: true}
	rep := &model.DiagnosisReport{
		ArchiveID:       "arc-pipe-1",
		HealthScore:     62,
		SeveritySummary: map[string]int{"FATAL": 1, "CRITICAL": 2},
		RootCauses:      []model.DiagnosisEvent{{RuleName: "OSD_HB_TIMEOUT"}},
	}
	_ = st.SaveArchive(arc)
	_ = st.SaveReport(rep)
	srv.maybePublishChatArchivePrecheckAlert(arc, rep)

	p, _ = st.GetChatPipeline(p.ID)
	if p.Status != "succeeded" || !p.NotifiedDone {
		t.Fatalf("expected succeeded and notified_done=true, got status=%s notified=%v err=%s", p.Status, p.NotifiedDone, p.LastError)
	}

	evs, err := st.ListChatOutboundEventsAfter(0, "im", 20)
	if err != nil {
		t.Fatalf("list outbound failed: %v", err)
	}
	found := false
	for _, ev := range evs {
		if ev.PipelineID == p.ID && ev.Status == "pipeline_done" {
			if !strings.Contains(ev.Text, "健康分：62") || !strings.Contains(ev.Text, "OSD_HB_TIMEOUT") {
				t.Fatalf("unexpected pipeline_done text: %s", ev.Text)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("expected pipeline_done outbound event for %s, got %+v", p.ID, evs)
	}
}

func TestChatPipelineConditionEvaluator(t *testing.T) {
	healthy := &model.DiagnosisReport{HealthScore: 95, SeveritySummary: map[string]int{"FATAL": 0, "CRITICAL": 0}}
	crit := &model.DiagnosisReport{HealthScore: 70, SeveritySummary: map[string]int{"FATAL": 1, "CRITICAL": 0}}
	cases := []struct {
		expr string
		rep  *model.DiagnosisReport
		want bool
	}{
		{"", healthy, true},
		{"health_score < 80 || fatal > 0", healthy, false},
		{"health_score < 80 || fatal > 0", crit, true},
		{"health_score >= 90 && fatal == 0", healthy, true},
		{"health_score >= 90 && fatal == 0", crit, false},
		{"fatal != 0", crit, true},
		{"health_score < 80", nil, false},
		{"unknown_field > 1", healthy, false},
	}
	for _, tc := range cases {
		got := evalChatPipelineCondition(tc.expr, tc.rep)
		if got != tc.want {
			t.Errorf("evalChatPipelineCondition(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}
}

func TestChatPipelineEscalateSkipsWhenHealthy(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store
	arc := &model.LogArchive{ID: "arc-healthy", Filename: "ok.tar.gz", Status: "ready", HasReport: true}
	rep := &model.DiagnosisReport{ArchiveID: "arc-healthy", HealthScore: 96, SeveritySummary: map[string]int{"FATAL": 0, "CRITICAL": 0}}
	_ = st.SaveArchive(arc)
	_ = st.SaveReport(rep)

	p, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		SourceMode:      "executor_mcp",
		Preset:          "upload_report_and_escalate",
		Channel:         "im",
		GroupID:         "grp-esc",
		ArchiveIDs:      []string{"arc-healthy"},
		SquadID:         "sq-sre",
		AlreadyUploaded: true,
	})
	if err != nil {
		t.Fatalf("createChatPipeline failed: %v", err)
	}
	if p.Status != "succeeded" {
		t.Fatalf("expected succeeded after skipping escalation, got %s (%s)", p.Status, p.LastError)
	}
	if p.Steps[2].Status != "skipped" {
		t.Fatalf("expected escalate step skipped, got %s", p.Steps[2].Status)
	}
}

func TestChatPipelineWebhookAndSSRFGuard(t *testing.T) {
	if err := validateChatPipelineWebhookURL("http://169.254.169.254/latest/meta-data", nil); err == nil {
		t.Fatal("expected SSRF error for metadata IP")
	}
	if err := validateChatPipelineWebhookURL("ftp://example.com/hook", nil); err == nil {
		t.Fatal("expected scheme error for ftp")
	}
	if err := validateChatPipelineWebhookURL("https://evil.example.com/hook", []string{"hooks.internal"}); err == nil {
		t.Fatal("expected allowlist rejection")
	}

	var received map[string]interface{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	srv, admin, _ := newPipelineTestServer(t)
	_ = srv.store.SaveArchive(&model.LogArchive{ID: "arc-wh", Filename: "wh.tar.gz", Status: "ready", HasReport: true})
	_ = srv.store.SaveReport(&model.DiagnosisReport{ArchiveID: "arc-wh", HealthScore: 88, SeveritySummary: map[string]int{}})

	res, err := srv.mcpSubmitChatPipeline(context.Background(), admin, map[string]interface{}{
		"preset":      "upload_and_report",
		"archive_ids": []interface{}{"arc-wh"},
		"group_id":    "grp-wh",
		"webhook_url": ts.URL,
	})
	if err != nil {
		t.Fatalf("mcpSubmitChatPipeline failed: %v", err)
	}
	m := res.(map[string]interface{})
	if m["status"] != "succeeded" {
		t.Fatalf("expected succeeded, got %+v", m)
	}
	if received["pipeline_id"] != m["pipeline_id"] {
		t.Fatalf("expected webhook payload with pipeline_id=%v, got %+v", m["pipeline_id"], received)
	}
}

func TestChatPipelineCancelRBACAndIdempotency(t *testing.T) {
	srv, admin, bob := newPipelineTestServer(t)

	p1, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		Preset:         "upload_and_report",
		GroupID:        "grp-idemp",
		UploadActionID: "act-idemp-1",
		IdempotencyKey: "k-123",
	})
	if err != nil {
		t.Fatalf("create p1 failed: %v", err)
	}
	p2, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		Preset:         "upload_and_report",
		GroupID:        "grp-idemp",
		UploadActionID: "act-idemp-2",
		IdempotencyKey: "k-123",
	})
	if err != nil || p2.ID != p1.ID {
		t.Fatalf("expected idempotent hit returning %s, got %+v err=%v", p1.ID, p2, err)
	}

	if _, err := srv.cancelChatPipeline(bob, p1.ID); err == nil {
		t.Fatal("expected bob to be forbidden from cancelling admin's pipeline")
	}
	cancelled, err := srv.cancelChatPipeline(admin, p1.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("expected cancelled, got %+v err=%v", cancelled, err)
	}
}

func TestChatPipelineSweepRecoversAndTimesOut(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store

	// 1. Timeout enforcement.
	pTO, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		Preset:         "upload_and_report",
		GroupID:        "grp-to",
		UploadActionID: "act-never",
	})
	if err != nil {
		t.Fatalf("create pTO failed: %v", err)
	}
	pTO.Steps[0].StartedAt = time.Now().UTC().Add(-20 * time.Minute)
	pTO.Steps[0].TimeoutSec = 60
	_ = st.SaveChatPipeline(pTO)

	// 2. Missed archive report self-heal.
	pHeal, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		Preset:          "upload_and_report",
		GroupID:         "grp-heal",
		ArchiveIDs:      []string{"arc-heal"},
		AlreadyUploaded: true,
	})
	if err != nil {
		t.Fatalf("create pHeal failed: %v", err)
	}
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-heal", Filename: "h.tar.gz", Status: "ready", HasReport: true})
	_ = st.SaveReport(&model.DiagnosisReport{ArchiveID: "arc-heal", HealthScore: 91, SeveritySummary: map[string]int{}})

	srv.sweepChatPipelines()

	gotTO, _ := st.GetChatPipeline(pTO.ID)
	if gotTO.Status != "timed_out" {
		t.Fatalf("expected timed_out, got %s", gotTO.Status)
	}
	gotHeal, _ := st.GetChatPipeline(pHeal.ID)
	if gotHeal.Status != "succeeded" {
		t.Fatalf("expected self-healed succeeded, got %s", gotHeal.Status)
	}
}

func TestChatPipelineBoundReplyStatusAndCancel(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	p, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		Preset:         "upload_and_report",
		Channel:        "im",
		GroupID:        "grp-reply",
		UploadActionID: "act-reply-1",
	})
	if err != nil {
		t.Fatalf("create pipeline failed: %v", err)
	}
	binding := &model.ChatBindingRecord{
		ID:         "cbind-pipe-1",
		Channel:    "im",
		GroupID:    "grp-reply",
		PipelineID: p.ID,
		Owner:      admin.Username,
		CreatedAt:  time.Now().UTC(),
	}
	req := model.ChatInboundRequest{Channel: "im", GroupID: "grp-reply", SenderID: admin.Username, MessageID: "m-status"}
	stResp := srv.handleBoundChatReply(context.Background(), admin, req, binding, "状态")
	if stResp.Action != "pipeline_status" || !strings.Contains(stResp.ReplyText, p.ID) {
		t.Fatalf("expected pipeline_status reply, got %+v", stResp)
	}
	cResp := srv.handleBoundChatReply(context.Background(), admin, req, binding, "取消")
	if cResp.Action != "pipeline_cancelled" {
		t.Fatalf("expected pipeline_cancelled reply, got %+v", cResp)
	}
}

func TestChatPipelineConfigRoundTripAndDefaultPolicy(t *testing.T) {
	srv, _, adminTok, _, _ := newAgentGatewayTestServer(t)
	tok := adminTok

	body := `{
		"enabled": true,
		"secret": "pipe-secret-123",
		"routing_mode": "builtin",
		"default_upload_pipeline": "auto_report",
		"default_pipeline_squad_id": "sq-sre",
		"default_pipeline_agent_id": "lead",
		"pipeline_upload_timeout_sec": 1200,
		"pipeline_report_timeout_sec": 900,
		"pipeline_diagnose_timeout_sec": 10800,
		"pipeline_webhook_allowed_hosts": ["hooks.internal", "Hooks.Internal", "*.example.com"]
	}`
	req := httptest.NewRequest(http.MethodPut, "/api/chat/config", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChatGatewayConfig(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/config failed: %d %s", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if resp["default_upload_pipeline"] != "auto_report" ||
		resp["default_pipeline_squad_id"] != "sq-sre" ||
		int(resp["pipeline_upload_timeout_sec"].(float64)) != 1200 {
		t.Fatalf("unexpected saved config view: %+v", resp)
	}

	// Verify /api/chat/pipelines HTTP endpoint returns 200.
	pReq := httptest.NewRequest(http.MethodGet, "/api/chat/pipelines", nil)
	pReq.Header.Set("Authorization", "Bearer "+tok)
	pW := httptest.NewRecorder()
	srv.handleChatPipelines(pW, pReq)
	if pW.Code != http.StatusOK {
		t.Fatalf("GET /api/chat/pipelines failed: %d %s", pW.Code, pW.Body.String())
	}

	// Verify omitting pipeline_diagnose_timeout_sec defaults to 43200s (12h).
	defBody := `{"enabled": true, "secret": "pipe-secret-123", "routing_mode": "builtin"}`
	defReq := httptest.NewRequest(http.MethodPut, "/api/chat/config", strings.NewReader(defBody))
	defReq.Header.Set("Authorization", "Bearer "+tok)
	defReq.Header.Set("Content-Type", "application/json")
	defW := httptest.NewRecorder()
	srv.handleChatGatewayConfig(defW, defReq)
	if defW.Code != http.StatusOK {
		t.Fatalf("PUT default config failed: %d %s", defW.Code, defW.Body.String())
	}
	var defResp map[string]interface{}
	if err := json.Unmarshal(defW.Body.Bytes(), &defResp); err != nil {
		t.Fatalf("decode default response failed: %v", err)
	}
	if int(defResp["pipeline_diagnose_timeout_sec"].(float64)) != 43200 {
		t.Fatalf("expected default pipeline_diagnose_timeout_sec=43200, got %+v", defResp["pipeline_diagnose_timeout_sec"])
	}
}

func TestChatPipelineRejectsRefIDAsUploadActionID(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	sess := &chatEphemeralMCPSession{
		InboundReq: model.ChatInboundRequest{
			Channel:   "im",
			GroupID:   "grp-refid",
			MessageID: "msg-refid-1",
			SenderID:  admin.Username,
		},
	}
	ctx := context.WithValue(context.Background(), chatMCPSessionCtxKey{}, sess)

	// 1. Passing adapter ref_id (f-...) as upload_action_id must be rejected.
	if _, err := srv.mcpSubmitChatPipeline(ctx, admin, map[string]interface{}{
		"preset":           "upload_and_report",
		"upload_action_id": "f-baec410e637f1ada-1",
	}); err == nil || !strings.Contains(err.Error(), "im_trigger_upload") {
		t.Fatalf("expected rejection with im_trigger_upload guidance for ref_id, got err=%v", err)
	}

	// 2. Passing an unissued cact- action_id not in session BridgeActions must be rejected.
	if _, err := srv.mcpSubmitChatPipeline(ctx, admin, map[string]interface{}{
		"preset":           "upload_and_report",
		"upload_action_id": "cact-not-in-session",
	}); err == nil || !strings.Contains(err.Error(), "当前会话中未找到") {
		t.Fatalf("expected rejection for unissued cact- action_id, got err=%v", err)
	}

	// 3. Submitting with neither archive_ids nor BridgeActions in IM session must be rejected.
	if _, err := srv.mcpSubmitChatPipeline(ctx, admin, map[string]interface{}{
		"preset": "upload_and_report",
	}); err == nil || !strings.Contains(err.Error(), "im_trigger_upload") {
		t.Fatalf("expected rejection when no upload action or archive_id exists, got err=%v", err)
	}

	// 4. Valid flow: BridgeAction issued by im_trigger_upload exists in session -> succeeds.
	sess.addBridgeActions([]model.ChatBridgeAction{{
		Type:     "upload_files",
		ActionID: "cact-valid-12345",
	}})
	res, err := srv.mcpSubmitChatPipeline(ctx, admin, map[string]interface{}{
		"preset":           "upload_and_report",
		"upload_action_id": "cact-valid-12345",
	})
	if err != nil {
		t.Fatalf("expected valid cact- action_id to succeed, got err=%v", err)
	}
	m := res.(map[string]interface{})
	if m["status"] != "waiting_event" || m["pipeline_id"] == "" {
		t.Fatalf("unexpected pipeline response: %+v", m)
	}
}
