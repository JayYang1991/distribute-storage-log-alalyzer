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
		ID               string         `json:"id"`
		Name             string         `json:"name"`
		Kind             string         `json:"kind"`
		Command          string         `json:"command,omitempty"`
		InputMode        string         `json:"input_mode,omitempty"`
		Args             []string       `json:"args,omitempty"`
		ResumeArgs       []string       `json:"resume_args,omitempty"`
		Env              []canonicalEnv `json:"env,omitempty"`
		Model            model.AIConfig `json:"model,omitempty"`
		APIKeyEnv        string         `json:"api_key_env,omitempty"`
		ForwardOnly      bool           `json:"forward_only,omitempty"`
		DisableLiveTrace bool           `json:"disable_live_trace,omitempty"`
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
		ID:               e.ID,
		Name:             e.Name,
		Kind:             e.Kind,
		Command:          e.Command,
		InputMode:        e.InputMode,
		Args:             e.Args,
		ResumeArgs:       e.ResumeArgs,
		Env:              envList,
		Model:            e.Model,
		APIKeyEnv:        e.APIKeyEnv,
		ForwardOnly:      e.ForwardOnly,
		DisableLiveTrace: e.DisableLiveTrace,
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
		preview := cmd
		if len(e.Args) > 0 {
			preview += " " + strings.Join(e.Args, " ")
		}
		if e.InputMode != "" {
			preview += " [input_mode=" + e.InputMode + "]"
		}
		return strings.TrimSpace(preview)
	}
}

func buildExecutorConfigSnapshot(e Executor, policy string) *model.ExecutorConfigSnapshot {
	normalizedPolicy := normalizeRemoteConfigPolicy(policy)
	snap := &model.ExecutorConfigSnapshot{
		Command:            e.Command,
		InputMode:          e.InputMode,
		APIKeyEnv:          e.APIKeyEnv,
		ForwardOnly:        e.ForwardOnly,
		DisableLiveTrace:   e.DisableLiveTrace,
		ConfigHash:         executorConfigHash(e),
		RemoteConfigPolicy: normalizedPolicy,
		CommandPreview:     buildExecutorCommandPreview(e),
	}
	if len(e.Args) > 0 {
		snap.Args = append([]string(nil), e.Args...)
	}
	if len(e.ResumeArgs) > 0 {
		snap.ResumeArgs = append([]string(nil), e.ResumeArgs...)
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
		if patch.Command != nil && strings.TrimSpace(*patch.Command) != strings.TrimSpace(target.Command) {
			return nil, fmt.Errorf("安全策略 safe_only 不允许远程修改 command 可执行文件路径")
		}
		if (patch.Args != nil || patch.ResumeArgs != nil) && target.Kind == "command" {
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

	if (patch.Args != nil || patch.ResumeArgs != nil) && target.Kind != "command" {
		return nil, fmt.Errorf("执行器类型 %q 使用固定内置协议参数，不支持自定义 args/resume_args", target.Kind)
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
