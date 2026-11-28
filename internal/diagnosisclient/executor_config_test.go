package diagnosisclient

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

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

func strPtr(v string) *string       { return &v }
func boolPtr(v bool) *bool          { return &v }
func slicePtr(v []string) *[]string { return &v }

func TestApplyExecutorConfigPatchPolicies(t *testing.T) {
	baseExecutors := []Executor{
		{
			ID:        "py-tool",
			Name:      "Python Tool",
			Kind:      "command",
			Command:   "/opt/bin/log_analyzer.py",
			InputMode: "stdin",
			Args:      []string{"--fast"},
			Env: map[string]string{
				"LOG_LEVEL":      "info",
				"OPENAI_API_KEY": "sk-keep-me",
			},
			Model: model.AIConfig{
				Model:   "gpt-5-mini",
				BaseURL: "https://llm.internal/v1",
			},
		},
		{
			ID:      "sh-tool",
			Name:    "Shell Tool",
			Kind:    "command",
			Command: "/bin/bash",
			Args:    []string{"-c", "echo hi"},
		},
		{
			ID:   "claude-1",
			Name: "Claude Worker",
			Kind: "claude",
		},
	}

	// 1. disabled policy blocks everything.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "py-tool",
		Patch:      model.RuntimeExecutorConfigPatch{Name: strPtr("Renamed")},
	}, RemoteConfigPolicyDisabled); err == nil {
		t.Fatal("expected disabled policy to reject updates")
	}

	// 2. safe_only allows args/resume_args/input_mode/env/live_trace on non-shell command executor, preserving untouched secret env.
	updated, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "py-tool",
		BaseConfigHash: executorConfigHash(baseExecutors[0]),
		Patch: model.RuntimeExecutorConfigPatch{
			Name:             strPtr("Python Fast Correlator"),
			InputMode:        strPtr("prompt_stdin"),
			Args:             slicePtr([]string{"--stream", "--verbose"}),
			ResumeArgs:       slicePtr([]string{"--resume", "{session_id}"}),
			DisableLiveTrace: boolPtr(true),
			Env: &model.ExecutorEnvPatch{
				Set: map[string]string{"LOG_LEVEL": "debug", "NEW_FLAG": "1"},
			},
		},
	}, RemoteConfigPolicySafeOnly)
	if err != nil {
		t.Fatalf("expected safe_only update to succeed, got: %v", err)
	}
	if updated[0].Name != "Python Fast Correlator" || updated[0].InputMode != "prompt_stdin" || !updated[0].DisableLiveTrace {
		t.Fatalf("unexpected updated fields: %+v", updated[0])
	}
	if len(updated[0].Args) != 2 || updated[0].Args[0] != "--stream" || len(updated[0].ResumeArgs) != 2 {
		t.Fatalf("expected updated args/resume_args, got args=%v resume_args=%v", updated[0].Args, updated[0].ResumeArgs)
	}
	if updated[0].Env["OPENAI_API_KEY"] != "sk-keep-me" || updated[0].Env["LOG_LEVEL"] != "debug" || updated[0].Env["NEW_FLAG"] != "1" {
		t.Fatalf("expected secret env preserved and new env set, got %v", updated[0].Env)
	}

	// 3. safe_only rejects changing command path.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "py-tool",
		Patch:      model.RuntimeExecutorConfigPatch{Command: strPtr("/tmp/evil")},
	}, RemoteConfigPolicySafeOnly); err == nil {
		t.Fatal("expected safe_only to reject command path change")
	}

	// 4. safe_only rejects modifying args of generic shell executable.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "sh-tool",
		Patch:      model.RuntimeExecutorConfigPatch{Args: slicePtr([]string{"-c", "id"})},
	}, RemoteConfigPolicySafeOnly); err == nil {
		t.Fatal("expected safe_only to block generic shell args mutation")
	}

	// 5. safe_only rejects dangerous env hijacking variables.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "py-tool",
		Patch: model.RuntimeExecutorConfigPatch{
			Env: &model.ExecutorEnvPatch{Set: map[string]string{"LD_PRELOAD": "/tmp/hack.so"}},
		},
	}, RemoteConfigPolicySafeOnly); err == nil {
		t.Fatal("expected safe_only to block LD_PRELOAD")
	}

	// 6. full allows changing command path and shell args.
	fullUpdated, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "sh-tool",
		Patch: model.RuntimeExecutorConfigPatch{
			Command: strPtr("/usr/bin/env"),
			Args:    slicePtr([]string{"python3", "worker.py"}),
		},
	}, RemoteConfigPolicyFull)
	if err != nil || fullUpdated[1].Command != "/usr/bin/env" {
		t.Fatalf("expected full policy to allow command+args edit: updated=%+v err=%v", fullUpdated, err)
	}

	// 7. Non-command built-in adapters reject args/resume_args in all policies.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID: "claude-1",
		Patch:      model.RuntimeExecutorConfigPatch{Args: slicePtr([]string{"--dangerously-skip-permissions"})},
	}, RemoteConfigPolicyFull); err == nil {
		t.Fatal("expected claude adapter to reject custom args")
	}

	// 8. Optimistic lock mismatch fails cleanly.
	if _, err := applyExecutorConfigPatch(baseExecutors, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "py-tool",
		BaseConfigHash: "stale-hash-0000",
		Patch:          model.RuntimeExecutorConfigPatch{Name: strPtr("Conflict")},
	}, RemoteConfigPolicySafeOnly); err == nil {
		t.Fatal("expected optimistic lock mismatch error")
	}
}

func TestClientHotReloadConfigUpdate(t *testing.T) {
	var (
		mu        sync.Mutex
		persisted []Executor
		reported  model.RuntimeConfigUpdateResult
		doneCh    = make(chan struct{})
	)
	client := &Client{
		RemoteConfigPolicy: RemoteConfigPolicySafeOnly,
		Executors: []Executor{
			{
				ID:      "cmd-1",
				Name:    "Old Name",
				Kind:    "command",
				Command: "sh",
			},
		},
		OnExecutorsUpdated: func(items []Executor) error {
			mu.Lock()
			persisted = cloneExecutors(items)
			mu.Unlock()
			return nil
		},
	}

	// Call processConfigUpdateRequest directly with a mockable HTTP or observe result before config-report.
	// Here we exercise concurrent Discover reads while swapping config cleanly via OnExecutorsUpdated.
	client.executorsMu.RLock()
	baseHash := executorConfigHash(client.Executors[0])
	client.executorsMu.RUnlock()

	go func() {
		defer close(doneCh)
		for i := 0; i < 20; i++ {
			_ = client.Discover(context.Background())
			time.Sleep(time.Millisecond)
		}
	}()

	req := &model.RuntimeConfigUpdateRequest{
		RequestID:      "cfg-test-1",
		ExecutorID:     "cmd-1",
		BaseConfigHash: baseHash,
		Patch: model.RuntimeExecutorConfigPatch{
			Name:             strPtr("Hot Reloaded Name"),
			DisableLiveTrace: boolPtr(true),
		},
	}

	// ManagerURL is empty so c.call returns fast, while persistence + hot-swap complete cleanly.
	client.processConfigUpdateRequest(context.Background(), req)
	<-doneCh

	mu.Lock()
	defer mu.Unlock()
	if len(persisted) != 1 || persisted[0].Name != "Hot Reloaded Name" || !persisted[0].DisableLiveTrace {
		t.Fatalf("expected persisted hot-reloaded executor, got %+v", persisted)
	}
	got := client.localExecutors()
	if len(got) != 1 || got[0].Name != "Hot Reloaded Name" || !got[0].DisableLiveTrace {
		t.Fatalf("expected live client executors updated, got %+v", got)
	}
	_ = reported
}
