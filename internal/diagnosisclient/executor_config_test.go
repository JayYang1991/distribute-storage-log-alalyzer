package diagnosisclient

import (
	"context"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestBuildExecutorConfigSnapshotRedactionAndHash(t *testing.T) {
	exec := Executor{
		ID:         "custom-py",
		Name:       "Python Correlator",
		Kind:       "command",
		Command:    "/usr/local/bin/log-correlate",
		InputMode:  "stdin",
		Args:       []string{"--fast", "--json"},
		ResumeArgs: []string{"--resume", "{session_id}"},
		Env: map[string]string{
			"OPENAI_API_KEY": "sk-secret-value-123",
			"CUSTOM_TOKEN":   "tok-999",
			"LOG_LEVEL":      "debug",
			"WORKERS":        "4",
		},
		Model: model.AIConfig{
			Provider:  "openai",
			BaseURL:   "https://api.example.com/v1",
			Model:     "gpt-5-mini",
			MaxTokens: 4096,
			APIKey:    "raw-model-api-key",
		},
		APIKeyEnv:        "OPENAI_API_KEY",
		ForwardOnly:      true,
		DisableLiveTrace: false,
	}

	snap := buildExecutorConfigSnapshot(exec, "safe_only")
	if snap == nil {
		t.Fatal("expected non-nil snapshot")
	}
	if snap.ConfigHash == "" || len(snap.ConfigHash) != 16 {
		t.Fatalf("unexpected config hash: %q", snap.ConfigHash)
	}
	if snap.RemoteConfigPolicy != RemoteConfigPolicySafeOnly {
		t.Fatalf("unexpected policy: %q", snap.RemoteConfigPolicy)
	}
	if snap.Model == nil || !snap.Model.HasAPIKey || snap.Model.Model != "gpt-5-mini" {
		t.Fatalf("unexpected model snapshot: %+v", snap.Model)
	}
	if !strings.Contains(snap.CommandPreview, "/usr/local/bin/log-correlate --fast --json") {
		t.Fatalf("unexpected command preview: %q", snap.CommandPreview)
	}

	envMap := make(map[string]model.ExecutorEnvEntry, len(snap.Env))
	for _, entry := range snap.Env {
		envMap[entry.Key] = entry
	}
	if !envMap["OPENAI_API_KEY"].Redacted || envMap["OPENAI_API_KEY"].Value != "" {
		t.Fatalf("expected OPENAI_API_KEY redacted, got %+v", envMap["OPENAI_API_KEY"])
	}
	if !envMap["CUSTOM_TOKEN"].Redacted || envMap["CUSTOM_TOKEN"].Value != "" {
		t.Fatalf("expected CUSTOM_TOKEN redacted, got %+v", envMap["CUSTOM_TOKEN"])
	}
	if envMap["LOG_LEVEL"].Redacted || envMap["LOG_LEVEL"].Value != "debug" {
		t.Fatalf("expected LOG_LEVEL clear value, got %+v", envMap["LOG_LEVEL"])
	}

	// Mutating non-secret fields must change ConfigHash deterministically.
	exec2 := exec
	exec2.DisableLiveTrace = true
	snap2 := buildExecutorConfigSnapshot(exec2, "")
	if snap2.ConfigHash == snap.ConfigHash {
		t.Fatal("expected ConfigHash to change when DisableLiveTrace changes")
	}
	if snap2.RemoteConfigPolicy != RemoteConfigPolicySafeOnly {
		t.Fatalf("expected empty policy to default to safe_only, got %q", snap2.RemoteConfigPolicy)
	}
}

func TestDiscoverIncludesRedactedConfigSnapshot(t *testing.T) {
	c := &Client{
		RemoteConfigPolicy: "full",
		Executors: []Executor{
			{
				ID:      "claude-1",
				Name:    "Claude Worker",
				Kind:    "claude",
				Command: "sh",
				Model: model.AIConfig{
					Model:  "claude-sonnet-4",
					APIKey: "top-secret-key",
				},
			},
			{
				ID:   "api-1",
				Name: "API Worker",
				Kind: "api",
				Model: model.AIConfig{
					BaseURL: "https://llm.internal/v1",
					Model:   "deepseek-chat",
					APIKey:  "api-secret",
				},
			},
		},
	}

	caps := c.Discover(context.Background())
	if len(caps) != 2 {
		t.Fatalf("expected 2 capabilities, got %d", len(caps))
	}
	if caps[0].Config == nil || caps[0].Config.RemoteConfigPolicy != "full" || caps[0].Config.ConfigHash == "" {
		t.Fatalf("missing config snapshot on first capability: %+v", caps[0].Config)
	}
	if !strings.Contains(caps[0].Config.CommandPreview, "--output-format stream-json --verbose") {
		t.Fatalf("expected claude stream-json preview, got %q", caps[0].Config.CommandPreview)
	}
	if caps[1].Config == nil || !caps[1].Config.Model.HasAPIKey {
		t.Fatalf("expected API capability config snapshot with HasAPIKey=true, got %+v", caps[1].Config)
	}
}
