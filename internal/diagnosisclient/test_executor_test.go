package diagnosisclient

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTestExecutorNotFound(t *testing.T) {
	c := &Client{
		Executors: []Executor{
			{ID: "my-agent", Kind: "command", Command: "dummy"},
		},
	}
	res, err := c.TestExecutor(context.Background(), TestOptions{ExecutorID: "non-existent"})
	if err == nil || res != nil {
		t.Fatalf("expected error for non-existent executor, got res=%v, err=%v", res, err)
	}
	if !strings.Contains(err.Error(), "executor \"non-existent\" not found") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestTestExecutorCommandSuccess(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "test-executor-helper")
	workDir := t.TempDir()
	c := &Client{
		WorkDir: workDir,
		Executors: []Executor{
			{
				ID:        "test-custom",
				Kind:      "command",
				Command:   exe,
				InputMode: "prompt_stdin",
			},
		},
	}

	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := c.TestExecutor(ctx, TestOptions{
		ExecutorID: "test-custom",
		Prompt:     "test-prompt",
		Out:        &buf,
		LiveOutput: true,
	})
	if err != nil {
		t.Fatalf("TestExecutor failed: %v, out=\n%s", err, buf.String())
	}
	if !res.Success {
		t.Fatalf("expected success, got res=%+v", res)
	}
	if !strings.Contains(buf.String(), "✔ Test PASSED") {
		t.Fatalf("expected pass message in output, got:\n%s", buf.String())
	}
}

func TestTestExecutorFailureWithHints(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "prompt-file-mapping")
	// By not setting EXPECTED_PROMPT_FILE, helper will exit with status 7
	workDir := t.TempDir()
	c := &Client{
		WorkDir: workDir,
		Executors: []Executor{
			{
				ID:        "failing-agent",
				Kind:      "command",
				Command:   exe,
				InputMode: "prompt_stdin",
				Args:      []string{"--file", filepath.Join(workDir, "none")},
			},
		},
	}

	var buf bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := c.TestExecutor(ctx, TestOptions{
		ExecutorID: "failing-agent",
		Prompt:     "hello",
		Out:        &buf,
		LiveOutput: true,
	})
	if err == nil {
		t.Fatalf("expected error from failing executor, got nil")
	}
	if res.Success {
		t.Fatalf("expected res.Success=false, got true")
	}
	if len(res.Hints) == 0 {
		t.Fatalf("expected hints on failure, got none")
	}
	if !strings.Contains(buf.String(), "✘ Test FAILED") {
		t.Fatalf("expected fail message in output, got:\n%s", buf.String())
	}
}

func TestExecutorProbeDeadline(t *testing.T) {
	exe, _ := os.Executable()
	c := &Client{WorkDir: t.TempDir(), Executors: []Executor{{ID: "probe", Kind: "command", Command: exe, InputMode: "prompt_stdin"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := c.TestExecutor(ctx, TestOptions{Timeout: time.Millisecond})
	if err == nil || result.Success || !strings.Contains(result.Error, "context canceled") {
		t.Fatalf("canceled probe accepted: %+v %v", result, err)
	}
}

func TestOpenCodeQuotaErrorStopsHangingProvider(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "opencode-quota")
	c := &Client{WorkDir: t.TempDir(), Executors: []Executor{{ID: "opencode", Kind: "opencode", Command: exe}}}
	start := time.Now()
	result, e := c.TestExecutor(context.Background(), TestOptions{Timeout: 10 * time.Second})
	if e == nil || !strings.Contains(result.Error, "Free usage limit reached") || time.Since(start) > 5*time.Second {
		t.Fatalf("quota retry not stopped: %+v %v", result, e)
	}
}
