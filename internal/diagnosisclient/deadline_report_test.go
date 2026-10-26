package diagnosisclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// TestExecute_ReportsFailureWhenDeadlineExceeded verifies that when task execution
// exceeds its deadline, the client reliably reports failure to the Manager using a
// separate timeout context rather than the expired execution context.
func TestExecute_ReportsFailureWhenDeadlineExceeded(t *testing.T) {
	var failReported atomic.Bool
	var failError atomic.Pointer[string]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/fail"):
			body, _ := io.ReadAll(r.Body)
			str := string(body)
			failError.Store(&str)
			failReported.Store(true)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			// Simulate slow model execution that exceeds the short deadline
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"{}"}}]}\n\ndata: [DONE]\n\n`)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "test-token",
		WorkDir:    t.TempDir(),
		Executors: []Executor{{
			ID:   "api",
			Kind: "api",
			Model: model.AIConfig{
				Enabled:  true,
				Provider: "ollama",
				BaseURL:  srv.URL,
				Model:    "mock",
			},
		}},
	}

	task := diagnosis.Task{
		JobID: "job-timeout-test",
		Issue: model.DiagnosisIssue{
			ID:        "issue-1",
			Kind:      "component",
			Component: "storage",
		},
		Run: model.DiagnosisRun{
			ID:       "run-timeout-1",
			Deadline: time.Now().Add(60 * time.Millisecond), // short deadline
		},
		Agent: model.DiagnosisAgent{
			ID:           "storage",
			Executor:     "remote",
			ExecutorID:   "api",
			Instructions: "diagnose storage issue",
		},
	}

	c.execute(context.Background(), task)

	if !failReported.Load() {
		t.Fatal("expected failure to be reported to Manager upon deadline expiration, but /fail was not called")
	}

	if payload := failError.Load(); payload == nil || !strings.Contains(*payload, "context deadline exceeded") {
		t.Fatalf("expected payload to mention 'context deadline exceeded', got: %v", payload)
	}
}

// TestExecute_ImmediateAbortOnExpiredDeadline verifies that if the task's deadline
// has already passed when claimed (e.g. severe clock skew or queue delay), the client
// immediately fails the run and notifies the Manager without launching the model.
func TestExecute_ImmediateAbortOnExpiredDeadline(t *testing.T) {
	var failReported atomic.Bool
	var modelCalled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/fail"):
			failReported.Store(true)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			modelCalled.Store(true)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "test-token",
		WorkDir:    t.TempDir(),
		Executors: []Executor{{
			ID:   "api",
			Kind: "api",
			Model: model.AIConfig{
				Enabled:  true,
				Provider: "ollama",
				BaseURL:  srv.URL,
				Model:    "mock",
			},
		}},
	}

	task := diagnosis.Task{
		JobID: "job-expired-test",
		Issue: model.DiagnosisIssue{
			ID:        "issue-2",
			Kind:      "component",
			Component: "compute",
		},
		Run: model.DiagnosisRun{
			ID:       "run-expired-1",
			Deadline: time.Now().Add(-10 * time.Second), // expired deadline
		},
		Agent: model.DiagnosisAgent{
			ID:         "compute",
			Executor:   "remote",
			ExecutorID: "api",
		},
	}

	c.execute(context.Background(), task)

	if !failReported.Load() {
		t.Fatal("expected immediate failure report to Manager for already-expired deadline")
	}
	if modelCalled.Load() {
		t.Fatal("model should not have been called when deadline was already expired")
	}
}
