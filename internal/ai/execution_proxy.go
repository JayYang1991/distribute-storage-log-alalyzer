package ai

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
)

type ExecutionProxyCompletion func(context.Context, model.AIConfig, model.ExecutionModelRequest) (string, TokenUsage, error)

type ExecutionProxyStream func(context.Context, model.AIConfig, model.ExecutionModelRequest, StreamCallback) (string, TokenUsage, error)

type executionProxy struct {
	stream   ExecutionProxyStream
	mu       sync.RWMutex
	complete ExecutionProxyCompletion
}

func (s *Service) SetExecutionProxy(complete ExecutionProxyCompletion) {
	s.executionProxy.mu.Lock()
	defer s.executionProxy.mu.Unlock()
	s.executionProxy.complete = complete
}

func (s *Service) SetExecutionProxyStream(stream ExecutionProxyStream) {
	s.executionProxy.mu.Lock()
	defer s.executionProxy.mu.Unlock()
	s.executionProxy.stream = stream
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
	stream := c.executionProxy.stream
	c.executionProxy.mu.RUnlock()
	if complete == nil && stream == nil {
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
	if c.cfg.ContextWindow > 0 || c.cfg.APIProxy || c.modelSpec().ContextWindow > 0 {
		if err := c.CheckContext(ctx, system, prompt, maxTokens); err != nil {
			return nil, err
		}
	}
	if err := aicontext.ReserveInference(ctx, model.InferenceReservation{ModelID: c.inferenceModelID(), InputTokens: int64(c.EstimateTextTokens(system + prompt)), OutputTokens: int64(c.effectiveOutput()), Estimated: true, Opaque: true}); err != nil {
		return nil, err
	}
	request := model.ExecutionModelRequest{System: system, Prompt: prompt, MaxTokens: maxTokens}
	if c.cfg.APIProxy {
		target := c.cfg.APITarget()
		if err := target.Validate(); err != nil {
			return nil, err
		}
		request.Target = &target
	}
	var emitted strings.Builder
	var first sync.Once
	var callbackErr error
	emit := func(chunk string) error {
		if chunk == "" {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if emitted.Len()+len(chunk) > model.MaxExecutionModelOutputBytes {
			return errors.New("proxy output exceeds limit")
		}
		first.Do(func() {
			if len(opts) > 0 && opts[0].OnFirstToken != nil {
				opts[0].OnFirstToken()
			}
		})
		emitted.WriteString(chunk)
		callbackErr = onChunk(chunk)
		return callbackErr
	}
	var answer string
	var usage TokenUsage
	var err error
	if stream != nil {
		answer, usage, err = stream(ctx, c.cfg, request, emit)
	} else {
		answer, usage, err = complete(ctx, c.cfg, request)
	}
	c.setLastUsage(usage)
	out := &StreamChatOutcome{Status: "failed", FinishReason: "error", Usage: usage, Output: emitted.String()}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if emitted.Len() > 0 {
			out.Status = "partial"
		}
		if callbackErr != nil || ctx.Err() != nil {
			out.Status = "cancelled"
			out.FinishReason = "client_abort"
		}
		return out, err
	}
	if strings.TrimSpace(answer) == "" {
		if emitted.Len() > 0 {
			out.Status = "partial"
		}
		return out, errors.New("执行客户端返回空模型响应")
	}
	if emitted.Len() == 0 {
		if err = emit(answer); err != nil {
			out.Output = emitted.String()
			out.Status = "cancelled"
			out.FinishReason = "client_abort"
			return out, err
		}
	} else if emitted.String() != answer {
		out.Status = "partial"
		return out, errors.New("proxy final text does not match streamed output")
	}
	out.Output, out.Status, out.FinishReason, out.Completed = answer, "completed", "stop", true
	return out, nil
}
