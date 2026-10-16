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

func TestAIConfig_MultiModel_CRUD_And_Switch(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_multi_model_*")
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
	token := "test-multi-model-token"
	srv.sessions.Store(token, "modeluser")
	_ = st.SaveUser(&model.User{Username: "modeluser", Role: model.RoleUser})

	// 1. Initial GET - should return default temperature
	reqGet := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqGet.Header.Set("Authorization", "Bearer "+token)
	wGet := httptest.NewRecorder()
	srv.handleAIConfig(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET /api/ai/config failed: %d, body: %s", wGet.Code, wGet.Body.String())
	}
	var getResp map[string]interface{}
	if err := json.Unmarshal(wGet.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("unmarshal GET response failed: %v", err)
	}
	if temp, ok := getResp["temperature"].(float64); !ok || temp < 0.3 || temp > 0.4 {
		t.Errorf("expected default temperature around 0.35, got: %v", getResp["temperature"])
	}

	// 2. POST to configure 2 models with custom temperature
	tempVal1 := 0.20
	tempVal2 := 0.70
	postPayload := model.AIConfig{
		Enabled:     true,
		Temperature: &tempVal1,
		Models: []model.AIModelProfile{
			{
				ID:          "m-fast",
				Name:        "快速推理模型",
				Provider:    "openai",
				BaseURL:     "https://api.openai.com/v1",
				Model:       "gpt-4o-mini",
				APIKey:      "sk-fast-secret-key-12345",
				Temperature: &tempVal1,
			},
			{
				ID:          "m-deep",
				Name:        "深度根因模型",
				Provider:    "deepseek",
				BaseURL:     "https://api.deepseek.com/v1",
				Model:       "deepseek-reasoner",
				APIKey:      "sk-deep-secret-key-67890",
				Temperature: &tempVal2,
			},
		},
		ActiveModelID: "m-fast",
	}

	postBytes, _ := json.Marshal(postPayload)
	reqPost := httptest.NewRequest(http.MethodPost, "/api/ai/config", bytes.NewBuffer(postBytes))
	reqPost.Header.Set("Authorization", "Bearer "+token)
	wPost := httptest.NewRecorder()
	srv.handleAIConfig(wPost, reqPost)
	if wPost.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/config failed: %d, body: %s", wPost.Code, wPost.Body.String())
	}

	// Check stored config in store
	userCfg, isCustom := srv.aiSvc.GetEffectiveConfig("modeluser")
	if !isCustom {
		t.Fatalf("expected custom config for modeluser")
	}
	if userCfg.Model != "gpt-4o-mini" {
		t.Errorf("expected active model gpt-4o-mini, got %s", userCfg.Model)
	}
	if userCfg.GetEffectiveTemperature() != 0.20 {
		t.Errorf("expected active temperature 0.20, got %f", userCfg.GetEffectiveTemperature())
	}
	if len(userCfg.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(userCfg.Models))
	}

	// 3. GET /api/ai/config again to ensure API keys in models list are masked
	reqGet2 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqGet2.Header.Set("Authorization", "Bearer "+token)
	wGet2 := httptest.NewRecorder()
	srv.handleAIConfig(wGet2, reqGet2)
	var getResp2 struct {
		ActiveModelID string                 `json:"active_model_id"`
		Temperature   float64                `json:"temperature"`
		Models        []model.AIModelProfile `json:"models"`
	}
	_ = json.Unmarshal(wGet2.Body.Bytes(), &getResp2)
	if getResp2.ActiveModelID != "m-fast" {
		t.Errorf("expected active_model_id m-fast, got %s", getResp2.ActiveModelID)
	}
	if len(getResp2.Models) != 2 {
		t.Fatalf("expected 2 models in GET resp, got %d", len(getResp2.Models))
	}
	for _, m := range getResp2.Models {
		if !strings.Contains(m.APIKey, "****") {
			t.Errorf("expected masked api_key for model %s, got %s", m.ID, m.APIKey)
		}
	}

	// 4. Test Switch active model via handleAIConfigSwitch
	switchPayload := `{"model_id": "m-deep"}`
	reqSwitch := httptest.NewRequest(http.MethodPost, "/api/ai/config/switch", bytes.NewBufferString(switchPayload))
	reqSwitch.Header.Set("Authorization", "Bearer "+token)
	wSwitch := httptest.NewRecorder()
	srv.handleAIConfigSwitch(wSwitch, reqSwitch)
	if wSwitch.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/config/switch failed: %d, body: %s", wSwitch.Code, wSwitch.Body.String())
	}

	// Verify switched state
	userCfgAfter, _ := srv.aiSvc.GetEffectiveConfig("modeluser")
	if userCfgAfter.ActiveModelID != "m-deep" {
		t.Errorf("expected active model ID m-deep, got %s", userCfgAfter.ActiveModelID)
	}
	if userCfgAfter.Model != "deepseek-reasoner" {
		t.Errorf("expected active model deepseek-reasoner, got %s", userCfgAfter.Model)
	}
	if userCfgAfter.APIKey != "sk-deep-secret-key-67890" {
		t.Errorf("expected unmasked key sk-deep-secret-key-67890 preserved, got %s", userCfgAfter.APIKey)
	}
	if userCfgAfter.GetEffectiveTemperature() != 0.70 {
		t.Errorf("expected temperature 0.70, got %f", userCfgAfter.GetEffectiveTemperature())
	}

	// 5. Test updating config with masked keys preserves original secrets
	maskedUpdatePayload := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "m-deep",
		Models: []model.AIModelProfile{
			{
				ID:       "m-fast",
				Name:     "快速推理模型-已重命名",
				Provider: "openai",
				BaseURL:  "https://api.openai.com/v1",
				Model:    "gpt-4o-mini",
				APIKey:   "sk-f****12345", // 掩码
			},
			{
				ID:       "m-deep",
				Name:     "深度根因模型",
				Provider: "deepseek",
				BaseURL:  "https://api.deepseek.com/v1",
				Model:    "deepseek-reasoner",
				APIKey:   "sk-d****67890", // 掩码
			},
		},
	}
	maskedBytes, _ := json.Marshal(maskedUpdatePayload)
	reqUpdateMasked := httptest.NewRequest(http.MethodPost, "/api/ai/config", bytes.NewBuffer(maskedBytes))
	reqUpdateMasked.Header.Set("Authorization", "Bearer "+token)
	wUpdateMasked := httptest.NewRecorder()
	srv.handleAIConfig(wUpdateMasked, reqUpdateMasked)
	if wUpdateMasked.Code != http.StatusOK {
		t.Fatalf("POST update with masked keys failed: %d, body: %s", wUpdateMasked.Code, wUpdateMasked.Body.String())
	}

	userCfgUnmasked, _ := srv.aiSvc.GetEffectiveConfig("modeluser")
	if userCfgUnmasked.Models[0].Name != "快速推理模型-已重命名" {
		t.Errorf("expected updated name, got %s", userCfgUnmasked.Models[0].Name)
	}
	if userCfgUnmasked.Models[0].APIKey != "sk-fast-secret-key-12345" {
		t.Errorf("expected unmasked secret key preserved for m-fast, got %s", userCfgUnmasked.Models[0].APIKey)
	}
	if userCfgUnmasked.Models[1].APIKey != "sk-deep-secret-key-67890" {
		t.Errorf("expected unmasked secret key preserved for m-deep, got %s", userCfgUnmasked.Models[1].APIKey)
	}
}

