package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestAIConfigInheritedReadiness(t *testing.T) {
	srv, _, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	cfg := srv.aiSvc.GetConfig()
	cfg.APIKey, cfg.MaxTokens, cfg.ContextWindow = "system-secret-for-inheritance-test", 65536, 65536
	if err := srv.aiSvc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		if strings.HasPrefix(path, "/api/ai/config/switch") {
			srv.handleAIConfigSwitch(w, r)
		} else {
			srv.handleAIConfig(w, r)
		}
		return w
	}
	for _, token := range []string{"token-admin", "token-alice", "token-bob"} {
		w := request(http.MethodGet, "/api/ai/config", "", token)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("effective configuration response may be cached")
		}
		var data map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil {
			t.Fatalf("configuration read: %d %s", w.Code, w.Body.String())
		}
		if data["configured"] != true || data["is_custom"] != false || data["max_tokens"] != float64(65536) || data["context_window"] != float64(65536) {
			t.Fatalf("invalid inherited state: %+v", data)
		}
		if data["base_url"] != "" || data["api_key"] != "" || data["model"] != "" || strings.Contains(w.Body.String(), cfg.APIKey) {
			t.Fatal("inherited response exposed system configuration")
		}
	}
	if err := st.SaveUserAIConfig("alice", &model.AIConfig{Model: "old-empty", BaseURL: " "}); err != nil {
		t.Fatal(err)
	}
	w := request(http.MethodGet, "/api/ai/config", "", "token-alice")
	if !strings.Contains(w.Body.String(), `"configured":true`) || !strings.Contains(w.Body.String(), `"is_custom":false`) {
		t.Fatalf("empty legacy config blocked inheritance: %s", w.Body.String())
	}
	w = request(http.MethodPost, "/api/ai/config/switch", `{"model_id":"default","scope":"user"}`, "token-alice")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("inherited configuration cloned by switch: %d %s", w.Code, w.Body.String())
	}
	personal := model.AIConfig{BaseURL: "http://personal-ai.invalid/v1", Model: "personal-model", ContextWindow: 32768}
	payload, _ := json.Marshal(personal)
	w = request(http.MethodPost, "/api/ai/config", string(payload), "token-alice")
	if w.Code != http.StatusOK {
		t.Fatalf("personal save: %s", w.Body.String())
	}
	saved, err := st.GetUserAIConfig("alice")
	if err != nil {
		t.Fatal(err)
	}
	if saved.APIKey != "" || len(saved.Models) != 1 || saved.Models[0].APIKey != "" {
		t.Fatal("personal endpoint inherited global credential")
	}
	if saved.ContextWindow != 32768 || saved.Models[0].ContextWindow != 32768 {
		t.Fatal("context limit was not persisted in root/profile")
	}
	w = request(http.MethodGet, "/api/ai/config", "", "token-alice")
	if !strings.Contains(w.Body.String(), `"context_window":32768`) {
		t.Fatalf("context limit lost on refresh: %s", w.Body.String())
	}
	for _, invalid := range []string{`{"context_window":-1}`, `{"models":[{"context_window":-1}]}`} {
		w = request(http.MethodPost, "/api/ai/config", invalid, "token-alice")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid context accepted: %d", w.Code)
		}
	}
	w = request(http.MethodPost, "/api/ai/config", `{}`, "token-alice")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"is_custom":false`) {
		t.Fatalf("blank personal config did not reset: %s", w.Body.String())
	}
	if _, err := st.GetUserAIConfig("alice"); err == nil {
		t.Fatal("empty personal config was persisted")
	}
	if err := srv.aiSvc.UpdateConfig(model.AIConfig{}); err != nil {
		t.Fatal(err)
	}
	w = request(http.MethodGet, "/api/ai/config", "", "token-alice")
	if !strings.Contains(w.Body.String(), `"configured":false`) {
		t.Fatalf("missing global model reported configured: %s", w.Body.String())
	}
}

func TestAIConfigProbeDoesNotCopyInheritedCredentials(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	receivedAuth := make(chan string, 1)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			receivedAuth <- r.Header.Get("Authorization")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "ok"}}}})
	}))
	defer endpoint.Close()
	cfg := srv.aiSvc.GetConfig()
	cfg.APIKey = "global-test-secret"
	if err := srv.aiSvc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(model.AIConfig{BaseURL: endpoint.URL, Model: "test-model"})
	r := httptest.NewRequest(http.MethodPost, "/api/ai/config/test", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer token-admin")
	w := httptest.NewRecorder()
	srv.handleAIConfigTest(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("custom endpoint probe failed: %d %s", w.Code, w.Body.String())
	}
	if <-receivedAuth != "" {
		t.Fatal("global credential sent to a new endpoint")
	}
	r = httptest.NewRequest(http.MethodPost, "/api/ai/config/test?effective=true", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer token-alice")
	w = httptest.NewRecorder()
	srv.handleAIConfigTest(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatalf("inherited probe failed: %d %s", w.Code, w.Body.String())
	}
}
