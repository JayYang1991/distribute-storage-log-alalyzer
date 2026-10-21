package model

import (
	"testing"
)

func TestAIConfig_MultiModelProfilesAndTemperature(t *testing.T) {
	temp02 := 0.2
	temp07 := 0.7

	cfg := AIConfig{
		Enabled:     true,
		Provider:    "ollama",
		BaseURL:     "http://127.0.0.1:11434/v1",
		Model:       "deepseek-r1:70b",
		Temperature: &temp02,
		TimeoutSec:  600,
		MaxTokens:   8192,
	}

	// 1. 验证 GetEffectiveTemperature
	if effT := cfg.GetEffectiveTemperature(); effT != 0.2 {
		t.Fatalf("expected effective temperature 0.2, got %f", effT)
	}

	// 2. 验证存量配置自动封装为 default Profile
	cfg.EnsureModelProfiles()
	if len(cfg.Models) != 1 {
		t.Fatalf("expected 1 model profile, got %d", len(cfg.Models))
	}
	if cfg.ActiveModelID != "default" {
		t.Fatalf("expected active_model_id default, got %s", cfg.ActiveModelID)
	}
	if cfg.Models[0].Model != "deepseek-r1:70b" {
		t.Fatalf("expected profile model deepseek-r1:70b, got %s", cfg.Models[0].Model)
	}

	// 3. 添加新模型 Profile 并切换
	p2 := AIModelProfile{
		ID:          "prof-qwen",
		Name:        "阿里云通义千问",
		Provider:    "openai",
		BaseURL:     "https://dashscope.aliyuncs.com/compatible-mode/v1",
		APIKey:      "sk-test-qwen",
		Model:       "qwen-plus",
		Temperature: &temp07,
		TimeoutSec:  300,
		MaxTokens:   4096,
	}
	cfg.Models = append(cfg.Models, p2)

	// 切换到 prof-qwen
	ok := cfg.SetActiveModel("prof-qwen")
	if !ok {
		t.Fatalf("SetActiveModel failed")
	}

	// 验证根属性是否自动同步
	if cfg.ActiveModelID != "prof-qwen" {
		t.Fatalf("expected active model prof-qwen, got %s", cfg.ActiveModelID)
	}
	if cfg.Model != "qwen-plus" || cfg.BaseURL != "https://dashscope.aliyuncs.com/compatible-mode/v1" {
		t.Fatalf("root fields not synced: %+v", cfg)
	}
	if cfg.GetEffectiveTemperature() != 0.7 {
		t.Fatalf("expected effective temperature 0.7, got %f", cfg.GetEffectiveTemperature())
	}
	if cfg.TimeoutSec != 300 || cfg.MaxTokens != 4096 {
		t.Fatalf("timeout or max_tokens not synced: %+v", cfg)
	}

	// 切换不存在的模型 ID 应返回 false
	if cfg.SetActiveModel("non-existent") {
		t.Fatalf("expected SetActiveModel with non-existent ID to return false")
	}
	// 仍保持有效生效模型
	if cfg.ActiveModelID != "prof-qwen" {
		t.Fatalf("expected active model still prof-qwen, got %s", cfg.ActiveModelID)
	}

	// 切回 default
	if !cfg.SetActiveModel("default") {
		t.Fatalf("failed to switch back to default")
	}
	if cfg.Model != "deepseek-r1:70b" || cfg.GetEffectiveTemperature() != 0.2 {
		t.Fatalf("expected root fields synced back to default: %+v", cfg)
	}
}

func TestAIConfigContextWindowFollowsActiveProfile(t *testing.T) {
	cfg := AIConfig{BaseURL: "http://model", Model: "custom", ContextWindow: 65536}
	cfg.EnsureModelProfiles()
	if cfg.Models[0].ContextWindow != 65536 {
		t.Fatal("legacy root context not migrated")
	}
	cfg.Models = append(cfg.Models, AIModelProfile{ID: "auto", BaseURL: "http://other", Model: "other"})
	if !cfg.SetActiveModel("auto") || cfg.ContextWindow != 0 {
		t.Fatal("auto profile inherited previous manual context")
	}
	if !cfg.SetActiveModel("default") || cfg.ContextWindow != 65536 {
		t.Fatal("manual context not restored")
	}
}

func TestArchiveCopilotVisibility(t *testing.T) {
	// 1. 默认 nil 时返回 true
	var cfg AIConfig
	if !cfg.IsArchiveCopilotBtnVisible() {
		t.Errorf("expected default IsArchiveCopilotBtnVisible to be true")
	}

	// 2. 显式设为 false 时返回 false
	f := false
	cfg.ShowArchiveCopilotBtn = &f
	if cfg.IsArchiveCopilotBtnVisible() {
		t.Errorf("expected IsArchiveCopilotBtnVisible to be false when configured false")
	}

	// 3. 显式设为 true 时返回 true
	tr := true
	cfg.ShowArchiveCopilotBtn = &tr
	if !cfg.IsArchiveCopilotBtnVisible() {
		t.Errorf("expected IsArchiveCopilotBtnVisible to be true when configured true")
	}

	// 4. 用户权限测试：空权限存量普通用户默认拥有 PermArchiveCopilot
	normalUserLegacy := &User{Role: "user", Permissions: nil}
	if !normalUserLegacy.HasPermission(PermArchiveCopilot) {
		t.Errorf("expected legacy user with empty permissions to have PermArchiveCopilot")
	}

	// 5. 显式配置权限的普通用户：具备 PermArchiveCopilot 时返回 true，未配置时返回 false
	normalUserWithPerm := &User{Role: "user", Permissions: []string{PermArchiveView, PermArchiveCopilot}}
	if !normalUserWithPerm.HasPermission(PermArchiveCopilot) {
		t.Errorf("expected user with PermArchiveCopilot to have permission")
	}

	normalUserWithoutPerm := &User{Role: "user", Permissions: []string{PermArchiveView}}
	if normalUserWithoutPerm.HasPermission(PermArchiveCopilot) {
		t.Errorf("expected user without PermArchiveCopilot to NOT have permission")
	}

	// 6. 管理员始终拥有权限
	adminUser := &User{Role: RoleAdmin, Permissions: []string{}}
	if !adminUser.HasPermission(PermArchiveCopilot) {
		t.Errorf("expected admin user to always have PermArchiveCopilot")
	}
}
