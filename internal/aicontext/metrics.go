package aicontext

import (
	"fmt"
	"io"
	"sync/atomic"
)

var estimatedChecks, exactChecks, exceededChecks, fallbacks atomic.Uint64
var recovered, recoveryFailed atomic.Uint64

func RecordRecovery(success bool) {
	if success {
		recovered.Add(1)
	} else {
		recoveryFailed.Add(1)
	}
}

func RecordBudget(b Budget) {
	if b.Estimated {
		estimatedChecks.Add(1)
	} else {
		exactChecks.Add(1)
	}
	if !b.Fits() {
		exceededChecks.Add(1)
	}
}
func RecordFallback() { fallbacks.Add(1) }

func ExceededChecksCount() uint64 {
	return exceededChecks.Load()
}

// WriteMetrics uses fixed labels only; it never exports model names or prompts.
func WriteMetrics(w io.Writer) {
	fmt.Fprintf(w, "# TYPE ai_context_recoveries_total counter\nai_context_recoveries_total{outcome=\"success\"} %d\nai_context_recoveries_total{outcome=\"failed\"} %d\n", recovered.Load(), recoveryFailed.Load())
	fmt.Fprintf(w, "# TYPE ai_context_budget_checks_total counter\nai_context_budget_checks_total{counting=\"estimated\"} %d\nai_context_budget_checks_total{counting=\"deployment\"} %d\n# TYPE ai_context_exceeded_checks_total counter\nai_context_exceeded_checks_total %d\n# TYPE ai_context_fallback_attempts_total counter\nai_context_fallback_attempts_total %d\n", estimatedChecks.Load(), exactChecks.Load(), exceededChecks.Load(), fallbacks.Load())
}
