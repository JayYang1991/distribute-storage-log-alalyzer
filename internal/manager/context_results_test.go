package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
)

func TestClientResultEndpointPreservesScopeAndLease(t *testing.T) {
	s, cfg := squadServer(t)
	j, err := diagnosis.NewSquadJob("admin", "local-results", "preserve results", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	claim := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if claim.Code != 200 || json.Unmarshal(claim.Body.Bytes(), &task) != nil {
		t.Fatal(claim.Body)
	}
	request := map[string]any{"job_id": j.ID, "run_id": task.Run.ID, "tool": diagnosis.ToolRequest{Name: "run_log_analysis"}, "tool_output": json.RawMessage(`{"analysis_id":"a","count":100}`)}
	saved := diagnosisRequest(s, "POST", "client/context-result", "squad-runtime-token", request)
	var result struct {
		Ref string `json:"result_ref"`
	}
	if saved.Code != 200 || json.Unmarshal(saved.Body.Bytes(), &result) != nil || result.Ref == "" {
		t.Fatal(saved.Code, saved.Body)
	}
	out, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_tool_result", ID: result.Ref})
	if err != nil || len(out) == 0 {
		t.Fatal(err)
	}
	if err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		for n := range job.Runs {
			job.Runs[n].Status = "failed"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rejected := diagnosisRequest(s, "POST", "client/context-result", "squad-runtime-token", request)
	if rejected.Code == 200 {
		t.Fatal("retired execution persisted result")
	}
}
