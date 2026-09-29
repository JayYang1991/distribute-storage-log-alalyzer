package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestFormatLLMNetworkError_TimeoutMidStream(t *testing.T) {
	rawErr := errors.New("context deadline exceeded (Client.Timeout or context cancellation while reading body)")
	formatted := formatLLMNetworkError(rawErr, 120, 5)

	if formatted == nil {
		t.Fatalf("expected non-nil error")
	}
	errStr := formatted.Error()
	if !strings.Contains(errStr, "外部大模型推理超时") {
		t.Errorf("expected '外部大模型推理超时', got: %s", errStr)
	}
	if !strings.Contains(errStr, "已耗时超过 120 秒，输出在接收中途中断") {
		t.Errorf("expected mention of 120 seconds and midstream interruption, got: %s", errStr)
	}
	if !strings.Contains(errStr, "1800 秒 / 30 分钟") {
		t.Errorf("expected recommendation to increase timeout, got: %s", errStr)
	}
}

func TestFormatLLMNetworkError_TimeoutFirstToken(t *testing.T) {
	rawErr := errors.New("net/http: timeout awaiting headers (Client.Timeout exceeded)")
	formatted := formatLLMNetworkError(rawErr, 60, 0)

	if formatted == nil {
		t.Fatalf("expected non-nil error")
	}
	errStr := formatted.Error()
	if !strings.Contains(errStr, "外部大模型响应超时") {
		t.Errorf("expected '外部大模型响应超时', got: %s", errStr)
	}
	if !strings.Contains(errStr, "等待首字响应已超过 60 秒") {
		t.Errorf("expected mention of 60 seconds first token wait, got: %s", errStr)
	}
	if !strings.Contains(errStr, "排队积压严重或首字推理计算过慢") {
		t.Errorf("expected mention of queuing or slow first token, got: %s", errStr)
	}
}

func TestFormatLLMNetworkError_ContextCanceled(t *testing.T) {
	rawErr := context.Canceled
	formatted := formatLLMNetworkError(rawErr, 120, 2)

	if formatted == nil {
		t.Fatalf("expected non-nil error")
	}
	errStr := formatted.Error()
	if !strings.Contains(errStr, "外部大模型交互连接被客户端或代理提前中断") {
		t.Errorf("expected cancellation explanation, got: %s", errStr)
	}
	if !strings.Contains(errStr, "Nginx proxy_read_timeout") {
		t.Errorf("expected mention of Nginx proxy_read_timeout, got: %s", errStr)
	}
}

func TestFormatLLMNetworkError_ConnectionRefused(t *testing.T) {
	rawErr := errors.New("dial tcp 127.0.0.1:11434: connect: connection refused")
	formatted := formatLLMNetworkError(rawErr, 120, 0)

	if formatted == nil {
		t.Fatalf("expected non-nil error")
	}
	errStr := formatted.Error()
	if !strings.Contains(errStr, "无法连接至外部大模型服务") || !strings.Contains(errStr, "目标端口未监听") {
		t.Errorf("expected connection refused guidance, got: %s", errStr)
	}
}

func TestFormatHTTPStatusError_ContextLengthExceeded(t *testing.T) {
	body := []byte(`{"error":{"message":"This model's maximum context length is 32768 tokens. However, your messages resulted in 35000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`)
	formatted := formatHTTPStatusError(400, body, "deepseek-r1:70b")

	if formatted == nil {
		t.Fatalf("expected non-nil error")
	}
	errStr := formatted.Error()
	if !strings.Contains(errStr, "外部大模型上下文 Token 窗口超限") {
		t.Errorf("expected context length exceeded warning, got: %s", errStr)
	}
	if !strings.Contains(errStr, "32k/64k/128k") {
		t.Errorf("expected larger context recommendation, got: %s", errStr)
	}
}

func TestFormatHTTPStatusError_OtherStatuses(t *testing.T) {
	// 401
	err401 := formatHTTPStatusError(401, []byte("Invalid API Key"), "gpt-4")
	if !strings.Contains(err401.Error(), "外部大模型身份鉴权失败") {
		t.Errorf("expected auth error for 401, got: %s", err401.Error())
	}

	// 404
	err404 := formatHTTPStatusError(404, []byte("model not found"), "custom-model")
	if !strings.Contains(err404.Error(), "外部大模型未找到目标服务或模型") || !strings.Contains(err404.Error(), "custom-model") {
		t.Errorf("expected not found for 404, got: %s", err404.Error())
	}

	// 429
	err429 := formatHTTPStatusError(429, []byte("Rate limit reached"), "deepseek")
	if !strings.Contains(err429.Error(), "外部大模型请求频次超限或配额耗尽") {
		t.Errorf("expected rate limit for 429, got: %s", err429.Error())
	}

	// 500
	err500 := formatHTTPStatusError(500, []byte("Internal server error"), "ollama")
	if !strings.Contains(err500.Error(), "外部大模型服务端异常") {
		t.Errorf("expected server error for 500, got: %s", err500.Error())
	}
}

func TestStreamChat_EndToEnd_ContextLengthError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":{"message":"maximum context length exceeded","code":"context_length_exceeded"}}`)
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 5,
	})

	err := client.StreamChat(context.Background(), "test prompt", AssemblyResult{}, func(chunk string) error {
		return nil
	})

	if err == nil {
		t.Fatalf("expected error from StreamChat, got nil")
	}
	if !strings.Contains(err.Error(), "外部大模型上下文 Token 窗口超限") {
		t.Errorf("expected context length exceeded translation, got: %s", err.Error())
	}
}

func TestStreamChat_EndToEnd_TimeoutFriendlyError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模拟慢速响应，超过客户端设置的超时时间
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer server.Close()

	// 设置极短超时 50ms
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 1,
	})

	err := client.StreamChat(ctx, "test prompt", AssemblyResult{}, func(chunk string) error {
		return nil
	})

	if err == nil {
		t.Fatalf("expected timeout error from StreamChat, got nil")
	}
	if !strings.Contains(err.Error(), "外部大模型响应超时") && !strings.Contains(err.Error(), "外部大模型推理超时") {
		t.Errorf("expected friendly timeout error, got: %s", err.Error())
	}
}

func TestStreamChat_AdaptiveParsing_NoSpaceAndReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 模拟无空格 SSE 与 reasoning 变体字段
		_, _ = fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"reasoning\":\"thinking step 1\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"content\":\"conclusion text\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data:[DONE]\n\n")
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	var collected []string
	err := client.StreamChat(context.Background(), "test prompt", AssemblyResult{}, func(chunk string) error {
		collected = append(collected, chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := strings.Join(collected, "")
	if !strings.Contains(combined, "thinking step 1") {
		t.Errorf("expected reasoning 'thinking step 1', got: %s", combined)
	}
	if !strings.Contains(combined, "conclusion text") {
		t.Errorf("expected content 'conclusion text', got: %s", combined)
	}
}

func TestStreamChat_AdaptiveParsing_NonStreamingFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// 模拟上游直接返回一次性普通 JSON，不走 SSE
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"fallback direct answer"}}]}`)
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	var collected []string
	err := client.StreamChat(context.Background(), "test prompt", AssemblyResult{}, func(chunk string) error {
		collected = append(collected, chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := strings.Join(collected, "")
	if combined != "fallback direct answer" {
		t.Errorf("expected fallback content, got: %s", combined)
	}
}

func TestStreamChat_EmptyStreamResponseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 模拟大模型返回 200 OK，但内容全为空
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	err := client.StreamChat(context.Background(), "test prompt", AssemblyResult{}, func(chunk string) error {
		return nil
	})

	if err == nil {
		t.Fatalf("expected error for empty stream response, got nil")
	}
	if !strings.Contains(err.Error(), "返回内容全文为空") {
		t.Errorf("expected empty stream warning error, got: %s", err.Error())
	}
}

func TestStreamChat_SSEStreamErrorTranslation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected flusher")
		}

		// 模拟先成功吐出几个有效 chunk (类似输出了 10000+ 字符)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"历史输出第一段...\"}}]}\n\n")
		flusher.Flush()

		// 模拟上游网关超时报错
		_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"Stream error: context deadline exceeded (Client.Timeout or context cancellation while reading body)\"}}\n\n")
		flusher.Flush()
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		BaseURL:    server.URL,
		Model:      "test-model",
		TimeoutSec: 120,
	})

	var collected []string
	err := client.StreamChat(context.Background(), "test prompt", AssemblyResult{}, func(chunk string) error {
		collected = append(collected, chunk)
		return nil
	})

	if err == nil {
		t.Fatalf("expected error from SSE stream timeout, got nil")
	}

	// 验证收集到了中断前的历史内容
	if len(collected) == 0 || collected[0] != "历史输出第一段..." {
		t.Errorf("expected historical chunks preserved, got: %v", collected)
	}

	// 验证转译后的友好提示
	errStr := err.Error()
	if !strings.Contains(errStr, "外部大模型推理超时") || !strings.Contains(errStr, "上游代理/网关超时设置过短") {
		t.Errorf("expected friendly gateway timeout explanation, got: %s", errStr)
	}
}
