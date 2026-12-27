package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// ErrNativeToolsUnsupported indicates the configured model endpoint or proxy
// cannot execute OpenAI-style native tool/function calling.
var ErrNativeToolsUnsupported = errors.New("model endpoint does not support native tool calling")

// ChatToolFunction defines an OpenAI-compatible function tool schema.
type ChatToolFunction struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
}

// ChatToolDefinition wraps a function tool for /chat/completions requests.
type ChatToolDefinition struct {
	Type     string           `json:"type"`
	Function ChatToolFunction `json:"function"`
}

// ChatToolCallFunction holds the invoked function name and JSON arguments string.
type ChatToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatToolCall represents a single tool call returned by an assistant message.
type ChatToolCall struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function ChatToolCallFunction `json:"function"`
}

// ChatMessage represents a message in a multi-turn tool-calling conversation.
type ChatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
	ToolCalls  []ChatToolCall `json:"tool_calls,omitempty"`
}

// ChatToolTurnResponse captures a single non-streaming /chat/completions turn.
type ChatToolTurnResponse struct {
	Content      string         `json:"content"`
	ToolCalls    []ChatToolCall `json:"tool_calls,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
	Usage        TokenUsage     `json:"usage"`
	ModelID      string         `json:"model_id,omitempty"`
}

// ProfileSupportsNativeTools reports whether a model profile explicitly declares
// native tool/function-calling capability and does not route through execution_client.
func ProfileSupportsNativeTools(p model.AIModelProfile) bool {
	if p.APIProxy || p.Provider == model.AIProviderExecutionClient {
		return false
	}
	for _, c := range p.Capabilities {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case "tool_calling", "tools", "function_calling", "fc":
			return true
		}
	}
	return false
}

func isNativeToolsUnsupportedHTTP(statusCode int, body string) bool {
	if statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound && statusCode != http.StatusUnprocessableEntity {
		return false
	}
	low := strings.ToLower(body)
	for _, kw := range []string{"tool_choice", "tools", "function_calling", "functions", "not support", "unsupported", "unknown field"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// CompleteChatWithTools sends a non-streaming OpenAI-compatible chat completion
// request with optional function tool definitions.
func (c *Client) CompleteChatWithTools(ctx context.Context, messages []ChatMessage, tools []ChatToolDefinition, opts ...StreamOptions) (*ChatToolTurnResponse, error) {
	if c.cfg.UsesExecutionProxy() {
		return nil, ErrNativeToolsUnsupported
	}
	baseURL := strings.TrimSpace(c.cfg.BaseURL)
	if baseURL == "" {
		return nil, fmt.Errorf("未配置外部大模型服务地址 (BaseURL)")
	}
	url := strings.TrimRight(baseURL, "/") + "/chat/completions"
	modelName := strings.TrimSpace(c.cfg.Model)
	if modelName == "" {
		modelName = "deepseek-r1:70b"
	}

	c.resolveModelSpec(ctx)
	maxTokens := c.effectiveOutput()
	temp := c.cfg.GetEffectiveTemperature()
	if len(opts) > 0 {
		if opts[0].MaxTokens > 0 {
			maxTokens = opts[0].MaxTokens
		}
		if opts[0].Temperature >= 0 {
			temp = opts[0].Temperature
		}
	}

	payload := map[string]interface{}{
		"model":       modelName,
		"messages":    messages,
		"stream":      false,
		"temperature": temp,
	}
	if maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	}
	if len(tools) > 0 {
		normTools := make([]ChatToolDefinition, len(tools))
		for i, t := range tools {
			if t.Type == "" {
				t.Type = "function"
			}
			normTools[i] = t
		}
		payload["tools"] = normTools
		payload["tool_choice"] = "auto"
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	const maxAttempts = 2
	var resp *http.Response
	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(rawBody))
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("Content-Type", "application/json")
		if c.cfg.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		}
		resp, err = c.httpClient.Do(req)
		if err != nil {
			if attempt+1 < maxAttempts && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return nil, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
				case <-time.After(150 * time.Millisecond):
					continue
				}
			}
			return nil, formatLLMNetworkError(err, c.getTimeoutSec(), 0)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 504)) && attempt+1 < maxAttempts && ctx.Err() == nil {
			_ = resp.Body.Close()
			select {
			case <-ctx.Done():
				return nil, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
			case <-time.After(150 * time.Millisecond):
				continue
			}
		}
		break
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if isNativeToolsUnsupportedHTTP(resp.StatusCode, string(body)) {
			return nil, fmt.Errorf("%w: %s", ErrNativeToolsUnsupported, formatHTTPStatusError(resp.StatusCode, body, modelName))
		}
		return nil, formatHTTPStatusError(resp.StatusCode, body, modelName)
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string         `json:"content"`
				ToolCalls []ChatToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析大模型工具调用响应失败: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		if isNativeToolsUnsupportedHTTP(http.StatusBadRequest, parsed.Error.Message) {
			return nil, fmt.Errorf("%w: %s", ErrNativeToolsUnsupported, parsed.Error.Message)
		}
		return nil, fmt.Errorf("外部大模型接口返回错误: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("外部大模型工具调用响应缺少 choices 字段")
	}

	choice := parsed.Choices[0]
	for i := range choice.Message.ToolCalls {
		if choice.Message.ToolCalls[i].Type == "" {
			choice.Message.ToolCalls[i].Type = "function"
		}
	}
	return &ChatToolTurnResponse{
		Content:      choice.Message.Content,
		ToolCalls:    choice.Message.ToolCalls,
		FinishReason: choice.FinishReason,
		Usage: TokenUsage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		},
		ModelID: c.cfg.ActiveModelID,
	}, nil
}

// CompleteChatWithToolsSelector routes a native tool-calling turn across the
// model router pool with failover on retryable errors.
func (s *Service) CompleteChatWithToolsSelector(ctx context.Context, username string, selector ModelSelector, messages []ChatMessage, tools []ChatToolDefinition) (*ChatToolTurnResponse, model.AIConfig, error) {
	_, baseCfg := s.getClientForUser(username)
	if !baseCfg.Enabled {
		return nil, baseCfg, fmt.Errorf("未启用 AI 模型")
	}
	if selector.EstimatedTokens <= 0 {
		totalBytes := 0
		for _, m := range messages {
			totalBytes += len(m.Content)
		}
		selector.EstimatedTokens = totalBytes / 3
	}

	maxAttempts := 1
	if s.modelRouter != nil && (selector.ModelGroup != "" || len(selector.ModelIDs) > 1) {
		if len(s.modelRouter.FilterCandidates(baseCfg, selector)) > 1 {
			maxAttempts = 2
		}
	}

	var lastErr error
	var finalCfg model.AIConfig
	for attempt := 0; attempt < maxAttempts; attempt++ {
		cfg := cloneAIConfig(baseCfg)
		doneFunc := func(*StreamChatOutcome, error) {}

		if s.modelRouter != nil && (selector.ModelGroup != "" || len(selector.ModelIDs) > 0 || len(cfg.Models) > 1) {
			profile, done, err := s.modelRouter.SelectModelProfile(cfg, selector)
			if err == nil {
				cfg.SetActiveModel(profile.ID)
				doneFunc = done
			} else if selector.ModelGroup != "" || len(selector.ModelIDs) > 0 {
				return nil, cfg, err
			}
		}
		if !cfg.IsConfigured() {
			return nil, cfg, fmt.Errorf("未配置有效的 AI 模型")
		}

		client := s.newClient(cfg)
		var callOpts []StreamOptions
		if selector.Temperature != nil || cfg.MaxTokens > 0 {
			opt := DefaultStreamOptions()
			opt.Temperature = client.cfg.GetEffectiveTemperature()
			if selector.Temperature != nil {
				opt.Temperature = *selector.Temperature
			}
			if cfg.MaxTokens > 0 {
				opt.MaxTokens = client.effectiveOutput()
			}
			callOpts = append(callOpts, opt)
		}
		resp, err := client.CompleteChatWithTools(ctx, messages, tools, callOpts...)
		var outcome *StreamChatOutcome
		if resp != nil {
			outcome = &StreamChatOutcome{Completed: err == nil, Usage: resp.Usage, ModelID: resp.ModelID}
		}
		doneFunc(outcome, err)
		if err == nil {
			return resp, cfg, nil
		}
		lastErr = err
		finalCfg = cfg
		if errors.Is(err, ErrNativeToolsUnsupported) || ctx.Err() != nil {
			break
		}
	}
	return nil, finalCfg, lastErr
}
