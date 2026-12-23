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

	"dist-log-analyzer/internal/model"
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
	allowedCommandMCPModes = map[string]bool{
		"":                 true,
		"none":             true,
		"file_json":        true,
		"codex_toml_flags": true,
		"opencode_env":     true,
	}
	allowedCommandProtocols = map[string]bool{
		"":             true,
		"oneshot":      true,
		"stdio_rpc_v1": true,
	}
	allowedCommandSandboxModes = map[string]bool{
		"":                    true,
		"none":                true,
		"workspace_ro_inputs": true,
		"workspace_strict":    true,
	}
	safeJSONFieldSegment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
)

func sandboxModeRank(mode string) int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "workspace_strict":
		return 2
	case "workspace_ro_inputs":
		return 1
	default:
		return 0
	}
}

func commandPresetProfile(preset string) (Executor, bool) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "claude":
		return Executor{
			InputMode:      "prompt_stdin",
			OutputFormat:   "claude_stream",
			TraceFormat:    "claude",
			SessionMode:    "capture",
			SessionIDField: "session_id",
			MCPMode:        "file_json",
			SkillDirs:      []string{".claude/skills"},
			VersionArgs:    []string{"--version"},
			Args:           []string{"-p"},
			ResumeArgs:     []string{"-p", "--resume", "{session_id}"},
			StatelessArgs:  []string{"-p", "--no-session-persistence"},
			ModelArgs:      []string{"--model", "{model}"},
			MCPArgs:        []string{"--mcp-config", "{mcp_config_file}"},
			LiveTraceArgs:  []string{"--output-format", "stream-json", "--verbose"},
			QuietArgs:      []string{"--output-format", "json"},
		}, true
	case "codex":
		return Executor{
			InputMode:      "prompt_stdin",
			OutputFormat:   "codex_jsonl",
			TraceFormat:    "codex",
			SessionMode:    "capture",
			SessionIDField: "thread_id",
			MCPMode:        "codex_toml_flags",
			SkillDirs:      []string{".agents/skills"},
			VersionArgs:    []string{"--version"},
			Args:           []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "-"},
			ResumeArgs:     []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "resume", "{session_id}", "-"},
			StatelessArgs:  []string{"exec", "--skip-git-repo-check", "--json", "-c", "features.memories=false", "--ephemeral", "-"},
			ModelArgs:      []string{"--model", "{model}"},
		}, true
	case "opencode":
		return Executor{
			InputMode:             "prompt_stdin",
			OutputFormat:          "opencode_json",
			TraceFormat:           "opencode",
			SessionMode:           "capture",
			SessionIDField:        "sessionID",
			MCPMode:               "opencode_env",
			SkillDirs:             []string{".opencode/skills"},
			VersionArgs:           []string{"--version"},
			Args:                  []string{"run", "--format", "json", "--print-logs"},
			ResumeArgs:            []string{"run", "--format", "json", "--print-logs", "--session", "{session_id}"},
			ModelArgs:             []string{"--model", "{model}"},
			LiveTraceArgs:         []string{"--log-level", "INFO"},
			QuietArgs:             []string{"--log-level", "ERROR"},
			CleanupArgs:           []string{"session", "delete", "{session_id}"},
			CleanupIgnorePatterns: []string{"Session not found:"},
			FatalErrorPatterns:    []string{"free usage limit reached"},
		}, true
	case "agy":
		return Executor{
			InputMode:    "agy_stream",
			OutputFormat: "agy_stream",
			TraceFormat:  "agy",
			SessionMode:  "disabled",
			SkillDirs:    []string{"none"},
			Args:         []string{"--input-format", "stream-json", "--output-format", "stream-json", "--print=", "--print-timeout", "{print_timeout_sec}s", "--disable-slash-commands"},
			ModelArgs:    []string{"--model", "{model}"},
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
	if strings.TrimSpace(eff.MCPMode) == "" {
		eff.MCPMode = preset.MCPMode
	}
	if strings.TrimSpace(eff.Protocol) == "" {
		eff.Protocol = preset.Protocol
	}
	if strings.TrimSpace(eff.SandboxMode) == "" {
		eff.SandboxMode = preset.SandboxMode
	}
	if strings.TrimSpace(eff.DeltaField) == "" {
		eff.DeltaField = preset.DeltaField
	}
	if strings.TrimSpace(eff.UsageInputField) == "" {
		eff.UsageInputField = preset.UsageInputField
	}
	if strings.TrimSpace(eff.UsageOutputField) == "" {
		eff.UsageOutputField = preset.UsageOutputField
	}
	if strings.TrimSpace(eff.UsageCacheReadField) == "" {
		eff.UsageCacheReadField = preset.UsageCacheReadField
	}
	if strings.TrimSpace(eff.CostField) == "" {
		eff.CostField = preset.CostField
	}
	if strings.TrimSpace(eff.TraceTypeField) == "" {
		eff.TraceTypeField = preset.TraceTypeField
	}
	if strings.TrimSpace(eff.TraceToolField) == "" {
		eff.TraceToolField = preset.TraceToolField
	}
	if strings.TrimSpace(eff.TraceTextField) == "" {
		eff.TraceTextField = preset.TraceTextField
	}
	if strings.TrimSpace(eff.MinVersion) == "" {
		eff.MinVersion = preset.MinVersion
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
	if len(eff.ModelArgs) == 0 && len(preset.ModelArgs) > 0 {
		eff.ModelArgs = append([]string(nil), preset.ModelArgs...)
	}
	if len(eff.MCPArgs) == 0 && len(preset.MCPArgs) > 0 {
		eff.MCPArgs = append([]string(nil), preset.MCPArgs...)
	}
	if len(eff.SystemArgs) == 0 && len(preset.SystemArgs) > 0 {
		eff.SystemArgs = append([]string(nil), preset.SystemArgs...)
	}
	if len(eff.LiveTraceArgs) == 0 && len(preset.LiveTraceArgs) > 0 {
		eff.LiveTraceArgs = append([]string(nil), preset.LiveTraceArgs...)
	}
	if len(eff.QuietArgs) == 0 && len(preset.QuietArgs) > 0 {
		eff.QuietArgs = append([]string(nil), preset.QuietArgs...)
	}
	if len(eff.CleanupArgs) == 0 && len(preset.CleanupArgs) > 0 {
		eff.CleanupArgs = append([]string(nil), preset.CleanupArgs...)
	}
	if len(eff.CleanupIgnorePatterns) == 0 && len(preset.CleanupIgnorePatterns) > 0 {
		eff.CleanupIgnorePatterns = append([]string(nil), preset.CleanupIgnorePatterns...)
	}
	if len(eff.VersionArgs) == 0 && len(preset.VersionArgs) > 0 {
		eff.VersionArgs = append([]string(nil), preset.VersionArgs...)
	}
	if len(eff.HealthArgs) == 0 && len(preset.HealthArgs) > 0 {
		eff.HealthArgs = append([]string(nil), preset.HealthArgs...)
	}
	if eff.Capabilities == nil && preset.Capabilities != nil {
		eff.Capabilities = cloneDeclaredCapabilities(preset.Capabilities)
	}
	if len(eff.SkillDirs) == 0 && len(preset.SkillDirs) > 0 {
		eff.SkillDirs = append([]string(nil), preset.SkillDirs...)
	}
	if len(eff.FatalErrorPatterns) == 0 && len(preset.FatalErrorPatterns) > 0 {
		eff.FatalErrorPatterns = append([]string(nil), preset.FatalErrorPatterns...)
	}
	if len(eff.ContextExceededPatterns) == 0 && len(preset.ContextExceededPatterns) > 0 {
		eff.ContextExceededPatterns = append([]string(nil), preset.ContextExceededPatterns...)
	}
	return eff
}

func cloneDeclaredCapabilities(src *model.ExecutorDeclaredCapabilities) *model.ExecutorDeclaredCapabilities {
	if src == nil {
		return nil
	}
	out := &model.ExecutorDeclaredCapabilities{ContextWindow: src.ContextWindow}
	if src.SupportsHostShell != nil {
		v := *src.SupportsHostShell
		out.SupportsHostShell = &v
	}
	if src.SupportsMCP != nil {
		v := *src.SupportsMCP
		out.SupportsMCP = &v
	}
	if src.SupportsStream != nil {
		v := *src.SupportsStream
		out.SupportsStream = &v
	}
	return out
}

func hasCommandOnlyExtensions(e Executor) bool {
	return strings.TrimSpace(e.Preset) != "" ||
		strings.TrimSpace(e.Protocol) != "" ||
		strings.TrimSpace(e.SandboxMode) != "" ||
		len(e.StatelessArgs) > 0 ||
		len(e.ModelArgs) > 0 ||
		len(e.MCPArgs) > 0 ||
		len(e.SystemArgs) > 0 ||
		len(e.LiveTraceArgs) > 0 ||
		len(e.QuietArgs) > 0 ||
		len(e.CleanupArgs) > 0 ||
		len(e.CleanupIgnorePatterns) > 0 ||
		len(e.VersionArgs) > 0 ||
		strings.TrimSpace(e.MinVersion) != "" ||
		len(e.HealthArgs) > 0 ||
		e.Capabilities != nil ||
		strings.TrimSpace(e.OutputFormat) != "" ||
		strings.TrimSpace(e.ResultField) != "" ||
		strings.TrimSpace(e.DeltaField) != "" ||
		strings.TrimSpace(e.UsageInputField) != "" ||
		strings.TrimSpace(e.UsageOutputField) != "" ||
		strings.TrimSpace(e.UsageCacheReadField) != "" ||
		strings.TrimSpace(e.CostField) != "" ||
		strings.TrimSpace(e.TraceFormat) != "" ||
		strings.TrimSpace(e.TraceTypeField) != "" ||
		strings.TrimSpace(e.TraceToolField) != "" ||
		strings.TrimSpace(e.TraceTextField) != "" ||
		strings.TrimSpace(e.SessionMode) != "" ||
		strings.TrimSpace(e.SessionIDField) != "" ||
		strings.TrimSpace(e.MCPMode) != "" ||
		len(e.SkillDirs) > 0 ||
		len(e.FatalErrorPatterns) > 0 ||
		len(e.ContextExceededPatterns) > 0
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

func validatePatternList(name string, patterns []string) error {
	if len(patterns) > 16 {
		return fmt.Errorf("%s supports at most 16 entries", name)
	}
	for _, pat := range patterns {
		t := strings.TrimSpace(pat)
		if t == "" || len(t) > 200 {
			return fmt.Errorf("%s entries must be 1..200 characters", name)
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
	mm := strings.ToLower(strings.TrimSpace(e.MCPMode))
	if !allowedCommandMCPModes[mm] {
		return fmt.Errorf("unknown command mcp_mode %q", e.MCPMode)
	}
	proto := strings.ToLower(strings.TrimSpace(e.Protocol))
	if !allowedCommandProtocols[proto] {
		return fmt.Errorf("unknown command protocol %q", e.Protocol)
	}
	sb := strings.ToLower(strings.TrimSpace(e.SandboxMode))
	if !allowedCommandSandboxModes[sb] {
		return fmt.Errorf("unknown command sandbox_mode %q", e.SandboxMode)
	}
	for _, fp := range []struct {
		name string
		val  string
	}{
		{"result_field", e.ResultField},
		{"delta_field", e.DeltaField},
		{"usage_input_field", e.UsageInputField},
		{"usage_output_field", e.UsageOutputField},
		{"usage_cache_read_field", e.UsageCacheReadField},
		{"cost_field", e.CostField},
		{"trace_type_field", e.TraceTypeField},
		{"trace_tool_field", e.TraceToolField},
		{"trace_text_field", e.TraceTextField},
		{"session_id_field", e.SessionIDField},
	} {
		if err := validateSafeFieldPath(fp.name, fp.val); err != nil {
			return err
		}
	}
	if mv := strings.TrimSpace(e.MinVersion); mv != "" && !semverExtractRe.MatchString(mv) {
		return fmt.Errorf("min_version %q must contain a major.minor.patch version", e.MinVersion)
	}
	if e.Capabilities != nil && e.Capabilities.ContextWindow < 0 {
		return fmt.Errorf("capabilities.context_window must not be negative")
	}
	if err := validateSkillDirs(e.SkillDirs); err != nil {
		return err
	}
	if err := validatePatternList("fatal_error_patterns", e.FatalErrorPatterns); err != nil {
		return err
	}
	if err := validatePatternList("cleanup_ignore_patterns", e.CleanupIgnorePatterns); err != nil {
		return err
	}
	if err := validatePatternList("context_exceeded_patterns", e.ContextExceededPatterns); err != nil {
		return err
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

func matchesAnyPattern(text string, patterns []string) (string, bool) {
	if text == "" || len(patterns) == 0 {
		return "", false
	}
	lowerText := strings.ToLower(text)
	for _, pat := range patterns {
		t := strings.ToLower(strings.TrimSpace(pat))
		if t != "" && strings.Contains(lowerText, t) {
			return t, true
		}
	}
	return "", false
}

func isNonRetryableExecutorError(err error) bool {
	if err == nil {
		return false
	}
	if err == errProviderQuota || isRPCNonRetryable(err) {
		return true
	}
	var fatalPat errFatalPatternMatched
	return errAsFatalPattern(err, &fatalPat) || strings.Contains(err.Error(), errProviderQuota.Error())
}

func errAsFatalPattern(err error, target *errFatalPatternMatched) bool {
	type unwrapper interface{ Unwrap() error }
	type multiUnwrapper interface{ Unwrap() []error }
	for err != nil {
		if fp, ok := err.(errFatalPatternMatched); ok {
			*target = fp
			return true
		}
		if mu, ok := err.(multiUnwrapper); ok {
			for _, sub := range mu.Unwrap() {
				if errAsFatalPattern(sub, target) {
					return true
				}
			}
			return false
		}
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func insertCommandArgsBeforeTrailingDash(base, extra []string) []string {
	if len(extra) == 0 {
		return append([]string(nil), base...)
	}
	if len(base) > 0 && base[len(base)-1] == "-" {
		out := make([]string, 0, len(base)+len(extra))
		out = append(out, base[:len(base)-1]...)
		out = append(out, extra...)
		out = append(out, "-")
		return out
	}
	out := make([]string, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

type commandArgOptions struct {
	Model         string
	System        string
	IsResume      bool
	DisableTrace  bool
	MCPConfigFile string
	MCPServers    []model.AgentMCPServer
	Replacer      *strings.Replacer
}

// assembleCommandArgs builds final CLI arguments for a "command" executor by
// conditionally appending live-trace/quiet, model, system, and MCP arguments
// (inserting before a trailing "-" stdin sentinel when present).
func assembleCommandArgs(eff Executor, baseArgs []string, opts commandArgOptions) ([]string, bool) {
	extra := []string{}
	if opts.DisableTrace {
		if len(eff.QuietArgs) > 0 {
			extra = append(extra, eff.QuietArgs...)
		}
	} else if len(eff.LiveTraceArgs) > 0 {
		extra = append(extra, eff.LiveTraceArgs...)
	}
	if strings.TrimSpace(opts.Model) != "" && len(eff.ModelArgs) > 0 {
		extra = append(extra, eff.ModelArgs...)
	}
	if !opts.IsResume && strings.TrimSpace(opts.System) != "" && len(eff.SystemArgs) > 0 {
		extra = append(extra, eff.SystemArgs...)
	}
	mcpMode := strings.ToLower(strings.TrimSpace(eff.MCPMode))
	switch mcpMode {
	case "none":
		// Explicitly disabled.
	case "codex_toml_flags":
		if overrides := codexMCPConfigOverrides(opts.MCPServers); len(overrides) > 0 {
			extra = append(extra, overrides...)
		}
	case "file_json":
		if opts.MCPConfigFile != "" && len(eff.MCPArgs) > 0 {
			extra = append(extra, eff.MCPArgs...)
		}
	case "opencode_env":
		// Handled via OPENCODE_CONFIG_CONTENT environment variable.
	case "":
		if opts.MCPConfigFile != "" && len(eff.MCPArgs) > 0 {
			extra = append(extra, eff.MCPArgs...)
		}
	}
	args := insertCommandArgsBeforeTrailingDash(baseArgs, extra)
	hasPromptArg := false
	for i, arg := range args {
		if strings.Contains(arg, "{prompt}") || strings.Contains(arg, "{prompt_file}") || strings.Contains(arg, "{combined_prompt}") || strings.Contains(arg, "{combined_prompt_file}") {
			hasPromptArg = true
		}
		if opts.Replacer != nil {
			args[i] = opts.Replacer.Replace(arg)
		}
	}
	return args, hasPromptArg
}

type patternCancelGuard struct {
	mu       sync.Mutex
	cancel   context.CancelCauseFunc
	patterns []string
	fired    bool
}

func newPatternCancelGuard(cancel context.CancelCauseFunc, patterns []string) *patternCancelGuard {
	lower := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			lower = append(lower, t)
		}
	}
	return &patternCancelGuard{cancel: cancel, patterns: lower}
}

func (g *patternCancelGuard) check(tail string) {
	if g == nil || len(g.patterns) == 0 || g.cancel == nil {
		return
	}
	g.mu.Lock()
	if g.fired {
		g.mu.Unlock()
		return
	}
	matched, ok := matchesAnyPattern(tail, g.patterns)
	if !ok {
		g.mu.Unlock()
		return
	}
	g.fired = true
	cancel := g.cancel
	g.mu.Unlock()
	cancel(errFatalPatternMatched{pattern: matched})
}

// patternCancelWriter monitors output chunks for configured case-insensitive
// fatal error substrings and cancels the subprocess tree promptly.
type patternCancelWriter struct {
	mu     sync.Mutex
	target io.Writer
	guard  *patternCancelGuard
	tail   string
}

func newPatternCancelWriter(target io.Writer, cancel context.CancelCauseFunc, patterns []string) *patternCancelWriter {
	return &patternCancelWriter{target: target, guard: newPatternCancelGuard(cancel, patterns)}
}

func newSharedPatternCancelWriter(target io.Writer, guard *patternCancelGuard) *patternCancelWriter {
	return &patternCancelWriter{target: target, guard: guard}
}

func (w *patternCancelWriter) Write(p []byte) (int, error) {
	n, err := w.target.Write(p)
	if w.guard == nil || len(w.guard.patterns) == 0 || len(p) == 0 {
		return n, err
	}
	w.mu.Lock()
	w.tail += string(p)
	if len(w.tail) > 4096 {
		w.tail = w.tail[len(w.tail)-4096:]
	}
	tail := w.tail
	w.mu.Unlock()
	w.guard.check(tail)
	return n, err
}
