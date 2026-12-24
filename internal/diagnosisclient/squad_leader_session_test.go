package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestNativeCaptureSetsRanOnce(t *testing.T) {
	cases := []struct {
		name      string
		kind      string
		output    string
		hint      string
		wantID    string
		wantExact bool
	}{
		{
			name:   "codex parsed thread.started",
			kind:   "codex",
			output: `{"type":"thread.started","thread_id":"11111111-2222-3333-4444-555555555555"}` + "\n",
			wantID: "11111111-2222-3333-4444-555555555555",
		},
		{
			name:   "claude parsed session_id",
			kind:   "claude",
			output: `{"type":"system","subtype":"init","session_id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}` + "\n",
			wantID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		},
		{
			name:   "opencode parsed sessionID",
			kind:   "opencode",
			output: `{"type":"step","sessionID":"ses_abc123def456"}` + "\n",
			wantID: "ses_abc123def456",
		},
		{
			name:   "codex hinted id",
			kind:   "codex",
			output: "",
			hint:   "99999999-8888-7777-6666-555555555555",
			wantID: "99999999-8888-7777-6666-555555555555",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := &nativeSession{
				JobID:      "job-1",
				IssueID:    "issue-1",
				ExecutorID: tc.kind + "-exec",
				Kind:       tc.kind,
				dir:        dir,
			}
			if err := s.captureWithHint([]byte(tc.output), tc.hint); err != nil {
				t.Fatalf("captureWithHint failed: %v", err)
			}
			if s.ID != tc.wantID || !s.RanOnce {
				t.Fatalf("expected ID=%q RanOnce=true, got ID=%q RanOnce=%t", tc.wantID, s.ID, s.RanOnce)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "session.json"))
			if err != nil {
				t.Fatalf("read session.json failed: %v", err)
			}
			var saved nativeSession
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatalf("unmarshal session.json failed: %v", err)
			}
			if !saved.RanOnce || saved.ID != tc.wantID {
				t.Fatalf("expected persisted RanOnce=true ID=%q, got RanOnce=%t ID=%q", tc.wantID, saved.RanOnce, saved.ID)
			}
		})
	}
}

func TestSquadLeaderSessionSurvivesReapAndCleanupInvalidatesWarmPool(t *testing.T) {
	var terminalFlag atomic.Bool
	var sessionStatusCalls atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "session-status":
			sessionStatusCalls.Add(1)
			fmt.Fprintf(w, `{"terminal":%t}`, terminalFlag.Load())
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer manager.Close()

	workDir := t.TempDir()
	e := Executor{
		ID:          "leader-cmd",
		Kind:        "command",
		Command:     "echo",
		SessionMode: "capture",
	}
	c := &Client{
		ManagerURL: manager.URL,
		Token:      "tok",
		HTTP:       manager.Client(),
		WorkDir:    workDir,
		Executors:  []Executor{e},
	}
	pool := c.ensureWarmPool()

	t1 := diagnosis.Task{
		JobID: "job-leader-reap",
		Kind:  "squad",
		Issue: model.DiagnosisIssue{ID: "issue-plan", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-1"},
		Agent: model.DiagnosisAgent{ID: "leader", ExecutorID: e.ID},
	}
	ws1 := &TaskWorkspace{InstanceID: "inst-1", WorkspaceDir: t.TempDir()}
	s1, err := c.runSession(t1, e, ws1)
	if err != nil {
		t.Fatalf("runSession round 1 failed: %v", err)
	}
	sessID := "11111111-2222-3333-4444-555555555555"
	s1.ID = sessID
	s1.RanOnce = true
	if err := s1.save(); err != nil {
		t.Fatalf("save session failed: %v", err)
	}
	pool.Release(e.ID, s1.WarmScopeKey, s1.ID, s1.Fingerprint)

	// Non-terminal session-status: reapSessions MUST keep session.json and warm pool entry alive.
	terminalFlag.Store(false)
	c.reapSessions(context.Background())
	if sessionStatusCalls.Load() == 0 {
		t.Fatalf("expected reapSessions to query session-status")
	}
	if _, err := os.Stat(filepath.Join(s1.dir, "session.json")); err != nil {
		t.Fatalf("expected non-terminal squad_leader session.json preserved, got err=%v", err)
	}

	t2 := t1
	t2.Issue.ID = "issue-dispatch"
	t2.Run.ID = "run-2"
	ws2 := &TaskWorkspace{InstanceID: "inst-2", WorkspaceDir: t.TempDir()}
	s2, err := c.runSession(t2, e, ws2)
	if err != nil {
		t.Fatalf("runSession round 2 failed: %v", err)
	}
	if s2.ID != sessID || !s2.RanOnce {
		t.Fatalf("expected round 2 to resume surviving session %s, got id=%s ranOnce=%t", sessID, s2.ID, s2.RanOnce)
	}

	// Terminal session-status: reapSessions MUST delete session.json AND invalidate warmPool.
	pool.Release(e.ID, s2.WarmScopeKey, s2.ID, s2.Fingerprint)
	terminalFlag.Store(true)
	c.reapSessions(context.Background())
	if _, err := os.Stat(filepath.Join(s2.dir, "session.json")); !os.IsNotExist(err) {
		t.Fatalf("expected terminal session.json removed, got err=%v", err)
	}

	// Even with a fresh runSession call, the deleted session MUST NOT be resurrected from warmPool.
	s3, err := c.runSession(t2, e, ws2)
	if err != nil {
		t.Fatalf("runSession after terminal reap failed: %v", err)
	}
	if s3.ID != "" || s3.RanOnce {
		t.Fatalf("expected deleted session not resurrected from warmPool, got id=%q ranOnce=%t", s3.ID, s3.RanOnce)
	}

	// Explicit cleanup also evicts warmPool entry by session ID even when WarmScopeKey differs.
	pool.Release(e.ID, "other-scope", sessID, "")
	s3.ID = sessID
	s3.WarmScopeKey = ""
	if err := s3.cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, ok := pool.Acquire(e.ID, "other-scope", ""); ok {
		t.Fatalf("expected cleanup to invalidate warmPool entry by session ID")
	}
}

func TestInheritedResumeGenericFailureRotatesImmediately(t *testing.T) {
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls.log")
	script := writeExecScript(t, dir, "resume-crash.sh", `
ARGS="$*"
echo "ARGS:$ARGS" >> "`+callsFile+`"
if echo "$ARGS" | grep -q "^resume "; then
  echo "exit status 1: generic resume crash" >&2
  exit 1
fi
echo '{"result":{"summary":"planned","memory":"round 2 done","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"check","verification":"logs"}]}}'
`)

	var completed atomic.Bool
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "heartbeat":
			fmt.Fprint(w, `{}`)
		case "complete":
			completed.Store(true)
			fmt.Fprint(w, `{"ok":true,"terminal":false}`)
		case "session-status":
			fmt.Fprint(w, `{"terminal":false}`)
		case "fail":
			fmt.Fprint(w, `{"ok":true,"terminal":false}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer manager.Close()

	e := Executor{
		ID:          "cmd-leader",
		Kind:        "command",
		Command:     script,
		InputMode:   "prompt_stdin",
		SessionMode: "always",
		Args:        []string{"run", "--session-id", "{session_id}", "--resume", "{is_resume}"},
		ResumeArgs:  []string{"resume", "--session-id", "{session_id}", "--resume", "{is_resume}"},
	}
	c := &Client{
		ManagerURL: manager.URL,
		Token:      "tok",
		HTTP:       manager.Client(),
		WorkDir:    dir,
		MaxRetries: 3,
		Executors:  []Executor{e},
	}

	staleID := "22222222-3333-4444-5555-666666666666"
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-resume-fallback",
		Issue: model.DiagnosisIssue{ID: "issue-dispatch", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-dispatch", Deadline: time.Now().Add(2 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", ExecutorID: e.ID, Instructions: "lead squad"},
	}
	ws := &TaskWorkspace{InstanceID: "inst-dispatch", WorkspaceDir: t.TempDir()}
	s, err := c.runSession(task, e, ws)
	if err != nil {
		t.Fatalf("runSession seed failed: %v", err)
	}
	s.ID = staleID
	s.RanOnce = true
	if err := s.save(); err != nil {
		t.Fatalf("save inherited session failed: %v", err)
	}

	c.execute(context.Background(), task)

	if !completed.Load() {
		t.Fatalf("expected task to rotate from failing inherited resume to fresh session and complete")
	}

	raw, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatalf("read calls.log failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 calls (inherited resume failure -> immediate fresh run), got %d:\n%s", len(lines), string(raw))
	}
	if !strings.HasPrefix(lines[0], "ARGS:resume ") || !strings.Contains(lines[0], staleID) {
		t.Fatalf("attempt 1 should try inherited resume with stale ID, got: %s", lines[0])
	}
	if !strings.HasPrefix(lines[1], "ARGS:run ") || !strings.Contains(lines[1], "--resume false") || strings.Contains(lines[1], staleID) {
		t.Fatalf("attempt 2 should immediately fall back to fresh run without stale ID, got: %s", lines[1])
	}
}

func TestFailedValidationCleansUpSessionAndWarmPool(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "bad-validation.sh", `
echo '{"session_id":"33333333-4444-5555-6666-777777777777","result":{"summary":"bad","memory":"bad","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"check","verification":"logs"}]}}'
`)

	var mu sync.Mutex
	var failedCalled bool
	var firstHeartbeatSession string
	var sawHeartbeat bool
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "heartbeat":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if !sawHeartbeat {
				sawHeartbeat = true
				if sid, ok := body["session_id"].(string); ok {
					firstHeartbeatSession = sid
				}
			}
			mu.Unlock()
			fmt.Fprint(w, `{}`)
		case "complete":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"validation rejected"}`)
		case "fail":
			mu.Lock()
			failedCalled = true
			mu.Unlock()
			fmt.Fprint(w, `{"ok":true,"terminal":false}`)
		case "session-status":
			fmt.Fprint(w, `{"terminal":false}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer manager.Close()

	e := Executor{
		ID:          "cmd-val",
		Kind:        "command",
		Command:     script,
		InputMode:   "prompt_stdin",
		SessionMode: "capture",
	}
	c := &Client{
		ManagerURL: manager.URL,
		Token:      "tok",
		HTTP:       manager.Client(),
		WorkDir:    dir,
		MaxRetries: 1,
		Executors:  []Executor{e},
	}

	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-val-fail",
		Issue: model.DiagnosisIssue{ID: "issue-val-1", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-val-1", Deadline: time.Now().Add(2 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", ExecutorID: e.ID, Instructions: "lead"},
	}

	c.execute(context.Background(), task)

	mu.Lock()
	gotFailed := failedCalled
	gotFirstHeartbeatSID := firstHeartbeatSession
	mu.Unlock()
	if !gotFailed {
		t.Fatalf("expected fail endpoint called when validation keeps failing")
	}
	if gotFirstHeartbeatSID != "" {
		t.Fatalf("expected unverified session_id omitted from initial heartbeat, got %q", gotFirstHeartbeatSID)
	}

	// Next retry runSession MUST start fresh (neither session.json nor warmPool retains the failed session).
	task2 := task
	task2.Run.ID = "run-val-2"
	ws2 := &TaskWorkspace{InstanceID: "inst-val-2", WorkspaceDir: t.TempDir()}
	s2, err := c.runSession(task2, e, ws2)
	if err != nil {
		t.Fatalf("runSession after failed validation failed: %v", err)
	}
	if s2.RanOnce || s2.ID != "" {
		t.Fatalf("expected failed run session cleaned up from disk and warmPool, got id=%q ranOnce=%t", s2.ID, s2.RanOnce)
	}
}

func TestCommandClaudePresetInjectsProjectDirEnv(t *testing.T) {
	dir := t.TempDir()
	claudeHome := filepath.Join(dir, "claude-home")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)

	envOut := filepath.Join(dir, "env.txt")
	script := writeExecScript(t, dir, "claude-preset.sh", `
echo "DIR=$CLAUDE_CONFIG_DIR" > "`+envOut+`"
echo "PROJ=$CLAUDE_CODE_PROJECT_DIR_NAME" >> "`+envOut+`"
echo '{"type":"result","subtype":"success","session_id":"44444444-5555-6666-7777-888888888888","result":"ok","is_error":false}'
`)

	e := Executor{
		ID:      "cmd-claude-preset",
		Kind:    "command",
		Preset:  "claude",
		Command: script,
	}
	c := &Client{WorkDir: dir, Token: "tok"}
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-claude-preset",
		Issue: model.DiagnosisIssue{ID: "issue-lead-1", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-1"},
		Agent: model.DiagnosisAgent{ID: "leader", ExecutorID: e.ID},
	}
	ws := &TaskWorkspace{InstanceID: "inst-1", WorkspaceDir: t.TempDir()}
	sess, err := c.runSession(task, e, ws)
	if err != nil {
		t.Fatalf("runSession failed: %v", err)
	}
	if sess.Home != claudeHome {
		t.Fatalf("expected session.Home=%q, got %q", claudeHome, sess.Home)
	}
	if _, err := sess.complete(context.Background(), "sys", "prompt"); err != nil {
		t.Fatalf("complete failed: %v", err)
	}
	raw, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("read env.txt failed: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, "DIR="+claudeHome) {
		t.Fatalf("expected CLAUDE_CONFIG_DIR=%q injected, got:\n%s", claudeHome, got)
	}
	if !strings.Contains(got, "PROJ="+sess.Project) {
		t.Fatalf("expected CLAUDE_CODE_PROJECT_DIR_NAME=%q injected, got:\n%s", sess.Project, got)
	}

	// Verify cleanup removes the isolated Claude project directory.
	projDir := filepath.Join(claudeHome, "projects", sess.Project)
	if err := os.MkdirAll(projDir, 0700); err != nil {
		t.Fatalf("mkdir projDir failed: %v", err)
	}
	if err := sess.cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, err := os.Stat(projDir); !os.IsNotExist(err) {
		t.Fatalf("expected cleanup to remove %s, got err=%v", projDir, err)
	}
}

func TestIsSessionNotFoundErrorExpandedPatterns(t *testing.T) {
	patterns := []string{
		"failed to load rollout for thread 123",
		"state db missing rollout",
		"No rollout found for thread",
		"thread not found",
		"no such session",
		"cannot resume session",
		"resume failed",
		"错误：会话不存在",
		"无法恢复会话 123",
	}
	for _, msg := range patterns {
		if !isSessionNotFoundError(fmt.Errorf("%s", msg)) {
			t.Fatalf("expected isSessionNotFoundError(%q) == true", msg)
		}
	}
}
