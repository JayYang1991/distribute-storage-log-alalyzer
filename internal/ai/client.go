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
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// StreamCallback 接收大模型流式输出字符片段的回调函数
type StreamCallback func(chunk string) error

// LLMClient 大模型交互网关接口
type LLMClient interface {
	StreamChat(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback) error
}

// TokenUsage 大模型单次推理 Token 消耗与缓存命中统计
type TokenUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
}

// Client 统一大模型流式通信客户端
type Client struct {
	cfg        model.AIConfig
	httpClient *http.Client
	usageMu    sync.RWMutex
	lastUsage  TokenUsage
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

// NewClient 实例化 LLMClient
func NewClient(cfg model.AIConfig) *Client {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       120 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Transport: tr,
			Timeout:   timeout,
		},
	}
}

// StreamOptions 控制大语言模型流式解码超参数
type StreamOptions struct {
	Temperature      float64
	PresencePenalty  float64
	FrequencyPenalty float64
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

// StreamChat 发起流式对话推理 (直接对接外部大模型，支持自动断点续写自愈机制，失败直接报错，不做任何兜底)
func (c *Client) StreamChat(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback) error {
	baseURL := strings.TrimSpace(c.cfg.BaseURL)
	if baseURL == "" {
		return fmt.Errorf("未配置外部大模型服务地址 (BaseURL)")
	}

	// 构造标准 OpenAI 兼容 ChatCompletion 请求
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

	maxTokens := c.cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 8192 // 默认提高到 8192，确保深度思考模型与结构化报告不被截断
	}

	messages := []map[string]string{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userPrompt},
	}

	maxContinuations := 2 // 最多自动断点续写 2 次 (累计可交付超 24k tokens)
	var accumulatedOutput strings.Builder
	detector := NewStreamLoopDetector()
	loopRetried := false
	currentOpts := c.getBaseStreamOptions()

	for round := 0; round <= maxContinuations; round++ {
		var roundOutput strings.Builder
		wrappedOnChunk := func(chunk string) error {
			roundOutput.WriteString(chunk)
			accumulatedOutput.WriteString(chunk)
			return onChunk(chunk)
		}

		finishReason, err := c.streamSingleRound(ctx, url, modelName, messages, maxTokens, detector, wrappedOnChunk, currentOpts)
		if err != nil {
			return err
		}

		// 1. 自愈重试分支：检测到大模型输出陷入自回归解码退化死循环 (finish_reason=loop)
		if finishReason == "loop" {
			if !loopRetried {
				loopRetried = true
				pattern := detector.GetRepeatedPattern()
				log.Printf("[AI Client] 检测到大模型自回归解码局部死循环 (pattern=%q)，启动自愈重试与解码扰动...", pattern)

				// 计算并裁剪重复脏尾部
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

				_ = onChunk("\n\n> 💡 *[系统自愈感知: 检测到局部重复模式，已自动优化采样参数并推进后续核心章节...]*\n\n")

				// 重置检测器，准备重试
				detector = NewStreamLoopDetector()

				// 构造自愈推进提示词：注入已有健康前序与单向推进指令
				messages = append(messages, map[string]string{
					"role":    "assistant",
					"content": cleanPrefix,
				})
				messages = append(messages, map[string]string{
					"role": "user",
					"content": "【系统自愈与单向推进指令】检测到前文对同一现象的描述已充分闭环，请立即跳过重复细节，绝对不要重复前文已出现的段落或标题，请直接紧承前文，输出后续未完成的核心章节（如：【2. 根本原因深入剖析 (RCA)】或【3. 对分布式集群系统的波及风险评估】），精炼明确，直至报告完整交付！",
				})

				// 动态超参扰动：基于基准温度提升扰动死循环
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

				// 进入自愈重试
				continue
			}

			// 若已重试过一次仍陷入死循环，输出优雅收尾提示，不再无限循环
			log.Printf("[AI Client] 大模型自愈重试后仍处于退化状态，执行保护性收尾截断")
			_ = onChunk("\n\n> ⚠️ **[系统提示]** 检测到大模型输出陷入局部死循环，系统已自动保护并收拢报告。")
			break
		}

		// 若正常结束 (非由于 Token 长度限制 length 中断)，直接退出完成
		if finishReason != "length" {
			break
		}

		// 若命中 length 截断，且仍有续写配额
		if round < maxContinuations {
			log.Printf("[AI Client] 检测到大模型输出因达到 Token 长度限制截断 (finish_reason=length, round=%d)，正在自动发起断点续写...", round+1)
			curText := accumulatedOutput.String()
			runes := []rune(curText)
			anchor := curText
			if len(runes) > 120 {
				anchor = string(runes[len(runes)-120:])
			}

			// 更新 messages 会话历史，注入已有回答与断点续写指令
			messages = append(messages, map[string]string{
				"role":    "assistant",
				"content": roundOutput.String(),
			})
			messages = append(messages, map[string]string{
				"role": "user",
				"content": fmt.Sprintf(
					"【系统指令：断点自动续写】\n你的上一轮回答由于达到了单次输出 Token 长度限制，在以下内容末尾处被物理截断：\n```\n%s\n```\n请你紧承被截断处，绝对不要重复已有内容或章节标题，直接输出后续未完成的内容直至整篇报告完整结束！",
					anchor,
				),
			})
		} else {
			// 达到最大续写次数限制
			log.Printf("[AI Client] 大模型推演已达到系统最大续写次数 (%d 次)，停止继续追加", maxContinuations)
			_ = onChunk("\n\n> ⚠️ **[输出长度上限提示]** 当前单文件 AI 深度推演已完成多轮断点续写并达到最大输出上限。您可以在系统【AI 设置】中调大 MaxTokens 参数后重新分析。")
		}
	}

	return nil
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
) (string, error) {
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

	bodyData, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal request failed: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyData))
	if err != nil {
		return "", fmt.Errorf("create request failed: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", formatLLMNetworkError(err, c.getTimeoutSec(), 0)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", formatHTTPStatusError(resp.StatusCode, body, modelName)
	}

	// 读取 SSE 数据流
	reader := bufio.NewReader(resp.Body)
	receivedChunks := 0
	var rawBuffer strings.Builder
	finishReason := ""
	inReasoning := false

	// deliverChunk 包装 onChunk 并由 StreamLoopDetector 监控大模型自回归退化死循环
	deliverChunk := func(chunk string) error {
		if chunk == "" {
			return nil
		}
		if isLoop, _ := detector.Feed(chunk); isLoop {
			return io.EOF // 触发熔断保护，提前终止流读取 (由上层 StreamChat 统一调度自愈重试)
		}
		receivedChunks++
		if rawBuffer.Len() > 0 {
			rawBuffer.Reset() // 一旦进入正常流式递交，立即清空兜底缓冲区，防止长文本堆内存膨胀
		}
		return onChunk(chunk)
	}

	for {
		select {
		case <-ctx.Done():
			return "", formatLLMNetworkError(ctx.Err(), c.getTimeoutSec(), receivedChunks)
		default:
		}

		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				if len(line) > 0 && receivedChunks == 0 {
					rawBuffer.WriteString(line)
				}
				break
			}
			return "", formatLLMNetworkError(err, c.getTimeoutSec(), receivedChunks)
		}

		// 仅在尚未接收到任何有效流式块时缓冲原始文本，用于后续非流式兜底；一旦流式启动则跳过内存累积
		if receivedChunks == 0 {
			rawBuffer.WriteString(line)
		}

		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") {
			continue // 忽略空行和 SSE 保持连接注释
		}

		var data string
		isDataLine := false
		if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			isDataLine = true
		} else if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			// 兼容 Ollama / 网关原生 NDJSON 格式 (每行一个独立 JSON，无 data: 前缀)
			data = line
			isDataLine = true
		}

		if isDataLine {
			if data == "[DONE]" {
				break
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
				Response   string `json:"response"` // Ollama 原生 generate 字段
				DoneReason string `json:"done_reason"`
				Message    *struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"message"` // Ollama 原生 chat 字段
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
				if sseResp.Usage != nil {
					c.setLastUsage(TokenUsage{
						PromptTokens:         sseResp.Usage.PromptTokens,
						CompletionTokens:     sseResp.Usage.CompletionTokens,
						TotalTokens:          sseResp.Usage.TotalTokens,
						PromptCacheHitTokens: sseResp.Usage.PromptCacheHitTokens,
					})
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
						return "", formatLLMNetworkError(fmt.Errorf("%s", errMsg), c.getTimeoutSec(), receivedChunks)
					}
					return "", fmt.Errorf("外部大模型接口返回错误: %s", errMsg)
				}
				if len(sseResp.Choices) > 0 {
					c0 := sseResp.Choices[0]
					if c0.FinishReason != "" {
						finishReason = c0.FinishReason
					}
					// 1. 深度思考推理字段 (Reasoning Content)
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
						if !inReasoning {
							inReasoning = true
							if err := deliverChunk("<think>\n"); err != nil && err != io.EOF {
								return "", err
							}
						}
						if err := deliverChunk(reasoning); err != nil {
							if err == io.EOF {
								return "loop", nil // 熔断保护正常退出
							}
							return "", err
						}
					}

					// 2. 正式文本字段 (Content / Text)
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
						if inReasoning {
							inReasoning = false
							if err := deliverChunk("\n</think>\n\n"); err != nil && err != io.EOF {
								return "", err
							}
						}
						if err := deliverChunk(content); err != nil {
							if err == io.EOF {
								return "loop", nil // 熔断保护正常退出
							}
							return "", err
						}
					}
				} else if sseResp.Response != "" {
					if err := deliverChunk(sseResp.Response); err != nil {
						if err == io.EOF {
							return "loop", nil
						}
						return "", err
					}
				} else if sseResp.Message != nil {
					reasoning := sseResp.Message.ReasoningContent
					if reasoning == "" {
						reasoning = sseResp.Message.Reasoning
					}
					if reasoning != "" {
						if !inReasoning {
							inReasoning = true
							if err := deliverChunk("<think>\n"); err != nil && err != io.EOF {
								return "", err
							}
						}
						if err := deliverChunk(reasoning); err != nil {
							if err == io.EOF {
								return "loop", nil
							}
							return "", err
						}
					}
					if sseResp.Message.Content != "" {
						if inReasoning {
							inReasoning = false
							if err := deliverChunk("\n</think>\n\n"); err != nil && err != io.EOF {
								return "", err
							}
						}
						if err := deliverChunk(sseResp.Message.Content); err != nil {
							if err == io.EOF {
								return "loop", nil
							}
							return "", err
						}
					}
				}
			}
		}
	}

	if inReasoning {
		inReasoning = false
		_ = deliverChunk("\n</think>\n\n")
	}

	// 若未按流式接收到任何 chunk，尝试将整段响应按非流式完整 JSON 解析兜底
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
					c.setLastUsage(TokenUsage{
						PromptTokens:         nonStreamResp.Usage.PromptTokens,
						CompletionTokens:     nonStreamResp.Usage.CompletionTokens,
						TotalTokens:          nonStreamResp.Usage.TotalTokens,
						PromptCacheHitTokens: nonStreamResp.Usage.PromptCacheHitTokens,
					})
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
						return "", formatLLMNetworkError(fmt.Errorf("%s", errMsg), c.getTimeoutSec(), receivedChunks)
					}
					return "", fmt.Errorf("外部大模型接口返回错误: %s", errMsg)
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
							return "", err
						}
					}
				} else if nonStreamResp.Response != "" {
					receivedChunks++
					if err := onChunk(nonStreamResp.Response); err != nil {
						return "", err
					}
				}
			}
		}
	}

	if receivedChunks == 0 {
		return "", fmt.Errorf("外部大模型接口响应成功 (HTTP 200)，但返回内容全文为空 (未收到有效数据流或字段未匹配)。请检查大模型提示词敏感度、模型上下文限制或输出字段格式")
	}

	return finishReason, nil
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
			(strings.Contains(lowerBody, "token") && strings.Contains(lowerBody, "exceed")) {
			return fmt.Errorf("外部大模型上下文 Token 窗口超限 (%d: %s)。Prompt 长度超过了当前模型允许的最大上下文窗口，请减少单次诊断范围或选用支持更大上下文的模型 (如 32k/64k/128k)", statusCode, bodyStr)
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
