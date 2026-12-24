package manager

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func newAgentGatewayTestServer(t *testing.T) (*Server, *store.Store, string, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "pass123"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminTok := "agent-admin-tok"
	srv.sessions.Store(adminTok, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	guestTok := "agent-guest-tok"
	srv.sessions.Store(guestTok, "guest")
	_ = st.SaveUser(&model.User{Username: "guest", Role: "guest", Status: "active"})

	// Scoped service token: only archive:view (no search:query or diff:view).
	plainScoped := "dlat_scoped_readonly_token_001"
	sum := sha256.Sum256([]byte(plainScoped))
	tokRec := &model.APIToken{
		ID:          "tok-scoped-1",
		Name:        "readonly-bot",
		TokenHash:   hex.EncodeToString(sum[:]),
		TokenPrefix: "dlat_scop...001",
		Permissions: []string{model.PermArchiveView},
		Status:      "active",
		CreatedAt:   time.Now().UTC(),
		CreatedBy:   "admin",
	}
	if err := st.SaveAPIToken(tokRec); err != nil {
		t.Fatal(err)
	}
	srv.apiTokens.Store(tokRec.TokenHash, tokRec)

	_ = st.SaveDiagnosisConfig(model.DiagnosisConfig{
		SREAgentID: "lead",
		Agents: []model.DiagnosisAgent{
			{ID: "lead", Name: "Lead", Instructions: "lead", Executor: "builtin"},
			{ID: "worker", Name: "Worker", Instructions: "work", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-1", Name: "Storage Squad", LeaderAgentID: "lead", MemberIDs: []string{"lead", "worker"}},
		},
	})

	// Seed two ready archives for search, line read, time read, and baseline diff.
	arcADir := filepath.Join(tmpDir, "arc-a")
	arcBDir := filepath.Join(tmpDir, "arc-b")
	if err := os.MkdirAll(arcADir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(arcBDir, 0755); err != nil {
		t.Fatal(err)
	}
	logA := "2026-12-24 09:00:00 INFO cluster healthy\n2026-12-24 09:00:10 INFO heartbeat ok\n"
	logB := "2026-12-24 10:00:00 INFO cluster booting\n2026-12-24 10:00:05 ERROR disk write timeout on nvme0\n2026-12-24 10:00:10 CRITICAL quorum lost\n"
	if err := os.WriteFile(filepath.Join(arcADir, "sys.log"), []byte(logA), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(arcBDir, "sys.log"), []byte(logB), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(arcBDir, "sys.log.lidx"), []byte("secret index"), 0644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-a", UserID: "admin", Username: "admin", Filename: "baseline.tar.gz", Status: "ready",
		ExtractPath: arcADir, FileCount: 1, TotalLines: 2, Tags: []string{"baseline"}, UploadTime: now.Add(-time.Hour),
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID: "arc-b", UserID: "admin", Username: "admin", Filename: "fault.tar.gz", Status: "ready",
		ExtractPath: arcBDir, FileCount: 1, TotalLines: 3, HasReport: true, Tags: []string{"fault", "prod"}, UploadTime: now,
	})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID: "arc-b", ArchiveName: "fault.tar.gz", Status: "completed", TotalEvents: 2, HealthScore: 30,
		SummaryText:     "Quorum lost after disk write timeout",
		SeveritySummary: map[string]int{"ERROR": 1, "CRITICAL": 1},
		Events: []model.DiagnosisEvent{
			{ID: "e1", ArchiveID: "arc-b", RuleName: "Disk Timeout", Severity: "ERROR", FilePath: "sys.log", LineNumber: 2, MatchedContent: "disk write timeout"},
			{ID: "e2", ArchiveID: "arc-b", RuleName: "Quorum Lost", Severity: "CRITICAL", FilePath: "sys.log", LineNumber: 3, MatchedContent: "quorum lost"},
		},
		AnalyzedAt: now,
	})
	return srv, st, adminTok, guestTok, plainScoped
}

func doAgentReq(srv *Server, method, path, token string, headers map[string]string, body interface{}) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestAgentCardAndOpenAPIDiscovery(t *testing.T) {
	srv, _, adminTok, _, _ := newAgentGatewayTestServer(t)

	// Unauthenticated A2A card returns safe static metadata without exposing internal squads.
	for _, path := range []string{"/.well-known/agent.json", "/.well-known/agent-card.json"} {
		w := doAgentReq(srv, http.MethodGet, path, "", nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.Contains(body, "/api/mcp") || !strings.Contains(body, "/api/agent/openapi.json") || !strings.Contains(body, "/api/agent/v1") {
			t.Fatalf("agent card missing protocol links: %s", body)
		}
		if strings.Contains(body, "squad:sq-1") {
			t.Fatalf("unauthenticated agent card must not leak private squad IDs: %s", body)
		}
	}

	// Authenticated A2A card enriches visible squads and agents into skills.
	authCard := doAgentReq(srv, http.MethodGet, "/.well-known/agent.json", adminTok, nil, nil)
	if authCard.Code != http.StatusOK || !strings.Contains(authCard.Body.String(), "squad:sq-1") || !strings.Contains(authCard.Body.String(), "agent:worker") {
		t.Fatalf("authenticated agent card should include visible squads and agents: %s", authCard.Body.String())
	}

	// OpenAPI 3.1.0 schema.
	oa := doAgentReq(srv, http.MethodGet, "/api/agent/openapi.json", "", nil, nil)
	if oa.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/openapi.json failed: %d", oa.Code)
	}
	var spec map[string]interface{}
	if err := json.Unmarshal(oa.Body.Bytes(), &spec); err != nil {
		t.Fatalf("invalid OpenAPI JSON: %v", err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("expected openapi 3.1.0, got %v", spec["openapi"])
	}
	paths, _ := spec["paths"].(map[string]interface{})
	for _, p := range []string{
		"/api/agent/v1/capabilities",
		"/api/agent/v1/health",
		"/api/agent/v1/archives",
		"/api/agent/v1/archives/{id}/search",
		"/api/agent/v1/archives/diff",
		"/api/agent/v1/logkb/search",
		"/api/agent/v1/tasks",
		"/api/agent/v1/tasks/{id}/result",
		"/api/agent/v1/tasks/{id}/wait",
	} {
		if _, ok := paths[p]; !ok {
			t.Fatalf("OpenAPI spec missing path %s", p)
		}
	}
}

func TestAgentV1AuthRBACAndLogTools(t *testing.T) {
	srv, _, adminTok, guestTok, scopedTok := newAgentGatewayTestServer(t)

	// Auth guards.
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/health", "", nil, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth, got %d", w.Code)
	}
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/health?token="+adminTok, "", nil, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 query token forbidden, got %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/health", guestTok, nil, nil); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 guest, got %d", w.Code)
	}

	// Scoped service token: allowed archive view, forbidden search:query & diff:view.
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/archives", scopedTok, nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "arc-b") {
		t.Fatalf("scoped token should list archives, got %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/search", scopedTok, nil, map[string]any{"keyword": "quorum"}); w.Code != http.StatusForbidden {
		t.Fatalf("scoped token without search:query must get 403, got %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/diff", scopedTok, nil, map[string]any{"archive_id_a": "arc-a", "archive_id_b": "arc-b"}); w.Code != http.StatusForbidden {
		t.Fatalf("scoped token without diff:view must get 403, got %d %s", w.Code, w.Body.String())
	}

	// Capabilities & health.
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/capabilities", adminTok, nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), config.DisplayVersion()) {
		t.Fatalf("capabilities failed: %d %s", w.Code, w.Body.String())
	}

	// Direct log tools.
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/archives/arc-b", adminTok, nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Quorum lost") {
		t.Fatalf("get archive failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/archives/arc-b/files?pattern=*.log", adminTok, nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "sys.log") {
		t.Fatalf("list files failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodGet, "/api/agent/v1/archives/arc-b/report?severity=CRITICAL", adminTok, nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Quorum Lost") {
		t.Fatalf("get report failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/search", adminTok, nil, map[string]any{"keyword": "nvme0", "limit": 10}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "disk write timeout") {
		t.Fatalf("search logs failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/read-lines", adminTok, nil, map[string]any{"path": "sys.log", "start_line": 2, "limit": 2}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "quorum lost") {
		t.Fatalf("read-lines failed: %d %s", w.Code, w.Body.String())
	}
	// Traversal and internal index rejection.
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/read-lines", adminTok, nil, map[string]any{"path": "../arc-a/sys.log"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 path traversal, got %d", w.Code)
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/read-lines", adminTok, nil, map[string]any{"path": "sys.log.lidx"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 internal index, got %d", w.Code)
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/arc-b/read-by-time", adminTok, nil, map[string]any{"path": "sys.log", "timestamp": "2026-12-24 10:00:05", "window_sec": 5}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "disk write timeout") {
		t.Fatalf("read-by-time failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/archives/diff", adminTok, nil, map[string]any{"archive_id_a": "arc-a", "archive_id_b": "arc-b"}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "arc-b") {
		t.Fatalf("diff failed: %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/logkb/search", adminTok, nil, map[string]any{"query": "quorum lost"}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"hits":`) {
		t.Fatalf("logkb search failed: %d %s", w.Code, w.Body.String())
	}
}

func TestAgentV1AsyncLifecycleIdempotencyAndWebhook(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)

	type callbackEvent struct {
		Event     string
		Signature string
		Body      []byte
	}
	cbCh := make(chan callbackEvent, 4)
	webhookSecret := "top-secret-hmac-key"
	cbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cbCh <- callbackEvent{
			Event:     r.Header.Get("X-Analyzer-Event"),
			Signature: r.Header.Get("X-Analyzer-Signature"),
			Body:      body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cbServer.Close()

	// Create task with Idempotency-Key header and webhook callback.
	createW1 := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks", adminTok, map[string]string{"Idempotency-Key": "idem-v1-123"}, map[string]any{
		"kind":            "squad",
		"squad_id":        "sq-1",
		"archive_id":      "arc-b",
		"title":           "Investigate quorum loss",
		"description":     "Analyze fault archive",
		"callback_url":    cbServer.URL,
		"callback_secret": webhookSecret,
	})
	if createW1.Code != http.StatusCreated {
		t.Fatalf("expected 201 created, got %d %s", createW1.Code, createW1.Body.String())
	}
	if strings.Contains(createW1.Body.String(), webhookSecret) {
		t.Fatalf("callback_secret must be scrubbed from create response: %s", createW1.Body.String())
	}
	var createResp1 struct {
		JobID            string `json:"job_id"`
		IdempotentReplay bool   `json:"idempotent_replay"`
	}
	_ = json.Unmarshal(createW1.Body.Bytes(), &createResp1)
	if createResp1.JobID == "" || createResp1.IdempotentReplay {
		t.Fatalf("unexpected create response 1: %+v", createResp1)
	}

	// Duplicate submission with same Idempotency-Key returns 200 replay with same job_id.
	createW2 := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks", adminTok, map[string]string{"Idempotency-Key": "idem-v1-123"}, map[string]any{
		"kind":     "squad",
		"squad_id": "sq-1",
		"title":    "Duplicate ignored",
	})
	if createW2.Code != http.StatusOK {
		t.Fatalf("expected 200 replay, got %d %s", createW2.Code, createW2.Body.String())
	}
	var createResp2 struct {
		JobID            string `json:"job_id"`
		IdempotentReplay bool   `json:"idempotent_replay"`
	}
	_ = json.Unmarshal(createW2.Body.Bytes(), &createResp2)
	if createResp2.JobID != createResp1.JobID || !createResp2.IdempotentReplay {
		t.Fatalf("expected replay of %s, got %+v", createResp1.JobID, createResp2)
	}

	// GET task scrubs callback_secret.
	getW := doAgentReq(srv, http.MethodGet, "/api/agent/v1/tasks/"+createResp1.JobID, adminTok, nil, nil)
	if getW.Code != http.StatusOK || strings.Contains(getW.Body.String(), webhookSecret) {
		t.Fatalf("GET task failed or leaked secret: %d %s", getW.Code, getW.Body.String())
	}

	// Simulate async job completion while long-poll wait is active.
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = st.UpdateDiagnosis(createResp1.JobID, func(j *model.DiagnosisJob) error {
			j.Issues[0].Status = "done"
			j.Issues[0].Phase = "completed"
			j.Issues[0].Result = &model.DiagnosisFinding{
				Summary:            "NVMe timeout triggered quorum loss",
				Verdict:            "supported",
				RootCauseComponent: "nvme0",
				Report:             strings.Repeat("R", 500),
			}
			return nil
		})
		if updated, err := st.GetDiagnosis(createResp1.JobID); err == nil {
			srv.onDiagnosisJobStateUpdated("in_progress", updated, nil)
		}
	}()

	waitW := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks/"+createResp1.JobID+"/wait", adminTok, nil, map[string]any{"timeout_sec": 5})
	if waitW.Code != http.StatusOK || !strings.Contains(waitW.Body.String(), `"completed":true`) || !strings.Contains(waitW.Body.String(), "nvme0") {
		t.Fatalf("wait failed: %d %s", waitW.Code, waitW.Body.String())
	}

	// GET result respects max_report_chars truncation.
	resW := doAgentReq(srv, http.MethodGet, "/api/agent/v1/tasks/"+createResp1.JobID+"/result?max_report_chars=100", adminTok, nil, nil)
	if resW.Code != http.StatusOK || !strings.Contains(resW.Body.String(), `"report_truncated":true`) {
		t.Fatalf("result truncation check failed: %d %s", resW.Code, resW.Body.String())
	}

	// Verify HMAC-SHA256 webhook callback arrived with valid signature.
	select {
	case ev := <-cbCh:
		if ev.Event != "job.done" {
			t.Fatalf("expected X-Analyzer-Event job.done, got %q", ev.Event)
		}
		mac := hmac.New(sha256.New, []byte(webhookSecret))
		_, _ = mac.Write(ev.Body)
		expectedSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if ev.Signature != expectedSig {
			t.Fatalf("invalid webhook signature: got %q want %q", ev.Signature, expectedSig)
		}
		if !strings.Contains(string(ev.Body), createResp1.JobID) {
			t.Fatalf("webhook body missing job ID: %s", string(ev.Body))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for webhook callback")
	}

	// Solo task create -> complete turn 1 -> send follow-up turn -> cancel (triggers cancelled webhook).
	soloCreate := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks", adminTok, nil, map[string]any{
		"kind":            "solo",
		"agent_id":        "worker",
		"title":           "Solo follow-up test",
		"callback_url":    cbServer.URL,
		"callback_secret": webhookSecret,
	})
	var soloResp struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(soloCreate.Body.Bytes(), &soloResp)
	_ = st.UpdateDiagnosis(soloResp.JobID, func(j *model.DiagnosisJob) error {
		for i := range j.Issues {
			j.Issues[i].Status = "done"
		}
		if len(j.SoloTurns) > 0 {
			j.SoloTurns[0].Status = "done"
		}
		return nil
	})
	turnW := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks/"+soloResp.JobID+"/turns", adminTok, nil, map[string]any{"message": "Check smartctl logs"})
	if turnW.Code != http.StatusOK || !strings.Contains(turnW.Body.String(), "Check smartctl logs") {
		t.Fatalf("solo turn failed: %d %s", turnW.Code, turnW.Body.String())
	}
	cancelW := doAgentReq(srv, http.MethodPost, "/api/agent/v1/tasks/"+soloResp.JobID+"/cancel", adminTok, nil, nil)
	if cancelW.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d %s", cancelW.Code, cancelW.Body.String())
	}
	select {
	case ev := <-cbCh:
		if ev.Event != "job.cancelled" {
			t.Fatalf("expected job.cancelled webhook, got %q", ev.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for cancelled webhook callback")
	}
}
