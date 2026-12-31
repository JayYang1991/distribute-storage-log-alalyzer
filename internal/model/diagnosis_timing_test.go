package model

import "testing"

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
