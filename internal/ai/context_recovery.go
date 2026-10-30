package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
)

// IsContextExceeded recognizes local guards and sanitized remote adapter errors.
func IsContextExceeded(err error) bool { return aicontext.IsExceeded(err) }

// CheckContext checks the complete adapter input before launching an external executor.
// It never truncates task instructions or evidence silently.
func (c *Client) CheckContext(ctx context.Context, system, prompt string, output int) error {
	spec := c.resolveModelSpec(ctx)
	if output <= 0 {
		output = c.effectiveOutput()
	}
	tm := GetDefaultTokenSpecManager()
	st, pt := tm.EstimateTokens(system), tm.EstimateTokens(prompt)
	budget := aicontext.Budget{Window: spec.ContextWindow, System: st, Input: pt, Output: output, Reserve: 512, Estimated: true}
	if !budget.Fits() {
		return &ModelContextExceededError{ContextSource: spec.Source, ContextWindow: spec.ContextWindow, SystemTokens: st, PromptTokens: pt, RequestedOutput: output, Reserve: 512, TotalEstimated: st + pt + output + 512, ModelName: c.cfg.Model}
	}
	return nil
}
