package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestClientCompleteRetrySuccess(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "counter.txt")
	scriptPath := filepath.Join(tempDir, "flaky_agent.sh")

	script := fmt.Sprintf(`#!/bin/sh
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
if [ "$cnt" -lt 3 ]; then
  echo "transient error attempt $cnt" >&2
  exit 1
fi
echo '{"result":{"summary":"success after retry","verdict":"insufficient","unknowns":[],"memory":"done"}}'
`, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var completedCalled int32
	var failCalled int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/complete") {
			atomic.AddInt32(&completedCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:      "flaky",
				Kind:    "command",
				Command: scriptPath,
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-test",
		Issue: model.DiagnosisIssue{ID: "issue-1", Title: "test issue"},
		Run:   model.DiagnosisRun{ID: "run-1", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "flaky-agent", Executor: "remote", ExecutorID: "flaky"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 0 {
		t.Fatalf("expected 0 fail calls, got %d", atomic.LoadInt32(&failCalled))
	}
	if atomic.LoadInt32(&completedCalled) != 1 {
		t.Fatalf("expected 1 complete call, got %d", atomic.LoadInt32(&completedCalled))
	}

	countBytes, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("failed to read counter file: %v", err)
	}
	val, _ := strconv.Atoi(strings.TrimSpace(string(countBytes)))
	if val != 3 {
		t.Fatalf("expected exactly 3 attempts, got %d", val)
	}
}

func TestClientCompleteFatalPatternNoRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "fatal_counter.txt")
	scriptPath := filepath.Join(tempDir, "fatal_agent.sh")

	script := fmt.Sprintf(`#!/bin/sh
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
echo '{"error":"ACCOUNT QUOTA EXHAUSTED"}'
sleep 10
`, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var failCalled int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:                 "fatal-exec",
				Kind:               "command",
				Command:            scriptPath,
				FatalErrorPatterns: []string{"quota exhausted"},
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-fatal",
		Issue: model.DiagnosisIssue{ID: "issue-fatal", Title: "fatal issue"},
		Run:   model.DiagnosisRun{ID: "run-fatal", Deadline: time.Now().Add(2 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "fatal-agent", Executor: "remote", ExecutorID: "fatal-exec"},
	}

	start := time.Now()
	c.execute(context.Background(), task)
	if time.Since(start) > 8*time.Second {
		t.Fatalf("expected fail-fast execution without retries, took %v", time.Since(start))
	}
	if atomic.LoadInt32(&failCalled) != 1 {
		t.Fatalf("expected 1 fail report, got %d", atomic.LoadInt32(&failCalled))
	}
	countBytes, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("read counter: %v", err)
	}
	val, _ := strconv.Atoi(strings.TrimSpace(string(countBytes)))
	if val != 1 {
		t.Fatalf("expected exactly 1 attempt on fatal error pattern, got %d", val)
	}
}

func TestClientCompleteRetryExhausted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "counter_fail.txt")
	scriptPath := filepath.Join(tempDir, "always_fail.sh")

	script := fmt.Sprintf(`#!/bin/sh
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
echo "permanent error $cnt" >&2
exit 1
`, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var failCalled int32
	var failError string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			var payload struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			failError = payload.Error
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:      "failing",
				Kind:    "command",
				Command: scriptPath,
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-fail-test",
		Issue: model.DiagnosisIssue{ID: "issue-2", Title: "failing issue"},
		Run:   model.DiagnosisRun{ID: "run-2", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "fail-agent", Executor: "remote", ExecutorID: "failing"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 1 {
		t.Fatalf("expected 1 fail call, got %d", atomic.LoadInt32(&failCalled))
	}
	if !strings.Contains(failError, "permanent error 3") {
		t.Fatalf("expected failError to mention permanent error 3, got: %s", failError)
	}

	countBytes, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("failed to read counter file: %v", err)
	}
	val, _ := strconv.Atoi(strings.TrimSpace(string(countBytes)))
	if val != 3 {
		t.Fatalf("expected exactly 3 attempts before exhausting, got %d", val)
	}
}

func TestClientCompleteRetryMode2PreservesSession(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	recordFile := filepath.Join(tempDir, "calls.log")
	stateFile := filepath.Join(tempDir, "state.txt")
	t.Setenv("TEST_EXECUTOR_HELPER", "mode2-flaky-helper")
	t.Setenv("MODE2_RECORD_FILE", recordFile)
	t.Setenv("MODE2_STATE_FILE", stateFile)

	exe, _ := os.Executable()
	var completedCalled int32
	var failCalled int32
	var toolCalled int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/complete") {
			atomic.AddInt32(&completedCalled, 1)
			var payload struct {
				Result model.DiagnosisFinding `json:"result"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.Result.Verdict != "root_cause_identified" {
				t.Errorf("unexpected verdict in complete: %s", payload.Result.Verdict)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/tool") {
			atomic.AddInt32(&toolCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []string{"error.log"}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:         "codeagent-mode2",
				Kind:       "command",
				Command:    exe,
				InputMode:  "prompt_stdin",
				Model:      model.AIConfig{Model: "custom-model"},
				Args:       []string{"run", "-m", "{model}", "--session-id", "{session_id}"},
				ResumeArgs: []string{"resume", "-m", "{model}", "--session-id", "{session_id}"},
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-mode2-test",
		Issue: model.DiagnosisIssue{ID: "issue-834901b66fbc51e05c9f7836dcf21596", Title: "test issue"},
		Run:   model.DiagnosisRun{ID: "run-ebbce22dc8baf8c18f7d0f49ceaa41f1", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "codeagent-mode2", ExecutorID: "codeagent-mode2"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 0 {
		t.Fatalf("expected 0 fail calls, got %d", atomic.LoadInt32(&failCalled))
	}
	if atomic.LoadInt32(&completedCalled) != 1 {
		t.Fatalf("expected 1 complete call, got %d", atomic.LoadInt32(&completedCalled))
	}
	if atomic.LoadInt32(&toolCalled) != 1 {
		t.Fatalf("expected 1 tool call, got %d", atomic.LoadInt32(&toolCalled))
	}

	recBytes, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatalf("failed to read record file: %v", err)
	}
	calls := strings.Split(strings.TrimSpace(string(recBytes)), "\n")
	if len(calls) != 3 {
		t.Fatalf("expected exactly 3 invocations (run, resume attempt 1, resume attempt 2), got %d:\n%s", len(calls), string(recBytes))
	}
	if !strings.HasPrefix(calls[0], "run ") {
		t.Errorf("call 1 should be run, got: %s", calls[0])
	}
	if !strings.HasPrefix(calls[1], "resume ") {
		t.Errorf("call 2 should be resume, got: %s", calls[1])
	}
	if !strings.HasPrefix(calls[2], "resume ") {
		t.Errorf("call 3 (retry) should preserve resume, got: %s", calls[2])
	}
}

func TestClientInitialSessionCollisionRetryRotatesID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	exe, _ := os.Executable()
	collidingID := issueUUID("issue-collision-1")
	t.Setenv("TEST_EXECUTOR_HELPER", "collision-helper")
	t.Setenv("COLLIDING_SESSION_ID", collidingID)

	var completedCalled int32
	var failCalled int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/complete") {
			atomic.AddInt32(&completedCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:        "codeagent-collide",
				Kind:      "command",
				Command:   exe,
				InputMode: "prompt_stdin",
				Model:     model.AIConfig{Model: "custom-model"},
				Args:      []string{"run", "-m", "{model}", "--session-id", "{session_id}"},
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-collide-test",
		Issue: model.DiagnosisIssue{ID: "issue-collision-1", Title: "colliding issue"},
		Run:   model.DiagnosisRun{ID: "run-c1", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "codeagent-collide", ExecutorID: "codeagent-collide"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 0 {
		t.Fatalf("expected 0 fail calls, got %d", atomic.LoadInt32(&failCalled))
	}
	if atomic.LoadInt32(&completedCalled) != 1 {
		t.Fatalf("expected 1 complete call after session rotation, got %d", atomic.LoadInt32(&completedCalled))
	}
}

func TestBrokenSessionRotatesIDAcrossRuns(t *testing.T) {
	tempDir := t.TempDir()
	c := Client{WorkDir: tempDir, Token: "test-token"}
	e := Executor{
		ID:        "cmd-broken",
		Kind:      "command",
		Command:   "codeagent",
		InputMode: "prompt_stdin",
	}

	task1 := diagnosis.Task{
		JobID: "job-broken-test",
		Issue: model.DiagnosisIssue{ID: "issue-b2ad64a651206a57af89dde2ab7bbc51"},
		Run:   model.DiagnosisRun{ID: "run-1"},
		Agent: model.DiagnosisAgent{ID: "cmd-broken", ExecutorID: "cmd-broken"},
	}

	s1, err := c.issueSession(task1, e)
	if err != nil {
		t.Fatalf("issueSession 1 failed: %v", err)
	}
	initialID := s1.ID
	if initialID != issueUUID(task1.Issue.ID) {
		t.Fatalf("expected initialID %s, got %s", issueUUID(task1.Issue.ID), initialID)
	}

	// Mark session broken as happens when a run terminates with failure
	s1.Broken = true
	if err := s1.save(); err != nil {
		t.Fatalf("save s1 failed: %v", err)
	}

	// Run 2 starts for the same issue
	task2 := diagnosis.Task{
		JobID: "job-broken-test",
		Issue: model.DiagnosisIssue{ID: "issue-b2ad64a651206a57af89dde2ab7bbc51"},
		Run:   model.DiagnosisRun{ID: "run-2"},
		Agent: model.DiagnosisAgent{ID: "cmd-broken", ExecutorID: "cmd-broken"},
	}
	s2, err := c.issueSession(task2, e)
	if err != nil {
		t.Fatalf("issueSession 2 failed: %v", err)
	}

	if s2.ID == initialID {
		t.Fatalf("broken session did not rotate ID across runs; still %s", s2.ID)
	}
	if !validSessionID(s2.Kind, s2.ID) {
		t.Fatalf("rotated session ID %s is not a valid UUID", s2.ID)
	}
	if len(s2.Retired) == 0 || s2.Retired[0] != initialID {
		t.Fatalf("expected initialID to be in retired list, got: %v", s2.Retired)
	}
}

func TestClient_SquadCorrectionOnFalseTruncationRejection(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "counter.txt")
	promptLogFile := filepath.Join(tempDir, "prompt_received.txt")
	scriptPath := filepath.Join(tempDir, "leader_agent.sh")

	// The agent script records stdin to promptLogFile and checks attempt number.
	// Attempt 1: claims blocked due to false truncation.
	// Attempt 2: sees the rejection prompt and returns complete!
	script := fmt.Sprintf(`#!/bin/sh
cat >> "%s"
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
if [ "$cnt" -eq 1 ]; then
  echo '{"result":{"workflow_action":"blocked","summary":"报告被截断，需读取完整报告以核对C1-C6","memory":"blocked"}}'
  exit 0
fi
echo '{"result":{"workflow_action":"complete","summary":"验收通过","memory":"verified","report":"final deliverable"}}'
`, promptLogFile, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var completeCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/complete") {
			call := atomic.AddInt32(&completeCalls, 1)
			if call == 1 {
				// Reject first attempt with false truncation rejection message
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": "阶段交付报告已在平台完整记录（详见任务上下文及 task.squad.tasks）。严禁因报告截断返回 blocked 中断任务！请直接依据交付报告核对验收标准并决定 complete 或 dispatch 补充阶段",
				})
				return
			}
			// Accept corrected attempt
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "terminal": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:      "leader",
				Kind:    "command",
				Command: scriptPath,
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-truncation-correction",
		Kind:  "squad",
		Issue: model.DiagnosisIssue{ID: "issue-leader-rev"},
		Run:   model.DiagnosisRun{ID: "run-leader-rev", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Name: "Leader", ExecutorID: "leader"},
		Squad: &diagnosis.SquadContext{
			Tasks: []diagnosis.SquadTaskView{
				{
					ID:     "stage-1",
					Report: "Full C1-C6 stage report already provided",
					Status: "done",
				},
			},
		},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&completeCalls) != 2 {
		t.Fatalf("expected 2 complete calls (first rejected, second corrected in same session), got %d", completeCalls)
	}
	recorded, err := os.ReadFile(promptLogFile)
	if err != nil {
		t.Fatalf("failed to read prompt log: %v", err)
	}
	if !strings.Contains(string(recorded), "严禁再次返回 blocked") {
		t.Fatalf("expected prompt to contain correction guidance, got: %s", string(recorded))
	}
}
