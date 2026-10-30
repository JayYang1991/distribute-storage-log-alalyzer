package ai

import (
	"context"
	"fmt"
	"strings"

	"dist-log-analyzer/internal/model"
)

// CompleteDiagnosisStream uses the owner's effective model configuration and streams tokens
// to onChunk in real time as they arrive.
func (s *Service) CompleteDiagnosisStream(ctx context.Context, username, system, prompt string, onChunk func(string) error) (string, model.AIConfig, TokenUsage, error) {
	client, cfg := s.getClientForUser(username)
	if !cfg.Enabled || !cfg.IsConfigured() {
		return "", cfg, TokenUsage{}, fmt.Errorf("未启用或配置 AI 模型")
	}
	var answer strings.Builder
	var streamOpts []StreamOptions
	if cfg.MaxTokens > 0 {
		streamOpts = append(streamOpts, StreamOptions{MaxTokens: client.effectiveOutput()})
	}
	outcome, err := client.StreamChatWithOutcome(ctx, prompt, AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
		if answer.Len()+len(chunk) > 1280000 {
			return fmt.Errorf("diagnosis response exceeds limit")
		}
		answer.WriteString(chunk)
		if onChunk != nil {
			return onChunk(chunk)
		}
		return nil
	}, streamOpts...)
	usage := TokenUsage{}
	if outcome != nil {
		usage = outcome.Usage
	}
	if err == nil && (outcome == nil || !outcome.Completed) {
		err = fmt.Errorf("diagnosis model stream did not complete")
	}
	return answer.String(), cfg, usage, err
}

// CompleteDiagnosis uses the owner's effective model configuration. Output and
// tool loops are bounded by the diagnosis executor independently of HTTP clients.
func (s *Service) CompleteDiagnosis(ctx context.Context, username, system, prompt string) (string, TokenUsage, error) {
	ans, _, usage, err := s.CompleteDiagnosisStream(ctx, username, system, prompt, nil)
	return ans, usage, err
}
