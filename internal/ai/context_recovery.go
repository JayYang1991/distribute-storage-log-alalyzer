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
	b := c.RequestBudget(ctx, []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": prompt}}, output)
	if !b.Fits() {
		return &ModelContextExceededError{ContextSource: spec.Source, ContextWindow: b.Window, SystemTokens: b.System, PromptTokens: b.Input, RequestedOutput: b.Output, Reserve: b.Reserve, TotalEstimated: b.Total(), ModelName: c.cfg.Model}
	}
	return nil
}
