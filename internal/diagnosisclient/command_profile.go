package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var (
	allowedCommandPresets = map[string]bool{
		"":         true,
		"claude":   true,
		"codex":    true,
		"opencode": true,
		"agy":      true,
		"gemini":   true,
		"cursor":   true,
	}
	allowedCommandInputModes = map[string]bool{
		"":                  true,
		"stdin":             true,
		"prompt_stdin":      true,
		"stdin_prompt_only": true,
		"raw_prompt":        true,
		"arg":               true,
		"agy_stream":        true,
	}
	allowedCommandOutputFormats = map[string]bool{
		"":              true,
		"auto":          true,
		"text":          true,
		"json":          true,
		"claude_stream": true,
		"codex_jsonl":   true,
		"opencode_json": true,
		"agy_stream":    true,
	}
	allowedCommandTraceFormats = map[string]bool{
		"":           true,
		"auto":       true,
		"raw":        true,
		"claude":     true,
		"codex":      true,
		"opencode":   true,
		"agy":        true,
		"json_lines": true,
	}
	allowedCommandSessionModes = map[string]bool{
		"":         true,
		"auto":     true,
		"always":   true,
		"capture":  true,
		"disabled": true,
	}
	safeJSONFieldSegment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

func commandPresetProfile(preset string) (Executor, bool) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "claude":
		return Executor{
			InputMode:      "prompt_stdin",
			OutputFormat:   "claude_stream",
			TraceFormat:    "claude",
			SessionMode:    "capture",
			SessionIDField: "session_id",
			SkillDirs:      []string{".claude/skills"},
			VersionArgs:    []string{"--version"},
			Args:           []string{"-p", "--output-format", "stream-json", "--verbose"},
			ResumeArgs:     []string{"-p", "--output-format", "stream-json", "--verbose", "--resume", "{session_id}"},
			StatelessArgs:  []string{"-p", "--output-format", "stream-json", "--verbose", "--no-session-persistence"},
		}, true
	case "codex":
		return Executor{
			InputMode:      "prompt_stdin",
			OutputFormat:   "codex_jsonl",
			TraceFormat:    "codex",
			SessionMode:    "capture",
			SessionIDField: "thread_id",
			SkillDirs:      []string{".agents/skills"},
			VersionArgs:    []string{"--version"},
			Args:           []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "-"},
			ResumeArgs:     []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "resume", "{session_id}", "-"},
			StatelessArgs:  []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "--ephemeral", "-"},
		}, true
	case "opencode":
		return Executor{
			InputMode:          "prompt_stdin",
			OutputFormat:       "opencode_json",
			TraceFormat:        "opencode",
			SessionMode:        "capture",
			SessionIDField:     "sessionID",
			SkillDirs:          []string{".opencode/skills"},
			VersionArgs:        []string{"--version"},
			Args:               []string{"run", "--format", "json", "--print-logs", "--log-level", "INFO"},
			ResumeArgs:         []string{"run", "--format", "json", "--print-logs", "--log-level", "INFO", "--session", "{session_id}"},
			CleanupArgs:        []string{"session", "delete", "{session_id}"},
			FatalErrorPatterns: []string{"free usage limit reached"},
		}, true
	case "agy":
		return Executor{
			InputMode:    "agy_stream",
			OutputFormat: "agy_stream",
			TraceFormat:  "agy",
			SessionMode:  "disabled",
			SkillDirs:    []string{"none"},
		}, true
	case "gemini":
		return Executor{
			InputMode:    "prompt_stdin",
			OutputFormat: "auto",
			TraceFormat:  "json_lines",
			SessionMode:  "auto",
			SkillDirs:    []string{".gemini/skills"},
			VersionArgs:  []string{"--version"},
		}, true
	case "cursor":
		return Executor{
			InputMode:    "prompt_stdin",
			OutputFormat: "auto",
			TraceFormat:  "json_lines",
			SessionMode:  "auto",
			SkillDirs:    []string{".cursor/skills"},
			VersionArgs:  []string{"--version"},
		}, true
	default:
		return Executor{}, false
	}
}

// resolveCommandExecutor overlays non-empty preset defaults onto a "command"
// executor without overriding any field explicitly configured by the user.
func resolveCommandExecutor(e Executor) Executor {
	if e.Kind != "command" {
		return e
	}
	eff := cloneExecutor(e)
	preset, ok := commandPresetProfile(eff.Preset)
	if !ok {
		return eff
	}
	if strings.TrimSpace(eff.InputMode) == "" {
		eff.InputMode = preset.InputMode
	}
	if strings.TrimSpace(eff.OutputFormat) == "" {
		eff.OutputFormat = preset.OutputFormat
	}
	if strings.TrimSpace(eff.TraceFormat) == "" {
		eff.TraceFormat = preset.TraceFormat
	}
	if strings.TrimSpace(eff.SessionMode) == "" {
		eff.SessionMode = preset.SessionMode
	}
	if strings.TrimSpace(eff.SessionIDField) == "" {
		eff.SessionIDField = preset.SessionIDField
	}
	if len(eff.Args) == 0 && len(preset.Args) > 0 {
		eff.Args = append([]string(nil), preset.Args...)
	}
	if len(eff.ResumeArgs) == 0 && len(preset.ResumeArgs) > 0 {
		eff.ResumeArgs = append([]string(nil), preset.ResumeArgs...)
	}
	if len(eff.StatelessArgs) == 0 && len(preset.StatelessArgs) > 0 {
		eff.StatelessArgs = append([]string(nil), preset.StatelessArgs...)
	}
	if len(eff.CleanupArgs) == 0 && len(preset.CleanupArgs) > 0 {
		eff.CleanupArgs = append([]string(nil), preset.CleanupArgs...)
	}
	if len(eff.VersionArgs) == 0 && len(preset.VersionArgs) > 0 {
		eff.VersionArgs = append([]string(nil), preset.VersionArgs...)
	}
	if len(eff.SkillDirs) == 0 && len(preset.SkillDirs) > 0 {
		eff.SkillDirs = append([]string(nil), preset.SkillDirs...)
	}
	if len(eff.FatalErrorPatterns) == 0 && len(preset.FatalErrorPatterns) > 0 {
		eff.FatalErrorPatterns = append([]string(nil), preset.FatalErrorPatterns...)
	}
	return eff
}

func hasCommandOnlyExtensions(e Executor) bool {
	return strings.TrimSpace(e.Preset) != "" ||
		len(e.StatelessArgs) > 0 ||
		len(e.CleanupArgs) > 0 ||
		len(e.VersionArgs) > 0 ||
		strings.TrimSpace(e.OutputFormat) != "" ||
		strings.TrimSpace(e.ResultField) != "" ||
		strings.TrimSpace(e.TraceFormat) != "" ||
		strings.TrimSpace(e.SessionMode) != "" ||
		strings.TrimSpace(e.SessionIDField) != "" ||
		len(e.SkillDirs) > 0 ||
		len(e.FatalErrorPatterns) > 0
}

func validateSafeFieldPath(name, path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil
	}
	if len(trimmed) > 128 {
		return fmt.Errorf("%s exceeds 128 characters", name)
	}
	for _, seg := range strings.Split(trimmed, ".") {
		if !safeJSONFieldSegment.MatchString(seg) {
			return fmt.Errorf("invalid %s segment %q", name, seg)
		}
	}
	return nil
}

func validateSkillDirs(dirs []string) error {
	if len(dirs) > 8 {
		return fmt.Errorf("skill_dirs supports at most 8 entries")
	}
	if len(dirs) == 1 && strings.EqualFold(strings.TrimSpace(dirs[0]), "none") {
		return nil
	}
	for _, raw := range dirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return fmt.Errorf("skill_dirs entries must not be empty")
		}
		if strings.EqualFold(trimmed, "none") {
			return fmt.Errorf("skill_dirs value \"none\" must be the only entry")
		}
		norm := strings.ReplaceAll(trimmed, "\\", "/")
		if strings.HasPrefix(norm, "/") || filepath.IsAbs(trimmed) || (len(norm) >= 2 && norm[1] == ':') {
			return fmt.Errorf("skill_dirs entry %q must be a workspace-relative path", raw)
		}
		for _, seg := range strings.Split(norm, "/") {
			if seg == ".." {
				return fmt.Errorf("skill_dirs entry %q must not contain '..'", raw)
			}
		}
	}
	return nil
}

func validateCommandExtensions(e Executor) error {
	if e.Kind != "command" {
		if hasCommandOnlyExtensions(e) {
			return fmt.Errorf("command extension fields are only supported for kind \"command\"")
		}
		return nil
	}
	preset := strings.ToLower(strings.TrimSpace(e.Preset))
	if !allowedCommandPresets[preset] {
		return fmt.Errorf("unknown command preset %q", e.Preset)
	}
	im := strings.ToLower(strings.TrimSpace(e.InputMode))
	if !allowedCommandInputModes[im] {
		return fmt.Errorf("unknown command input_mode %q", e.InputMode)
	}
	of := strings.ToLower(strings.TrimSpace(e.OutputFormat))
	if !allowedCommandOutputFormats[of] {
		return fmt.Errorf("unknown command output_format %q", e.OutputFormat)
	}
	tf := strings.ToLower(strings.TrimSpace(e.TraceFormat))
	if !allowedCommandTraceFormats[tf] {
		return fmt.Errorf("unknown command trace_format %q", e.TraceFormat)
	}
	sm := strings.ToLower(strings.TrimSpace(e.SessionMode))
	if !allowedCommandSessionModes[sm] {
		return fmt.Errorf("unknown command session_mode %q", e.SessionMode)
	}
	if err := validateSafeFieldPath("result_field", e.ResultField); err != nil {
		return err
	}
	if err := validateSafeFieldPath("session_id_field", e.SessionIDField); err != nil {
		return err
	}
	if err := validateSkillDirs(e.SkillDirs); err != nil {
		return err
	}
	if len(e.FatalErrorPatterns) > 16 {
		return fmt.Errorf("fatal_error_patterns supports at most 16 entries")
	}
	for _, pat := range e.FatalErrorPatterns {
		t := strings.TrimSpace(pat)
		if t == "" || len(t) > 200 {
			return fmt.Errorf("fatal_error_patterns entries must be 1..200 characters")
		}
	}
	return nil
}

// resolveCommandTraceFormat returns the active event tap format for a command
// executor, or "" when raw/disabled (preserving legacy command behavior).
func resolveCommandTraceFormat(eff Executor) string {
	tf := strings.ToLower(strings.TrimSpace(eff.TraceFormat))
	switch tf {
	case "raw":
		return ""
	case "claude", "codex", "opencode", "agy", "json_lines":
		return tf
	case "", "auto":
		switch strings.ToLower(strings.TrimSpace(eff.OutputFormat)) {
		case "claude_stream":
			return "claude"
		case "codex_jsonl":
			return "codex"
		case "opencode_json":
			return "opencode"
		case "agy_stream":
			return "agy"
		default:
			return ""
		}
	default:
		return ""
	}
}

func lookupDotPath(data interface{}, dotPath string) (interface{}, bool) {
	cur := data
	for _, seg := range strings.Split(strings.TrimSpace(dotPath), ".") {
		m, ok := cur.(map[string]interface{})
		if !ok {
			return nil, false
		}
		next, exists := m[seg]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func stringifyExtractedField(val interface{}) (string, bool) {
	if val == nil {
		return "", false
	}
	switch v := val.(type) {
	case string:
		return v, true
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
}

// extractJSONFieldPath extracts a dot-separated field from either NDJSON lines
// (preferring the last matching line) or a single JSON object.
func extractJSONFieldPath(raw []byte, dotPath string) (string, bool) {
	dotPath = strings.TrimSpace(dotPath)
	if dotPath == "" {
		return "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	var lastVal string
	var found bool
	for _, rawLine := range bytes.Split(trimmed, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj interface{}
		if json.Unmarshal(line, &obj) != nil {
			continue
		}
		if v, ok := lookupDotPath(obj, dotPath); ok {
			if s, ok2 := stringifyExtractedField(v); ok2 {
				lastVal = s
				found = true
			}
		}
	}
	if found {
		return lastVal, true
	}
	var full interface{}
	if json.Unmarshal(trimmed, &full) == nil {
		if v, ok := lookupDotPath(full, dotPath); ok {
			return stringifyExtractedField(v)
		}
	}
	return "", false
}

// parseCodexOutput parses Codex JSONL stdout and extracts the final agent_message text.
func parseCodexOutput(raw string) (string, error) {
	answer := ""
	for _, line := range strings.Split(raw, "\n") {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Type == "item.completed" && event.Item.Type == "agent_message" {
			answer = event.Item.Text
		}
	}
	if answer == "" {
		return "", fmt.Errorf("codex produced no final agent message")
	}
	return answer, nil
}

func parseCommandOutput(ctx context.Context, eff Executor, rawBytes []byte) (string, error) {
	if field := strings.TrimSpace(eff.ResultField); field != "" {
		val, ok := extractJSONFieldPath(rawBytes, field)
		if !ok {
			return "", fmt.Errorf("command output did not contain configured result_field %q", field)
		}
		return strings.TrimSpace(val), nil
	}
	format := strings.ToLower(strings.TrimSpace(eff.OutputFormat))
	outStr := strings.TrimSpace(string(rawBytes))
	switch format {
	case "text":
		return outStr, nil
	case "claude_stream":
		return parseClaudeOutput(rawBytes)
	case "codex_jsonl":
		return parseCodexOutput(string(rawBytes))
	case "opencode_json":
		return parseOpenCodeOutput(string(rawBytes))
	case "agy_stream":
		return parseAGYOutput(string(rawBytes))
	case "json":
		if start := strings.Index(outStr, "{"); start >= 0 {
			if end := strings.LastIndex(outStr, "}"); end > start {
				candidate := outStr[start : end+1]
				var check map[string]interface{}
				if json.Unmarshal([]byte(candidate), &check) == nil {
					return candidate, nil
				}
			}
		}
		lines := strings.Split(outStr, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
				var check map[string]interface{}
				if json.Unmarshal([]byte(line), &check) == nil {
					return line, nil
				}
			}
		}
		return "", fmt.Errorf("command produced no valid JSON output")
	default: // "", "auto" — preserve legacy behavior verbatim
		if unwrapped, found, err := unwrapCommandStreamResult(outStr); err != nil {
			return "", err
		} else if found {
			outStr = strings.TrimSpace(unwrapped)
			if meta := getTaskMeta(ctx); meta != nil && meta.Kind == "solo" {
				return outStr, nil
			}
		}
		if proxy, _ := ctx.Value(modelProxyContextKey{}).(bool); proxy {
			return outStr, nil
		}
		if meta := getTaskMeta(ctx); meta != nil && meta.Kind == "solo" {
			return outStr, nil
		}
		if start := strings.Index(outStr, "{"); start >= 0 {
			if end := strings.LastIndex(outStr, "}"); end > start {
				candidate := outStr[start : end+1]
				var check map[string]interface{}
				if json.Unmarshal([]byte(candidate), &check) == nil {
					return candidate, nil
				}
			}
		}
		lines := strings.Split(outStr, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
				var check map[string]interface{}
				if json.Unmarshal([]byte(line), &check) == nil {
					return line, nil
				}
			}
		}
		return outStr, nil
	}
}

type errFatalPatternMatched struct {
	pattern string
}

func (e errFatalPatternMatched) Error() string {
	return fmt.Sprintf("command executor aborted due to fatal error pattern %q", e.pattern)
}

// patternCancelWriter monitors stderr chunks for configured case-insensitive
// fatal error substrings and cancels the subprocess tree promptly.
type patternCancelWriter struct {
	mu       sync.Mutex
	target   io.Writer
	cancel   context.CancelCauseFunc
	patterns []string
	tail     string
	fired    bool
}

func newPatternCancelWriter(target io.Writer, cancel context.CancelCauseFunc, patterns []string) *patternCancelWriter {
	lower := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			lower = append(lower, t)
		}
	}
	return &patternCancelWriter{target: target, cancel: cancel, patterns: lower}
}

func (w *patternCancelWriter) Write(p []byte) (int, error) {
	n, err := w.target.Write(p)
	if len(w.patterns) == 0 || len(p) == 0 {
		return n, err
	}
	w.mu.Lock()
	w.tail += string(p)
	if len(w.tail) > 4096 {
		w.tail = w.tail[len(w.tail)-4096:]
	}
	if !w.fired {
		lowerTail := strings.ToLower(w.tail)
		for _, pat := range w.patterns {
			if strings.Contains(lowerTail, pat) {
				w.fired = true
				matched := pat
				w.mu.Unlock()
				w.cancel(errFatalPatternMatched{pattern: matched})
				return n, err
			}
		}
	}
	w.mu.Unlock()
	return n, err
}
