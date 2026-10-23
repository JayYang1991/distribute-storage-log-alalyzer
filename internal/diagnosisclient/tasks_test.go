package diagnosisclient

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
)

func TestActiveTaskLifecycleTracking(t *testing.T) {
	client := &Client{}

	// Initially empty
	tasks := client.GetActiveTasks()
	if len(tasks) != 0 {
		t.Fatalf("expected 0 active tasks, got %d", len(tasks))
	}

	start1 := time.Now().Add(-10 * time.Second)
	start2 := time.Now().Add(-5 * time.Second)

	task1 := &ActiveTask{
		JobID:         "job-100",
		IssueID:       "issue-200",
		IssueTitle:    "Ceph OSD Latency Spike",
		Component:     "ceph-osd",
		RunID:         "run-301",
		Attempt:       1,
		AgentID:       "ceph-expert",
		AgentName:     "Ceph Storage Expert",
		ExecutorID:    "codex",
		ExecutorKind:  "codex",
		StartedAt:     start1,
		UpdatedAt:     start1,
		Phase:         "initializing",
		Step:          0,
		CurrentAction: "分配隔离工作目录",
	}

	task2 := &ActiveTask{
		JobID:         "job-100",
		IssueID:       "issue-201",
		IssueTitle:    "MON Quorum Election",
		Component:     "ceph-mon",
		RunID:         "run-302",
		Attempt:       2,
		AgentID:       "mon-expert",
		AgentName:     "Ceph Monitor Expert",
		ExecutorID:    "api",
		ExecutorKind:  "api",
		StartedAt:     start2,
		UpdatedAt:     start2,
		Phase:         "initializing",
		Step:          0,
		CurrentAction: "准备会话",
	}

	client.trackTaskStart(task1)
	client.trackTaskStart(task2)

	tasks = client.GetActiveTasks()
	if len(tasks) != 2 {
		t.Fatalf("expected 2 active tasks, got %d", len(tasks))
	}
	// Ordered by StartedAt
	if tasks[0].RunID != "run-301" || tasks[1].RunID != "run-302" {
		t.Fatalf("tasks not sorted by StartedAt: got %v, %v", tasks[0].RunID, tasks[1].RunID)
	}

	// Update task1
	client.trackTaskUpdate("run-301", func(tk *ActiveTask) {
		tk.Phase = "tool"
		tk.Step = 1
		tk.CurrentAction = "执行诊断工具 search_logs (query=timeout)"
		tk.LastOutput = "found 5 timeout occurrences in ceph-osd.3.log"
	})

	tasks = client.GetActiveTasks()
	if tasks[0].Phase != "tool" || tasks[0].Step != 1 || tasks[0].CurrentAction != "执行诊断工具 search_logs (query=timeout)" {
		t.Fatalf("task1 update not reflected: %+v", tasks[0])
	}
	if tasks[0].LastOutput != "found 5 timeout occurrences in ceph-osd.3.log" {
		t.Fatalf("unexpected last output: %s", tasks[0].LastOutput)
	}

	// End task1
	client.trackTaskEnd("run-301")
	tasks = client.GetActiveTasks()
	if len(tasks) != 1 || tasks[0].RunID != "run-302" {
		t.Fatalf("expected only task2 remaining, got: %+v", tasks)
	}

	// End task2
	client.trackTaskEnd("run-302")
	tasks = client.GetActiveTasks()
	if len(tasks) != 0 {
		t.Fatalf("expected 0 active tasks after cleanup, got %d", len(tasks))
	}
}

func TestToolBriefFormatting(t *testing.T) {
	req := diagnosis.ToolRequest{
		Name:      "request_log_materialization",
		File:      "/var/log/ceph/ceph-osd.3.log",
		StartLine: 120,
	}
	brief := formatToolBrief(req)
	if brief != "file=ceph-osd.3.log, line=120" {
		t.Fatalf("unexpected tool brief: %s", brief)
	}

	req2 := diagnosis.ToolRequest{
		Name:  "search_logs",
		Query: "heartbeat check failed on peer",
	}
	brief2 := formatToolBrief(req2)
	if brief2 != "query=heartbeat check failed..." {
		t.Fatalf("unexpected tool brief: %s", brief2)
	}
}

func TestTailSnippet(t *testing.T) {
	res := tailSnippet("hello", "world", 20)
	if res != "hello world" {
		t.Fatalf("expected 'hello world', got %q", res)
	}

	resLong := tailSnippet("1234567890", "abcdefghijklmnopqrstuvwxyz", 10)
	if len(resLong) > 13 || resLong[:3] != "..." {
		t.Fatalf("expected truncated snippet, got %q", resLong)
	}
}
