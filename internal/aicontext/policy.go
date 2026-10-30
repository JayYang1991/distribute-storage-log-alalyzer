package aicontext

import "context"

type plannerKey struct{}
type Planner func(context.Context, string, string) Budget

func WithPlanner(ctx context.Context, p Planner) context.Context {
	return context.WithValue(ctx, plannerKey{}, p)
}
func Plan(ctx context.Context, system, prompt string) (Budget, bool) {
	p, ok := ctx.Value(plannerKey{}).(Planner)
	if !ok {
		return Budget{}, false
	}
	return p(ctx, system, prompt), true
}
