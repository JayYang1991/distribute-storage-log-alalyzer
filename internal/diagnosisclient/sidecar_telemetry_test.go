package diagnosisclient

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInspectOutputsSnapshot(t *testing.T) {
	if snap := inspectOutputsSnapshot(filepath.Join(t.TempDir(), "missing")); snap.FileCount != 0 || snap.TotalBytes != 0 {
		t.Fatalf("expected empty snapshot for missing dir, got %+v", snap)
	}

	dir := t.TempDir()
	oldFile := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(oldFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Minute)
	_ = os.Chtimes(oldFile, past, past)

	subDir := filepath.Join(dir, "nested")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	newFile := filepath.Join(subDir, "result.json")
	if err := os.WriteFile(newFile, []byte(`{"ok":true}`+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	snap := inspectOutputsSnapshot(dir)
	if snap.FileCount != 2 || snap.TotalBytes != 17 || snap.NewestFile != "nested/result.json" {
		t.Fatalf("unexpected outputs snapshot: %+v", snap)
	}
}

func TestSidecarTelemetryAndStallWatchdog(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping sidecar timing test in short mode")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper test")
	}

	rootDir := t.TempDir()
	workDir := filepath.Join(rootDir, "work")
	outputsDir := filepath.Join(rootDir, "outputs")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outputsDir, 0755); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(rootDir, "slow-worker.sh")
	script := `#!/bin/sh
sleep 0.04
printf 'partial-work\n' > "$TASK_OUTPUTS/intermediate.log"
sleep 0.18
printf '{"verdict":"insufficient","summary":"sidecar telemetry ok"}\n'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var (
		mu     sync.Mutex
		chunks []string
	)
	reporter := &streamingReporter{
		send: func(chunk string) {
			mu.Lock()
			chunks = append(chunks, chunk)
			mu.Unlock()
		},
	}

	c := &Client{
		WorkDir:           rootDir,
		TelemetryInterval: 25 * time.Millisecond,
		StallWarningAfter: 65 * time.Millisecond,
	}
	c.trackTaskStart(&ActiveTask{
		RunID:      "run-sidecar-1",
		JobID:      "job-1",
		IssueID:    "issue-1",
		AgentID:    "agent-1",
		ExecutorID: "cmd-slow",
	})

	ctx := context.WithValue(context.Background(), testReporterKey{}, reporter)
	ctx = WithTaskMeta(ctx, TaskMeta{
		JobID:      "job-1",
		RunID:      "run-sidecar-1",
		IssueID:    "issue-1",
		ExecutorID: "cmd-slow",
		Workspace: &TaskWorkspace{
			InstanceID:   "inst-1",
			WorkspaceDir: rootDir,
			OutputsDir:   outputsDir,
			TmpDir:       rootDir,
		},
	})

	out, err := c.commandCompleteIn(ctx, Executor{
		ID:      "cmd-slow",
		Kind:    "command",
		Command: scriptPath,
	}, "sys", "prompt", workDir, nil)
	if err != nil || !strings.Contains(out, "sidecar telemetry ok") {
		t.Fatalf("commandCompleteIn failed: out=%q err=%v", out, err)
	}

	mu.Lock()
	joined := strings.Join(chunks, "")
	mu.Unlock()

	if !strings.Contains(joined, "[SIDECAR]") {
		t.Fatalf("expected [SIDECAR] heartbeat lines, got:\n%s", joined)
	}
	if !strings.Contains(joined, "outputs=1") {
		t.Fatalf("expected outputs=1 telemetry update, got:\n%s", joined)
	}
	if !strings.Contains(joined, "[WATCHDOG]") {
		t.Fatalf("expected [WATCHDOG] stall alert after silence, got:\n%s", joined)
	}

	c.tasksMu.RLock()
	action := ""
	if task := c.activeTasks["run-sidecar-1"]; task != nil {
		action = task.CurrentAction
	}
	c.tasksMu.RUnlock()
	if action == "" {
		t.Fatalf("expected non-empty CurrentAction from sidecar telemetry/watchdog")
	}

	// Verify DisableLiveTrace suppresses sidecar and watchdog noise too.
	mu.Lock()
	chunks = nil
	mu.Unlock()
	out, err = c.commandCompleteIn(ctx, Executor{
		ID:               "cmd-slow-quiet",
		Kind:             "command",
		Command:          scriptPath,
		DisableLiveTrace: true,
	}, "sys", "prompt", workDir, nil)
	if err != nil || !strings.Contains(out, "sidecar telemetry ok") {
		t.Fatalf("commandCompleteIn DisableLiveTrace failed: out=%q err=%v", out, err)
	}
	mu.Lock()
	quietJoined := strings.Join(chunks, "")
	mu.Unlock()
	if strings.Contains(quietJoined, "[SIDECAR]") || strings.Contains(quietJoined, "[WATCHDOG]") {
		t.Fatalf("expected no sidecar/watchdog lines when DisableLiveTrace=true, got:\n%s", quietJoined)
	}
}

func TestInspectProcessTreeDetectsChildAndRedactsToken(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc process tree test")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	secret := "super-secret-cluster-token-xyz"
	cmd := exec.Command(exe, secret)
	cmd.Env = append(os.Environ(), "TEST_EXECUTOR_HELPER=hang")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	// Wait briefly until child cmdline is visible in /proc.
	var snap processTreeSnapshot
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap = inspectProcessTree(os.Getpid(), secret)
		joined := strings.Join(snap.ActiveLeaves, " | ")
		if snap.HasRoot && snap.ProcCount >= 2 && strings.Contains(joined, "[REDACTED]") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	joined := strings.Join(snap.ActiveLeaves, " | ")
	if !snap.HasRoot || snap.ProcCount < 2 {
		t.Fatalf("expected root + child in process tree snapshot, got %+v", snap)
	}
	if snap.TotalRSSBytes == 0 {
		t.Fatalf("expected non-zero RSS sum, got %+v", snap)
	}
	if strings.Contains(joined, secret) {
		t.Fatalf("secret token leaked in leaf cmdline: %q", joined)
	}
	if !strings.Contains(joined, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] token placeholder in leaf cmdline, got %+v", snap.ActiveLeaves)
	}
	_ = fmt.Sprintf("checked pid %d", cmd.Process.Pid)
}
