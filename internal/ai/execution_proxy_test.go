package ai

import (
	"context"
	"errors"
	"testing"
	"time"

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

func TestAPIForwardUsesProxyWithoutManagerMetadata(t *testing.T) {
	cfg := model.AIConfig{APIProxy: true, Provider: "openai", BaseURL: "http://unreachable.invalid", Model: "target", APIKey: "secret", RuntimeID: "host", ExecutorID: "api"}
	c := NewClient(cfg)
	c.executionProxy = &executionProxy{complete: func(_ context.Context, _ model.AIConfig, req model.ExecutionModelRequest) (string, TokenUsage, error) {
		if req.Target == nil || req.Target.BaseURL != cfg.BaseURL || req.Target.APIKey != "secret" || req.Target.Model != "target" {
			t.Fatal("forwarding target missing")
		}
		return "answer", TokenUsage{}, nil
	}}
	if c.resolveModelSpec(context.Background()).ContextWindow <= 0 {
		t.Fatal("missing configured/fallback model budget")
	}
	out, err := c.StreamChatWithOutcome(context.Background(), "prompt", AssemblyResult{}, func(string) error { return nil })
	if err != nil || !out.Completed {
		t.Fatalf("forward proxy failed: %+v %v", out, err)
	}
	a := SingleFileInferenceCacheParams{APIProxy: true, Provider: "openai", RuntimeID: "a", ExecutorID: "api"}
	first := BuildSingleFileInferenceCacheKey(a)
	a.RuntimeID = "b"
	if first == BuildSingleFileInferenceCacheKey(a) {
		t.Fatal("forwarding runtimes share cache")
	}
}

func TestAPIForwardMetadataRouteIsolation(t *testing.T) {
	cfg := model.AIConfig{Provider: "openai", BaseURL: "http://localhost:8000/v1", Model: "target"}
	direct := NewClient(cfg).capabilityEntry()
	cfg.APIProxy = true
	cfg.RuntimeID = "a"
	cfg.ExecutorID = "api"
	forward := NewClient(cfg).capabilityEntry()
	cfg.RuntimeID = "b"
	if direct == forward || forward == NewClient(cfg).capabilityEntry() {
		t.Fatal("metadata leaked across direct/forwarded networks")
	}
}

func TestExecutionProxyIncrementalOutcome(t *testing.T) {
	cfg := model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "host", ExecutorID: "api"}
	for _, fail := range []bool{false, true} {
		c := NewClient(cfg)
		first, chunks := 0, 0
		c.executionProxy = &executionProxy{stream: func(ctx context.Context, _ model.AIConfig, _ model.ExecutionModelRequest, emit StreamCallback) (string, TokenUsage, error) {
			if err := emit("a"); err != nil {
				return "a", TokenUsage{}, err
			}
			if first != 1 || chunks != 1 {
				t.Fatal("first token callback delayed")
			}
			if fail {
				return "a", TokenUsage{TotalTokens: 2}, errors.New("broken stream")
			}
			if err := emit("b"); err != nil {
				return "ab", TokenUsage{}, err
			}
			return "ab", TokenUsage{TotalTokens: 3}, nil
		}}
		out, err := c.StreamChatWithOutcome(context.Background(), "prompt", AssemblyResult{}, func(string) error { chunks++; return nil }, StreamOptions{OnFirstToken: func() { first++ }})
		if first != 1 {
			t.Fatal("first-token callback repeated")
		}
		if fail {
			if err == nil || out.Completed || out.Status != "partial" || out.Output != "a" || out.Usage.TotalTokens != 2 {
				t.Fatalf("wrong partial: %+v %v", out, err)
			}
		} else if err != nil || !out.Completed || out.Output != "ab" || chunks != 2 || out.Usage.TotalTokens != 3 {
			t.Fatalf("wrong completion: %+v %v", out, err)
		}
	}
}

func TestExecutionProxyStreamCallbackFailure(t *testing.T) {
	c := NewClient(model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "host", ExecutorID: "api"})
	stopped := errors.New("stop consumer")
	c.executionProxy = &executionProxy{stream: func(ctx context.Context, cfg model.AIConfig, req model.ExecutionModelRequest, emit StreamCallback) (string, TokenUsage, error) {
		return "a", TokenUsage{}, emit("a")
	}}
	out, err := c.StreamChatWithOutcome(context.Background(), "prompt", AssemblyResult{}, func(string) error { return stopped })
	if !errors.Is(err, stopped) || out.Completed || out.Status != "cancelled" || out.Output != "a" {
		t.Fatalf("callback error swallowed: %+v %v", out, err)
	}
}

func TestExecutionProxyStreamDeadlineKeepsPartialUsage(t *testing.T) {
	c := NewClient(model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "host", ExecutorID: "api"})
	c.executionProxy = &executionProxy{stream: func(ctx context.Context, _ model.AIConfig, _ model.ExecutionModelRequest, emit StreamCallback) (string, TokenUsage, error) {
		if err := emit("partial"); err != nil {
			return "", TokenUsage{}, err
		}
		<-ctx.Done()
		return "partial", TokenUsage{TotalTokens: 2}, ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	out, err := c.StreamChatWithOutcome(ctx, "prompt", AssemblyResult{}, func(string) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || out.Completed || out.Output != "partial" || out.Usage.TotalTokens != 2 {
		t.Fatalf("timeout lost partial result: %+v %v", out, err)
	}
}
