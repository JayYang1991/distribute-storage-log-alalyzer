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
	"sync/atomic"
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

func TestAPIForwardConfigAndEndToEnd(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	rt.Agents[0].APIForward = true
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer target-secret" {
			t.Error("lost target credentials")
		}
		var body struct {
			Model       string  `json:"model"`
			Temperature float64 `json:"temperature"`
			Messages    []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "target-model" || body.Temperature != 0.2 || len(body.Messages) != 2 || body.Messages[0].Content != "system" || body.Messages[1].Content != "prompt" {
			t.Errorf("target request parameters changed: %+v", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"forwarded answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer target.Close()
	temperature := 0.2
	cfg := model.AIConfig{Enabled: true, Provider: "openai", APIProxy: true, RuntimeID: rt.ID, ExecutorID: "api", BaseURL: target.URL, APIKey: "target-secret", Model: "target-model", Temperature: &temperature, ContextWindow: 32768, TimeoutSec: 15}
	w := aiConfigRequest(s, "POST", "/api/ai/config", cfg)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	saved, _ := s.aiSvc.GetEffectiveConfig("admin")
	if !saved.APIProxy || saved.BaseURL != target.URL || saved.APIKey != "target-secret" || !saved.Models[0].APIProxy {
		t.Fatal("forward profile lost target settings")
	}
	w = aiConfigRequest(s, "GET", "/api/ai/config", nil)
	if strings.Contains(w.Body.String(), "target-secret") || !strings.Contains(w.Body.String(), `"api_proxy":true`) {
		t.Fatal("credentials leaked or mode lost")
	}
	if requests.Load() != 0 {
		t.Fatal("Manager called target before client started")
	}
	manager := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer manager.Close()
	client := diagnosisclient.Client{ManagerURL: manager.URL, Token: "proxy-token", WorkDir: t.TempDir(), Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", ForwardOnly: true}}, MaxConcurrency: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	answer, usage, err := s.aiSvc.CompleteDiagnosis(ctx, "admin", "system", "prompt")
	if err != nil || answer != "forwarded answer" || usage.TotalTokens != 6 || requests.Load() != 1 {
		t.Fatalf("forwarding: %q %+v %v calls=%d", answer, usage, err, requests.Load())
	}
	cancel()
	<-done
}

func TestAPIForwardRejectsOldAndCommandExecutors(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	cfg := model.AIConfig{Provider: "openai", APIProxy: true, RuntimeID: rt.ID, ExecutorID: "api", BaseURL: "http://model.invalid/v1", Model: "target"}
	if err := s.executionRuntime(cfg, true); err == nil {
		t.Fatal("old client accepted for forwarding")
	}
	rt.Agents[0].APIForward = true
	rt.Agents[0].Kind = "command"
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	if err := s.executionRuntime(cfg, true); err == nil {
		t.Fatal("command executor accepted API credentials")
	}
}

func TestRuntimeGroup_StreamingAndHeterogeneousMatching(t *testing.T) {
	s, _ := diagnosisServer(t)

	// 注册组内节点 1: 不支持 api 转发
	hash1 := sha256.Sum256([]byte("token-1"))
	rt1 := model.DiagnosisRuntime{
		ID:         "rt-node-1",
		Group:      "group-gpu",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(hash1[:]),
		Agents:     []model.DiagnosisCapability{{ID: "codex", Kind: "command", Available: true}},
	}
	if err := s.store.SaveDiagnosisRuntime(rt1); err != nil {
		t.Fatal(err)
	}

	// 注册组内节点 2: 支持 api 转发与 stream
	hash2 := sha256.Sum256([]byte("token-2"))
	rt2 := model.DiagnosisRuntime{
		ID:         "rt-node-2",
		Group:      "group-gpu",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(hash2[:]),
		Agents:     []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true, APIForward: true, APIStream: true}},
	}
	if err := s.store.SaveDiagnosisRuntime(rt2); err != nil {
		t.Fatal(err)
	}

	// 配置 RuntimeGroup
	cfg := model.AIConfig{
		Enabled:      true,
		Provider:     "openai",
		APIProxy:     true,
		RuntimeGroup: "group-gpu",
		ExecutorID:   "api",
		BaseURL:      "http://127.0.0.1:8000/v1",
		Model:        "gpt-4",
	}

	// 节点 1 认领应当失败（没有 api 执行器能力）
	task1, err := s.claimRuntimeTask(rt1)
	if err != nil {
		t.Fatalf("claim rt1: %v", err)
	}
	if task1 != nil {
		t.Fatalf("rt1 should not claim task without matching executor")
	}

	// 发布一个模型代理请求
	id := diagnosis.ID("model-")
	modelReq := model.ExecutionModelRequest{System: "sys", Prompt: "p"}
	pending := &modelProxyRequest{
		runtimeGroup: "group-gpu",
		cfg:          cfg,
		wantStream:   true,
		ctx:          context.Background(),
		response:     make(chan modelProxyResponse, 2),
		task: diagnosis.Task{
			Kind:         "model_proxy",
			JobID:        id,
			ModelRequest: &modelReq,
			Run:          model.DiagnosisRun{ID: id, StartedAt: time.Now().UTC(), Deadline: time.Now().Add(time.Minute)},
			Agent:        model.DiagnosisAgent{ExecutorID: "api"},
		},
	}
	s.modelProxyMu.Lock()
	if s.modelProxyRequests == nil {
		s.modelProxyRequests = make(map[string]*modelProxyRequest)
	}
	s.modelProxyRequests[id] = pending
	s.modelProxyMu.Unlock()

	// 节点 1 尝试认领依然失败
	task1, _ = s.claimRuntimeTask(rt1)
	if task1 != nil {
		t.Fatalf("rt1 without matching executor unexpectedly claimed task")
	}

	// 节点 2 认领应成功，且 Stream 应正确被设为 true
	task2, err := s.claimRuntimeTask(rt2)
	if err != nil {
		t.Fatalf("claim rt2: %v", err)
	}
	if task2 == nil {
		t.Fatalf("rt2 expected to claim task")
	}
	if task2.ModelRequest == nil || !task2.ModelRequest.Stream {
		t.Fatalf("task2 should have Stream=true enabled for RuntimeGroup matching streaming node")
	}
}

func TestModelProxy_LeaseExpiryAndGroupFailover(t *testing.T) {
	s, _ := diagnosisServer(t)

	hash1 := sha256.Sum256([]byte("token-1"))
	rt1 := model.DiagnosisRuntime{
		ID:         "rt-node-1",
		Group:      "failover-group",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(hash1[:]),
		Agents:     []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true, APIForward: true}},
	}
	hash2 := sha256.Sum256([]byte("token-2"))
	rt2 := model.DiagnosisRuntime{
		ID:         "rt-node-2",
		Group:      "failover-group",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(hash2[:]),
		Agents:     []model.DiagnosisCapability{{ID: "api", Kind: "api", Available: true, APIForward: true}},
	}
	_ = s.store.SaveDiagnosisRuntime(rt1)
	_ = s.store.SaveDiagnosisRuntime(rt2)

	cfg := model.AIConfig{
		Provider:     "openai",
		APIProxy:     true,
		RuntimeGroup: "failover-group",
		ExecutorID:   "api",
		BaseURL:      "http://127.0.0.1:8000/v1",
		Model:        "gpt-4",
	}

	id := diagnosis.ID("model-")
	modelReq := model.ExecutionModelRequest{System: "sys", Prompt: "p"}
	pending := &modelProxyRequest{
		runtimeGroup: "failover-group",
		cfg:          cfg,
		wantStream:   false,
		ctx:          context.Background(),
		response:     make(chan modelProxyResponse, 2),
		task: diagnosis.Task{
			Kind:         "model_proxy",
			JobID:        id,
			ModelRequest: &modelReq,
			Run:          model.DiagnosisRun{ID: id, StartedAt: time.Now().UTC(), Deadline: time.Now().Add(time.Minute)},
			Agent:        model.DiagnosisAgent{ExecutorID: "api"},
		},
	}
	s.modelProxyMu.Lock()
	if s.modelProxyRequests == nil {
		s.modelProxyRequests = make(map[string]*modelProxyRequest)
	}
	s.modelProxyRequests[id] = pending
	s.modelProxyMu.Unlock()

	// 节点 1 认领
	t1, _ := s.claimRuntimeTask(rt1)
	if t1 == nil {
		t.Fatalf("expected rt1 to claim task")
	}

	s.modelProxyMu.Lock()
	if !pending.claimed || pending.runtimeID != "rt-node-1" {
		s.modelProxyMu.Unlock()
		t.Fatalf("expected pending claimed by rt-node-1")
	}
	// 模拟租约过期
	pending.setLeaseUntil(time.Now().Add(-1 * time.Second))
	s.modelProxyMu.Unlock()

	// 模拟 streamExecutionModel 租约检查触发漂移
	s.modelProxyMu.Lock()
	if pending.claimed && !pending.completed && time.Now().After(pending.getLeaseUntil()) {
		if pending.runtimeGroup != "" && pending.reclaimCount < 2 && pending.lastSequence == 0 {
			pending.claimed = false
			pending.runtimeID = ""
			pending.setLeaseUntil(time.Time{})
			pending.reclaimCount++
			s.notifyTaskAvailable()
		}
	}
	s.modelProxyMu.Unlock()

	// 此时节点 2 应该能接管认领该任务！
	t2, _ := s.claimRuntimeTask(rt2)
	if t2 == nil {
		t.Fatalf("expected rt2 to failover-claim task after rt1 lease expired")
	}
	if t2.Run.RuntimeID != "rt-node-2" {
		t.Fatalf("expected task assigned to rt-node-2, got %s", t2.Run.RuntimeID)
	}
}

func TestClaim_HeaderWaitMsInstantWakeup(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)

	server := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer server.Close()

	// 启动协程使用 X-Wait-MS 发起长轮询
	claimedCh := make(chan *diagnosis.Task, 1)
	start := time.Now()
	go func() {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/diagnosis/client/claim", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer proxy-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Wait-MS", "3000")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			claimedCh <- nil
			return
		}
		defer resp.Body.Close()
		var task *diagnosis.Task
		_ = json.NewDecoder(resp.Body).Decode(&task)
		claimedCh <- task
	}()

	// 确认协程已在等待
	time.Sleep(50 * time.Millisecond)

	// Manager 放入任务并触发 notifyTaskAvailable
	id := diagnosis.ID("model-")
	modelReq := model.ExecutionModelRequest{System: "sys", Prompt: "p"}
	pending := &modelProxyRequest{
		runtimeID:  rt.ID,
		cfg:        model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: rt.ID, ExecutorID: "api"},
		wantStream: false,
		ctx:        context.Background(),
		response:   make(chan modelProxyResponse, 2),
		task: diagnosis.Task{
			Kind:         "model_proxy",
			JobID:        id,
			ModelRequest: &modelReq,
			Run:          model.DiagnosisRun{ID: id, StartedAt: time.Now().UTC(), Deadline: time.Now().Add(time.Minute)},
			Agent:        model.DiagnosisAgent{ExecutorID: "api"},
		},
	}
	s.modelProxyMu.Lock()
	if s.modelProxyRequests == nil {
		s.modelProxyRequests = make(map[string]*modelProxyRequest)
	}
	s.modelProxyRequests[id] = pending
	s.modelProxyMu.Unlock()
	s.notifyTaskAvailable()

	select {
	case task := <-claimedCh:
		elapsed := time.Since(start)
		if task == nil {
			t.Fatalf("expected claimed task, got nil")
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("expected instant wakeup within 1.5s, took %v", elapsed)
		}
	case <-time.After(3500 * time.Millisecond):
		t.Fatalf("timed out waiting for instant claim wakeup")
	}
}
