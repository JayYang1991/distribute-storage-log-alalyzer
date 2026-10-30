package diagnosisclient

import (
	"dist-log-analyzer/internal/model"
	"testing"
)

func TestContextSupportDoesNotClaimHiddenNativeAccounting(t *testing.T) {
	for _, kind := range []string{"api", "codex", "claude", "opencode", "command", "custom"} {
		c := executorContextSupport(Executor{Kind: kind, Model: model.AIConfig{ContextWindow: 32768}})
		if c.Version != 1 || c.Window != 32768 || c.TokenAccounting != "estimated_platform_input" {
			t.Fatal(kind, c)
		}
		if kind != "api" && (c.Visibility != "platform_input_only" || c.NativeCompaction != "unknown") {
			t.Fatal("hidden transcript claimed observable", kind, c)
		}
		if kind == "custom" && c.Recovery != "unknown" {
			t.Fatal("unimplemented recovery advertised")
		}
	}
	if executorContextSupport(Executor{Kind: "api"}).Window != 0 {
		t.Fatal("fallback presented as declared window")
	}
}
