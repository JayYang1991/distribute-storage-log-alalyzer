package diagnosisclient

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// MaterializeTaskMCPConfig writes an isolated .mcp.json inside the task
// workspace containing active (non-disabled) MCP servers for the assigned agent.
// It returns the absolute file path, the active server slice, and any error.
func MaterializeTaskMCPConfig(ws *TaskWorkspace, servers []model.AgentMCPServer) (string, []model.AgentMCPServer, error) {
	if len(servers) == 0 {
		return "", nil, nil
	}
	active := make([]model.AgentMCPServer, 0, len(servers))
	for _, s := range servers {
		if s.Disabled {
			continue
		}
		active = append(active, s)
	}
	if len(active) == 0 {
		return "", nil, nil
	}
	if err := diagnosis.ValidateAgentMCPServers(active); err != nil {
		return "", nil, err
	}
	if ws == nil || ws.WorkspaceDir == "" {
		return "", nil, fmt.Errorf("task workspace is required for MCP config materialization")
	}
	mcpServers := make(map[string]map[string]interface{}, len(active))
	for _, s := range active {
		name := strings.TrimSpace(s.Name)
		transport := strings.ToLower(strings.TrimSpace(s.Transport))
		if transport == "" {
			transport = "stdio"
		}
		entry := map[string]interface{}{}
		if transport == "stdio" {
			entry["command"] = strings.TrimSpace(s.Command)
			if len(s.Args) > 0 {
				entry["args"] = append([]string(nil), s.Args...)
			}
			if len(s.Env) > 0 {
				entry["env"] = s.Env
			}
		} else {
			entry["type"] = transport
			entry["url"] = strings.TrimSpace(s.URL)
			if len(s.Headers) > 0 {
				entry["headers"] = s.Headers
			}
		}
		mcpServers[name] = entry
	}
	raw, err := json.MarshalIndent(map[string]interface{}{"mcpServers": mcpServers}, "", "  ")
	if err != nil {
		return "", nil, err
	}
	mcpFile := filepath.Join(ws.WorkspaceDir, ".mcp.json")
	if err := os.WriteFile(mcpFile, raw, 0600); err != nil {
		return "", nil, err
	}
	return mcpFile, active, nil
}

// codexMCPConfigOverrides converts active MCP servers into Codex CLI -c TOML
// override pairs so per-agent MCP tools are injected without touching ~/.codex.
func codexMCPConfigOverrides(servers []model.AgentMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	var out []string
	for _, s := range servers {
		if s.Disabled {
			continue
		}
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		transport := strings.ToLower(strings.TrimSpace(s.Transport))
		if transport == "" {
			transport = "stdio"
		}
		prefix := "mcp_servers." + name
		if transport == "stdio" {
			if cmdRaw, err := json.Marshal(strings.TrimSpace(s.Command)); err == nil {
				out = append(out, "-c", prefix+".command="+string(cmdRaw))
			}
			if len(s.Args) > 0 {
				if argsRaw, err := json.Marshal(s.Args); err == nil {
					out = append(out, "-c", prefix+".args="+string(argsRaw))
				}
			}
			if len(s.Env) > 0 {
				keys := make([]string, 0, len(s.Env))
				for k := range s.Env {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if vRaw, err := json.Marshal(s.Env[k]); err == nil {
						out = append(out, "-c", prefix+".env."+k+"="+string(vRaw))
					}
				}
			}
		} else {
			if urlRaw, err := json.Marshal(strings.TrimSpace(s.URL)); err == nil {
				out = append(out, "-c", prefix+".url="+string(urlRaw))
			}
			if len(s.Headers) > 0 {
				keys := make([]string, 0, len(s.Headers))
				for k := range s.Headers {
					if strings.TrimSpace(k) != "" {
						keys = append(keys, k)
					}
				}
				sort.Strings(keys)
				for _, k := range keys {
					tomlKey := formatCodexTOMLKey(k)
					if vRaw, err := json.Marshal(s.Headers[k]); err == nil {
						out = append(out, "-c", prefix+".http_headers."+tomlKey+"="+string(vRaw))
					}
				}
			}
		}
	}
	return out
}

func formatCodexTOMLKey(key string) string {
	bare := true
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			bare = false
			break
		}
	}
	if bare && key != "" {
		return key
	}
	if q, err := json.Marshal(key); err == nil {
		return string(q)
	}
	return key
}

// openCodeMCPConfigJSON builds an OPENCODE_CONFIG_CONTENT JSON payload declaring
// active MCP servers for the current run.
func openCodeMCPConfigJSON(servers []model.AgentMCPServer) string {
	mcp := make(map[string]map[string]interface{}, len(servers))
	for _, s := range servers {
		if s.Disabled {
			continue
		}
		name := strings.TrimSpace(s.Name)
		if name == "" {
			continue
		}
		transport := strings.ToLower(strings.TrimSpace(s.Transport))
		if transport == "" {
			transport = "stdio"
		}
		if transport == "stdio" {
			cmd := []string{strings.TrimSpace(s.Command)}
			cmd = append(cmd, s.Args...)
			entry := map[string]interface{}{
				"type":    "local",
				"command": cmd,
				"enabled": true,
			}
			if len(s.Env) > 0 {
				entry["environment"] = s.Env
			}
			mcp[name] = entry
		} else {
			entry := map[string]interface{}{
				"type":    "remote",
				"url":     strings.TrimSpace(s.URL),
				"enabled": true,
			}
			if len(s.Headers) > 0 {
				entry["headers"] = s.Headers
			}
			mcp[name] = entry
		}
	}
	if len(mcp) == 0 {
		return ""
	}
	raw, err := json.Marshal(map[string]interface{}{"mcp": mcp})
	if err != nil {
		return ""
	}
	return string(raw)
}
