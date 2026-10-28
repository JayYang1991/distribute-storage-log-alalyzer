//go:build linux || windows

package diagnosisclient

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type shutdownGateWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *shutdownGateWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "[ModelProxy] result submission failed") {
		w.once.Do(func() { close(w.entered) })
		<-w.release
	}
	return len(p), nil
}

func TestClientRunWaitsForExecutors(t *testing.T) {
	dir := t.TempDir()
	exe, _ := os.Executable()
	var claimed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/register"):
			json.NewEncoder(w).Encode(model.DiagnosisRuntime{ID: "runtime", Approved: true})
		case strings.HasSuffix(r.URL.Path, "/claim") && claimed.CompareAndSwap(false, true):
			json.NewEncoder(w).Encode(diagnosis.Task{Kind: "model_proxy", Run: model.DiagnosisRun{ID: "run"}, Agent: model.DiagnosisAgent{ExecutorID: "helper"}, ModelRequest: &model.ExecutionModelRequest{Prompt: "test"}})
		default:
			w.Write([]byte("null"))
		}
	}))
	defer server.Close()
	c := &Client{ManagerURL: server.URL, Token: "test", WorkDir: filepath.Join(dir, "work"),
		Executors: []Executor{{ID: "helper", Kind: "command", Command: exe, Args: []string{"-test.run=^TestExecutorLifecycleHelper$"}, Env: map[string]string{"LIFECYCLE_ROLE": "root", "LIFECYCLE_DIR": dir}}}}
	gate := &shutdownGateWriter{entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate.release) }) }
	defer release()
	c.Logger = log.New(gate, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	root := lifecyclePID(t, dir, "root")
	leaf := lifecyclePID(t, dir, "leaf")
	cancel()
	select {
	case <-gate.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("task did not reach shutdown gate")
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned before task cleanup completed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("client shutdown hung")
	}
	if active := c.GetActiveTasks(); len(active) != 0 {
		t.Fatalf("Run returned with active tasks: %+v", active)
	}
	lifecycleGone(t, root, leaf)
	entries, err := os.ReadDir(c.WorkDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "call-") {
			t.Fatalf("task workspace not removed: %s", entry.Name())
		}
	}
}

type failedStopRuntime struct{ HostProcessRuntime }

func (failedStopRuntime) Stop(*exec.Cmd) error { return errors.New("injected stop failure") }

func TestCleanupPreservesProcessStopFailure(t *testing.T) {
	var reports []model.CleanupStatusReport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report model.CleanupStatusReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Error(err)
		}
		reports = append(reports, report)
		w.Write([]byte("{}"))
	}))
	defer server.Close()
	c := &Client{ManagerURL: server.URL, Token: "test", WorkDir: t.TempDir()}
	ws, err := NewTaskWorkspace(c.WorkDir, "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	cleaner := NewTaskCleaner(c)
	if err = cleaner.CleanupInstance(context.Background(), ws, failedStopRuntime{}, &exec.Cmd{}); err == nil {
		t.Fatal("stop failure ignored")
	}
	if _, err = os.Stat(ws.RootDir); err != nil {
		t.Fatal("workspace deleted while process may still run")
	}
	if n := cleaner.ProcessPendingCleanups(context.Background()); n != 0 {
		t.Fatal("unverified process cleanup accepted")
	}
	queue, err := cleaner.loadQueue()
	if err != nil || len(queue) != 1 || queue[0].ProcessStopError == "" {
		t.Fatalf("lost stop failure: %+v %v", queue, err)
	}
	if len(reports) != 2 {
		t.Fatalf("expected initial and retry reports: %+v", reports)
	}
	for _, report := range reports {
		if report.Status != "cleanup_failed" || !strings.Contains(report.ErrorSummary, "injected stop failure") {
			t.Fatalf("false cleanup success: %+v", report)
		}
	}
}
