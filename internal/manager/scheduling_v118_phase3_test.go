package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestInviteSpecialistHTTPAndTool(t *testing.T) {
	s, _ := diagnosisServer(t)
	alice := &model.User{Username: "alice", Role: "user", Status: "active"}
	if err := s.store.SaveUser(alice); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", Visibility: "workspace"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin", Visibility: "workspace"},
			{ID: "net", Name: "Network", Instructions: "net", Executor: "builtin", Visibility: "workspace", A2APolicy: "squad_leaders"},
			{ID: "secret", Name: "Secret", Instructions: "sec", Executor: "builtin", Visibility: "private", Owner: "admin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "net", AgentID: "net"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Storage", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd"}, Visibility: "workspace"},
		},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	job, err := diagnosis.NewSquadJobWithArchive("alice", "ceph stall", "desc", "sq1", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// Owner cannot invite private agent owned by admin.
	bodyDenied, _ := json.Marshal(map[string]string{"agent_id": "secret", "reason": "need help"})
	reqDenied := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squad-tasks/"+job.ID+"/invite-specialist", bytes.NewReader(bodyDenied))
	recDenied := httptest.NewRecorder()
	s.handleSquadTasks(recDenied, reqDenied, []string{"squad-tasks", job.ID, "invite-specialist"}, alice)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 inviting private agent, got %d: %s", recDenied.Code, recDenied.Body.String())
	}

	// Owner can invite visible specialist via HTTP.
	bodyOK, _ := json.Marshal(map[string]string{"agent_id": "net", "reason": "check packet drops"})
	reqOK := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squad-tasks/"+job.ID+"/invite-specialist", bytes.NewReader(bodyOK))
	recOK := httptest.NewRecorder()
	s.handleSquadTasks(recOK, reqOK, []string{"squad-tasks", job.ID, "invite-specialist"}, alice)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 inviting net agent, got %d: %s", recOK.Code, recOK.Body.String())
	}
	updated, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	hasNet := false
	for _, mid := range updated.Squad.MemberIDs {
		if mid == "net" {
			hasNet = true
		}
	}
	if !hasNet {
		t.Fatalf("expected net added to squad MemberIDs, got %v", updated.Squad.MemberIDs)
	}

	// Verify squadTool invite_specialist works for squad_leader run as well.
	job2, _ := diagnosis.NewSquadJob("alice", "tool invite", "desc", "sq1", cfg)
	_ = s.store.CreateDiagnosis(job2)
	run, err := s.claimDiagnosis("builtin/0")
	if err != nil || run == nil {
		t.Fatalf("expected claimed leader run, got run=%v err=%v", run, err)
	}
	fresh, _ := s.store.GetDiagnosis(run.JobID)
	rawRes, err := s.squadTool(fresh, run.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:    "invite_specialist",
		ID:      "net",
		Summary: "need network analysis",
	})
	if err != nil {
		t.Fatalf("expected squadTool invite_specialist success, got %v", err)
	}
	if !bytes.Contains(rawRes, []byte(`"ok":true`)) {
		t.Fatalf("unexpected tool result: %s", string(rawRes))
	}
}

func TestAutopilotOriginatorFiltersInaccessibleMembers(t *testing.T) {
	s, _ := diagnosisServer(t)
	alice := &model.User{Username: "alice", Role: "user", Status: "active"}
	if err := s.store.SaveUser(alice); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", Visibility: "workspace"},
			{ID: "osd", Name: "OSD", Instructions: "osd", Executor: "builtin", Visibility: "workspace"},
			{ID: "priv-mem", Name: "PrivateMember", Instructions: "secret", Executor: "builtin", Visibility: "private", Owner: "admin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "osd", FallbackAgentID: "priv-mem"},
			{Component: "secret", AgentID: "priv-mem"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-ap", Name: "AP Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd", "priv-mem"}, Visibility: "workspace"},
		},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ap := model.Autopilot{
		ID:                "ap-1",
		Name:              "Daily Check",
		Enabled:           true,
		Owner:             "alice",
		TargetKind:        "squad",
		SquadID:           "sq-ap",
		Runbook:           "check cluster",
		ScheduleCron:      "0 * * * *",
		MaxConcurrentRuns: 2,
	}
	if err := s.store.SaveAutopilot(ap); err != nil {
		t.Fatal(err)
	}

	_, job, err := s.triggerAutopilot(context.Background(), ap, "manual", "ops-bot", "smoke")
	if err != nil {
		t.Fatalf("expected autopilot trigger success with filtered member, got: %v", err)
	}
	if job.TriggerActor != "ops-bot" {
		t.Fatalf("expected TriggerActor=ops-bot, got %q", job.TriggerActor)
	}
	for _, mid := range job.Squad.MemberIDs {
		if mid == "priv-mem" {
			t.Fatalf("inaccessible member priv-mem must be filtered out of autopilot squad job")
		}
	}
	foundFilteredEvent := false
	for _, ev := range job.Events {
		if ev.Type == "autopilot.originator_filtered" {
			foundFilteredEvent = true
			break
		}
	}
	if !foundFilteredEvent {
		t.Fatalf("expected autopilot.originator_filtered event")
	}
}

func TestAnalyticsQueueDrillDownReasons(t *testing.T) {
	s, _ := diagnosisServer(t)
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	_ = s.store.SaveUser(admin)
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 1},
			{ID: "osd", Name: "OSD Expert", Instructions: "osd", Executor: "builtin", MaxConcurrentRuns: 1},
			{ID: "mon", Name: "MON Expert", Instructions: "mon", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-q", Name: "Queue Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader", "osd", "mon"}, MaxConcurrentMembers: 2},
		},
	}
	_ = s.store.SaveDiagnosisConfig(cfg)
	job, _ := diagnosis.NewSquadJob("admin", "queue drilldown", "desc", "sq-q", cfg)
	job.Issues[0].Status = "in_progress"
	job.Issues[1] = model.DiagnosisIssue{ID: "i-run", ParentID: job.Issues[0].ID, Kind: "squad_member", Title: "running osd", AgentID: "osd", Status: "in_progress"}
	job.Issues = append(job.Issues,
		model.DiagnosisIssue{ID: "i-cap", ParentID: job.Issues[0].ID, Kind: "squad_member", Title: "waiting osd", AgentID: "osd", Status: "todo", QueuedAt: now.Add(-12 * time.Second)},
		model.DiagnosisIssue{ID: "i-claim", ParentID: job.Issues[0].ID, Kind: "squad_member", Title: "waiting mon", AgentID: "mon", Status: "todo", QueuedAt: now.Add(-3 * time.Second)},
	)
	job.Runs = []model.DiagnosisRun{
		{ID: "r-run", IssueID: "i-run", RuntimeID: "rt-1", Status: "running", LeaseUntil: now.Add(2 * time.Minute)},
	}
	_ = s.store.CreateDiagnosis(job)

	req := httptest.NewRequest(http.MethodGet, "/api/diagnosis/analytics?range=7d", nil)
	rec := httptest.NewRecorder()
	s.handleAnalytics(rec, req, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Scheduling schedulingAnalytics `json:"scheduling"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Scheduling.QueuedItems) != 2 {
		t.Fatalf("expected 2 queued items, got %+v", payload.Scheduling.QueuedItems)
	}
	if payload.Scheduling.QueuedItems[0].IssueID != "i-cap" || payload.Scheduling.QueuedItems[0].Reason != "agent_cap" {
		t.Fatalf("expected i-cap first with reason agent_cap, got %+v", payload.Scheduling.QueuedItems[0])
	}
	if payload.Scheduling.QueuedItems[1].IssueID != "i-claim" || payload.Scheduling.QueuedItems[1].Reason != "waiting_claim" {
		t.Fatalf("expected i-claim second with reason waiting_claim, got %+v", payload.Scheduling.QueuedItems[1])
	}
}
