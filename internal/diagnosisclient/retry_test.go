package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestClientCompleteRetrySuccess(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "counter.txt")
	scriptPath := filepath.Join(tempDir, "flaky_agent.sh")

	script := fmt.Sprintf(`#!/bin/sh
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
if [ "$cnt" -lt 3 ]; then
  echo "transient error attempt $cnt" >&2
  exit 1
fi
echo '{"result":{"summary":"success after retry","verdict":"insufficient","unknowns":[],"memory":"done"}}'
`, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var completedCalled int32
	var failCalled int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/complete") {
			atomic.AddInt32(&completedCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:      "flaky",
				Kind:    "command",
				Command: scriptPath,
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-test",
		Issue: model.DiagnosisIssue{ID: "issue-1", Title: "test issue"},
		Run:   model.DiagnosisRun{ID: "run-1", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "flaky-agent", Executor: "remote", ExecutorID: "flaky"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 0 {
		t.Fatalf("expected 0 fail calls, got %d", atomic.LoadInt32(&failCalled))
	}
	if atomic.LoadInt32(&completedCalled) != 1 {
		t.Fatalf("expected 1 complete call, got %d", atomic.LoadInt32(&completedCalled))
	}

	countBytes, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("failed to read counter file: %v", err)
	}
	val, _ := strconv.Atoi(strings.TrimSpace(string(countBytes)))
	if val != 3 {
		t.Fatalf("expected exactly 3 attempts, got %d", val)
	}
}

func TestClientCompleteRetryExhausted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in short mode")
	}

	tempDir := t.TempDir()
	counterFile := filepath.Join(tempDir, "counter_fail.txt")
	scriptPath := filepath.Join(tempDir, "always_fail.sh")

	script := fmt.Sprintf(`#!/bin/sh
cnt=0
if [ -f "%s" ]; then
  cnt=$(cat "%s")
fi
cnt=$((cnt+1))
echo "$cnt" > "%s"
echo "permanent error $cnt" >&2
exit 1
`, counterFile, counterFile, counterFile)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var failCalled int32
	var failError string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/fail") {
			atomic.AddInt32(&failCalled, 1)
			var payload struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			failError = payload.Error
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/heartbeat") {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "mock-token",
		WorkDir:    tempDir,
		MaxRetries: 3,
		Executors: []Executor{
			{
				ID:      "failing",
				Kind:    "command",
				Command: scriptPath,
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-fail-test",
		Issue: model.DiagnosisIssue{ID: "issue-2", Title: "failing issue"},
		Run:   model.DiagnosisRun{ID: "run-2", Deadline: time.Now().Add(10 * time.Minute)},
		Agent: model.DiagnosisAgent{ID: "fail-agent", Executor: "remote", ExecutorID: "failing"},
	}

	c.execute(context.Background(), task)

	if atomic.LoadInt32(&failCalled) != 1 {
		t.Fatalf("expected 1 fail call, got %d", atomic.LoadInt32(&failCalled))
	}
	if !strings.Contains(failError, "permanent error 3") {
		t.Fatalf("expected failError to mention permanent error 3, got: %s", failError)
	}

	countBytes, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("failed to read counter file: %v", err)
	}
	val, _ := strconv.Atoi(strings.TrimSpace(string(countBytes)))
	if val != 3 {
		t.Fatalf("expected exactly 3 attempts before exhausting, got %d", val)
	}
}
