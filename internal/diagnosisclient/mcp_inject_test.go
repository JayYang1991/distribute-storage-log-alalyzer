package diagnosisclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestMaterializeTaskMCPConfigAndProviderBuilders(t *testing.T) {
	wsDir := t.TempDir()
	ws := &TaskWorkspace{RootDir: wsDir, WorkspaceDir: filepath.Join(wsDir, "workspace")}
	if err := os.MkdirAll(ws.WorkspaceDir, 0700); err != nil {
		t.Fatal(err)
	}

	servers := []model.AgentMCPServer{
		{
			Name:      "github",
			Transport: "stdio",
			Command:   "npx",
			Args:      []string{"-y", "@modelcontextprotocol/server-github"},
			Env:       map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "dummy"},
		},
		{
			Name:      "docs",
			Transport: "http",
			URL:       "https://mcp.internal/docs",
			Headers:   map[string]string{"Authorization": "Bearer dlim_abc", "X-Team": "storage"},
		},
		{
			Name:     "off",
			Command:  "disabled-bin",
			Disabled: true,
		},
	}

	mcpFile, active, err := MaterializeTaskMCPConfig(ws, servers)
	if err != nil {
		t.Fatalf("MaterializeTaskMCPConfig failed: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 active servers (disabled filtered), got %d", len(active))
	}
	if filepath.Base(mcpFile) != ".mcp.json" {
		t.Fatalf("expected .mcp.json path, got %q", mcpFile)
	}
	raw, err := os.ReadFile(mcpFile)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCPServers map[string]map[string]interface{} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid .mcp.json: %v", err)
	}
	if len(parsed.MCPServers) != 2 || parsed.MCPServers["github"] == nil || parsed.MCPServers["docs"] == nil || parsed.MCPServers["off"] != nil {
		t.Fatalf("unexpected mcpServers map: %+v", parsed.MCPServers)
	}

	// Codex -c overrides (including HTTP headers)
	codexArgs := codexMCPConfigOverrides(active)
	joined := strings.Join(codexArgs, " ")
	if !strings.Contains(joined, "mcp_servers.github.command=") || !strings.Contains(joined, "mcp_servers.docs.url=") {
		t.Fatalf("unexpected codex overrides: %v", codexArgs)
	}
	if !strings.Contains(joined, `mcp_servers.docs.http_headers.Authorization="Bearer dlim_abc"`) || !strings.Contains(joined, `mcp_servers.docs.http_headers.X-Team="storage"`) {
		t.Fatalf("expected codex HTTP headers overrides, got: %v", codexArgs)
	}

	// OpenCode OPENCODE_CONFIG_CONTENT JSON
	ocJSON := openCodeMCPConfigJSON(active)
	if !strings.Contains(ocJSON, `"github"`) || !strings.Contains(ocJSON, `"local"`) || !strings.Contains(ocJSON, `"remote"`) || !strings.Contains(ocJSON, `"Bearer dlim_abc"`) {
		t.Fatalf("unexpected opencode MCP JSON: %s", ocJSON)
	}
}

func TestCommandExecutorReceivesMCPConfigPlaceholderAndEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	dir := t.TempDir()
	wsDir := filepath.Join(dir, "workspace")
	_ = os.MkdirAll(wsDir, 0700)
	dump := filepath.Join(dir, "mcp-seen.txt")
	script := filepath.Join(dir, "show-mcp.sh")
	body := "#!/bin/sh\nprintf 'ARG=%s\\nENV=%s\\n' \"$1\" \"$TASK_MCP_CONFIG_FILE\" > \"" + dump + "\"\necho ok\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	mcpFile := filepath.Join(wsDir, ".mcp.json")
	_ = os.WriteFile(mcpFile, []byte(`{"mcpServers":{}}`), 0600)

	c := &Client{WorkDir: dir, Token: "tok"}
	ctx := WithTaskMeta(context.Background(), TaskMeta{
		Workspace:     &TaskWorkspace{RootDir: dir, WorkspaceDir: wsDir},
		MCPConfigFile: mcpFile,
	})
	_, err := c.commandCompleteIn(ctx, Executor{
		ID:           "cmd-mcp",
		Kind:         "command",
		Command:      script,
		InputMode:    "arg",
		Args:         []string{"{mcp_config_file}"},
		OutputFormat: "text",
	}, "SYS", "PROMPT", wsDir, nil)
	if err != nil {
		t.Fatalf("commandCompleteIn failed: %v", err)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "ARG="+mcpFile) || !strings.Contains(got, "ENV="+mcpFile) {
		t.Fatalf("expected mcp_config_file placeholder and env passed, got:\n%s", got)
	}
}
