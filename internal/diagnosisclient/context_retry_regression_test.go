package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContextExceededDoesNotRetryIdenticalRequest(t *testing.T) {
	var models, failures atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			models.Add(1)
			http.Error(w, `{"error":{"message":"maximum context length exceeded"}}`, 400)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			failures.Add(1)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 3, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock"}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if models.Load() != 1 || failures.Load() != 1 {
		t.Fatalf("models=%d failures=%d", models.Load(), failures.Load())
	}
}

func TestContextPlannerPreservesCancellation(t *testing.T) {
	invoked := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			invoked <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer func() { close(release); srv.Close() }()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 1, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); c.execute(ctx, task) }()
	select {
	case <-invoked:
	case <-time.After(5 * time.Second):
		t.Fatal("model invocation did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("planner lost parent cancellation")
	}
}
