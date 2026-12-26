package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupExecutorTestManager(t *testing.T) (*Server, *store.Store, string, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "admin-exec-test-tok"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	viewerToken := "viewer-exec-test-tok"
	srv.sessions.Store(viewerToken, "viewer")
	_ = st.SaveUser(&model.User{Username: "viewer", Role: model.RoleUser, Status: "active"})

	rawClientTok := "client-exec-test-tok"
	h := sha256.Sum256([]byte(rawClientTok))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:        "rt-exec-test-1",
		Name:      "node-exec-test-1",
		Approved:  true,
		TokenHash: hex.EncodeToString(h[:]),
		LastSeen:  time.Now().UTC(),
		HostCapability: &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1", "executor_test_v1"},
		},
		Agents: []model.DiagnosisCapability{
			{
				ID:        "claude-main",
				Name:      "Claude Main",
				Kind:      "claude",
				Available: true,
				Config: &model.ExecutorConfigSnapshot{
					Command:   "claude",
					InputMode: "prompt_stdin",
				},
			},
		},
	})
	return srv, st, "Bearer " + adminToken, "Bearer " + viewerToken, "Bearer " + rawClientTok
}

func doJSONReq(srv *Server, method, path, auth string, body interface{}) *httptest.ResponseRecorder {
	var r *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		r = bytes.NewReader(data)
	} else {
		r = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, r)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func TestRuntimeExecutorTestAPI_EndToEndAndRBAC(t *testing.T) {
	srv, st, adminAuth, viewerAuth, clientAuth := setupExecutorTestManager(t)

	// 1. Preconditions: viewer cannot trigger test (403).
	wForbidden := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test", viewerAuth, map[string]interface{}{})
	if wForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer POST /test, got %d (%s)", wForbidden.Code, wForbidden.Body.String())
	}

	// Non-existent executor returns 404.
	wMissing := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/missing/test", adminAuth, map[string]interface{}{})
	if wMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing executor, got %d (%s)", wMissing.Code, wMissing.Body.String())
	}

	// Legacy client without executor_test_v1 returns 400.
	legacyTok := "legacy-client-tok"
	lh := sha256.Sum256([]byte(legacyTok))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:        "rt-legacy",
		Name:      "legacy-node",
		Approved:  true,
		TokenHash: hex.EncodeToString(lh[:]),
		LastSeen:  time.Now().UTC(),
		HostCapability: &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
		},
		Agents: []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true}},
	})
	wLegacy := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-legacy/executors/api/test", adminAuth, map[string]interface{}{})
	if wLegacy.Code != http.StatusBadRequest || !strings.Contains(wLegacy.Body.String(), "executor_test_v1") {
		t.Fatalf("expected 400 for legacy client, got %d (%s)", wLegacy.Code, wLegacy.Body.String())
	}

	// Offline runtime returns 400.
	offTok := "offline-client-tok"
	oh := sha256.Sum256([]byte(offTok))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:        "rt-offline",
		Name:      "offline-node",
		Approved:  true,
		TokenHash: hex.EncodeToString(oh[:]),
		LastSeen:  time.Now().UTC().Add(-5 * time.Minute),
		Agents:    []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true}},
	})
	wOffline := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-offline/executors/api/test", adminAuth, map[string]interface{}{})
	if wOffline.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for offline runtime, got %d (%s)", wOffline.Code, wOffline.Body.String())
	}

	// Unapproved runtime returns 400.
	unappTok := "unapproved-client-tok"
	uh := sha256.Sum256([]byte(unappTok))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:        "rt-unapproved",
		Name:      "unapproved-node",
		Approved:  false,
		TokenHash: hex.EncodeToString(uh[:]),
		LastSeen:  time.Now().UTC(),
		Agents:    []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true}},
	})
	wUnapp := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-unapproved/executors/api/test", adminAuth, map[string]interface{}{})
	if wUnapp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unapproved runtime, got %d (%s)", wUnapp.Code, wUnapp.Body.String())
	}

	// 2. Subscribe to SSE control stream to verify push delivery.
	ctrlCh, unsub := srv.subscribeRuntimeControl("rt-exec-test-1")
	defer unsub()

	// 3. Admin triggers executor test.
	wStart := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test", adminAuth, map[string]interface{}{
		"prompt":      "hello probe",
		"timeout_sec": 30,
	})
	if wStart.Code != http.StatusOK {
		t.Fatalf("expected 200 starting test, got %d (%s)", wStart.Code, wStart.Body.String())
	}
	var startResp struct {
		Status    string                          `json:"status"`
		RequestID string                          `json:"request_id"`
		Test      model.RuntimeExecutorTestResult `json:"test"`
	}
	if err := json.Unmarshal(wStart.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if startResp.RequestID == "" || startResp.Status != "queued" {
		t.Fatalf("unexpected start response: %+v", startResp)
	}

	select {
	case ev := <-ctrlCh:
		if ev.Type != "executor.test" || ev.RequestID != startResp.RequestID || ev.ExecutorID != "claude-main" {
			t.Fatalf("unexpected SSE event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected executor.test SSE event")
	}

	// Duplicate concurrent test returns 409 Conflict.
	wDup := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test", adminAuth, map[string]interface{}{})
	if wDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate active test, got %d (%s)", wDup.Code, wDup.Body.String())
	}

	// 4. Client claim response carries X-Has-Executor-Test fallback header.
	wClaimHint := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/claim", clientAuth, map[string]interface{}{})
	if wClaimHint.Code != http.StatusOK || wClaimHint.Header().Get("X-Has-Executor-Test") != "true" {
		t.Fatalf("expected X-Has-Executor-Test=true on claim, got code=%d header=%q", wClaimHint.Code, wClaimHint.Header().Get("X-Has-Executor-Test"))
	}

	// 5. Client claims executor test.
	wTestClaim := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-claim", clientAuth, map[string]interface{}{})
	if wTestClaim.Code != http.StatusOK {
		t.Fatalf("executor-test-claim failed: %d (%s)", wTestClaim.Code, wTestClaim.Body.String())
	}
	var claimedReq model.RuntimeExecutorTestRequest
	if err := json.Unmarshal(wTestClaim.Body.Bytes(), &claimedReq); err != nil {
		t.Fatalf("decode claimed request: %v", err)
	}
	if claimedReq.RequestID != startResp.RequestID || claimedReq.Prompt != "hello probe" || claimedReq.TimeoutSec != 30 {
		t.Fatalf("unexpected claimed request: %+v", claimedReq)
	}

	// 6. Client streams chunk; viewer can GET live status.
	wChunk := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-chunk", clientAuth, map[string]string{
		"request_id": startResp.RequestID,
		"chunk":      "connecting...\n",
	})
	if wChunk.Code != http.StatusOK {
		t.Fatalf("executor-test-chunk failed: %d (%s)", wChunk.Code, wChunk.Body.String())
	}
	wGetLive := doJSONReq(srv, http.MethodGet, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test/"+startResp.RequestID, viewerAuth, nil)
	if wGetLive.Code != http.StatusOK {
		t.Fatalf("viewer GET test status failed: %d (%s)", wGetLive.Code, wGetLive.Body.String())
	}
	var liveResp struct {
		Test model.RuntimeExecutorTestResult `json:"test"`
	}
	_ = json.Unmarshal(wGetLive.Body.Bytes(), &liveResp)
	if liveResp.Test.Status != "running" || !strings.Contains(liveResp.Test.LiveOutput, "connecting...") {
		t.Fatalf("expected running live output, got %+v", liveResp.Test)
	}

	// 7. Client submits final passed report with refreshed agent manifest.
	wReport := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-report", clientAuth, model.RuntimeExecutorTestResult{
		RequestID:  startResp.RequestID,
		ExecutorID: "claude-main",
		Kind:       "claude",
		Status:     "passed",
		Success:    true,
		Response:   "ready!",
		DurationMs: 420,
		Agents: []model.DiagnosisCapability{
			{
				ID:        "claude-main",
				Name:      "Claude Main",
				Kind:      "claude",
				Available: true,
				Version:   "2.0.1",
				Config:    &model.ExecutorConfigSnapshot{Command: "claude", InputMode: "prompt_stdin"},
			},
		},
	})
	if wReport.Code != http.StatusOK {
		t.Fatalf("executor-test-report failed: %d (%s)", wReport.Code, wReport.Body.String())
	}

	// 8. GET executor details returns persisted last_test_result and updated executor version.
	wDetail := doJSONReq(srv, http.MethodGet, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main", viewerAuth, nil)
	if wDetail.Code != http.StatusOK {
		t.Fatalf("GET executor detail failed: %d (%s)", wDetail.Code, wDetail.Body.String())
	}
	var detailResp struct {
		SupportsExecutorTest bool                             `json:"supports_executor_test"`
		ActiveTest           *model.RuntimeExecutorTestResult `json:"active_test"`
		LastTestResult       *model.RuntimeExecutorTestResult `json:"last_test_result"`
		Executor             model.DiagnosisCapability        `json:"executor"`
	}
	_ = json.Unmarshal(wDetail.Body.Bytes(), &detailResp)
	if !detailResp.SupportsExecutorTest {
		t.Fatal("expected supports_executor_test=true")
	}
	if detailResp.ActiveTest != nil {
		t.Fatalf("expected active_test=nil after completion, got %+v", detailResp.ActiveTest)
	}
	if detailResp.LastTestResult == nil || detailResp.LastTestResult.Status != "passed" || detailResp.LastTestResult.Response != "ready!" {
		t.Fatalf("unexpected last_test_result: %+v", detailResp.LastTestResult)
	}
	if detailResp.Executor.Version != "2.0.1" {
		t.Fatalf("expected refreshed executor version 2.0.1, got %q", detailResp.Executor.Version)
	}
}

func TestRuntimeExecutorTestAPI_CancelFlow(t *testing.T) {
	srv, _, adminAuth, viewerAuth, clientAuth := setupExecutorTestManager(t)
	ctrlCh, unsub := srv.subscribeRuntimeControl("rt-exec-test-1")
	defer unsub()

	wStart := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test", adminAuth, map[string]interface{}{})
	if wStart.Code != http.StatusOK {
		t.Fatalf("start test failed: %d (%s)", wStart.Code, wStart.Body.String())
	}
	var startResp struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(wStart.Body.Bytes(), &startResp)
	<-ctrlCh // consume executor.test

	// Claim so status is running.
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-claim", clientAuth, map[string]interface{}{})

	// Viewer cannot cancel (403).
	wViewerCancel := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test/"+startResp.RequestID+"/cancel", viewerAuth, nil)
	if wViewerCancel.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer cancel, got %d", wViewerCancel.Code)
	}

	// Admin cancels test.
	wCancel := doJSONReq(srv, http.MethodPost, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test/"+startResp.RequestID+"/cancel", adminAuth, nil)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d (%s)", wCancel.Code, wCancel.Body.String())
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ctrlCh:
			if ev.Type == "task.available" {
				continue
			}
			if ev.Type != "executor.test.cancel" || ev.RequestID != startResp.RequestID {
				t.Fatalf("unexpected cancel SSE event: %+v", ev)
			}
			goto gotCancelEvent
		case <-deadline:
			t.Fatal("expected executor.test.cancel SSE event")
		}
	}
gotCancelEvent:

	// Subsequent chunk upload returns 409 so client stops immediately.
	wChunk := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-chunk", clientAuth, map[string]string{
		"request_id": startResp.RequestID,
		"chunk":      "late chunk",
	})
	if wChunk.Code != http.StatusConflict {
		t.Fatalf("expected 409 on chunk after cancel, got %d (%s)", wChunk.Code, wChunk.Body.String())
	}

	// Late failed report must not overwrite canceled status.
	wReport := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/executor-test-report", clientAuth, model.RuntimeExecutorTestResult{
		RequestID:  startResp.RequestID,
		ExecutorID: "claude-main",
		Status:     "failed",
		Error:      "context canceled",
	})
	if wReport.Code != http.StatusOK {
		t.Fatalf("report failed: %d", wReport.Code)
	}

	wGet := doJSONReq(srv, http.MethodGet, "/api/diagnosis/runtimes/rt-exec-test-1/executors/claude-main/test/"+startResp.RequestID, adminAuth, nil)
	var getResp struct {
		Test model.RuntimeExecutorTestResult `json:"test"`
	}
	_ = json.Unmarshal(wGet.Body.Bytes(), &getResp)
	if getResp.Test.Status != "canceled" {
		t.Fatalf("expected canceled status preserved, got %+v", getResp.Test)
	}
}
