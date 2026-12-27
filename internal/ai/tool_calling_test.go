package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestProfileSupportsNativeTools(t *testing.T) {
	if !ProfileSupportsNativeTools(model.AIModelProfile{Provider: "openai", Capabilities: []string{"tool_calling"}}) {
		t.Fatal("expected tool_calling capability to be supported")
	}
	if !ProfileSupportsNativeTools(model.AIModelProfile{Provider: "openai", Capabilities: []string{"FC"}}) {
		t.Fatal("expected FC capability (case-insensitive) to be supported")
	}
	if ProfileSupportsNativeTools(model.AIModelProfile{Provider: "openai"}) {
		t.Fatal("profile without capability should return false")
	}
	if ProfileSupportsNativeTools(model.AIModelProfile{Provider: model.AIProviderExecutionClient, Capabilities: []string{"tool_calling"}}) {
		t.Fatal("execution_client must return false")
	}
	if ProfileSupportsNativeTools(model.AIModelProfile{Provider: "openai", APIProxy: true, Capabilities: []string{"tool_calling"}}) {
		t.Fatal("api_proxy must return false")
	}
}

func TestCompleteChatWithToolsMultiTurnAndSelector(t *testing.T) {
	var turns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req["stream"] != false {
			t.Fatalf("expected stream=false, got %v", req["stream"])
		}
		w.Header().Set("Content-Type", "application/json")
		if turns.Add(1) == 1 {
			if req["tool_choice"] != "auto" {
				t.Fatalf("expected tool_choice=auto, got %v", req["tool_choice"])
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"choices": []map[string]interface{}{{
					"finish_reason": "tool_calls",
					"message": map[string]interface{}{
						"role": "assistant",
						"tool_calls": []map[string]interface{}{{
							"id":   "call_1",
							"type": "function",
							"function": map[string]interface{}{
								"name":      "list_archives",
								"arguments": `{"limit":5}`,
							},
						}},
					},
				}},
				"usage": map[string]int{"prompt_tokens": 20, "completion_tokens": 10, "total_tokens": 30},
			})
			return
		}
		// Turn 2 should contain the tool result message.
		msgs, _ := req["messages"].([]interface{})
		if len(msgs) < 3 {
			t.Fatalf("expected >= 3 messages on turn 2, got %d", len(msgs))
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{
				"finish_reason": "stop",
				"message": map[string]interface{}{
					"role":    "assistant",
					"content": "当前共有 2 个归档包。",
				},
			}},
			"usage": map[string]int{"prompt_tokens": 40, "completion_tokens": 12, "total_tokens": 52},
		})
	}))
	defer srv.Close()

	cfg := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "p-fast",
		Models: []model.AIModelProfile{
			{ID: "p-fast", Name: "Fast", Provider: "openai", BaseURL: srv.URL + "/v1", Model: "gpt-4o-mini", Group: "im-fast", Capabilities: []string{"tool_calling"}},
		},
	}
	svc := &Service{
		cfg:         cfg,
		client:      NewClient(cfg),
		modelRouter: NewModelRouter(),
	}

	tools := []ChatToolDefinition{{
		Type: "function",
		Function: ChatToolFunction{
			Name:        "list_archives",
			Description: "List archives",
			Parameters:  map[string]interface{}{"type": "object", "properties": map[string]interface{}{"limit": map[string]interface{}{"type": "integer"}}},
		},
	}}
	msgs := []ChatMessage{{Role: "user", Content: "有哪些归档？"}}
	turn1, cfg1, err := svc.CompleteChatWithToolsSelector(context.Background(), "", ModelSelector{ModelIDs: []string{"p-fast"}}, msgs, tools)
	if err != nil {
		t.Fatalf("turn 1 failed: %v", err)
	}
	if cfg1.ActiveModelID != "p-fast" || len(turn1.ToolCalls) != 1 || turn1.ToolCalls[0].Function.Name != "list_archives" {
		t.Fatalf("unexpected turn 1: cfg=%s resp=%+v", cfg1.ActiveModelID, turn1)
	}
	msgs = append(msgs,
		ChatMessage{Role: "assistant", ToolCalls: turn1.ToolCalls},
		ChatMessage{Role: "tool", ToolCallID: turn1.ToolCalls[0].ID, Name: "list_archives", Content: `{"count":2}`},
	)
	turn2, _, err := svc.CompleteChatWithToolsSelector(context.Background(), "", ModelSelector{ModelGroup: "im-fast"}, msgs, tools)
	if err != nil {
		t.Fatalf("turn 2 failed: %v", err)
	}
	if !strings.Contains(turn2.Content, "2 个归档") || turn2.Usage.TotalTokens != 52 {
		t.Fatalf("unexpected turn 2: %+v", turn2)
	}
}

func TestCompleteChatWithToolsUnsupportedAndProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"tools parameter is not supported by this model"}}`))
	}))
	defer srv.Close()

	c := NewClient(model.AIConfig{Provider: "openai", BaseURL: srv.URL + "/v1", Model: "legacy-llm"})
	_, err := c.CompleteChatWithTools(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, []ChatToolDefinition{{
		Function: ChatToolFunction{Name: "list_archives"},
	}})
	if !errors.Is(err, ErrNativeToolsUnsupported) {
		t.Fatalf("expected ErrNativeToolsUnsupported, got %v", err)
	}

	proxyClient := NewClient(model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "rt-1", ExecutorID: "opencode"})
	if _, err := proxyClient.CompleteChatWithTools(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, nil); !errors.Is(err, ErrNativeToolsUnsupported) {
		t.Fatalf("expected execution_client to return ErrNativeToolsUnsupported, got %v", err)
	}
}
