package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestModelRouter_FilterCandidates(t *testing.T) {
	router := NewModelRouter()
	enabledFalse := false
	enabledTrue := true

	cfg := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "prof-1",
		Models: []model.AIModelProfile{
			{ID: "prof-1", Name: "Model 1", Group: "reasoning", Model: "deepseek-r1", ContextWindow: 32000, Enabled: &enabledTrue},
			{ID: "prof-2", Name: "Model 2", Group: "reasoning", Model: "gpt-4o", ContextWindow: 64000, Capabilities: []string{"platform_json"}, Enabled: &enabledTrue},
			{ID: "prof-3", Name: "Model 3", Group: "fast", Model: "qwen-72b", ContextWindow: 16000, Enabled: &enabledTrue},
			{ID: "prof-4", Name: "Model 4", Group: "fast", Model: "llama-3", ContextWindow: 8000, Enabled: &enabledFalse},
		},
	}

	// 1. 按 ModelGroup 筛选
	fastCandidates := router.FilterCandidates(cfg, ModelSelector{ModelGroup: "fast"})
	if len(fastCandidates) != 1 || fastCandidates[0].ID != "prof-3" {
		t.Fatalf("expected prof-3 for group 'fast', got %+v", fastCandidates)
	}

	reasoningCandidates := router.FilterCandidates(cfg, ModelSelector{ModelGroup: "reasoning"})
	if len(reasoningCandidates) != 2 {
		t.Fatalf("expected 2 reasoning models, got %d", len(reasoningCandidates))
	}

	// 2. 按 ModelIDs 显式指定筛选
	idCandidates := router.FilterCandidates(cfg, ModelSelector{ModelIDs: []string{"prof-3", "prof-1"}})
	if len(idCandidates) != 2 {
		t.Fatalf("expected 2 models for explicit IDs, got %d", len(idCandidates))
	}

	// 3. 过滤已禁用的模型
	disabledCandidates := router.FilterCandidates(cfg, ModelSelector{ModelIDs: []string{"prof-4"}})
	if len(disabledCandidates) != 0 {
		t.Fatalf("expected 0 models for disabled prof-4, got %d", len(disabledCandidates))
	}

	// 4. 空条件默认回退至 ActiveModelID
	defaultCandidates := router.FilterCandidates(cfg, ModelSelector{})
	if len(defaultCandidates) != 1 || defaultCandidates[0].ID != "prof-1" {
		t.Fatalf("expected active model prof-1 for default selector, got %+v", defaultCandidates)
	}

	// 5. 能力过滤
	capCandidates := router.FilterCandidates(cfg, ModelSelector{
		ModelGroup:           "reasoning",
		RequiredCapabilities: []string{"platform_json"},
	})
	if len(capCandidates) != 1 || capCandidates[0].ID != "prof-2" {
		t.Fatalf("expected prof-2 with platform_json capability, got %+v", capCandidates)
	}

	// 6. 上下文窗口过滤
	ctxCandidates := router.FilterCandidates(cfg, ModelSelector{
		ModelGroup:      "reasoning",
		EstimatedTokens: 50000,
	})
	if len(ctxCandidates) != 1 || ctxCandidates[0].ID != "prof-2" {
		t.Fatalf("expected prof-2 for context window >= 50000, got %+v", ctxCandidates)
	}
}

func TestModelRouter_LeastLoadedAndWeight(t *testing.T) {
	router := NewModelRouter()
	enabledTrue := true

	cfg := model.AIConfig{
		Enabled: true,
		Models: []model.AIModelProfile{
			{ID: "node-a", Name: "Node A", Group: "pool", Weight: 1, Enabled: &enabledTrue},
			{ID: "node-b", Name: "Node B", Group: "pool", Weight: 2, Enabled: &enabledTrue},
		},
	}

	// 首次选路：两者并发均为 0，均可认领
	p1, done1, err := router.SelectModelProfile(cfg, ModelSelector{ModelGroup: "pool"})
	if err != nil {
		t.Fatalf("unexpected select error: %v", err)
	}
	defer done1(nil, nil)

	// 现在其中一个已占有 1 个并发。第二次选路应选择另一个
	p2, done2, err := router.SelectModelProfile(cfg, ModelSelector{ModelGroup: "pool"})
	if err != nil {
		t.Fatalf("unexpected select error: %v", err)
	}
	defer done2(nil, nil)

	if p1.ID == p2.ID && p1.Weight == 1 {
		t.Fatalf("expected second selection to spread to another node, got same: %s", p1.ID)
	}
}

func TestModelRouter_SessionStickiness(t *testing.T) {
	router := NewModelRouter()
	enabledTrue := true

	cfg := model.AIConfig{
		Enabled: true,
		Models: []model.AIModelProfile{
			{ID: "m1", Name: "Model 1", Group: "sticky-pool", Enabled: &enabledTrue},
			{ID: "m2", Name: "Model 2", Group: "sticky-pool", Enabled: &enabledTrue},
		},
	}

	sessionKey := "session-abc-123"

	// 轮次 1：选出一个节点
	p1, done1, err := router.SelectModelProfile(cfg, ModelSelector{
		ModelGroup: "sticky-pool",
		SessionKey: sessionKey,
	})
	if err != nil {
		t.Fatalf("round 1 error: %v", err)
	}
	// 正常交付
	done1(&StreamChatOutcome{Completed: true}, nil)

	// 轮次 2：使用相同的 sessionKey，必须粘性命中 p1
	for round := 2; round <= 5; round++ {
		pNext, doneNext, err := router.SelectModelProfile(cfg, ModelSelector{
			ModelGroup: "sticky-pool",
			SessionKey: sessionKey,
		})
		if err != nil {
			t.Fatalf("round %d error: %v", round, err)
		}
		if pNext.ID != p1.ID {
			t.Fatalf("round %d: expected sticky profile %s, got %s", round, p1.ID, pNext.ID)
		}
		doneNext(&StreamChatOutcome{Completed: true}, nil)
	}
}

func TestModelRouter_CooldownAndFailover(t *testing.T) {
	router := NewModelRouter()
	router.baseCooldown = 50 * time.Millisecond
	enabledTrue := true

	cfg := model.AIConfig{
		Enabled: true,
		Models: []model.AIModelProfile{
			{ID: "m-fail", Name: "Fail Model", Group: "test-pool", Enabled: &enabledTrue},
			{ID: "m-healthy", Name: "Healthy Model", Group: "test-pool", Enabled: &enabledTrue},
		},
	}

	// 选定 m-fail 并报告 429 报错触发 Cooldown
	p1, done1, err := router.SelectModelProfile(cfg, ModelSelector{ModelIDs: []string{"m-fail"}})
	if err != nil || p1.ID != "m-fail" {
		t.Fatalf("unexpected select: %v", err)
	}
	done1(nil, errors.New("HTTP 429: Rate limit exceeded"))

	// 再次在 group 范围内选路：必须自动避开 m-fail，直接命中 m-healthy
	p2, done2, err := router.SelectModelProfile(cfg, ModelSelector{ModelGroup: "test-pool"})
	if err != nil {
		t.Fatalf("failover select error: %v", err)
	}
	defer done2(&StreamChatOutcome{Completed: true}, nil)

	if p2.ID != "m-healthy" {
		t.Fatalf("expected failover to m-healthy, but selected %s", p2.ID)
	}
}

func TestModelRouter_ConcurrencySafe(t *testing.T) {
	router := NewModelRouter()
	enabledTrue := true

	cfg := model.AIConfig{
		Enabled: true,
		Models: []model.AIModelProfile{
			{ID: "m1", Name: "Model 1", Group: "conc-pool", Weight: 1, MaxConcurrency: 10, Enabled: &enabledTrue},
			{ID: "m2", Name: "Model 2", Group: "conc-pool", Weight: 1, MaxConcurrency: 10, Enabled: &enabledTrue},
		},
	}

	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, done, err := router.SelectModelProfile(cfg, ModelSelector{ModelGroup: "conc-pool"})
			if err != nil {
				t.Errorf("worker %d select error: %v", idx, err)
				return
			}
			time.Sleep(10 * time.Millisecond)
			done(&StreamChatOutcome{Completed: true}, nil)
			if p.ID != "m1" && p.ID != "m2" {
				t.Errorf("invalid profile: %s", p.ID)
			}
		}(i)
	}
	wg.Wait()
}

func TestCompleteDiagnosisStreamWithSelector_Failover(t *testing.T) {
	// 测试当首个模型在尚未输出字符时失败（返回 503），自动无感 failover 到同组可用模型并成功
	server1 := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream service unavailable", http.StatusServiceUnavailable)
	}))
	defer server1.Close()

	server2 := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload := map[string]interface{}{
			"choices": []map[string]interface{}{
				{"delta": map[string]string{"content": "Failover success answer"}},
			},
			"usage": map[string]interface{}{
				"prompt_tokens":     10,
				"completion_tokens": 10,
				"total_tokens":      20,
			},
		}
		data, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		w.(http.Flusher).Flush()
	}))
	defer server2.Close()

	svc := &Service{
		modelRouter: NewModelRouter(),
	}
	svc.modelRouter.baseCooldown = 50 * time.Millisecond
	enabledTrue := true

	mockCfg := model.AIConfig{
		Enabled: true,
		Models: []model.AIModelProfile{
			{ID: "mock-1", Name: "Mock 1", Group: "mock-group", Provider: "openai", BaseURL: server1.URL, Model: "m1", Enabled: &enabledTrue},
			{ID: "mock-2", Name: "Mock 2", Group: "mock-group", Provider: "openai", BaseURL: server2.URL, Model: "m2", Enabled: &enabledTrue},
		},
	}
	mockCfg.SyncActiveFields()
	svc.cfg = mockCfg

	ctx := context.Background()
	ans, resolvedCfg, _, err := svc.CompleteDiagnosisStreamWithSelector(ctx, "admin", ModelSelector{ModelGroup: "mock-group"}, "sys", "prompt", nil)
	if err != nil {
		t.Fatalf("unexpected CompleteDiagnosisStreamWithSelector error: %v", err)
	}
	if ans != "Failover success answer" {
		t.Fatalf("expected 'Failover success answer', got %q", ans)
	}
	if resolvedCfg.ActiveModelID != "mock-2" {
		t.Fatalf("expected resolved model ID to be mock-2 after failover, got %s", resolvedCfg.ActiveModelID)
	}
}

func TestCompleteDiagnosisStreamWithSelector_TemperatureOverride(t *testing.T) {
	var seenTemps []float64
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Temperature float64 `json:"temperature"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenTemps = append(seenTemps, body.Temperature)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	baseTemp := 0.35
	enabled := true
	svc := &Service{modelRouter: NewModelRouter()}
	svc.cfg = model.AIConfig{
		Enabled:     true,
		Temperature: &baseTemp,
		Models: []model.AIModelProfile{
			{ID: "m1", Name: "M1", Provider: "openai", BaseURL: server.URL, Model: "m1", Enabled: &enabled},
		},
	}
	svc.cfg.SyncActiveFields()

	// 1. Default preserves cfg temperature
	if _, _, _, err := svc.CompleteDiagnosisStreamWithSelector(context.Background(), "admin", ModelSelector{}, "sys", "prompt", nil); err != nil {
		t.Fatal(err)
	}
	// 2. Explicit 0.10 override
	override := 0.1
	if _, _, _, err := svc.CompleteDiagnosisStreamWithSelector(context.Background(), "admin", ModelSelector{Temperature: &override}, "sys", "prompt", nil); err != nil {
		t.Fatal(err)
	}
	if len(seenTemps) != 2 || seenTemps[0] != 0.35 || seenTemps[1] != 0.1 {
		t.Fatalf("expected temps [0.35, 0.1], got %v", seenTemps)
	}
}
