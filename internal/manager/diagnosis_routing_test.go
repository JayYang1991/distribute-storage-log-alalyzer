package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDiagnosisQueueMaintenanceRunsWhileBuiltinSlotBusy(t *testing.T) {
	s, wf := diagnosisServer(t)
	base := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "builtin", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "builtin"}}, SREAgentID: "builtin"}
	busy, err := diagnosis.NewJob("admin", "archive", wf, base)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(busy); err != nil {
		t.Fatal(err)
	}
	occupied, err := s.claimDiagnosis("builtin/0")
	if err != nil || occupied == nil {
		t.Fatal("cannot occupy builtin slot", err)
	}
	rt := model.DiagnosisRuntime{ID: "offline", Approved: true, LastSeen: time.Now().Add(-time.Hour)}
	if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	base.Agents = append(base.Agents, model.DiagnosisAgent{ID: "primary", Executor: "remote", RuntimeIDs: []string{"offline"}, Instructions: "inspect"})
	base.Bindings[0].AgentID = "primary"
	base.Bindings[0].FallbackAgentID = "builtin"
	base.QueueTimeoutSec = 30
	job, err := diagnosis.NewJob("admin", "archive", wf, base)
	if err != nil {
		t.Fatal(err)
	}
	job.Issues[1].QueuedAt = time.Now().Add(-31 * time.Second)
	if err = s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	if task, err := s.claimDiagnosis("builtin/0"); err != nil || task != nil {
		t.Fatal("occupied slot admitted another issue", err)
	}
	got, err := s.store.GetDiagnosis(job.ID)
	if err != nil || got.Issues[1].AgentID != "builtin" || len(got.Problems) < 2 {
		t.Fatal("busy slot prevented offline queue maintenance", err)
	}
	task, err := s.claimDiagnosis("builtin/1")
	if err != nil || task == nil || task.JobID != job.ID || task.Agent.ID != "builtin" {
		t.Fatal("backup not dispatched", err)
	}
	if _, err = s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "builtin/1", diagnosis.ToolRequest{Name: "read_log_context", File: "private.log", StartLine: 1}); err == nil {
		t.Fatal("fallback expanded log permissions")
	}
	// A queue transition and its problems survive another read/poll without
	// generating repeated alerts or routing back to the offline primary.
	count := len(got.Problems)
	if _, err = s.claimDiagnosis("builtin/0"); err != nil {
		t.Fatal(err)
	}
	got, err = s.store.GetDiagnosis(job.ID)
	if err != nil || len(got.Problems) != count || got.Issues[1].AgentID != "builtin" {
		t.Fatal("routing/alerts were not stable", err)
	}
}

func TestDiagnosisReportedGapCannotBeErasedFromFinalReport(t *testing.T) {
	s, wf := diagnosisServer(t)
	hash := sha256.Sum256([]byte("sre-key"))
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: "sre-runtime", Approved: true, TokenHash: hex.EncodeToString(hash[:])}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "sre", Executor: "remote", RuntimeIDs: []string{"sre-runtime"}, Instructions: "review"}}, SREAgentID: "sre"}
	// Missing component binding is accepted as an explicit, reported gap. It
	// does not grant the SRE's runtime a general component assignment.
	job, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	job.Evidence = []model.DiagnosisEvidence{{ID: "ev-real", File: "storage.log", Content: "observed"}}
	if err = s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("sre-runtime")
	if err != nil || task == nil || task.Issue.Kind != "synthesis" || len(task.Problems) == 0 {
		t.Fatal("SRE did not receive gaps", err)
	}
	finding := model.DiagnosisFinding{Summary: "根因已确定且验证完整", Verdict: "supported", Memory: "reviewed", RootCauseComponent: "storage", Hypotheses: []model.DiagnosisClaim{{Statement: "observed", EvidenceIDs: []string{"ev-real"}}}}
	w := diagnosisRequest(s, "POST", "client/complete", "sre-key", map[string]interface{}{"job_id": job.ID, "run_id": task.Run.ID, "revision": 0, "result": finding})
	if w.Code != 200 {
		t.Fatalf("completion: %d %s", w.Code, w.Body)
	}
	got, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	result := diagnosis.Issue(got, task.Issue.ID).Result
	if result.Verdict != "insufficient" || result.RootCauseComponent != "" || !strings.Contains(result.Report, "调度与验证异常") || strings.Contains(result.Report, "根因已确定且验证完整") {
		t.Fatal("report hid gap or retained stale model report", result)
	}
	w = diagnosisRequest(s, "GET", "jobs/"+job.ID, "admin-token", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"problems"`) || !strings.Contains(w.Body.String(), `"unverified":true`) {
		t.Fatal("problem report missing from job API", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "sre-key", map[string]string{"job_id": job.ID, "issue_id": task.Issue.ID})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":true`) {
		t.Fatal("degraded job retained native session indefinitely", w.Code, w.Body)
	}
}

func TestDiagnosisSREFailureTerminatesAndAllowsSessionCleanup(t *testing.T) {
	s, wf := diagnosisServer(t)
	hash := sha256.Sum256([]byte("sre-key"))
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: "sre-runtime", Approved: true, TokenHash: hex.EncodeToString(hash[:])}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "sre", Executor: "remote", RuntimeIDs: []string{"sre-runtime"}, Instructions: "review"}}, SREAgentID: "sre"}
	job, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("sre-runtime")
	if err != nil || task == nil {
		t.Fatal("no SRE task", err)
	}
	w := diagnosisRequest(s, "POST", "client/fail", "sre-key", map[string]string{"job_id": job.ID, "run_id": task.Run.ID, "error": "provider unavailable"})
	if w.Code != 200 {
		t.Fatal("fail request rejected", w.Code, w.Body)
	}
	if _, err = s.claimDiagnosis("builtin/0"); err != nil {
		t.Fatal(err)
	}
	got, err := s.store.GetDiagnosis(job.ID)
	if err != nil || got.Issues[0].Status != "failed" || got.Issues[0].Result == nil || !strings.Contains(got.Issues[0].Result.Report, "provider unavailable") {
		t.Fatal("failed SRE not reported", err)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "sre-key", map[string]string{"job_id": job.ID, "issue_id": task.Issue.ID})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":true`) {
		t.Fatal("failed job retained native session", w.Code, w.Body)
	}
	count := len(got.Problems)
	if _, err = s.claimDiagnosis("builtin/0"); err != nil {
		t.Fatal(err)
	}
	got, err = s.store.GetDiagnosis(job.ID)
	if err != nil || len(got.Problems) != count {
		t.Fatal("terminal failure emitted repeated problems", err)
	}
}

func TestClaimDiagnosisIgnoresZombieRunsInCompletedJobs(t *testing.T) {
	s, wf := diagnosisServer(t)
	rt := model.DiagnosisRuntime{ID: "worker-rt", Approved: true, LastSeen: time.Now()}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "worker-agent", Executor: "remote", RuntimeIDs: []string{"worker-rt"}, Instructions: "diagnose"},
		},
		Bindings:   []model.DiagnosisBinding{{Component: "storage", AgentID: "worker-agent"}},
		SREAgentID: "worker-agent",
	}

	// 1. Create a historical completed/failed job that has a zombie "running" run
	oldJob, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	oldJob.Issues[0].Status = "failed"
	oldJob.Runs = append(oldJob.Runs, model.DiagnosisRun{
		ID:        "run-zombie",
		RuntimeID: "worker-rt",
		IssueID:   oldJob.Issues[0].ID,
		Status:    "running",
	})
	if err = s.store.CreateDiagnosis(oldJob); err != nil {
		t.Fatal(err)
	}

	// 2. Create a new in_progress job for the same worker runtime
	newJob, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(newJob); err != nil {
		t.Fatal(err)
	}

	// 3. Worker polls to claim task. Zombie run from oldJob must NOT block claim!
	task, err := s.claimDiagnosis("worker-rt")
	if err != nil {
		t.Fatalf("unexpected error claiming diagnosis: %v", err)
	}
	if task == nil {
		t.Fatal("expected task to be claimed, but got nil (blocked by zombie run in completed job)")
	}
	if task.JobID != newJob.ID {
		t.Fatalf("expected claimed task from newJob %s, got %s", newJob.ID, task.JobID)
	}
}

func TestClaimDiagnosisMultiConcurrencyRemoteRuntime(t *testing.T) {
	s, _ := diagnosisServer(t)
	tokenHash := sha256.Sum256([]byte("token-multi"))
	rt := model.DiagnosisRuntime{
		ID:        "multi-rt",
		TokenHash: hex.EncodeToString(tokenHash[:]),
		Approved:  true,
		LastSeen:  time.Now(),
		HostCapability: &model.HostExecutionCapability{
			MaxConcurrency: 2,
		},
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "multi-agent", Executor: "remote", RuntimeIDs: []string{"multi-rt"}, Instructions: "inspect"},
			{ID: "sre-agent", Executor: "builtin", Instructions: "orchestrate"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "multi-agent"},
			{Component: "network", AgentID: "multi-agent"},
		},
		SREAgentID: "sre-agent",
	}

	job, err := diagnosis.NewJob("admin", "archive", "整体系统故障，同时出现 storage 与 network 异常", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// Claim 1: should successfully get first task
	task1, err := s.claimDiagnosis("multi-rt")
	if err != nil || task1 == nil {
		t.Fatalf("expected task1 claimed, got task: %v, err: %v", task1, err)
	}

	// Claim 2: should successfully get second task concurrently in same job
	task2, err := s.claimDiagnosis("multi-rt")
	if err != nil || task2 == nil {
		t.Fatalf("expected task2 claimed, got task: %v, err: %v", task2, err)
	}
	if task1.Issue.ID == task2.Issue.ID {
		t.Fatalf("expected different issues, got same: %s", task1.Issue.ID)
	}

	// Claim 3: capacity reached (activeCount=2 >= maxConcurrency=2), must return nil, nil (no 409 error)
	task3, err := s.claimDiagnosis("multi-rt")
	if err != nil || task3 != nil {
		t.Fatalf("expected nil, nil when capacity reached, got task: %v, err: %v", task3, err)
	}
}
