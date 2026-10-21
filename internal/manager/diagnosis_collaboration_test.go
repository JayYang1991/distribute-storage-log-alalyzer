package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// Exercise the same authenticated HTTP contract consumed by every CLI adapter.
func TestDiagnosisCollaborationRemoteRoundTrip(t *testing.T) {
	s, wf := diagnosisServer(t)
	h := sha256.Sum256([]byte("collaboration-token"))
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: "shared", Approved: true, TokenHash: hex.EncodeToString(h[:])}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "remote", RuntimeIDs: []string{"shared"}, Instructions: "检查磁盘证据"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	claim := func() diagnosis.Task {
		t.Helper()
		w := diagnosisRequest(s, "POST", "client/claim", "collaboration-token", struct{}{})
		var task diagnosis.Task
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.Run.ID == "" {
			t.Fatalf("claim: %d %s", w.Code, w.Body)
		}
		return task
	}
	tool := func(task diagnosis.Task, req diagnosis.ToolRequest) string {
		t.Helper()
		w := diagnosisRequest(s, "POST", "client/tool", "collaboration-token", map[string]any{"job_id": j.ID, "run_id": task.Run.ID, "tool": req})
		if w.Code != 200 {
			t.Fatalf("tool: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	complete := func(task diagnosis.Task) {
		t.Helper()
		f := model.DiagnosisFinding{Summary: "待补充证据", Verdict: "insufficient", Memory: "保留磁盘排查结果", Unknowns: []string{"日志不足"}}
		w := diagnosisRequest(s, "POST", "client/complete", "collaboration-token", map[string]any{"job_id": j.ID, "run_id": task.Run.ID, "result": f, "revision": task.Issue.MemoryRevision})
		if w.Code != 200 {
			t.Fatalf("complete: %d %s", w.Code, w.Body)
		}
	}
	first := claim()
	if roster := tool(first, diagnosis.ToolRequest{Name: "list_collaborators"}); !strings.Contains(roster, first.Issue.ID) || !strings.Contains(roster, "检查磁盘证据") {
		t.Fatal("missing roster", roster)
	}
	req := diagnosis.ToolRequest{Name: "request_verification", Verification: &model.DiagnosisFollowup{RequestID: "check", TargetIssueID: first.Issue.ID, Question: "时间是否一致？"}}
	response := tool(first, req)
	if response != tool(first, req) {
		t.Fatal("retried request created duplicate child")
	}
	bad := *req.Verification
	bad.Question = "changed"
	w := diagnosisRequest(s, "POST", "client/tool", "collaboration-token", map[string]any{"job_id": j.ID, "run_id": first.Run.ID, "tool": diagnosis.ToolRequest{Name: "request_verification", Verification: &bad}})
	if w.Code != 409 {
		t.Fatalf("changed retry key: %d %s", w.Code, w.Body)
	}
	stored, err := s.store.GetDiagnosis(j.ID)
	if err != nil || len(stored.Messages) != 1 || len(stored.Issues) != 4 {
		t.Fatal("conflict was not atomic", err)
	}
	complete(first)
	child := claim()
	if child.Issue.Kind != "verification" || child.Issue.SourceIssueID != first.Issue.ID {
		t.Fatal("wrong child", child.Issue)
	}
	w = diagnosisRequest(s, "POST", "client/tool", "collaboration-token", map[string]any{"job_id": j.ID, "run_id": child.Run.ID, "tool": diagnosis.ToolRequest{Name: "read_log_context", File: "private.log", StartLine: 1}})
	if w.Code == 200 {
		t.Fatal("collaboration expanded log permission")
	}
	complete(child)
	resumed := claim()
	if resumed.Issue.ID != first.Issue.ID || resumed.Run.ID == first.Run.ID || len(resumed.Collaboration.Messages) != 2 {
		t.Fatal("requester not resumed with replies", resumed)
	}
	if inbox := tool(resumed, diagnosis.ToolRequest{Name: "read_collaboration"}); !strings.Contains(inbox, `"kind":"reply"`) {
		t.Fatal("reply not readable", inbox)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "collaboration-token", map[string]string{"job_id": j.ID, "issue_id": first.Issue.ID})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":false`) {
		t.Fatal("native session retired while waiting", w.Body)
	}
	if _, err = s.diagnosisTool(context.Background(), j.ID, first.Run.ID, "shared", req); err != diagnosis.ErrConflict {
		t.Fatal("late dispatch accepted", err)
	}
	complete(resumed)
	sre := claim()
	if sre.Issue.Kind != "synthesis" {
		t.Fatal("SRE ran before requester settled")
	}
	complete(sre)
	stored, err = s.store.GetDiagnosis(j.ID)
	if err != nil || stored.Issues[0].Status != "done" || len(stored.Messages) != 2 {
		t.Fatal("dialogue did not settle", err)
	}
}
