package model

import "testing"

func TestExecutionModelProfileSwitch(t *testing.T) {
	cfg := AIConfig{Provider: AIProviderExecutionClient, RuntimeID: "host", ExecutorID: "codex"}
	cfg.EnsureModelProfiles()
	if len(cfg.Models) != 1 || cfg.Models[0].RuntimeID != "host" || !cfg.IsConfigured() {
		t.Fatalf("proxy profile not preserved: %+v", cfg)
	}
	cfg.Models = append(cfg.Models, AIModelProfile{ID: "api", Provider: "openai", BaseURL: "https://model.example", Model: "model"})
	if !cfg.SetActiveModel("api") || cfg.RuntimeID != "" || cfg.ExecutorID != "" || !cfg.IsConfigured() {
		t.Fatalf("API switch: %+v", cfg)
	}
	if !cfg.SetActiveModel("default") || cfg.RuntimeID != "host" || cfg.ExecutorID != "codex" || cfg.BaseURL != "" || !cfg.IsConfigured() {
		t.Fatalf("proxy switch: %+v", cfg)
	}
}

func TestAPIForwardProfileAndTarget(t *testing.T) {
	cfg := AIConfig{APIProxy: true, Provider: "openai", BaseURL: "http://localhost:8000/v1", APIKey: "secret", Model: "test", RuntimeID: "runtime", ExecutorID: "forward"}
	cfg.EnsureModelProfiles()
	cfg.APIProxy = false
	cfg.SyncActiveFields()
	if !cfg.APIProxy || !cfg.IsConfigured() || !cfg.UsesExecutionProxy() || cfg.Models[0].APIKey != "secret" {
		t.Fatal("profile roundtrip lost forwarding config")
	}
	for _, base := range []string{"file:///etc/passwd", "http://user:password@host", "http://host?secret=key", "http://host#fragment"} {
		target := cfg.APITarget()
		target.BaseURL = base
		if target.Validate() == nil {
			t.Errorf("invalid target accepted: %s", base)
		}
	}
	target := cfg.APITarget()
	target.Provider = AIProviderExecutionClient
	if target.Validate() == nil {
		t.Fatal("recursive forwarding provider accepted")
	}
}
