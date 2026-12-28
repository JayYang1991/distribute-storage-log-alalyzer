package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestModelProxyNativeCommand(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client := Client{WorkDir: t.TempDir(), Token: "must-not-reach-child", Executors: []Executor{{ID: "local", Kind: "command", Command: executable, Env: map[string]string{"TEST_EXECUTOR_HELPER": "model-proxy"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	task := diagnosis.Task{Agent: model.DiagnosisAgent{ExecutorID: "local"}, ModelRequest: &model.ExecutionModelRequest{System: "test-role", Prompt: "test-prompt"}}
	answer, _, err := client.completeModelProxy(ctx, task)
	if err != nil || answer != "Markdown正文\n{\"nested\":true}\n结尾" {
		t.Fatalf("raw command output: %q %v", answer, err)
	}
	files, err := os.ReadDir(client.WorkDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("temporary workspace retained: %v %v", files, err)
	}
	task.Agent.ExecutorID = "unregistered"
	if _, _, err := client.completeModelProxy(ctx, task); err == nil {
		t.Fatal("unregistered executor accepted")
	}
}

func TestForwardTargetNeverReachesNativeExecutor(t *testing.T) {
	c := Client{Executors: []Executor{{ID: "native", Kind: "command", Command: "must-not-run"}}}
	task := diagnosis.Task{Agent: model.DiagnosisAgent{ExecutorID: "native"}, ModelRequest: &model.ExecutionModelRequest{Target: &model.ExecutionAPITarget{Provider: "openai", BaseURL: "http://localhost:8000", APIKey: "secret", Model: "test"}}}
	if _, _, err := c.completeModelProxy(context.Background(), task); err == nil {
		t.Fatal("target allowed into native CLI")
	}
	if err := ValidateExecutors([]Executor{{ID: "bad", Kind: "command", Command: "must-not-run", ForwardOnly: true}}); err == nil {
		t.Fatal("forward-only command accepted")
	}
	if err := ValidateExecutors([]Executor{{ID: "forward", Kind: "api", ForwardOnly: true}}); err != nil {
		t.Fatal(err)
	}
	caps := (&Client{Executors: []Executor{{ID: "forward", Kind: "api", ForwardOnly: true}}}).Discover(context.Background())
	if !caps[0].APIForward || !caps[0].APIStream || caps[0].Available {
		t.Fatal("forward-only capability incorrectly advertised")
	}
}

func TestAPIForwardErrorsDoNotLeakSecretsOrFollowRedirects(t *testing.T) {
	var leaked atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer sink.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "redirect") {
			http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(401)
		fmt.Fprint(w, "invalid key: target-secret runtime-secret")
	}))
	defer target.Close()
	c := Client{Token: "runtime-secret", Executors: []Executor{{ID: "forward", Kind: "api", ForwardOnly: true}}}
	for _, base := range []string{target.URL, target.URL + "/redirect"} {
		task := diagnosis.Task{Agent: model.DiagnosisAgent{ExecutorID: "forward"}, ModelRequest: &model.ExecutionModelRequest{Prompt: "test", Target: &model.ExecutionAPITarget{Provider: "openai", BaseURL: base, Model: "test", APIKey: "target-secret"}}}
		answer, _, err := c.completeModelProxy(context.Background(), task)
		if err == nil || answer != "" || strings.Contains(err.Error(), "target-secret") || strings.Contains(err.Error(), "runtime-secret") {
			t.Fatalf("unsafe failure: %q %v", answer, err)
		}
		if base == target.URL && !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("expected redacted key in error detail, got: %v", err)
		}
	}
	if leaked.Load() != 0 {
		t.Fatal("forwarder followed redirect")
	}
}

func TestManagerConnectionFailedPreservesTargetURLAndError(t *testing.T) {
	c := &Client{
		ManagerURL: "http://127.0.0.1:59999", // Unused port to guarantee connection refused
		Token:      "secret-token-12345",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var dummy interface{}
	err := c.call(ctx, "claim", struct{}{}, &dummy)
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}
	errStr := err.Error()
	if !strings.Contains(errStr, "manager connection failed") {
		t.Fatalf("expected 'manager connection failed' in error, got: %s", errStr)
	}
	if !strings.Contains(errStr, "http://127.0.0.1:59999/api/diagnosis/client/claim") {
		t.Fatalf("expected target URL in error, got: %s", errStr)
	}
	if strings.Contains(errStr, "secret-token-12345") {
		t.Fatalf("token leaked in connection error: %s", errStr)
	}
}

func TestExecuteModelProxyLifecycleLogging(t *testing.T) {
	var logBuf bytes.Buffer
	logger := log.New(&logBuf, "", 0)

	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"active": true})
	}))
	defer manager.Close()

	c := &Client{
		ManagerURL: manager.URL,
		Logger:     logger,
		Executors: []Executor{
			{ID: "api", Kind: "api", ForwardOnly: true},
		},
	}

	task := diagnosis.Task{
		Kind: "model_proxy",
		Run: model.DiagnosisRun{
			ID: "run-test-proxy-123",
		},
		Agent: model.DiagnosisAgent{ExecutorID: "api"},
		ModelRequest: &model.ExecutionModelRequest{
			Prompt: "hello",
			Target: &model.ExecutionAPITarget{
				Provider: "openai",
				BaseURL:  "http://127.0.0.1:59998", // unreachable target
				Model:    "test-model",
				APIKey:   "secret-key",
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c.executeModelProxy(ctx, task)

	logs := logBuf.String()
	if !strings.Contains(logs, "[ModelProxy] 开始执行模型代理任务 (id: run-test-proxy-123") {
		t.Fatalf("missing start lifecycle log in: %s", logs)
	}
	if !strings.Contains(logs, "[ModelProxy] 任务 run-test-proxy-123 执行失败") {
		t.Fatalf("missing failure lifecycle log in: %s", logs)
	}
}

func TestModelStreamSenderStreamsAndFallsBackOn404(t *testing.T) {
	var received []modelStreamFrame
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/model-stream" {
			http.NotFound(w, r)
			return
		}
		dec := json.NewDecoder(r.Body)
		for dec.More() {
			var f modelStreamFrame
			if err := dec.Decode(&f); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			received = append(received, f)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer streamSrv.Close()

	c := &Client{ManagerURL: streamSrv.URL, Token: "tok"}
	sender := newModelStreamSender(context.Background(), c, "req-1")
	if err := sender.Add("hel"); err != nil {
		t.Fatalf("Add 1 failed: %v", err)
	}
	if err := sender.Add("lo"); err != nil {
		t.Fatalf("Add 2 failed: %v", err)
	}
	unsupported, err := sender.Finish(ai.TokenUsage{TotalTokens: 7}, "")
	if unsupported || err != nil {
		t.Fatalf("expected clean stream finish, got unsupported=%v err=%v", unsupported, err)
	}
	if len(received) != 3 || received[0].Delta != "hel" || received[1].Delta != "lo" || !received[2].Done || received[2].Usage.TotalTokens != 7 {
		t.Fatalf("unexpected stream frames: %+v", received)
	}

	// Verify 404 fallback detection for older Managers without model-stream.
	oldSrv := httptest.NewServer(http.NotFoundHandler())
	defer oldSrv.Close()
	cOld := &Client{ManagerURL: oldSrv.URL, Token: "tok"}
	senderOld := newModelStreamSender(context.Background(), cOld, "req-2")
	if err := senderOld.Add("chunk-after-404"); err != nil {
		t.Fatalf("expected Add to ignore 404 for clean fallback, got %v", err)
	}
	unsupported, err = senderOld.Finish(ai.TokenUsage{}, "")
	if !unsupported || err != nil {
		t.Fatalf("expected unsupported=true err=nil on 404, got unsupported=%v err=%v", unsupported, err)
	}
}
