package manager

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestAnalyticsSummaryBreakdownsAndCSV(t *testing.T) {
	s, _ := diagnosisServer(t)

	now := time.Now().UTC()
	jobs := []*model.DiagnosisJob{
		{
			ID:      "job-a1",
			Kind:    "squad",
			Owner:   "admin",
			Symptom: "Check 1",
			Squad:   &model.AgentSquad{ID: "sq1", Name: "Ops Squad"},
			Config: model.DiagnosisConfig{
				Agents: []model.DiagnosisAgent{{ID: "ag1", Name: "Leader"}},
			},
			Issues: []model.DiagnosisIssue{
				{ID: "r1", Kind: "root", Status: "done"},
				{ID: "i1", Kind: "squad_leader", AgentID: "ag1", Status: "done"},
			},
			Runs: []model.DiagnosisRun{
				{
					ID:          "run1",
					IssueID:     "i1",
					RuntimeID:   "builtin/0",
					Status:      "succeeded",
					StartedAt:   now.Add(-10 * time.Second),
					CompletedAt: now.Add(-4 * time.Second),
					Usage:       model.DiagnosisUsage{PromptTokens: 1000, CompletionTokens: 500, TotalTokens: 1500},
				},
			},
			AutopilotID:   "ap-1",
			TriggerSource: "cron",
			CreatedAt:     now.Add(-1 * time.Hour),
			UpdatedAt:     now.Add(-50 * time.Minute),
		},
		{
			ID:            "job-a2",
			Kind:          "solo",
			Owner:         "admin",
			DirectAgentID: "ag2",
			Symptom:       "Solo Fail",
			Config: model.DiagnosisConfig{
				Agents: []model.DiagnosisAgent{{ID: "ag2", Name: "Solo Expert"}},
			},
			Issues: []model.DiagnosisIssue{
				{ID: "r2", Kind: "root", Status: "failed"},
				{ID: "i2", Kind: "solo_turn", AgentID: "ag2", Status: "failed"},
			},
			Runs: []model.DiagnosisRun{
				{
					ID:          "run2",
					IssueID:     "i2",
					RuntimeID:   "rt-1",
					Status:      "failed",
					StartedAt:   now.Add(-20 * time.Second),
					CompletedAt: now.Add(-10 * time.Second),
					Usage:       model.DiagnosisUsage{PromptTokens: 2000, CompletionTokens: 1000, TotalTokens: 3000},
				},
			},
			CreatedAt: now.Add(-2 * time.Hour),
			UpdatedAt: now.Add(-100 * time.Minute),
		},
	}
	for _, j := range jobs {
		if err := s.store.CreateDiagnosis(j); err != nil {
			t.Fatalf("CreateDiagnosis %s: %v", j.ID, err)
		}
	}

	w := skillAPIRequest(s, "GET", "analytics?range=7d", "admin-token", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET analytics: %d %s", w.Code, w.Body)
	}
	var resp struct {
		Summary   analyticsSummary  `json:"summary"`
		ByAgent   []analyticsBucket `json:"by_agent"`
		BySquad   []analyticsBucket `json:"by_squad"`
		ByTrigger []analyticsBucket `json:"by_trigger"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode analytics: %v", err)
	}
	if resp.Summary.TotalJobs != 2 || resp.Summary.DoneJobs != 1 || resp.Summary.FailedJobs != 1 {
		t.Fatalf("unexpected job summary: %+v", resp.Summary)
	}
	if resp.Summary.SuccessRate != 50.0 {
		t.Fatalf("expected 50%% success rate, got %v", resp.Summary.SuccessRate)
	}
	if resp.Summary.TotalTokens != 4500 || resp.Summary.AutopilotJobs != 1 || resp.Summary.ManualJobs != 1 {
		t.Fatalf("unexpected token/trigger summary: %+v", resp.Summary)
	}
	if resp.Summary.EstimatedCostUSD <= 0 {
		t.Fatalf("expected positive estimated cost, got %v", resp.Summary.EstimatedCostUSD)
	}
	if len(resp.ByAgent) != 2 || len(resp.BySquad) != 1 || len(resp.ByTrigger) != 2 {
		t.Fatalf("unexpected breakdown lengths: agents=%d squads=%d triggers=%d", len(resp.ByAgent), len(resp.BySquad), len(resp.ByTrigger))
	}

	// Filter by trigger=autopilot.
	wFilter := skillAPIRequest(s, "GET", "analytics?range=7d&trigger=autopilot", "admin-token", nil)
	var filtResp struct {
		Summary analyticsSummary `json:"summary"`
	}
	_ = json.Unmarshal(wFilter.Body.Bytes(), &filtResp)
	if filtResp.Summary.TotalJobs != 1 || filtResp.Summary.TotalTokens != 1500 {
		t.Fatalf("unexpected filtered analytics: %+v", filtResp.Summary)
	}

	// Export CSV.
	wCSV := skillAPIRequest(s, "GET", "analytics?range=7d&format=csv", "admin-token", nil)
	if wCSV.Code != http.StatusOK {
		t.Fatalf("GET analytics csv: %d %s", wCSV.Code, wCSV.Body)
	}
	if !strings.Contains(wCSV.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("expected text/csv content type, got %q", wCSV.Header().Get("Content-Type"))
	}
	if !strings.Contains(wCSV.Body.String(), "Ops Squad") || !strings.Contains(wCSV.Body.String(), "4500") {
		t.Fatalf("unexpected csv content: %s", wCSV.Body.String())
	}
}
