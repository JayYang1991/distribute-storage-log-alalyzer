package diagnosisclient

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestParseClaudeOutputLegacyAndStreamJSON(t *testing.T) {
	legacy := []byte(`{"session_id":"11111111-1111-4111-8111-111111111111","result":"legacy answer","is_error":false}`)
	got, err := parseClaudeOutput(legacy)
	if err != nil || got != "legacy answer" {
		t.Fatalf("legacy parse failed: got=%q err=%v", got, err)
	}

	ndjson := []byte(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"analyzing"},{"type":"tool_use","name":"Bash","input":{"command":"rg err /tmp/log"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"matched"}]}}`,
		`{"type":"result","subtype":"success","session_id":"11111111-1111-4111-8111-111111111111","result":"stream answer","is_error":false}`,
	}, "\n"))
	got, err = parseClaudeOutput(ndjson)
	if err != nil || got != "stream answer" {
		t.Fatalf("stream-json parse failed: got=%q err=%v", got, err)
	}

	errPayload := []byte(`{"type":"result","result":"failed cleanly","is_error":true}`)
	if _, err := parseClaudeOutput(errPayload); err == nil || !strings.Contains(err.Error(), "failed cleanly") {
		t.Fatalf("expected error containing 'failed cleanly' when is_error=true, got %v", err)
	}

	errArrayPayload := []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["No conversation found with session ID: 2c2e8ee6-44b2-bd84-60fe-761e93cc7918"]}`)
	if _, err := parseClaudeOutput(errArrayPayload); err == nil || !strings.Contains(err.Error(), "No conversation found with session ID: 2c2e8ee6-44b2-bd84-60fe-761e93cc7918") {
		t.Fatalf("expected error containing session not found message from errors array, got %v", err)
	}

	primaryReport := "# 完整报告\n" + strings.Repeat("证据分析。", 500)
	multiResultNDJSON := []byte(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}`,
		fmt.Sprintf(`{"type":"result","subtype":"success","num_turns":106,"is_error":false,"result":%q}`, primaryReport),
		`{"type":"system","subtype":"task_notification","task_id":"bg-1","status":"completed"}`,
		`{"type":"result","subtype":"success","num_turns":1,"is_error":false,"result":"后台任务 1 已完成，结论不变。"}`,
		`{"type":"system","subtype":"task_notification","task_id":"bg-2","status":"completed"}`,
		`{"type":"result","subtype":"success","num_turns":1,"is_error":false,"result":"后台任务 2 确认，结论不变。"}`,
	}, "\n"))
	got, err = parseClaudeOutput(multiResultNDJSON)
	if err != nil || got != primaryReport {
		t.Fatalf("expected primary report preserved across task_notification results, got len=%d err=%v", len(got), err)
	}
}

func TestExecutorEventTapFormattingAndRawPreservation(t *testing.T) {
	var (
		mu       sync.Mutex
		reported []string
		actions  []string
	)
	reporter := &streamingReporter{
		send: func(chunk string) {
			mu.Lock()
			reported = append(reported, chunk)
			mu.Unlock()
		},
	}

	rawLines := []string{
		`{"type":"step_start","sessionID":"ses_abc"}`,
		`{"type":"tool_use","sessionID":"ses_abc","part":{"type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"grep -n timeout inputs/mds.log"}}}}`,
		`{"type":"text","sessionID":"ses_abc","part":{"id":"txt1","text":"{\"verdict\":\"insufficient\",\"summary\":\"checked mds\"}"}}`,
		`{"type":"step_finish","part":{"reason":"stop"}}`,
	}
	rawInput := strings.Join(rawLines, "\n") + "\n"

	tap := newExecutorEventTap("opencode", reporter, func(action string) {
		mu.Lock()
		actions = append(actions, action)
		mu.Unlock()
	}, nil)
	sw := &streamWriter{limit: 1 << 20, reporter: reporter, tap: tap}

	// Feed partial chunks to ensure partial NDJSON lines buffer until newline.
	splitAt := len(rawLines[0]) + 15
	if _, err := sw.Write([]byte(rawInput[:splitAt])); err != nil {
		t.Fatal(err)
	}
	if _, err := sw.Write([]byte(rawInput[splitAt:])); err != nil {
		t.Fatal(err)
	}
	tap.Flush()
	reporter.Flush()

	if sw.String() != rawInput {
		t.Fatalf("raw stream buffer mutated:\ngot:  %q\nwant: %q", sw.String(), rawInput)
	}
	answer, err := parseOpenCodeOutput(sw.String())
	if err != nil || !strings.Contains(answer, "checked mds") {
		t.Fatalf("parseOpenCodeOutput failed after tap: answer=%q err=%v", answer, err)
	}

	mu.Lock()
	joined := strings.Join(reported, "")
	actCopy := append([]string(nil), actions...)
	mu.Unlock()

	if !strings.Contains(joined, "[TRACE][opencode] step started") {
		t.Fatalf("expected step started trace line, got: %q", joined)
	}
	if !strings.Contains(joined, "[TRACE][opencode] tool bash (completed)") {
		t.Fatalf("expected tool use trace line, got: %q", joined)
	}
	if len(actCopy) == 0 || !strings.Contains(strings.Join(actCopy, ","), "tool: bash") {
		t.Fatalf("expected action updates including tool: bash, got: %v", actCopy)
	}

	// Verify claude + codex + non-JSON fallback lines also format safely.
	claudeSummary, claudeAction, ok := formatExecutorEventLine("claude", `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"inputs/osd.log"}}]}}`)
	if !ok || !strings.Contains(claudeSummary, "tool_use Read") || claudeAction != "tool: Read" {
		t.Fatalf("unexpected claude formatting: summary=%q action=%q ok=%v", claudeSummary, claudeAction, ok)
	}
	codexSummary, codexAction, ok := formatExecutorEventLine("codex", `{"type":"item.completed","item":{"type":"command_execution","status":"completed","command":"wc -l inputs/*.log"}}`)
	if !ok || !strings.Contains(codexSummary, "[TRACE][codex] cmd (completed):") || !strings.HasPrefix(codexAction, "cmd: wc -l") {
		t.Fatalf("unexpected codex formatting: summary=%q action=%q ok=%v", codexSummary, codexAction, ok)
	}
	fallbackSummary, _, ok := formatExecutorEventLine("opencode", "INFO  2026-11-28T12:00:00Z executing python helper")
	if !ok || !strings.Contains(fallbackSummary, "[TRACE][opencode] INFO 2026-11-28T12:00:00Z executing python helper") {
		t.Fatalf("unexpected non-JSON fallback: %q ok=%v", fallbackSummary, ok)
	}
}

func TestDisableLiveTracePreservesLegacyBehavior(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping script helper test in short mode")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script helper test")
	}
	dir := t.TempDir()
	argsOut := filepath.Join(dir, "captured_args.txt")
	envOut := filepath.Join(dir, "captured_env.txt")

	scriptPath := filepath.Join(dir, "mock-cli.sh")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
printenv PYTHONUNBUFFERED > %q 2>/dev/null || true
case "$1" in
  -p)
    printf '{"result":"{\"verdict\":\"insufficient\",\"summary\":\"claude ok\"}","is_error":false}\n'
    ;;
  run)
    printf '{"type":"text","part":{"id":"1","text":"{\"verdict\":\"insufficient\",\"summary\":\"opencode ok\"}"}}\n'
    printf '{"type":"step_finish","part":{"reason":"stop"}}\n'
    ;;
  *)
    printf '{"verdict":"insufficient","summary":"command ok"}\n'
    ;;
esac
`, argsOut, envOut)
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
	ctx := context.WithValue(context.Background(), testReporterKey{}, reporter)

	c := &Client{WorkDir: dir}
	c.trackTaskStart(&ActiveTask{
		RunID:      "run-disable-test",
		JobID:      "job-1",
		IssueID:    "issue-1",
		AgentID:    "agent-1",
		ExecutorID: "claude",
	})

	// Legacy opt-out claude should use "--output-format json" and emit raw stdout without [TRACE].
	execClaude := Executor{
		ID:               "claude-legacy",
		Kind:             "claude",
		Command:          scriptPath,
		DisableLiveTrace: true,
	}
	out, err := c.commandCompleteIn(ctx, execClaude, "sys", "prompt", dir, nil)
	if err != nil || !strings.Contains(out, "claude ok") {
		t.Fatalf("claude DisableLiveTrace failed: out=%q err=%v", out, err)
	}
	capturedArgs, _ := os.ReadFile(argsOut)
	if !strings.Contains(string(capturedArgs), "--output-format\njson\n") {
		t.Fatalf("expected legacy --output-format json args, got:\n%s", string(capturedArgs))
	}
	mu.Lock()
	joinedChunks := strings.Join(chunks, "")
	chunks = nil
	mu.Unlock()
	if strings.Contains(joinedChunks, "[TRACE]") {
		t.Fatalf("expected no [TRACE] formatting when DisableLiveTrace=true, got:\n%s", joinedChunks)
	}

	// Default claude should upgrade to stream-json --verbose and update CurrentAction.
	execClaudeLive := Executor{
		ID:      "claude-live",
		Kind:    "claude",
		Command: scriptPath,
	}
	liveCtx := WithTaskMeta(ctx, TaskMeta{JobID: "job-1", RunID: "run-disable-test", IssueID: "issue-1"})
	// Run against a helper script outputting stream-json lines.
	streamScriptPath := filepath.Join(dir, "mock-claude-stream.sh")
	streamScript := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
printf '{"type":"system","subtype":"init"}\n'
printf '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"panic"}}]}}\n'
printf '{"type":"result","result":"{\"verdict\":\"insufficient\",\"summary\":\"claude live ok\"}","is_error":false}\n'
`, argsOut)
	if err := os.WriteFile(streamScriptPath, []byte(streamScript), 0755); err != nil {
		t.Fatal(err)
	}
	execClaudeLive.Command = streamScriptPath
	out, err = c.commandCompleteIn(liveCtx, execClaudeLive, "sys", "prompt", dir, nil)
	if err != nil || !strings.Contains(out, "claude live ok") {
		t.Fatalf("claude live trace failed: out=%q err=%v", out, err)
	}
	c.tasksMu.RLock()
	actionAfter := ""
	if task := c.activeTasks["run-disable-test"]; task != nil {
		actionAfter = task.CurrentAction
	}
	c.tasksMu.RUnlock()
	if actionAfter != "claude: completed" {
		t.Fatalf("expected activeTask.CurrentAction updated to claude: completed, got %q", actionAfter)
	}
	capturedArgs, _ = os.ReadFile(argsOut)
	if !strings.Contains(string(capturedArgs), "--output-format\nstream-json\n--verbose") {
		t.Fatalf("expected stream-json --verbose args, got:\n%s", string(capturedArgs))
	}
	mu.Lock()
	joinedChunks = strings.Join(chunks, "")
	chunks = nil
	mu.Unlock()
	if !strings.Contains(joinedChunks, "[TRACE][claude] tool_use Grep") {
		t.Fatalf("expected claude live trace chunk, got:\n%s", joinedChunks)
	}

	// Legacy opt-out opencode should keep ERROR log level.
	execOCLegacy := Executor{
		ID:               "oc-legacy",
		Kind:             "opencode",
		Command:          scriptPath,
		DisableLiveTrace: true,
	}
	out, err = c.commandCompleteIn(ctx, execOCLegacy, "sys", "prompt", dir, nil)
	if err != nil || !strings.Contains(out, "opencode ok") {
		t.Fatalf("opencode DisableLiveTrace failed: out=%q err=%v", out, err)
	}
	capturedArgs, _ = os.ReadFile(argsOut)
	if !strings.Contains(string(capturedArgs), "--log-level\nERROR\n") {
		t.Fatalf("expected ERROR log level for legacy opencode, got:\n%s", string(capturedArgs))
	}

	// Legacy opt-out command should NOT inject PYTHONUNBUFFERED=1, default command SHOULD inject it.
	execCmdLegacy := Executor{
		ID:               "cmd-legacy",
		Kind:             "command",
		Command:          scriptPath,
		DisableLiveTrace: true,
	}
	out, err = c.commandCompleteIn(ctx, execCmdLegacy, "sys", "prompt", dir, nil)
	if err != nil || !strings.Contains(out, "command ok") {
		t.Fatalf("command DisableLiveTrace failed: out=%q err=%v", out, err)
	}
	capturedEnv, _ := os.ReadFile(envOut)
	if strings.TrimSpace(string(capturedEnv)) != "" {
		t.Fatalf("expected empty PYTHONUNBUFFERED when DisableLiveTrace=true, got %q", string(capturedEnv))
	}

	execCmdLive := Executor{
		ID:      "cmd-live",
		Kind:    "command",
		Command: scriptPath,
	}
	out, err = c.commandCompleteIn(ctx, execCmdLive, "sys", "prompt", dir, nil)
	if err != nil || !strings.Contains(out, "command ok") {
		t.Fatalf("command live failed: out=%q err=%v", out, err)
	}
	capturedEnv, _ = os.ReadFile(envOut)
	if strings.TrimSpace(string(capturedEnv)) != "1" {
		t.Fatalf("expected PYTHONUNBUFFERED=1 for default command executor, got %q", string(capturedEnv))
	}
}
