package diagnosisclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type soloCmdTraceRecord struct {
	Args       []string `json:"args"`
	Stdin      string   `json:"stdin"`
	SessionID  string   `json:"session_id"`
	IsResume   string   `json:"is_resume"`
	SoloTurn   string   `json:"solo_turn"`
	SessionGen string   `json:"session_gen"`
}

func readSoloCmdTraces(t *testing.T, traceFile string) []soloCmdTraceRecord {
	t.Helper()
	raw, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read trace file failed: %v", err)
	}
	var out []soloCmdTraceRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec soloCmdTraceRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode trace line %q failed: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func runSoloCommandTurnForTest(t *testing.T, c *Client, e Executor, task diagnosis.Task) model.DiagnosisFinding {
	t.Helper()
	ws, err := NewTaskWorkspace(c.WorkDir, "rt", task.JobID, task.Issue.ID, task.Run.ID)
	if err != nil {
		t.Fatalf("NewTaskWorkspace failed: %v", err)
	}
	defer func() { _ = ws.Cleanup() }()

	var session *nativeSession
	if supportsNativeSessionForTask(task, e) {
		session, err = c.runSession(task, e, ws)
		if err != nil {
			t.Fatalf("runSession failed: %v", err)
		}
		task.NativeSessionActive = session.RanOnce
	}

	ctx := WithTaskMeta(context.Background(), TaskMeta{
		JobID:          task.JobID,
		RunID:          task.Run.ID,
		IssueID:        task.Issue.ID,
		AgentID:        task.Agent.ID,
		ExecutorID:     e.ID,
		Kind:           task.Kind,
		HasTools:       len(task.Tools) > 0,
		Workspace:      ws,
		SoloTurn:       task.SoloTurn,
		SoloSessionGen: task.SoloSessionGen,
	})

	execute := diagnosis.Execute
	if session != nil {
		execute = diagnosis.ExecuteSession
	}
	finding, err := execute(ctx, task, func(ctx context.Context, system, prompt string) (string, error) {
		if session != nil {
			return session.complete(ctx, system, prompt)
		}
		return c.commandCompleteIn(ctx, e, system, prompt, ws.WorkspaceDir, nil)
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("execute turn %d failed: %v", task.SoloTurn, err)
	}
	return finding
}

func TestSoloMultiTurnCommandExecutorModes(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("stateless command keeps system and receives full solo history", func(t *testing.T) {
		traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
		e := Executor{
			ID:        "cmd-stateless",
			Kind:      "command",
			Command:   exe,
			InputMode: "stdin",
			Args:      []string{"--stateless"},
			Env: map[string]string{
				"TEST_EXECUTOR_HELPER": "solo-cmd-multiturn-helper",
				"SOLO_CMD_TRACE_FILE":  traceFile,
			},
		}
		if isStatefulCommandExecutor(e) {
			t.Fatal("expected stateless command executor not to report stateful")
		}

		c := &Client{ManagerURL: "http://mgr", Token: "tok", WorkDir: t.TempDir()}
		turn1 := diagnosis.Task{
			Kind:     "solo",
			JobID:    "job-stateless",
			SoloTurn: 1,
			Issue:    model.DiagnosisIssue{ID: "iss-1", Kind: "solo_expert", Question: "第一轮问题", SoloTurn: 1},
			Run:      model.DiagnosisRun{ID: "run-1"},
			Agent:    model.DiagnosisAgent{ID: "storage", ExecutorID: e.ID, Instructions: "solo-stateless-role"},
		}
		if supportsNativeSessionForTask(turn1, e) {
			t.Fatal("expected stateless command executor not to use native session for solo")
		}
		_ = runSoloCommandTurnForTest(t, c, e, turn1)

		turn2 := turn1
		turn2.SoloTurn = 2
		turn2.Issue = model.DiagnosisIssue{ID: "iss-2", Kind: "solo_expert", Question: "第二轮追问具体参数", SoloTurn: 2}
		turn2.Run = model.DiagnosisRun{ID: "run-2"}
		turn2.SoloHistory = []diagnosis.SoloHistoryEntry{
			{Turn: 1, Prompt: "第一轮问题", Summary: "第一轮结论", Report: "这是第一轮详细分析正文"},
		}
		_ = runSoloCommandTurnForTest(t, c, e, turn2)

		traces := readSoloCmdTraces(t, traceFile)
		if len(traces) != 2 {
			t.Fatalf("expected 2 invocations, got %d", len(traces))
		}
		for i, tr := range traces {
			if tr.IsResume != "false" {
				t.Fatalf("turn %d stateless command should have TASK_IS_RESUME=false, got %q", i+1, tr.IsResume)
			}
			var env struct {
				System string `json:"system"`
				Prompt string `json:"prompt"`
			}
			if err := json.Unmarshal([]byte(tr.Stdin), &env); err != nil {
				t.Fatalf("expected JSON envelope with system & prompt on turn %d, err=%v", i+1, err)
			}
			if !strings.Contains(env.System, "solo-stateless-role") || strings.TrimSpace(env.Prompt) == "" {
				t.Fatalf("turn %d missing system role or prompt: sys=%q prompt=%q", i+1, env.System, env.Prompt)
			}
			if i == 1 {
				if tr.SoloTurn != "2" || !strings.Contains(env.Prompt, "这是第一轮详细分析正文") || !strings.Contains(env.Prompt, "第二轮追问具体参数") {
					t.Fatalf("expected stateless turn 2 prompt to contain turn 1 report + turn 2 follow-up, got solo_turn=%q prompt=%q", tr.SoloTurn, env.Prompt)
				}
			}
		}
	})

	t.Run("stateful mode 1 command reuses session_id and rotates on session_gen", func(t *testing.T) {
		traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
		e := Executor{
			ID:        "cmd-mode1",
			Kind:      "command",
			Command:   exe,
			InputMode: "prompt_stdin",
			Args:      []string{"--session", "{session_id}", "--resume={is_resume}", "--turn", "{solo_turn}"},
			Env: map[string]string{
				"TEST_EXECUTOR_HELPER": "solo-cmd-multiturn-helper",
				"SOLO_CMD_TRACE_FILE":  traceFile,
			},
		}
		c := &Client{ManagerURL: "http://mgr", Token: "tok", WorkDir: t.TempDir()}
		turn1 := diagnosis.Task{
			Kind:     "solo",
			JobID:    "job-mode1",
			SoloTurn: 1,
			Issue:    model.DiagnosisIssue{ID: "iss-1", Kind: "solo_expert", Question: "第一轮诊断", SoloTurn: 1},
			Run:      model.DiagnosisRun{ID: "run-1"},
			Agent:    model.DiagnosisAgent{ID: "storage", ExecutorID: e.ID, Instructions: "mode1-role"},
		}
		if !isStatefulCommandExecutor(e) || !supportsNativeSessionForTask(turn1, e) {
			t.Fatal("expected mode 1 command executor with {session_id}/{is_resume} to support native session")
		}
		_ = runSoloCommandTurnForTest(t, c, e, turn1)

		turn2 := turn1
		turn2.SoloTurn = 2
		turn2.Issue = model.DiagnosisIssue{ID: "iss-2", Kind: "solo_expert", Question: "第二轮继续追问", SoloTurn: 2}
		turn2.Run = model.DiagnosisRun{ID: "run-2"}
		turn2.SoloHistory = []diagnosis.SoloHistoryEntry{
			{Turn: 1, Prompt: "第一轮诊断", Summary: "第一轮摘要", Report: "ONLY_IN_TURN1_REPORT_BODY"},
		}
		_ = runSoloCommandTurnForTest(t, c, e, turn2)

		// Turn 3 with SoloSessionGen=1 must rotate session_id and clear resume flag
		turn3 := turn1
		turn3.SoloTurn = 3
		turn3.SoloSessionGen = 1
		turn3.Issue = model.DiagnosisIssue{ID: "iss-3", Kind: "solo_expert", Question: "重置会话后的首问", SoloTurn: 3, SoloSessionGen: 1}
		turn3.Run = model.DiagnosisRun{ID: "run-3"}
		_ = runSoloCommandTurnForTest(t, c, e, turn3)

		traces := readSoloCmdTraces(t, traceFile)
		if len(traces) != 3 {
			t.Fatalf("expected 3 invocations, got %d", len(traces))
		}
		t1, t2, t3 := traces[0], traces[1], traces[2]
		if t1.IsResume != "false" || !strings.Contains(t1.Stdin, "mode1-role") {
			t.Fatalf("turn 1 expected is_resume=false with system role, got %+v", t1)
		}
		if t2.IsResume != "true" || t2.SessionID == "" || t2.SessionID != t1.SessionID || t2.SoloTurn != "2" {
			t.Fatalf("turn 2 expected same session_id=%q and is_resume=true, got t2=%+v", t1.SessionID, t2)
		}
		if strings.Contains(t2.Stdin, "ONLY_IN_TURN1_REPORT_BODY") || !strings.Contains(t2.Stdin, "第二轮继续追问") {
			t.Fatalf("turn 2 stateful prompt should be incremental, got stdin=%q", t2.Stdin)
		}
		args2 := strings.Join(t2.Args, " ")
		if !strings.Contains(args2, "--session "+t1.SessionID) || !strings.Contains(args2, "--resume=true") || !strings.Contains(args2, "--turn 2") {
			t.Fatalf("unexpected mode 1 resume args: %q", args2)
		}
		if t3.IsResume != "false" || t3.SessionID == t1.SessionID || t3.SessionGen != "1" || !strings.Contains(t3.Stdin, "重置会话后的首问") {
			t.Fatalf("turn 3 session reset should allocate new session_id with is_resume=false and gen=1, got t3=%+v (t1.sid=%s)", t3, t1.SessionID)
		}
	})

	t.Run("stateful mode 2 command uses ResumeArgs on turn 2+", func(t *testing.T) {
		traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
		e := Executor{
			ID:         "cmd-mode2",
			Kind:       "command",
			Command:    exe,
			InputMode:  "raw_prompt",
			Args:       []string{"start", "--sid", "{session_id}"},
			ResumeArgs: []string{"resume", "--sid", "{session_id}", "--gen", "{solo_session_gen}"},
			Env: map[string]string{
				"TEST_EXECUTOR_HELPER": "solo-cmd-multiturn-helper",
				"SOLO_CMD_TRACE_FILE":  traceFile,
			},
		}
		c := &Client{ManagerURL: "http://mgr", Token: "tok", WorkDir: t.TempDir()}
		turn1 := diagnosis.Task{
			Kind:     "solo",
			JobID:    "job-mode2",
			SoloTurn: 1,
			Issue:    model.DiagnosisIssue{ID: "iss-1", Kind: "solo_expert", Question: "模式2首轮", SoloTurn: 1},
			Run:      model.DiagnosisRun{ID: "run-1"},
			Agent:    model.DiagnosisAgent{ID: "network", ExecutorID: e.ID, Instructions: "mode2-role"},
		}
		if !isStatefulCommandExecutor(e) || !supportsNativeSessionForTask(turn1, e) {
			t.Fatal("expected mode 2 command executor with ResumeArgs to support native session")
		}
		_ = runSoloCommandTurnForTest(t, c, e, turn1)

		turn2 := turn1
		turn2.SoloTurn = 2
		turn2.Issue = model.DiagnosisIssue{ID: "iss-2", Kind: "solo_expert", Question: "模式2追问", SoloTurn: 2}
		turn2.Run = model.DiagnosisRun{ID: "run-2"}
		turn2.SoloHistory = []diagnosis.SoloHistoryEntry{{Turn: 1, Prompt: "模式2首轮", Report: "首轮结果"}}
		_ = runSoloCommandTurnForTest(t, c, e, turn2)

		traces := readSoloCmdTraces(t, traceFile)
		if len(traces) != 2 {
			t.Fatalf("expected 2 invocations, got %d", len(traces))
		}
		if len(traces[0].Args) < 3 || traces[0].Args[0] != "start" || traces[0].IsResume != "false" {
			t.Fatalf("turn 1 should invoke start Args with is_resume=false, got %+v", traces[0])
		}
		if len(traces[1].Args) < 5 || traces[1].Args[0] != "resume" || traces[1].IsResume != "true" || traces[1].SessionID != traces[0].SessionID {
			t.Fatalf("turn 2 should invoke ResumeArgs with same session_id=%q and is_resume=true, got %+v", traces[0].SessionID, traces[1])
		}
	})
}

func TestValidSessionIDForCommandExecutor(t *testing.T) {
	if !validSessionID("command", "550e8400-e29b-41d4-a716-446655440000") {
		t.Fatal("expected UUID to be valid for command")
	}
	if !validSessionID("command", "cmd_sess:2026-turn1") {
		t.Fatal("expected safe custom command session token to be valid")
	}
	for _, bad := range []string{"../escape", "a/b", "has space", "bad;cmd", "abc"} {
		if validSessionID("command", bad) {
			t.Fatalf("expected unsafe or too-short command session ID %q to be rejected", bad)
		}
	}
}
