package diagnosisclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	}
	if leaked.Load() != 0 {
		t.Fatal("forwarder followed redirect")
	}
}
