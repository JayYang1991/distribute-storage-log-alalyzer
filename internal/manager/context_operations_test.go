package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
	"time"
)

func TestManagedMutationReusesDurableResult(t *testing.T) {
	s, cfg := squadServer(t)
	job, err := diagnosis.NewSquadJob("admin", "journal", "post once", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	claim := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if claim.Code != 200 || json.Unmarshal(claim.Body.Bytes(), &task) != nil {
		t.Fatal(claim.Body)
	}
	req := diagnosis.ToolRequest{Name: "post_squad_message", Summary: "one durable message"}
	for n := 0; n < 2; n++ {
		if _, err := s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", req); err != nil {
			t.Fatal(err)
		}
	}
	saved, _ := s.store.GetDiagnosis(job.ID)
	count := 0
	for _, m := range saved.Messages {
		if m.Body == req.Summary {
			count++
		}
	}
	if count != 1 {
		t.Fatal("duplicate side effect", count)
	}
	operations, err := s.store.ListContextOperations(job.ID)
	if err != nil || len(operations) != 1 || operations[0].State != "completed" {
		t.Fatal(operations, err)
	}
	if diagnosis.Issue(saved, task.Issue.ID).UnverifiedOperations != 0 {
		t.Fatal("completed operation remains unresolved")
	}
	// A persisted intent without a result prevents replay, regardless of model memory.
	req.Summary = "uncertain message"
	raw, _ := json.Marshal(req)
	if _, _, err := s.store.BeginContextOperation(job.ID, task.Issue.ID, task.Run.ID, req.Name, raw, func(*model.DiagnosisJob) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", req); err == nil {
		t.Fatal("uncertain operation replayed")
	}
}

func TestClientOperationProtocolCommitsAndReplaysResult(t *testing.T) {
	s, cfg := squadServer(t)
	j, err := diagnosis.NewSquadJob("admin", "client journal", "synthetic", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j.Kind = "diagnosis"
	stage := &j.Issues[1]
	stage.Status = "in_progress"
	now := time.Now()
	j.Runs = []model.DiagnosisRun{{ID: "journal-run", IssueID: stage.ID, RuntimeID: "squad-runtime", Status: "running", StartedAt: now, LeaseUntil: now.Add(time.Minute), Deadline: now.Add(time.Hour)}}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	tool := diagnosis.ToolRequest{Name: "request_log_materialization", File: "synthetic.log"}
	request := map[string]any{"job_id": j.ID, "run_id": "journal-run", "tool": tool}
	begin := diagnosisRequest(s, "POST", "client/begin-operation", "squad-runtime-token", request)
	var operation struct {
		Key    string          `json:"key"`
		State  string          `json:"state"`
		Output json.RawMessage `json:"output"`
	}
	if begin.Code != 200 || json.Unmarshal(begin.Body.Bytes(), &operation) != nil || operation.State != "executing" {
		t.Fatal(begin.Code, begin.Body)
	}
	saved := diagnosisRequest(s, "POST", "client/context-result", "squad-runtime-token", map[string]any{"job_id": j.ID, "run_id": "journal-run", "tool": tool, "operation_key": operation.Key, "tool_output": map[string]any{"materialized": true}})
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body)
	}
	replay := diagnosisRequest(s, "POST", "client/begin-operation", "squad-runtime-token", request)
	if replay.Code != 200 || json.Unmarshal(replay.Body.Bytes(), &operation) != nil || operation.State != "completed" || len(operation.Output) == 0 {
		t.Fatal(replay.Code, replay.Body)
	}
	job, _ := s.store.GetDiagnosis(j.ID)
	if diagnosis.Issue(job, stage.ID).UnverifiedOperations != 0 {
		t.Fatal("committed result still blocks completion")
	}
}
