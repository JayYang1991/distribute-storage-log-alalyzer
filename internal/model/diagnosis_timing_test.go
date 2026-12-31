package model

import (
	"testing"
	"time"
)

func TestComputeTimingBreakdown_NilAndEmpty(t *testing.T) {
	var nilJob *DiagnosisJob
	if nilJob.ComputeTimingBreakdown() != nil {
		t.Fatal("expected nil breakdown for nil job")
	}
	empty := &DiagnosisJob{}
	tb := empty.ComputeTimingBreakdown()
	if tb == nil {
		t.Fatal("expected non-nil breakdown for empty job")
	}
	if tb.RunCount != 0 || tb.FailedRunCount != 0 || tb.QueueWaitMs != 0 || tb.DominantPhase != "" {
		t.Fatalf("unexpected empty breakdown: %+v", tb)
	}
}

func TestComputeTimingBreakdown_AggregatesAllFivePhasesAndDominant(t *testing.T) {
	base := time.Now().UTC().Add(-10 * time.Minute)
	j := &DiagnosisJob{
		CreatedAt: base,
		StartedAt: base.Add(1500 * time.Millisecond),
		UpdatedAt: base.Add(10 * time.Minute),
		Issues:    []DiagnosisIssue{{ID: "i1", Status: "done"}},
		Runs: []DiagnosisRun{
			{
				ID:          "r1",
				Status:      "failed",
				QueueWaitMs: 500,
				Timing: &RunTimingBreakdown{
					QueueWaitMs:     999, // overridden by run.QueueWaitMs
					PrepMs:          2000,
					InferenceMs:     30000,
					InferenceCalls:  2,
					ToolMs:          5000,
					ToolCalls:       3,
					RetryOverheadMs: 4000,
				},
			},
			{
				ID:     "r2",
				Status: "done",
				Timing: &RunTimingBreakdown{
					QueueWaitMs:     700, // used because run.QueueWaitMs == 0
					PrepMs:          1000,
					InferenceMs:     90000,
					InferenceCalls:  4,
					ToolMs:          15000,
					ToolCalls:       5,
					RetryOverheadMs: 1000,
				},
			},
		},
	}

	tb := j.ComputeTimingBreakdown()
	if tb == nil {
		t.Fatal("expected non-nil breakdown")
	}
	if tb.AdmissionQueueMs != 1500 {
		t.Fatalf("AdmissionQueueMs = %d, want 1500", tb.AdmissionQueueMs)
	}
	if tb.StageQueueWaitMs != 1200 {
		t.Fatalf("StageQueueWaitMs = %d, want 1200", tb.StageQueueWaitMs)
	}
	if tb.QueueWaitMs != 2700 {
		t.Fatalf("QueueWaitMs = %d, want 2700", tb.QueueWaitMs)
	}
	if tb.PrepMs != 3000 {
		t.Fatalf("PrepMs = %d, want 3000", tb.PrepMs)
	}
	if tb.InferenceMs != 120000 || tb.InferenceCalls != 6 {
		t.Fatalf("Inference = (%d ms, %d calls), want (120000, 6)", tb.InferenceMs, tb.InferenceCalls)
	}
	if tb.ToolMs != 20000 || tb.ToolCalls != 8 {
		t.Fatalf("Tool = (%d ms, %d calls), want (20000, 8)", tb.ToolMs, tb.ToolCalls)
	}
	if tb.RetryOverheadMs != 5000 {
		t.Fatalf("RetryOverheadMs = %d, want 5000", tb.RetryOverheadMs)
	}
	if tb.RunCount != 2 || tb.FailedRunCount != 1 {
		t.Fatalf("Counts = (runs=%d, failed=%d), want (2, 1)", tb.RunCount, tb.FailedRunCount)
	}
	if tb.DominantPhase != "inference" {
		t.Fatalf("DominantPhase = %q, want %q", tb.DominantPhase, "inference")
	}
}

func TestComputeTimingBreakdown_IgnoresNegativeAndPicksDominantPhase(t *testing.T) {
	j := &DiagnosisJob{
		Runs: []DiagnosisRun{
			{
				ID:     "r1",
				Status: "timed_out",
				Timing: &RunTimingBreakdown{
					QueueWaitMs:     -100,
					PrepMs:          -50,
					InferenceMs:     1000,
					ToolMs:          8000,
					RetryOverheadMs: -10,
					InferenceCalls:  -2,
					ToolCalls:       2,
				},
			},
		},
	}
	tb := j.ComputeTimingBreakdown()
	if tb.QueueWaitMs != 0 || tb.PrepMs != 0 || tb.RetryOverheadMs != 0 || tb.InferenceCalls != 0 {
		t.Fatalf("expected negative fields ignored, got %+v", tb)
	}
	if tb.FailedRunCount != 1 || tb.DominantPhase != "tool" {
		t.Fatalf("expected failed=1 dominant=tool, got %+v", tb)
	}
}

func TestComputeTimingBreakdown_CoverageAndScope(t *testing.T) {
	// Partial timing reported -> reported_runs_only
	partial := &DiagnosisJob{
		Runs: []DiagnosisRun{
			{ID: "r1", Status: "completed", Timing: &RunTimingBreakdown{InferenceMs: 1200, InferenceCalls: 3}},
			{ID: "r2", Status: "completed", Timing: nil},
		},
	}
	tb := partial.ComputeTimingBreakdown()
	if tb.TimingReportedRuns != 1 || tb.TimingMissingRuns != 1 || tb.InferenceCallsScope != "reported_runs_only" {
		t.Fatalf("unexpected partial timing coverage: %+v", tb)
	}
	if tb.InferenceCalls != 3 {
		t.Fatalf("InferenceCalls = %d, want 3", tb.InferenceCalls)
	}

	// All timing reported -> all_runs
	full := &DiagnosisJob{
		Runs: []DiagnosisRun{
			{ID: "r1", Status: "completed", Timing: &RunTimingBreakdown{InferenceCalls: 2}},
			{ID: "r2", Status: "completed", Timing: &RunTimingBreakdown{InferenceCalls: 4}},
		},
	}
	tbFull := full.ComputeTimingBreakdown()
	if tbFull.TimingReportedRuns != 2 || tbFull.TimingMissingRuns != 0 || tbFull.InferenceCallsScope != "all_runs" || tbFull.InferenceCalls != 6 {
		t.Fatalf("unexpected full timing coverage: %+v", tbFull)
	}
}
