package diagnosisclient

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
		return cmd + " " + strings.Join(args, " ")
	case "codex":
		args := []string{"exec", "--json"}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		args = append(args, "-")
		return cmd + " " + strings.Join(args, " ")
	case "agy":
		args := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--print=", "--disable-slash-commands"}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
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
