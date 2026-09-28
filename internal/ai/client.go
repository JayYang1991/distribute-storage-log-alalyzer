package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// StreamCallback 接收大模型流式输出字符片段的回调函数
type StreamCallback func(chunk string) error

// LLMClient 大模型交互网关接口
type LLMClient interface {
	StreamChat(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback) error
}

// Client 统一大模型流式通信客户端
type Client struct {
	cfg        model.AIConfig
	httpClient *http.Client
}

// NewClient 实例化 LLMClient
func NewClient(cfg model.AIConfig) *Client {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// StreamChat 发起流式对话推理 (直接对接外部大模型，失败直接报错，不做任何兜底)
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

	payload := map[string]interface{}{
		"model": modelName,
		"messages": []map[string]string{
			{"role": "system", "content": "你是一位专注于企业自研分布式系统故障分析的顶级内核专家与SRE架构师。"},
			{"role": "user", "content": prompt},
		},
		"stream":      true,
		"temperature": 0.2, // 保持高度确定性与严谨性
	}

	bodyData, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request failed: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyData))
	if err != nil {
		return fmt.Errorf("create request failed: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("外部大模型接口连接失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("外部大模型返回异常状态码 (%d: %s)", resp.StatusCode, string(body))
	}

	// 读取 SSE 数据流
	reader := bufio.NewReader(resp.Body)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}

		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") {
			continue // 忽略空行和 SSE 保持连接注释
		}

		if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				break
			}

			var sseResp struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"delta"`
				} `json:"choices"`
			}

			if err := json.Unmarshal([]byte(data), &sseResp); err == nil {
				if len(sseResp.Choices) > 0 {
					delta := sseResp.Choices[0].Delta
					if delta.ReasoningContent != "" {
						if err := onChunk(delta.ReasoningContent); err != nil {
							return err
						}
					}
					if delta.Content != "" {
						if err := onChunk(delta.Content); err != nil {
							return err
						}
					}
				}
			}
		}
	}

	return nil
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
