package diagnosisclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxTraceLineLen    = 280
	maxTraceSnippetLen = 140
)

// executorEventTap converts raw structured stdout streams from CLI agents into
// readable intermediate trace lines for heartbeat reporting while keeping
// streamWriter's raw byte buffer completely untouched for final answer parsing.
type executorEventTap struct {
	mu           sync.Mutex
	kind         string
	pending      string
	reporter     *streamingReporter
	onAction     func(string)
	lastActivity *atomic.Int64
}

func newExecutorEventTap(kind string, reporter *streamingReporter, onAction func(string), lastActivity *atomic.Int64) *executorEventTap {
	return &executorEventTap{
		kind:         strings.ToLower(strings.TrimSpace(kind)),
		reporter:     reporter,
		onAction:     onAction,
		lastActivity: lastActivity,
	}
}

func (t *executorEventTap) Write(p []byte) {
	if t == nil || len(p) == 0 {
		return
	}
	if t.lastActivity != nil {
		t.lastActivity.Store(time.Now().UnixNano())
	}

	var lines []string
	t.mu.Lock()
	t.pending += string(p)
	for {
		idx := strings.IndexByte(t.pending, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(t.pending[:idx], "\r")
		t.pending = t.pending[idx+1:]
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	t.mu.Unlock()

	for _, line := range lines {
		t.emitLine(line)
	}
}

func (t *executorEventTap) Flush() {
	if t == nil {
		return
	}
	t.mu.Lock()
	rest := strings.TrimRight(t.pending, "\r\n")
	t.pending = ""
	t.mu.Unlock()

	if strings.TrimSpace(rest) != "" {
		t.emitLine(rest)
	}
}

func (t *executorEventTap) emitLine(line string) {
	summary, action, ok := formatExecutorEventLine(t.kind, line)
	if !ok {
		return
	}
	if summary != "" && t.reporter != nil {
		t.reporter.Append(summary + "\n")
	}
	if action != "" && t.onAction != nil {
		t.onAction(action)
	}
}

// parseClaudeOutput parses both legacy single-JSON (`--output-format json`)
// and streaming NDJSON (`--output-format stream-json --verbose`) Claude responses.
func parseClaudeOutput(raw []byte) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", fmt.Errorf("claude produced no final result")
	}

	type claudeResultPayload struct {
		Type     string          `json:"type"`
		Subtype  string          `json:"subtype"`
		Result   string          `json:"result"`
		IsError  bool            `json:"is_error"`
		NumTurns int             `json:"num_turns"`
		Errors   json.RawMessage `json:"errors"`
		Error    json.RawMessage `json:"error"`
	}

	var tracker streamResultTracker

	for _, rawLine := range bytes.Split(trimmed, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var evt claudeResultPayload
		if json.Unmarshal(line, &evt) != nil {
			continue
		}
		if evt.Type == "system" {
			tracker.observeSystemEvent(evt.Subtype)
		} else if evt.Type == "result" || (evt.Type == "" && (evt.Result != "" || evt.IsError)) {
			errMsg := ""
			if evt.IsError {
				errMsg = extractStreamErrorText(nil, evt.Errors, evt.Error)
				if strings.TrimSpace(evt.Result) != "" {
					errMsg = strings.TrimSpace(evt.Result)
				}
			}
			tracker.observeResult(evt.Result, evt.IsError, errMsg, evt.NumTurns)
		}
	}

	if !tracker.hasResult {
		var single claudeResultPayload
		if json.Unmarshal(trimmed, &single) == nil && (single.Type == "result" || single.Result != "" || single.IsError) {
			errMsg := ""
			if single.IsError {
				errMsg = extractStreamErrorText(nil, single.Errors, single.Error)
				if strings.TrimSpace(single.Result) != "" {
					errMsg = strings.TrimSpace(single.Result)
				}
			}
			tracker.observeResult(single.Result, single.IsError, errMsg, single.NumTurns)
		}
	}

	if !tracker.hasResult {
		return "", fmt.Errorf("claude produced no final result")
	}
	if tracker.isError {
		if tracker.errMsg != "" {
			return "", fmt.Errorf("claude returned error result: %s", truncateUTF8(tracker.errMsg, 500))
		}
		return "", fmt.Errorf("claude produced no final result")
	}
	if tracker.result == "" {
		return "", fmt.Errorf("claude produced no final result")
	}
	return tracker.result, nil
}

func formatExecutorEventLine(kind, line string) (summary string, action string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", "", false
	}

	switch kind {
	case "claude":
		if s, a, handled := formatClaudeEventLine(trimmed); handled {
			return s, a, true
		}
	case "codex":
		if s, a, handled := formatCodexEventLine(trimmed); handled {
			return s, a, true
		}
	case "opencode":
		if s, a, handled := formatOpenCodeEventLine(trimmed); handled {
			return s, a, true
		}
	case "agy":
		if s, a, handled := formatAGYEventLine(trimmed); handled {
			return s, a, true
		}
	case "json_lines":
		if s, a, handled := formatGenericJSONLineEvent(trimmed); handled {
			return s, a, true
		}
	}

	// Non-JSON or unrecognized structured line: emit safely truncated line so progress logs still surface.
	return fmt.Sprintf("[TRACE][%s] %s", kind, truncateTraceText(trimmed, maxTraceLineLen)), "", true
}

func formatGenericJSONLineEvent(line string) (string, string, bool) {
	if !strings.HasPrefix(line, "{") {
		return "", "", false
	}
	var evt struct {
		Type    string `json:"type"`
		Event   string `json:"event"`
		Tool    string `json:"tool"`
		Name    string `json:"name"`
		Action  string `json:"action"`
		Phase   string `json:"phase"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Text    string `json:"text"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return "", "", false
	}
	tag := strings.TrimSpace(evt.Type)
	if tag == "" {
		tag = strings.TrimSpace(evt.Event)
	}
	toolName := strings.TrimSpace(evt.Tool)
	if toolName == "" {
		toolName = strings.TrimSpace(evt.Name)
	}
	action := ""
	if toolName != "" {
		action = "tool: " + toolName
	} else if strings.TrimSpace(evt.Action) != "" {
		action = strings.TrimSpace(evt.Action)
	} else if strings.TrimSpace(evt.Phase) != "" {
		action = strings.TrimSpace(evt.Phase)
	} else if strings.TrimSpace(evt.Status) != "" {
		action = strings.TrimSpace(evt.Status)
	} else if tag != "" {
		action = "command: " + tag
	}
	msg := strings.TrimSpace(evt.Message)
	if msg == "" {
		msg = strings.TrimSpace(evt.Text)
	}
	var parts []string
	if tag != "" {
		parts = append(parts, tag)
	}
	if toolName != "" {
		parts = append(parts, "tool="+toolName)
	}
	if msg != "" {
		parts = append(parts, truncateTraceText(msg, maxTraceSnippetLen))
	} else if strings.TrimSpace(evt.Status) != "" {
		parts = append(parts, "status="+strings.TrimSpace(evt.Status))
	}
	if len(parts) == 0 {
		return "", "", false
	}
	return fmt.Sprintf("[TRACE][command] %s", strings.Join(parts, " | ")), action, true
}

func formatClaudeEventLine(line string) (string, string, bool) {
	var evt struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Message struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Text  string          `json:"text"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return "", "", false
	}

	switch evt.Type {
	case "system":
		sub := evt.Subtype
		if sub == "" {
			sub = "init"
		}
		return fmt.Sprintf("[TRACE][claude] system (%s)", sub), "claude: " + sub, true
	case "assistant":
		var parts []string
		action := ""
		for _, item := range evt.Message.Content {
			switch item.Type {
			case "tool_use":
				name := strings.TrimSpace(item.Name)
				if name == "" {
					name = "unknown"
				}
				snippet := compactJSONSnippet(item.Input, maxTraceSnippetLen)
				if snippet != "" {
					parts = append(parts, fmt.Sprintf("tool_use %s %s", name, snippet))
				} else {
					parts = append(parts, fmt.Sprintf("tool_use %s", name))
				}
				action = "tool: " + name
			case "thinking":
				parts = append(parts, "thinking...")
				if action == "" {
					action = "claude: thinking"
				}
			case "text":
				if txt := strings.TrimSpace(item.Text); txt != "" {
					parts = append(parts, truncateTraceText(txt, 200))
					if action == "" {
						action = "claude: responding"
					}
				}
			}
		}
		if len(parts) == 0 {
			return "[TRACE][claude] assistant turn", "claude: assistant turn", true
		}
		return "[TRACE][claude] " + strings.Join(parts, " | "), action, true
	case "user":
		return "[TRACE][claude] tool_result received", "claude: processing tool result", true
	case "result":
		if evt.IsError {
			return "[TRACE][claude] finished with error", "claude: error", true
		}
		return fmt.Sprintf("[TRACE][claude] result ready (%d chars)", len(evt.Result)), "claude: completed", true
	default:
		if evt.Result != "" || evt.IsError {
			return fmt.Sprintf("[TRACE][claude] result ready (%d chars)", len(evt.Result)), "claude: completed", true
		}
		if evt.Type != "" {
			return fmt.Sprintf("[TRACE][claude] event=%s", evt.Type), "", true
		}
		return "", "", false
	}
}

func formatCodexEventLine(line string) (string, string, bool) {
	var evt struct {
		Type string `json:"type"`
		Item struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Text    string `json:"text"`
			Status  string `json:"status"`
			Name    string `json:"name"`
		} `json:"item"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil || evt.Type == "" {
		return "", "", false
	}

	switch evt.Type {
	case "thread.started":
		return "[TRACE][codex] thread started", "codex: thread started", true
	case "turn.started":
		return "[TRACE][codex] turn started", "codex: turn started", true
	case "turn.completed":
		return "[TRACE][codex] turn completed", "codex: turn completed", true
	case "item.started", "item.completed":
		phase := "started"
		if evt.Type == "item.completed" {
			phase = "completed"
		}
		if evt.Item.Status != "" {
			phase = evt.Item.Status
		}
		switch evt.Item.Type {
		case "command_execution":
			cmd := truncateTraceText(evt.Item.Command, maxTraceSnippetLen)
			return fmt.Sprintf("[TRACE][codex] cmd (%s): %s", phase, cmd), "cmd: " + truncateTraceText(evt.Item.Command, 64), true
		case "mcp_tool_call":
			name := evt.Item.Name
			if name == "" {
				name = "mcp"
			}
			return fmt.Sprintf("[TRACE][codex] mcp_tool (%s): %s", phase, name), "tool: " + name, true
		case "reasoning":
			txt := truncateTraceText(evt.Item.Text, 180)
			if txt == "" {
				txt = "..."
			}
			return fmt.Sprintf("[TRACE][codex] reasoning: %s", txt), "codex: reasoning", true
		case "agent_message":
			return fmt.Sprintf("[TRACE][codex] agent_message (%d chars)", len(evt.Item.Text)), "codex: agent message", true
		default:
			itemType := evt.Item.Type
			if itemType == "" {
				itemType = "item"
			}
			return fmt.Sprintf("[TRACE][codex] %s (%s)", itemType, phase), "", true
		}
	default:
		return fmt.Sprintf("[TRACE][codex] event=%s", evt.Type), "", true
	}
}

func formatOpenCodeEventLine(line string) (string, string, bool) {
	var evt struct {
		Type string `json:"type"`
		Part struct {
			Type   string `json:"type"`
			Tool   string `json:"tool"`
			Text   string `json:"text"`
			Reason string `json:"reason"`
			State  struct {
				Status string          `json:"status"`
				Input  json.RawMessage `json:"input"`
			} `json:"state"`
		} `json:"part"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil || evt.Type == "" {
		return "", "", false
	}

	switch evt.Type {
	case "step_start":
		return "[TRACE][opencode] step started", "opencode: step started", true
	case "tool_use":
		toolName := strings.TrimSpace(evt.Part.Tool)
		if toolName == "" {
			toolName = "unknown"
		}
		status := strings.TrimSpace(evt.Part.State.Status)
		if status == "" {
			status = "running"
		}
		snippet := compactJSONSnippet(evt.Part.State.Input, maxTraceSnippetLen)
		if snippet != "" {
			return fmt.Sprintf("[TRACE][opencode] tool %s (%s) %s", toolName, status, snippet), "tool: " + toolName, true
		}
		return fmt.Sprintf("[TRACE][opencode] tool %s (%s)", toolName, status), "tool: " + toolName, true
	case "text":
		txt := truncateTraceText(evt.Part.Text, 200)
		return fmt.Sprintf("[TRACE][opencode] %s", txt), "opencode: responding", true
	case "step_finish":
		reason := strings.TrimSpace(evt.Part.Reason)
		if reason == "" {
			reason = "done"
		}
		return fmt.Sprintf("[TRACE][opencode] step finished (%s)", reason), "opencode: " + reason, true
	default:
		if evt.Part.Tool != "" {
			return fmt.Sprintf("[TRACE][opencode] tool %s", evt.Part.Tool), "tool: " + evt.Part.Tool, true
		}
		return fmt.Sprintf("[TRACE][opencode] event=%s", evt.Type), "", true
	}
}

func formatAGYEventLine(line string) (string, string, bool) {
	var evt struct {
		Event   string `json:"event"`
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
		ToolCall struct {
			Name string `json:"name"`
		} `json:"tool_call"`
		Result struct {
			Status   string `json:"status"`
			Response string `json:"response"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(line), &evt) != nil {
		return "", "", false
	}
	eventName := strings.TrimSpace(evt.Event)
	if eventName == "" {
		eventName = strings.TrimSpace(evt.Type)
	}
	if eventName == "" {
		return "", "", false
	}
	switch eventName {
	case "result":
		status := strings.TrimSpace(evt.Result.Status)
		if status == "" {
			status = "done"
		}
		return fmt.Sprintf("[TRACE][agy] result (%s, %d chars)", status, len(evt.Result.Response)), "agy: " + strings.ToLower(status), true
	case "tool_call", "tool_use":
		name := strings.TrimSpace(evt.ToolCall.Name)
		if name == "" {
			name = "tool"
		}
		return fmt.Sprintf("[TRACE][agy] tool %s", name), "tool: " + name, true
	case "assistant", "message", "thought", "thinking":
		txt := truncateTraceText(evt.Message.Content, 180)
		if txt != "" {
			return fmt.Sprintf("[TRACE][agy] %s: %s", eventName, txt), "agy: " + eventName, true
		}
		return fmt.Sprintf("[TRACE][agy] %s", eventName), "agy: " + eventName, true
	default:
		return fmt.Sprintf("[TRACE][agy] event=%s", eventName), "", true
	}
}

func compactJSONSnippet(raw json.RawMessage, limit int) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return ""
	}
	var compact bytes.Buffer
	if json.Compact(&compact, trimmed) == nil {
		return truncateTraceText(compact.String(), limit)
	}
	return truncateTraceText(string(trimmed), limit)
}

func truncateTraceText(s string, limit int) string {
	cleaned := strings.Join(strings.Fields(s), " ")
	if limit <= 0 {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}
