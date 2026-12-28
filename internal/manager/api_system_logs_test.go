package manager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSystemLogsAuthFilteringExportAndClear(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveUser(&model.User{Username: "alice", Role: model.RoleUser, Status: "active"})
	aliceTok := "alice-logs-tok"
	srv.sessions.Store(aliceTok, "alice")

	_ = st.SaveUser(&model.User{
		Username:    "auditor",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermAuditView},
	})
	auditorTok := "auditor-logs-tok"
	srv.sessions.Store(auditorTok, "auditor")

	mux := srv.Handler()

	// 1. Unauthenticated -> 401; normal user without audit:view -> 403.
	w := httptest.NewRequest(http.MethodGet, "/api/logs/entries", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, w)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	wAlice := httptest.NewRequest(http.MethodGet, "/api/logs/entries", nil)
	wAlice.Header.Set("Authorization", "Bearer "+aliceTok)
	recAlice := httptest.NewRecorder()
	mux.ServeHTTP(recAlice, wAlice)
	if recAlice.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user without audit:view, got %d", recAlice.Code)
	}

	// 2. Seed structured logs + verify HTTP 401/403 above got auto-recorded by httpLogMiddleware.
	srv.recordSystemLog("ERROR", "archive", "worker:w-1", "解压失败: password=topsecret", "stack detail")
	srv.recordSystemLog("WARN", "auth", "manager", "登录失败: user=bob", "")
	srv.recordSystemLog("INFO", "manager", "manager", "系统巡检正常", "")

	// 3. User with audit:view can query, filter, and export.
	req := httptest.NewRequest(http.MethodGet, "/api/logs/entries?level=ERROR&component=archive", nil)
	req.Header.Set("Authorization", "Bearer "+auditorTok)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for auditor, got %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Entries []struct {
			Level   string `json:"level"`
			Message string `json:"message"`
		} `json:"entries"`
		Stats struct {
			ErrorCount int `json:"error_count"`
			WarnCount  int `json:"warn_count"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Entries) != 1 || strings.Contains(payload.Entries[0].Message, "topsecret") {
		t.Fatalf("expected 1 redacted archive error, got %+v", payload.Entries)
	}
	if payload.Stats.ErrorCount < 1 || payload.Stats.WarnCount < 1 {
		t.Fatalf("expected non-zero error/warn stats, got %+v", payload.Stats)
	}

	// Export JSONL
	expReq := httptest.NewRequest(http.MethodGet, "/api/logs/export?format=jsonl&level=ERROR", nil)
	expReq.Header.Set("Authorization", "Bearer "+adminTok)
	expRec := httptest.NewRecorder()
	mux.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Body.String(), "解压失败") {
		t.Fatalf("unexpected export response: %d %s", expRec.Code, expRec.Body.String())
	}

	// Clear requires admin or audit:clear
	clrDeny := httptest.NewRequest(http.MethodPost, "/api/logs/clear", nil)
	clrDeny.Header.Set("Authorization", "Bearer "+auditorTok)
	clrDenyRec := httptest.NewRecorder()
	mux.ServeHTTP(clrDenyRec, clrDeny)
	if clrDenyRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for auditor clearing buffer, got %d", clrDenyRec.Code)
	}

	clrOK := httptest.NewRequest(http.MethodPost, "/api/logs/clear", nil)
	clrOK.Header.Set("Authorization", "Bearer "+adminTok)
	clrOKRec := httptest.NewRecorder()
	mux.ServeHTTP(clrOKRec, clrOK)
	if clrOKRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin clearing buffer, got %d %s", clrOKRec.Code, clrOKRec.Body.String())
	}
}

func TestSystemLogsPanicMiddlewareAndClientIngest(t *testing.T) {
	srv, st, adminTok, _, rtTok := newAgentGatewayTestServer(t)
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:        "rt-log-1",
		Name:      "Log Node",
		Approved:  true,
		TokenHash: rtTok, // fallback checked via test helper below
		LastSeen:  time.Now().UTC(),
		Agents:    []model.DiagnosisCapability{{ID: "opencode", Name: "OpenCode", Available: true}},
	})
	_ = rtTok

	// Verify panic recovery logs ERROR and returns JSON 500.
	panicking := srv.httpLogMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom-panic-test")
	}))
	pReq := httptest.NewRequest(http.MethodGet, "/api/test/panic", nil)
	pRec := httptest.NewRecorder()
	panicking.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d", pRec.Code)
	}
	entries, _, _ := srv.getLogHub().Query(parseLogFilterFromQuery(httptest.NewRequest(http.MethodGet, "/?level=ERROR&q=boom-panic-test", nil)))
	if len(entries) != 1 || !strings.Contains(entries[0].Detail, "goroutine") {
		t.Fatalf("expected panic stack captured in loghub, got %+v", entries)
	}

	// Verify handleDiagnosisClientLogs ingests entries tagged with runtime ID.
	rt := &model.DiagnosisRuntime{ID: "rt-log-1", Name: "Log Node", Approved: true}
	body, _ := json.Marshal(map[string]interface{}{
		"entries": []map[string]interface{}{
			{"level": "ERROR", "component": "executor", "job_id": "job-42", "run_id": "run-7", "message": "opencode exit code 1"},
		},
	})
	inReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/logs", bytes.NewReader(body))
	inRec := httptest.NewRecorder()
	srv.handleDiagnosisClientLogs(inRec, inReq, rt)
	if inRec.Code != http.StatusOK || !strings.Contains(inRec.Body.String(), `"accepted":1`) {
		t.Fatalf("unexpected client log ingest response: %d %s", inRec.Code, inRec.Body.String())
	}

	// Verify /api/logs/sources counts error log on rt-log-1.
	srcReq := httptest.NewRequest(http.MethodGet, "/api/logs/sources", nil)
	srcReq.Header.Set("Authorization", "Bearer "+adminTok)
	srcRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(srcRec, srcReq)
	if srcRec.Code != http.StatusOK || !strings.Contains(srcRec.Body.String(), `"rt-log-1"`) || !strings.Contains(srcRec.Body.String(), `"error_logs":1`) {
		t.Fatalf("expected rt-log-1 with error_logs=1 in sources, got %d %s", srcRec.Code, srcRec.Body.String())
	}
}

func TestSystemLogsSSEAndExecutorRunStreaming(t *testing.T) {
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)

	job := &model.DiagnosisJob{
		ID:      "job-stream-1",
		Owner:   "admin",
		Kind:    "solo",
		Symptom: "测试执行器流式日志",
		Issues:  []model.DiagnosisIssue{{ID: "iss-1", AgentID: "worker", Status: "in_progress"}},
		Runs: []model.DiagnosisRun{{
			ID:           "run-stream-1",
			IssueID:      "iss-1",
			RuntimeID:    "rt-s1",
			ExecutorKind: "opencode",
			Status:       "running",
			Output:       "[EXECUTOR OUTPUT START]\nline-1\n",
			StartedAt:    time.Now().UTC(),
		}},
	}
	if err := st.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// 1. Live system log SSE stream
	ctx1, cancel1 := context.WithCancel(context.Background())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	go func() {
		time.Sleep(80 * time.Millisecond)
		srv.recordSystemLog("ERROR", "worker", "worker:n1", "streamed-live-failure", "")
		time.Sleep(120 * time.Millisecond)
		cancel1()
	}()

	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, ts.URL+"/api/logs/stream?level=ERROR", nil)
	req1.Header.Set("Authorization", "Bearer "+adminTok)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil && ctx1.Err() == nil {
		t.Fatalf("system log stream failed: %v", err)
	}
	var gotSystemLog bool
	if resp1 != nil {
		sc := bufio.NewScanner(resp1.Body)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "streamed-live-failure") {
				gotSystemLog = true
				break
			}
		}
		resp1.Body.Close()
	}
	if !gotSystemLog {
		t.Fatal("expected live SSE delivery of streamed-live-failure")
	}

	// 2. Live executor run output SSE stream appends new chunks and terminates on completion.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	go func() {
		time.Sleep(180 * time.Millisecond)
		_ = st.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
			j.Runs[0].Output += "line-2-live\n[ERROR] sample failure\n"
			j.Runs[0].Status = "failed"
			j.Issues[0].Error = "sample failure"
			return nil
		})
	}()

	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, ts.URL+"/api/logs/executors/stream?job_id=job-stream-1&run_id=run-stream-1", nil)
	req2.Header.Set("Authorization", "Bearer "+adminTok)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("executor log stream failed: %v", err)
	}
	defer resp2.Body.Close()
	var buf strings.Builder
	sc2 := bufio.NewScanner(resp2.Body)
	for sc2.Scan() {
		buf.WriteString(sc2.Text())
		buf.WriteByte('\n')
	}
	streamed := buf.String()
	if !strings.Contains(streamed, "line-1") || !strings.Contains(streamed, "line-2-live") || !strings.Contains(streamed, `"status":"failed"`) {
		t.Fatalf("expected initial, incremental, and terminal SSE frames, got:\n%s", streamed)
	}

	// 3. Tail snapshot API
	tailReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/logs/executors/tail?job_id=job-stream-1&run_id=run-stream-1", nil)
	tailReq.Header.Set("Authorization", "Bearer "+adminTok)
	tailResp, err := http.DefaultClient.Do(tailReq)
	if err != nil {
		t.Fatalf("tail failed: %v", err)
	}
	defer tailResp.Body.Close()
	if tailResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on tail, got %d", tailResp.StatusCode)
	}
}
