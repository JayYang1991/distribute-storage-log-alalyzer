package diagnosisclient

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

const (
	RemoteConfigPolicyDisabled = "disabled"
	RemoteConfigPolicySafeOnly = "safe_only"
	RemoteConfigPolicyFull     = "full"
)

var sensitiveEnvTokens = []string{
	"KEY",
	"TOKEN",
	"SECRET",
	"PASS",
	"PWD",
	"AUTH",
	"CRED",
	"COOKIE",
	"PRIVATE",
}

func normalizeRemoteConfigPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case RemoteConfigPolicyDisabled:
		return RemoteConfigPolicyDisabled
	case RemoteConfigPolicyFull:
		return RemoteConfigPolicyFull
	case RemoteConfigPolicySafeOnly, "":
		return RemoteConfigPolicySafeOnly
	default:
		return RemoteConfigPolicySafeOnly
	}
}

func isSensitiveEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	for _, marker := range sensitiveEnvTokens {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

func executorConfigHash(e Executor) string {
	type canonicalEnv struct {
		K string `json:"k"`
		V string `json:"v"`
	}
	type canonicalExecutor struct {
		ID                      string                              `json:"id"`
		Name                    string                              `json:"name"`
		Kind                    string                              `json:"kind"`
		Preset                  string                              `json:"preset,omitempty"`
		Protocol                string                              `json:"protocol,omitempty"`
		SandboxMode             string                              `json:"sandbox_mode,omitempty"`
		Command                 string                              `json:"command,omitempty"`
		InputMode               string                              `json:"input_mode,omitempty"`
		OutputFormat            string                              `json:"output_format,omitempty"`
		ResultField             string                              `json:"result_field,omitempty"`
		DeltaField              string                              `json:"delta_field,omitempty"`
		UsageInputField         string                              `json:"usage_input_field,omitempty"`
		UsageOutputField        string                              `json:"usage_output_field,omitempty"`
		UsageCacheReadField     string                              `json:"usage_cache_read_field,omitempty"`
		CostField               string                              `json:"cost_field,omitempty"`
		TraceFormat             string                              `json:"trace_format,omitempty"`
		TraceTypeField          string                              `json:"trace_type_field,omitempty"`
		TraceToolField          string                              `json:"trace_tool_field,omitempty"`
		TraceTextField          string                              `json:"trace_text_field,omitempty"`
		SessionMode             string                              `json:"session_mode,omitempty"`
		SessionIDField          string                              `json:"session_id_field,omitempty"`
		MCPMode                 string                              `json:"mcp_mode,omitempty"`
		Args                    []string                            `json:"args,omitempty"`
		ResumeArgs              []string                            `json:"resume_args,omitempty"`
		StatelessArgs           []string                            `json:"stateless_args,omitempty"`
		ModelArgs               []string                            `json:"model_args,omitempty"`
		MCPArgs                 []string                            `json:"mcp_args,omitempty"`
		SystemArgs              []string                            `json:"system_args,omitempty"`
		LiveTraceArgs           []string                            `json:"live_trace_args,omitempty"`
		QuietArgs               []string                            `json:"quiet_args,omitempty"`
		CleanupArgs             []string                            `json:"cleanup_args,omitempty"`
		CleanupIgnorePatterns   []string                            `json:"cleanup_ignore_patterns,omitempty"`
		VersionArgs             []string                            `json:"version_args,omitempty"`
		MinVersion              string                              `json:"min_version,omitempty"`
		HealthArgs              []string                            `json:"health_args,omitempty"`
		Capabilities            *model.ExecutorDeclaredCapabilities `json:"capabilities,omitempty"`
		SkillDirs               []string                            `json:"skill_dirs,omitempty"`
		FatalErrorPatterns      []string                            `json:"fatal_error_patterns,omitempty"`
		ContextExceededPatterns []string                            `json:"context_exceeded_patterns,omitempty"`
		Env                     []canonicalEnv                      `json:"env,omitempty"`
		Model                   model.AIConfig                      `json:"model,omitempty"`
		APIKeyEnv               string                              `json:"api_key_env,omitempty"`
		ForwardOnly             bool                                `json:"forward_only,omitempty"`
		DisableLiveTrace        bool                                `json:"disable_live_trace,omitempty"`
	}

	keys := make([]string, 0, len(e.Env))
	for k := range e.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	envList := make([]canonicalEnv, 0, len(keys))
	for _, k := range keys {
		envList = append(envList, canonicalEnv{K: k, V: e.Env[k]})
	}

	payload := canonicalExecutor{
		ID:                      e.ID,
		Name:                    e.Name,
		Kind:                    e.Kind,
		Preset:                  e.Preset,
		Protocol:                e.Protocol,
		SandboxMode:             e.SandboxMode,
		Command:                 e.Command,
		InputMode:               e.InputMode,
		OutputFormat:            e.OutputFormat,
		ResultField:             e.ResultField,
		DeltaField:              e.DeltaField,
		UsageInputField:         e.UsageInputField,
		UsageOutputField:        e.UsageOutputField,
		UsageCacheReadField:     e.UsageCacheReadField,
		CostField:               e.CostField,
		TraceFormat:             e.TraceFormat,
		TraceTypeField:          e.TraceTypeField,
		TraceToolField:          e.TraceToolField,
		TraceTextField:          e.TraceTextField,
		SessionMode:             e.SessionMode,
		SessionIDField:          e.SessionIDField,
		MCPMode:                 e.MCPMode,
		Args:                    e.Args,
		ResumeArgs:              e.ResumeArgs,
		StatelessArgs:           e.StatelessArgs,
		ModelArgs:               e.ModelArgs,
		MCPArgs:                 e.MCPArgs,
		SystemArgs:              e.SystemArgs,
		LiveTraceArgs:           e.LiveTraceArgs,
		QuietArgs:               e.QuietArgs,
		CleanupArgs:             e.CleanupArgs,
		CleanupIgnorePatterns:   e.CleanupIgnorePatterns,
		VersionArgs:             e.VersionArgs,
		MinVersion:              e.MinVersion,
		HealthArgs:              e.HealthArgs,
		Capabilities:            e.Capabilities,
		SkillDirs:               e.SkillDirs,
		FatalErrorPatterns:      e.FatalErrorPatterns,
		ContextExceededPatterns: e.ContextExceededPatterns,
		Env:                     envList,
		Model:                   e.Model,
		APIKeyEnv:               e.APIKeyEnv,
		ForwardOnly:             e.ForwardOnly,
		DisableLiveTrace:        e.DisableLiveTrace,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func buildExecutorCommandPreview(e Executor) string {
	kind := strings.ToLower(strings.TrimSpace(e.Kind))
	cmd := strings.TrimSpace(e.Command)
	if cmd == "" {
		cmd = kind
	}
	switch kind {
	case "api":
		if strings.TrimSpace(e.Model.BaseURL) != "" {
			return fmt.Sprintf("POST %s (model=%s)", strings.TrimSpace(e.Model.BaseURL), strings.TrimSpace(e.Model.Model))
		}
		if strings.TrimSpace(e.Model.Model) != "" {
			return fmt.Sprintf("HTTP Model API (model=%s)", strings.TrimSpace(e.Model.Model))
		}
		return "HTTP Model API"
	case "claude":
		args := []string{"-p", "--output-format"}
		if e.DisableLiveTrace {
			args = append(args, "json")
		} else {
			args = append(args, "stream-json", "--verbose")
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		return cmd + " " + strings.Join(args, " ")
	case "opencode":
		logLevel := "INFO"
		if e.DisableLiveTrace {
			logLevel = "ERROR"
		}
		args := []string{"run", "--format", "json", "--print-logs", "--log-level", logLevel}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		return cmd + " " + strings.Join(args, " ")
	case "codex":
		args := []string{"exec", "--json"}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		args = append(args, "-")
		return cmd + " " + strings.Join(args, " ")
	case "agy":
		args := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--print=", "--disable-slash-commands"}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		return cmd + " " + strings.Join(args, " ")
	default:
		eff := resolveCommandExecutor(e)
		previewArgs := insertCommandArgsBeforeTrailingDash(eff.Args, nil)
		if e.DisableLiveTrace {
			previewArgs = insertCommandArgsBeforeTrailingDash(previewArgs, eff.QuietArgs)
		} else {
			previewArgs = insertCommandArgsBeforeTrailingDash(previewArgs, eff.LiveTraceArgs)
		}
		if strings.TrimSpace(e.Model.Model) != "" && len(eff.ModelArgs) > 0 {
			modelArgs := make([]string, len(eff.ModelArgs))
			for i, a := range eff.ModelArgs {
				modelArgs[i] = strings.ReplaceAll(a, "{model}", strings.TrimSpace(e.Model.Model))
			}
			previewArgs = insertCommandArgsBeforeTrailingDash(previewArgs, modelArgs)
		}
		preview := cmd
		if len(previewArgs) > 0 {
			preview += " " + strings.Join(previewArgs, " ")
		}
		var tags []string
		if e.Preset != "" {
			tags = append(tags, "preset="+e.Preset)
		}
		if eff.InputMode != "" {
			tags = append(tags, "input_mode="+eff.InputMode)
		}
		if eff.OutputFormat != "" {
			tags = append(tags, "output="+eff.OutputFormat)
		}
		if eff.TraceFormat != "" {
			tags = append(tags, "trace="+eff.TraceFormat)
		}
		if eff.SessionMode != "" {
			tags = append(tags, "session="+eff.SessionMode)
		}
		if eff.MCPMode != "" {
			tags = append(tags, "mcp="+eff.MCPMode)
		}
		if eff.Protocol != "" {
			tags = append(tags, "protocol="+eff.Protocol)
		}
		if eff.SandboxMode != "" && eff.SandboxMode != "none" {
			tags = append(tags, "sandbox="+eff.SandboxMode)
		}
		if len(tags) > 0 {
			preview += " [" + strings.Join(tags, ", ") + "]"
		}
		return strings.TrimSpace(preview)
	}
}

func buildExecutorConfigSnapshot(e Executor, policy string) *model.ExecutorConfigSnapshot {
	normalizedPolicy := normalizeRemoteConfigPolicy(policy)
	snap := &model.ExecutorConfigSnapshot{
		Command:             e.Command,
		Preset:              e.Preset,
		Protocol:            e.Protocol,
		SandboxMode:         e.SandboxMode,
		InputMode:           e.InputMode,
		OutputFormat:        e.OutputFormat,
		ResultField:         e.ResultField,
		DeltaField:          e.DeltaField,
		UsageInputField:     e.UsageInputField,
		UsageOutputField:    e.UsageOutputField,
		UsageCacheReadField: e.UsageCacheReadField,
		CostField:           e.CostField,
		TraceFormat:         e.TraceFormat,
		TraceTypeField:      e.TraceTypeField,
		TraceToolField:      e.TraceToolField,
		TraceTextField:      e.TraceTextField,
		SessionMode:         e.SessionMode,
		SessionIDField:      e.SessionIDField,
		MCPMode:             e.MCPMode,
		MinVersion:          e.MinVersion,
		Capabilities:        cloneDeclaredCapabilities(e.Capabilities),
		APIKeyEnv:           e.APIKeyEnv,
		ForwardOnly:         e.ForwardOnly,
		DisableLiveTrace:    e.DisableLiveTrace,
		ConfigHash:          executorConfigHash(e),
		RemoteConfigPolicy:  normalizedPolicy,
		CommandPreview:      buildExecutorCommandPreview(e),
	}
	if len(e.Args) > 0 {
		snap.Args = append([]string(nil), e.Args...)
	}
	if len(e.ResumeArgs) > 0 {
		snap.ResumeArgs = append([]string(nil), e.ResumeArgs...)
	}
	if len(e.StatelessArgs) > 0 {
		snap.StatelessArgs = append([]string(nil), e.StatelessArgs...)
	}
	if len(e.ModelArgs) > 0 {
		snap.ModelArgs = append([]string(nil), e.ModelArgs...)
	}
	if len(e.MCPArgs) > 0 {
		snap.MCPArgs = append([]string(nil), e.MCPArgs...)
	}
	if len(e.SystemArgs) > 0 {
		snap.SystemArgs = append([]string(nil), e.SystemArgs...)
	}
	if len(e.LiveTraceArgs) > 0 {
		snap.LiveTraceArgs = append([]string(nil), e.LiveTraceArgs...)
	}
	if len(e.QuietArgs) > 0 {
		snap.QuietArgs = append([]string(nil), e.QuietArgs...)
	}
	if len(e.CleanupArgs) > 0 {
		snap.CleanupArgs = append([]string(nil), e.CleanupArgs...)
	}
	if len(e.CleanupIgnorePatterns) > 0 {
		snap.CleanupIgnorePatterns = append([]string(nil), e.CleanupIgnorePatterns...)
	}
	if len(e.VersionArgs) > 0 {
		snap.VersionArgs = append([]string(nil), e.VersionArgs...)
	}
	if len(e.HealthArgs) > 0 {
		snap.HealthArgs = append([]string(nil), e.HealthArgs...)
	}
	if len(e.SkillDirs) > 0 {
		snap.SkillDirs = append([]string(nil), e.SkillDirs...)
	}
	if len(e.FatalErrorPatterns) > 0 {
		snap.FatalErrorPatterns = append([]string(nil), e.FatalErrorPatterns...)
	}
	if len(e.ContextExceededPatterns) > 0 {
		snap.ContextExceededPatterns = append([]string(nil), e.ContextExceededPatterns...)
	}
	if len(e.Env) > 0 {
		keys := make([]string, 0, len(e.Env))
		for k := range e.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		snap.Env = make([]model.ExecutorEnvEntry, 0, len(keys))
		for _, k := range keys {
			redacted := isSensitiveEnvKey(k)
			val := e.Env[k]
			if redacted {
				val = ""
			}
			snap.Env = append(snap.Env, model.ExecutorEnvEntry{
				Key:      k,
				Value:    val,
				Redacted: redacted,
			})
		}
	}
	if e.Kind == "api" || e.Model.Provider != "" || e.Model.BaseURL != "" || e.Model.Model != "" || e.Model.MaxTokens > 0 || e.Model.APIKey != "" {
		snap.Model = &model.ExecutorModelSnapshot{
			Provider:  e.Model.Provider,
			BaseURL:   e.Model.BaseURL,
			Model:     e.Model.Model,
			MaxTokens: e.Model.MaxTokens,
			HasAPIKey: strings.TrimSpace(e.Model.APIKey) != "",
		}
	}
	return snap
}

var dangerousEnvKeys = map[string]bool{
	"PATH":                  true,
	"LD_PRELOAD":            true,
	"LD_LIBRARY_PATH":       true,
	"DYLD_INSERT_LIBRARIES": true,
	"DYLD_LIBRARY_PATH":     true,
	"BASH_ENV":              true,
	"ENV":                   true,
	"NODE_OPTIONS":          true,
	"PYTHONSTARTUP":         true,
	"PYTHONPATH":            true,
	"PERL5OPT":              true,
	"RUBYOPT":               true,
	"GCONV_PATH":            true,
	"IFS":                   true,
}

var genericShellExecutables = map[string]bool{
	"sh":             true,
	"bash":           true,
	"zsh":            true,
	"dash":           true,
	"ash":            true,
	"fish":           true,
	"ksh":            true,
	"csh":            true,
	"cmd":            true,
	"cmd.exe":        true,
	"powershell":     true,
	"powershell.exe": true,
	"pwsh":           true,
	"pwsh.exe":       true,
}

func isDangerousEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	return dangerousEnvKeys[upper]
}

func isGenericShellCommand(command string) bool {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(trimmed, "\\", "/")))
	return genericShellExecutables[base]
}

func cloneExecutor(e Executor) Executor {
	copyExec := e
	if len(e.Args) > 0 {
		copyExec.Args = append([]string(nil), e.Args...)
	}
	if len(e.ResumeArgs) > 0 {
		copyExec.ResumeArgs = append([]string(nil), e.ResumeArgs...)
	}
	if len(e.StatelessArgs) > 0 {
		copyExec.StatelessArgs = append([]string(nil), e.StatelessArgs...)
	}
	if len(e.ModelArgs) > 0 {
		copyExec.ModelArgs = append([]string(nil), e.ModelArgs...)
	}
	if len(e.MCPArgs) > 0 {
		copyExec.MCPArgs = append([]string(nil), e.MCPArgs...)
	}
	if len(e.SystemArgs) > 0 {
		copyExec.SystemArgs = append([]string(nil), e.SystemArgs...)
	}
	if len(e.LiveTraceArgs) > 0 {
		copyExec.LiveTraceArgs = append([]string(nil), e.LiveTraceArgs...)
	}
	if len(e.QuietArgs) > 0 {
		copyExec.QuietArgs = append([]string(nil), e.QuietArgs...)
	}
	if len(e.CleanupArgs) > 0 {
		copyExec.CleanupArgs = append([]string(nil), e.CleanupArgs...)
	}
	if len(e.CleanupIgnorePatterns) > 0 {
		copyExec.CleanupIgnorePatterns = append([]string(nil), e.CleanupIgnorePatterns...)
	}
	if len(e.VersionArgs) > 0 {
		copyExec.VersionArgs = append([]string(nil), e.VersionArgs...)
	}
	if len(e.HealthArgs) > 0 {
		copyExec.HealthArgs = append([]string(nil), e.HealthArgs...)
	}
	if e.Capabilities != nil {
		copyExec.Capabilities = cloneDeclaredCapabilities(e.Capabilities)
	}
	if len(e.SkillDirs) > 0 {
		copyExec.SkillDirs = append([]string(nil), e.SkillDirs...)
	}
	if len(e.FatalErrorPatterns) > 0 {
		copyExec.FatalErrorPatterns = append([]string(nil), e.FatalErrorPatterns...)
	}
	if len(e.ContextExceededPatterns) > 0 {
		copyExec.ContextExceededPatterns = append([]string(nil), e.ContextExceededPatterns...)
	}
	if e.Env != nil {
		copyExec.Env = make(map[string]string, len(e.Env))
		for k, v := range e.Env {
			copyExec.Env[k] = v
		}
	}
	return copyExec
}

func cloneExecutors(items []Executor) []Executor {
	if len(items) == 0 {
		return nil
	}
	out := make([]Executor, len(items))
	for i := range items {
		out[i] = cloneExecutor(items[i])
	}
	return out
}

func applyExecutorConfigPatch(executors []Executor, req model.RuntimeConfigUpdateRequest, policy string) ([]Executor, error) {
	normalizedPolicy := normalizeRemoteConfigPolicy(policy)
	if normalizedPolicy == RemoteConfigPolicyDisabled {
		return nil, fmt.Errorf("宿主机配置策略为 disabled，禁止远程修改执行器配置")
	}

	idx := -1
	for i := range executors {
		if executors[i].ID == req.ExecutorID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("未找到目标执行器: %s", req.ExecutorID)
	}

	updated := cloneExecutors(executors)
	target := &updated[idx]

	if req.BaseConfigHash != "" {
		currentHash := executorConfigHash(*target)
		if req.BaseConfigHash != currentHash {
			return nil, fmt.Errorf("配置已被本地或其它管理员修改 (config_hash mismatch: expected=%s, actual=%s)，请刷新后重试", req.BaseConfigHash, currentHash)
		}
	}

	patch := req.Patch
	if normalizedPolicy == RemoteConfigPolicySafeOnly {
		if patch.SandboxMode != nil && sandboxModeRank(*patch.SandboxMode) < sandboxModeRank(target.SandboxMode) {
			return nil, fmt.Errorf("安全策略 safe_only 不允许远程降级 sandbox_mode 沙箱隔离级别")
		}
		if patch.Command != nil && strings.TrimSpace(*patch.Command) != strings.TrimSpace(target.Command) {
			return nil, fmt.Errorf("安全策略 safe_only 不允许远程修改 command 可执行文件路径")
		}
		hasShellArgPatch := patch.Args != nil || patch.ResumeArgs != nil || patch.StatelessArgs != nil ||
			patch.ModelArgs != nil || patch.MCPArgs != nil || patch.SystemArgs != nil ||
			patch.LiveTraceArgs != nil || patch.QuietArgs != nil ||
			patch.CleanupArgs != nil || patch.VersionArgs != nil || patch.HealthArgs != nil
		if hasShellArgPatch && target.Kind == "command" {
			effectiveCmd := target.Command
			if effectiveCmd == "" {
				effectiveCmd = target.Kind
			}
			if isGenericShellCommand(effectiveCmd) {
				return nil, fmt.Errorf("安全策略 safe_only 禁止远程修改通用 Shell (%s) 执行器的启动参数，防任意脚本注入", effectiveCmd)
			}
		}
		if patch.Env != nil {
			for k := range patch.Env.Set {
				if isDangerousEnvKey(k) {
					return nil, fmt.Errorf("安全策略 safe_only 禁止远程设置敏感/劫持类环境变量: %s", k)
				}
			}
			for _, k := range patch.Env.Delete {
				if isDangerousEnvKey(k) {
					return nil, fmt.Errorf("安全策略 safe_only 禁止远程删除系统受保护环境变量: %s", k)
				}
			}
		}
	}

	hasCmdOnlyPatch := patch.Args != nil || patch.ResumeArgs != nil || patch.Preset != nil ||
		patch.Protocol != nil || patch.SandboxMode != nil ||
		patch.StatelessArgs != nil || patch.ModelArgs != nil || patch.MCPArgs != nil ||
		patch.SystemArgs != nil || patch.LiveTraceArgs != nil || patch.QuietArgs != nil ||
		patch.CleanupArgs != nil || patch.CleanupIgnorePatterns != nil || patch.VersionArgs != nil ||
		patch.MinVersion != nil || patch.HealthArgs != nil || patch.Capabilities != nil ||
		patch.OutputFormat != nil || patch.ResultField != nil || patch.DeltaField != nil ||
		patch.UsageInputField != nil || patch.UsageOutputField != nil || patch.UsageCacheReadField != nil ||
		patch.CostField != nil || patch.TraceFormat != nil || patch.TraceTypeField != nil ||
		patch.TraceToolField != nil || patch.TraceTextField != nil ||
		patch.SessionMode != nil || patch.SessionIDField != nil || patch.MCPMode != nil ||
		patch.SkillDirs != nil || patch.FatalErrorPatterns != nil || patch.ContextExceededPatterns != nil
	if hasCmdOnlyPatch && target.Kind != "command" {
		return nil, fmt.Errorf("执行器类型 %q 使用固定内置协议参数，不支持自定义 command 扩展参数", target.Kind)
	}

	if patch.Name != nil {
		trimmed := strings.TrimSpace(*patch.Name)
		if trimmed == "" {
			return nil, fmt.Errorf("执行器名称不能为空")
		}
		target.Name = trimmed
	}
	if patch.Command != nil {
		target.Command = strings.TrimSpace(*patch.Command)
	}
	if patch.InputMode != nil {
		target.InputMode = strings.TrimSpace(*patch.InputMode)
	}
	if patch.Args != nil {
		cleaned := make([]string, 0, len(*patch.Args))
		for _, a := range *patch.Args {
			cleaned = append(cleaned, a)
		}
		target.Args = cleaned
	}
	if patch.ResumeArgs != nil {
		cleaned := make([]string, 0, len(*patch.ResumeArgs))
		for _, a := range *patch.ResumeArgs {
			cleaned = append(cleaned, a)
		}
		target.ResumeArgs = cleaned
	}
	if patch.Preset != nil {
		target.Preset = strings.TrimSpace(*patch.Preset)
	}
	if patch.Protocol != nil {
		target.Protocol = strings.TrimSpace(*patch.Protocol)
	}
	if patch.SandboxMode != nil {
		target.SandboxMode = strings.TrimSpace(*patch.SandboxMode)
	}
	if patch.OutputFormat != nil {
		target.OutputFormat = strings.TrimSpace(*patch.OutputFormat)
	}
	if patch.ResultField != nil {
		target.ResultField = strings.TrimSpace(*patch.ResultField)
	}
	if patch.DeltaField != nil {
		target.DeltaField = strings.TrimSpace(*patch.DeltaField)
	}
	if patch.UsageInputField != nil {
		target.UsageInputField = strings.TrimSpace(*patch.UsageInputField)
	}
	if patch.UsageOutputField != nil {
		target.UsageOutputField = strings.TrimSpace(*patch.UsageOutputField)
	}
	if patch.UsageCacheReadField != nil {
		target.UsageCacheReadField = strings.TrimSpace(*patch.UsageCacheReadField)
	}
	if patch.CostField != nil {
		target.CostField = strings.TrimSpace(*patch.CostField)
	}
	if patch.TraceFormat != nil {
		target.TraceFormat = strings.TrimSpace(*patch.TraceFormat)
	}
	if patch.TraceTypeField != nil {
		target.TraceTypeField = strings.TrimSpace(*patch.TraceTypeField)
	}
	if patch.TraceToolField != nil {
		target.TraceToolField = strings.TrimSpace(*patch.TraceToolField)
	}
	if patch.TraceTextField != nil {
		target.TraceTextField = strings.TrimSpace(*patch.TraceTextField)
	}
	if patch.SessionMode != nil {
		target.SessionMode = strings.TrimSpace(*patch.SessionMode)
	}
	if patch.SessionIDField != nil {
		target.SessionIDField = strings.TrimSpace(*patch.SessionIDField)
	}
	if patch.MCPMode != nil {
		target.MCPMode = strings.TrimSpace(*patch.MCPMode)
	}
	if patch.StatelessArgs != nil {
		target.StatelessArgs = append([]string(nil), (*patch.StatelessArgs)...)
	}
	if patch.ModelArgs != nil {
		target.ModelArgs = append([]string(nil), (*patch.ModelArgs)...)
	}
	if patch.MCPArgs != nil {
		target.MCPArgs = append([]string(nil), (*patch.MCPArgs)...)
	}
	if patch.SystemArgs != nil {
		target.SystemArgs = append([]string(nil), (*patch.SystemArgs)...)
	}
	if patch.LiveTraceArgs != nil {
		target.LiveTraceArgs = append([]string(nil), (*patch.LiveTraceArgs)...)
	}
	if patch.QuietArgs != nil {
		target.QuietArgs = append([]string(nil), (*patch.QuietArgs)...)
	}
	if patch.CleanupArgs != nil {
		target.CleanupArgs = append([]string(nil), (*patch.CleanupArgs)...)
	}
	if patch.CleanupIgnorePatterns != nil {
		target.CleanupIgnorePatterns = append([]string(nil), (*patch.CleanupIgnorePatterns)...)
	}
	if patch.VersionArgs != nil {
		target.VersionArgs = append([]string(nil), (*patch.VersionArgs)...)
	}
	if patch.MinVersion != nil {
		target.MinVersion = strings.TrimSpace(*patch.MinVersion)
	}
	if patch.HealthArgs != nil {
		target.HealthArgs = append([]string(nil), (*patch.HealthArgs)...)
	}
	if patch.Capabilities != nil {
		target.Capabilities = cloneDeclaredCapabilities(patch.Capabilities)
	}
	if patch.SkillDirs != nil {
		target.SkillDirs = append([]string(nil), (*patch.SkillDirs)...)
	}
	if patch.FatalErrorPatterns != nil {
		target.FatalErrorPatterns = append([]string(nil), (*patch.FatalErrorPatterns)...)
	}
	if patch.ContextExceededPatterns != nil {
		target.ContextExceededPatterns = append([]string(nil), (*patch.ContextExceededPatterns)...)
	}
	if patch.Model != nil {
		target.Model.Model = strings.TrimSpace(*patch.Model)
	}
	if patch.BaseURL != nil {
		target.Model.BaseURL = strings.TrimSpace(*patch.BaseURL)
	}
	if patch.MaxTokens != nil {
		if *patch.MaxTokens < 0 {
			return nil, fmt.Errorf("max_tokens 不能为负数")
		}
		target.Model.MaxTokens = *patch.MaxTokens
	}
	if patch.ClearAPIKey != nil && *patch.ClearAPIKey {
		target.Model.APIKey = ""
	}
	if patch.APIKey != nil {
		target.Model.APIKey = *patch.APIKey
	}
	if patch.APIKeyEnv != nil {
		target.APIKeyEnv = strings.TrimSpace(*patch.APIKeyEnv)
		if target.APIKeyEnv != "" && target.Model.APIKey == "" {
			target.Model.APIKey = os.Getenv(target.APIKeyEnv)
		}
	}
	if patch.ForwardOnly != nil {
		target.ForwardOnly = *patch.ForwardOnly
	}
	if patch.DisableLiveTrace != nil {
		target.DisableLiveTrace = *patch.DisableLiveTrace
	}
	if patch.Env != nil {
		if target.Env == nil && len(patch.Env.Set) > 0 {
			target.Env = make(map[string]string, len(patch.Env.Set))
		}
		for _, delKey := range patch.Env.Delete {
			delete(target.Env, strings.TrimSpace(delKey))
		}
		for k, v := range patch.Env.Set {
			cleanKey := strings.TrimSpace(k)
			if cleanKey == "" {
				return nil, fmt.Errorf("环境变量名不能为空")
			}
			target.Env[cleanKey] = v
		}
		if len(target.Env) == 0 {
			target.Env = nil
		}
	}

	if err := ValidateExecutors(updated); err != nil {
		return nil, err
	}
	return updated, nil
}
