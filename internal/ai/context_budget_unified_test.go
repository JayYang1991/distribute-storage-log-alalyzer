package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"testing"
)

func TestRequestBudget_AutoShrinksDefaultOutputWithoutFalseExceededMetric(t *testing.T) {
	c := NewClient(model.AIConfig{
		Provider:      "openai",
		Model:         "test-model",
		ContextWindow: 4096,
		MaxTokens:     0, // default output is 2048 (4096/2)
	})

	initialExceeded := aicontext.ExceededChecksCount()

	// "word " has 5 bytes. 5 * 1600 = 8000 bytes => ~2000 tokens.
	// Input is 2000 tokens. Reserve is 512.
	// 2000 + 2048 + 512 = 4560 > 4096.
	// But available = 4096 - 2000 - 512 = 1584 >= 1024.
	// RequestBudget should auto-shrink Output to 1584 and b.Fits() should be true!
	padding := ""
	for i := 0; i < 1600; i++ {
		padding += "word "
	}
	messages := []map[string]string{
		{"role": "user", "content": padding},
	}

	budget := c.RequestBudget(context.Background(), messages, 0)
	if !budget.Fits() {
		t.Fatalf("expected budget to fit after auto-shrinking output, got Total=%d, Window=%d, Output=%d", budget.Total(), budget.Window, budget.Output)
	}
	if budget.Output != 4096-budget.Input-budget.Reserve {
		t.Fatalf("expected Output to shrink to %d, got %d", 4096-budget.Input-budget.Reserve, budget.Output)
	}

	afterExceeded := aicontext.ExceededChecksCount()
	if afterExceeded != initialExceeded {
		t.Fatalf("expected no false exceededChecks metric recorded, before=%d, after=%d", initialExceeded, afterExceeded)
	}
}

func TestEstimateTextTokens_AppliesLearnedTokenScale(t *testing.T) {
	c := NewClient(model.AIConfig{
		Provider: "openai",
		Model:    "scale-test-model",
	})

	sampleText := "Hello world distributed storage error code 0x8899"
	baseTokens := c.EstimateTextTokens(sampleText)

	// Simulate learning a 2.0 scale factor
	entry := c.capabilityEntry()
	entry.mu.Lock()
	entry.tokenScale = 2.0
	entry.mu.Unlock()

	scaledTokens := c.EstimateTextTokens(sampleText)
	if scaledTokens != baseTokens*2 {
		t.Fatalf("expected scaledTokens to be %d (base %d * 2), got %d", baseTokens*2, baseTokens, scaledTokens)
	}
}

func TestModelConfigValidation_MaxTokensRelativeToContextWindow(t *testing.T) {
	cfg := model.AIConfig{
		Provider:      "openai",
		Model:         "gpt-4o",
		ContextWindow: 4096,
		MaxTokens:     8192,
	}
	err := cfg.ValidateContextWindows()
	if err == nil {
		t.Fatalf("expected validation error when MaxTokens >= ContextWindow, got nil")
	}

	cfg.MaxTokens = 2048
	if err := cfg.ValidateContextWindows(); err != nil {
		t.Fatalf("expected valid config when MaxTokens < ContextWindow, got: %v", err)
	}
}
