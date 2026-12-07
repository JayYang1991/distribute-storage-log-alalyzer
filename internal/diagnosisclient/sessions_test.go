package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// A real child process verifies cwd, resume arguments, persisted history and
// incremental stdin on both operating systems, without calling a paid model.
func runNativeSessionHelper(kind string) int {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println("2.1.234 (Claude Code)")
		return 0
	}
	if len(os.Args) == 4 && os.Args[1] == "session" && os.Args[2] == "delete" {
		if os.Remove(filepath.Join(os.Getenv("TEST_NATIVE_ROOT"), os.Args[3])) != nil {
			fmt.Fprintln(os.Stderr, "Session not found: "+os.Args[3])
			return 1
		}
		return 0
	}
	cwd, _ := os.Getwd()
	args := strings.Join(os.Args[1:], " ")
	resuming := strings.Contains(args, "--resume ") || strings.Contains(args, "--session ") || strings.Contains(args, " resume ")
	hash := diagnosis.ID("")
	id := hash[:8] + "-" + hash[8:12] + "-" + hash[12:16] + "-" + hash[16:20] + "-" + hash[20:]
	if kind == "opencode" {
		id = "ses_" + hash
	}
	input, _ := io.ReadAll(os.Stdin)
	previous, _ := os.ReadFile("helper-history")
	if !resuming {
		if !strings.Contains(string(input), "test-role") || strings.Contains(args, "--resume") || strings.Contains(args, "--session ") || strings.Contains(args, "exec resume") {
			return 8
		}
	} else {
		savedID, err := os.ReadFile("helper-id")
		if err != nil {
			return 7
		}
		id = string(savedID)
		flag := "--resume " + id
		if kind == "opencode" {
			flag = "--session " + id
		}
		if kind == "codex" {
			flag = "resume " + id + " -"
		}
		if !strings.Contains(args, flag) || strings.Contains(string(input), "\n\nTask:\n") {
			return 7
		}
	}
	if os.WriteFile("helper-id", []byte(id), 0600) != nil {
		return 5
	}
	if strings.Contains(args, "--ephemeral") || strings.Contains(args, "--no-session-persistence") {
		return 6
	}
	log, _ := json.Marshal(string(input))
	if os.WriteFile("helper-history", append(previous, append(log, '\n')...), 0600) != nil {
		return 5
	}
	answer := `{"tool":{"name":"list_component_logs"},"memory":"round one memory"}`
	if os.Getenv("TEST_NATIVE_TOOL") == "global_search" {
		answer = `{"tool":{"name":"global_search","terms":["disk","timeout"],"operator":"AND"},"memory":"round one memory"}`
	}
	if resuming {
		answer = `{"result":{"summary":"done","verdict":"insufficient","unknowns":["missing logs"],"memory":"round two memory"}}`
	}
	var nativePath string
	switch kind {
	case "codex":
		nativePath = filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "rollout-test-"+id+".jsonl")
		fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":%q}\n", id)
		b, _ := json.Marshal(map[string]interface{}{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": answer}})
		fmt.Println(string(b))
	case "claude":
		nativePath = filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", os.Getenv("CLAUDE_CODE_PROJECT_DIR_NAME"), id+".jsonl")
		b, _ := json.Marshal(map[string]interface{}{"session_id": id, "result": answer, "is_error": false})
		fmt.Println(string(b))
	case "opencode":
		nativePath = filepath.Join(os.Getenv("TEST_NATIVE_ROOT"), id)
		b, _ := json.Marshal(map[string]interface{}{"type": "text", "sessionID": id, "part": map[string]string{"id": "part", "text": answer}})
		fmt.Println(string(b))
		fmt.Printf("{\"type\":\"step_finish\",\"sessionID\":%q,\"part\":{\"reason\":\"stop\"}}\n", id)
	}
	if os.MkdirAll(filepath.Dir(nativePath), 0700) != nil {
		return 3
	}
	meta, _ := json.Marshal(map[string]interface{}{"type": "session_meta", "payload": map[string]string{"id": id, "cwd": cwd}})
	if os.WriteFile(nativePath, append(meta, '\n'), 0600) != nil {
		return 2
	}
	return 0
}

func disableNativeHelperExitDelay(t *testing.T) {
	t.Helper()
	// The supervisor and fake CLI both re-exec this race-instrumented binary.
	// Their default one-second exit sleeps otherwise exhaust the two-second
	// Claude version probe even though the helper has already returned a version.
	// Keep race detection enabled; remove only the child processes' exit delay.
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
}

func TestNativeIssueSessions(t *testing.T) {
	disableNativeHelperExitDelay(t)
	for _, kind := range []string{"codex", "claude", "opencode"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("TEST_EXECUTOR_HELPER", "session-"+kind)
			home := t.TempDir()
			unrelated := filepath.Join(home, "auth-and-unrelated-state")
			if err := os.WriteFile(unrelated, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", home)
			t.Setenv("TEST_NATIVE_ROOT", home)
			exe, _ := os.Executable()
			e := Executor{ID: "expert", Kind: kind, Command: exe}
			var terminal atomic.Bool
			manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "session-status") {
					t.Error("unexpected request", r.URL)
					w.WriteHeader(400)
					return
				}
				json.NewEncoder(w).Encode(map[string]bool{"terminal": terminal.Load()})
			}))
			defer manager.Close()
			c := Client{ManagerURL: manager.URL, Token: "runtime", WorkDir: t.TempDir(), Executors: []Executor{e}, HTTP: manager.Client()}
			task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue"}, Agent: model.DiagnosisAgent{ID: "expert", Instructions: "test-role"}}
			var current *nativeSession
			calls := 0
			complete := func(ctx context.Context, system, prompt string) (string, error) {
				var err error
				// Reopen persisted mapping on every turn to simulate reconstruction.
				current, err = c.issueSession(task, e)
				if err != nil {
					return "", err
				}
				calls++
				if calls == 2 && (strings.Contains(prompt, "Task and previous memory") || !strings.Contains(prompt, "Tool result")) {
					t.Fatal("history was replayed instead of incrementally resumed")
				}
				return current.complete(ctx, system, prompt)
			}
			tool := func(context.Context, diagnosis.ToolRequest) (json.RawMessage, error) {
				return json.RawMessage(`{"files":[]}`), nil
			}
			memory := ""
			finding, err := diagnosis.ExecuteSession(context.Background(), task, complete, tool, func(m, _ string, _ ...string) error {
				if m != "" {
					memory = m
				}
				return nil
			})
			if err != nil || finding.Memory != "round two memory" || !strings.Contains(memory, `"memory":"round one memory"`) || calls != 2 {
				t.Fatalf("session loop failed: %+v %v", finding, err)
			}
			// A later run of the same issue (for example SRE after verification)
			// resumes the exact ID and supplies a new authoritative task snapshot.
			loaded, err := c.issueSession(task, e)
			if err != nil || loaded.ID != current.ID {
				t.Fatal("session not restored", err)
			}
			task.Collaboration = diagnosis.CollaborationPage{Messages: []model.DiagnosisMessage{{Sequence: 2, Kind: "reply", Body: "peer-reply: disk clock differs", ToIssueID: task.Issue.ID}}}
			task.Tools = []diagnosis.ToolDefinition{{Name: "manager-added-tool", Description: "Available on the new Manager", Parameters: map[string]string{"file": "relative archive file"}}}
			if _, err = diagnosis.ExecuteSession(context.Background(), task, loaded.complete, tool, func(string, string, ...string) error { return nil }); err != nil {
				t.Fatal("later issue run did not resume", err)
			}
			history, err := os.ReadFile(filepath.Join(loaded.dir, "work", "helper-history"))
			if err != nil || !strings.Contains(string(history), "peer-reply: disk clock differs") || !strings.Contains(string(history), "manager-added-tool") || loaded.ID != current.ID {
				t.Fatal("native continuation lost peer reply or changed session", err)
			}
			id, dir := current.ID, current.dir
			anotherRuntime := Client{ManagerURL: c.ManagerURL, Token: "another-runtime", WorkDir: c.WorkDir, Executors: c.Executors, HTTP: c.HTTP}
			isolated, err := anotherRuntime.issueSession(task, e)
			if err != nil || isolated.Project == current.Project || isolated.dir == dir {
				t.Fatal("runtime scopes share native project state", err)
			}
			c.reapSessions(context.Background())
			if _, err = os.Stat(dir); err != nil {
				t.Fatal("waiting issue session removed", err)
			}
			// A different issue must have a different workdir and fresh native ID.
			task.Issue.ID = "other-issue"
			other, err := c.issueSession(task, e)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = other.complete(context.Background(), "test-role", "new issue"); err != nil || other.ID == id || other.dir == dir {
				t.Fatalf("cross-issue session reuse: %v", err)
			}
			// Failed/expired native sessions start fresh on the next attempt, with
			// the old ID retained solely for eventual cleanup.
			other.Broken = true
			if err = other.save(); err != nil {
				t.Fatal(err)
			}
			recovered, err := c.issueSession(task, e)
			if err != nil || recovered.ID != "" || len(recovered.Retired) != 1 {
				t.Fatal("broken session not reset", err)
			}
			if _, err = recovered.complete(context.Background(), "test-role", "Task and previous memory: checkpoint"); err != nil || recovered.ID == other.ID {
				t.Fatal("fresh session recovery failed", err)
			}
			// A real terminal status triggers cleanup, including after reopen.
			terminal.Store(true)
			c.reapSessions(context.Background())
			if _, err = os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("terminal session retained", err)
			}
			files := []string{}
			filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					files = append(files, path)
				}
				return err
			})
			if len(files) != 1 || files[0] != unrelated {
				t.Fatal("native transcripts were not cleaned", files)
			}
		})
	}
}

func TestNativeSessionCleanupRejectsUnownedCodexRollout(t *testing.T) {
	home := t.TempDir()
	s := nativeSession{Kind: "codex", ID: "11111111-1111-1111-1111-111111111111", Home: home, dir: t.TempDir()}
	root := filepath.Join(home, "sessions")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "rollout-test-"+s.ID+".jsonl")
	data, _ := json.Marshal(map[string]interface{}{"type": "session_meta", "payload": map[string]string{"id": s.ID, "cwd": "another-user-workspace"}})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.removeCodexRollout(s.ID); err == nil {
		t.Fatal("removed a transcript outside this issue")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("unowned transcript lost", err)
	}
}

func TestNativeSessionIDValidation(t *testing.T) {
	for _, kind := range []string{"codex", "claude", "opencode"} {
		if validSessionID(kind, "../../other") {
			t.Fatal("accepted path as native session ID")
		}
	}
	s := nativeSession{Kind: "codex", ID: "11111111-1111-1111-1111-111111111111", dir: t.TempDir()}
	if err := s.capture([]byte(`{"type":"thread.started","thread_id":"22222222-2222-2222-2222-222222222222"}`)); err == nil {
		t.Fatal("silently switched native session")
	}
}

func TestClaudeIssueProjectVersion(t *testing.T) {
	for _, tc := range []struct {
		version   string
		supported bool
	}{
		{"2.1.233 (Claude Code)", false}, {"2.1.234 (Claude Code)", true},
		{"2.2.0", true}, {"3.0.0", true}, {"1.9.999", false}, {"unknown", false},
	} {
		if supportsClaudeIssueProjects(tc.version) != tc.supported {
			t.Fatal("unexpected Claude session support", tc.version)
		}
	}
}

func TestRemoteClientUsesNativeSessionLoop(t *testing.T) {
	disableNativeHelperExitDelay(t)
	for _, kind := range []string{"codex", "claude", "opencode"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("TEST_EXECUTOR_HELPER", "session-"+kind)
			t.Setenv("TEST_NATIVE_TOOL", "global_search")
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", home)
			t.Setenv("TEST_NATIVE_ROOT", home)
			var completed atomic.Bool
			manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch filepath.Base(r.URL.Path) {
				case "heartbeat":
					fmt.Fprint(w, `{}`)
				case "tool":
					var request struct {
						Tool diagnosis.ToolRequest `json:"tool"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Tool.Name != "global_search" || len(request.Tool.Terms) != 2 || request.Tool.Operator != "AND" {
						t.Error("native tool parameters were lost", request, err)
					}
					fmt.Fprint(w, `{"files":[]}`)
				case "complete":
					var body struct {
						Revision int                    `json:"revision"`
						Result   model.DiagnosisFinding `json:"result"`
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Revision != 2 || body.Result.Memory != "round two memory" {
						t.Error("native result/checkpoint not submitted")
					}
					completed.Store(true)
					fmt.Fprint(w, `{}`)
				case "session-status":
					fmt.Fprint(w, `{"terminal":false}`)
				case "cleanup-status":
					fmt.Fprint(w, `{"status":"recorded"}`)
				default:
					t.Error("unexpected native execution request", r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer manager.Close()
			exe, _ := os.Executable()
			c := Client{ManagerURL: manager.URL, Token: "runtime", HTTP: manager.Client(), WorkDir: t.TempDir(), Executors: []Executor{{ID: "expert", Kind: kind, Command: exe}}}
			task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(20 * time.Second)}, Agent: model.DiagnosisAgent{ID: "expert", ExecutorID: "expert", Instructions: "test-role"}}
			c.execute(context.Background(), task)
			if !completed.Load() {
				t.Fatal("remote native issue did not complete")
			}
		})
	}
}

func TestSquadMemberSessionIsolation(t *testing.T) {
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}
	exe, _ := os.Executable()
	e := Executor{
		ID:        "domain-expert",
		Kind:      "command",
		Command:   exe,
		InputMode: "prompt_stdin",
		Args:      []string{"run", "-m", "{model}", "--session-id", "{session_id}"},
	}

	ws1 := &TaskWorkspace{
		InstanceID:   "run-member-1",
		RootDir:      filepath.Join(c.WorkDir, "run-member-1"),
		WorkspaceDir: filepath.Join(c.WorkDir, "run-member-1", "work"),
	}
	_ = os.MkdirAll(ws1.WorkspaceDir, 0700)

	// Round 1: Member stage 1 dispatched by leader
	task1 := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-squad-member-isolation",
		Issue: model.DiagnosisIssue{ID: "issue-member-stage-1", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-member-1"},
		Agent: model.DiagnosisAgent{ID: "storage-expert", ExecutorID: "domain-expert"},
	}

	s1, err := c.runSession(task1, e, ws1)
	if err != nil {
		t.Fatalf("runSession 1 failed: %v", err)
	}
	s1.RanOnce = true
	_ = s1.save()

	// Round 2: Leader reviews and rejects stage 1, dispatches a rectification task (new issue ID)
	ws2 := &TaskWorkspace{
		InstanceID:   "run-member-2",
		RootDir:      filepath.Join(c.WorkDir, "run-member-2"),
		WorkspaceDir: filepath.Join(c.WorkDir, "run-member-2", "work"),
	}
	_ = os.MkdirAll(ws2.WorkspaceDir, 0700)

	task2 := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-squad-member-isolation",
		Issue: model.DiagnosisIssue{ID: "issue-member-rectify-2", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-member-2"},
		Agent: model.DiagnosisAgent{ID: "storage-expert", ExecutorID: "domain-expert"},
	}

	s2, err := c.runSession(task2, e, ws2)
	if err != nil {
		t.Fatalf("runSession 2 failed: %v", err)
	}

	// Must be an isolated fresh session, NOT inheriting stage 1's dead session state
	if s2.RanOnce {
		t.Fatalf("rectified squad_member session must not inherit RanOnce=true from prior stage")
	}
	if s2.ID == s1.ID {
		t.Fatalf("rectified squad_member session ID (%s) must be distinct from prior stage (%s)", s2.ID, s1.ID)
	}
	if s2.dir == s1.dir {
		t.Fatalf("rectified squad_member session dir must be distinct, got same dir: %s", s2.dir)
	}
}

func TestCommandSessionCleanupRemovesDirectory(t *testing.T) {
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}
	exe, _ := os.Executable()
	e := Executor{
		ID:        "command-agent",
		Kind:      "command",
		Command:   exe,
		InputMode: "prompt_stdin",
		Args:      []string{"run", "--session-id", "{session_id}"},
	}

	task := diagnosis.Task{
		JobID: "job-cleanup-test",
		Issue: model.DiagnosisIssue{ID: "issue-cleanup-target"},
		Run:   model.DiagnosisRun{ID: "run-cleanup-target"},
		Agent: model.DiagnosisAgent{ID: "command-agent", ExecutorID: "command-agent"},
	}

	s, err := c.issueSession(task, e)
	if err != nil {
		t.Fatalf("issueSession failed: %v", err)
	}
	if _, err := os.Stat(s.dir); err != nil {
		t.Fatalf("expected session dir to exist: %v", err)
	}

	// Invoke cleanup
	if err := s.cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}

	if s.ID != "" {
		t.Fatalf("expected session ID to be cleared, got: %s", s.ID)
	}
	if len(s.Retired) != 0 {
		t.Fatalf("expected retired sessions to be cleared, got: %v", s.Retired)
	}
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatalf("expected session dir %s to be deleted after cleanup, stat err: %v", s.dir, err)
	}
}

func TestRunSessionReusesDirectSquadExpertSession(t *testing.T) {
	c := &Client{WorkDir: t.TempDir(), ManagerURL: "http://127.0.0.1:8080", Token: "tok"}
	exe, _ := os.Executable()
	e := Executor{
		ID:        "command-agent",
		Kind:      "command",
		Command:   exe,
		InputMode: "prompt_stdin",
		Args:      []string{"run", "--session-id", "{session_id}"},
	}
	ws1, err := NewTaskWorkspace(c.WorkDir, "rt", "job-direct", "issue-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	ws2, err := NewTaskWorkspace(c.WorkDir, "rt", "job-direct", "issue-2", "run-2")
	if err != nil {
		t.Fatal(err)
	}
	t1 := diagnosis.Task{
		Kind:  "solo",
		JobID: "job-solo",
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "solo_expert"},
		Run:   model.DiagnosisRun{ID: "run-1"},
		Agent: model.DiagnosisAgent{ID: "storage", ExecutorID: "command-agent"},
	}
	s1, err := c.runSession(t1, e, ws1)
	if err != nil {
		t.Fatal(err)
	}
	s1.RanOnce = true
	if err := s1.save(); err != nil {
		t.Fatal(err)
	}

	t2 := t1
	t2.Issue = model.DiagnosisIssue{ID: "issue-2", Kind: "solo_expert"}
	t2.Run = model.DiagnosisRun{ID: "run-2"}
	s2, err := c.runSession(t2, e, ws2)
	if err != nil {
		t.Fatal(err)
	}
	if s2.dir != s1.dir || s2.ID != s1.ID || !s2.RanOnce {
		t.Fatalf("expected direct squad follow-up to reuse expert session: s1=(%s,%s,%t) s2=(%s,%s,%t)", s1.dir, s1.ID, s1.RanOnce, s2.dir, s2.ID, s2.RanOnce)
	}
}
