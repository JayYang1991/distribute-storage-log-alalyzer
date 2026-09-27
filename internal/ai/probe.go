package ai

import (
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

// TestResult 大模型配置连通性探测结果
type TestResult struct {
	Success   bool   `json:"success"`
	LatencyMs int64  `json:"latency_ms"`
	Model     string `json:"model"`
	Message   string `json:"message"`
	Details   string `json:"details,omitempty"`
}

// TestConnection 针对指定 AIConfig 执行轻量级探针探测，验证网络通畅度、凭据合法性与模型可用性
func TestConnection(ctx context.Context, cfg model.AIConfig) (*TestResult, error) {
	start := time.Now()

	// 1. 自研内置启发式推理引擎: 纯 Go 离线计算，无需外部网络和 GPU，瞬时就绪
	if cfg.Provider == "mock" || strings.TrimSpace(cfg.BaseURL) == "" {
		return &TestResult{
			Success:   true,
			LatencyMs: 1,
			Model:     "builtin-heuristic:v2",
			Message:   "自研内置启发式推理引擎已就绪 (开箱即用，0延迟，无需GPU)",
			Details:   "支持离线因果时序分析、Mermaid 流程图投影与标准化排障指令生成。",
		}, nil
	}

	// 2. 外部大模型接口探测 (Ollama / vLLM / OpenAI 兼容接口)
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return &TestResult{
			Success:   false,
			LatencyMs: 0,
			Model:     cfg.Model,
			Message:   "Base URL 格式无效: 必须以 http:// 或 https:// 开头",
		}, nil
	}

	modelName := strings.TrimSpace(cfg.Model)
	if modelName == "" {
		modelName = "deepseek-r1:70b"
	}

	// 构造极简 probe 请求 (max_tokens=1)
	url := baseURL + "/chat/completions"
	payload := map[string]interface{}{
		"model": modelName,
		"messages": []map[string]string{
			{"role": "user", "content": "ping"},
		},
		"max_tokens": 1,
		"stream":     false,
	}

	bodyData, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化探测请求失败: %w", err)
	}

	// 设置探针专用超时时间 (优先使用配置值，最长 10 秒以避免前端长久挂起)
	probeTimeout := 10 * time.Second
	if cfg.TimeoutSec > 0 && time.Duration(cfg.TimeoutSec)*time.Second < probeTimeout {
		probeTimeout = time.Duration(cfg.TimeoutSec) * time.Second
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodPost, url, bytes.NewReader(bodyData))
	if err != nil {
		return nil, fmt.Errorf("创建探测请求失败: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(cfg.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	}

	client := &http.Client{
		Timeout: probeTimeout,
	}

	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()

	if err != nil {
		errMsg := err.Error()
		if strings.Contains(errMsg, "connection refused") {
			errMsg = fmt.Sprintf("无法连接至服务 [%s]: 目标端口未监听或服务未启动", baseURL)
		} else if strings.Contains(errMsg, "deadline exceeded") || strings.Contains(errMsg, "timeout") {
			errMsg = fmt.Sprintf("连接目标服务超时 (%dms): 请检查网络代理或防火墙设置", latency)
		}
		return &TestResult{
			Success:   false,
			LatencyMs: latency,
			Model:     modelName,
			Message:   "网络探测连接失败",
			Details:   errMsg,
		}, nil
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)

	// 处理 HTTP 响应状态
	switch resp.StatusCode {
	case http.StatusOK:
		var completionResp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				TotalTokens int `json:"total_tokens"`
			} `json:"usage"`
		}

		replySample := "响应正常"
		if err := json.Unmarshal(respBody, &completionResp); err == nil && len(completionResp.Choices) > 0 {
			content := strings.TrimSpace(completionResp.Choices[0].Message.Content)
			if content != "" {
				replySample = fmt.Sprintf("探针响应: %q", content)
			}
		}

		return &TestResult{
			Success:   true,
			LatencyMs: latency,
			Model:     modelName,
			Message:   fmt.Sprintf("模型服务连接成功！推理响应正常 (耗时 %d ms)", latency),
			Details:   replySample,
		}, nil

	case http.StatusUnauthorized, http.StatusForbidden:
		return &TestResult{
			Success:   false,
			LatencyMs: latency,
			Model:     modelName,
			Message:   fmt.Sprintf("接口鉴权失败 (HTTP %d)", resp.StatusCode),
			Details:   "API Key 无效、已过期或无权调用该模型，请检查凭据设置。",
		}, nil

	case http.StatusNotFound:
		return &TestResult{
			Success:   false,
			LatencyMs: latency,
			Model:     modelName,
			Message:   "接口路径或目标模型未找到 (HTTP 404)",
			Details:   fmt.Sprintf("请确认 Base URL 路径是否正确 (需包含 /v1)，以及模型 [%s] 是否已下载或部署。", modelName),
		}, nil

	default:
		// 其他错误，提取错误消息
		var errObj struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		detailMsg := string(respBody)
		if err := json.Unmarshal(respBody, &errObj); err == nil && errObj.Error.Message != "" {
			detailMsg = errObj.Error.Message
		}
		if len(detailMsg) > 200 {
			detailMsg = detailMsg[:200] + "..."
		}

		return &TestResult{
			Success:   false,
			LatencyMs: latency,
			Model:     modelName,
			Message:   fmt.Sprintf("模型接口返回异常状态 (HTTP %d)", resp.StatusCode),
			Details:   detailMsg,
		}, nil
	}
}
