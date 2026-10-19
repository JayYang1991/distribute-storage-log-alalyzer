package ai

import (
	"dist-log-analyzer/internal/model"
	"testing"
)

func TestEffectiveConfigAndClientInheritance(t *testing.T) {
	st, cleanup := setupTestStoreForAI(t)
	defer cleanup()
	global := model.AIConfig{BaseURL: "http://global", Model: "global-v1", MaxTokens: 8192}
	svc, err := NewService(st, global)
	if err != nil {
		t.Fatal(err)
	}
	check := func(modelName string, custom bool) {
		t.Helper()
		cfg, actualCustom := svc.GetEffectiveConfig("alice")
		client, actual := svc.getClientForUser("alice")
		if cfg.Model != modelName || actualCustom != custom || actual.Model != modelName || client.cfg.Model != modelName {
			t.Fatalf("config/client disagree: effective=%s custom=%v actual=%s", cfg.Model, actualCustom, actual.Model)
		}
	}
	check("global-v1", false)
	if err := st.SaveUserAIConfig("alice", &model.AIConfig{Model: "empty-legacy", BaseURL: "  "}); err != nil {
		t.Fatal(err)
	}
	check("global-v1", false)
	if err := svc.UpdateUserConfig("alice", model.AIConfig{BaseURL: "http://personal", Model: "personal"}); err != nil {
		t.Fatal(err)
	}
	check("personal", true)
	global.Model, global.MaxTokens = "global-v2", 65536
	if err := svc.UpdateConfig(global); err != nil {
		t.Fatal(err)
	}
	check("personal", true)
	// A persisted reset must also invalidate a previously cached personal client.
	if err := st.DeleteUserAIConfig("alice"); err != nil {
		t.Fatal(err)
	}
	check("global-v2", false)
	if err := svc.UpdateUserConfig("alice", model.AIConfig{}); err != nil {
		t.Fatal(err)
	}
	check("global-v2", false)
	restarted, err := NewService(st, model.AIConfig{})
	if err != nil {
		t.Fatal(err)
	}
	client, cfg := restarted.getClientForUser("alice")
	if cfg.Model != "global-v2" || cfg.MaxTokens != 65536 || client.cfg.MaxTokens != 65536 {
		t.Fatal("restart lost inherited configuration")
	}
}
