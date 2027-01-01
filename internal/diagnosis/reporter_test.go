package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestReporterStage_DoneOnlyTriggerAllowlistAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "Reporter", Instructions: "write concise reports", Executor: "builtin"},
		},
		ReportPolicy: &model.ReportOutputPolicy{
			SoloReportTemplate: "## 结论\n## 证据",
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:            true,
				ReporterAgentID:    "ag-rep",
				WriterInstructions: "面向运维经理",
			},
		},
	}

	job, err := NewSoloJob("alice", "OSD slow op", "slow ops", "ag-lead", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Non-done statuses MUST NEVER spawn a reporter issue.
	for _, st := range []string{"todo", "in_progress", "blocked", "failed", "cancelled"} {
		job.Issues[0].Status = st
		if iss, ok := SpawnReporterIssue(job, now); ok || iss != nil {
			t.Fatalf("reporter must NOT spawn when root status=%q", st)
		}
	}

	// Terminal done spawns exactly one reporter issue (idempotent).
	job.Issues[0].Status = "done"
	job.Issues[0].Result = &model.DiagnosisFinding{Summary: "disk saturated", Report: "orig report"}
	job.Evidence = []model.DiagnosisEvidence{
		{ID: "ev-1", File: "iostat.log", LineStart: 1, LineEnd: 2, Content: "sda 100%", Verified: true},
	}
	rep, ok := SpawnReporterIssue(job, now)
	if !ok || rep == nil || rep.Kind != model.IssueKindReporter || rep.AgentID != "ag-rep" {
		t.Fatalf("expected reporter issue spawned, got ok=%v iss=%+v", ok, rep)
	}
	if rep2, ok2 := SpawnReporterIssue(job, now); ok2 || rep2 != nil {
		t.Fatalf("SpawnReporterIssue must be idempotent")
	}

	// External worker ClaimWithOptions MUST skip reporter issues.
	if run, err := ClaimWithOptions(job, "builtin", nil, now, 1, ClaimOptions{}); err == nil && run != nil {
		t.Fatalf("ClaimWithOptions must skip manager-owned reporter issue, got run=%+v", run)
	}

	// Tool allowlist must exclude all write / evidence-registration / dispatch tools.
	for _, forbidden := range []string{"register_remote_evidence", "register_local_evidence", "post_blackboard_event", "post_blackboard_hypothesis", "request_verification", "spawn_specialist_inquiry", "sandbox_exec", "submit_analysis_artifact"} {
		if IsReporterToolAllowed(forbidden) {
			t.Fatalf("reporter must NOT be allowed tool %q", forbidden)
		}
	}
	for _, allowed := range []string{"read_evidence", "find_evidence", "list_chat_media", "read_chat_image"} {
		if !IsReporterToolAllowed(allowed) {
			t.Fatalf("reporter must be allowed read-only tool %q", allowed)
		}
	}

	// Prompt includes verified evidence placeholder, media manifest, template, and writer instructions.
	prompt := BuildReporterPrompt(job, rep, []model.ChatMediaItem{
		{ImageID: "img_001", SenderName: "Alice", ContextText: "latency graph", VisionSummary: "spike 15:04"},
	}, job.Config.ResolvedReportDelivery)
	for _, want := range []string{"{{evidence:ev-1}}", "{{image:img_001}}", "面向运维经理", "## 结论", "disk saturated"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected reporter prompt to contain %q, got:\n%s", want, prompt)
		}
	}

	// Failure degrades gracefully: only reporter issue fails, root job stays done.
	FailReporterIssue(job, rep.ID, "timeout", now.Add(time.Minute))
	if job.Issues[0].Status != "done" || job.Issues[0].Result.Report != "orig report" {
		t.Fatalf("root job must remain done with original report intact after reporter failure")
	}
	if Issue(job, rep.ID).Status != "failed" {
		t.Fatalf("expected reporter issue status=failed")
	}
}
