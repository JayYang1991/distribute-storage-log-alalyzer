package ai

import (
	"context"
	"fmt"
	"strings"
)

// CompleteDiagnosis uses the owner's effective model configuration. Output and
// tool loops are bounded by the diagnosis executor independently of HTTP clients.
func (s *Service) CompleteDiagnosis(ctx context.Context, username, system, prompt string) (string, TokenUsage, error) {
	client, cfg := s.getClientForUser(username)
	if !cfg.Enabled || strings.TrimSpace(cfg.BaseURL) == "" {
		return "", TokenUsage{}, fmt.Errorf("未启用或配置 AI 模型")
	}
	var answer strings.Builder
	outcome, err := client.StreamChatWithOutcome(ctx, prompt, AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
		if answer.Len()+len(chunk) > 64000 {
			return fmt.Errorf("diagnosis response exceeds limit")
		}
		answer.WriteString(chunk)
		return nil
	}, StreamOptions{MaxTokens: 2048})
	usage := TokenUsage{}
	if outcome != nil {
		usage = outcome.Usage
	}
	if err == nil && (outcome == nil || !outcome.Completed) {
		err = fmt.Errorf("diagnosis model stream did not complete")
	}
	return answer.String(), usage, err
}
