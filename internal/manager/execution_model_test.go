package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

func executionTestRuntime(t *testing.T, s *Server) model.DiagnosisRuntime {
	t.Helper()
	hash := sha256.Sum256([]byte("proxy-token"))
	rt := model.DiagnosisRuntime{ID: "proxy-host", Name: "模型执行节点", Approved: true, ModelProxy: true, LastSeen: time.Now(), TokenHash: hex.EncodeToString(hash[:]), Agents: []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true}}}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	return rt
}

func aiConfigRequest(s *Server, method, path string, body interface{}) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer admin-token")
	w := httptest.NewRecorder()
	s.handleAIConfig(w, r)
	return w
}

func TestExecutionModelConfigAndRoundTrip(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	cfg := model.AIConfig{Enabled: true, Provider: model.AIProviderExecutionClient, RuntimeID: rt.ID, ExecutorID: "api", BaseURL: "https://unused.invalid", APIKey: "must-not-retain", TimeoutSec: 15}
	w := aiConfigRequest(s, "POST", "/api/ai/config", cfg)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	saved, custom := s.aiSvc.GetEffectiveConfig("admin")
	if !custom || !saved.IsConfigured() || saved.BaseURL != "" || saved.APIKey != "" || saved.Models[0].APIKey != "" || saved.Models[0].RuntimeID != rt.ID {
		t.Fatalf("bad persisted config: %+v", saved)
	}
	w = aiConfigRequest(s, "GET", "/api/ai/config", nil)
	if !strings.Contains(w.Body.String(), `"configured":true`) || !strings.Contains(w.Body.String(), `"runtime_id":"proxy-host"`) {
		t.Fatalf("get: %s", w.Body)
	}

	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if len(req.Messages) != 2 || req.Messages[0].Content != "测试系统职责" || req.Messages[1].Content != "测试客户需求" {
			t.Errorf("prompts lost: %+v", req)
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": "代理模型响应"}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer modelServer.Close()
	manager := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer manager.Close()
	client := diagnosisclient.Client{ManagerURL: manager.URL, Token: "proxy-token", WorkDir: t.TempDir(), Model: model.AIConfig{Provider: "ollama", BaseURL: modelServer.URL, Model: "mock", ContextWindow: 32768}, MaxConcurrency: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	answer, usage, err := s.aiSvc.CompleteDiagnosis(ctx, "admin", "测试系统职责", "测试客户需求")
	if err != nil || answer != "代理模型响应" || usage.TotalTokens != 15 {
		t.Fatalf("round trip: %q %+v %v", answer, usage, err)
	}
	cancel()
	<-done
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	if len(s.modelProxyRequests) != 0 {
		t.Fatal("completed request retained")
	}
}

func TestExecutionModelRoutingAndCancellation(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	cfg := model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: rt.ID, ExecutorID: "api"}
	for _, alter := range []func(*model.DiagnosisRuntime){
		func(rt *model.DiagnosisRuntime) { rt.Approved = false },
		func(rt *model.DiagnosisRuntime) { rt.ModelProxy = false },
		func(rt *model.DiagnosisRuntime) { rt.LastSeen = time.Now().Add(-2 * time.Minute) },
		func(rt *model.DiagnosisRuntime) { rt.Agents[0].Available = false },
	} {
		invalid := rt
		invalid.Agents = append([]model.DiagnosisCapability(nil), rt.Agents...)
		alter(&invalid)
		if err := s.store.SaveDiagnosisRuntime(invalid); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.completeExecutionModel(context.Background(), cfg, model.ExecutionModelRequest{Prompt: "test"}); err == nil {
			t.Fatal("unavailable runtime accepted")
		}
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := s.completeExecutionModel(ctx, cfg, model.ExecutionModelRequest{Prompt: "original request"})
		done <- err
	}()
	var task *diagnosis.Task
	timeout := time.After(2 * time.Second)
	for task == nil {
		if s.claimExecutionModel(model.DiagnosisRuntime{ID: "other-host", ModelProxy: true}) != nil {
			t.Fatal("request delivered to wrong runtime")
		}
		old := rt
		old.ModelProxy = false
		if s.claimExecutionModel(old) != nil {
			t.Fatal("request delivered to legacy client")
		}
		task = s.claimExecutionModel(rt)
		if task == nil {
			select {
			case <-timeout:
				t.Fatal("request not queued")
			case <-time.After(time.Millisecond):
			}
		}
	}
	if s.claimExecutionModel(rt) != nil {
		t.Fatal("request claimed twice")
	}
	body := map[string]string{"request_id": task.Run.ID, "text": "forged"}
	other := rt
	other.ID = "other-host"
	data, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	s.handleExecutionModelComplete(w, httptest.NewRequest("POST", "/", bytes.NewReader(data)), other)
	if w.Code != 409 {
		t.Fatalf("wrong runtime completed request: %d", w.Code)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
	w = diagnosisRequest(s, "POST", "client/model-complete", "proxy-token", body)
	if w.Code != 409 {
		t.Fatalf("stale completion: %d %s", w.Code, w.Body)
	}
}

func TestExecutionRuntimeList(t *testing.T) {
	s, _ := diagnosisServer(t)
	executionTestRuntime(t, s)
	r := httptest.NewRequest("GET", "/api/ai/execution-runtimes", nil)
	w := httptest.NewRecorder()
	s.handleAIExecutionRuntimes(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	r.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	s.handleAIExecutionRuntimes(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"model_proxy":true`) || strings.Contains(w.Body.String(), "proxy-token") {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
}
