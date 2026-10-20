package ai

import (
	"context"
	"fmt"
	"strings"
)

// CompleteDiagnosis uses the owner's effective model configuration. Output and
// tool loops are bounded by the diagnosis executor independently of HTTP clients.
func (s *Service) CompleteDiagnosis(ctx context.Context, username, system, prompt string) (string, error) {
	client, cfg := s.getClientForUser(username)
	if !cfg.Enabled || strings.TrimSpace(cfg.BaseURL) == "" {
		return "", fmt.Errorf("未启用或配置 AI 模型")
	}
	var answer strings.Builder
	err := client.StreamChat(ctx, prompt, AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
		if answer.Len()+len(chunk) > 64000 {
			return fmt.Errorf("diagnosis response exceeds limit")
		}
		answer.WriteString(chunk)
		return nil
	})
	return answer.String(), err
}
