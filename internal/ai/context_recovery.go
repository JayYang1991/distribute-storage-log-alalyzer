package ai

import (
	"context"
	"errors"
	"strings"
)

// IsContextExceeded recognizes local guards and sanitized remote adapter errors.
func IsContextExceeded(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrModelContextExceeded) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "context_length") || strings.Contains(s, "context length") || strings.Contains(s, "maximum context") || strings.Contains(s, "上下文预算超限") || strings.Contains(s, "上下文 token 窗口超限") || (strings.Contains(s, "token") && strings.Contains(s, "exceed"))
}

// CheckContext checks the complete adapter input before launching an external executor.
// It never truncates task instructions or evidence silently.
func (c *Client) CheckContext(ctx context.Context, system, prompt string, output int) error {
	spec := c.resolveModelSpec(ctx)
	if output <= 0 {
		output = c.effectiveOutput()
	}
	tm := GetDefaultTokenSpecManager()
	st, pt := tm.EstimateTokens(system), tm.EstimateTokens(prompt)
	if st+pt+output+512 > spec.ContextWindow {
		return &ModelContextExceededError{ContextSource: spec.Source, ContextWindow: spec.ContextWindow, SystemTokens: st, PromptTokens: pt, RequestedOutput: output, Reserve: 512, TotalEstimated: st + pt + output + 512, ModelName: c.cfg.Model}
	}
	return nil
}
