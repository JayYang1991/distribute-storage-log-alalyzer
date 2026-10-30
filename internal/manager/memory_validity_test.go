package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"testing"
)

func TestMemoryAPIHidesInvalidHistoryAndEnforcesStageScope(t *testing.T) {
	s, cfg := squadServer(t)
	j, err := diagnosis.NewSquadJob("admin", "memory", "verify memory", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j.Acceptance = nil
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "outside", Kind: "squad_member", AgentID: "worker", Status: "done", MemoryRecords: []model.DiagnosisMemoryRecord{{ID: "secret", Kind: "decision", Content: "private"}}})
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatal(w.Body)
	}
	record := &model.DiagnosisMemoryRecord{ID: "D1", Kind: "decision", Content: "current decision"}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "append_memory", MemoryRecord: record}); err != nil {
		t.Fatal(err)
	}
	var viewHash string
	query := func(mode string) []model.DiagnosisMemoryRecord {
		t.Helper()
		raw, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_memory", Query: mode})
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Records    []model.DiagnosisMemoryRecord `json:"records"`
			SourceHash string                        `json:"source_hash"`
		}
		if json.Unmarshal(raw, &page) != nil {
			t.Fatal(string(raw))
		}
		viewHash = page.SourceHash
		return page.Records
	}
	current := query("")
	if len(current) != 1 || current[0].Status != "valid" || len(current[0].Sources) != 1 {
		t.Fatal(current)
	}
	if err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error { diagnosis.Issue(job, task.Run.IssueID).MemoryEpoch++; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_memory", SourceHash: viewHash}); err == nil {
		t.Fatal("mixed validity view accepted")
	}
	if len(query("")) != 0 {
		t.Fatal("stale record exposed as current")
	}
	history := query("history")
	if len(history) != 1 || history[0].Status != "stale" {
		t.Fatal("history missing status", history)
	}
	// Scope checks apply even when requesting historical records.
	if err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		diagnosis.Issue(job, task.Run.IssueID).Kind = "squad_member"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_memory", ID: "outside", Query: "history"}); err == nil {
		t.Fatal("unauthorized history read allowed")
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_memory", Query: "invalid"}); err == nil {
		t.Fatal("unknown query accepted")
	}
}
