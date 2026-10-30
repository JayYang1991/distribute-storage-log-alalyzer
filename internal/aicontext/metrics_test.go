package aicontext

import (
	"bytes"
	"strings"
	"testing"
)

func TestMetricsFixedCardinality(t *testing.T) {
	RecordBudget(Budget{Window: 100, Input: 200, Output: 1, Estimated: true})
	RecordFallback()
	RecordRecovery(true)
	RecordRecovery(false)
	var output bytes.Buffer
	WriteMetrics(&output)
	for _, name := range []string{"ai_context_budget_checks_total", "ai_context_exceeded_checks_total", "ai_context_fallback_attempts_total", "ai_context_recoveries_total{outcome=\"success\"}", "ai_context_recoveries_total{outcome=\"failed\"}"} {
		if !strings.Contains(output.String(), name) {
			t.Fatal(output.String())
		}
	}
	if strings.Contains(output.String(), "model=") || strings.Contains(output.String(), "prompt=") {
		t.Fatal("unbounded metric labels")
	}
}
