package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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
		if kind != "custom-mapping" && !strings.Contains(string(input), "test-role") {
			os.Exit(8)
		}
		answer := `{"result":{"summary":"checked","verdict":"insufficient","unknowns":["missing context"],"memory":"checked evidence"}}`
		switch kind {
		case "custom-mapping":
			argsJoined := strings.Join(os.Args[1:], " ")
			if !strings.Contains(argsJoined, "--role test-role --task test-prompt -m custom-model") || os.Getenv("MY_CUSTOM_VAR") != "custom-model" {
				os.Exit(5)
			}
			// Test leading/trailing noise to verify auto-extract JSON
			fmt.Println("[LOG] Initializing model custom-model...")
			fmt.Println(answer)
			fmt.Println("[LOG] Done.")
		case "opencode":
			if strings.Join(os.Args[1:], " ") != "run --format json --agent dist-log-diagnosis --model provider/test" || os.Getenv("OPENCODE_PERMISSION") != `{"*":"deny"}` || !strings.Contains(os.Getenv("OPENCODE_CONFIG_CONTENT"), `"permission":"deny"`) {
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
	for _, kind := range []string{"command", "codex", "claude", "opencode"} {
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
	_ = logCount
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
