package manager

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
	"time"
)

func TestBudgetProtocolFencesRuntimeAndSurvivesStageRetry(t *testing.T) {
	s, cfg := squadServer(t)
	cfg.InferenceBudget = &model.InferenceBudgetPolicy{MaxCalls: 1}
	j, err := diagnosis.NewSquadJob("admin", "budget", "synthetic", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	// Old clients must never claim an explicitly budgeted task.
	claim := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	if claim.Code != 200 || string(claim.Body.Bytes()) != "null\n" {
		t.Fatal("legacy runtime claimed budget task", claim.Code, claim.Body)
	}
	runtimes, _ := s.store.ListDiagnosisRuntimes()
	for _, rt := range runtimes {
		if rt.ID == "squad-runtime" {
			for n := range rt.Agents {
				rt.Agents[n].ContextProtocolVersion = diagnosis.ContextProtocolVersion
			}
			if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
				t.Fatal(err)
			}
		}
	}
	claim = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if claim.Code != 200 || json.Unmarshal(claim.Body.Bytes(), &task) != nil {
		t.Fatal(claim.Code, claim.Body)
	}
	if task.ExecutionCapabilities.ContextProtocolVersion != diagnosis.ContextProtocolVersion {
		t.Fatal(task.ExecutionCapabilities)
	}
	payload := map[string]any{"job_id": j.ID, "run_id": task.Run.ID, "budget_action": "reserve", "inference": model.InferenceReservation{ModelID: "remote", InputTokens: 10, OutputTokens: 20, Estimated: true}}
	first := diagnosisRequest(s, "POST", "client/inference-budget", "squad-runtime-token", payload)
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body)
	}
	second := diagnosisRequest(s, "POST", "client/inference-budget", "squad-runtime-token", payload)
	if second.Code == 200 {
		t.Fatal("budget exceeded")
	}
	ctx := s.inferenceContext(context.Background(), j.ID, task.Run.ID, "foreign-runtime")
	if err := aicontext.ReserveInference(ctx, model.InferenceReservation{InputTokens: 1, OutputTokens: 1}); err == nil {
		t.Fatal("foreign runtime reserved")
	}
	saved, _ := s.store.GetDiagnosis(j.ID)
	if err := s.store.UpdateDiagnosis(j.ID, func(j *model.DiagnosisJob) error {
		if e := diagnosis.Fail(j, task.Run.ID, task.Run.RuntimeID, "simulate lost stream", time.Now()); e != nil {
			return e
		}
		return diagnosis.RetrySquadStage(j, task.Issue.ID, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	claim = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var retry diagnosis.Task
	if claim.Code != 200 || json.Unmarshal(claim.Body.Bytes(), &retry) != nil || retry.Run.ID == task.Run.ID {
		t.Fatal(claim.Code, claim.Body)
	}
	payload["run_id"] = retry.Run.ID
	if response := diagnosisRequest(s, "POST", "client/inference-budget", "squad-runtime-token", payload); response.Code == 200 {
		t.Fatal("retry reset quota")
	}
	if saved.InferenceBudget.Calls != 1 {
		t.Fatal(saved.InferenceBudget)
	}
}

func TestClaimWithoutMatchingCapabilityNeverAssumesNewProtocol(t *testing.T) {
	s, cfg := squadServer(t)
	for n := range cfg.Agents {
		cfg.Agents[n].ExecutorID = ""
	}
	runtimes, _ := s.store.ListDiagnosisRuntimes()
	for _, rt := range runtimes {
		if rt.ID == "squad-runtime" {
			rt.Agents = nil
			if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
				t.Fatal(err)
			}
		}
	}
	j, err := diagnosis.NewSquadJob("admin", "legacy protocol", "synthetic", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	response := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &task) != nil {
		t.Fatal(response.Code, response.Body)
	}
	if task.ExecutionCapabilities.ContextProtocolVersion != 1 {
		t.Fatal("unknown client assumed v3", task.ExecutionCapabilities)
	}
}
