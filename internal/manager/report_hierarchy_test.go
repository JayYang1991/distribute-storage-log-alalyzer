package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestReportHierarchyToolReadsOriginalSourcesByScope(t *testing.T) {
	s, cfg := squadServer(t)
	j, err := diagnosis.NewSquadJob("admin", "hierarchy", "synthetic", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 8; n++ {
		id := fmt.Sprintf("source-%d", n)
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: id, Kind: "squad_member", AgentID: "worker", Status: "done", Result: &model.DiagnosisFinding{Summary: "navigation", Report: strings.Repeat("original source", 3000)}})
		j.Issues[1].Dependencies = append(j.Issues[1].Dependencies, id)
	}
	diagnosis.RefreshSquadReportHierarchy(j)
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	response := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &task) != nil {
		t.Fatal(response.Code, response.Body)
	}
	group := task.Squad.ReportGroups[0]
	raw, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, task.Run.RuntimeID, diagnosis.ToolRequest{Name: "read_squad_report_group", ID: group.ID, Query: group.Hash})
	if err != nil {
		t.Fatal(err)
	}
	var got model.SquadReportGroup
	if json.Unmarshal(raw, &got) != nil || got.Hash != group.Hash || len(got.Entries) != 4 {
		t.Fatal(string(raw))
	}
	// Task offsets retain their original meaning despite the bounded prompt view.
	raw, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, task.Run.RuntimeID, diagnosis.ToolRequest{Name: "read_squad_tasks", Offset: 1, Limit: 1000})
	if err != nil || !strings.Contains(string(raw), "original source") || !strings.Contains(string(raw), "report_has_more") {
		t.Fatal(string(raw), err)
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "foreign-runtime", diagnosis.ToolRequest{Name: "read_squad_report_group", ID: group.ID}); err == nil {
		t.Fatal("foreign runtime read report hierarchy")
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, task.Run.RuntimeID, diagnosis.ToolRequest{Name: "read_squad_report_group", ID: group.ID, Query: "stale-hash"}); err == nil {
		t.Fatal("stale hash read")
	}
}
