package worker

import (
	"context"
	"sync"
)

const defaultChartReducerBudget int64 = 2 * 1024 * 1024 * 1024

type chartReducerBudgetKey struct{}
type chartReducerBudget struct {
	mu          sync.Mutex
	used, limit int64
}

func (b *chartReducerBudget) reserve(bytes int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if bytes < 0 || bytes > b.limit-b.used {
		return false
	}
	b.used += bytes
	return true
}
func withChartReducerBudget(ctx context.Context, limit int64) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(chartReducerBudgetKey{}) != nil {
		return ctx
	}
	if limit <= 0 {
		limit = defaultChartReducerBudget
	}
	return context.WithValue(ctx, chartReducerBudgetKey{}, &chartReducerBudget{limit: limit})
}
func (r *BoundedTimeSeriesReducer) reserve(bytes int64) bool {
	if bytes < 0 || (r.MaxMemoryBudget > 0 && bytes > r.MaxMemoryBudget-r.currentMemory) {
		return false
	}
	if r.budget != nil && !r.budget.reserve(bytes) {
		return false
	}
	r.currentMemory += bytes
	return true
}

// Reserve realistic memory bounds before allocating an envelope:
// TargetBucketEnvelope struct (~128B) + slice headers +
// SumVals, FirstVals, LastVals backing arrays (3 * 8 * m) +
// MinSamples, MaxSamples elements (2 * 56 * m = 112 * m) +
// allowance for distinct peak vectors retained across the bucket (up to 4 * 8 * m = 32 * m).
// Total ~ 512 + 168 * m. We allocate 512 + 192 * m to accommodate memory alignment and GC bookkeeping safely.
func (r *BoundedTimeSeriesReducer) envelopeBytes() int64 {
	m := int64(r.NumMetrics)
	return 512 + 192*m
}
