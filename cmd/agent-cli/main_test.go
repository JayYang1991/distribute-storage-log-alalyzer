package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/agentcli"
)

func TestCLIConfigurationLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	ctx := context.Background()
	var out bytes.Buffer
	if err := run(ctx, []string{"init", "--manager-url", "https://example.invalid", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"init", "--config", path}, &out); err == nil {
		t.Fatal("init overwrote existing config")
	}
	if err := run(ctx, []string{"agents", "add", "--config", path, "--id", "api", "--kind", "api", "--base-url", "https://model.invalid", "--model", "test"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"agents", "remove", "--config", path, "--id", "codex"}, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := agentcli.LoadConfig(path)
	if err != nil || cfg.DefaultExecutor != "api" || len(cfg.Executors) != 1 {
		t.Fatalf("bad configuration: %+v %v", cfg, err)
	}
	t.Setenv("DIAGNOSIS_RUNTIME_TOKEN", "test-token")
	if err = run(ctx, []string{"check", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if err = run(ctx, []string{"agents", "list", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"available":true`) {
		t.Fatal("API executor not discoverable")
	}
	if err = run(ctx, []string{"agents", "add", "--config", path, "--id", "opencode", "--kind", "opencode", "--command", "opencode", "--model", "provider/test"}, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err = agentcli.LoadConfig(path)
	if err != nil || len(cfg.Executors) != 2 || cfg.Executors[1].Model.Model != "provider/test" {
		t.Fatalf("OpenCode config not saved: %+v %v", cfg, err)
	}
}
