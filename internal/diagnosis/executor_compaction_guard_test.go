package diagnosis

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestExecute_InitialCompactionPreservesConfiguredFilesAndGuidance(t *testing.T) {
	var capturedPrompt string
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		capturedPrompt = prompt
		return `{"verdict":"normal","summary":"all good","confidence":0.9}`, nil
	}
	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	largeReport := strings.Repeat("long history report details; ", 800)
	task := Task{
		JobID: "test-job-compaction",
		Issue: model.DiagnosisIssue{
			ID: "issue-1",
		},
		Reports: []IssueReport{
			{
				ID: "issue-prev",
				Result: &model.DiagnosisFinding{
					Report: largeReport,
				},
			},
		},
		Agent: model.DiagnosisAgent{
			ID:           "test-agent",
			Name:         "Storage SRE",
			Instructions: "diagnose components",
		},
		Run: model.DiagnosisRun{
			ID:        "run-1",
			StartedAt: time.Now(),
			Deadline:  time.Now().Add(time.Minute),
		},
		ConfiguredFiles: []string{"/var/log/ceph/ceph-osd.0.log", "/var/log/ceph/ceph-mon.a.log"},
		HumanGuidance: []model.DiagnosisHumanGuidance{
			{
				Author:    "lead-sre",
				Content:   "Please check disk latency first before network.",
				CreatedAt: time.Now(),
			},
		},
	}

	ctx := aicontext.WithPlanner(context.Background(), func(ctx context.Context, system, prompt string) aicontext.Budget {
		tokens := len(prompt) / 4
		return aicontext.Budget{
			Window:  6000,
			Output:  1000,
			Reserve: 512,
			Input:   tokens,
		}
	})

	_, err := Execute(ctx, task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("unexpected Execute error: %v", err)
	}

	if !strings.Contains(capturedPrompt, "已授权组件日志") {
		t.Errorf("expected prompt after compaction to still contain '已授权组件日志', got: %s", capturedPrompt)
	}
	if !strings.Contains(capturedPrompt, "ceph-osd.0.log") {
		t.Errorf("expected prompt after compaction to contain configured file path, got: %s", capturedPrompt)
	}
	if !strings.Contains(capturedPrompt, "Please check disk latency first") {
		t.Errorf("expected prompt after compaction to contain human guidance, got: %s", capturedPrompt)
	}
}
