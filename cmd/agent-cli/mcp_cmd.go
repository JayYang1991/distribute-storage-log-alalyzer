package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"dist-log-analyzer/internal/agentcli"
)

func runMCPCommand(ctx context.Context, args []string, out io.Writer) error {
	return runMCPStdio(ctx, args, os.Stdin, out)
}

func runMCPStdio(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("agent-cli mcp", flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	managerURL := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	apiToken := fs.String("api-token", "", "API bearer token (or DIAGNOSIS_API_TOKEN env)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	base, token, err := resolveSkillManagerAndToken(*configPath, *managerURL, *apiToken)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(base, "/") + "/api/mcp"
	httpClient := &http.Client{Timeout: 120 * time.Second}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var reqMeta struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(line, &reqMeta)

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			writeMCPError(out, reqMeta.ID, -32603, err.Error())
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			writeMCPError(out, reqMeta.ID, -32603, "MCP upstream request failed: "+err.Error())
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			writeMCPError(out, reqMeta.ID, -32603, readErr.Error())
			continue
		}
		// Notifications return 202 Accepted with empty body; do not write stdout.
		if resp.StatusCode == http.StatusAccepted && len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			writeMCPError(out, reqMeta.ID, -32000, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
			continue
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 {
			continue
		}
		_, _ = fmt.Fprintln(out, string(trimmed))
	}
	return scanner.Err()
}

func writeMCPError(out io.Writer, id json.RawMessage, code int, msg string) {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	envelope := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": msg,
		},
	}
	raw, _ := json.Marshal(envelope)
	_, _ = fmt.Fprintln(out, string(raw))
}
