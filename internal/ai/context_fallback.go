package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"time"
)

// StreamChatWithOutcome permits only explicitly approved fallback profiles.
// A visible delta irrevocably pins the invocation to its original stream.
func (c *Client) StreamChatWithOutcome(ctx context.Context, prompt string, asm AssemblyResult, onChunk StreamCallback, opts ...StreamOptions) (out *StreamChatOutcome, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.getTimeoutSec())*time.Second)
	defer cancel()
	emitted := false
	emit := func(chunk string) error {
		if chunk != "" {
			emitted = true
		}
		return onChunk(chunk)
	}
	selectedID := c.cfg.ActiveModelID
	selectedModel := c.cfg.Model
	defer func() {
		if out != nil {
			out.ModelID = selectedID
			out.ModelName = selectedModel
		}
	}()
	out, err = c.streamChatAttempt(ctx, prompt, asm, emit, opts...)
	if !IsContextExceeded(err) || emitted || ctx.Err() != nil {
		return out, err
	}
	seen := map[string]bool{c.cfg.ActiveModelID: true}
	attempts := 0
	for _, profile := range c.cfg.Models {
		if !profile.ContextFallback || seen[profile.ID] || attempts >= 2 {
			continue
		}
		seen[profile.ID] = true
		cfg := cloneAIConfig(c.cfg)
		if !cfg.SetActiveModel(profile.ID) || !cfg.IsConfigured() {
			continue
		}
		// Bound metadata probes as well as inference attempts.
		attempts++
		candidate := NewClient(cfg)
		candidate.executionProxy = c.executionProxy
		// Only a strictly larger effective window can repair a capacity failure.
		if candidate.resolveModelSpec(ctx).ContextWindow <= c.modelSpec().ContextWindow {
			continue
		}
		selectedID = profile.ID
		selectedModel = cfg.Model
		aicontext.RecordFallback()
		out, err = candidate.streamChatAttempt(ctx, prompt, asm, emit, opts...)
		if !IsContextExceeded(err) || emitted || ctx.Err() != nil {
			return out, err
		}
	}
	return out, err
}

func outcomeModel(out *StreamChatOutcome, fallback string) string {
	if out != nil && out.ModelName != "" {
		return out.ModelName
	}
	return fallback
}
