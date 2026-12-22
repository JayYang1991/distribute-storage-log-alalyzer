package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestTasksSearchRunsAndRunMessages(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "pass123"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminTok := "search-admin-tok"
	srv.sessions.Store(adminTok, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	aliceTok := "search-alice-tok"
	srv.sessions.Store(aliceTok, "alice")
	_ = st.SaveUser(&model.User{Username: "alice", Role: model.RoleUser, Status: "active"})

	now := time.Now().UTC()
	job := &model.DiagnosisJob{
		ID:        "job-search-1",
		Kind:      "squad",
		Owner:     "admin",
		Symptom:   "OSD latency spike cluster-east",
		CreatedAt: now,
		UpdatedAt: now,
		Squad:     &model.AgentSquad{ID: "sq-east", Name: "East Ops"},
		Runs: []model.DiagnosisRun{
			{ID: "run-a", IssueID: "root-1", RuntimeID: "rt-1", ResolvedModelID: "codex", Status: "failed", StartedAt: now.Add(-2 * time.Minute), CompletedAt: now.Add(-1 * time.Minute), Output: "checked osd.3"},
		},
		Issues: []model.DiagnosisIssue{
			{
				ID:     "root-1",
				Kind:   "root",
				Title:  "OSD latency spike cluster-east",
				Status: "blocked",
				Result: &model.DiagnosisFinding{
					Summary:           "blocked on window",
					BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "Q1", Prompt: "Which node?"}},
				},
			},
		},
		Events: []model.WorkflowDiagnosisEvent{
			{Sequence: 1, IssueID: "root-1", Type: "job.created", Message: "created", At: now.Add(-3 * time.Minute)},
		},
		Messages: []model.DiagnosisMessage{
			{Sequence: 1, ThreadID: "root-1", FromIssueID: "root-1", ToIssueID: "root-1", Author: "admin", Kind: "comment", Body: "checking", At: now.Add(-90 * time.Second)},
		},
	}
	if err := st.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	get := func(tok, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	// 1. Search compact + fields projection.
	w := get(adminTok, "/api/diagnosis/tasks/search?q=latency&compact=true&fields=id,status,waiting_human")
	if w.Code != http.StatusOK {
		t.Fatalf("search failed: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Total   int                      `json:"total"`
		Compact bool                     `json:"compact"`
		Items   []map[string]interface{} `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Total != 1 || !resp.Compact || len(resp.Items) != 1 {
		t.Fatalf("unexpected search resp: %+v", resp)
	}
	item := resp.Items[0]
	if item["id"] != "job-search-1" || item["waiting_human"] != true || item["title"] != nil {
		t.Fatalf("fields projection failed: %+v", item)
	}

	// 2. Runs endpoint.
	runsW := get(adminTok, "/api/diagnosis/tasks/job-search-1/runs")
	if runsW.Code != http.StatusOK {
		t.Fatalf("runs failed: %d %s", runsW.Code, runsW.Body.String())
	}
	var runsResp struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(runsW.Body.Bytes(), &runsResp)
	if runsResp.Total != 1 {
		t.Fatalf("expected 1 run, got %d (%s)", runsResp.Total, runsW.Body.String())
	}

	// 3. Run-messages endpoint aggregates event + message + run_output.
	msgW := get(adminTok, "/api/diagnosis/tasks/job-search-1/run-messages?limit=10")
	if msgW.Code != http.StatusOK {
		t.Fatalf("run-messages failed: %d %s", msgW.Code, msgW.Body.String())
	}
	var msgResp struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(msgW.Body.Bytes(), &msgResp)
	if msgResp.Total != 3 {
		t.Fatalf("expected 3 messages (event+comment+run_output), got %d (%s)", msgResp.Total, msgW.Body.String())
	}
}
