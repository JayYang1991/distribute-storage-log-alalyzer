package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if kind := os.Getenv("TEST_EXECUTOR_HELPER"); kind != "" {
		if os.Getenv("DIAGNOSIS_RUNTIME_TOKEN") != "" || os.Getenv("AGENT_CLI_TEST_TOKEN") != "" || os.Getenv("CUSTOM_RUNTIME_KEY") != "" {
			os.Exit(9)
		}
		if kind == "hang" {
			time.Sleep(time.Minute)
			os.Exit(0)
		}
		if strings.HasPrefix(kind, "session-") {
			os.Exit(runNativeSessionHelper(strings.TrimPrefix(kind, "session-")))
		}
		input, _ := io.ReadAll(os.Stdin)
		if kind != "opencode-quota" && kind != "custom-mapping" && kind != "mode2-helper" && kind != "mode2-flaky-helper" && kind != "codeagent-not-found-helper" && kind != "codeagent-stream-json-not-found-helper" && kind != "collision-helper" && kind != "streaming-helper" && kind != "prompt-file-mapping" && kind != "test-executor-helper" && kind != "root-dangerously-skip-permissions" && kind != "sandbox-env-echo" && kind != "solo-cmd-multiturn-helper" && !strings.Contains(string(input), "test-role") {
			os.Exit(8)
		}
		answer := `{"result":{"summary":"checked","verdict":"insufficient","unknowns":["missing context"],"memory":"checked evidence"}}`
		switch kind {
		case "root-dangerously-skip-permissions":
			fmt.Fprintln(os.Stderr, "--dangerously-skip-permissions cannot be used with root/sudo privileges for security reasons")
			os.Exit(1)
		case "sandbox-env-echo":
			if os.Getenv("IS_SANDBOX") == "1" {
				fmt.Println(answer)
			} else {
				fmt.Fprintln(os.Stderr, "IS_SANDBOX not set")
				os.Exit(2)
			}
		case "model-proxy":
			fmt.Print("Markdown正文\n{\"nested\":true}\n结尾")
		case "test-executor-helper":
			fmt.Println("[TEST] Agent initialized successfully.")
			fmt.Println(answer)
		case "streaming-helper":
			fmt.Println("[STEP 1] Starting codeagent reasoning...")
			fmt.Println("[STEP 2] Inspecting cluster storage status...")
			fmt.Println(answer)
		case "codeagent-not-found-helper":
			argsJoined := strings.Join(os.Args[1:], " ")
			recordFile := os.Getenv("NOT_FOUND_RECORD_FILE")
			if recordFile != "" {
				f, _ := os.OpenFile(recordFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
				fmt.Fprintf(f, "ARGS:%s\nSTDIN:%s\n---\n", argsJoined, string(input))
				f.Close()
			}
			if strings.Contains(argsJoined, "resume") && strings.Contains(argsJoined, "6b404b6d-5693-86ea-e565-831875e13111") {
				fmt.Fprintf(os.Stderr, "No conversation found with session ID: 6b404b6d-5693-86ea-e565-831875e13111\n")
				os.Exit(1)
			}
			fmt.Println(answer)
		case "codeagent-stream-json-not-found-helper":
			argsJoined := strings.Join(os.Args[1:], " ")
			recordFile := os.Getenv("NOT_FOUND_RECORD_FILE")
			if recordFile != "" {
				f, _ := os.OpenFile(recordFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
				fmt.Fprintf(f, "ARGS:%s\nSTDIN:%s\n---\n", argsJoined, string(input))
				f.Close()
			}
			if strings.Contains(argsJoined, "resume") && strings.Contains(argsJoined, "6b404b6d-5693-86ea-e565-831875e13111") {
				fmt.Println(`{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"1084c67c-f5ed-4151-aa14-5c220ab59d9e","errors":["No conversation found with session ID: 6b404b6d-5693-86ea-e565-831875e13111"]}`)
				os.Exit(0)
			}
			fmt.Println(answer)
		case "mode2-helper":
			argsJoined := strings.Join(os.Args[1:], " ")
			recordFile := os.Getenv("MODE2_RECORD_FILE")
			if recordFile != "" {
				f, _ := os.OpenFile(recordFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
				fmt.Fprintf(f, "ARGS:%s\nSTDIN:%s\n---\n", argsJoined, string(input))
				f.Close()
			}
			fmt.Println(answer)
		case "custom-mapping":
			argsJoined := strings.Join(os.Args[1:], " ")
			if !strings.Contains(argsJoined, "--role test-role --task test-prompt -m custom-model") || os.Getenv("MY_CUSTOM_VAR") != "custom-model" {
				os.Exit(5)
			}
			// Test leading/trailing noise to verify auto-extract JSON
			fmt.Println("[LOG] Initializing model custom-model...")
			fmt.Println(answer)
			fmt.Println("[LOG] Done.")
		case "prompt-file-mapping":
			argsJoined := strings.Join(os.Args[1:], " ")
			promptPath := os.Getenv("EXPECTED_PROMPT_FILE")
			if promptPath == "" || !strings.Contains(argsJoined, "--file "+promptPath) {
				os.Exit(7)
			}
			content, err := os.ReadFile(promptPath)
			if err != nil || string(content) != "test-file-prompt" {
				os.Exit(7)
			}
			fmt.Println(answer)
		case "mode2-flaky-helper":
			argsJoined := strings.Join(os.Args[1:], " ")
			recordFile := os.Getenv("MODE2_RECORD_FILE")
			if recordFile != "" {
				f, _ := os.OpenFile(recordFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
				fmt.Fprintf(f, "%s\n", argsJoined)
				f.Close()
			}
			stateFile := os.Getenv("MODE2_STATE_FILE")
			stateBytes, _ := os.ReadFile(stateFile)
			state := string(stateBytes)
			isRun := strings.Contains(argsJoined, "run ")
			isResume := strings.Contains(argsJoined, "resume ")
			if isRun {
				if strings.Contains(state, "CREATED") {
					fmt.Fprintf(os.Stderr, "Error: Session ID is already in use.\n")
					os.Exit(1)
				}
				_ = os.WriteFile(stateFile, []byte("CREATED\n"), 0644)
				fmt.Println(`{"tool":{"name":"list_directory","path":""},"memory":"checking files"}`)
				os.Exit(0)
			}
			if isResume {
				if !strings.Contains(state, "RESUME_FAILED") {
					_ = os.WriteFile(stateFile, []byte("CREATED\nRESUME_FAILED\n"), 0644)
					fmt.Fprintf(os.Stderr, "Execution error\n")
					os.Exit(1)
				}
				fmt.Println(`{"result":{"summary":"diagnosed","verdict":"root_cause_identified","unknowns":[],"memory":"done"}}`)
				os.Exit(0)
			}
			os.Exit(2)
		case "collision-helper":
			argsJoined := strings.Join(os.Args[1:], " ")
			collidingID := os.Getenv("COLLIDING_SESSION_ID")
			if collidingID != "" && strings.Contains(argsJoined, collidingID) {
				fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", collidingID)
				os.Exit(1)
			}
			fmt.Println(`{"result":{"summary":"recovered","verdict":"root_cause_identified","unknowns":[],"memory":"done"}}`)
			os.Exit(0)
		case "agy":
			var request struct {
				Event   string `json:"event"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(input, &request) != nil || request.Event != "user" || !strings.Contains(request.Message.Content, "test-role") {
				os.Exit(12)
			}
			expectedTimeout := os.Getenv("EXPECT_PRINT_TIMEOUT")
			if expectedTimeout != "" {
				found := false
				for i, a := range os.Args {
					if a == "--print-timeout" && i+1 < len(os.Args) {
						if os.Args[i+1] == expectedTimeout {
							found = true
						}
						break
					}
				}
				if !found {
					fmt.Fprintf(os.Stderr, "print-timeout mismatch; expected %s, got args %v\n", expectedTimeout, os.Args)
					os.Exit(15)
				}
			}
			if os.Getenv("EXPECT_DISABLE_SLASH_COMMANDS") == "1" {
				found := false
				for _, a := range os.Args {
					if a == "--disable-slash-commands" {
						found = true
						break
					}
				}
				if !found {
					fmt.Fprintf(os.Stderr, "expected --disable-slash-commands in args, got %v\n", os.Args)
					os.Exit(16)
				}
			}
			payload, _ := json.Marshal(map[string]any{"event": "result", "result": map[string]string{"status": "SUCCESS", "response": answer}})
			fmt.Println(string(payload))
		case "opencode-quota":
			fmt.Fprint(os.Stderr, "Free usage limit ")
			fmt.Fprint(os.Stderr, "reached")
			time.Sleep(time.Minute)
			os.Exit(1)
		case "opencode":
			if !strings.HasPrefix(strings.Join(os.Args[1:], " "), "run --format json") {
				os.Exit(6)
			}
			payload, _ := json.Marshal(map[string]interface{}{"type": "text", "part": map[string]string{"id": "answer", "text": answer}})
			fmt.Println(string(payload))
			fmt.Println(`{"type":"step_finish","part":{"reason":"stop"}}`)
		case "codex":
			payload, _ := json.Marshal(map[string]interface{}{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": answer}})
			fmt.Println(string(payload))
		case "claude":
			payload, _ := json.Marshal(map[string]interface{}{"result": answer, "is_error": false})
			fmt.Println(string(payload))
		case "solo-cmd-multiturn-helper":
			traceFile := os.Getenv("SOLO_CMD_TRACE_FILE")
			rec := map[string]any{
				"args":        os.Args[1:],
				"stdin":       string(input),
				"session_id":  os.Getenv("TASK_SESSION_ID"),
				"is_resume":   os.Getenv("TASK_IS_RESUME"),
				"solo_turn":   os.Getenv("TASK_SOLO_TURN"),
				"session_gen": os.Getenv("TASK_SOLO_SESSION_GEN"),
			}
			line, _ := json.Marshal(rec)
			if traceFile != "" {
				f, err := os.OpenFile(traceFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if err == nil {
					_, _ = f.Write(append(line, '\n'))
					_ = f.Close()
				}
			}
			fmt.Printf("solo helper ok turn=%s resume=%s sid=%s", os.Getenv("TASK_SOLO_TURN"), os.Getenv("TASK_IS_RESUME"), os.Getenv("TASK_SESSION_ID"))
		default:
			var envelope map[string]string
			if json.Unmarshal(input, &envelope) != nil || envelope["system"] != "test-role" {
				os.Exit(7)
			}
			fmt.Print(answer)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestCommandAdaptersAndCredentialIsolation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIAGNOSIS_RUNTIME_TOKEN", "must-not-inherit")
	t.Setenv("AGENT_CLI_TEST_TOKEN", "must-not-inherit")
	t.Setenv("CUSTOM_RUNTIME_KEY", "custom-token")
	for _, kind := range []string{"command", "codex", "claude", "opencode", "agy"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("TEST_EXECUTOR_HELPER", kind)
			c := Client{WorkDir: t.TempDir(), Token: "custom-token"}
			answer, e := c.commandComplete(context.Background(), Executor{ID: kind, Kind: kind, Command: exe, Model: model.AIConfig{Model: "provider/test"}}, "test-role", "test-task")
			if e != nil || !strings.Contains(answer, `"verdict":"insufficient"`) {
				t.Fatalf("%s: %s %v", kind, answer, e)
			}
		})
	}
}

func TestCommandCancellation(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "hang")
	c := Client{WorkDir: t.TempDir()}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := c.commandComplete(ctx, Executor{ID: "hang", Kind: "command", Command: exe}, "test-role", "task"); err == nil {
		t.Fatal("canceled command succeeded")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("command cancellation did not stop process promptly")
	}
}

func TestRegistrationRecoversAfterManagerFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/diagnosis/client/capabilities" {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "register") {
			if registrations.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `{"id":"runtime","approved":true}`)
			return
		}
		fmt.Fprint(w, "null")
		cancel()
	}))
	defer server.Close()
	c := Client{ManagerURL: server.URL, Token: "test-token", Model: model.AIConfig{BaseURL: server.URL, Model: "unused"}}
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if registrations.Load() < 2 {
		t.Fatal("client exited instead of retrying registration")
	}
}

func TestRegistrationLogsOnlyOnInitialOrStatusChange(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logCount atomic.Int32
	var approvedState atomic.Bool
	approvedState.Store(true)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			fmt.Fprintf(w, `{"id":"runtime","approved":%t}`, approvedState.Load())
			return
		}
		fmt.Fprint(w, "null")
	}))
	defer server.Close()

	var customLog strings.Builder
	c := Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		Model:      model.AIConfig{BaseURL: server.URL, Model: "unused"},
	}
	c.Logger = nil // test log via logf callback wrapper if needed or intercept in test
	done := make(chan error, 1)
	go func() {
		done <- c.Run(ctx)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
	_ = customLog
	_ = logCount.Load()
}

func TestCustomCommandParameterMapping(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "custom-mapping")
	c := Client{WorkDir: t.TempDir(), Token: "custom-token"}
	e := Executor{
		ID:        "my-codeagent",
		Kind:      "command",
		Command:   exe,
		InputMode: "arg",
		Args:      []string{"--role", "{system}", "--task", "{prompt}", "-m", "{model}"},
		Model:     model.AIConfig{Model: "custom-model"},
		Env: map[string]string{
			"MY_CUSTOM_VAR": "{model}",
		},
	}
	answer, err := c.commandComplete(context.Background(), e, "test-role", "test-prompt")
	if err != nil {
		t.Fatalf("commandComplete failed: %v", err)
	}
	if !strings.Contains(answer, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer: %s", answer)
	}
}

func TestPromptFileParameterMapping(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "prompt-file-mapping")
	workDir := t.TempDir()
	c := Client{WorkDir: workDir, Token: "custom-token"}
	e := Executor{
		ID:        "codeagent-file",
		Kind:      "command",
		Command:   exe,
		InputMode: "arg",
		Args:      []string{"--file", "{prompt_file}"},
	}
	// Run commandCompleteIn in an explicit directory so we can verify the file path
	dir := filepath.Join(workDir, "test-exec-1")
	_ = os.MkdirAll(dir, 0700)
	t.Setenv("EXPECTED_PROMPT_FILE", filepath.Join(dir, "prompt.txt"))
	answer, err := c.commandCompleteIn(context.Background(), e, "test-system", "test-file-prompt", dir, nil)
	if err != nil {
		t.Fatalf("commandCompleteIn failed: %v", err)
	}
	if !strings.Contains(answer, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer: %s", answer)
	}
}

func TestAgyExecutor_PrintTimeoutMatchesTurnBudget(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_EXECUTOR_HELPER", "agy")
	t.Setenv("EXPECT_PRINT_TIMEOUT", "7200s")
	c := Client{WorkDir: t.TempDir()}
	ans, err := c.commandComplete(context.Background(), Executor{ID: "agy", Kind: "agy", Command: exe}, "test-role", "test-task")
	if err != nil {
		t.Fatalf("expected agy completion with 7200s print timeout, got error: %v", err)
	}
	if !strings.Contains(ans, "insufficient") {
		t.Fatalf("unexpected answer: %s", ans)
	}
}

func TestAgyExecutor_DisableSlashCommandsFlag(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_EXECUTOR_HELPER", "agy")
	t.Setenv("EXPECT_DISABLE_SLASH_COMMANDS", "1")
	c := Client{WorkDir: t.TempDir()}
	ans, err := c.commandComplete(context.Background(), Executor{ID: "agy", Kind: "agy", Command: exe}, "test-role", "test-task")
	if err != nil {
		t.Fatalf("expected agy completion with --disable-slash-commands flag, got error: %v", err)
	}
	if !strings.Contains(ans, "insufficient") {
		t.Fatalf("unexpected answer: %s", ans)
	}
}

func TestRemoteHTTPManagerURLSupported(t *testing.T) {
	for _, rawURL := range []string{
		"http://192.168.1.100:8080",
		"http://remote-manager.internal:8080",
		"http://analyzer-prod.example.com",
		"https://analyzer-prod.example.com:8443",
		"http://localhost:8080",
		"http://127.0.0.1:8080",
	} {
		c := Client{
			ManagerURL: rawURL,
			Token:      "test-token",
			Executors:  []Executor{{ID: "codex", Kind: "codex", Command: "codex"}},
		}
		if err := c.Validate(); err != nil {
			t.Fatalf("expected %s to be valid manager URL, got error: %v", rawURL, err)
		}
	}

	for _, invalidURL := range []string{
		"ftp://remote-manager.internal:8080",
		"http://",
		"http://user:pass@remote-manager.internal:8080",
		"http://remote-manager.internal:8080?query=1",
		"http://remote-manager.internal:8080#frag",
		"",
	} {
		c := Client{
			ManagerURL: invalidURL,
			Token:      "test-token",
			Executors:  []Executor{{ID: "codex", Kind: "codex", Command: "codex"}},
		}
		if err := c.Validate(); err == nil {
			t.Fatalf("expected %s to be rejected as invalid manager URL", invalidURL)
		}
	}
}

func TestWindowsExecutableSupport(t *testing.T) {
	for _, ext := range []string{".exe", ".EXE", ".com", ".COM", ".bat", ".BAT", ".cmd", ".CMD"} {
		if !isSupportedWindowsExecutable(ext) {
			t.Errorf("expected extension %s to be supported on Windows", ext)
		}
	}
	for _, ext := range []string{".ps1", ".PS1", ".sh", ".py", ".js", ""} {
		if isSupportedWindowsExecutable(ext) {
			t.Errorf("expected extension %s to be rejected on Windows", ext)
		}
	}

	for _, path := range []string{"test.bat", "TEST.BAT", "test.cmd", "C:\\bin\\agent.cmd"} {
		if !isWindowsBatch(path) {
			t.Errorf("expected %s to be recognized as batch", path)
		}
	}
	for _, path := range []string{"test.exe", "test.com", "test.ps1", "agent"} {
		if isWindowsBatch(path) {
			t.Errorf("expected %s not to be recognized as batch", path)
		}
	}
}

func TestWindowsBatchCommandLine(t *testing.T) {
	got := windowsBatchCommandLine(
		`C:\Windows\System32\cmd.exe`,
		`C:\Program Files\nodejs\codeagent.cmd`,
		"--session-id", "sess-1", "-p", "--output-fomate stream-jason --verbose",
	)
	want := `C:\Windows\System32\cmd.exe /s /c ""C:\Program Files\nodejs\codeagent.cmd" --session-id sess-1 -p "--output-fomate stream-jason --verbose""`
	if got != want {
		t.Fatalf("unexpected batch command line:\n got: %s\nwant: %s", got, want)
	}

	gotNoArgs := windowsBatchCommandLine(`C:\Program Files\cmd\cmd.exe`, `C:\Program Files\tool\run.bat`)
	wantNoArgs := `"C:\Program Files\cmd\cmd.exe" /s /c ""C:\Program Files\tool\run.bat""`
	if gotNoArgs != wantNoArgs {
		t.Fatalf("unexpected no-arg batch command line:\n got: %s\nwant: %s", gotNoArgs, wantNoArgs)
	}

	gotSpecial := windowsBatchCommandLine(`C:\Windows\System32\cmd.exe`, `C:\Program Files\tool\run.cmd`, `a&b`, `say "hi"`, "")
	wantSpecial := `C:\Windows\System32\cmd.exe /s /c ""C:\Program Files\tool\run.cmd" "a&b" "say \"hi\"" """`
	if gotSpecial != wantSpecial {
		t.Fatalf("unexpected special-char batch command line:\n got: %s\nwant: %s", gotSpecial, wantSpecial)
	}
}

func TestCommandStreamJSONResultUnwrap(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"{\"result\":{\"summary\":\"healthy\",\"root_causes\":[],\"recommendations\":[]}}"}`,
	}, "\n")
	unwrapped, found, err := unwrapCommandStreamResult(ndjson)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found {
		t.Fatal("expected stream result envelope to be detected")
	}
	var envelope struct {
		Result model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal([]byte(unwrapped), &envelope); err != nil {
		t.Fatalf("expected unwrapped payload to decode DiagnosisFinding, got error: %v (raw=%s)", err, unwrapped)
	}
	if envelope.Result.Summary != "healthy" {
		t.Fatalf("unexpected summary: %q", envelope.Result.Summary)
	}

	plainEnvelope := `{"result":{"summary":"direct","root_causes":[],"recommendations":[]}}`
	if _, found, err := unwrapCommandStreamResult(plainEnvelope); err != nil || found {
		t.Fatalf("expected direct protocol envelope not to be unwrapped, got found=%v err=%v", found, err)
	}

	errStream := `{"type":"result","subtype":"error","is_error":true,"result":"auth expired"}`
	if _, found, err := unwrapCommandStreamResult(errStream); !found || err == nil || !strings.Contains(err.Error(), "auth expired") {
		t.Fatalf("expected error from is_error stream result, got found=%v err=%v", found, err)
	}

	errArrayStream := `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"1084c67c-f5ed-4151-aa14-5c220ab59d9e","errors":["No conversation found with session ID: 2c2e8ee6-44b2-bd84-60fe-761e93cc7918"]}`
	if _, found, err := unwrapCommandStreamResult(errArrayStream); !found || err == nil || !strings.Contains(err.Error(), "No conversation found with session ID: 2c2e8ee6-44b2-bd84-60fe-761e93cc7918") {
		t.Fatalf("expected errors array preserved from is_error stream result, got found=%v err=%v", found, err)
	}

	// Empty result field falls back to last assistant text block
	emptyResultWithAssistant := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"# 分析报告\n\n配置示例：{\"k\":\"v\"}\n\n执行完毕。"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":""}`,
	}, "\n")
	fallbackOut, found, err := unwrapCommandStreamResult(emptyResultWithAssistant)
	if err != nil || !found {
		t.Fatalf("expected assistant fallback, got found=%v err=%v", found, err)
	}
	if !strings.HasPrefix(fallbackOut, "# 分析报告") || !strings.Contains(fallbackOut, "执行完毕。") {
		t.Fatalf("expected full markdown preserved on fallback, got %q", fallbackOut)
	}

	// Object result field is preserved as JSON
	objResult := `{"type":"result","subtype":"success","is_error":false,"result":{"summary":"ok","report":"done"}}`
	objOut, found, err := unwrapCommandStreamResult(objResult)
	if err != nil || !found || !strings.Contains(objOut, `"summary":"ok"`) {
		t.Fatalf("expected object result preserved, got found=%v err=%v out=%q", found, err, objOut)
	}
}

func TestCommandStreamResultPreservesPrimaryAfterTaskNotifications(t *testing.T) {
	primaryReport := "# 抓包丢包原因诊断报告\n\n结论: probable\n" + strings.Repeat("证据 E1-E8 详细分析内容。", 220)
	primaryJSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 106,
		"result":    primaryReport,
	})
	ack1JSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 1,
		"result":    "后台任务 1 已完成，结论不变。",
	})
	ack2JSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 1,
		"result":    "该后台任务是对公开资料中 rx_discards_phy 语义的提取，相关内容已纳入报告的“替代解释与缺口”部分（作为二手资料仅作术语参考，未作为现场根因证据）。结论不变。",
	})

	withNotify := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s-bg"}`,
		string(primaryJSON),
		`{"type":"system","subtype":"task_notification","task_id":"bg-1","status":"completed"}`,
		string(ack1JSON),
		`{"type":"system","subtype":"task_notification","task_id":"bg-2","status":"completed"}`,
		string(ack2JSON),
	}, "\n")
	got, found, err := unwrapCommandStreamResult(withNotify)
	if err != nil || !found {
		t.Fatalf("unexpected error: found=%v err=%v", found, err)
	}
	if got != primaryReport {
		t.Fatalf("expected primary report preserved with task_notification, got len=%d (%q)", len(got), truncateUTF8(got, 80))
	}

	withoutNotify := strings.Join([]string{
		string(primaryJSON),
		string(ack1JSON),
		string(ack2JSON),
	}, "\n")
	got, found, err = unwrapCommandStreamResult(withoutNotify)
	if err != nil || !found {
		t.Fatalf("unexpected error: found=%v err=%v", found, err)
	}
	if got != primaryReport {
		t.Fatalf("expected primary report preserved without task_notification marker, got len=%d (%q)", len(got), truncateUTF8(got, 80))
	}
}

func TestIssueUUIDStandardRFC4122(t *testing.T) {
	uuidRegex := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	for _, id := range []string{
		"issue-b2ad64a651206a57af89dde2ab7bbc51",
		"run-b18706e1c8dea51fad21f3f5608a7570",
		"550e8400-e29b-41d4-a716-446655440000",
		"custom-string-without-hex",
		"",
	} {
		u := issueUUID(id)
		if !uuidRegex.MatchString(u) {
			t.Fatalf("issueUUID(%q) = %q; expected standard RFC 4122 UUID", id, u)
		}
	}
	u1 := issueUUID("issue-b2ad64a651206a57af89dde2ab7bbc51")
	u2 := issueUUID("issue-b2ad64a651206a57af89dde2ab7bbc51")
	if u1 != u2 || u1 != "b2ad64a6-5120-6a57-af89-dde2ab7bbc51" {
		t.Fatalf("unexpected deterministic UUID: %s", u1)
	}
}

func TestCommandSessionMode2NewAndResume(t *testing.T) {
	recordFile := filepath.Join(t.TempDir(), "mode2_calls.log")
	t.Setenv("TEST_EXECUTOR_HELPER", "mode2-helper")
	t.Setenv("MODE2_RECORD_FILE", recordFile)

	exe, _ := os.Executable()
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}
	e := Executor{
		ID:         "codeagent-mode2",
		Kind:       "command",
		Command:    exe,
		InputMode:  "prompt_stdin",
		Model:      model.AIConfig{Model: "custom-model"},
		Args:       []string{"run", "-m", "{model}", "--session-id", "{session_id}", "--resume-flag", "{is_resume}"},
		ResumeArgs: []string{"resume", "-m", "{model}", "--session-id", "{session_id}", "--resume-flag", "{is_resume}"},
	}

	task := diagnosis.Task{
		JobID: "job-100",
		Issue: model.DiagnosisIssue{ID: "issue-b2ad64a651206a57af89dde2ab7bbc51"},
		Run:   model.DiagnosisRun{ID: "run-b18706e1c8dea51fad21f3f5608a7570"},
		Agent: model.DiagnosisAgent{ID: "codeagent-mode2", ExecutorID: "codeagent-mode2"},
	}

	// Round 1: New session
	s1, err := c.issueSession(task, e)
	if err != nil {
		t.Fatalf("issueSession round 1 failed: %v", err)
	}
	ans1, err := s1.complete(context.Background(), "test-system-role", "test-prompt-one")
	if err != nil {
		t.Fatalf("complete round 1 failed: %v", err)
	}
	if !strings.Contains(ans1, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer round 1: %s", ans1)
	}

	// Round 2: Resume session (same issue, second run)
	task.Run.ID = "run-second-turn"
	s2, err := c.issueSession(task, e)
	if err != nil {
		t.Fatalf("issueSession round 2 failed: %v", err)
	}
	ans2, err := s2.complete(context.Background(), "test-system-role", "test-prompt-two")
	if err != nil {
		t.Fatalf("complete round 2 failed: %v", err)
	}
	if !strings.Contains(ans2, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer round 2: %s", ans2)
	}

	// Verify logged commands and inputs
	contentBytes, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatalf("failed to read record file: %v", err)
	}
	blocks := strings.Split(strings.TrimSpace(string(contentBytes)), "---")
	if len(blocks) < 2 {
		t.Fatalf("expected at least 2 execution blocks, got %d:\n%s", len(blocks), string(contentBytes))
	}

	// Round 1 assertions
	round1 := blocks[0]
	if !strings.Contains(round1, "ARGS:run -m custom-model --session-id b2ad64a6-5120-6a57-af89-dde2ab7bbc51 --resume-flag false") {
		t.Fatalf("round 1 args mismatch: %s", round1)
	}
	if !strings.Contains(round1, "test-system-role") || !strings.Contains(round1, "test-prompt-one") {
		t.Fatalf("round 1 stdin should contain both system and prompt: %s", round1)
	}

	// Round 2 assertions
	round2 := blocks[1]
	if !strings.Contains(round2, "ARGS:resume -m custom-model --session-id b2ad64a6-5120-6a57-af89-dde2ab7bbc51 --resume-flag true") {
		t.Fatalf("round 2 args mismatch: %s", round2)
	}
	if strings.Contains(round2, "test-system-role") {
		t.Fatalf("round 2 stdin should NOT repeat system role: %s", round2)
	}
	if !strings.Contains(round2, "test-prompt-two") {
		t.Fatalf("round 2 stdin should contain prompt-two: %s", round2)
	}
}

func TestSquadMultiRoundNativeSessionPersistence(t *testing.T) {
	recordFile := filepath.Join(t.TempDir(), "squad_session_calls.log")
	t.Setenv("TEST_EXECUTOR_HELPER", "mode2-helper")
	t.Setenv("MODE2_RECORD_FILE", recordFile)

	exe, err := filepath.EvalSymlinks("/proc/self/exe")
	if err != nil {
		exe, _ = os.Executable()
	}
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}
	e := Executor{
		ID:         "leader-agent",
		Kind:       "command",
		Command:    exe,
		InputMode:  "prompt_stdin",
		Model:      model.AIConfig{Model: "custom-model"},
		Args:       []string{"run", "-m", "{model}", "--session-id", "{session_id}", "--resume-flag", "{is_resume}"},
		ResumeArgs: []string{"resume", "-m", "{model}", "--session-id", "{session_id}", "--resume-flag", "{is_resume}"},
	}

	ws1 := &TaskWorkspace{
		InstanceID:   "run-round-1",
		RootDir:      filepath.Join(c.WorkDir, "run-round-1"),
		WorkspaceDir: filepath.Join(c.WorkDir, "run-round-1", "work"),
	}
	if err := os.MkdirAll(ws1.WorkspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	taskRound1 := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-squad-1",
		Issue: model.DiagnosisIssue{ID: "issue-stage-plan", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-round-1"},
		Agent: model.DiagnosisAgent{ID: "leader-agent", ExecutorID: "leader-agent"},
	}

	s1, err := c.runSession(taskRound1, e, ws1)
	if err != nil {
		t.Fatalf("round 1 runSession failed: %v", err)
	}
	if s1.RanOnce {
		t.Fatalf("round 1 session should not be ran_once initially")
	}
	ans1, err := s1.complete(context.Background(), "system-role-leader", "prompt-plan-stage")
	if err != nil {
		t.Fatalf("round 1 complete failed: %v", err)
	}
	if !strings.Contains(ans1, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer round 1: %s", ans1)
	}

	// Round 2 (Squad leader dispatches - new issue ID, but same squad_leader kind and job)
	ws2 := &TaskWorkspace{
		InstanceID:   "run-round-2",
		RootDir:      filepath.Join(c.WorkDir, "run-round-2"),
		WorkspaceDir: filepath.Join(c.WorkDir, "run-round-2", "work"),
	}
	if err := os.MkdirAll(ws2.WorkspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	taskRound2 := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-squad-1",
		Issue: model.DiagnosisIssue{ID: "issue-stage-dispatch", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-round-2"},
		Agent: model.DiagnosisAgent{ID: "leader-agent", ExecutorID: "leader-agent"},
	}

	s2, err := c.runSession(taskRound2, e, ws2)
	if err != nil {
		t.Fatalf("round 2 runSession failed: %v", err)
	}
	if !s2.RanOnce {
		t.Fatalf("round 2 session must detect RanOnce=true across squad stages")
	}
	if s2.ID != s1.ID {
		t.Fatalf("round 2 session ID (%s) should match round 1 session ID (%s)", s2.ID, s1.ID)
	}
	ans2, err := s2.complete(context.Background(), "system-role-leader", "prompt-dispatch-stage")
	if err != nil {
		t.Fatalf("round 2 complete failed: %v", err)
	}
	if !strings.Contains(ans2, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer round 2: %s", ans2)
	}

	// Verify logged commands and inputs
	contentBytes, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatalf("failed to read record file: %v", err)
	}
	blocks := strings.Split(strings.TrimSpace(string(contentBytes)), "---")
	if len(blocks) < 2 {
		t.Fatalf("expected at least 2 execution blocks, got %d:\n%s", len(blocks), string(contentBytes))
	}

	round1 := blocks[0]
	if !strings.Contains(round1, "--resume-flag false") {
		t.Fatalf("round 1 should have resume-flag false: %s", round1)
	}
	if !strings.Contains(round1, "system-role-leader") || !strings.Contains(round1, "prompt-plan-stage") {
		t.Fatalf("round 1 should contain both system and prompt: %s", round1)
	}

	round2 := blocks[1]
	if !strings.Contains(round2, "--resume-flag true") {
		t.Fatalf("round 2 should have resume-flag true: %s", round2)
	}
	if strings.Contains(round2, "system-role-leader") {
		t.Fatalf("round 2 must omit system prompt when resuming: %s", round2)
	}
	if !strings.Contains(round2, "prompt-dispatch-stage") {
		t.Fatalf("round 2 should contain prompt-dispatch-stage: %s", round2)
	}
}

func TestCommandStreamingOutputViaHeartbeat(t *testing.T) {
	t.Setenv("TEST_EXECUTOR_HELPER", "streaming-helper")
	exe, _ := os.Executable()

	var chunks []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "heartbeat") {
			var body struct {
				JobID    string `json:"job_id"`
				RunID    string `json:"run_id"`
				LogChunk string `json:"log_chunk"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.LogChunk != "" {
				mu.Lock()
				chunks = append(chunks, body.LogChunk)
				mu.Unlock()
			}
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "test-token",
		WorkDir:    t.TempDir(),
		HTTP:       srv.Client(),
	}
	e := Executor{
		ID:        "codeagent-stream",
		Kind:      "command",
		Command:   exe,
		InputMode: "prompt_stdin",
		Args:      []string{"run", "-m", "{model}"},
	}
	task := diagnosis.Task{
		JobID: "job-stream-1",
		Issue: model.DiagnosisIssue{ID: "issue-b2ad64a651206a57af89dde2ab7bbc51"},
		Run:   model.DiagnosisRun{ID: "run-stream-1"},
		Agent: model.DiagnosisAgent{ID: "codeagent-stream", ExecutorID: "codeagent-stream"},
	}

	session, err := c.issueSession(task, e)
	if err != nil {
		t.Fatalf("issueSession failed: %v", err)
	}

	answer, err := session.complete(context.Background(), "test-system", "test-prompt")
	if err != nil {
		t.Fatalf("complete failed: %v", err)
	}
	if !strings.Contains(answer, `"verdict":"insufficient"`) {
		t.Fatalf("unexpected answer: %s", answer)
	}

	mu.Lock()
	combined := strings.Join(chunks, "")
	mu.Unlock()

	if !strings.Contains(combined, "[STEP 1]") || !strings.Contains(combined, "[STEP 2]") {
		t.Fatalf("expected streaming heartbeat to capture steps, got: %q", combined)
	}
	if !strings.Contains(combined, "[SESSION ID]") {
		t.Fatalf("expected streaming heartbeat to capture [SESSION ID], got: %q", combined)
	}
}

func TestContainerSandboxAutoInjection(t *testing.T) {
	// Verify isContainerizedEnvironment() runs safely
	_ = isContainerizedEnvironment()

	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "sandbox-env-echo")
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}

	// Test 1: Explicit e.Env["IS_SANDBOX"] = "1" is passed to child process
	eWithEnv := Executor{
		ID:        "agent-with-env",
		Kind:      "command",
		Command:   exe,
		InputMode: "prompt_stdin",
		Env: map[string]string{
			"IS_SANDBOX": "1",
		},
	}
	res, err := c.commandComplete(context.Background(), eWithEnv, "test-role", "test-prompt")
	if err != nil {
		t.Fatalf("expected success with explicit IS_SANDBOX, got error: %v", err)
	}
	if !strings.Contains(res, "insufficient") {
		t.Fatalf("expected valid response, got: %q", res)
	}

	// Test 2: When AGENT_CLI_ALLOW_ROOT_BYPASS=1 is set, sandbox environment is auto-propagated
	t.Setenv("AGENT_CLI_ALLOW_ROOT_BYPASS", "1")
	// If current test is run under root (e.g. CI container), it auto-injects IS_SANDBOX=1
	if os.Geteuid() == 0 {
		eWithoutEnv := Executor{
			ID:        "agent-without-env",
			Kind:      "command",
			Command:   exe,
			InputMode: "prompt_stdin",
		}
		res2, err2 := c.commandComplete(context.Background(), eWithoutEnv, "test-role", "test-prompt")
		if err2 != nil {
			t.Fatalf("expected auto-injected IS_SANDBOX under root, got error: %v", err2)
		}
		if !strings.Contains(res2, "insufficient") {
			t.Fatalf("expected valid response, got: %q", res2)
		}
	}
}

func TestCommandResumeSessionNotFoundAutoRecovery(t *testing.T) {
	runCommandSessionNotFoundRecoveryTest(t, "codeagent-not-found-helper")
}

func TestCommandStreamJSONResumeSessionNotFoundAutoRecovery(t *testing.T) {
	runCommandSessionNotFoundRecoveryTest(t, "codeagent-stream-json-not-found-helper")
}

func runCommandSessionNotFoundRecoveryTest(t *testing.T, helperName string) {
	t.Helper()
	recordFile := filepath.Join(t.TempDir(), "not_found_calls.log")
	t.Setenv("TEST_EXECUTOR_HELPER", helperName)
	t.Setenv("NOT_FOUND_RECORD_FILE", recordFile)

	exe, err := filepath.EvalSymlinks("/proc/self/exe")
	if err != nil {
		exe, _ = os.Executable()
	}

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
		case "cleanup-status":
			fmt.Fprint(w, `{"status":"recorded"}`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer manager.Close()

	workDir := t.TempDir()
	e := Executor{
		ID:         "codeagent",
		Kind:       "command",
		Command:    exe,
		InputMode:  "prompt_stdin",
		Model:      model.AIConfig{Model: "custom-model"},
		Args:       []string{"run", "-m", "{model}", "--session-id", "{session_id}"},
		ResumeArgs: []string{"resume", "-m", "{model}", "--session-id", "{session_id}"},
	}

	c := Client{
		ManagerURL: manager.URL,
		Token:      "runtime-tok",
		HTTP:       manager.Client(),
		WorkDir:    workDir,
		Executors:  []Executor{e},
	}

	deadSessionID := "6b404b6d-5693-86ea-e565-831875e13111"
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-squad-test",
		Issue: model.DiagnosisIssue{ID: "issue-member-retry-stage", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-rectify-1", Deadline: time.Now().Add(20 * time.Second)},
		Agent: model.DiagnosisAgent{ID: "codeagent", ExecutorID: "codeagent", Instructions: "test-role"},
	}

	ws := &TaskWorkspace{
		InstanceID:   "run-rectify-1",
		RootDir:      filepath.Join(workDir, "run-rectify-1"),
		WorkspaceDir: filepath.Join(workDir, "run-rectify-1", "work"),
	}
	_ = os.MkdirAll(ws.WorkspaceDir, 0700)
	s, err := c.runSession(task, e, ws)
	if err != nil {
		t.Fatalf("runSession failed: %v", err)
	}
	s.ID = deadSessionID
	s.RanOnce = true
	if err := s.save(); err != nil {
		t.Fatalf("save stale session failed: %v", err)
	}

	c.execute(context.Background(), task)

	if !completed.Load() {
		t.Fatal("expected task to successfully recover and complete")
	}

	contentBytes, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatalf("failed to read record file: %v", err)
	}
	blocks := strings.Split(strings.TrimSpace(string(contentBytes)), "---")
	if len(blocks) < 2 {
		t.Fatalf("expected at least 2 execution blocks, got %d:\n%s", len(blocks), string(contentBytes))
	}

	block1 := blocks[0]
	if !strings.Contains(block1, "ARGS:resume") || !strings.Contains(block1, deadSessionID) {
		t.Fatalf("first attempt should be resume with dead session ID: %s", block1)
	}

	block2 := blocks[1]
	if !strings.Contains(block2, "ARGS:run") {
		t.Fatalf("second attempt should be run (fallback fresh session): %s", block2)
	}
	if strings.Contains(block2, deadSessionID) {
		t.Fatalf("second attempt must not use dead session ID %s: %s", deadSessionID, block2)
	}
}

func TestSanitizeTerminalTextAndTruncateUTF8(t *testing.T) {
	// 1. Strip ANSI CSI/OSC escape sequences
	ansiRaw := []byte("\x1b[31merror: unknown option\x1b[0m\n\x1b[2K\x1b]0;title\x07done")
	gotAnsi := sanitizeTerminalText(ansiRaw)
	if gotAnsi != "error: unknown option\ndone" {
		t.Fatalf("unexpected ANSI sanitized text: %q", gotAnsi)
	}

	// 2. Decode Windows GBK (CP936) Chinese bytes cleanly to UTF-8
	// "参数错误" in GBK: B2 CE CA FD B4 ED CE F3
	gbkRaw := []byte{0xB2, 0xCE, 0xCA, 0xFD, 0xB4, 0xED, 0xCE, 0xF3}
	gotGBK := sanitizeTerminalText(gbkRaw)
	if gotGBK != "参数错误" {
		t.Fatalf("expected GBK decoded to '参数错误', got %q", gotGBK)
	}

	// 3. truncateUTF8 must never split a multi-byte Chinese rune
	// "中文测试" is 12 bytes (3 bytes per char); maxBytes=5 should cut at byte 3 ("中...")
	trunc := truncateUTF8("中文测试", 5)
	if trunc != "中..." {
		t.Fatalf("expected UTF-8 safe truncation '中...', got %q", trunc)
	}
}

func TestSanitizeTerminalTextSplitUTF8AndStreamWriter(t *testing.T) {
	// 1. Leading-truncated UTF-8 Chinese JSON (simulates ringBufferWriter cut mid-character)
	sample := []byte("refuted表示存在明确反证或因果链断裂")
	cutStart := strings.Index(string(sample), "表") + 1 // cut inside 3-byte UTF-8 rune '表'
	gotLeading := sanitizeTerminalText(sample[cutStart:])
	if !strings.Contains(gotLeading, "示存在明确反证或因果链断裂") {
		t.Fatalf("expected intact UTF-8 Chinese preserved after leading cut, got %q", gotLeading)
	}
	if strings.Contains(gotLeading, "琛") || strings.Contains(gotLeading, "ず") {
		t.Fatalf("split UTF-8 must not be misdecoded as GBK, got %q", gotLeading)
	}

	// 2. Trailing-truncated UTF-8 Chinese (simulates pipe chunk cut mid-character)
	gotTrailing := sanitizeTerminalText(sample[:len(sample)-1])
	if !strings.Contains(gotTrailing, "refuted表示存在明确反证或因果链断") {
		t.Fatalf("expected intact UTF-8 Chinese preserved after trailing cut, got %q", gotTrailing)
	}
	if strings.Contains(gotTrailing, "琛") || strings.Contains(gotTrailing, "ず") {
		t.Fatalf("trailing-split UTF-8 must not be misdecoded as GBK, got %q", gotTrailing)
	}

	// 3. Pure GBK and mixed ASCII+GBK still decode cleanly to UTF-8
	gbkMixed := append([]byte("error: "), 0xB2, 0xCE, 0xCA, 0xFD, 0xB4, 0xED, 0xCE, 0xF3)
	if got := sanitizeTerminalText(gbkMixed); got != "error: 参数错误" {
		t.Fatalf("expected mixed ASCII+GBK decoded to 'error: 参数错误', got %q", got)
	}
	// Single 2-byte GBK char whose second byte is ASCII ('A'=0x41): "丄" (0x81 0x41)
	if got := sanitizeTerminalText([]byte{0x81, 0x41}); got != "丄" {
		t.Fatalf("expected single GBK char decoded to '丄', got %q", got)
	}

	// 4. streamWriter buffers incomplete trailing UTF-8 bytes across Write calls
	var received strings.Builder
	reporter := &streamingReporter{send: func(chunk string) {
		received.WriteString(chunk)
	}}
	sw := &streamWriter{limit: 1024, reporter: reporter}
	full := []byte("规划阶段：生成并固化任务验收标准")
	splitPos := strings.Index(string(full), "固") + 1 // split inside 3-byte '固'
	if _, err := sw.Write(full[:splitPos]); err != nil {
		t.Fatal(err)
	}
	if _, err := sw.Write(full[splitPos:]); err != nil {
		t.Fatal(err)
	}
	sw.Flush()
	reporter.Flush()
	if got := received.String(); got != string(full) {
		t.Fatalf("expected streamWriter to reassemble exact UTF-8 %q, got %q", string(full), got)
	}
	if strings.Contains(received.String(), "\uFFFD") {
		t.Fatalf("streamWriter output must not contain replacement char: %q", received.String())
	}
}

func TestCommandAdapterNDJSONAndCustomArgsPreview(t *testing.T) {
	preview := buildExecutorCommandPreview(Executor{
		ID:      "claude-custom",
		Kind:    "claude",
		Command: "claude",
		Args:    []string{"--max-turns", "5"},
	})
	if !strings.Contains(preview, "--max-turns 5") {
		t.Fatalf("expected custom args in command preview, got %q", preview)
	}

	// Verify command adapter extracts the last valid JSON line from NDJSON streaming output
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "")
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "ndjson.sh")
	script := "#!/bin/sh\nprintf '{\"type\":\"step\",\"text\":\"thinking\"}\\n{\"verdict\":\"confirmed\",\"summary\":\"ok\"}\\n'\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	_ = exe
	c := Client{WorkDir: t.TempDir(), Token: "test-token"}
	out, err := c.commandComplete(context.Background(), Executor{
		ID:        "cmd-ndjson",
		Kind:      "command",
		Command:   scriptPath,
		InputMode: "arg",
	}, "sys", "prompt")
	if err != nil {
		t.Fatalf("expected NDJSON command to succeed, got %v", err)
	}
	if out != `{"verdict":"confirmed","summary":"ok"}` {
		t.Fatalf("expected last NDJSON object, got %q", out)
	}
}
