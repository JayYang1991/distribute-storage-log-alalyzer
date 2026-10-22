package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisTimeoutsAndConfig(t *testing.T) {
	// 1. Defaults
	cfg := model.DiagnosisConfig{}
	if got := cfg.GetAgentTimeout(); got != 30*time.Minute {
		t.Fatalf("expected default agent timeout 30m, got %v", got)
	}
	if got := cfg.GetJobTimeout(); got != 8*time.Hour {
		t.Fatalf("expected default job timeout 8h, got %v", got)
	}
	if got := cfg.GetClientMaxRetries(); got != 3 {
		t.Fatalf("expected default client max retries 3, got %d", got)
	}

	// 2. Custom values
	cfgCustom := model.DiagnosisConfig{
		AgentTimeoutSec:  3600,
		JobTimeoutHours:  12,
		ClientMaxRetries: 5,
	}
	if got := cfgCustom.GetAgentTimeout(); got != 60*time.Minute {
		t.Fatalf("expected custom agent timeout 60m, got %v", got)
	}
	if got := cfgCustom.GetJobTimeout(); got != 12*time.Hour {
		t.Fatalf("expected custom job timeout 12h, got %v", got)
	}
	if got := cfgCustom.GetClientMaxRetries(); got != 5 {
		t.Fatalf("expected custom client max retries 5, got %d", got)
	}

	// 3. Validation
	validCfg := model.DiagnosisConfig{
		AgentTimeoutSec:  1800,
		JobTimeoutHours:  8,
		ClientMaxRetries: 3,
		Agents:           []model.DiagnosisAgent{{ID: "agent1", Executor: "builtin", Instructions: "test-instructions"}},
		SREAgentID:       "agent1",
	}
	if err := ValidateConfig(validCfg); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	invalidAgentTimeout := validCfg
	invalidAgentTimeout.AgentTimeoutSec = 10
	if err := ValidateConfig(invalidAgentTimeout); err == nil {
		t.Fatal("expected error for AgentTimeoutSec < 60")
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
