package ai

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

type ExecutionProxyCompletion func(context.Context, model.AIConfig, model.ExecutionModelRequest) (string, TokenUsage, error)

type executionProxy struct {
	mu       sync.RWMutex
	complete ExecutionProxyCompletion
}

func (s *Service) SetExecutionProxy(complete ExecutionProxyCompletion) {
	s.executionProxy.mu.Lock()
	defer s.executionProxy.mu.Unlock()
	s.executionProxy.complete = complete
}

func (s *Service) newClient(cfg model.AIConfig) *Client {
	c := NewClient(cfg)
	c.executionProxy = s.executionProxy
	return c
}

func (c *Client) streamExecutionProxy(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback, opts ...StreamOptions) (*StreamChatOutcome, error) {
	if !c.cfg.IsConfigured() || c.executionProxy == nil {
		return nil, errors.New("执行客户端代理未配置或当前进程不支持客户端代理")
	}
	c.executionProxy.mu.RLock()
	complete := c.executionProxy.complete
	c.executionProxy.mu.RUnlock()
	if complete == nil {
		return nil, errors.New("执行客户端代理未连接")
	}
	timeout := c.cfg.TimeoutSec
	if timeout <= 0 {
		timeout = 7200
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	system := asm.StaticSystemPrompt
	if system == "" {
		system = asm.SystemPrompt
	}
	if asm.DynamicUserPrompt != "" {
		prompt = asm.DynamicUserPrompt
	}
	maxTokens := c.cfg.MaxTokens
	if len(opts) > 0 && opts[0].MaxTokens > 0 {
		maxTokens = opts[0].MaxTokens
	}
	request := model.ExecutionModelRequest{System: system, Prompt: prompt, MaxTokens: maxTokens}
	if c.cfg.APIProxy {
		target := c.cfg.APITarget()
		if err := target.Validate(); err != nil {
			return nil, err
		}
		request.Target = &target
	}
	answer, usage, err := complete(ctx, c.cfg, request)
	c.setLastUsage(usage)
	out := &StreamChatOutcome{Status: "failed", FinishReason: "error", Usage: usage}
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if strings.TrimSpace(answer) == "" {
		return out, errors.New("执行客户端返回空模型响应")
	}
	if len(opts) > 0 && opts[0].OnFirstToken != nil {
		opts[0].OnFirstToken()
	}
	if err := onChunk(answer); err != nil {
		out.Status = "cancelled"
		out.FinishReason = "client_abort"
		return out, err
	}
	out.Output, out.Status, out.FinishReason, out.Completed = answer, "completed", "stop", true
	return out, nil
}
