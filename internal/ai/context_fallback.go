package ai

import (
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/aicontext"
	"fmt"
	"strings"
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
	allowed, checkErr := aicontext.ContextModelAllowed(ctx, c.capacityKey(prompt, asm))
	if checkErr != nil {
		return nil, checkErr
	}
	if allowed {
		out, err = c.streamChatAttempt(ctx, prompt, asm, emit, opts...)
	} else {
		err = &ModelContextExceededError{ModelName: c.cfg.Model, ContextSource: "persisted capacity failure"}
	}
	if !IsContextExceeded(err) || emitted || ctx.Err() != nil {
		return out, err
	}
	if e := aicontext.ContextModelFailed(ctx, c.capacityKey(prompt, asm)); e != nil {
		return out, e
	}
	required := append(append([]string{}, aicontext.RequiredCapabilities(ctx)...), c.cfg.Capabilities...)
	seen := map[string]bool{c.cfg.ActiveModelID: true}
	attempts := 0
	for _, profile := range c.cfg.Models {
		if !profile.ContextFallback || seen[profile.ID] || attempts >= 2 || !matchesCapabilities(profile.Capabilities, required) {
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
		allowed, checkErr := aicontext.ContextModelAllowed(ctx, candidate.capacityKey(prompt, asm))
		if checkErr != nil {
			return out, checkErr
		}
		if !allowed {
			continue
		}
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
		if e := aicontext.ContextModelFailed(ctx, candidate.capacityKey(prompt, asm)); e != nil {
			return out, e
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

func matchesCapabilities(have, required []string) bool {
	for _, need := range required {
		found := false
		for _, value := range have {
			if value == need {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
func (c *Client) inferenceModelID() string {
	// Bind failures to a deployment revision; editing URL/model/window resets its
	// capacity failure, while retrying a stage does not. Credentials are not saved.
	sum := sha256.Sum256([]byte(strings.Join([]string{c.cfg.ActiveModelID, c.cfg.Provider, c.cfg.BaseURL, c.cfg.Model, fmt.Sprint(c.cfg.ContextWindow)}, "\x00")))
	return fmt.Sprintf("%s:%x", c.cfg.ActiveModelID, sum[:12])
}

func (c *Client) capacityKey(prompt string, asm AssemblyResult) string {
	sum := sha256.Sum256([]byte(prompt + "\x00" + asm.SystemPrompt + "\x00" + asm.StaticSystemPrompt + "\x00" + asm.DynamicUserPrompt))
	return fmt.Sprintf("%s:%x", c.inferenceModelID(), sum[:12])
}
