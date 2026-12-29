package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
)

const maxStreamLineBytes = 4 << 20 // 4MB cap per individual JSONL line; total stream size is unbounded.

// commandExecResult carries structured output, captured session ID, usage/cost
// telemetry, and streaming status produced by a single executor invocation.
type commandExecResult struct {
	Text          string
	SessionID     string
	Usage         ai.TokenUsage
	UsageReported bool
	CostUSD       float64
	CostReported  bool
	Streamed      bool
}

// streamResultTracker selects the primary task result from a stream that may
// emit follow-up result events triggered by background task notifications.
type streamResultTracker struct {
	hasResult         bool
	result            string
	isError           bool
	errMsg            string
	numTurns          int
	pendingTaskNotify bool
}

func (t *streamResultTracker) observeSystemEvent(subtype string) {
	if strings.EqualFold(strings.TrimSpace(subtype), "task_notification") {
		t.pendingTaskNotify = true
	}
}

func (t *streamResultTracker) observeResult(text string, isError bool, errMsg string, numTurns int) {
	isNotificationTurn := t.pendingTaskNotify
	t.pendingTaskNotify = false

	if !t.hasResult {
		t.hasResult = true
		t.result = text
		t.isError = isError
		t.errMsg = errMsg
		t.numTurns = numTurns
		return
	}

	hasPrimarySuccess := !t.isError && strings.TrimSpace(t.result) != ""
	if hasPrimarySuccess {
		// Background task_notification continuation turns must not overwrite an
		// already-completed primary report.
		if isNotificationTurn {
			return
		}
		// Fallback when a CLI omits the system/task_notification marker: do not
		// let a shorter, lower-turn follow-up overwrite a substantive main result.
		if !isError && t.numTurns > 0 && numTurns > 0 && numTurns < t.numTurns &&
			len(strings.TrimSpace(text)) < len(strings.TrimSpace(t.result)) {
			return
		}
	}

	t.result = text
	t.isError = isError
	t.errMsg = errMsg
	t.numTurns = numTurns
}

type streamingOutputDecoder struct {
	mu           sync.Mutex
	eff          Executor
	format       string
	traceKind    string
	reporter     *streamingReporter
	onAction     func(string)
	onChunk      ai.StreamCallback
	lastActivity *atomic.Int64

	pending   bytes.Buffer
	lineTrunc bool

	// Parsed final state (bounded memory regardless of total stdout volume).
	results           streamResultTracker
	lastAssistantText string
	codexAnswer       string
	agyFound          bool
	agyErr            string
	agyResponse       string
	ocParts           []string
	ocPartIndexes     map[string]int
	ocFinished        bool
	ocError           bool
	ocInvalidJSON     bool
	customResult      string
	customResultFound bool

	// Telemetry and session state.
	sessionID     string
	usage         ai.TokenUsage
	usageReported bool
	costUSD       float64
	costReported  bool
	streamed      bool
	chunkErr      error
	streamedBytes int
	totalLines    int
}

func newStreamingOutputDecoder(eff Executor, reporter *streamingReporter, onAction func(string), onChunk ai.StreamCallback, lastActivity *atomic.Int64) *streamingOutputDecoder {
	fmtName := strings.ToLower(strings.TrimSpace(eff.OutputFormat))
	if fmtName == "" || fmtName == "auto" {
		switch strings.ToLower(strings.TrimSpace(eff.Kind)) {
		case "claude":
			fmtName = "claude_stream"
		case "codex":
			fmtName = "codex_jsonl"
		case "opencode":
			fmtName = "opencode_json"
		case "agy":
			fmtName = "agy_stream"
		default:
			fmtName = "auto"
		}
	}
	traceKind := ""
	if reporter != nil && !eff.DisableLiveTrace {
		switch strings.ToLower(strings.TrimSpace(eff.Kind)) {
		case "claude", "codex", "opencode", "agy":
			traceKind = strings.ToLower(strings.TrimSpace(eff.Kind))
		case "command":
			traceKind = resolveCommandTraceFormat(eff)
			if traceKind == "" && (strings.TrimSpace(eff.TraceTypeField) != "" || strings.TrimSpace(eff.TraceToolField) != "" || strings.TrimSpace(eff.TraceTextField) != "") {
				traceKind = "json_lines"
			}
		}
	}
	return &streamingOutputDecoder{
		eff:           eff,
		format:        fmtName,
		traceKind:     traceKind,
		reporter:      reporter,
		onAction:      onAction,
		onChunk:       onChunk,
		lastActivity:  lastActivity,
		ocPartIndexes: map[string]int{},
	}
}

func (d *streamingOutputDecoder) usesStreamingResult() bool {
	if strings.TrimSpace(d.eff.ResultField) != "" {
		return true
	}
	switch d.format {
	case "claude_stream", "codex_jsonl", "opencode_json", "agy_stream":
		return true
	}
	return false
}

func (d *streamingOutputDecoder) Write(p []byte) (int, error) {
	if d == nil || len(p) == 0 {
		return len(p), nil
	}
	if d.lastActivity != nil {
		d.lastActivity.Store(time.Now().UnixNano())
	}

	var lines []string
	d.mu.Lock()
	remaining := p
	for len(remaining) > 0 {
		nl := bytes.IndexByte(remaining, '\n')
		if nl < 0 {
			if !d.lineTrunc {
				space := maxStreamLineBytes - d.pending.Len()
				if space <= 0 {
					d.lineTrunc = true
				} else if len(remaining) > space {
					d.pending.Write(remaining[:space])
					d.lineTrunc = true
				} else {
					d.pending.Write(remaining)
				}
			}
			break
		}
		chunk := remaining[:nl]
		remaining = remaining[nl+1:]
		if !d.lineTrunc {
			space := maxStreamLineBytes - d.pending.Len()
			if len(chunk) > space {
				d.pending.Write(chunk[:space])
				d.lineTrunc = true
			} else {
				d.pending.Write(chunk)
			}
		}
		if d.pending.Len() > 0 && !d.lineTrunc {
			line := strings.TrimRight(d.pending.String(), "\r")
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
		d.pending.Reset()
		d.lineTrunc = false
	}
	d.mu.Unlock()

	for _, line := range lines {
		d.processLine(line)
	}
	return len(p), nil
}

func (d *streamingOutputDecoder) Flush() {
	if d == nil {
		return
	}
	d.mu.Lock()
	var rest string
	if !d.lineTrunc && d.pending.Len() > 0 {
		rest = strings.TrimRight(d.pending.String(), "\r\n")
	}
	d.pending.Reset()
	d.lineTrunc = false
	d.mu.Unlock()
	if strings.TrimSpace(rest) != "" {
		d.processLine(rest)
	}
}

func (d *streamingOutputDecoder) processLine(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	d.mu.Lock()
	d.totalLines++
	d.mu.Unlock()

	// 1. Live trace forwarding (if configured).
	if d.traceKind != "" && d.reporter != nil {
		summary, action, ok := d.formatTraceLine(trimmed)
		if ok {
			if summary != "" {
				d.reporter.Append(summary + "\n")
			}
			if action != "" && d.onAction != nil {
				d.onAction(action)
			}
		}
	}

	// Fast reject non-JSON lines for structured state extraction.
	if !strings.HasPrefix(trimmed, "{") {
		if d.format == "opencode_json" {
			d.mu.Lock()
			d.ocInvalidJSON = true
			d.mu.Unlock()
		}
		return
	}

	var obj interface{}
	jsonOK := json.Unmarshal([]byte(trimmed), &obj) == nil

	// 2. Capture session ID incrementally.
	if jsonOK {
		d.captureSessionFromObject(obj)
		d.extractCustomTelemetry(obj)
		d.emitCustomDelta(obj)
	}

	// 3. Format-specific streaming state machine.
	switch d.format {
	case "claude_stream":
		d.consumeClaudeLine(trimmed, obj, jsonOK)
	case "codex_jsonl":
		d.consumeCodexLine(trimmed)
	case "opencode_json":
		d.consumeOpenCodeLine(trimmed)
	case "agy_stream":
		d.consumeAGYLine(trimmed)
	case "auto":
		d.consumeAutoLine(trimmed)
	}

	// 4. Custom result_field dot-path extraction (last matching line wins).
	if jsonOK && strings.TrimSpace(d.eff.ResultField) != "" {
		if v, ok := lookupDotPath(obj, d.eff.ResultField); ok {
			if s, ok2 := stringifyExtractedField(v); ok2 {
				d.mu.Lock()
				d.customResult = s
				d.customResultFound = true
				d.mu.Unlock()
			}
		}
	}
}

func (d *streamingOutputDecoder) formatTraceLine(trimmed string) (string, string, bool) {
	if strings.HasPrefix(trimmed, "{") && (d.eff.TraceTypeField != "" || d.eff.TraceToolField != "" || d.eff.TraceTextField != "") {
		var obj interface{}
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			var tag, tool, txt string
			if f := strings.TrimSpace(d.eff.TraceTypeField); f != "" {
				if v, ok := lookupDotPath(obj, f); ok {
					tag, _ = stringifyExtractedField(v)
				}
			}
			if f := strings.TrimSpace(d.eff.TraceToolField); f != "" {
				if v, ok := lookupDotPath(obj, f); ok {
					tool, _ = stringifyExtractedField(v)
				}
			}
			if f := strings.TrimSpace(d.eff.TraceTextField); f != "" {
				if v, ok := lookupDotPath(obj, f); ok {
					txt, _ = stringifyExtractedField(v)
				}
			}
			tag = strings.TrimSpace(tag)
			tool = strings.TrimSpace(tool)
			txt = strings.TrimSpace(txt)
			if tag != "" || tool != "" || txt != "" {
				action := ""
				if tool != "" {
					action = "tool: " + tool
				} else if tag != "" {
					action = "command: " + tag
				}
				var parts []string
				if tag != "" {
					parts = append(parts, tag)
				}
				if tool != "" {
					parts = append(parts, "tool="+tool)
				}
				if txt != "" {
					parts = append(parts, truncateTraceText(txt, maxTraceSnippetLen))
				}
				return fmt.Sprintf("[TRACE][command] %s", strings.Join(parts, " | ")), action, true
			}
		}
	}
	return formatExecutorEventLine(d.traceKind, trimmed)
}

func (d *streamingOutputDecoder) captureSessionFromObject(obj interface{}) {
	var cand string
	if field := strings.TrimSpace(d.eff.SessionIDField); field != "" {
		if v, ok := lookupDotPath(obj, field); ok {
			cand, _ = stringifyExtractedField(v)
		}
	} else {
		for _, key := range []string{"session_id", "thread_id", "sessionID"} {
			if v, ok := lookupDotPath(obj, key); ok {
				if s, ok2 := stringifyExtractedField(v); ok2 && s != "" {
					cand = s
					break
				}
			}
		}
	}
	cand = strings.TrimSpace(cand)
	if cand == "" {
		return
	}
	kind := d.eff.Kind
	if kind == "" {
		kind = "command"
	}
	if validSessionID(kind, cand) {
		d.mu.Lock()
		d.sessionID = cand
		d.mu.Unlock()
	}
}

func lookupIntField(obj interface{}, path string) (int, bool) {
	v, ok := lookupDotPath(obj, path)
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return i, true
		}
	}
	return 0, false
}

func lookupFloatField(obj interface{}, path string) (float64, bool) {
	v, ok := lookupDotPath(obj, path)
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f, true
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func (d *streamingOutputDecoder) extractCustomTelemetry(obj interface{}) {
	hasCustom := strings.TrimSpace(d.eff.UsageInputField) != "" ||
		strings.TrimSpace(d.eff.UsageOutputField) != "" ||
		strings.TrimSpace(d.eff.UsageCacheReadField) != "" ||
		strings.TrimSpace(d.eff.CostField) != ""
	if !hasCustom {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f := strings.TrimSpace(d.eff.UsageInputField); f != "" {
		if n, ok := lookupIntField(obj, f); ok {
			d.usage.PromptTokens = n
			d.usageReported = true
		}
	}
	if f := strings.TrimSpace(d.eff.UsageOutputField); f != "" {
		if n, ok := lookupIntField(obj, f); ok {
			d.usage.CompletionTokens = n
			d.usageReported = true
		}
	}
	if f := strings.TrimSpace(d.eff.UsageCacheReadField); f != "" {
		if n, ok := lookupIntField(obj, f); ok {
			d.usage.PromptCacheHitTokens = n
			d.usageReported = true
		}
	}
	if d.usageReported {
		d.usage.TotalTokens = d.usage.PromptTokens + d.usage.CompletionTokens
	}
	if f := strings.TrimSpace(d.eff.CostField); f != "" {
		if c, ok := lookupFloatField(obj, f); ok {
			d.costUSD = c
			d.costReported = true
		}
	}
}

func (d *streamingOutputDecoder) emitDelta(text string) {
	if text == "" || d.onChunk == nil {
		return
	}
	d.mu.Lock()
	if d.chunkErr != nil {
		d.mu.Unlock()
		return
	}
	d.streamedBytes += len(text)
	d.streamed = true
	cb := d.onChunk
	d.mu.Unlock()
	if err := cb(text); err != nil {
		d.mu.Lock()
		d.chunkErr = err
		d.mu.Unlock()
	}
}

func (d *streamingOutputDecoder) emitCustomDelta(obj interface{}) {
	field := strings.TrimSpace(d.eff.DeltaField)
	if field == "" || d.onChunk == nil {
		return
	}
	if v, ok := lookupDotPath(obj, field); ok {
		if s, ok2 := v.(string); ok2 && s != "" {
			d.emitDelta(s)
		}
	}
}

func (d *streamingOutputDecoder) recordUsage(in, out, cache int, cost float64, hasCost bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.TrimSpace(d.eff.UsageInputField) == "" && in >= 0 && (in > 0 || out > 0) {
		d.usage.PromptTokens = in
		d.usageReported = true
	}
	if strings.TrimSpace(d.eff.UsageOutputField) == "" && out >= 0 && (in > 0 || out > 0) {
		d.usage.CompletionTokens = out
		d.usageReported = true
	}
	if strings.TrimSpace(d.eff.UsageCacheReadField) == "" && cache > 0 {
		d.usage.PromptCacheHitTokens = cache
		d.usageReported = true
	}
	if d.usageReported {
		d.usage.TotalTokens = d.usage.PromptTokens + d.usage.CompletionTokens
	}
	if hasCost && strings.TrimSpace(d.eff.CostField) == "" {
		d.costUSD = cost
		d.costReported = true
	}
}

func (d *streamingOutputDecoder) consumeClaudeLine(line string, obj interface{}, jsonOK bool) {
	var evt struct {
		Type         string          `json:"type"`
		Subtype      string          `json:"subtype"`
		Result       string          `json:"result"`
		IsError      bool            `json:"is_error"`
		NumTurns     int             `json:"num_turns"`
		Errors       json.RawMessage `json:"errors"`
		Error        json.RawMessage `json:"error"`
		TotalCostUSD *float64        `json:"total_cost_usd"`
		Usage        *struct {
			InputTokens          int `json:"input_tokens"`
			OutputTokens         int `json:"output_tokens"`
			CacheReadInputTokens int `json:"cache_read_input_tokens"`
		} `json:"usage"`
		Delta *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
		Event *struct {
			Type  string `json:"type"`
			Delta *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Usage *struct {
				InputTokens          int `json:"input_tokens"`
				OutputTokens         int `json:"output_tokens"`
				CacheReadInputTokens int `json:"cache_read_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return
	}
	if evt.Usage != nil {
		cost := 0.0
		hasCost := evt.TotalCostUSD != nil
		if hasCost {
			cost = *evt.TotalCostUSD
		}
		d.recordUsage(evt.Usage.InputTokens, evt.Usage.OutputTokens, evt.Usage.CacheReadInputTokens, cost, hasCost)
	} else if evt.Message.Usage != nil {
		d.recordUsage(evt.Message.Usage.InputTokens, evt.Message.Usage.OutputTokens, evt.Message.Usage.CacheReadInputTokens, 0, false)
	} else if evt.TotalCostUSD != nil {
		d.recordUsage(0, 0, 0, *evt.TotalCostUSD, true)
	}

	if d.eff.DeltaField == "" {
		if evt.Type == "content_block_delta" && evt.Delta != nil && evt.Delta.Text != "" {
			d.emitDelta(evt.Delta.Text)
		} else if evt.Type == "stream_event" && evt.Event != nil && evt.Event.Type == "content_block_delta" && evt.Event.Delta != nil && evt.Event.Delta.Text != "" {
			d.emitDelta(evt.Event.Delta.Text)
		}
	}

	if evt.Type == "system" {
		d.mu.Lock()
		d.results.observeSystemEvent(evt.Subtype)
		d.mu.Unlock()
	} else if evt.Type == "result" || (evt.Type == "" && (evt.Result != "" || evt.IsError)) {
		errMsg := ""
		if evt.IsError {
			errMsg = extractStreamErrorText(nil, evt.Errors, evt.Error)
			if strings.TrimSpace(evt.Result) != "" {
				errMsg = strings.TrimSpace(evt.Result)
			}
		}
		d.mu.Lock()
		d.results.observeResult(evt.Result, evt.IsError, errMsg, evt.NumTurns)
		d.mu.Unlock()
	}
	_ = obj
	_ = jsonOK
}

func (d *streamingOutputDecoder) consumeCodexLine(line string) {
	var evt struct {
		Type string `json:"type"`
		Item struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"item"`
		Usage *struct {
			InputTokens       int `json:"input_tokens"`
			OutputTokens      int `json:"output_tokens"`
			CachedInputTokens int `json:"cached_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return
	}
	if evt.Type == "item.completed" && evt.Item.Type == "agent_message" {
		d.mu.Lock()
		d.codexAnswer = evt.Item.Text
		d.mu.Unlock()
		if d.eff.DeltaField == "" && evt.Item.Text != "" {
			d.emitDelta(evt.Item.Text)
		}
	}
	if evt.Type == "turn.completed" && evt.Usage != nil {
		d.recordUsage(evt.Usage.InputTokens, evt.Usage.OutputTokens, evt.Usage.CachedInputTokens, 0, false)
	}
}

func (d *streamingOutputDecoder) consumeOpenCodeLine(line string) {
	var evt struct {
		Type string `json:"type"`
		Part struct {
			ID     string   `json:"id"`
			Text   string   `json:"text"`
			Reason string   `json:"reason"`
			Cost   *float64 `json:"cost"`
			Tokens *struct {
				Input  int `json:"input"`
				Output int `json:"output"`
				Cache  *struct {
					Read int `json:"read"`
				} `json:"cache"`
			} `json:"tokens"`
		} `json:"part"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		d.mu.Lock()
		d.ocInvalidJSON = true
		d.mu.Unlock()
		return
	}
	switch evt.Type {
	case "step_start":
		d.mu.Lock()
		d.ocFinished = false
		d.mu.Unlock()
	case "error":
		d.mu.Lock()
		d.ocError = true
		d.mu.Unlock()
	case "text":
		d.mu.Lock()
		if idx, ok := d.ocPartIndexes[evt.Part.ID]; evt.Part.ID != "" && ok {
			prev := d.ocParts[idx]
			d.ocParts[idx] = evt.Part.Text
			d.mu.Unlock()
			if d.eff.DeltaField == "" && strings.HasPrefix(evt.Part.Text, prev) && len(evt.Part.Text) > len(prev) {
				d.emitDelta(evt.Part.Text[len(prev):])
			}
		} else {
			d.ocPartIndexes[evt.Part.ID] = len(d.ocParts)
			d.ocParts = append(d.ocParts, evt.Part.Text)
			d.mu.Unlock()
			if d.eff.DeltaField == "" && evt.Part.Text != "" {
				d.emitDelta(evt.Part.Text)
			}
		}
	case "step_finish":
		d.mu.Lock()
		d.ocFinished = evt.Part.Reason == "stop" || evt.Part.Reason == "end_turn"
		d.mu.Unlock()
		if evt.Part.Tokens != nil || evt.Part.Cost != nil {
			in, out, cache := 0, 0, 0
			if evt.Part.Tokens != nil {
				in = evt.Part.Tokens.Input
				out = evt.Part.Tokens.Output
				if evt.Part.Tokens.Cache != nil {
					cache = evt.Part.Tokens.Cache.Read
				}
			}
			cost := 0.0
			hasCost := evt.Part.Cost != nil
			if hasCost {
				cost = *evt.Part.Cost
			}
			d.recordUsage(in, out, cache, cost, hasCost)
		}
	}
}

func (d *streamingOutputDecoder) consumeAGYLine(line string) {
	var evt struct {
		Event   string `json:"event"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
		Result struct {
			Status   string `json:"status"`
			Response string `json:"response"`
			Error    string `json:"error"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return
	}
	if evt.Event == "result" {
		d.mu.Lock()
		if !d.agyFound {
			d.agyFound = true
			if evt.Result.Status != "SUCCESS" {
				d.agyErr = evt.Result.Error
			} else {
				d.agyResponse = evt.Result.Response
			}
		}
		d.mu.Unlock()
	}
}

func (d *streamingOutputDecoder) consumeAutoLine(line string) {
	var evt struct {
		Type     string          `json:"type"`
		Subtype  string          `json:"subtype"`
		Result   json.RawMessage `json:"result"`
		IsError  bool            `json:"is_error"`
		NumTurns int             `json:"num_turns"`
		Errors   json.RawMessage `json:"errors"`
		Error    json.RawMessage `json:"error"`
		Message  struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return
	}
	if evt.Type == "system" {
		d.mu.Lock()
		d.results.observeSystemEvent(evt.Subtype)
		d.mu.Unlock()
		return
	}
	if evt.Type == "assistant" {
		var parts []string
		for _, item := range evt.Message.Content {
			if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
				parts = append(parts, item.Text)
			}
		}
		if len(parts) > 0 {
			d.mu.Lock()
			d.lastAssistantText = strings.Join(parts, "\n")
			d.mu.Unlock()
		}
		return
	}
	if evt.Type != "result" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if evt.IsError {
		errText := extractStreamErrorText(evt.Result, evt.Errors, evt.Error)
		d.results.observeResult(errText, true, errText, evt.NumTurns)
		return
	}
	if len(evt.Result) == 0 {
		d.results.observeResult("", false, "", evt.NumTurns)
		return
	}
	var resultStr string
	if json.Unmarshal(evt.Result, &resultStr) == nil {
		d.results.observeResult(resultStr, false, "", evt.NumTurns)
		return
	}
	rawResult := strings.TrimSpace(string(evt.Result))
	if rawResult != "" && rawResult != "null" {
		d.results.observeResult(rawResult, false, "", evt.NumTurns)
	}
}

func (d *streamingOutputDecoder) Finalize(ctx context.Context, fallbackBytes []byte) (commandExecResult, error) {
	d.Flush()
	d.mu.Lock()
	res := commandExecResult{
		SessionID:     d.sessionID,
		Usage:         d.usage,
		UsageReported: d.usageReported,
		CostUSD:       d.costUSD,
		CostReported:  d.costReported,
		Streamed:      d.streamed,
	}
	chunkErr := d.chunkErr
	hasCustomField := strings.TrimSpace(d.eff.ResultField) != ""
	customFound := d.customResultFound
	customVal := d.customResult
	hasResult := d.results.hasResult
	lastResult := d.results.result
	lastIsError := d.results.isError
	lastErrMsg := d.results.errMsg
	codexAnswer := d.codexAnswer
	ocInvalid := d.ocInvalidJSON
	ocError := d.ocError
	ocFinished := d.ocFinished
	ocText := strings.TrimSpace(strings.Join(d.ocParts, "\n"))
	agyFound := d.agyFound
	agyErr := d.agyErr
	agyResponse := d.agyResponse
	d.mu.Unlock()

	if chunkErr != nil {
		return res, chunkErr
	}

	if hasCustomField {
		if customFound {
			res.Text = strings.TrimSpace(customVal)
			return res, nil
		}
		text, err := parseCommandOutput(ctx, d.eff, fallbackBytes)
		res.Text = text
		return res, err
	}

	switch d.format {
	case "claude_stream":
		if hasResult {
			if lastIsError {
				if lastErrMsg != "" {
					return res, fmt.Errorf("claude returned error result: %s", truncateUTF8(lastErrMsg, 500))
				}
				return res, fmt.Errorf("claude produced no final result")
			}
			if lastResult == "" {
				return res, fmt.Errorf("claude produced no final result")
			}
			res.Text = lastResult
			return res, nil
		}
		text, err := parseClaudeOutput(fallbackBytes)
		res.Text = text
		return res, err
	case "codex_jsonl":
		if codexAnswer != "" {
			res.Text = codexAnswer
			return res, nil
		}
		return res, fmt.Errorf("codex produced no final agent message")
	case "opencode_json":
		if ocInvalid {
			return res, fmt.Errorf("opencode produced invalid JSON events")
		}
		if ocError {
			return res, fmt.Errorf("opencode reported an error; inspect local provider configuration/login")
		}
		if ocText == "" || !ocFinished {
			return res, fmt.Errorf("opencode produced no completed answer")
		}
		res.Text = ocText
		return res, nil
	case "agy_stream":
		if !agyFound {
			return res, fmt.Errorf("AGY stream ended without a completed result event")
		}
		if agyErr != "" {
			return res, fmt.Errorf("AGY failed: %s", agyErr)
		}
		if strings.TrimSpace(agyResponse) == "" {
			return res, fmt.Errorf("AGY returned no model response; check model availability and denied tool actions")
		}
		res.Text = agyResponse
		return res, nil
	default:
		if d.format == "auto" && hasResult {
			d.mu.Lock()
			lastAssistant := d.lastAssistantText
			d.mu.Unlock()
			if lastIsError {
				if lastResult == "" {
					return res, fmt.Errorf("command stream returned error result")
				}
				return res, fmt.Errorf("command stream returned error result: %s", truncateUTF8(lastResult, 500))
			}
			outStr := strings.TrimSpace(lastResult)
			if outStr == "" && strings.TrimSpace(lastAssistant) != "" {
				outStr = strings.TrimSpace(lastAssistant)
			}
			if meta := getTaskMeta(ctx); meta != nil && meta.Kind == "solo" {
				res.Text = outStr
				return res, nil
			}
			if proxy, _ := ctx.Value(modelProxyContextKey{}).(bool); proxy {
				res.Text = outStr
				return res, nil
			}
			if start := strings.Index(outStr, "{"); start >= 0 {
				if end := strings.LastIndex(outStr, "}"); end > start {
					candidate := outStr[start : end+1]
					var check map[string]interface{}
					if json.Unmarshal([]byte(candidate), &check) == nil {
						res.Text = candidate
						return res, nil
					}
				}
			}
			res.Text = outStr
			return res, nil
		}
		text, err := parseCommandOutput(ctx, d.eff, fallbackBytes)
		res.Text = text
		return res, err
	}
}

var semverExtractRe = regexp.MustCompile(`(?i)(?:^|[^0-9A-Za-z])v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:\b|[-+]|$)`)

// meetsMinVersion parses major.minor.patch from rawOutput and minVer (with optional leading 'v') and checks raw >= min.
func meetsMinVersion(rawOutput, minVer string) bool {
	reqParts := semverExtractRe.FindStringSubmatch(strings.TrimSpace(minVer))
	if len(reqParts) != 4 {
		return false
	}
	gotParts := semverExtractRe.FindStringSubmatch(strings.TrimSpace(rawOutput))
	if len(gotParts) != 4 {
		return false
	}
	for i := 1; i <= 3; i++ {
		got, _ := strconv.Atoi(gotParts[i])
		req, _ := strconv.Atoi(reqParts[i])
		if got > req {
			return true
		}
		if got < req {
			return false
		}
	}
	return true
}
