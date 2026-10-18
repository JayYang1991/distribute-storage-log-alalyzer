package worker

import (
	"context"
	"sync"
)

const defaultChartReducerBudget int64 = 1024 * 1024 * 1024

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

// Reserve the worst case before allocating an envelope: each metric's min/max
// may retain a different complete vector, in addition to first/last/sum vectors.
func (r *BoundedTimeSeriesReducer) envelopeBytes() int64 {
	m := int64(r.NumMetrics)
	return 512 + 128*m + 8*m*(2*m+3)
}
