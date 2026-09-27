package store

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestStore_UserAIConfigIsolation(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. 初始化系统全局默认配置
	systemCfg := &model.AIConfig{
		Enabled:    true,
		Provider:   "mock",
		BaseURL:    "http://127.0.0.1:11434/v1",
		Model:      "system-default-model",
		TimeoutSec: 120,
	}
	if err := s.SaveAIConfig(systemCfg); err != nil {
		t.Fatalf("SaveAIConfig failed: %v", err)
	}

	// 2. 验证未配置用户继承系统默认
	effCfgB, isCustomB, err := s.GetEffectiveAIConfig("userB")
	if err != nil {
		t.Fatalf("GetEffectiveAIConfig for userB failed: %v", err)
	}
	if isCustomB {
		t.Errorf("expected isCustom=false for userB, got true")
	}
	if effCfgB.Model != "system-default-model" {
		t.Errorf("expected model=system-default-model, got %s", effCfgB.Model)
	}

	// 3. 用户 A 配置专属私有大模型地址
	userACfg := &model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    "http://10.0.1.10:11434/v1",
		Model:      "deepseek-r1:70b",
		APIKey:     "secret-key-user-a",
		TimeoutSec: 180,
	}
	if err := s.SaveUserAIConfig("userA", userACfg); err != nil {
		t.Fatalf("SaveUserAIConfig for userA failed: %v", err)
	}

	// 4. 用户 A 读取为专属配置
	effCfgA, isCustomA, err := s.GetEffectiveAIConfig("userA")
	if err != nil {
		t.Fatalf("GetEffectiveAIConfig for userA failed: %v", err)
	}
	if !isCustomA {
		t.Errorf("expected isCustom=true for userA, got false")
	}
	if effCfgA.BaseURL != "http://10.0.1.10:11434/v1" || effCfgA.Model != "deepseek-r1:70b" {
		t.Errorf("userA config mismatch: %+v", effCfgA)
	}

	// 5. 验证用户 B 依然不受用户 A 影响，读取的仍是系统默认
	effCfgB2, isCustomB2, err := s.GetEffectiveAIConfig("userB")
	if err != nil {
		t.Fatalf("GetEffectiveAIConfig for userB failed: %v", err)
	}
	if isCustomB2 || effCfgB2.Model != "system-default-model" {
		t.Errorf("userB was affected by userA: isCustom=%v, model=%s", isCustomB2, effCfgB2.Model)
	}

	// 6. 用户 B 配置属于自己的 vLLM 地址
	userBCfg := &model.AIConfig{
		Enabled:    true,
		Provider:   "vllm",
		BaseURL:    "http://10.0.2.20:8000/v1",
		Model:      "qwen2.5:72b",
		APIKey:     "secret-key-user-b",
		TimeoutSec: 60,
	}
	if err := s.SaveUserAIConfig("userB", userBCfg); err != nil {
		t.Fatalf("SaveUserAIConfig for userB failed: %v", err)
	}

	effCfgB3, isCustomB3, err := s.GetEffectiveAIConfig("userB")
	if err != nil || !isCustomB3 || effCfgB3.BaseURL != "http://10.0.2.20:8000/v1" {
		t.Errorf("userB isolated config failed: isCustom=%v, cfg=%+v", isCustomB3, effCfgB3)
	}

	// 7. 用户 A 删除个人配置，应一键回退到系统默认
	if err := s.DeleteUserAIConfig("userA"); err != nil {
		t.Fatalf("DeleteUserAIConfig failed: %v", err)
	}
	effCfgA2, isCustomA2, err := s.GetEffectiveAIConfig("userA")
	if err != nil {
		t.Fatalf("GetEffectiveAIConfig after delete failed: %v", err)
	}
	if isCustomA2 {
		t.Errorf("expected isCustom=false after delete, got true")
	}
	if effCfgA2.Model != "system-default-model" {
		t.Errorf("expected model=system-default-model after delete, got %s", effCfgA2.Model)
	}

	// 8. 异常参数防护
	if err := s.SaveUserAIConfig("", userACfg); err == nil {
		t.Errorf("expected error for empty username in SaveUserAIConfig")
	}
	if _, err := s.GetUserAIConfig(""); err == nil {
		t.Errorf("expected error for empty username in GetUserAIConfig")
	}
	if err := s.DeleteUserAIConfig(""); err == nil {
		t.Errorf("expected error for empty username in DeleteUserAIConfig")
	}
}
