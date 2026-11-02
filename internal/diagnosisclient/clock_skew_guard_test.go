package diagnosisclient

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// TestExecute_ClockSkewDoesNotErodeTimeoutBudget safeguards that when there is a significant
// clock skew between Manager and Client (e.g. client local clock is 235s ahead of Manager),
// the client computes its timeout budget from Manager's StartedAt -> Deadline duration,
// rather than prematurely aborting or cutting the execution time down.
func TestExecute_ClockSkewDoesNotErodeTimeoutBudget(t *testing.T) {
	var modelCalled atomic.Bool
	var failReported atomic.Bool
	var failPayload atomic.Pointer[string]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/fail"):
			body, _ := io.ReadAll(r.Body)
			str := string(body)
			failPayload.Store(&str)
			failReported.Store(true)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			modelCalled.Store(true)
			// Wait for the real request deadline instead of relying on a tiny
			// wall-clock sleep, which flakes under race instrumentation.
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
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

	// Simulate clock skew:
	// Manager started the task at Client_Now - 235s, with a 1s budget:
	// Deadline is Client_Now - 235s + 1s.
	// In the old code: time.Until(Deadline) = -234s <= 0, which immediately aborted without running model!
	// In the new code: budget = Deadline.Sub(StartedAt) = 1s > 0, so the client launches model.
	managerStartedAt := time.Now().Add(-235 * time.Second)
	managerDeadline := managerStartedAt.Add(time.Second)

	task := diagnosis.Task{
		JobID: "job-skew-test",
		Issue: model.DiagnosisIssue{
			ID:        "issue-skew-1",
			Kind:      "component",
			Component: "storage",
		},
		Run: model.DiagnosisRun{
			ID:        "run-skew-1",
			StartedAt: managerStartedAt,
			Deadline:  managerDeadline,
		},
		Agent: model.DiagnosisAgent{
			ID:           "storage",
			Executor:     "remote",
			ExecutorID:   "api",
			Instructions: "diagnose storage with clock skew",
		},
	}

	c.execute(context.Background(), task)

	if !modelCalled.Load() {
		t.Fatal("expected model to be called with full relative budget, but it was skipped (likely due to clock skew miscalculation)")
	}
	if !failReported.Load() {
		t.Fatal("expected run to fail after model sleep exceeded 1s budget")
	}
	payload := failPayload.Load()
	if payload == nil || !strings.Contains(*payload, "context deadline exceeded") {
		t.Fatalf("expected failure payload to report context deadline exceeded, got: %v", payload)
	}
}

// TestExecute_PreservesDetailedErrorOnTimeout safeguards that when a model or command execution
// encounters an underlying error during timeout, the error details are preserved and not masked.
func TestExecute_PreservesDetailedErrorOnTimeout(t *testing.T) {
	var failPayload atomic.Pointer[string]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/fail"):
			body, _ := io.ReadAll(r.Body)
			str := string(body)
			failPayload.Store(&str)
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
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
			ID:      "cmd-test",
			Kind:    "command",
			Command: "sleep",
			Args:    []string{"10"},
		}},
	}

	now := time.Now()
	task := diagnosis.Task{
		JobID: "job-timeout-detail-test",
		Issue: model.DiagnosisIssue{
			ID:        "issue-detail-1",
			Kind:      "component",
			Component: "storage",
		},
		Run: model.DiagnosisRun{
			ID:        "run-detail-1",
			StartedAt: now,
			Deadline:  now.Add(300 * time.Millisecond), // short budget (300ms vs 10s sleep)
		},
		Agent: model.DiagnosisAgent{
			ID:           "storage",
			Executor:     "remote",
			ExecutorID:   "cmd-test",
			Instructions: "diagnose timeout detail",
		},
	}

	c.execute(context.Background(), task)

	payload := failPayload.Load()
	if payload == nil {
		t.Fatal("expected failure report to be submitted")
	}
	if !strings.Contains(*payload, "context deadline exceeded") {
		t.Fatalf("expected payload to contain 'context deadline exceeded', got: %s", *payload)
	}
	if !strings.Contains(*payload, "timed out") {
		t.Fatalf("expected payload to preserve detailed error message 'timed out', got: %s", *payload)
	}
}

// TestExecute_UpgradesLegacy30mTimeoutTo2Hours safeguards that when Manager allocates a 30m budget
// (e.g. legacy AgentTimeoutSec=1800), Client automatically upgrades local execution budget to 2 hours.
func TestExecute_UpgradesLegacy30mTimeoutTo2Hours(t *testing.T) {
	var logs strings.Builder
	c := Client{
		Logger: log.New(&logs, "", 0),
	}
	managerStartedAt := time.Now()
	managerDeadline := managerStartedAt.Add(30 * time.Minute)

	task := diagnosis.Task{
		JobID: "job-legacy-timeout-test",
		Issue: model.DiagnosisIssue{
			ID: "issue-legacy-1",
		},
		Run: model.DiagnosisRun{
			ID:        "run-legacy-1",
			StartedAt: managerStartedAt,
			Deadline:  managerDeadline,
		},
		Agent: model.DiagnosisAgent{
			ID: "test-agent",
		},
	}

	// Parent context cancelled immediately so execution doesn't run full duration
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.execute(ctx, task)

	logStr := logs.String()
	if !strings.Contains(logStr, "upgrading local execution budget to 2h0m0s") {
		t.Fatalf("expected client to log upgrading budget to 2h0m0s, got logs: %s", logStr)
	}
	if !strings.Contains(logStr, "session_id") {
		t.Fatalf("expected client log to contain session_id, got logs: %s", logStr)
	}
}
