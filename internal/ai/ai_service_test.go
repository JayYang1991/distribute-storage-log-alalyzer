package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupTestStoreForAI(t *testing.T) (*store.Store, func()) {
	tmpDir, err := os.MkdirTemp("", "ai_store_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := store.NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		s.Close()
		os.RemoveAll(tmpDir)
	}
	return s, cleanup
}

func TestAIService_LifecycleAndConfig(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"诊断结果: 磁盘介质受损\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	defaultCfg := model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 30,
	}

	// 1. 初始化 AI Service
	svc, err := NewService(s, defaultCfg)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	cfg := svc.GetConfig()
	if cfg.Model != "test-model" || cfg.Provider != "ollama" {
		t.Errorf("GetConfig returned unexpected config: %+v", cfg)
	}

	// 2. 检查默认词汇表是否被持久化到 Store
	glossary, err := s.GetAIGlossary()
	if err != nil || len(glossary) == 0 {
		t.Fatalf("expected glossary to be initialized, got err: %v", err)
	}

	// 3. 更新配置
	newCfg := cfg
	newCfg.Model = "custom-deepseek-r1"
	if err := svc.UpdateConfig(newCfg); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	if svc.GetConfig().Model != "custom-deepseek-r1" {
		t.Errorf("expected updated model custom-deepseek-r1")
	}

	// 4. 重载知识库
	if err := svc.ReloadKnowledge(); err != nil {
		t.Fatalf("ReloadKnowledge failed: %v", err)
	}

	// 5. 使用内置 Mock Provider 执行 StreamAnalyzeReport
	rep := &model.DiagnosisReport{
		ArchiveID:   "test_arc_01",
		HealthScore: 65,
		TotalEvents: 2,
		Events: []model.DiagnosisEvent{
			{
				ID:             "evt_01",
				RuleName:       "Disk Read Error",
				Severity:       model.SeverityCritical,
				MatchedContent: "kernel: I/O error on device sda",
				Description:    "物理磁盘底层 I/O 错误",
			},
		},
	}

	var streamChunks []string
	res, err := svc.StreamAnalyzeReport(context.Background(), rep, func(chunk string) error {
		streamChunks = append(streamChunks, chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("StreamAnalyzeReport failed: %v", err)
	}
	if res == nil {
		t.Fatalf("expected non-nil AIAnalysisResult")
	}
	if len(streamChunks) == 0 {
		t.Errorf("expected stream chunks to be received")
	}
}
