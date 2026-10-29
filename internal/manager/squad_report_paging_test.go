package manager

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSquadReportPagingAndDurableReceipts(t *testing.T) {
	s, cfg := squadServer(t)
	j, err := diagnosis.NewSquadJob("admin", "paging", "read full report", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	report := strings.Repeat("中文证据abc", 5000)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: "prior", Kind: "squad_member", AgentID: "worker", Status: "done", Memory: "persistent decision 中文", Result: &model.DiagnosisFinding{Summary: "prior", Report: report}})
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil {
		t.Fatal(w.Body)
	}
	offset := 0
	var recovered strings.Builder
	for {
		out, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_squad_tasks", Offset: 1, FileOffset: offset, Limit: 997})
		if e != nil {
			t.Fatal(e)
		}
		var page struct {
			Tasks []diagnosis.SquadTaskView `json:"tasks"`
		}
		if json.Unmarshal(out, &page) != nil || len(page.Tasks) != 1 {
			t.Fatal(string(out))
		}
		v := page.Tasks[0]
		recovered.WriteString(v.Report)
		if !v.ReportHasMore {
			break
		}
		if v.ReportNextOffset <= offset {
			t.Fatal("cursor did not advance")
		}
		offset = v.ReportNextOffset
	}
	for _, req := range []diagnosis.ToolRequest{{Name: "read_squad_tasks", Offset: -1}, {Name: "read_squad_tasks", Offset: 1, Limit: 1}, {Name: "read_squad_tasks", Offset: 1, FileOffset: -1}, {Name: "read_squad_tasks", Offset: 1, FileOffset: 1}, {Name: "read_squad_tasks", Offset: 1, Query: "invalid"}} {
		if _, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", req); e == nil {
			t.Fatalf("invalid paging accepted: %+v", req)
		}
	}
	out, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_squad_tasks", Offset: 1, Query: "memory"})
	if e != nil || !strings.Contains(string(out), "persistent decision") {
		t.Fatalf("full memory unavailable: %s %v", out, e)
	}
	if recovered.String() != report {
		t.Fatal("UTF-8 report paging corrupted report")
	}
	saved, e := s.store.GetDiagnosis(j.ID)
	if e != nil {
		t.Fatal(e)
	}
	issue := diagnosis.Issue(saved, task.Issue.ID)
	if len(issue.ToolReceipts) == 0 || issue.ToolReceipts[len(issue.ToolReceipts)-1].Tool != "read_squad_tasks" {
		t.Fatal("tool outcomes not persisted")
	}
	if _, e = diagnosis.ActiveRun(saved, task.Run.ID, "squad-runtime", time.Now()); e != nil {
		t.Fatal(e)
	}
}
