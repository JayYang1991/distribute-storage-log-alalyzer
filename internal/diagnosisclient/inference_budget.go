package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
)

func (c *Client) inferenceContext(ctx context.Context, t diagnosis.Task) context.Context {
	if t.ExecutionCapabilities.ContextProtocolVersion < diagnosis.InferenceBudgetVersion {
		return ctx
	}
	call := func(ctx context.Context, action, id string, req *model.InferenceReservation, result any) error {
		if err := c.call(ctx, "inference-budget", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "budget_action": action, "model_id": id, "inference": req}, result); err != nil {
			return fmt.Errorf("%w: inference budget: %v", aicontext.ErrPersistence, err)
		}
		return nil
	}
	return aicontext.WithRequiredCapabilities(aicontext.WithInferenceLedger(ctx, aicontext.InferenceLedger{
		Reserve: func(ctx context.Context, req model.InferenceReservation) error {
			return call(ctx, "reserve", "", &req, nil)
		},
		Failed: func(ctx context.Context, id string) error { return call(ctx, "failed", id, nil, nil) },
		Allowed: func(ctx context.Context, id string) (bool, error) {
			var result struct {
				Allowed bool `json:"allowed"`
			}
			err := call(ctx, "allowed", id, nil, &result)
			return result.Allowed, err
		},
	}), "platform_json")
}
