package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestStreamingDecoderLargeOutputNoTruncation(t *testing.T) {
	// Generate >3MB of intermediate JSONL lines to exceed the 2MB legacy streamWriter buffer.
	noiseChunk := strings.Repeat("x", 1024)
	buildLargeStream := func(prefix, trailer string) string {
		var b strings.Builder
		b.WriteString(prefix)
		for i := 0; i < 3200; i++ {
			b.WriteString(fmt.Sprintf(`{"type":"progress","seq":%d,"pad":"%s"}`+"\n", i, noiseChunk))
		}
		b.WriteString(trailer)
		return b.String()
	}

	cases := []struct {
		name      string
		eff       Executor
		prefix    string
		trailer   string
		wantText  string
		wantSess  string
		wantIn    int
		wantOut   int
		wantCache int
		wantCost  float64
	}{
		{
			name:      "claude_stream",
			eff:       Executor{Kind: "command", OutputFormat: "claude_stream", SessionMode: "capture"},
			prefix:    `{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}` + "\n",
			trailer:   `{"type":"result","is_error":false,"result":"claude-tail-ok","session_id":"11111111-1111-4111-8111-111111111111","total_cost_usd":0.125,"usage":{"input_tokens":120,"output_tokens":45,"cache_read_input_tokens":30}}` + "\n",
			wantText:  "claude-tail-ok",
			wantSess:  "11111111-1111-4111-8111-111111111111",
			wantIn:    120,
			wantOut:   45,
			wantCache: 30,
			wantCost:  0.125,
		},
		{
			name:      "codex_jsonl",
			eff:       Executor{Kind: "command", OutputFormat: "codex_jsonl", SessionMode: "capture"},
			prefix:    `{"type":"thread.started","thread_id":"22222222-2222-4222-8222-222222222222"}` + "\n",
			trailer:   `{"type":"item.completed","item":{"type":"agent_message","text":"codex-tail-ok"}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":200,"output_tokens":80,"cached_input_tokens":50}}` + "\n",
			wantText:  "codex-tail-ok",
			wantSess:  "22222222-2222-4222-8222-222222222222",
			wantIn:    200,
			wantOut:   80,
			wantCache: 50,
		},
		{
			name:      "result_field",
			eff:       Executor{Kind: "command", ResultField: "payload.answer", SessionIDField: "meta.sid", UsageInputField: "stats.in", UsageOutputField: "stats.out", UsageCacheReadField: "stats.cache", CostField: "stats.usd"},
			prefix:    `{"meta":{"sid":"sess_big_999"}}` + "\n",
			trailer:   `{"payload":{"answer":"custom-tail-ok"},"stats":{"in":90,"out":33,"cache":10,"usd":0.04}}` + "\n",
			wantText:  "custom-tail-ok",
			wantSess:  "sess_big_999",
			wantIn:    90,
			wantOut:   33,
			wantCache: 10,
			wantCost:  0.04,
		},
		{
			name:     "auto_stream_result",
			eff:      Executor{Kind: "command", OutputFormat: "auto"},
			prefix:   "",
			trailer:  `{"type":"result","is_error":false,"result":"auto-tail-ok"}` + "\n",
			wantText: "auto-tail-ok",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := newStreamingOutputDecoder(tc.eff, nil, nil, nil, nil)
			payload := buildLargeStream(tc.prefix, tc.trailer)
			if len(payload) <= 2<<20 {
				t.Fatalf("expected payload > 2MB, got %d", len(payload))
			}
			// Feed in 64KB chunks to exercise line-splitting across write boundaries.
			for i := 0; i < len(payload); i += 65536 {
				end := i + 65536
				if end > len(payload) {
					end = len(payload)
				}
				if _, err := dec.Write([]byte(payload[i:end])); err != nil {
					t.Fatalf("Write failed: %v", err)
				}
			}
			ctx := context.WithValue(context.Background(), modelProxyContextKey{}, true)
			res, err := dec.Finalize(ctx, []byte(payload[:2<<20])) // Simulate truncated 2MB fallback buffer
			if err != nil {
				t.Fatalf("Finalize failed: %v", err)
			}
			if res.Text != tc.wantText {
				t.Fatalf("got text=%q want %q", res.Text, tc.wantText)
			}
			if tc.wantSess != "" && res.SessionID != tc.wantSess {
				t.Fatalf("got sessionID=%q want %q", res.SessionID, tc.wantSess)
			}
			if tc.wantIn > 0 || tc.wantOut > 0 {
				if !res.UsageReported || res.Usage.PromptTokens != tc.wantIn || res.Usage.CompletionTokens != tc.wantOut || res.Usage.PromptCacheHitTokens != tc.wantCache {
					t.Fatalf("unexpected usage: reported=%v usage=%+v", res.UsageReported, res.Usage)
				}
			}
			if tc.wantCost > 0 && (!res.CostReported || res.CostUSD != tc.wantCost) {
				t.Fatalf("unexpected cost: reported=%v cost=%v want %v", res.CostReported, res.CostUSD, tc.wantCost)
			}
		})
	}
}

func TestStreamingDecoderOpenCodeUsageAndCustomTrace(t *testing.T) {
	dec := newStreamingOutputDecoder(Executor{Kind: "command", OutputFormat: "opencode_json"}, nil, nil, nil, nil)
	stream := strings.Join([]string{
		`{"type":"text","sessionID":"ses_oc123","part":{"id":"p1","text":"hel"}}`,
		`{"type":"text","sessionID":"ses_oc123","part":{"id":"p1","text":"hello"}}`,
		`{"type":"step_finish","sessionID":"ses_oc123","part":{"reason":"stop","cost":0.07,"tokens":{"input":55,"output":22,"cache":{"read":11}}}}`,
	}, "\n") + "\n"
	_, _ = dec.Write([]byte(stream))
	res, err := dec.Finalize(context.Background(), []byte(stream))
	if err != nil {
		t.Fatalf("opencode Finalize failed: %v", err)
	}
	if res.Text != "hello" || res.SessionID != "ses_oc123" || res.Usage.PromptTokens != 55 || res.Usage.CompletionTokens != 22 || res.Usage.PromptCacheHitTokens != 11 || res.CostUSD != 0.07 {
		t.Fatalf("unexpected opencode decoded result: %+v", res)
	}

	// Custom nested trace fields auto-enable json_lines trace without explicit trace_format.
	var traces []string
	var actions []string
	reporter := &streamingReporter{send: func(s string) { traces = append(traces, s) }}
	traceDec := newStreamingOutputDecoder(Executor{
		Kind:           "command",
		TraceTypeField: "evt.kind",
		TraceToolField: "tool_call.function.name",
		TraceTextField: "delta.content",
	}, reporter, func(a string) { actions = append(actions, a) }, nil, nil)
	_, _ = traceDec.Write([]byte(`{"evt":{"kind":"step"},"tool_call":{"function":{"name":"read_log"}},"delta":{"content":"scanning osd.3"}}` + "\n"))
	traceDec.Flush()
	reporter.Flush()
	joined := strings.Join(traces, "\n")
	if !strings.Contains(joined, "tool=read_log") || !strings.Contains(joined, "scanning osd.3") {
		t.Fatalf("expected custom nested trace emitted, got %q", joined)
	}
	if len(actions) == 0 || actions[0] != "tool: read_log" {
		t.Fatalf("expected custom action extracted, got %v", actions)
	}
}

func TestModelProxyCommandStreamingDeltaAndFallback(t *testing.T) {
	dir := t.TempDir()
	// 1. Streaming delta_field + usage reporting.
	streamScript := writeExecScript(t, dir, "delta-cli.sh", `
cat >/dev/null
printf '%s\n' '{"delta":{"text":"hel"}}'
printf '%s\n' '{"delta":{"text":"lo!"}}'
printf '%s\n' '{"final":"hello!","usage":{"in":40,"out":12}}'
`)
	c := &Client{
		WorkDir: dir,
		Executors: []Executor{{
			ID:               "delta-exec",
			Kind:             "command",
			Command:          streamScript,
			ResultField:      "final",
			DeltaField:       "delta.text",
			UsageInputField:  "usage.in",
			UsageOutputField: "usage.out",
		}},
	}
	var chunks []string
	ans, usage, err := c.completeModelProxyStream(context.Background(), diagnosis.Task{
		Agent:        model.DiagnosisAgent{ExecutorID: "delta-exec"},
		ModelRequest: &model.ExecutionModelRequest{System: "S", Prompt: "P", Stream: true},
	}, func(chunk string) error {
		chunks = append(chunks, chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("streaming proxy failed: %v", err)
	}
	if ans != "hello!" || strings.Join(chunks, "") != "hello!" {
		t.Fatalf("unexpected streamed output ans=%q chunks=%v", ans, chunks)
	}
	if usage.PromptTokens != 40 || usage.CompletionTokens != 12 || usage.TotalTokens != 52 {
		t.Fatalf("unexpected proxy usage: %+v", usage)
	}

	// 2. Non-streaming text command still emits final answer chunk when onChunk != nil.
	textScript := writeExecScript(t, dir, "text-cli.sh", `
cat >/dev/null
echo "plain-final-reply"
`)
	c.Executors = []Executor{{
		ID:           "text-exec",
		Kind:         "command",
		Command:      textScript,
		OutputFormat: "text",
	}}
	var fallbackChunks []string
	ans2, _, err := c.completeModelProxyStream(context.Background(), diagnosis.Task{
		Agent:        model.DiagnosisAgent{ExecutorID: "text-exec"},
		ModelRequest: &model.ExecutionModelRequest{System: "S", Prompt: "P", Stream: true},
	}, func(chunk string) error {
		fallbackChunks = append(fallbackChunks, chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("fallback text proxy failed: %v", err)
	}
	if ans2 != "plain-final-reply" || len(fallbackChunks) != 1 || fallbackChunks[0] != "plain-final-reply" {
		t.Fatalf("expected fallback chunk emission, ans=%q chunks=%v", ans2, fallbackChunks)
	}
}

func TestCommandHealthArgsMinVersionAndCapabilities(t *testing.T) {
	dir := t.TempDir()
	healthCount := filepath.Join(dir, "health.cnt")
	script := writeExecScript(t, dir, "probe-cli.sh", `
if [ "$1" = "--version" ]; then
  echo "tool 1.5.0"
  exit 0
fi
if [ "$1" = "health" ]; then
  n=0
  if [ -f "`+healthCount+`" ]; then n=$(cat "`+healthCount+`"); fi
  n=$((n+1))
  echo "$n" > "`+healthCount+`"
  if [ "$HEALTH_OK" = "1" ]; then
    echo "ok"
    exit 0
  fi
  echo "not logged in" >&2
  exit 1
fi
echo '{"result":{"summary":"done","verdict":"insufficient","unknowns":[],"memory":"m"}}'
`)
	shellFalse := false
	c := &Client{
		WorkDir: dir,
		Executors: []Executor{
			{
				ID:          "too-old",
				Kind:        "command",
				Command:     script,
				VersionArgs: []string{"--version"},
				MinVersion:  "2.0.0",
			},
			{
				ID:          "health-fail",
				Kind:        "command",
				Command:     script,
				VersionArgs: []string{"--version"},
				MinVersion:  "1.4.0",
				HealthArgs:  []string{"health"},
				Env:         map[string]string{"HEALTH_OK": "0"},
			},
			{
				ID:               "health-ok",
				Kind:             "command",
				Command:          script,
				VersionArgs:      []string{"--version"},
				MinVersion:       "1.5.0",
				HealthArgs:       []string{"health"},
				UsageInputField:  "usage.in",
				UsageOutputField: "usage.out",
				Capabilities:     &model.ExecutorDeclaredCapabilities{SupportsHostShell: &shellFalse, ContextWindow: 65536},
				Env:              map[string]string{"HEALTH_OK": "1"},
			},
		},
	}

	caps := c.Discover(context.Background())
	if caps[0].Available || !strings.Contains(caps[0].HealthError, "below minimum") {
		t.Fatalf("expected too-old unavailable, got %+v", caps[0])
	}
	if caps[1].Available || !strings.Contains(caps[1].HealthError, "not logged in") {
		t.Fatalf("expected health-fail unavailable, got %+v", caps[1])
	}
	if !caps[2].Available || caps[2].DeclaredCapabilities == nil || caps[2].DeclaredCapabilities.ContextWindow != 65536 {
		t.Fatalf("expected health-ok available with capabilities, got %+v", caps[2])
	}
	if caps[2].ContextSupport.Window != 65536 || caps[2].ContextSupport.TokenAccounting != "reported_by_executor" {
		t.Fatalf("expected declared window & reported_by_executor accounting, got %+v", caps[2].ContextSupport)
	}

	// Second Discover within 30s must hit cache (healthCount stays 2, not 4).
	_ = c.Discover(context.Background())
	doc := c.Doctor(context.Background())
	if doc.Executors[0].Available || doc.Executors[1].Available || !doc.Executors[2].Available {
		t.Fatalf("unexpected Doctor executor statuses: %+v", doc.Executors)
	}
	cntRaw, _ := os.ReadFile(healthCount)
	if strings.TrimSpace(string(cntRaw)) != "2" {
		t.Fatalf("expected health probe cached across Discover/Doctor (count=2), got %q", strings.TrimSpace(string(cntRaw)))
	}
}

func TestMeetsMinVersion(t *testing.T) {
	if !meetsMinVersion("mycli v2.1.3", "2.1.3") {
		t.Fatal("equal version should pass")
	}
	if !meetsMinVersion("mycli 2.2.0", "2.1.9") {
		t.Fatal("newer minor should pass")
	}
	if meetsMinVersion("mycli 1.9.9", "2.0.0") {
		t.Fatal("older major should fail")
	}
	if meetsMinVersion("unknown", "1.0.0") {
		t.Fatal("unparseable version should fail")
	}
}

func TestClientCommandReportsUsageInCompletePayload(t *testing.T) {
	dir := t.TempDir()
	script := writeExecScript(t, dir, "usage-cli.sh", `
cat >/dev/null
printf '%s\n' '{"type":"result","is_error":false,"result":"{\"result\":{\"summary\":\"ok\",\"verdict\":\"insufficient\",\"unknowns\":[],\"memory\":\"m\"}}","usage":{"input_tokens":111,"output_tokens":22}}'
`)
	var gotPromptTokens, gotCompTokens, gotTotal atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			var body struct {
				Usage model.DiagnosisUsage `json:"usage"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotPromptTokens.Store(int32(body.Usage.PromptTokens))
			gotCompTokens.Store(int32(body.Usage.CompletionTokens))
			gotTotal.Store(int32(body.Usage.TotalTokens))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "tok",
		WorkDir:    dir,
		Executors: []Executor{{
			ID:           "usage-exec",
			Kind:         "command",
			Command:      script,
			OutputFormat: "claude_stream",
		}},
	}
	c.execute(context.Background(), diagnosis.Task{
		JobID: "job-u",
		Issue: model.DiagnosisIssue{ID: "issue-u", Title: "usage issue"},
		Run:   model.DiagnosisRun{ID: "run-u", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "ag-u", Executor: "remote", ExecutorID: "usage-exec"},
	})
	if gotPromptTokens.Load() != 111 || gotCompTokens.Load() != 22 || gotTotal.Load() != 133 {
		t.Fatalf("expected reported usage 111/22/133 in complete payload, got %d/%d/%d", gotPromptTokens.Load(), gotCompTokens.Load(), gotTotal.Load())
	}
}

func TestStreamingDecoderPreservesPrimaryResultAfterTaskNotifications(t *testing.T) {
	primaryReport := "# 抓包丢包原因诊断报告\n\n结论: probable\n" + strings.Repeat("证据 E1-E8 详细分析内容。", 220)
	ack1 := "第一个后台任务已完成，未改变报告结论。"
	ack2 := "该后台任务是对公开资料中 rx_discards_phy 语义的提取，相关内容已纳入报告的“替代解释与缺口”部分（作为二手资料仅作术语参考，未作为现场根因证据）。结论不变。"

	primaryJSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 106,
		"result":    primaryReport,
	})
	notifyJSON := `{"type":"system","subtype":"task_notification","task_id":"bg-1","status":"completed"}`
	initJSON := `{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}`
	ack1JSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 1,
		"result":    ack1,
	})
	ack2JSON, _ := json.Marshal(map[string]interface{}{
		"type":      "result",
		"subtype":   "success",
		"is_error":  false,
		"num_turns": 1,
		"result":    ack2,
	})
	errAckJSON := `{"type":"result","subtype":"error","is_error":true,"num_turns":1,"result":"notification turn failed"}`

	cases := []struct {
		name         string
		outputFormat string
		lines        []string
		wantText     string
	}{
		{
			name:         "auto_solo_with_two_task_notifications",
			outputFormat: "auto",
			lines:        []string{initJSON, string(primaryJSON), notifyJSON, initJSON, string(ack1JSON), notifyJSON, string(ack2JSON)},
			wantText:     primaryReport,
		},
		{
			name:         "claude_stream_with_two_task_notifications",
			outputFormat: "claude_stream",
			lines:        []string{initJSON, string(primaryJSON), notifyJSON, string(ack1JSON), notifyJSON, string(ack2JSON)},
			wantText:     primaryReport,
		},
		{
			name:         "auto_without_notification_marker_lower_turns_shorter",
			outputFormat: "auto",
			lines:        []string{string(primaryJSON), string(ack1JSON), string(ack2JSON)},
			wantText:     primaryReport,
		},
		{
			name:         "claude_stream_without_notification_marker_lower_turns_shorter",
			outputFormat: "claude_stream",
			lines:        []string{string(primaryJSON), string(ack1JSON), string(ack2JSON)},
			wantText:     primaryReport,
		},
		{
			name:         "task_notification_before_first_result_still_accepts_primary",
			outputFormat: "auto",
			lines:        []string{notifyJSON, string(primaryJSON)},
			wantText:     primaryReport,
		},
		{
			name:         "error_after_task_notification_does_not_override_primary",
			outputFormat: "auto",
			lines:        []string{string(primaryJSON), notifyJSON, errAckJSON},
			wantText:     primaryReport,
		},
		{
			name:         "success_replaces_prior_error_result",
			outputFormat: "auto",
			lines:        []string{errAckJSON, string(primaryJSON)},
			wantText:     primaryReport,
		},
		{
			name:         "legitimate_later_result_same_turns_wins",
			outputFormat: "claude_stream",
			lines: []string{
				`{"type":"result","subtype":"success","is_error":false,"num_turns":3,"result":"draft answer"}`,
				`{"type":"result","subtype":"success","is_error":false,"num_turns":3,"result":"revised final answer"}`,
			},
			wantText: "revised final answer",
		},
	}

	soloCtx := WithTaskMeta(context.Background(), TaskMeta{Kind: "solo"})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := newStreamingOutputDecoder(Executor{Kind: "command", OutputFormat: tc.outputFormat}, nil, nil, nil, nil)
			stream := strings.Join(tc.lines, "\n") + "\n"
			if _, err := dec.Write([]byte(stream)); err != nil {
				t.Fatalf("Write failed: %v", err)
			}
			res, err := dec.Finalize(soloCtx, []byte(stream))
			if err != nil {
				t.Fatalf("Finalize failed: %v", err)
			}
			if res.Text != tc.wantText {
				t.Fatalf("got len=%d (%q), want len=%d (%q)", len(res.Text), truncateUTF8(res.Text, 80), len(tc.wantText), truncateUTF8(tc.wantText, 80))
			}
		})
	}
}
