package diagnosisclient

import (
	"testing"
	"time"
)

func TestEffectiveSessionIdleTTL(t *testing.T) {
	t.Setenv("DISTLOG_AGENT_SESSION_IDLE_TTL_SEC", "")

	c := &Client{}
	if got := c.effectiveSessionIdleTTL(); got != 45*time.Minute {
		t.Fatalf("default effectiveSessionIdleTTL() = %v, want 45m", got)
	}
	if wp := c.ensureWarmPool(); wp.idleTTL != 45*time.Minute {
		t.Fatalf("warmPool.idleTTL = %v, want 45m", wp.idleTTL)
	}
	if rp := c.ensureRPCPool(); rp.idleTTL != 45*time.Minute {
		t.Fatalf("rpcPool.idleTTL = %v, want 45m", rp.idleTTL)
	}

	// Env override
	t.Setenv("DISTLOG_AGENT_SESSION_IDLE_TTL_SEC", "5400")
	cEnv := &Client{}
	if got := cEnv.effectiveSessionIdleTTL(); got != 90*time.Minute {
		t.Fatalf("env effectiveSessionIdleTTL() = %v, want 90m", got)
	}

	// Invalid env falls back to default
	t.Setenv("DISTLOG_AGENT_SESSION_IDLE_TTL_SEC", "not-a-number")
	if got := (&Client{}).effectiveSessionIdleTTL(); got != 45*time.Minute {
		t.Fatalf("invalid env effectiveSessionIdleTTL() = %v, want 45m", got)
	}

	// Field takes precedence over env
	t.Setenv("DISTLOG_AGENT_SESSION_IDLE_TTL_SEC", "5400")
	cField := &Client{SessionIdleTTL: 2 * time.Hour}
	if got := cField.effectiveSessionIdleTTL(); got != 2*time.Hour {
		t.Fatalf("field effectiveSessionIdleTTL() = %v, want 2h", got)
	}
	if wp := cField.ensureWarmPool(); wp.idleTTL != 2*time.Hour {
		t.Fatalf("warmPool.idleTTL = %v, want 2h", wp.idleTTL)
	}
	if rp := cField.ensureRPCPool(); rp.idleTTL != 2*time.Hour {
		t.Fatalf("rpcPool.idleTTL = %v, want 2h", rp.idleTTL)
	}

	// Clamping bounds [60s, 4h]
	if got := (&Client{SessionIdleTTL: 10 * time.Second}).effectiveSessionIdleTTL(); got != MinSessionIdleTTL {
		t.Fatalf("low clamp = %v, want %v", got, MinSessionIdleTTL)
	}
	if got := (&Client{SessionIdleTTL: 10 * time.Hour}).effectiveSessionIdleTTL(); got != MaxSessionIdleTTL {
		t.Fatalf("high clamp = %v, want %v", got, MaxSessionIdleTTL)
	}
}

func TestAdaptiveLogFlushInterval(t *testing.T) {
	if got := adaptiveLogFlushInterval(0); got != 1500*time.Millisecond {
		t.Fatalf("elapsed 0 = %v, want 1500ms", got)
	}
	if got := adaptiveLogFlushInterval(4*time.Minute + 59*time.Second); got != 1500*time.Millisecond {
		t.Fatalf("elapsed 4m59s = %v, want 1500ms", got)
	}
	if got := adaptiveLogFlushInterval(5 * time.Minute); got != 3000*time.Millisecond {
		t.Fatalf("elapsed 5m = %v, want 3000ms", got)
	}
	if got := adaptiveLogFlushInterval(30 * time.Minute); got != 3000*time.Millisecond {
		t.Fatalf("elapsed 30m = %v, want 3000ms", got)
	}
}
