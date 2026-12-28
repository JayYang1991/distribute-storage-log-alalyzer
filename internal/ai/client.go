package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
)

// StreamCallback 接收大模型流式输出字符片段的回调函数
type StreamCallback func(chunk string) error

// StreamChatOutcome 描述流式对话推理的执行结果、终态类型与资源消耗
type StreamChatOutcome struct {
	ModelName         string     `json:"model_name,omitempty"`
	ModelID           string     `json:"model_id,omitempty"`
	Status            string     `json:"status"` // "completed", "partial", "failed", "cancelled"
	Completed         bool       `json:"completed"`
	FinishReason      string     `json:"finish_reason"` // "stop", "length", "loop", "eof_without_done", "client_abort", "canceled", "error"
	ContinuationCount int        `json:"continuation_count"`
	Warnings          []string   `json:"warnings,omitempty"`
	Usage             TokenUsage `json:"usage"`
	Output            string     `json:"output"`
}

// LLMClient 大模型交互网关接口
type LLMClient interface {
	StreamChat(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback) error
}

// TokenUsage 大模型单次推理 Token 消耗与缓存命中统计
type TokenUsage struct {
	PromptTokens         int `json:"prompt_tokens"`
	CompletionTokens     int `json:"completion_tokens"`
	TotalTokens          int `json:"total_tokens"`
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
}

// Client 统一大模型流式通信客户端
type Client struct {
	executionProxy *executionProxy
	cfg            model.AIConfig
	httpClient     *http.Client
	usageMu        sync.RWMutex
	lastUsage      TokenUsage
}

// GetLastUsage 获取最近一次调用的 Token 消耗与缓存命中详情
func (c *Client) GetLastUsage() TokenUsage {
	c.usageMu.RLock()
	defer c.usageMu.RUnlock()
	return c.lastUsage
}

// setLastUsage 记录 Token 消耗统计
func (c *Client) setLastUsage(u TokenUsage) {
	c.usageMu.Lock()
	c.lastUsage = u
	c.usageMu.Unlock()
}

var (
	sharedTransportsMu sync.Mutex
	sharedTransports   = make(map[time.Duration]*http.Transport)
)

func sharedHTTPTransport(responseHeaderTimeout time.Duration) *http.Transport {
	sharedTransportsMu.Lock()
	defer sharedTransportsMu.Unlock()
	if tr, ok := sharedTransports[responseHeaderTimeout]; ok {
		return tr
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   128,
		IdleConnTimeout:       120 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
	sharedTransports[responseHeaderTimeout] = tr
	return tr
}

// NewClient 实例化 LLMClient
func NewClient(cfg model.AIConfig) *Client {
	cfg = cloneAIConfig(cfg)
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Transport: sharedHTTPTransport(timeout),
			Timeout:   timeout,
		},
	}
}

// NewAPIForwardClient disallows redirects so forwarding credentials stay at the selected target.
func NewAPIForwardClient(cfg model.AIConfig) *Client {
	client := NewClient(cfg)
	client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

// StreamOptions 控制大语言模型流式解码超参数
type StreamOptions struct {
	Temperature      float64
	PresencePenalty  float64
	FrequencyPenalty float64
	MaxTokens        int
	OnFirstToken     func()
}

// DefaultStreamOptions 返回系统默认健康解码配置
func DefaultStreamOptions() StreamOptions {
	return StreamOptions{
		Temperature:      0.35, // 兼顾确定性与发散探索，有效避免 0.2 极端贪心解码引发的自注意力退化
		PresencePenalty:  0.4,  // 适度存在惩罚，鼓励模型转向新的词汇与深度机理
		FrequencyPenalty: 0.4,  // 适度频率惩罚，抑制高频重复 Token
	}
}

// getBaseStreamOptions 读取当前客户端配置的有效采样温度
func (c *Client) getBaseStreamOptions() StreamOptions {
	opts := DefaultStreamOptions()
	opts.Temperature = c.cfg.GetEffectiveTemperature()
	return opts
}

// StreamChat 发起流式对话推理 (直接对接外部大模型，基于 StreamChatWithOutcome 实现兼容)
func (c *Client) StreamChat(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback) error {
	outcome, err := c.StreamChatWithOutcome(ctx, prompt, asm, onChunk)
	if err != nil {
		return err
	}
	if outcome != nil && !outcome.Completed {
		return errors.New("stream chat failed")
	}
	return nil
}

// StreamChatWithOutcome 发起流式对话推理并返回细粒度的终态类型、Token 累积消耗与告警
func (c *Client) streamChatAttempt(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback, opts ...StreamOptions) (*StreamChatOutcome, error) {
	if c.cfg.UsesExecutionProxy() {
		return c.streamExecutionProxy(ctx, prompt, asm, onChunk, opts...)
	}
	baseURL := strings.TrimSpace(c.cfg.BaseURL)
	if baseURL == "" {
		return nil, fmt.Errorf("未配置外部大模型服务地址 (BaseURL)")
	}

	url := strings.TrimRight(baseURL, "/") + "/chat/completions"
	modelName := c.cfg.Model
	if modelName == "" {
		modelName = "deepseek-r1:70b"
	}

	systemPrompt := strings.TrimSpace(asm.StaticSystemPrompt)
	if systemPrompt == "" {
		systemPrompt = strings.TrimSpace(asm.SystemPrompt)
	}
	if systemPrompt == "" {
		systemPrompt = "你是一位专注于企业自研分布式系统故障分析的顶级内核专家与SRE架构师。"
	}

	userPrompt := strings.TrimSpace(asm.DynamicUserPrompt)
	if userPrompt == "" {
		userPrompt = strings.TrimSpace(prompt)
	}

	c.resolveModelSpec(ctx)
	maxTokens := c.effectiveOutput()
	if len(opts) > 0 && opts[0].MaxTokens > 0 {
		maxTokens = opts[0].MaxTokens
	}

	messages := []map[string]string{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userPrompt},
	}

	maxContinuations := 2
	var accumulatedOutput strings.Builder
	detector := NewStreamLoopDetector()
	loopRetried := false
	currentOpts := c.getBaseStreamOptions()
	if len(opts) > 0 {
		currentOpts = opts[0]
	}
	var firstTokenOnce sync.Once
	if currentOpts.OnFirstToken != nil {
		userFT := currentOpts.OnFirstToken
		currentOpts.OnFirstToken = func() {
			firstTokenOnce.Do(userFT)
		}
	}

	outcome := &StreamChatOutcome{
		Status:            "completed",
		Completed:         true,
		FinishReason:      "stop",
		ContinuationCount: 0,
		Warnings:          nil,
		Usage:             TokenUsage{},
	}

	for round := 0; round <= maxContinuations; round++ {
		var roundOutput strings.Builder
		wrappedOnChunk := func(chunk string) error {
			roundOutput.WriteString(chunk)
			accumulatedOutput.WriteString(chunk)
			return onChunk(chunk)
		}

		roundRes, err := c.streamSingleRound(ctx, url, modelName, messages, maxTokens, detector, wrappedOnChunk, currentOpts)

		// Request-local 累加 Usage
		outcome.Usage.PromptTokens += roundRes.usage.PromptTokens
		outcome.Usage.CompletionTokens += roundRes.usage.CompletionTokens
		outcome.Usage.TotalTokens += roundRes.usage.TotalTokens
		outcome.Usage.PromptCacheHitTokens += roundRes.usage.PromptCacheHitTokens

		if err != nil {
			outcome.Completed = false
			outcome.Output = accumulatedOutput.String()
			c.setLastUsage(outcome.Usage)
			if roundRes.finishReason == "client_abort" {
				outcome.Status = "cancelled"
				outcome.FinishReason = "client_abort"
				outcome.Warnings = append(outcome.Warnings, "下游数据流写入中断或客户端主动取消")
			} else if errors.Is(err, context.Canceled) {
				outcome.Status = "cancelled"
				outcome.FinishReason = "canceled"
			} else if errors.Is(err, ErrModelContextExceeded) {
				if accumulatedOutput.Len() > 0 {
					outcome.Status = "partial"
				} else {
					outcome.Status = "failed"
				}
				outcome.FinishReason = "budget_exceeded"
				outcome.Warnings = append(outcome.Warnings, err.Error())
			} else {
				if accumulatedOutput.Len() > 0 {
					outcome.Status = "partial"
				} else {
					outcome.Status = "failed"
				}
				outcome.FinishReason = "error"
			}
			return outcome, err
		}

		outcome.FinishReason = roundRes.finishReason

		// 1. 死循环熔断分支 (finish_reason=loop)
		if roundRes.finishReason == "loop" {
			if !loopRetried {
				loopRetried = true
				pattern := detector.GetRepeatedPattern()
				log.Printf("[AI Client] 检测到大模型自回归解码局部死循环 (pattern=%q)，启动自愈重试与解码扰动...", pattern)

				trimCount := detector.TrimRedundantRunesCount()
				if trimCount <= 0 {
					trimCount = detector.TrimAllLoopRunesCount()
				}
				curRunes := []rune(accumulatedOutput.String())
				cleanRunes := curRunes
				if trimCount > 0 && len(curRunes) >= trimCount {
					cleanRunes = curRunes[:len(curRunes)-trimCount]
				}
				cleanPrefix := strings.TrimRight(string(cleanRunes), " \t\r\n")

				if err := onChunk("\n\n> 💡 *[系统自愈感知: 检测到局部重复模式，已自动优化采样参数并推进后续核心章节...]*\n\n"); err != nil {
					outcome.Status = "cancelled"
					outcome.FinishReason = "client_abort"
					outcome.Output = accumulatedOutput.String()
					return outcome, err
				}

				detector = NewStreamLoopDetector()
				messages = append(messages, map[string]string{
					"role":    "assistant",
					"content": cleanPrefix,
				})
				messages = append(messages, map[string]string{
					"role":    "user",
					"content": "【系统自愈与单向推进指令】检测到前文对同一现象的描述已充分闭环，请立即跳过重复细节，绝对不要重复前文已出现的段落或标题，请直接紧承前文，输出后续未完成的核心章节（如：【2. 根本原因深入剖析 (RCA)】或【3. 波及风险】），精炼明确，直至报告完整交付！",
				})

				baseTemp := c.cfg.GetEffectiveTemperature()
				retryTemp := baseTemp + 0.3
				if retryTemp > 0.95 {
					retryTemp = 0.95
				}
				if retryTemp < 0.6 {
					retryTemp = 0.6
				}
				currentOpts = StreamOptions{
					Temperature:      retryTemp,
					PresencePenalty:  0.6,
					FrequencyPenalty: 0.5,
				}
				continue
			}

			// 重试后仍处于死循环，保护性收拢并标记 partial
			log.Printf("[AI Client] 大模型自愈重试后仍处于退化状态，执行保护性收尾截断")
			if err := onChunk("\n\n> ⚠️ **[系统提示]** 检测到大模型输出陷入局部死循环，系统已自动保护并收拢报告。"); err != nil {
				outcome.Status = "cancelled"
				outcome.FinishReason = "client_abort"
				outcome.Output = accumulatedOutput.String()
				return outcome, err
			}
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = "loop"
			outcome.Warnings = append(outcome.Warnings, "模型输出陷入死循环，已触发保护性截断")
			break
		}

		// 2. 异常 EOF 无 [DONE] 标识
		if roundRes.finishReason == "eof_without_done" {
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = "eof_without_done"
			outcome.Warnings = append(outcome.Warnings, "上游数据流异常截断 (未收到 [DONE] 标识)")
			break
		}

		// 3. 终态分类：仅 stop 或正常 [DONE] 标识完成标记为 completed
		if roundRes.finishReason == "stop" || (roundRes.sawDone && (roundRes.finishReason == "" || roundRes.finishReason == "stop")) {
			outcome.Status = "completed"
			outcome.Completed = true
			outcome.FinishReason = "stop"
			break
		} else if roundRes.finishReason == "refusal" {
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = "refusal"
			outcome.Warnings = append(outcome.Warnings, "推演内容被大模型安全拒绝 (refusal)")
			break
		} else if roundRes.finishReason == "content_filter" {
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = "content_filter"
			outcome.Warnings = append(outcome.Warnings, "推演内容被大模型安全过滤器拦截 (content_filter)")
			break
		} else if roundRes.finishReason != "length" {
			// 其他非 length 终态，诚实标记为 partial
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = roundRes.finishReason
			if roundRes.finishReason != "" {
				outcome.Warnings = append(outcome.Warnings, fmt.Sprintf("模型推理非正常终态结束 (finish_reason: %s)", roundRes.finishReason))
			}
			break
		}

		// 4. length 截断分支
		if round < maxContinuations {
			curText := accumulatedOutput.String()
			runes := []rune(curText)
			anchor := curText
			if len(runes) > 120 {
				anchor = string(runes[len(runes)-120:])
			}
			continuationInstruction := fmt.Sprintf(
				"【系统指令：断点自动续写】\n你的上一轮回答由于达到了单次输出 Token 长度限制，在以下内容末尾处被物理截断：\n```\n%s\n```\n请你紧承被截断处，绝对不要重复已有内容或章节标题，直接输出后续未完成的内容直至整篇报告完整结束！",
				anchor,
			)

			// 在发起断点续写前，校验上下文容量是否足以容纳 (input + system + tools + output + reserve)
			spec := c.modelSpec()
			nextMessages := append([]map[string]string{}, messages...)
			nextMessages = append(nextMessages, map[string]string{
				"role":    "assistant",
				"content": roundOutput.String(),
			})
			nextMessages = append(nextMessages, map[string]string{
				"role":    "user",
				"content": continuationInstruction,
			})
			nextBudget := c.RequestBudget(ctx, nextMessages, maxTokens)
			if spec.ContextWindow > 0 && !nextBudget.Fits() {
				log.Printf("[AI Client] 断点续写上下文容量超出模型窗口限制 (%d > %d)，终止续写", nextBudget.Total(), spec.ContextWindow)
				if err := onChunk("\n\n> ⚠️ **[上下文预算上限提示]** 当前推演已达到模型上下文窗口上限，无法继续发起断点续写。"); err != nil {
					outcome.Status = "cancelled"
					outcome.FinishReason = "client_abort"
					outcome.Output = accumulatedOutput.String()
					return outcome, err
				}
				outcome.Status = "partial"
				outcome.Completed = false
				outcome.FinishReason = "length"
				outcome.Warnings = append(outcome.Warnings, "断点续写触发模型上下文窗口硬限制")
				break
			}

			outcome.ContinuationCount++
			log.Printf("[AI Client] 检测到大模型输出因达到 Token 长度限制截断 (finish_reason=length, round=%d)，正在自动发起断点续写...", round+1)
			messages = nextMessages
		} else {
			log.Printf("[AI Client] 大模型推演已达到系统最大续写次数 (%d 次)，停止继续追加", maxContinuations)
			if err := onChunk("\n\n> ⚠️ **[输出长度上限提示]** 当前单文件 AI 深度推演已完成多轮断点续写并达到最大输出上限。您可以在系统【AI 设置】中调大 MaxTokens 参数后重新分析。"); err != nil {
				outcome.Status = "cancelled"
				outcome.FinishReason = "client_abort"
				outcome.Output = accumulatedOutput.String()
				return outcome, err
			}
			outcome.Status = "partial"
			outcome.Completed = false
			outcome.FinishReason = "length"
			outcome.Warnings = append(outcome.Warnings, "推演输出已达到系统最大续写次数与 Token 上限")
			break
		}
	}

	outcome.Output = accumulatedOutput.String()
	c.setLastUsage(outcome.Usage)
	return outcome, nil
}

type singleRoundResult struct {
	finishReason string
	usage        TokenUsage
	sawDone      bool
	chunks       int
}

// streamSingleRound 执行单轮流式请求并捕获 finish_reason 状态
func (c *Client) streamSingleRound(
	ctx context.Context,
	url string,
	modelName string,
	messages []map[string]string,
	maxTokens int,
	detector *StreamLoopDetector,
	onChunk StreamCallback,
	opts ...StreamOptions,
) (singleRoundResult, error) {
	c.resolveModelSpec(ctx)
	// 关键防护: Client 边界统一 Token 预算校验 (在发起任何单轮网络请求前拦截)
	spec := c.modelSpec()
	hasExplicitMaxTokens := (len(opts) > 0 && opts[0].MaxTokens > 0) || c.cfg.MaxTokens > 0
	reqOutput := maxTokens
	if len(opts) > 0 && opts[0].MaxTokens > 0 {
		reqOutput = opts[0].MaxTokens
	}
	budget := c.RequestBudget(ctx, messages, reqOutput)
	if spec.ContextWindow > 0 {
		effOutput := budget.Output
		totalEstimated := budget.Total()
		if totalEstimated > spec.ContextWindow && !hasExplicitMaxTokens {
			available := spec.ContextWindow - (budget.System + budget.Input + budget.Reserve)
			if available >= 1024 {
				effOutput = available
				budget.Output = effOutput
				totalEstimated = budget.Total()
			}
		}
		if totalEstimated > spec.ContextWindow {
			return singleRoundResult{
					finishReason: "budget_exceeded",
				}, &ModelContextExceededError{
					ModelName:       modelName,
					ContextWindow:   spec.ContextWindow,
					ContextSource:   spec.Source,
					SystemTokens:    budget.System,
					PromptTokens:    budget.Input,
					RequestedOutput: effOutput,
					Reserve:         budget.Reserve,
					TotalEstimated:  totalEstimated,
				}
		}
	}

	streamOpts := c.getBaseStreamOptions()
	if len(opts) > 0 {
		streamOpts.Temperature = opts[0].Temperature
		if opts[0].PresencePenalty != 0 {
			streamOpts.PresencePenalty = opts[0].PresencePenalty
		}
		if opts[0].FrequencyPenalty != 0 {
			streamOpts.FrequencyPenalty = opts[0].FrequencyPenalty
		}
	}

	payload := map[string]interface{}{
		"model":             modelName,
		"messages":          messages,
		"stream":            true,
		"temperature":       streamOpts.Temperature,
		"frequency_penalty": streamOpts.FrequencyPenalty,
		"presence_penalty":  streamOpts.PresencePenalty,
		"max_tokens":        maxTokens,
	}
	if strings.Contains(strings.ToLower(modelName), "o1") || strings.Contains(strings.ToLower(modelName), "o3") {
		payload["max_completion_tokens"] = maxTokens
	}
	if c.cfg.Provider == "ollama" {
		payload["options"] = map[string]interface{}{
			"num_predict": maxTokens,
			"temperature": streamOpts.Temperature,
		}
	}

	bodyData, err := json.Marshal(payload)
	if err != nil {
		return singleRoundResult{}, fmt.Errorf("marshal request failed: %w", err)
	}

	var resp *http.Response
	maxHttpRetries := 2
	for attempt := 0; attempt <= maxHttpRetries; attempt++ {
		select {
		case <-ctx.Done():
			return singleRoundResult{}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
		default:
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyData))
		if err != nil {
			return singleRoundResult{}, fmt.Errorf("create request failed: %w", err)
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		if c.cfg.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		}

		if err := aicontext.ReserveInference(ctx, model.InferenceReservation{ModelID: c.inferenceModelID(), InputTokens: int64(budget.System + budget.Input), OutputTokens: int64(budget.Output), Estimated: budget.Estimated, Pricing: c.cfg.Pricing}); err != nil {
			return singleRoundResult{}, err
		}
		resp, err = c.httpClient.Do(req)
		if err != nil {
			if attempt < maxHttpRetries && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				base := time.Duration(1<<attempt) * 500 * time.Millisecond
				jitter := time.Duration(rand.Int63n(int64(base / 2)))
				backoff := base + jitter
				if deadline, ok := ctx.Deadline(); ok {
					remain := time.Until(deadline)
					if backoff > remain-200*time.Millisecond {
						backoff = remain - 200*time.Millisecond
					}
					if backoff <= 0 {
						return singleRoundResult{}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
					}
				}
				select {
				case <-ctx.Done():
					return singleRoundResult{}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
				case <-time.After(backoff):
					continue
				}
			}
			return singleRoundResult{}, formatLLMNetworkError(err, c.getTimeoutSec(), 0)
		}

		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 504) {
			if attempt < maxHttpRetries {
				var backoff time.Duration
				ra := resp.Header.Get("Retry-After")
				if ra != "" {
					if s, pErr := strconv.Atoi(ra); pErr == nil && s > 0 {
						backoff = time.Duration(s) * time.Second
					} else if t, tErr := http.ParseTime(ra); tErr == nil {
						diff := time.Until(t)
						if diff > 0 {
							backoff = diff
						}
					}
				}
				if backoff <= 0 {
					base := time.Duration(1<<attempt) * 500 * time.Millisecond
					jitter := time.Duration(rand.Int63n(int64(base / 2)))
					backoff = base + jitter
				}
				// 严格受剩余 context deadline 约束
				if deadline, ok := ctx.Deadline(); ok {
					remain := time.Until(deadline)
					if backoff > remain-200*time.Millisecond {
						backoff = remain - 200*time.Millisecond
					}
					if backoff <= 0 {
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
						_ = resp.Body.Close()
						return singleRoundResult{}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
					}
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				_ = resp.Body.Close()
				select {
				case <-ctx.Done():
					return singleRoundResult{}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), 0)
				case <-time.After(backoff):
					continue
				}
			}
		}

		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
				c.learnModelContext(string(body))
			}
			return singleRoundResult{}, formatHTTPStatusError(resp.StatusCode, body, modelName)
		}
		break
	}
	defer resp.Body.Close()

	// 读取 SSE 数据流
	reader := bufio.NewReader(resp.Body)
	receivedChunks := 0
	var rawBuffer strings.Builder
	finishReason := ""
	sawDone := false
	var roundUsage TokenUsage
	defer func() { c.observePromptTokens(messages, roundUsage.PromptTokens) }()
	inReasoning := false

	notifyFirstToken := func() {
		if len(opts) > 0 && opts[0].OnFirstToken != nil {
			opts[0].OnFirstToken()
		}
	}

	deliverChunk := func(chunk string) error {
		if chunk == "" {
			return nil
		}
		if isLoop, _ := detector.Feed(chunk); isLoop {
			return io.EOF // 触发熔断保护，提前终止流读取 (由上层统一调度自愈重试)
		}
		receivedChunks++
		if rawBuffer.Len() > 0 {
			rawBuffer.Reset()
		}
		return onChunk(chunk)
	}

	processLine := func(line string) (bool, error) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") {
			return false, nil
		}

		var data string
		isDataLine := false
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			isDataLine = true
		} else if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			data = line
			isDataLine = true
		}

		if !isDataLine {
			return false, nil
		}

		if data == "[DONE]" {
			sawDone = true
			return true, nil
		}

		var sseResp struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					Text             string `json:"text"`
				} `json:"delta"`
				Message struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"message"`
				Text         string `json:"text"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Done            bool   `json:"done"`
			Response        string `json:"response"`
			DoneReason      string `json:"done_reason"`
			PromptEvalCount int    `json:"prompt_eval_count"`
			EvalCount       int    `json:"eval_count"`
			Message         *struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
			Usage *struct {
				PromptTokens         int `json:"prompt_tokens"`
				CompletionTokens     int `json:"completion_tokens"`
				TotalTokens          int `json:"total_tokens"`
				PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}

		if err := json.Unmarshal([]byte(data), &sseResp); err == nil {
			if sseResp.Done {
				sawDone = true
			}
			if sseResp.Usage != nil {
				roundUsage.PromptTokens = sseResp.Usage.PromptTokens
				roundUsage.CompletionTokens = sseResp.Usage.CompletionTokens
				roundUsage.TotalTokens = sseResp.Usage.TotalTokens
				roundUsage.PromptCacheHitTokens = sseResp.Usage.PromptCacheHitTokens
			}
			if roundUsage.PromptTokens == 0 && sseResp.PromptEvalCount > 0 {
				roundUsage.PromptTokens = sseResp.PromptEvalCount
				roundUsage.CompletionTokens = sseResp.EvalCount
				roundUsage.TotalTokens = sseResp.PromptEvalCount + sseResp.EvalCount
			}
			if sseResp.DoneReason != "" {
				finishReason = sseResp.DoneReason
			}
			if sseResp.Error != nil && sseResp.Error.Message != "" {
				errMsg := sseResp.Error.Message
				if strings.Contains(errMsg, "Client.Timeout") ||
					strings.Contains(errMsg, "deadline exceeded") ||
					strings.Contains(errMsg, "Stream error") ||
					strings.Contains(errMsg, "context canceled") {
					return false, formatLLMNetworkError(fmt.Errorf("%s", errMsg), c.getTimeoutSec(), receivedChunks)
				}
				return false, fmt.Errorf("外部大模型接口返回错误: %s", errMsg)
			}
			if len(sseResp.Choices) > 0 {
				c0 := sseResp.Choices[0]
				if c0.FinishReason != "" {
					finishReason = c0.FinishReason
				}
				reasoning := c0.Delta.ReasoningContent
				if reasoning == "" {
					reasoning = c0.Delta.Reasoning
				}
				if reasoning == "" {
					reasoning = c0.Message.ReasoningContent
				}
				if reasoning == "" {
					reasoning = c0.Message.Reasoning
				}
				if reasoning != "" {
					notifyFirstToken()
					if !inReasoning {
						inReasoning = true
						if err := deliverChunk("<think>\n"); err != nil {
							return false, err
						}
					}
					if err := deliverChunk(reasoning); err != nil {
						return false, err
					}
				}

				content := c0.Delta.Content
				if content == "" {
					content = c0.Delta.Text
				}
				if content == "" {
					content = c0.Message.Content
				}
				if content == "" {
					content = c0.Text
				}
				if content != "" {
					notifyFirstToken()
					if inReasoning {
						inReasoning = false
						if err := deliverChunk("\n</think>\n\n"); err != nil {
							return false, err
						}
					}
					if err := deliverChunk(content); err != nil {
						return false, err
					}
				}
			} else if sseResp.Response != "" {
				notifyFirstToken()
				if err := deliverChunk(sseResp.Response); err != nil {
					return false, err
				}
			} else if sseResp.Message != nil {
				reasoning := sseResp.Message.ReasoningContent
				if reasoning == "" {
					reasoning = sseResp.Message.Reasoning
				}
				if reasoning != "" {
					notifyFirstToken()
					if !inReasoning {
						inReasoning = true
						if err := deliverChunk("<think>\n"); err != nil {
							return false, err
						}
					}
					if err := deliverChunk(reasoning); err != nil {
						return false, err
					}
				}
				if sseResp.Message.Content != "" {
					notifyFirstToken()
					if inReasoning {
						inReasoning = false
						if err := deliverChunk("\n</think>\n\n"); err != nil {
							return false, err
						}
					}
					if err := deliverChunk(sseResp.Message.Content); err != nil {
						return false, err
					}
				}
			}

			if sseResp.Done {
				return true, nil
			}
		}
		return false, nil
	}

	for {
		select {
		case <-ctx.Done():
			return singleRoundResult{
				finishReason: "canceled",
				usage:        roundUsage,
				sawDone:      sawDone,
				chunks:       receivedChunks,
			}, formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), receivedChunks)
		default:
		}

		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			if receivedChunks == 0 {
				rawBuffer.WriteString(line)
			}
			stop, pErr := processLine(line)
			if pErr != nil {
				if pErr == io.EOF {
					return singleRoundResult{
						finishReason: "loop",
						usage:        roundUsage,
						sawDone:      sawDone,
						chunks:       receivedChunks,
					}, nil
				}
				return singleRoundResult{
					finishReason: "client_abort",
					usage:        roundUsage,
					sawDone:      sawDone,
					chunks:       receivedChunks,
				}, pErr
			}
			if stop {
				break
			}
		}

		if readErr != nil {
			if readErr == io.EOF {
				if !sawDone && finishReason == "" && receivedChunks > 0 {
					finishReason = "eof_without_done"
				}
				break
			}
			return singleRoundResult{
				finishReason: "error",
				usage:        roundUsage,
				sawDone:      sawDone,
				chunks:       receivedChunks,
			}, formatLLMNetworkError(readErr, c.getTimeoutSec(), receivedChunks)
		}
	}

	if inReasoning {
		inReasoning = false
		if err := deliverChunk("\n</think>\n\n"); err != nil {
			return singleRoundResult{
				finishReason: "client_abort",
				usage:        roundUsage,
				sawDone:      sawDone,
				chunks:       receivedChunks,
			}, err
		}
	}

	if receivedChunks == 0 {
		rawStr := strings.TrimSpace(rawBuffer.String())
		if rawStr != "" {
			var nonStreamResp struct {
				Choices []struct {
					Message struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
						Reasoning        string `json:"reasoning"`
					} `json:"message"`
					Text         string `json:"text"`
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Response   string `json:"response"`
				DoneReason string `json:"done_reason"`
				Usage      *struct {
					PromptTokens         int `json:"prompt_tokens"`
					CompletionTokens     int `json:"completion_tokens"`
					TotalTokens          int `json:"total_tokens"`
					PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
				} `json:"usage"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(rawStr), &nonStreamResp); err == nil {
				if nonStreamResp.Usage != nil {
					roundUsage.PromptTokens = nonStreamResp.Usage.PromptTokens
					roundUsage.CompletionTokens = nonStreamResp.Usage.CompletionTokens
					roundUsage.TotalTokens = nonStreamResp.Usage.TotalTokens
					roundUsage.PromptCacheHitTokens = nonStreamResp.Usage.PromptCacheHitTokens
				}
				if nonStreamResp.DoneReason != "" {
					finishReason = nonStreamResp.DoneReason
				}
				if nonStreamResp.Error != nil && nonStreamResp.Error.Message != "" {
					errMsg := nonStreamResp.Error.Message
					if strings.Contains(errMsg, "Client.Timeout") ||
						strings.Contains(errMsg, "deadline exceeded") ||
						strings.Contains(errMsg, "Stream error") ||
						strings.Contains(errMsg, "context canceled") {
						return singleRoundResult{
							finishReason: "error",
							usage:        roundUsage,
							sawDone:      sawDone,
							chunks:       receivedChunks,
						}, formatLLMNetworkError(fmt.Errorf("%s", errMsg), c.getTimeoutSec(), receivedChunks)
					}
					return singleRoundResult{
						finishReason: "error",
						usage:        roundUsage,
						sawDone:      sawDone,
						chunks:       receivedChunks,
					}, fmt.Errorf("外部大模型接口返回错误: %s", errMsg)
				}
				if len(nonStreamResp.Choices) > 0 {
					c0 := nonStreamResp.Choices[0]
					if c0.FinishReason != "" {
						finishReason = c0.FinishReason
					}
					msg := c0.Message
					fullText := msg.ReasoningContent
					if fullText == "" {
						fullText = msg.Reasoning
					}
					if fullText != "" && !strings.HasPrefix(fullText, "<think>") {
						fullText = "<think>\n" + fullText + "\n</think>\n\n"
					}
					cText := msg.Content
					if cText == "" {
						cText = c0.Text
					}
					fullText += cText
					if strings.TrimSpace(fullText) != "" {
						receivedChunks++
						if err := onChunk(fullText); err != nil {
							return singleRoundResult{
								finishReason: "client_abort",
								usage:        roundUsage,
								sawDone:      sawDone,
								chunks:       receivedChunks,
							}, err
						}
					}
				} else if nonStreamResp.Response != "" {
					receivedChunks++
					if err := onChunk(nonStreamResp.Response); err != nil {
						return singleRoundResult{
							finishReason: "client_abort",
							usage:        roundUsage,
							sawDone:      sawDone,
							chunks:       receivedChunks,
						}, err
					}
				}
			}
		}
	}

	if receivedChunks == 0 {
		return singleRoundResult{
			finishReason: "error",
			usage:        roundUsage,
			sawDone:      sawDone,
			chunks:       0,
		}, fmt.Errorf("外部大模型接口响应成功 (HTTP 200)，但返回内容全文为空 (未收到有效数据流或字段未匹配)。请检查大模型提示词敏感度、模型上下文限制或输出字段格式")
	}

	return singleRoundResult{
		finishReason: finishReason,
		usage:        roundUsage,
		sawDone:      sawDone,
		chunks:       receivedChunks,
	}, nil
}

func (c *Client) getTimeoutSec() int {
	if c.cfg.TimeoutSec > 0 {
		return c.cfg.TimeoutSec
	}
	return 600
}

// formatLLMNetworkError 对底层 HTTP 通信与流式超时错误进行人类可读的高精度智能转译
func formatLLMNetworkError(err error, timeoutSec int, receivedChunks int) error {
	if err == nil {
		return nil
	}
	errStr := err.Error()

	// 1. 超时判定 (DeadlineExceeded / Client.Timeout / Stream error)
	if errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(errStr, "Client.Timeout") ||
		strings.Contains(errStr, "deadline exceeded") ||
		strings.Contains(errStr, "timeout awaiting headers") ||
		strings.Contains(errStr, "Stream error") {
		if receivedChunks > 0 {
			return fmt.Errorf("外部大模型推理超时 (已耗时超过 %d 秒，输出在接收中途中断)。外部模型生成长文本内容耗时过长，或上游代理/网关超时设置过短。建议：1. 检查并调大前置反向代理或 AI 网关 (如 OneAPI/NewAPI/Nginx) 的 read_timeout 配置；2. 进入系统【AI 设置】将“单次推演超时时间”调大 (最大支持 1800 秒 / 30 分钟)；3. 提升模型运行宿主机的推理硬件规格或降低模型参数量 (底层错误: %w)", timeoutSec, err)
		}
		return fmt.Errorf("外部大模型响应超时 (等待首字响应已超过 %d 秒)。大模型服务端排队积压严重或首字推理计算过慢。建议：1. 进入系统【AI 设置】将“单次推演超时时间”调大 (最大支持 1800 秒 / 30 分钟)；2. 检查大模型服务负荷或改用更轻量快速的模型 (底层错误: %w)", timeoutSec, err)
	}

	// 2. 取消判定 (Canceled)
	if errors.Is(err, context.Canceled) || strings.Contains(errStr, "context canceled") {
		return fmt.Errorf("外部大模型交互连接被客户端或代理提前中断 (context canceled)。可能原因：1. 浏览器页面被刷新或诊断弹窗被关闭；2. 前置反向代理网关 (如 Nginx proxy_read_timeout 默认 60s) 提前切断了连接 (底层错误: %w)", err)
	}

	// 3. 网络连通性判定
	if strings.Contains(errStr, "connection refused") {
		return fmt.Errorf("无法连接至外部大模型服务: 目标端口未监听或服务未启动，请检查 BaseURL 配置与网络连通性 (底层错误: %w)", err)
	}
	if strings.Contains(errStr, "no such host") {
		return fmt.Errorf("无法解析外部大模型域名: DNS 解析失败，请检查 BaseURL 配置与网络连通性 (底层错误: %w)", err)
	}

	return fmt.Errorf("外部大模型通信异常: %w", err)
}

// formatHTTPStatusError 对外部大模型服务返回的 HTTP 状态码进行场景化转译指导
func formatHTTPStatusError(statusCode int, body []byte, modelName string) error {
	bodyStr := strings.TrimSpace(string(body))
	lowerBody := strings.ToLower(bodyStr)

	switch statusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity: // 400, 422
		if strings.Contains(lowerBody, "context_length") ||
			strings.Contains(lowerBody, "context length") ||
			strings.Contains(lowerBody, "maximum context") ||
			(strings.Contains(lowerBody, "token") && strings.Contains(lowerBody, "exceed") && (strings.Contains(lowerBody, "context") || strings.Contains(lowerBody, "prompt") || strings.Contains(lowerBody, "input"))) {
			return fmt.Errorf("%w: 外部大模型上下文 Token 窗口超限 (%d: %s)。Prompt 长度超过了当前模型允许的最大上下文窗口，请减少单次诊断范围或选用支持更大上下文的模型 (如 32k/64k/128k)", ErrModelContextExceeded, statusCode, bodyStr)
		}
		return fmt.Errorf("外部大模型请求参数无效 (%d: %s)。请检查模型名称与请求参数配置", statusCode, bodyStr)
	case http.StatusUnauthorized, http.StatusForbidden: // 401, 403
		return fmt.Errorf("外部大模型身份鉴权失败 (%d: %s)。API Key 无效、已过期或缺少访问权限，请在【AI 设置】中检查 API Key", statusCode, bodyStr)
	case http.StatusNotFound: // 404
		return fmt.Errorf("外部大模型未找到目标服务或模型 (%d: %s)。模型名称 '%s' 不存在或 BaseURL 路径有误，请在【AI 设置】中核对", statusCode, bodyStr, modelName)
	case http.StatusTooManyRequests: // 429
		return fmt.Errorf("外部大模型请求频次超限或配额耗尽 (429: %s)。已触发服务商速率限制 (Rate Limit) 或账户余额已用尽，请稍后重试或检查账户额度", bodyStr)
	default:
		if statusCode >= 500 {
			return fmt.Errorf("外部大模型服务端异常 (%d: %s)。模型后端服务崩溃或网关异常，请检查大模型部署服务状态", statusCode, bodyStr)
		}
		return fmt.Errorf("外部大模型返回异常状态码 (%d: %s)", statusCode, bodyStr)
	}
}

// ParseStructuredActions 解析并审查大模型生成的结构化专家处置方案
func ParseStructuredActions(rawMarkdown string) ([]model.SuggestedAction, float64) {
	confidence := 0.85
	var actions []model.SuggestedAction

	if rawMarkdown == "" {
		return actions, confidence
	}

	// 1. 尝试从 ```json ... ``` 块中解析结构化 Action
	startIdx := strings.LastIndex(rawMarkdown, "```json")
	if startIdx >= 0 {
		sub := rawMarkdown[startIdx+7:]
		endIdx := strings.Index(sub, "```")
		var jsonStr string
		if endIdx >= 0 {
			jsonStr = strings.TrimSpace(sub[:endIdx])
		} else {
			jsonStr = strings.TrimSpace(sub)
		}

		var parsed struct {
			Confidence       float64                 `json:"confidence"`
			SuggestedActions []model.SuggestedAction `json:"suggested_actions"`
		}
		if err := json.Unmarshal([]byte(jsonStr), &parsed); err == nil {
			if parsed.Confidence > 0 {
				confidence = parsed.Confidence
			}
			actions = parsed.SuggestedActions
		}
	}

	// 2. 若未成功提取 JSON 块，尝试从 Markdown 代码块兜底提取命令
	if len(actions) == 0 {
		lines := strings.Split(rawMarkdown, "\n")
		inBash := false
		for _, line := range lines {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "```bash") || strings.HasPrefix(t, "```sh") {
				inBash = true
				continue
			}
			if inBash && strings.HasPrefix(t, "```") {
				inBash = false
				continue
			}
			if inBash && t != "" && !strings.HasPrefix(t, "#") {
				actions = append(actions, model.SuggestedAction{
					Title:       "排查与处置命令",
					Command:     t,
					RiskLevel:   "low",
					Description: "由分析报告提炼的行动建议",
					DryRun:      true,
				})
			}
		}
	}

	// 3. 对所有命令进行 SafetyGuardrail 安全复核
	for i := range actions {
		riskLevel, isDangerous, reason := VerifyCommandSafety(actions[i].Command)
		if isDangerous {
			actions[i].RiskLevel = "dangerous"
			actions[i].Description = fmt.Sprintf("⚠️ [安全阻断] %s | %s", reason, actions[i].Description)
		} else if actions[i].RiskLevel == "" || riskLevel == "high" || riskLevel == "medium" {
			actions[i].RiskLevel = riskLevel
		}
	}

	return actions, confidence
}
