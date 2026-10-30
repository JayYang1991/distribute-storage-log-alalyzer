package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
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

func TestJournalReplayDoesNotExecuteLocalToolAgain(t *testing.T) {
	var modelCalls, grants, resultWrites, completed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/begin-operation"):
			grants.Add(1)
			fmt.Fprint(w, `{"key":"existing-operation","state":"completed","output":{"_result_ref":"cached-result","materialized":true}}`)
		case strings.HasSuffix(r.URL.Path, "/context-result"):
			resultWrites.Add(1)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completed.Add(1)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			answer := `{"tool":{"name":"request_log_materialization","file":"fixture.log"},"memory":"continue"}`
			if modelCalls.Add(1) > 1 {
				answer = `{"result":{"summary":"reused result","memory":"cached materialization","verdict":"insufficient","unknowns":["synthetic"]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 1, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "stage", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}, ExecutionCapabilities: diagnosis.TaskExecutionCapabilities{ContextProtocolVersion: diagnosis.OperationJournalVersion}, Tools: []diagnosis.ToolDefinition{{Name: "request_log_materialization", Description: "Synthetic materialization"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if grants.Load() != 1 || modelCalls.Load() != 2 || resultWrites.Load() != 0 || completed.Load() != 1 {
		t.Fatalf("cached operation was replayed: grants=%d models=%d writes=%d completed=%d", grants.Load(), modelCalls.Load(), resultWrites.Load(), completed.Load())
	}
}
