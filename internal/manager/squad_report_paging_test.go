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
	if _, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_squad_tasks", Offset: 1, SourceHash: diagnosis.ContentHash(report + "changed")}); e == nil {
		t.Fatal("mixed report versions accepted")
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
		if v.SourceHash != diagnosis.ContentHash(report) || v.OriginalBytes != len(report) {
			t.Fatal("missing content version")
		}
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
	ref := issue.ToolReceipts[len(issue.ToolReceipts)-1].ResultRef
	if ref == "" {
		t.Fatal("missing full result reference")
	}
	var full strings.Builder
	for cursor := 0; ; {
		data, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_tool_result", ID: ref, Offset: cursor, Limit: 7})
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Content string `json:"content"`
			Next    int    `json:"next_offset"`
			More    bool   `json:"has_more"`
		}
		if err = json.Unmarshal(data, &page); err != nil {
			t.Fatal(err)
		}
		full.WriteString(page.Content)
		if !page.More {
			break
		}
		if page.Next <= cursor {
			t.Fatal("non-advancing result cursor")
		}
		cursor = page.Next
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(out, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent["_result_ref"]) == 0 {
		t.Fatal("active model has no result reference")
	}
	delete(sent, "_result_ref")
	expected, _ := json.Marshal(sent)
	var stored map[string]json.RawMessage
	if err := json.Unmarshal([]byte(full.String()), &stored); err != nil {
		t.Fatal(err)
	}
	actual, _ := json.Marshal(stored)
	if string(actual) != string(expected) {
		t.Fatal("full tool result corrupted")
	}
	if _, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_tool_result", ID: ref, Limit: 1}); err == nil {
		t.Fatal("non-advancing page accepted")
	}
	if _, e = diagnosis.ActiveRun(saved, task.Run.ID, "squad-runtime", time.Now()); e != nil {
		t.Fatal(e)
	}
}
