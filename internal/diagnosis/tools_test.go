package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestToolRejectsParametersFromAnotherTool(t *testing.T) {
	var req ToolRequest
	if err := json.Unmarshal([]byte(`{"name":"global_search","pattern":"timeout"}`), &req); err == nil {
		t.Fatal("search silently ignored a different tool's pattern parameter")
	}
}

func TestToolCatalogDiscoveryAndParameterRecovery(t *testing.T) {
	for _, incremental := range []bool{false, true} {
		t.Run(map[bool]string{false: "api", true: "native"}[incremental], func(t *testing.T) {
			calls, toolCalls := 0, 0
			var supplied Task
			supplied.Tools = ToolCatalog()
			complete := func(_ context.Context, system, prompt string) (string, error) {
				calls++
				if calls == 1 {
					if !strings.Contains(prompt, `"name":"find_files"`) || !strings.Contains(prompt, `"file_offset"`) || !strings.Contains(system, "platform JSON tools") {
						t.Fatal("agent did not receive actionable tool contract")
					}
					return `{"tool":{"name":"global_search","keyword":"disk"},"memory":"search"}`, nil
				}
				if calls == 2 {
					if !strings.Contains(prompt, `unknown field "keyword"`) {
						t.Fatal("parameter mistake was silently ignored", prompt)
					}
					return `{"tool":{"name":"global_search","query":"disk"},"memory":"corrected"}`, nil
				}
				if calls == 3 {
					if !strings.Contains(prompt, "tool_help") || !strings.Contains(prompt, "invalid regular expression") {
						t.Fatal("tool failure lacks help", prompt)
					}
					return `{"tool":{"name":"find_files","pattern":"*.log"},"memory":"find first"}`, nil
				}
				return `{"result":{"summary":"insufficient","verdict":"insufficient","memory":"checked","unknowns":["missing evidence"]}}`, nil
			}
			tool := func(_ context.Context, r ToolRequest) (json.RawMessage, error) {
				toolCalls++
				if toolCalls == 1 {
					if r.Name != "global_search" || r.Query != "disk" {
						t.Fatal("wrong recovered call", r)
					}
					return nil, errors.New("invalid regular expression")
				}
				return json.RawMessage(`{"entries":[],"has_more":false}`), nil
			}
			if _, err := execute(context.Background(), supplied, complete, tool, func(string, string, ...string) error { return nil }, incremental); err != nil || calls != 4 || toolCalls != 2 {
				t.Fatal("tool recovery failed", calls, toolCalls, err)
			}
		})
	}
}

func TestUnavailableToolRecoveryIncludesAvailableTools(t *testing.T) {
	var supplied Task
	supplied.Tools = []ToolDefinition{
		{Name: "list_tools", Description: "List tools"},
		{Name: "read_squad_tasks", Description: "Read tasks"},
	}
	calls := 0
	var receivedPrompt string
	complete := func(_ context.Context, system, prompt string) (string, error) {
		calls++
		if calls == 1 {
			return `{"tool":{"name":"global_search","query":"disk"},"memory":"searching"}`, nil
		}
		receivedPrompt = prompt
		return `{"result":{"summary":"delivered","verdict":"supported","memory":"done"}}`, nil
	}
	tool := func(_ context.Context, r ToolRequest) (json.RawMessage, error) {
		return nil, errors.New("manager tool returned HTTP 400: tool unavailable for this squad stage")
	}
	_, err := execute(context.Background(), supplied, complete, tool, func(string, string, ...string) error { return nil }, false)
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}
	if !strings.Contains(receivedPrompt, `"available_tools":["list_tools","read_squad_tasks"]`) {
		t.Fatalf("expected available_tools in recovery prompt, got: %s", receivedPrompt)
	}
	if !strings.Contains(receivedPrompt, `Tool \"global_search\" is not available in this stage`) {
		t.Fatalf("expected tool availability message, got: %s", receivedPrompt)
	}
}
