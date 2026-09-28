package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAIConfig_TestConnectionEndpoint(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_ai_cfg_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))
	token := "test-ai-cfg-token"
	srv.sessions.Store(token, "testuser")
	_ = st.SaveUser(&model.User{Username: "testuser", Role: model.RoleUser})

	// 1. 测试未授权访问 (401)
	reqUnauth := httptest.NewRequest(http.MethodPost, "/api/ai/config/test", bytes.NewBufferString(`{}`))
	wUnauth := httptest.NewRecorder()
	srv.handleAIConfigTest(wUnauth, reqUnauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for unauthorized, got %d", wUnauth.Code)
	}

	// 2. 测试探测未配置 BaseURL (返回提示需配置大模型端点)
	mockReqBody, _ := json.Marshal(model.AIConfig{
		Provider: "ollama",
		BaseURL:  "",
	})
	reqMock := httptest.NewRequest(http.MethodPost, "/api/ai/config/test", bytes.NewBuffer(mockReqBody))
	reqMock.Header.Set("Authorization", "Bearer "+token)
	wMock := httptest.NewRecorder()
	srv.handleAIConfigTest(wMock, reqMock)
	if wMock.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty BaseURL test, got %d: %s", wMock.Code, wMock.Body.String())
	}
	var mockResult ai.TestResult
	if err := json.Unmarshal(wMock.Body.Bytes(), &mockResult); err != nil {
		t.Fatalf("unmarshal mock result failed: %v", err)
	}
	if mockResult.Success {
		t.Errorf("expected empty BaseURL test to fail")
	}
	if !strings.Contains(mockResult.Message, "未配置外部大模型服务地址") {
		t.Errorf("unexpected message: %s", mockResult.Message)
	}

	// 3. 测试掩码 Key 自动回填
	// 先给 testuser 保存真实的配置 (带 APIKey)
	realKey := "sk-real-secret-123456"
	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+realKey {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"choices": []map[string]interface{}{
					{"message": map[string]string{"content": "ok"}},
				},
			})
			return
		}
		http.Error(w, "invalid key", http.StatusUnauthorized)
	}))
	defer mockLLMServer.Close()

	// 保存用户专属配置到 store
	_ = st.SaveUserAIConfig("testuser", &model.AIConfig{
		Provider: "openai",
		BaseURL:  mockLLMServer.URL,
		Model:    "deepseek-chat",
		APIKey:   realKey,
	})

	// 前端传入脱敏后的 API Key (带 ****)
	maskedBody, _ := json.Marshal(model.AIConfig{
		Provider: "openai",
		BaseURL:  mockLLMServer.URL,
		Model:    "deepseek-chat",
		APIKey:   "sk-r****3456", // 掩码
	})
	reqMasked := httptest.NewRequest(http.MethodPost, "/api/ai/config/test", bytes.NewBuffer(maskedBody))
	reqMasked.Header.Set("Authorization", "Bearer "+token)
	wMasked := httptest.NewRecorder()
	srv.handleAIConfigTest(wMasked, reqMasked)

	if wMasked.Code != http.StatusOK {
		t.Fatalf("expected 200 for masked key probe, got %d: %s", wMasked.Code, wMasked.Body.String())
	}
	var probeResult ai.TestResult
	_ = json.Unmarshal(wMasked.Body.Bytes(), &probeResult)
	if !probeResult.Success {
		t.Errorf("expected success with masked key fallback, got failure: %s - %s", probeResult.Message, probeResult.Details)
	}
	if !strings.Contains(probeResult.Message, "连接成功") {
		t.Errorf("expected message to mention connection success, got: %s", probeResult.Message)
	}
}
