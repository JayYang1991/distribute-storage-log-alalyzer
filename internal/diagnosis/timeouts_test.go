package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisTimeoutsAndConfig(t *testing.T) {
	// 1. Defaults
	cfg := model.DiagnosisConfig{}
	if got := cfg.GetAgentTimeout(); got != 2*time.Hour {
		t.Fatalf("expected default agent timeout 2h, got %v", got)
	}
	if got := cfg.GetJobTimeout(); got != 12*time.Hour {
		t.Fatalf("expected default job timeout 12h, got %v", got)
	}
	if got := cfg.GetClientMaxRetries(); got != 3 {
		t.Fatalf("expected default client max retries 3, got %d", got)
	}

	// 2. Custom values
	cfgLegacy := model.DiagnosisConfig{
		AgentTimeoutSec:  1800, // Legacy 30m is automatically clamped to at least 2h
		JobTimeoutHours:  12,
		ClientMaxRetries: 5,
	}
	if got := cfgLegacy.GetAgentTimeout(); got != 2*time.Hour {
		t.Fatalf("expected legacy agent timeout 1800 to return 2h, got %v", got)
	}

	cfgCustom := model.DiagnosisConfig{
		AgentTimeoutSec:  10800, // 3 hours
		JobTimeoutHours:  12,
		ClientMaxRetries: 5,
	}
	if got := cfgCustom.GetAgentTimeout(); got != 3*time.Hour {
		t.Fatalf("expected custom agent timeout 3h, got %v", got)
	}
	if got := cfgCustom.GetJobTimeout(); got != 12*time.Hour {
		t.Fatalf("expected custom job timeout 12h, got %v", got)
	}
	if got := cfgCustom.GetClientMaxRetries(); got != 5 {
		t.Fatalf("expected custom client max retries 5, got %d", got)
	}

	// 3. Validation
	validCfg := model.DiagnosisConfig{
		AgentTimeoutSec:  7200,
		JobTimeoutHours:  8,
		ClientMaxRetries: 3,
		Agents:           []model.DiagnosisAgent{{ID: "agent1", Executor: "builtin", Instructions: "test-instructions"}},
		SREAgentID:       "agent1",
	}
	if err := ValidateConfig(validCfg); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	invalidAgentTimeout := validCfg
	invalidAgentTimeout.AgentTimeoutSec = 1800
	if err := ValidateConfig(invalidAgentTimeout); err == nil {
		t.Fatal("expected error for AgentTimeoutSec < 7200")
	}

	invalidJobTimeout := validCfg
	invalidJobTimeout.JobTimeoutHours = 100
	if err := ValidateConfig(invalidJobTimeout); err == nil {
		t.Fatal("expected error for JobTimeoutHours > 72")
	}

	invalidRetries := validCfg
	invalidRetries.ClientMaxRetries = 20
	if err := ValidateConfig(invalidRetries); err == nil {
		t.Fatal("expected error for ClientMaxRetries > 10")
	}
}

func TestJobOverallTimeoutInMaintainQueues(t *testing.T) {
	j := fixture(t)
	now := j.CreatedAt
	j.Config.JobTimeoutHours = 4

	// Before 4h, job should not be timed out
	MaintainQueues(j, now.Add(3*time.Hour), func(model.DiagnosisAgent) string { return "" })
	if j.Issues[0].Status != "in_progress" {
		t.Fatalf("expected in_progress, got %s", j.Issues[0].Status)
	}

	// At 4h+, job should be terminated with timeout
	changed := MaintainQueues(j, now.Add(4*time.Hour), func(model.DiagnosisAgent) string { return "" })
	if !changed {
		t.Fatal("expected MaintainQueues to return true when job times out")
	}
	if j.Issues[0].Status != "failed" || j.Issues[0].Phase != "timeout" {
		t.Fatalf("expected root issue failed with phase timeout, got status=%s phase=%s", j.Issues[0].Status, j.Issues[0].Phase)
	}
	if j.Issues[0].Result == nil || j.Issues[0].Result.Verdict != "insufficient" {
		t.Fatalf("expected insufficient verdict on timeout, got %v", j.Issues[0].Result)
	}
}

func TestDiagnosisHeartbeatLeaseAndReap(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	// Initial lease is now + 3 minutes, deadline is now + 30 minutes
	if diff := r.LeaseUntil.Sub(now); diff < 2*time.Minute || diff > 4*time.Minute {
		t.Fatalf("expected LeaseUntil around 3m, got %v", diff)
	}
	if diff := r.Deadline.Sub(now); diff < 119*time.Minute || diff > 121*time.Minute {
		t.Fatalf("expected Deadline around 2h, got %v", diff)
	}

	// At now + 2m, checkpoint extends LeaseUntil to (now + 2m) + 3m = now + 5m
	now2 := now.Add(2 * time.Minute)
	if err := Checkpoint(j, r.ID, "builtin", "working", "searching", "chunk", 0, now2); err != nil {
		t.Fatal(err)
	}
	r = &j.Runs[0]
	if diff := r.LeaseUntil.Sub(now2); diff < 2*time.Minute || diff > 4*time.Minute {
		t.Fatalf("expected refreshed LeaseUntil around 3m from now2, got %v", diff)
	}

	// At now + 2m30s, run should still be active because LeaseUntil is now + 5m
	Reap(j, now.Add(2*time.Minute+30*time.Second))
	if j.Runs[0].Status != "running" {
		t.Fatalf("expected run to still be running, got %s", j.Runs[0].Status)
	}

	// If no further checkpoint arrives, at now + 5m1s (> LeaseUntil), Reap times out the run
	nowCrash := now.Add(5*time.Minute + time.Second)
	Reap(j, nowCrash)
	if j.Runs[0].Status != "timed_out" {
		t.Fatalf("expected run to be timed_out after lease expiration, got %s", j.Runs[0].Status)
	}
}

func TestCheckpointExtendsLegacyShortDeadline(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	// Simulate a legacy run started with a 30m deadline
	r.Deadline = now.Add(30 * time.Minute)

	// When a checkpoint arrives, Checkpoint should automatically upgrade Deadline to at least StartedAt + 2h
	now2 := now.Add(2 * time.Minute)
	if err := Checkpoint(j, r.ID, "builtin", "working", "searching", "chunk", 0, now2); err != nil {
		t.Fatal(err)
	}
	r = &j.Runs[0]
	if diff := r.Deadline.Sub(now); diff < 119*time.Minute {
		t.Fatalf("expected Checkpoint to extend legacy deadline to >= 2h, got diff: %v", diff)
	}
}

func TestMaintainQueues_RuntimeBusyInJobDoesNotTimeout(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Instructions: "inspect", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "expert"},
			{Component: "network", AgentID: "expert"},
		},
		SREAgentID: "expert",
	}
	j, err := NewJob("alice", "archive", "storage and network failure", cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Claim first issue
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	// Verify job has multiple issues
	if len(j.Issues) < 3 {
		t.Fatalf("expected at least 3 issues, got %d", len(j.Issues))
	}
	// The other issue should be ready
	issue2 := &j.Issues[2]
	if !Ready(j, issue2) {
		t.Fatalf("expected issue2 to be ready")
	}

	// Heartbeat checkpoints every 2 minutes simulate active agent reporting progress
	for step := 2 * time.Minute; step <= 10*time.Minute; step += 2 * time.Minute {
		curIssue := Issue(j, r.IssueID)
		if err := Checkpoint(j, r.ID, "builtin", "", "searching", "", curIssue.MemoryRevision, now.Add(step)); err != nil {
			t.Fatalf("checkpoint at %v failed: %v", step, err)
		}
	}

	// Advance time past default QueueTimeout (600s = 10m)
	now700 := now.Add(700 * time.Second)
	_ = MaintainQueues(j, now700, func(model.DiagnosisAgent) string { return "" })
	// Since expert is busy with Run 1, Issue 2 should NOT time out
	if issue2.Status == "blocked" || issue2.Unverified {
		t.Fatalf("issue2 timed out while agent was busy in job: status=%s, error=%s", issue2.Status, issue2.Error)
	}
	for _, p := range j.Problems {
		if p.IssueID == issue2.ID && p.Code == "queue_timeout" {
			t.Fatalf("queue_timeout reported while agent was busy in job: %v", p)
		}
	}

	// Now complete Run 1
	if err := Complete(j, r.ID, "builtin", finding(), 0, now700); err != nil {
		t.Fatal(err)
	}

	// After completing Run 1, if another 650s passes with nobody claiming Issue 2, it should timeout
	nowFree := now700.Add(650 * time.Second)
	MaintainQueues(j, nowFree, func(model.DiagnosisAgent) string { return "" })
	// Since expert is no longer busy and 650s > 600s, issue2 should have timed out
	hasTimeout := false
	for _, p := range j.Problems {
		if p.IssueID == issue2.ID && p.Code == "queue_timeout" {
			hasTimeout = true
			break
		}
	}
	if !hasTimeout {
		t.Fatalf("expected queue_timeout after agent became free and QueueTimeout elapsed")
	}
}

func TestMaintainSquadQueues_ZeroCreatedAtSafe(t *testing.T) {
	j := newSquadFixture(t)
	j.CreatedAt = time.Time{} // zero time
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	MaintainQueues(j, now, func(model.DiagnosisAgent) string { return "" })

	if j.Issues[0].Status == "failed" {
		t.Fatalf("expected squad job with zero CreatedAt NOT to fail on MaintainQueues, got status=%s, error=%s", j.Issues[0].Status, j.Issues[0].Error)
	}
	if !j.CreatedAt.Equal(now) {
		t.Fatalf("expected zero CreatedAt to be initialized to %v, got %v", now, j.CreatedAt)
	}
}

func TestMaintainSquadQueues_TimeoutErrorFormatted(t *testing.T) {
	j := newSquadFixture(t)
	j.Config.JobTimeoutHours = 8
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	j.CreatedAt = now

	// Advance past 8h
	timeoutTime := now.Add(8*time.Hour + 2*time.Second)
	changed := MaintainQueues(j, timeoutTime, func(model.DiagnosisAgent) string { return "" })

	if !changed {
		t.Fatal("expected MaintainQueues to return true on timeout")
	}
	if j.Issues[0].Status != "failed" {
		t.Fatalf("expected root status failed, got %s", j.Issues[0].Status)
	}
	expectedPrefix := "小队任务超过总时限 (8h0m0s，实际已耗时 8h0m2s)"
	if j.Issues[0].Error != expectedPrefix {
		t.Fatalf("expected formatted timeout error %q, got %q", expectedPrefix, j.Issues[0].Error)
	}
}

func TestReap_AppendsTimeoutBannerToOutput(t *testing.T) {
	j := fixture(t)
	now := time.Now().UTC()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	// Simulate executor output that ends abruptly with [EXECUTOR OUTPUT START]
	r.Output = "[EXECUTOR OUTPUT START]\n"

	// Advance time past LeaseUntil (3m)
	reapTime := now.Add(4 * time.Minute)
	Reap(j, reapTime)

	if r.Status != "timed_out" {
		t.Fatalf("expected run status to be timed_out, got %s", r.Status)
	}
	if !strings.Contains(r.Output, "[TIMEOUT]") || !strings.Contains(r.Output, "任务执行租约到期 (3分钟无心跳)") {
		t.Fatalf("expected r.Output to contain [TIMEOUT] banner, got:\n%s", r.Output)
	}

	issue := Issue(j, r.IssueID)
	if issue.Status != "todo" || issue.Phase != "retry_queued" {
		t.Fatalf("expected issue to be reset to todo/retry_queued, got status=%s, phase=%s", issue.Status, issue.Phase)
	}
	if issue.Attempts != 1 {
		t.Fatalf("expected issue.Attempts to be 1 after first attempt, got %d", issue.Attempts)
	}

	// Next claim should succeed and advance attempts to 2
	r2, err := Claim(j, "builtin", reapTime.Add(time.Second))
	if err != nil || r2 == nil {
		t.Fatalf("expected second claim to succeed, got %v", err)
	}
	if issue.Attempts != 2 {
		t.Fatalf("expected issue.Attempts to be 2 on second attempt, got %d", issue.Attempts)
	}
}
