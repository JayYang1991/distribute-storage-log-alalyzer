package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFullLogAnalysisToolPersistsCompleteDatasetAndCoverage(t *testing.T) {
	s, wf := diagnosisServer(t)
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, e := diagnosis.NewJob("admin", "archive", wf, cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.CreateDiagnosis(j); e != nil {
		t.Fatal(e)
	}
	task, e := s.claimDiagnosis("builtin/0")
	if e != nil || task == nil {
		t.Fatal(e)
	}
	raw, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
	if e != nil {
		t.Fatal(e)
	}
	var answer struct {
		ID string `json:"analysis_id"`
	}
	if e = json.Unmarshal(raw, &answer); e != nil || answer.ID == "" {
		t.Fatal("missing analysis", e, string(raw))
	}
	j, _ = s.store.GetDiagnosis(j.ID)
	if len(j.LogAnalyses) != 1 || !j.LogAnalyses[0].Result.ScanComplete || !j.LogAnalyses[0].Result.MatchCountExact || !j.LogAnalyses[0].DatasetAvailable {
		t.Fatalf("missing complete record: %+v", j.LogAnalyses)
	}
	raw, e = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "export_match_results", ID: answer.ID})
	if e != nil || !strings.Contains(string(raw), "download_api") {
		t.Fatal("export failed", e)
	}
	user, _ := s.store.GetUserByUsername("admin")
	w := httptest.NewRecorder()
	s.handleUserLogAnalysis(w, httptest.NewRequest("GET", "/", nil), j, answer.ID, user)
	var ticket struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &ticket)
	if ticket.URL == "" {
		t.Fatal(w.Body)
	}
	download := httptest.NewRecorder()
	s.handleLogAnalysisDownload(download, httptest.NewRequest("GET", ticket.URL, nil))
	if download.Code != 200 || !strings.Contains(download.Body.String(), "disk") {
		t.Fatalf("dataset download failed %d %s", download.Code, download.Body)
	}
	revoked := httptest.NewRecorder()
	s.handleLogAnalysisDownload(revoked, httptest.NewRequest("GET", ticket.URL+"tamper", nil))
	if revoked.Code != 403 {
		t.Fatal("forged ticket accepted")
	}
	// A repeated identical scan reuses the derived computation, not just model memory.
	_, e = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
	if e != nil {
		t.Fatal(e)
	}
	j, _ = s.store.GetDiagnosis(j.ID)
	if !j.LogAnalyses[1].Result.CacheHit {
		t.Fatal("analysis not reused")
	}
	if time.Since(j.LogAnalyses[0].CreatedAt) > time.Minute {
		t.Fatal("bad record clock")
	}
}
