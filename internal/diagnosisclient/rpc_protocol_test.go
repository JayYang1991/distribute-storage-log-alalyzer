package diagnosisclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// TestRPCHelperSubprocess acts as a persistent stdio_rpc_v1 worker process for tests.
func TestRPCHelperSubprocess(t *testing.T) {
	if os.Getenv("TEST_RPC_HELPER") != "1" {
		return
	}
	pid := os.Getpid()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	emit := func(f rpcResponseFrame) {
		raw, _ := json.Marshal(f)
		fmt.Fprintln(os.Stdout, string(raw))
	}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequestFrame
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		switch req.Type {
		case "session.close":
			if logPath := os.Getenv("TEST_RPC_CLOSE_LOG"); logPath != "" {
				_ = os.WriteFile(logPath, []byte("closed:"+req.SessionID), 0600)
			}
			emit(rpcResponseFrame{Type: "session.closed", SessionID: req.SessionID})
			os.Exit(0)
		case "turn.cancel":
			if logPath := os.Getenv("TEST_RPC_CANCEL_LOG"); logPath != "" {
				_ = os.WriteFile(logPath, []byte("cancelled:"+req.ID), 0600)
			}
			os.Exit(0)
		case "turn.run":
			switch req.Prompt {
			case "nonretryable":
				f := false
				emit(rpcResponseFrame{Type: "error", ID: req.ID, Error: &rpcErrorPayload{Code: "auth_failed", Message: "invalid api key", Retryable: &f}})
			case "context_exceeded":
				emit(rpcResponseFrame{Type: "error", ID: req.ID, Error: &rpcErrorPayload{Code: "context_exceeded", Message: "window full"}})
			case "crash":
				os.Exit(42)
			case "hang":
				// Simulate an in-flight turn while keeping the stdin reader responsive to turn.cancel.
				go func() {
					time.Sleep(30 * time.Second)
					os.Exit(1)
				}()
			default:
				emit(rpcResponseFrame{Type: "trace", ID: req.ID, Action: "rpc: thinking", Summary: "processing " + req.Prompt})
				emit(rpcResponseFrame{Type: "delta", ID: req.ID, Text: fmt.Sprintf("pid=%d ", pid)})
				emit(rpcResponseFrame{Type: "delta", ID: req.ID, Text: req.Prompt})
				emit(rpcResponseFrame{Type: "usage", ID: req.ID, Usage: &rpcUsagePayload{InputTokens: 30, OutputTokens: 12, CacheReadInputTokens: 5, CostUSD: 0.02, HasCost: true}})
				emit(rpcResponseFrame{Type: "result", ID: req.ID, SessionID: fmt.Sprintf("rpc_sess_%d", pid), Text: fmt.Sprintf("pid=%d %s", pid, req.Prompt)})
			}
		}
	}
	os.Exit(0)
}

func TestPersistentRPCPoolReuseTelemetryAndLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	closeLog := dir + "/close.log"
	c := &Client{WorkDir: dir, Token: "tok"}
	defer c.CloseRPCPool()

	execCfg := Executor{
		ID:          "rpc-exec",
		Kind:        "command",
		Protocol:    "stdio_rpc_v1",
		Command:     exe,
		Args:        []string{"-test.run=^TestRPCHelperSubprocess$"},
		SessionMode: "capture",
		Env: map[string]string{
			"TEST_RPC_HELPER":    "1",
			"TEST_RPC_CLOSE_LOG": closeLog,
		},
	}

	task := diagnosis.Task{JobID: "job-rpc", Issue: model.DiagnosisIssue{ID: "issue-rpc"}, Agent: model.DiagnosisAgent{ID: "ag-rpc"}}
	sess, err := c.issueSession(task, execCfg)
	if err != nil {
		t.Fatal(err)
	}

	var firstPID string
	for i := 1; i <= 3; i++ {
		var traces []string
		var actions []string
		var deltas []string
		reporter := &streamingReporter{send: func(s string) { traces = append(traces, s) }}
		ctx := context.WithValue(context.Background(), testReporterKey{}, reporter)
		res, err := c.commandCompleteDetailedIn(ctx, execCfg, "SYS", fmt.Sprintf("turn-%d", i), sess.workDir(), sess, func(chunk string) error {
			deltas = append(deltas, chunk)
			return nil
		})
		_ = actions
		if err != nil {
			t.Fatalf("turn %d failed: %v", i, err)
		}
		parts := strings.SplitN(res.Text, " ", 2)
		if firstPID == "" {
			firstPID = parts[0]
		} else if parts[0] != firstPID {
			t.Fatalf("expected persistent PID reuse across turns: turn 1=%s, turn %d=%s", firstPID, i, parts[0])
		}
		if !strings.Contains(strings.Join(deltas, ""), fmt.Sprintf("turn-%d", i)) {
			t.Fatalf("expected delta streaming, got %v", deltas)
		}
		reporter.Flush()
		if !strings.Contains(strings.Join(traces, ""), "[TRACE][rpc]") {
			t.Fatalf("expected rpc trace emitted, got %v", traces)
		}
		if !res.UsageReported || res.Usage.PromptTokens != 30 || res.Usage.CompletionTokens != 12 || res.Usage.PromptCacheHitTokens != 5 || !res.CostReported {
			t.Fatalf("unexpected RPC usage: %+v", res)
		}
		if !strings.HasPrefix(sess.ID, "rpc_sess_") {
			t.Fatalf("expected session ID captured from RPC result, got %q", sess.ID)
		}
	}

	// Non-retryable error maps to isNonRetryableExecutorError.
	if _, err := c.commandCompleteDetailedIn(context.Background(), execCfg, "SYS", "nonretryable", sess.workDir(), sess, nil); !isNonRetryableExecutorError(err) {
		t.Fatalf("expected non-retryable RPC error, got %v", err)
	}

	// context_exceeded error maps to ai.ErrModelContextExceeded.
	if _, err := c.commandCompleteDetailedIn(context.Background(), execCfg, "SYS", "context_exceeded", sess.workDir(), sess, nil); !ai.IsContextExceeded(err) {
		t.Fatalf("expected ai.IsContextExceeded for RPC context_exceeded, got %v", err)
	}

	// Crash eviction: next turn spawns a fresh PID cleanly.
	if _, err := c.commandCompleteDetailedIn(context.Background(), execCfg, "SYS", "crash", sess.workDir(), sess, nil); err == nil {
		t.Fatalf("expected crash turn to return error")
	}
	resAfterCrash, err := c.commandCompleteDetailedIn(context.Background(), execCfg, "SYS", "after-crash", sess.workDir(), sess, nil)
	if err != nil {
		t.Fatalf("expected recovery after crash, got %v", err)
	}
	if strings.HasPrefix(resAfterCrash.Text, firstPID+" ") {
		t.Fatalf("expected fresh PID after crash, still got %s", firstPID)
	}

	// Graceful session.close on cleanup.
	if err := sess.cleanup(context.Background()); err != nil {
		t.Fatalf("session cleanup failed: %v", err)
	}
	closeRaw, err := os.ReadFile(closeLog)
	if err != nil || !strings.HasPrefix(string(closeRaw), "closed:") {
		t.Fatalf("expected session.close sent on cleanup, got %q (err=%v)", string(closeRaw), err)
	}
}

func TestPersistentRPCPoolCancelCleansProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cancelLog := dir + "/cancel.log"
	c := &Client{WorkDir: dir, Token: "tok"}
	defer c.CloseRPCPool()

	execCfg := Executor{
		ID:       "rpc-cancel",
		Kind:     "command",
		Protocol: "stdio_rpc_v1",
		Command:  exe,
		Args:     []string{"-test.run=^TestRPCHelperSubprocess$"},
		Env: map[string]string{
			"TEST_RPC_HELPER":     "1",
			"TEST_RPC_CANCEL_LOG": cancelLog,
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = c.commandCompleteDetailedIn(ctx, execCfg, "SYS", "hang", dir, nil, nil)
	if err == nil {
		t.Fatal("expected cancelled RPC turn to fail")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("expected cancel to finish promptly, took %v", time.Since(start))
	}
	raw, _ := os.ReadFile(cancelLog)
	if !strings.HasPrefix(string(raw), "cancelled:") {
		t.Fatalf("expected turn.cancel frame delivered, got %q", string(raw))
	}
}
