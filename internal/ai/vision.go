package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// VisionImage holds one inline base64-encoded image for multimodal chat completions.
type VisionImage struct {
	Name       string `json:"name,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	Base64Data string `json:"base64_data"`
}

// CompleteVisionAnalysis calls an OpenAI-compatible multimodal /chat/completions endpoint
// with inline data-URI images and returns the text response and token usage.
func (s *Service) CompleteVisionAnalysis(ctx context.Context, username, system, prompt string, images []VisionImage) (string, TokenUsage, error) {
	if s == nil {
		return "", TokenUsage{}, fmt.Errorf("AI 服务未初始化")
	}
	if len(images) == 0 {
		return "", TokenUsage{}, fmt.Errorf("未提供待分析图片")
	}
	_, cfg := s.getClientForUser(username)
	if !cfg.Enabled || !cfg.IsConfigured() {
		return "", TokenUsage{}, fmt.Errorf("未配置可用的 AI 视觉模型")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return "", TokenUsage{}, fmt.Errorf("未配置外部大模型服务地址 (BaseURL)")
	}
	modelName := strings.TrimSpace(cfg.Model)
	if modelName == "" {
		return "", TokenUsage{}, fmt.Errorf("未配置视觉模型名称")
	}

	userParts := []map[string]interface{}{
		{"type": "text", "text": strings.TrimSpace(prompt)},
	}
	for _, img := range images {
		b64 := strings.TrimSpace(img.Base64Data)
		if b64 == "" {
			continue
		}
		mime := strings.TrimSpace(img.MimeType)
		if mime == "" {
			mime = "image/png"
		}
		url := b64
		if !strings.HasPrefix(url, "data:") {
			url = "data:" + mime + ";base64," + b64
		}
		userParts = append(userParts, map[string]interface{}{
			"type": "image_url",
			"image_url": map[string]string{
				"url": url,
			},
		})
	}
	if len(userParts) == 1 {
		return "", TokenUsage{}, fmt.Errorf("图片内容为空")
	}

	messages := []map[string]interface{}{}
	if strings.TrimSpace(system) != "" {
		messages = append(messages, map[string]interface{}{
			"role":    "system",
			"content": strings.TrimSpace(system),
		})
	}
	messages = append(messages, map[string]interface{}{
		"role":    "user",
		"content": userParts,
	})

	reqBody := map[string]interface{}{
		"model":    modelName,
		"messages": messages,
		"stream":   false,
	}
	if cfg.MaxTokens > 0 {
		reqBody["max_tokens"] = cfg.MaxTokens
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", TokenUsage{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return "", TokenUsage{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}

	client := s.newClient(cfg).httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", TokenUsage{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", TokenUsage{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", TokenUsage{}, fmt.Errorf("视觉模型请求失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage TokenUsage `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", TokenUsage{}, fmt.Errorf("解析视觉模型响应失败: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", parsed.Usage, fmt.Errorf("视觉模型返回空结果")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), parsed.Usage, nil
}
