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
