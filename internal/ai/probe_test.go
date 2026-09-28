package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestTestConnection_EmptyBaseURL(t *testing.T) {
	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  "",
	}

	res, err := TestConnection(context.Background(), cfg)
	if err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	if res.Success {
		t.Errorf("expected failure for empty BaseURL, got true")
	}
	if !strings.Contains(res.Message, "未配置外部大模型服务地址") {
		t.Errorf("unexpected message: %s", res.Message)
	}
}

func TestTestConnection_InvalidURL(t *testing.T) {
	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  "ftp://invalid-url.com",
	}

	res, err := TestConnection(context.Background(), cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Success {
		t.Errorf("expected failure for invalid url schema")
	}
	if !strings.Contains(res.Message, "Base URL 格式无效") {
		t.Errorf("unexpected message: %s", res.Message)
	}
}

func TestTestConnection_SuccessHTTP(t *testing.T) {
	// 模拟远程兼容 OpenAI / Ollama 的推理服务
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-secret-key" {
			http.Error(w, `{"error":{"message":"Invalid API Key"}}`, http.StatusUnauthorized)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{
						"role":    "assistant",
						"content": "pong",
					},
				},
			},
			"usage": map[string]int{
				"total_tokens": 2,
			},
		})
	}))
	defer server.Close()

	cfg := model.AIConfig{
		Enabled:    true,
		Provider:   "openai",
		BaseURL:    server.URL,
		Model:      "deepseek-chat",
		APIKey:     "test-secret-key",
		TimeoutSec: 5,
	}

	res, err := TestConnection(context.Background(), cfg)
	if err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}
	if !res.Success {
		t.Errorf("expected success, got false: %s - %s", res.Message, res.Details)
	}
	if !strings.Contains(res.Message, "连接成功") {
		t.Errorf("expected message to mention success, got: %s", res.Message)
	}
	if !strings.Contains(res.Details, "pong") {
		t.Errorf("expected details to contain pong, got: %s", res.Details)
	}
}

func TestTestConnection_401Unauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"Unauthorized: invalid api key"}}`, http.StatusUnauthorized)
	}))
	defer server.Close()

	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "deepseek-chat",
		APIKey:   "bad-key",
	}

	res, err := TestConnection(context.Background(), cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Success {
		t.Errorf("expected failure on 401")
	}
	if !strings.Contains(res.Message, "401") {
		t.Errorf("expected message to mention 401, got: %s", res.Message)
	}
}

func TestTestConnection_404NotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()

	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  server.URL + "/invalid-path",
		Model:    "unknown-model",
	}

	res, err := TestConnection(context.Background(), cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Success {
		t.Errorf("expected failure on 404")
	}
	if !strings.Contains(res.Message, "404") {
		t.Errorf("expected message to mention 404, got: %s", res.Message)
	}
}

func TestTestConnection_ConnectionRefused(t *testing.T) {
	// 使用一个未监听的本地域名和端口
	cfg := model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    "http://127.0.0.1:59999/v1",
		Model:      "deepseek-r1:70b",
		TimeoutSec: 1,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res, err := TestConnection(ctx, cfg)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.Success {
		t.Errorf("expected connection refused failure")
	}
	if !strings.Contains(res.Message, "连接失败") {
		t.Errorf("expected message to indicate connection failure, got: %s", res.Message)
	}
}
