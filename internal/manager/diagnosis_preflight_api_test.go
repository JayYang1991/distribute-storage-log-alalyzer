package manager

import (
	"dist-log-analyzer/internal/ai"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisPreflightAPI_EndpointAndJobEnforcement(t *testing.T) {
	srv, _ := diagnosisServer(t)

	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-builtin",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-builtin", Name: "SRE Leader", Executor: "builtin", Instructions: "SRE triage and synthesize root cause"},
			{ID: "storage-remote", Name: "Storage Expert", Executor: "remote", RuntimeIDs: []string{"rt-offline"}, Instructions: "Analyze storage anomalies"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "storage-remote"},
		},
	}
	_ = srv.store.SaveDiagnosisConfig(cfg)
	_ = srv.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:       "rt-offline",
		Approved: true,
		LastSeen: now.Add(-400 * time.Second), // offline
	})

	// 1. Test POST /api/diagnosis/preflight
	wPf := diagnosisRequest(srv, http.MethodPost, "preflight", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    "storage 磁盘写入异常，客户端写超时",
	})

	if wPf.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from preflight, got: %d (%s)", wPf.Code, wPf.Body.String())
	}
	var pfResp struct {
		Ready        bool `json:"ready"`
		HasOffline   bool `json:"has_offline"`
		OfflineCount int  `json:"offline_count"`
	}
	_ = json.Unmarshal(wPf.Body.Bytes(), &pfResp)
	if pfResp.Ready {
		t.Fatalf("expected preflight ready=false since storage agent is offline, got: %+v", pfResp)
	}
	if !pfResp.HasOffline || pfResp.OfflineCount != 1 {
		t.Fatalf("expected 1 offline agent, got: %+v", pfResp)
	}

	// 2. Test POST /api/diagnosis/jobs without force -> must fail with 409 Conflict
	wJob := diagnosisRequest(srv, http.MethodPost, "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    "storage 磁盘写入异常，客户端写超时",
		"force":      false,
	})

	if wJob.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict without force, got: %d (%s)", wJob.Code, wJob.Body.String())
	}

	// 3. Test POST /api/diagnosis/jobs with force: true -> must succeed with 201 Created
	wForce := diagnosisRequest(srv, http.MethodPost, "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    "storage 磁盘写入异常，客户端写超时",
		"force":      true,
	})

	if wForce.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created with force=true, got: %d (%s)", wForce.Code, wForce.Body.String())
	}

	var createdJob model.DiagnosisJob
	_ = json.Unmarshal(wForce.Body.Bytes(), &createdJob)
	if len(createdJob.Problems) == 0 {
		t.Fatalf("expected immediate problem record for offline agent, got: %+v", createdJob.Problems)
	}
	hasOfflineProb := false
	for _, p := range createdJob.Problems {
		if p.Code == "agent_offline" {
			hasOfflineProb = true
			break
		}
	}
	if !hasOfflineProb {
		t.Fatalf("expected agent_offline problem code in job problems, got: %+v", createdJob.Problems)
	}
}

func TestDiagnosisPreflightDoesNotCallModel(t *testing.T) {
	srv, _ := diagnosisServer(t)
	var calls int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		http.Error(w, "provider unavailable", 503)
	}))
	defer llm.Close()
	svc, err := ai.NewService(srv.store, model.AIConfig{})
	if err != nil {
		t.Fatal(err)
	}
	srv.aiSvc = svc
	if err := svc.UpdateConfig(model.AIConfig{Enabled: true, Provider: "openai", BaseURL: llm.URL, Model: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		SREAgentID: "sre", Agents: []model.DiagnosisAgent{{ID: "sre", Name: "SRE", Executor: "builtin", Instructions: "synthesize"}},
	}); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(srv, http.MethodPost, "preflight", "admin-token", map[string]interface{}{"archive_id": "archive", "symptom": "storage timeout"})
	if w.Code != 200 {
		t.Fatalf("preflight failed: %d %s", w.Code, w.Body.String())
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatal("liveness preflight consumed model calls")
	}
}
