package aicontext

import (
	"context"
	"dist-log-analyzer/internal/model"
)

type inferenceKey struct{}
type capabilityKey struct{}
type InferenceLedger struct {
	Reserve func(context.Context, model.InferenceReservation) error
	Failed  func(context.Context, string) error
	Allowed func(context.Context, string) (bool, error)
}

func WithInferenceLedger(ctx context.Context, ledger InferenceLedger) context.Context {
	return context.WithValue(ctx, inferenceKey{}, ledger)
}
func ReserveInference(ctx context.Context, request model.InferenceReservation) error {
	if ledger, ok := ctx.Value(inferenceKey{}).(InferenceLedger); ok && ledger.Reserve != nil {
		return ledger.Reserve(ctx, request)
	}
	return nil
}
func ContextModelFailed(ctx context.Context, id string) error {
	if ledger, ok := ctx.Value(inferenceKey{}).(InferenceLedger); ok && ledger.Failed != nil {
		return ledger.Failed(ctx, id)
	}
	return nil
}
func ContextModelAllowed(ctx context.Context, id string) (bool, error) {
	if ledger, ok := ctx.Value(inferenceKey{}).(InferenceLedger); ok && ledger.Allowed != nil {
		return ledger.Allowed(ctx, id)
	}
	return true, nil
}
func WithRequiredCapabilities(ctx context.Context, capabilities ...string) context.Context {
	return context.WithValue(ctx, capabilityKey{}, append([]string{}, capabilities...))
}
func RequiredCapabilities(ctx context.Context) []string {
	v, _ := ctx.Value(capabilityKey{}).([]string)
	return v
}
