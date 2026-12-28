package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSanitizeRunTiming(t *testing.T) {
	if sanitizeRunTiming(nil, 0) != nil {
		t.Fatal("expected nil for nil input")
	}
	if sanitizeRunTiming(&model.RunTimingBreakdown{}, 0) != nil {
		t.Fatal("expected nil for all-zero input")
	}
	if sanitizeRunTiming(&model.RunTimingBreakdown{PrepMs: -10, InferenceCalls: -1}, 0) != nil {
		t.Fatal("expected nil when all values sanitize to zero")
	}

	got := sanitizeRunTiming(&model.RunTimingBreakdown{
		QueueWaitMs:     5,
		PrepMs:          1200,
		InferenceMs:     999999999999, // exceeds 7d cap
		InferenceCalls:  2000000,      // exceeds 1M cap
		ToolMs:          -50,
		ToolCalls:       4,
		RetryOverheadMs: 2500,
	}, 800)
	if got == nil {
		t.Fatal("expected non-nil sanitized timing")
	}
	if got.QueueWaitMs != 800 {
		t.Fatalf("QueueWaitMs = %d, want server-side 800", got.QueueWaitMs)
	}
	if got.PrepMs != 1200 || got.ToolMs != 0 || got.ToolCalls != 4 || got.RetryOverheadMs != 2500 {
		t.Fatalf("unexpected sanitized timing: %+v", got)
	}
	const maxTimingMs = int64(7 * 24 * time.Hour / time.Millisecond)
	if got.InferenceMs != maxTimingMs || got.InferenceCalls != 1000000 {
		t.Fatalf("expected clamped max values, got inference=%d calls=%d", got.InferenceMs, got.InferenceCalls)
	}
}

func TestDiagnosisAPIClientCompleteAndFailPersistTimingAndExposeBreakdown(t *testing.T) {
	s, _ := diagnosisServer(t)
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	if err := s.store.SaveUser(admin); err != nil {
		t.Fatal(err)
	}

	rawToken := "rt-timing-test-token"
	sum := sha256.Sum256([]byte(rawToken))
	rt := model.DiagnosisRuntime{
		ID:        "rt-timing-1",
		Name:      "Timing Runtime",
		TokenHash: hex.EncodeToString(sum[:]),
		Approved:  true,
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{{
			ID:           "leader",
			Name:         "Leader",
			Instructions: "lead",
			Executor:     "remote",
			RuntimeIDs:   []string{rt.ID},
		}},
		Squads: []model.AgentSquad{{
			ID:            "sq1",
			Name:          "Timing Squad",
			LeaderAgentID: "leader",
			MemberIDs:     []string{"leader"},
		}},
	}

	// 1. Job completed with timing breakdown via client complete API.
	completeJob, err := diagnosis.NewSquadJobWithArchive("admin", "complete timing test", "desc", "sq1", "archive", cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-2 * time.Minute)
	completeJob.CreatedAt = now
	completeJob.StartedAt = now.Add(2 * time.Second)
	runDone, err := diagnosis.Claim(completeJob, rt.ID, now.Add(3*time.Second))
	if err != nil || runDone == nil {
		t.Fatalf("Claim completeJob failed: run=%v err=%v", runDone, err)
	}
	runDone.QueueWaitMs = 1000
	if err := s.store.CreateDiagnosis(completeJob); err != nil {
		t.Fatal(err)
	}

	wComp := diagnosisRequest(s, http.MethodPost, "client/complete", rawToken, map[string]any{
		"job_id":   completeJob.ID,
		"run_id":   runDone.ID,
		"revision": 0,
		"result": model.DiagnosisFinding{
			Summary:        "计划完成",
			Memory:         "mem",
			WorkflowAction: "plan",
			AcceptanceCriteria: []model.SquadAcceptanceCriterion{{
				ID:           "C1",
				Description:  "Check logs",
				Verification: "Verified from log evidence",
			}},
		},
		"usage": model.DiagnosisUsage{TotalTokens: 100},
		"timing": model.RunTimingBreakdown{
			QueueWaitMs:     123, // server QueueWaitMs (1000) should win
			PrepMs:          1800,
			SkillMs:         400,
			MaterializeMs:   900,
			SessionMs:       500,
			InferenceMs:     45000,
			FirstChunkMs:    1200,
			InferenceCalls:  3,
			ToolMs:          7000,
			ToolCalls:       5,
			RetryOverheadMs: 2000,
		},
	})
	if wComp.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", wComp.Code, wComp.Body.String())
	}

	// GET /api/diagnosis/jobs/{id} returns run.timing + job.timing_breakdown
	wGet := diagnosisRequest(s, http.MethodGet, "jobs/"+completeJob.ID, "admin-token", nil)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get job status=%d body=%s", wGet.Code, wGet.Body.String())
	}
	var gotJob model.DiagnosisJob
	if err := json.Unmarshal(wGet.Body.Bytes(), &gotJob); err != nil {
		t.Fatalf("unmarshal job: %v", err)
	}
	if len(gotJob.Runs) != 1 || gotJob.Runs[0].Timing == nil {
		t.Fatalf("expected persisted run timing, got runs=%+v", gotJob.Runs)
	}
	if gotJob.Runs[0].Timing.QueueWaitMs != 1000 || gotJob.Runs[0].Timing.InferenceMs != 45000 || gotJob.Runs[0].Timing.ToolMs != 7000 {
		t.Fatalf("unexpected run timing: %+v", gotJob.Runs[0].Timing)
	}
	if gotJob.TimingBreakdown == nil {
		t.Fatal("expected TimingBreakdown on GET job response")
	}
	tb := gotJob.TimingBreakdown
	if tb.AdmissionQueueMs != 2000 || tb.StageQueueWaitMs != 1000 || tb.QueueWaitMs != 3000 ||
		tb.PrepMs != 1800 || tb.InferenceMs != 45000 || tb.ToolMs != 7000 || tb.RetryOverheadMs != 2000 ||
		tb.DominantPhase != "inference" {
		t.Fatalf("unexpected job timing_breakdown: %+v", tb)
	}

	// 2. Job failed with timing breakdown via client fail API.
	failJob, err := diagnosis.NewSquadJobWithArchive("admin", "fail timing test", "desc", "sq1", "archive", cfg)
	if err != nil {
		t.Fatal(err)
	}
	runFail, err := diagnosis.Claim(failJob, rt.ID, now.Add(3*time.Second))
	if err != nil || runFail == nil {
		t.Fatalf("Claim failJob failed: run=%v err=%v", runFail, err)
	}
	if err := s.store.CreateDiagnosis(failJob); err != nil {
		t.Fatal(err)
	}
	wFail := diagnosisRequest(s, http.MethodPost, "client/fail", rawToken, map[string]any{
		"job_id": failJob.ID,
		"run_id": runFail.ID,
		"error":  "boom",
		"timing": model.RunTimingBreakdown{
			PrepMs:          500,
			InferenceMs:     2000,
			RetryOverheadMs: 6000,
			InferenceCalls:  2,
		},
	})
	if wFail.Code != http.StatusOK {
		t.Fatalf("fail status=%d body=%s", wFail.Code, wFail.Body.String())
	}
	storedFail, err := s.store.GetDiagnosis(failJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(storedFail.Runs) != 1 || storedFail.Runs[0].Timing == nil {
		t.Fatalf("expected persisted timing on failed run, got %+v", storedFail.Runs)
	}
	if storedFail.Runs[0].Timing.RetryOverheadMs != 6000 {
		t.Fatalf("expected RetryOverheadMs=6000, got %+v", storedFail.Runs[0].Timing)
	}

	// 3. GET /api/diagnosis/squad-tasks exposes timing_breakdown on list items.
	recList := httptest.NewRecorder()
	reqList := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks", nil)
	s.handleSquadTasks(recList, reqList, []string{"squad-tasks"}, admin)
	if recList.Code != http.StatusOK {
		t.Fatalf("squad-tasks status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp []struct {
		ID              string                    `json:"id"`
		TimingBreakdown *model.JobTimingBreakdown `json:"timing_breakdown"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal squad-tasks: %v", err)
	}
	foundComplete := false
	foundFail := false
	for _, item := range listResp {
		if item.ID == completeJob.ID {
			foundComplete = true
			if item.TimingBreakdown == nil || item.TimingBreakdown.DominantPhase != "inference" || item.TimingBreakdown.InferenceMs != 45000 {
				t.Fatalf("unexpected completeJob timing_breakdown in squad-tasks: %+v", item.TimingBreakdown)
			}
		}
		if item.ID == failJob.ID {
			foundFail = true
			if item.TimingBreakdown == nil || item.TimingBreakdown.DominantPhase != "retry" || item.TimingBreakdown.FailedRunCount != 1 {
				t.Fatalf("unexpected failJob timing_breakdown in squad-tasks: %+v", item.TimingBreakdown)
			}
		}
	}
	if !foundComplete || !foundFail {
		t.Fatalf("missing jobs in squad-tasks response: foundComplete=%v foundFail=%v", foundComplete, foundFail)
	}
}
