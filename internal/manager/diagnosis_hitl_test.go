package manager

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDiagnosisHumanGuidanceAPI(t *testing.T) {
	s, wf := diagnosisServer(t)

	cfg := model.DiagnosisConfig{
		Agents:     []model.DiagnosisAgent{{ID: "storage", Executor: "builtin", Instructions: "inspect storage"}},
		Bindings:   []model.DiagnosisBinding{{Component: "storage", AgentID: "storage"}},
		SREAgentID: "storage",
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Create a job first
	w := diagnosisRequest(s, http.MethodPost, "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"workflow":   wf,
		"priority":   0,
	})
	if w.Code != 201 {
		t.Fatalf("job creation failed: %d %s", w.Code, w.Body.String())
	}
	var job model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}

	// 1. Submit human guidance via API
	guideReq := map[string]string{
		"content": "Check disk I/O metrics on node-1",
	}
	gw := diagnosisRequest(s, http.MethodPost, "jobs/"+job.ID+"/human-guidance", "admin-token", guideReq)
	if gw.Code != 200 {
		t.Fatalf("guidance submit failed: %d %s", gw.Code, gw.Body.String())
	}

	// 2. Verify job now contains the guidance and task is still in_progress (non-blocking)
	rw := diagnosisRequest(s, http.MethodGet, "jobs/"+job.ID, "admin-token", nil)
	if rw.Code != 200 {
		t.Fatalf("get job failed: %d", rw.Code)
	}
	var updated model.DiagnosisJob
	if err := json.Unmarshal(rw.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Issues[0].Status != "in_progress" {
		t.Fatalf("task was blocked or status changed, expected in_progress, got %s", updated.Issues[0].Status)
	}
	if len(updated.HumanGuidance) != 1 || updated.HumanGuidance[0].Content != "Check disk I/O metrics on node-1" {
		t.Fatalf("guidance not recorded on job: %+v", updated.HumanGuidance)
	}
}

func TestDiagnosisBlackboardAndSpecialistTools(t *testing.T) {
	s, wf := diagnosisServer(t)

	// Configure an extra specialist agent and SRE agent
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "storage", Executor: "builtin", Instructions: "inspect storage"},
			{ID: "network-specialist", Name: "Network Specialist", Instructions: "Diagnose network packets and TCP retransmissions", Executor: "builtin"},
		},
		Bindings:          []model.DiagnosisBinding{{Component: "storage", AgentID: "storage"}},
		SREAgentID:        "storage",
		DebateRoundsLimit: 3,
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Verify debate_rounds_limit is preserved in config
	readCfg, err := s.store.GetDiagnosisConfig()
	if err != nil || readCfg.DebateRoundsLimit != 3 {
		t.Fatalf("expected debate_rounds_limit 3, got %d", readCfg.DebateRoundsLimit)
	}

	// Create job
	w := diagnosisRequest(s, http.MethodPost, "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"workflow":   wf,
		"priority":   1,
	})
	if w.Code != 201 {
		t.Fatalf("job creation failed: %d %s", w.Code, w.Body.String())
	}
	var job model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}

	// Claim task via builtin
	run, err := diagnosis.Claim(&job, "builtin", time.Now())
	if err != nil || run == nil {
		t.Fatalf("claim failed: %v", err)
	}
	if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		*j = job
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Register real evidence on job so blackboard anti-hallucination passes
	evID := "ev-valid-101"
	if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		j.Evidence = append(j.Evidence, model.DiagnosisEvidence{
			ID:        evID,
			IssueID:   run.IssueID,
			File:      "storage.log",
			LineStart: 1,
			LineEnd:   1,
			Content:   "error disk write failed",
			SHA256:    "dummy",
			CreatedAt: time.Now(),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Tool call: post_blackboard_event
	eventReq := diagnosis.ToolRequest{
		Name:        "post_blackboard_event",
		Timestamp:   "2026-10-20 10:00:00",
		Source:      "storage",
		Summary:     "Storage write failure event",
		EvidenceIDs: []string{evID},
	}
	resp, err := s.diagnosisTool(s.ServerContext(), job.ID, run.ID, "builtin", eventReq)
	if err != nil {
		t.Fatalf("post_blackboard_event tool failed: %v", err)
	}
	if !strings.Contains(string(resp), "event_id") {
		t.Fatalf("unexpected response: %s", string(resp))
	}

	// 2. Tool call: post_blackboard_hypothesis
	hypReq := diagnosis.ToolRequest{
		Name:        "post_blackboard_hypothesis",
		Statement:   "Disk hardware degraded causing timeout",
		Component:   "storage",
		Status:      "verified",
		Confidence:  0.88,
		EvidenceIDs: []string{evID},
	}
	resp, err = s.diagnosisTool(s.ServerContext(), job.ID, run.ID, "builtin", hypReq)
	if err != nil {
		t.Fatalf("post_blackboard_hypothesis tool failed: %v", err)
	}
	if !strings.Contains(string(resp), "hypothesis_id") {
		t.Fatalf("unexpected hypothesis response: %s", string(resp))
	}

	// 3. Tool call: read_blackboard
	readReq := diagnosis.ToolRequest{Name: "read_blackboard"}
	resp, err = s.diagnosisTool(s.ServerContext(), job.ID, run.ID, "builtin", readReq)
	if err != nil {
		t.Fatalf("read_blackboard tool failed: %v", err)
	}
	var bb model.IncidentBlackboard
	if err := json.Unmarshal(resp, &bb); err != nil {
		t.Fatalf("failed to decode blackboard: %v", err)
	}
	if len(bb.Events) != 1 || len(bb.Hypotheses) != 1 {
		t.Fatalf("blackboard items mismatch: %+v", bb)
	}

	// 4. Tool call: spawn_specialist_inquiry
	spawnReq := diagnosis.ToolRequest{
		Name:        "spawn_specialist_inquiry",
		AgentID:     "network-specialist",
		Component:   "network",
		Question:    "Did TCP retransmissions spike at 10:00:00?",
		EvidenceIDs: []string{evID},
	}
	resp, err = s.diagnosisTool(s.ServerContext(), job.ID, run.ID, "builtin", spawnReq)
	if err != nil {
		t.Fatalf("spawn_specialist_inquiry tool failed: %v", err)
	}
	if !strings.Contains(string(resp), "issue_id") {
		t.Fatalf("unexpected spawn response: %s", string(resp))
	}
}
