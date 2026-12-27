package diagnosisclient

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestModelProxyExtraEnvHelper(t *testing.T) {
	if os.Getenv("GO_MODEL_PROXY_EXTRA_ENV_HELPER") != "1" {
		return
	}
	fmt.Printf("TOKEN=%s|BASE=%s|SHARED=%s|MCPFILE=%s|OC=%s\n",
		os.Getenv("DLA_MCP_TOKEN"),
		os.Getenv("DLA_MCP_URL"),
		os.Getenv("BASE_SHARED"),
		os.Getenv("TASK_MCP_CONFIG_FILE"),
		os.Getenv("OPENCODE_CONFIG_CONTENT"),
	)
	if p := os.Getenv("TASK_MCP_CONFIG_FILE"); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			fmt.Printf("MCPJSON=%s\n", strings.ReplaceAll(string(raw), "\n", " "))
		}
	}
}

func TestModelProxyExtraEnvIsolation(t *testing.T) {
	t.Setenv("GO_MODEL_PROXY_EXTRA_ENV_HELPER", "1")
	dir := t.TempDir()
	c := &Client{
		WorkDir:    dir,
		ManagerURL: "https://mgr.example.internal:8443",
		Executors: []Executor{{
			ID:           "im-cmd",
			Kind:         "command",
			MCPMode:      "opencode_env",
			OutputFormat: "text",
			Command:      os.Args[0],
			Args:         []string{"-test.run=^TestModelProxyExtraEnvHelper$"},
			Env:          map[string]string{"BASE_SHARED": "keep-me"},
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, _, err := c.completeModelProxyStream(ctx, diagnosis.Task{
		Kind:  "model_proxy",
		JobID: "job-1",
		Run:   model.DiagnosisRun{ID: "run-1", StartedAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(30 * time.Second)},
		Agent: model.DiagnosisAgent{ExecutorID: "im-cmd"},
		ModelRequest: &model.ExecutionModelRequest{
			System: "sys",
			Prompt: "hi",
			ExtraEnv: map[string]string{
				"DLA_MCP_TOKEN": "dlim_secret_123",
				"DLA_MCP_URL":   "http://127.0.0.1:8080/api/mcp",
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("completeModelProxyStream failed: %v", err)
	}
	wantURL := "https://mgr.example.internal:8443/api/mcp"
	if !strings.Contains(out, "TOKEN=dlim_secret_123|BASE="+wantURL+"|SHARED=keep-me") {
		t.Fatalf("unexpected helper output: %q", out)
	}
	if !strings.Contains(out, `"dist-log-analyzer"`) || !strings.Contains(out, wantURL) || !strings.Contains(out, "Bearer dlim_secret_123") {
		t.Fatalf("expected materialized .mcp.json and OPENCODE_CONFIG_CONTENT with ephemeral MCP server, got: %q", out)
	}
	// Ensure temp .mcp.json dir was cleaned up on exit.
	if idx := strings.Index(out, "MCPFILE="); idx >= 0 {
		rest := out[idx+len("MCPFILE="):]
		if end := strings.Index(rest, "|"); end >= 0 {
			mcpFile := strings.TrimSpace(rest[:end])
			if mcpFile != "" {
				if _, statErr := os.Stat(mcpFile); !os.IsNotExist(statErr) {
					t.Fatalf("expected ephemeral .mcp.json %s cleaned up, stat err=%v", mcpFile, statErr)
				}
			}
		}
	}
	// Shared executor Env must remain unmutated.
	if _, leaked := c.Executors[0].Env["DLA_MCP_TOKEN"]; leaked {
		t.Fatalf("DLA_MCP_TOKEN leaked into shared Executor.Env: %+v", c.Executors[0].Env)
	}
}

func TestResolveModelProxyMCPURL(t *testing.T) {
	cases := []struct {
		raw, mgr, want string
	}{
		{"http://0.0.0.0:8080/api/mcp", "https://mgr.prod/dla", "https://mgr.prod/dla/api/mcp"},
		{"http://0.0.0.0:8080/api/mcp", "", "http://127.0.0.1:8080/api/mcp"},
		{"http://127.0.0.1:8080/api/mcp", "http://10.0.0.5:8080", "http://10.0.0.5:8080/api/mcp"},
		{"http://127.0.0.1:18080/api/mcp", "http://127.0.0.1:18080", "http://127.0.0.1:18080/api/mcp"},
		{"https://public.example.com/api/mcp", "http://10.0.0.5:8080", "https://public.example.com/api/mcp"},
		{"", "https://mgr.prod", "https://mgr.prod/api/mcp"},
	}
	for _, tc := range cases {
		if got := resolveModelProxyMCPURL(tc.raw, tc.mgr); got != tc.want {
			t.Errorf("resolveModelProxyMCPURL(%q, %q) = %q, want %q", tc.raw, tc.mgr, got, tc.want)
		}
	}
}
