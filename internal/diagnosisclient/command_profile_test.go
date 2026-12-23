package diagnosisclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func writeExecScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test helper")
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return p
}

func TestCommandPresetResolutionAndOverrides(t *testing.T) {
	cases := []struct {
		preset     string
		wantInput  string
		wantOutput string
		wantTrace  string
		wantSess   string
		wantField  string
		wantSkill  string
	}{
		{"claude", "prompt_stdin", "claude_stream", "claude", "capture", "session_id", ".claude/skills"},
		{"codex", "prompt_stdin", "codex_jsonl", "codex", "capture", "thread_id", ".agents/skills"},
		{"opencode", "prompt_stdin", "opencode_json", "opencode", "capture", "sessionID", ".opencode/skills"},
		{"agy", "agy_stream", "agy_stream", "agy", "disabled", "", "none"},
		{"gemini", "prompt_stdin", "auto", "json_lines", "auto", "", ".gemini/skills"},
		{"cursor", "prompt_stdin", "auto", "json_lines", "auto", "", ".cursor/skills"},
	}
	for _, tc := range cases {
		eff := resolveCommandExecutor(Executor{
			ID:     "cmd-" + tc.preset,
			Kind:   "command",
			Preset: tc.preset,
		})
		if eff.InputMode != tc.wantInput {
			t.Errorf("preset %s: input_mode=%q want %q", tc.preset, eff.InputMode, tc.wantInput)
		}
		if eff.OutputFormat != tc.wantOutput {
			t.Errorf("preset %s: output_format=%q want %q", tc.preset, eff.OutputFormat, tc.wantOutput)
		}
		if eff.TraceFormat != tc.wantTrace {
			t.Errorf("preset %s: trace_format=%q want %q", tc.preset, eff.TraceFormat, tc.wantTrace)
		}
		if eff.SessionMode != tc.wantSess {
			t.Errorf("preset %s: session_mode=%q want %q", tc.preset, eff.SessionMode, tc.wantSess)
		}
		if eff.SessionIDField != tc.wantField {
			t.Errorf("preset %s: session_id_field=%q want %q", tc.preset, eff.SessionIDField, tc.wantField)
		}
		if len(eff.SkillDirs) == 0 || eff.SkillDirs[0] != tc.wantSkill {
			t.Errorf("preset %s: skill_dirs=%v want [%q]", tc.preset, eff.SkillDirs, tc.wantSkill)
		}
	}

	// Explicit user fields must take precedence over preset defaults.
	custom := resolveCommandExecutor(Executor{
		ID:                 "claude-custom",
		Kind:               "command",
		Preset:             "claude",
		InputMode:          "stdin_prompt_only",
		OutputFormat:       "json",
		TraceFormat:        "json_lines",
		SessionMode:        "disabled",
		Args:               []string{"--custom"},
		StatelessArgs:      []string{"--oneshot"},
		VersionArgs:        []string{"-V"},
		SkillDirs:          []string{".custom/skills"},
		FatalErrorPatterns: []string{"custom fatal"},
	})
	if custom.InputMode != "stdin_prompt_only" || custom.OutputFormat != "json" || custom.TraceFormat != "json_lines" || custom.SessionMode != "disabled" {
		t.Fatalf("user overrides lost: %+v", custom)
	}
	if len(custom.Args) != 1 || custom.Args[0] != "--custom" {
		t.Fatalf("args override lost: %v", custom.Args)
	}
	if len(custom.StatelessArgs) != 1 || custom.StatelessArgs[0] != "--oneshot" {
		t.Fatalf("stateless_args override lost: %v", custom.StatelessArgs)
	}
	if len(custom.VersionArgs) != 1 || custom.VersionArgs[0] != "-V" {
		t.Fatalf("version_args override lost: %v", custom.VersionArgs)
	}
	if len(custom.SkillDirs) != 1 || custom.SkillDirs[0] != ".custom/skills" {
		t.Fatalf("skill_dirs override lost: %v", custom.SkillDirs)
	}
	if len(custom.FatalErrorPatterns) != 1 || custom.FatalErrorPatterns[0] != "custom fatal" {
		t.Fatalf("fatal_error_patterns override lost: %v", custom.FatalErrorPatterns)
	}
}

func TestValidateCommandExtensions(t *testing.T) {
	valid := []Executor{
		{ID: "plain", Kind: "command", Command: "echo"},
		{
			ID:                 "full",
			Kind:               "command",
			Command:            "mycli",
			Preset:             "claude",
			InputMode:          "agy_stream",
			OutputFormat:       "codex_jsonl",
			ResultField:        "data.final_answer",
			TraceFormat:        "json_lines",
			SessionMode:        "capture",
			SessionIDField:     "meta.session_id",
			SkillDirs:          []string{".mycli/skills", "skills"},
			FatalErrorPatterns: []string{"quota exceeded"},
		},
		{ID: "inline-skills", Kind: "command", Command: "mycli", SkillDirs: []string{"none"}},
	}
	if err := ValidateExecutors(valid); err != nil {
		t.Fatalf("expected valid executors to pass, got %v", err)
	}

	invalid := []struct {
		name string
		exec Executor
	}{
		{"bad preset", Executor{ID: "x", Kind: "command", Command: "c", Preset: "unknown"}},
		{"bad input_mode", Executor{ID: "x", Kind: "command", Command: "c", InputMode: "weird"}},
		{"bad output_format", Executor{ID: "x", Kind: "command", Command: "c", OutputFormat: "xml"}},
		{"bad trace_format", Executor{ID: "x", Kind: "command", Command: "c", TraceFormat: "binary"}},
		{"bad session_mode", Executor{ID: "x", Kind: "command", Command: "c", SessionMode: "maybe"}},
		{"bad result_field", Executor{ID: "x", Kind: "command", Command: "c", ResultField: "a..b"}},
		{"bad session_id_field", Executor{ID: "x", Kind: "command", Command: "c", SessionIDField: "123bad"}},
		{"abs skill_dir", Executor{ID: "x", Kind: "command", Command: "c", SkillDirs: []string{"/etc/skills"}}},
		{"traversal skill_dir", Executor{ID: "x", Kind: "command", Command: "c", SkillDirs: []string{"../outside"}}},
		{"mixed none skill_dir", Executor{ID: "x", Kind: "command", Command: "c", SkillDirs: []string{"none", ".skills"}}},
		{"empty fatal pattern", Executor{ID: "x", Kind: "command", Command: "c", FatalErrorPatterns: []string{"   "}}},
		{"too many fatal patterns", Executor{ID: "x", Kind: "command", Command: "c", FatalErrorPatterns: make([]string, 17)}},
		{"extension on codex", Executor{ID: "x", Kind: "codex", OutputFormat: "text"}},
		{"extension on claude", Executor{ID: "x", Kind: "claude", Preset: "claude"}},
	}
	for _, tc := range invalid {
		if err := ValidateExecutors([]Executor{tc.exec}); err == nil {
			t.Errorf("case %q: expected validation error, got nil", tc.name)
		}
	}
}

func TestParseCommandOutputFormatsAndResultField(t *testing.T) {
	ctx := context.Background()

	// text
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "text"}, []byte("  hello world  ")); err != nil || got != "hello world" {
		t.Fatalf("text format: got=%q err=%v", got, err)
	}

	// json
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "json"}, []byte("noise\n{\"ok\":true,\"answer\":\"yes\"}\ntrailing")); err != nil || !strings.Contains(got, "\"ok\":true") {
		t.Fatalf("json format: got=%q err=%v", got, err)
	}
	if _, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "json"}, []byte("plain non-json")); err == nil {
		t.Fatalf("json format: expected error for non-JSON output")
	}

	// claude_stream
	claudeOut := "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"11111111-1111-4111-8111-111111111111\"}\n{\"type\":\"result\",\"is_error\":false,\"result\":\"claude-ok\"}\n"
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "claude_stream"}, []byte(claudeOut)); err != nil || got != "claude-ok" {
		t.Fatalf("claude_stream: got=%q err=%v", got, err)
	}

	// codex_jsonl
	codexOut := "{\"type\":\"thread.started\",\"thread_id\":\"22222222-2222-4222-8222-222222222222\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"codex-ok\"}}\n"
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "codex_jsonl"}, []byte(codexOut)); err != nil || got != "codex-ok" {
		t.Fatalf("codex_jsonl: got=%q err=%v", got, err)
	}

	// opencode_json
	ocOut := "{\"type\":\"text\",\"sessionID\":\"ses_abc123\",\"part\":{\"id\":\"p1\",\"text\":\"opencode-ok\"}}\n{\"type\":\"step_finish\",\"sessionID\":\"ses_abc123\",\"part\":{\"reason\":\"stop\"}}\n"
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "opencode_json"}, []byte(ocOut)); err != nil || got != "opencode-ok" {
		t.Fatalf("opencode_json: got=%q err=%v", got, err)
	}

	// agy_stream
	agyOut := "{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"agy-ok\"}}\n"
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", OutputFormat: "agy_stream"}, []byte(agyOut)); err != nil || got != "agy-ok" {
		t.Fatalf("agy_stream: got=%q err=%v", got, err)
	}

	// Custom result_field dot-path on NDJSON (last matching line wins)
	ndjson := "{\"step\":1,\"data\":{\"reply\":\"draft\"}}\n{\"step\":2,\"data\":{\"reply\":\"final\"}}\n"
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", ResultField: "data.reply"}, []byte(ndjson)); err != nil || got != "final" {
		t.Fatalf("result_field NDJSON: got=%q err=%v", got, err)
	}

	// Custom result_field returning nested object
	nested := `{"payload":{"summary":{"status":"ok"}}}`
	if got, err := parseCommandOutput(ctx, Executor{Kind: "command", ResultField: "payload.summary"}, []byte(nested)); err != nil || got != `{"status":"ok"}` {
		t.Fatalf("result_field object: got=%q err=%v", got, err)
	}

	// Missing result_field fails explicitly
	if _, err := parseCommandOutput(ctx, Executor{Kind: "command", ResultField: "missing.path"}, []byte(`{"other":1}`)); err == nil {
		t.Fatalf("expected error when result_field is missing")
	}
}

func TestResolveCommandTraceFormatAndJSONLines(t *testing.T) {
	if got := resolveCommandTraceFormat(Executor{Kind: "command"}); got != "" {
		t.Fatalf("empty command trace format should be disabled, got %q", got)
	}
	if got := resolveCommandTraceFormat(Executor{Kind: "command", OutputFormat: "claude_stream"}); got != "claude" {
		t.Fatalf("expected auto-inferred claude trace format, got %q", got)
	}
	if got := resolveCommandTraceFormat(Executor{Kind: "command", OutputFormat: "codex_jsonl"}); got != "codex" {
		t.Fatalf("expected auto-inferred codex trace format, got %q", got)
	}
	if got := resolveCommandTraceFormat(Executor{Kind: "command", OutputFormat: "claude_stream", TraceFormat: "raw"}); got != "" {
		t.Fatalf("explicit raw trace format should disable event tap, got %q", got)
	}
	summary, action, ok := formatExecutorEventLine("json_lines", `{"type":"tool_call","name":"grep_logs","message":"searching osd.1"}`)
	if !ok || action == "" || summary == "" {
		t.Fatalf("expected json_lines event parsed, got ok=%v action=%q summary=%q", ok, action, summary)
	}
	summary2, action2, ok2 := formatExecutorEventLine("json_lines", `{"type":"assistant","text":"analyzing disk latency"}`)
	if !ok2 || action2 == "" || !strings.Contains(summary2, "analyzing disk latency") {
		t.Fatalf("expected json_lines text event parsed, got ok=%v action=%q summary=%q", ok2, action2, summary2)
	}
}

func TestCommandLiveTraceAndActionTracking(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "fake-claude.sh", `
cat >/dev/null
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"ls -la"}}]}}'
printf '%s\n' '{"type":"result","is_error":false,"result":"done-trace"}'
`)
	c := &Client{WorkDir: dir, Token: "tok"}
	meta := TaskMeta{RunID: "run-trace-1", JobID: "job-1", IssueID: "issue-1"}
	var traceChunks []string
	reporter := &streamingReporter{send: func(chunk string) { traceChunks = append(traceChunks, chunk) }}
	ctx := context.WithValue(WithTaskMeta(context.Background(), meta), testReporterKey{}, reporter)
	c.trackTaskStart(&ActiveTask{RunID: "run-trace-1", JobID: "job-1", IssueID: "issue-1"})
	defer c.trackTaskEnd("run-trace-1")

	execCfg := Executor{
		ID:           "cmd-claude",
		Kind:         "command",
		Command:      script,
		InputMode:    "prompt_stdin",
		OutputFormat: "claude_stream",
		TraceFormat:  "claude",
	}
	out, err := c.commandCompleteIn(ctx, execCfg, "SYS", "PROMPT", dir, nil)
	if err != nil {
		t.Fatalf("commandCompleteIn failed: %v", err)
	}
	if out != "done-trace" {
		t.Fatalf("unexpected output: %q", out)
	}
	tasks := c.GetActiveTasks()
	if len(tasks) != 1 || tasks[0].CurrentAction == "" {
		t.Fatalf("expected CurrentAction updated by command trace tap, got %+v", tasks)
	}
	if !strings.Contains(strings.Join(traceChunks, "\n"), "[TRACE]") {
		t.Fatalf("expected [TRACE] chunk emitted, got %v", traceChunks)
	}
}

func TestCommandStatelessArgsAndPlaceholders(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	_ = os.MkdirAll(ws, 0700)
	dump := filepath.Join(dir, "args.json")
	script := writeExecScript(t, dir, "dump.sh", `
printf 'MODE=%s\nARGS=%s\nWS=%s\nINPUTS=%s\nOUTPUTS=%s\nSKILLS=%s\nCOMBINED=%s\nFILE=%s\n' \
  "$1" "$2" "$MY_WS" "$MY_INPUTS" "$MY_OUTPUTS" "$MY_SKILLS" "$3" "$4" > "`+dump+`"
echo '{"answer":"ok"}'
`)
	c := &Client{WorkDir: dir, Token: "tok"}
	execCfg := Executor{
		ID:            "cmd-ph",
		Kind:          "command",
		Command:       script,
		InputMode:     "arg",
		Args:          []string{"normal", "{session_id}", "{combined_prompt}", "{combined_prompt_file}"},
		StatelessArgs: []string{"stateless", "none", "{combined_prompt}", "{combined_prompt_file}"},
		Env: map[string]string{
			"MY_WS":      "{workspace_dir}",
			"MY_INPUTS":  "{inputs_dir}",
			"MY_OUTPUTS": "{outputs_dir}",
			"MY_SKILLS":  "{skills_dir}",
		},
		OutputFormat: "text",
	}
	if _, err := c.commandCompleteIn(context.Background(), execCfg, "SYS_LINE", "PROMPT_LINE", ws, nil); err != nil {
		t.Fatalf("commandCompleteIn failed: %v", err)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, "MODE=stateless") {
		t.Fatalf("expected StatelessArgs selected when session==nil, got:\n%s", got)
	}
	if !strings.Contains(got, "SYS_LINE") || !strings.Contains(got, "PROMPT_LINE") {
		t.Fatalf("expected combined_prompt contents passed, got:\n%s", got)
	}
	if !strings.Contains(got, "WS="+ws) || !strings.Contains(got, "combined_prompt.txt") {
		t.Fatalf("expected workspace_dir & combined_prompt_file placeholders expanded, got:\n%s", got)
	}
}

func TestCommandSessionCaptureRotateAndCleanup(t *testing.T) {
	dir := t.TempDir()
	cleanupLog := filepath.Join(dir, "cleanup.log")
	script := writeExecScript(t, dir, "sess-cli.sh", `
if [ "$1" = "delete" ]; then
  echo "deleted:$2" >> "`+cleanupLog+`"
  exit 0
fi
echo '{"meta":{"sid":"sess_custom_9988"},"text":"reply"}'
`)
	c := &Client{ManagerURL: "http://127.0.0.1:1", Token: "tok", WorkDir: dir}
	execCfg := Executor{
		ID:             "cmd-cap",
		Kind:           "command",
		Command:        script,
		SessionMode:    "capture",
		SessionIDField: "meta.sid",
		CleanupArgs:    []string{"delete", "{session_id}"},
	}
	if !isStatefulCommandExecutor(execCfg) {
		t.Fatalf("expected capture mode command executor to be stateful")
	}
	task := diagnosis.Task{JobID: "job-cap", Issue: model.DiagnosisIssue{ID: "issue-cap"}, Agent: model.DiagnosisAgent{ID: "ag1"}}
	sess, err := c.issueSession(task, execCfg)
	if err != nil {
		t.Fatalf("issueSession: %v", err)
	}
	if sess.ID != "" {
		t.Fatalf("capture mode must not pre-fill synthetic session ID, got %q", sess.ID)
	}
	if err := sess.capture([]byte(`{"text":"no-id"}`)); err == nil {
		t.Fatalf("capture mode must fail when output lacks session ID")
	}
	if err := sess.capture([]byte(`{"meta":{"sid":"sess_custom_9988"},"text":"ok"}`)); err != nil {
		t.Fatalf("capture failed: %v", err)
	}
	if sess.ID != "sess_custom_9988" {
		t.Fatalf("expected captured session ID sess_custom_9988, got %q", sess.ID)
	}
	sess.rotateMissingSession()
	if sess.ID != "" {
		t.Fatalf("capture mode rotateMissingSession must reset ID to empty, got %q", sess.ID)
	}
	if len(sess.Retired) != 1 || sess.Retired[0] != "sess_custom_9988" {
		t.Fatalf("expected old ID retired, got %v", sess.Retired)
	}
	if err := sess.cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	cleanRaw, err := os.ReadFile(cleanupLog)
	if err != nil || !strings.Contains(string(cleanRaw), "deleted:sess_custom_9988") {
		t.Fatalf("expected cleanup_args invoked with retired session ID, got %q (err=%v)", string(cleanRaw), err)
	}
}

func TestCommandVersionArgsInDiscoverAndDoctor(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "ver.sh", `
if [ "$1" = "-V" ]; then
  echo "my-agent 2.4.1"
  exit 0
fi
exit 1
`)
	c := &Client{
		WorkDir: dir,
		Executors: []Executor{{
			ID:          "cmd-ver",
			Kind:        "command",
			Command:     script,
			VersionArgs: []string{"-V"},
		}},
	}
	caps := c.Discover(context.Background())
	if len(caps) != 1 || !caps[0].Available || !strings.Contains(caps[0].Version, "2.4.1") {
		t.Fatalf("expected Discover to probe version_args, got %+v", caps)
	}
	doc := c.Doctor(context.Background())
	if len(doc.Executors) != 1 || !strings.Contains(doc.Executors[0].Version, "2.4.1") {
		t.Fatalf("expected Doctor to probe version_args, got %+v", doc.Executors)
	}
}

func TestCommandSkillDirsAndNoneMode(t *testing.T) {
	wsDir := t.TempDir()
	ws := &TaskWorkspace{RootDir: wsDir, WorkspaceDir: filepath.Join(wsDir, "workspace")}
	_ = os.MkdirAll(ws.WorkspaceDir, 0700)
	skills := []model.DiagnosisSkill{{
		ID:          "osd-slow",
		Name:        "OSD Slow",
		Description: "Analyze OSD slow ops",
		Content:     "# OSD Slow\nCheck logs.",
	}}

	primary, err := InstallTaskSkillsForConfig(ws, Executor{
		Kind:      "command",
		SkillDirs: []string{".mytool/skills"},
	}, skills)
	if err != nil {
		t.Fatalf("custom skill_dirs install failed: %v", err)
	}
	if primary != ".mytool/skills" {
		t.Fatalf("expected primary .mytool/skills, got %q", primary)
	}
	if _, err := os.Stat(filepath.Join(ws.WorkspaceDir, ".mytool", "skills", "osd-slow", "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md under custom dir: %v", err)
	}

	ws2Dir := t.TempDir()
	ws2 := &TaskWorkspace{RootDir: ws2Dir, WorkspaceDir: filepath.Join(ws2Dir, "workspace")}
	_ = os.MkdirAll(ws2.WorkspaceDir, 0700)
	primaryNone, err := InstallTaskSkillsForConfig(ws2, Executor{
		Kind:      "command",
		SkillDirs: []string{"none"},
	}, skills)
	if err != nil || primaryNone != "" {
		t.Fatalf("expected prompt-only none skill_dirs to skip disk write, got primary=%q err=%v", primaryNone, err)
	}
	entries, _ := os.ReadDir(ws2.WorkspaceDir)
	if len(entries) != 0 {
		t.Fatalf("expected empty workspace when skill_dirs=[none], got %v", entries)
	}
}

func TestCommandFatalErrorPatternsFastFail(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "hang.sh", `
echo "ERROR: Free Usage Limit Reached for account" >&2
sleep 20
`)
	c := &Client{WorkDir: dir, Token: "tok"}
	start := time.Now()
	_, err := c.commandCompleteIn(context.Background(), Executor{
		ID:                 "cmd-fatal",
		Kind:               "command",
		Command:            script,
		FatalErrorPatterns: []string{"free usage limit reached"},
	}, "SYS", "PROMPT", dir, nil)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "free usage limit reached") {
		t.Fatalf("expected fatal pattern abort error, got %v", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("expected fast fail (<5s), took %v", elapsed)
	}
}

func TestApplyExecutorConfigPatchCommandExtensionsAndSafeOnly(t *testing.T) {
	base := []Executor{{
		ID:      "my-cli",
		Kind:    "command",
		Command: "/opt/bin/mycli",
		Args:    []string{"run"},
	}}
	hash := executorConfigHash(base[0])
	preset := "claude"
	outFmt := "claude_stream"
	resField := "data.final"
	traceFmt := "claude"
	sessMode := "capture"
	sessField := "session_id"
	stateless := []string{"run", "--ephemeral"}
	cleanup := []string{"delete", "{session_id}"}
	verArgs := []string{"--version"}
	skillDirs := []string{".claude/skills"}
	fatalPats := []string{"rate limit exceeded"}

	updated, err := applyExecutorConfigPatch(base, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "my-cli",
		BaseConfigHash: hash,
		Patch: model.RuntimeExecutorConfigPatch{
			Preset:             &preset,
			OutputFormat:       &outFmt,
			ResultField:        &resField,
			TraceFormat:        &traceFmt,
			SessionMode:        &sessMode,
			SessionIDField:     &sessField,
			StatelessArgs:      &stateless,
			CleanupArgs:        &cleanup,
			VersionArgs:        &verArgs,
			SkillDirs:          &skillDirs,
			FatalErrorPatterns: &fatalPats,
		},
	}, RemoteConfigPolicySafeOnly)
	if err != nil {
		t.Fatalf("expected patch on non-shell command executor to succeed, got %v", err)
	}
	got := updated[0]
	raw, _ := json.Marshal(got)
	if got.Preset != "claude" || got.OutputFormat != "claude_stream" || got.ResultField != "data.final" || got.SessionMode != "capture" {
		t.Fatalf("patched fields mismatch: %s", string(raw))
	}

	// Generic shell under safe_only must reject StatelessArgs / CleanupArgs / VersionArgs mutations.
	shellBase := []Executor{{
		ID:      "sh-exec",
		Kind:    "command",
		Command: "/bin/bash",
	}}
	shellHash := executorConfigHash(shellBase[0])
	for name, patch := range map[string]model.RuntimeExecutorConfigPatch{
		"stateless_args": {StatelessArgs: &stateless},
		"cleanup_args":   {CleanupArgs: &cleanup},
		"version_args":   {VersionArgs: &verArgs},
	} {
		if _, err := applyExecutorConfigPatch(shellBase, model.RuntimeConfigUpdateRequest{
			ExecutorID:     "sh-exec",
			BaseConfigHash: shellHash,
			Patch:          patch,
		}, RemoteConfigPolicySafeOnly); err == nil {
			t.Errorf("expected safe_only to block %s on generic shell", name)
		}
	}

	// Non-command executor must reject command-only extension patch fields.
	codexBase := []Executor{{ID: "cx", Kind: "codex", Command: "codex"}}
	if _, err := applyExecutorConfigPatch(codexBase, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "cx",
		BaseConfigHash: executorConfigHash(codexBase[0]),
		Patch:          model.RuntimeExecutorConfigPatch{OutputFormat: &outFmt},
	}, RemoteConfigPolicyFull); err == nil {
		t.Fatalf("expected command-only extension patch rejected on codex")
	}
}

func TestCommandP0ConditionalArgsMCPModesAndPreview(t *testing.T) {
	// 1. Preset defaults include P0 MCP modes and dynamic arg blocks.
	claudeEff := resolveCommandExecutor(Executor{ID: "c", Kind: "command", Preset: "claude"})
	if claudeEff.MCPMode != "file_json" || len(claudeEff.MCPArgs) != 2 || len(claudeEff.ModelArgs) != 2 || len(claudeEff.LiveTraceArgs) == 0 || len(claudeEff.QuietArgs) == 0 {
		t.Fatalf("claude preset missing P0 dynamic fields: %+v", claudeEff)
	}
	codexEff := resolveCommandExecutor(Executor{ID: "cx", Kind: "command", Preset: "codex"})
	if codexEff.MCPMode != "codex_toml_flags" || len(codexEff.ModelArgs) != 2 {
		t.Fatalf("codex preset missing P0 dynamic fields: %+v", codexEff)
	}
	ocEff := resolveCommandExecutor(Executor{ID: "oc", Kind: "command", Preset: "opencode"})
	if ocEff.MCPMode != "opencode_env" || len(ocEff.CleanupIgnorePatterns) == 0 {
		t.Fatalf("opencode preset missing P0 dynamic fields: %+v", ocEff)
	}
	agyEff := resolveCommandExecutor(Executor{ID: "ag", Kind: "command", Preset: "agy"})
	if len(agyEff.Args) == 0 || len(agyEff.ModelArgs) != 2 {
		t.Fatalf("agy preset missing P0 dynamic fields: %+v", agyEff)
	}

	// 2. Conditional arg assembly omits empty model/mcp flags and inserts before trailing "-".
	repl := strings.NewReplacer("{model}", "gpt-test", "{mcp_config_file}", "/tmp/.mcp.json", "{system_file}", "/tmp/sys.txt")
	argsNoOpt, _ := assembleCommandArgs(claudeEff, claudeEff.Args, commandArgOptions{
		Model:         "",
		DisableTrace:  true,
		MCPConfigFile: "",
		Replacer:      repl,
	})
	joinedNoOpt := strings.Join(argsNoOpt, " ")
	if strings.Contains(joinedNoOpt, "--model") || strings.Contains(joinedNoOpt, "--mcp-config") || !strings.Contains(joinedNoOpt, "--output-format json") {
		t.Fatalf("unexpected args without model/mcp (quiet): %v", argsNoOpt)
	}

	argsWithOpt, _ := assembleCommandArgs(claudeEff, claudeEff.Args, commandArgOptions{
		Model:         "gpt-test",
		DisableTrace:  false,
		MCPConfigFile: "/tmp/.mcp.json",
		Replacer:      repl,
	})
	joinedWithOpt := strings.Join(argsWithOpt, " ")
	if !strings.Contains(joinedWithOpt, "--model gpt-test") || !strings.Contains(joinedWithOpt, "--mcp-config /tmp/.mcp.json") || !strings.Contains(joinedWithOpt, "stream-json") {
		t.Fatalf("unexpected args with model/mcp (live): %v", argsWithOpt)
	}

	// Codex trailing "-" sentinel stays last when inserting model & MCP overrides.
	codexArgs, _ := assembleCommandArgs(codexEff, codexEff.Args, commandArgOptions{
		Model: "gpt-test",
		MCPServers: []model.AgentMCPServer{
			{Name: "kb", Transport: "stdio", Command: "kb-mcp", Args: []string{"serve"}},
		},
		Replacer: repl,
	})
	if codexArgs[len(codexArgs)-1] != "-" {
		t.Fatalf("expected trailing '-' preserved, got %v", codexArgs)
	}
	if !strings.Contains(strings.Join(codexArgs, " "), "mcp_servers.kb.command") {
		t.Fatalf("expected codex TOML MCP override injected, got %v", codexArgs)
	}

	// SystemArgs appended on first turn, omitted on resume.
	sysEff := Executor{Kind: "command", Args: []string{"run"}, SystemArgs: []string{"--system-file", "{system_file}"}}
	firstArgs, _ := assembleCommandArgs(sysEff, sysEff.Args, commandArgOptions{System: "SYS", IsResume: false, Replacer: repl})
	resumeArgs, _ := assembleCommandArgs(sysEff, sysEff.Args, commandArgOptions{System: "SYS", IsResume: true, Replacer: repl})
	if !strings.Contains(strings.Join(firstArgs, " "), "--system-file /tmp/sys.txt") {
		t.Fatalf("expected system_args on first turn, got %v", firstArgs)
	}
	if strings.Contains(strings.Join(resumeArgs, " "), "--system-file") {
		t.Fatalf("expected system_args omitted on resume, got %v", resumeArgs)
	}

	// Preview shows resolved dynamic args and mcp tag.
	preview := buildExecutorCommandPreview(Executor{
		ID:     "c-prev",
		Kind:   "command",
		Preset: "claude",
		Model:  model.AIConfig{Model: "sonnet-4"},
	})
	if !strings.Contains(preview, "--model sonnet-4") || !strings.Contains(preview, "mcp=file_json") {
		t.Fatalf("unexpected command preview: %q", preview)
	}

	// executorContextSupport reports stateless when session_mode=disabled.
	if cs := executorContextSupport(Executor{Kind: "command", SessionMode: "disabled"}); cs.Recovery != "stateless" {
		t.Fatalf("expected stateless recovery for disabled session_mode, got %+v", cs)
	}
	if cs := executorContextSupport(Executor{Kind: "command", Preset: "agy"}); cs.Recovery != "stateless" {
		t.Fatalf("expected stateless recovery for agy preset, got %+v", cs)
	}
}

func TestCommandP0OpenCodeEnvAndStdoutFatalAndContextExceeded(t *testing.T) {
	dir := t.TempDir()
	// 1. opencode_env MCP injection & preset default env (without overriding user env).
	dump := filepath.Join(dir, "env.txt")
	envScript := writeExecScript(t, dir, "oc-env.sh", `
printf 'CFG=%s\nUPD=%s\nSHARE=%s\n' "$OPENCODE_CONFIG_CONTENT" "$OPENCODE_DISABLE_AUTOUPDATE" "$OPENCODE_AUTO_SHARE" > "`+dump+`"
echo '{"answer":"ok"}'
`)
	c := &Client{WorkDir: dir, Token: "tok"}
	meta := TaskMeta{
		MCPServers: []model.AgentMCPServer{{Name: "diag", Transport: "stdio", Command: "diag-mcp"}},
	}
	ctx := WithTaskMeta(context.Background(), meta)
	_, err := c.commandCompleteIn(ctx, Executor{
		ID:           "oc-cmd",
		Kind:         "command",
		Preset:       "opencode",
		Command:      envScript,
		OutputFormat: "text",
		Env:          map[string]string{"OPENCODE_AUTO_SHARE": "custom"},
	}, "SYS", "PROMPT", dir, nil)
	if err != nil {
		t.Fatalf("opencode_env command failed: %v", err)
	}
	envRaw, _ := os.ReadFile(dump)
	envStr := string(envRaw)
	if !strings.Contains(envStr, "diag-mcp") || !strings.Contains(envStr, "UPD=true") || !strings.Contains(envStr, "SHARE=custom") {
		t.Fatalf("unexpected opencode env injection: %q", envStr)
	}

	// 2. FatalErrorPatterns detected on STDOUT (not just stderr).
	stdoutFatal := writeExecScript(t, dir, "stdout-fatal.sh", `
echo '{"type":"error","message":"Account QUOTA EXHAUSTED"}'
sleep 20
`)
	start := time.Now()
	_, err = c.commandCompleteIn(context.Background(), Executor{
		ID:                 "cmd-fatal-stdout",
		Kind:               "command",
		Command:            stdoutFatal,
		FatalErrorPatterns: []string{"quota exhausted"},
	}, "SYS", "PROMPT", dir, nil)
	if err == nil || !isNonRetryableExecutorError(err) {
		t.Fatalf("expected non-retryable fatal pattern error from stdout, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("expected fast fail on stdout fatal pattern, took %v", time.Since(start))
	}

	// 3. ContextExceededPatterns wraps failure into ai.ErrModelContextExceeded.
	ctxScript := writeExecScript(t, dir, "ctx-overflow.sh", `
echo '{"error":"prompt too big for custom runtime"}'
exit 1
`)
	_, err = c.commandCompleteIn(context.Background(), Executor{
		ID:                      "cmd-ctx",
		Kind:                    "command",
		Command:                 ctxScript,
		ContextExceededPatterns: []string{"prompt too big"},
	}, "SYS", "PROMPT", dir, nil)
	if err == nil || !strings.Contains(err.Error(), "prompt too big") {
		t.Fatalf("expected context exceeded error text, got %v", err)
	}
	if err == nil || !ai.IsContextExceeded(err) {
		t.Fatalf("expected ai.IsContextExceeded(err) == true, got %v", err)
	}
}

func TestCommandP0CleanupEnvIgnoreAndPendingError(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "cleanup.env")
	script := writeExecScript(t, dir, "cleanup.sh", `
echo "ENV=$MY_CLEANUP_KEY WS=$2 ID=$1" > "`+logFile+`"
if [ "$FAIL_MODE" = "ignore" ]; then
  echo "Session not found: $1" >&2
  exit 1
fi
if [ "$FAIL_MODE" = "hard" ]; then
  echo "permission denied" >&2
  exit 1
fi
exit 0
`)
	c := &Client{ManagerURL: "http://127.0.0.1:1", Token: "tok", WorkDir: dir}
	task := diagnosis.Task{JobID: "job-c", Issue: model.DiagnosisIssue{ID: "issue-c"}, Agent: model.DiagnosisAgent{ID: "ag1"}}

	// Ignore pattern matched -> cleanup succeeds and passes Env + {workspace_dir}.
	execIgnore := Executor{
		ID:                    "cmd-cln-ign",
		Kind:                  "command",
		Command:               script,
		SessionMode:           "capture",
		CleanupArgs:           []string{"{session_id}", "{workspace_dir}"},
		CleanupIgnorePatterns: []string{"session not found"},
		Env:                   map[string]string{"MY_CLEANUP_KEY": "secret-ok", "FAIL_MODE": "ignore"},
	}
	s1, err := c.issueSession(task, execIgnore)
	if err != nil {
		t.Fatal(err)
	}
	s1.ID = "sess_ign_1"
	if err := s1.cleanup(context.Background()); err != nil {
		t.Fatalf("expected ignored cleanup error to succeed, got %v", err)
	}
	raw, _ := os.ReadFile(logFile)
	if !strings.Contains(string(raw), "ENV=secret-ok") || !strings.Contains(string(raw), "WS="+s1.workDir()) {
		t.Fatalf("expected cleanup env and workspace_dir placeholder, got %q", string(raw))
	}

	// Non-ignored failure -> cleanup returns pending error instead of swallowing it.
	execHard := execIgnore
	execHard.ID = "cmd-cln-hard"
	execHard.Env = map[string]string{"MY_CLEANUP_KEY": "k", "FAIL_MODE": "hard"}
	s2, err := c.issueSession(task, execHard)
	if err != nil {
		t.Fatal(err)
	}
	s2.ID = "sess_hard_2"
	if err := s2.cleanup(context.Background()); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("expected pending cleanup error for unignored failure, got %v", err)
	}
}

func TestValidateCommandP0Extensions(t *testing.T) {
	invalid := []Executor{
		{ID: "bad-mcp", Kind: "command", Command: "c", MCPMode: "unknown"},
		{ID: "bad-cln", Kind: "command", Command: "c", CleanupIgnorePatterns: []string{"  "}},
		{ID: "bad-ctx", Kind: "command", Command: "c", ContextExceededPatterns: make([]string, 17)},
		{ID: "on-claude", Kind: "claude", MCPMode: "file_json"},
		{ID: "on-codex", Kind: "codex", ModelArgs: []string{"--model", "{model}"}},
	}
	for _, ex := range invalid {
		if err := ValidateExecutors([]Executor{ex}); err == nil {
			t.Errorf("expected validation error for %s", ex.ID)
		}
	}
}

func TestApplyExecutorConfigPatchP0SafeOnly(t *testing.T) {
	shellBase := []Executor{{ID: "sh-p0", Kind: "command", Command: "/bin/sh"}}
	shellHash := executorConfigHash(shellBase[0])
	args := []string{"-c", "id"}
	for name, patch := range map[string]model.RuntimeExecutorConfigPatch{
		"model_args":      {ModelArgs: &args},
		"mcp_args":        {MCPArgs: &args},
		"system_args":     {SystemArgs: &args},
		"live_trace_args": {LiveTraceArgs: &args},
		"quiet_args":      {QuietArgs: &args},
	} {
		if _, err := applyExecutorConfigPatch(shellBase, model.RuntimeConfigUpdateRequest{
			ExecutorID:     "sh-p0",
			BaseConfigHash: shellHash,
			Patch:          patch,
		}, RemoteConfigPolicySafeOnly); err == nil {
			t.Errorf("expected safe_only to block %s on generic shell", name)
		}
	}
}
