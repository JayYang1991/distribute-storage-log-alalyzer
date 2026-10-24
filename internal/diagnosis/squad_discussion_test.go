package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"strings"
	"testing"
	"time"
)

func TestSquadDiscussionIdentityScopeAndReplay(t *testing.T) {
	j := newSquadFixture(t)
	lead := squadClaim(t, j)
	f := squadResult("dispatch")
	f.Assignments = []model.SquadAssignment{{RequestID: "one", AgentID: "worker", Title: "one", Instructions: "one"}, {RequestID: "two", AgentID: "worker", Title: "two", Instructions: "two"}}
	finishSquad(t, j, lead, f)
	count := len(j.Messages)
	if err := Complete(j, lead.ID, lead.RuntimeID, f, 0, time.Now()); err != nil || len(j.Messages) != count {
		t.Fatal("completion replay duplicated discussion", err)
	}
	worker := squadClaim(t, j)
	other := j.Issues[3].ID
	if err := PostSquadDiscussion(j, "administrator", other, "private sibling note", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := PostSquadDiscussion(j, "administrator", j.Issues[0].ID, "shared task note", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := PostSquadAgentMessage(j, worker.ID, "wrong-runtime", "spoof", time.Now()); err == nil {
		t.Fatal("spoofed agent message accepted")
	}
	if err := PostSquadAgentMessage(j, worker.ID, worker.RuntimeID, "worker progress", time.Now()); err != nil {
		t.Fatal(err)
	}
	last := j.Messages[len(j.Messages)-1]
	if last.AgentID != "worker" || last.Author != "" || last.ThreadID != worker.IssueID {
		t.Fatal("message identity not derived from run")
	}
	task := MakeTask(j, *worker)
	for _, m := range task.Squad.Discussion {
		if m.Body == "private sibling note" {
			t.Fatal("sibling discussion leaked to worker")
		}
	}
	for _, g := range task.HumanGuidance {
		if g.Content == "private sibling note" {
			t.Fatal("sibling guidance leaked to worker")
		}
	}
	page, err := ReadSquadDiscussion(j, Issue(j, worker.IssueID), 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range page.Messages {
		if m.Body == "shared task note" {
			found = true
		}
		if m.Body == "private sibling note" {
			t.Fatal("paged discussion leaked sibling")
		}
	}
	if !found {
		t.Fatal("shared note unavailable")
	}
	if _, err = ReadSquadDiscussion(j, Issue(j, worker.IssueID), -1); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	finishSquad(t, j, worker, squadResult("complete"))
	next := squadClaim(t, j)
	finishSquad(t, j, next, squadResult("complete"))
	review := squadClaim(t, j)
	finishSquad(t, j, review, squadResult("complete"))
	runs := len(j.Runs)
	guides := len(j.HumanGuidance)
	if err := PostSquadDiscussion(j, "auditor", j.Issues[0].ID, "post-delivery review", time.Now()); err != nil {
		t.Fatal(err)
	}
	if j.Issues[0].Status != "done" || len(j.Runs) != runs || len(j.HumanGuidance) != guides {
		t.Fatal("discussion reopened delivered workflow")
	}
	if err := PostSquadDiscussion(j, "admin", "missing", "note", time.Now()); err == nil {
		t.Fatal("unknown thread accepted")
	}
	if err := PostSquadDiscussion(j, "admin", "", strings.Repeat("x", 4001), time.Now()); err == nil {
		t.Fatal("unbounded discussion accepted")
	}
}

func TestSquadDiscussionPagingAndBoundedContext(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	body := strings.Repeat("a", 3000)
	for n := 0; n < 25; n++ {
		if err := PostSquadAgentMessage(j, r.ID, r.RuntimeID, body, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	context := SquadDiscussion(j, Issue(j, r.IssueID))
	if len(context) != 20 || len(context[0].Body) >= len(body) {
		t.Fatal("discussion task context not bounded")
	}
	after, total := 0, 0
	for {
		page, err := ReadSquadDiscussion(j, Issue(j, r.IssueID), after)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range page.Messages {
			if m.Body != body {
				t.Fatal("paged message lost full content")
			}
		}
		total += len(page.Messages)
		after = page.NextSequence
		if !page.HasMore {
			break
		}
	}
	if total != 25 {
		t.Fatalf("lost discussion pages: %d", total)
	}
}
