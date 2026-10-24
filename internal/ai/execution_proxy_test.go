package ai

import (
	"context"
	"errors"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestExecutionProxyClient(t *testing.T) {
	cfg := model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "host", ExecutorID: "codex", MaxTokens: 100}
	c := NewClient(cfg)
	c.executionProxy = &executionProxy{complete: func(ctx context.Context, got model.AIConfig, request model.ExecutionModelRequest) (string, TokenUsage, error) {
		if got.RuntimeID != "host" || request.System != "system" || request.Prompt != "dynamic" || request.MaxTokens != 2048 {
			t.Fatalf("wrong proxy input: %+v %+v", got, request)
		}
		return "answer", TokenUsage{TotalTokens: 10}, nil
	}}
	text := ""
	first := false
	out, err := c.StreamChatWithOutcome(context.Background(), "fallback", AssemblyResult{StaticSystemPrompt: "system", DynamicUserPrompt: "dynamic"}, func(chunk string) error { text += chunk; return nil }, StreamOptions{MaxTokens: 2048, OnFirstToken: func() { first = true }})
	if err != nil || !out.Completed || text != "answer" || !first || c.GetLastUsage().TotalTokens != 10 {
		t.Fatalf("proxy result: %+v %v", out, err)
	}
	c.executionProxy.complete = func(context.Context, model.AIConfig, model.ExecutionModelRequest) (string, TokenUsage, error) {
		return "partial", TokenUsage{}, errors.New("client failed")
	}
	out, err = c.StreamChatWithOutcome(context.Background(), "prompt", AssemblyResult{}, func(string) error { t.Fatal("failed response emitted"); return nil })
	if err == nil || out.Completed {
		t.Fatal("failed response accepted")
	}
}

func TestExecutionProxyCacheIdentity(t *testing.T) {
	params := SingleFileInferenceCacheParams{Provider: model.AIProviderExecutionClient, RuntimeID: "host-a", ExecutorID: "codex"}
	first := BuildSingleFileInferenceCacheKey(params)
	params.RuntimeID = "host-b"
	second := BuildSingleFileInferenceCacheKey(params)
	params.ExecutorID = "claude"
	if first == second || second == BuildSingleFileInferenceCacheKey(params) {
		t.Fatal("proxy cache identities collided")
	}
}
