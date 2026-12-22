package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestAnalyticsReturnsSchedulingMetrics(t *testing.T) {
	s, _ := diagnosisServer(t)
	now := time.Now().UTC()
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	if err := s.store.SaveUser(admin); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd"}},
		},
	}
	j, _ := diagnosis.NewSquadJob("admin", "metrics-job", "desc", "sq1", cfg)
	j.CreatedAt = now.Add(-10 * time.Minute)
	j.Issues = append(j.Issues,
		model.DiagnosisIssue{ID: "m1", ParentID: "wave-1", Kind: "squad_member", AgentID: "osd", Status: "done"},
		model.DiagnosisIssue{ID: "m2", ParentID: "wave-1", Kind: "squad_member", AgentID: "osd", Status: "done"},
		model.DiagnosisIssue{ID: "q1", ParentID: "wave-2", Kind: "squad_member", AgentID: "osd", Status: "todo"},
	)
	j.Runs = []model.DiagnosisRun{
		{ID: "r1", IssueID: "m1", RuntimeID: "rt-1", Status: "succeeded", QueueWaitMs: 1200, ExecutorSessionID: "sess-1", StartedAt: now.Add(-5 * time.Minute), CompletedAt: now.Add(-4 * time.Minute)},
		{ID: "r2", IssueID: "m1", RuntimeID: "rt-1", Status: "succeeded", QueueWaitMs: 800, ExecutorSessionID: "sess-1", StartedAt: now.Add(-3 * time.Minute), CompletedAt: now.Add(-2 * time.Minute)},
		{ID: "r3", IssueID: "m2", RuntimeID: "rt-2", Status: "succeeded", QueueWaitMs: 2500, StartedAt: now.Add(-5 * time.Minute), CompletedAt: now.Add(-1 * time.Minute)},
		{ID: "r4", IssueID: "m2", RuntimeID: "rt-2", Status: "timed_out", StartedAt: now.Add(-6 * time.Minute), CompletedAt: now.Add(-5 * time.Minute)},
	}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/diagnosis/analytics?range=7d", nil)
	w := httptest.NewRecorder()
	s.handleAnalytics(w, req, admin)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Scheduling schedulingAnalytics `json:"scheduling"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Scheduling.LiveQueueDepth != 2 {
		t.Fatalf("expected live_queue_depth=2 (leader todo + q1 todo), got %d", resp.Scheduling.LiveQueueDepth)
	}
	if resp.Scheduling.LeaseExpirations != 1 {
		t.Fatalf("expected lease_expirations=1, got %d", resp.Scheduling.LeaseExpirations)
	}
	if resp.Scheduling.SessionResumedRuns != 1 {
		t.Fatalf("expected session_resumed_runs=1, got %d", resp.Scheduling.SessionResumedRuns)
	}
	if resp.Scheduling.QueueWaitP50Ms != 1200 || resp.Scheduling.QueueWaitP95Ms != 2500 {
		t.Fatalf("unexpected queue wait percentiles: %+v", resp.Scheduling)
	}
	if resp.Scheduling.BarrierWaitAvgMs <= 0 {
		t.Fatalf("expected barrier_wait_avg_ms > 0, got %d", resp.Scheduling.BarrierWaitAvgMs)
	}
}
