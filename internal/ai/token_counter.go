package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"math"
	"strings"
	"time"
)

// RequestBudget counts the complete chat request, including the deployment chat
// template when a vLLM tokenizer is available. Unsupported providers stay estimated.
func (c *Client) RequestBudget(ctx context.Context, messages []map[string]string, output int) aicontext.Budget {
	spec := c.resolveModelSpec(ctx)
	if output <= 0 {
		output = c.effectiveOutput()
	}
	b := aicontext.Budget{Window: spec.ContextWindow, Output: output, Reserve: 512, Estimated: true}
	defer func() { aicontext.RecordBudget(b) }()
	tm := GetDefaultTokenSpecManager()
	for _, msg := range messages {
		if msg["role"] == "system" {
			b.System += tm.EstimateTokens(msg["content"])
		} else {
			b.Input += tm.EstimateTokens(msg["content"])
		}
	}
	entry := c.capabilityEntry()
	entry.mu.Lock()
	scale := entry.tokenScale
	entry.mu.Unlock()
	if scale > 1 {
		b.System = int(math.Ceil(float64(b.System) * scale))
		b.Input = int(math.Ceil(float64(b.Input) * scale))
	}
	if c.cfg.Provider != "vllm" || c.cfg.UsesExecutionProxy() {
		return b
	}
	entry.mu.Lock()
	unsupported := time.Now().Before(entry.tokenizerUnsupportedUntil)
	entry.mu.Unlock()
	if unsupported {
		return b
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var result struct {
		Count *int `json:"count"`
	}
	root := strings.TrimSuffix(strings.TrimRight(c.cfg.BaseURL, "/"), "/v1")
	if c.metadata(probe, "POST", root+"/tokenize", map[string]any{"model": c.cfg.Model, "messages": messages, "add_generation_prompt": true, "add_special_tokens": false}, &result) && result.Count != nil && *result.Count > 0 && *result.Count <= 16<<20 {
		// The full server count includes roles and chat-template framing; do not
		// pretend the heuristic split into system/user text remains exact.
		b.System = 0
		b.Input = *result.Count
		b.Estimated = false
	} else if ctx.Err() == nil {
		entry.mu.Lock()
		entry.tokenizerUnsupportedUntil = time.Now().Add(30 * time.Second)
		entry.mu.Unlock()
	}
	return b
}

// Calibration is conservative and deployment-scoped. It never converts an
// estimate into an exact count or lowers the protection after a short sample.
func (c *Client) observePromptTokens(messages []map[string]string, actual int) {
	if actual <= 0 {
		return
	}
	estimated := 0
	tm := GetDefaultTokenSpecManager()
	for _, message := range messages {
		estimated += tm.EstimateTokens(message["content"])
	}
	if estimated <= 0 {
		return
	}
	factor := float64(actual) / float64(estimated) * 1.1
	if factor > 16 {
		factor = 16
	}
	if factor <= 1 {
		return
	}
	entry := c.capabilityEntry()
	entry.mu.Lock()
	if factor > entry.tokenScale {
		entry.tokenScale = factor
	}
	entry.mu.Unlock()
}
