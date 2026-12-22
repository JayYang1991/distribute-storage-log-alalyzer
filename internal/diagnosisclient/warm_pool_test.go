package diagnosisclient

import (
	"context"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestWarmSessionPoolLifecycleAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	pool := NewWarmSessionPool(5*time.Minute, 2)
	pool.now = func() time.Time { return now }

	// Miss on empty pool.
	if _, ok := pool.Acquire("exec-1", "scope-a", "fp1"); ok {
		t.Fatalf("expected miss on empty pool")
	}

	// Release and hit with matching fingerprint.
	pool.Release("exec-1", "scope-a", "sess-a", "fp1")
	entry, ok := pool.Acquire("exec-1", "scope-a", "fp1")
	if !ok || entry.SessionID != "sess-a" {
		t.Fatalf("expected warm hit for sess-a, got ok=%v entry=%+v", ok, entry)
	}
	hits, misses, active := pool.Stats()
	if hits != 1 || misses != 1 || active != 1 {
		t.Fatalf("unexpected stats after hit: hits=%d misses=%d active=%d", hits, misses, active)
	}

	// Release back and verify fingerprint mismatch evicts.
	pool.Release("exec-1", "scope-a", "sess-a", "fp1")
	if _, ok := pool.Acquire("exec-1", "scope-a", "fp2"); ok {
		t.Fatalf("expected miss and eviction on fingerprint mismatch")
	}

	// Max size eviction drops oldest entry.
	pool.Release("exec-1", "scope-1", "s1", "fp1")
	now = now.Add(10 * time.Second)
	pool.Release("exec-1", "scope-2", "s2", "fp1")
	now = now.Add(10 * time.Second)
	pool.Release("exec-1", "scope-3", "s3", "fp1")
	if _, ok := pool.Acquire("exec-1", "scope-1", "fp1"); ok {
		t.Fatalf("expected oldest entry scope-1 evicted at maxSize=2")
	}
	if _, ok := pool.Acquire("exec-1", "scope-2", "fp1"); !ok {
		t.Fatalf("expected scope-2 retained")
	}

	// TTL eviction via ReapIdle.
	pool.Release("exec-1", "scope-2", "s2", "fp1")
	now = now.Add(6 * time.Minute)
	if removed := pool.ReapIdle(); removed != 2 {
		t.Fatalf("expected 2 expired entries reaped, got %d", removed)
	}
	if _, ok := pool.Acquire("exec-1", "scope-3", "fp1"); ok {
		t.Fatalf("expected expired scope-3 absent after ReapIdle")
	}

	// Invalidate removes entry immediately.
	pool.Release("exec-1", "scope-x", "sx", "fp1")
	pool.Invalidate("exec-1", "scope-x")
	if _, ok := pool.Acquire("exec-1", "scope-x", "fp1"); ok {
		t.Fatalf("expected invalidated entry removed")
	}
}

func TestClientRunSessionConsultsWarmPool(t *testing.T) {
	c := &Client{
		ManagerURL: "http://127.0.0.1:8080",
		Token:      "tok",
		WorkDir:    t.TempDir(),
	}
	pool := c.ensureWarmPool()
	e := Executor{ID: "cmd-1", Kind: "command", Command: "echo", SessionMode: "capture"}
	tTask := diagnosis.Task{
		JobID:              "job-1",
		Kind:               "squad",
		Agent:              model.DiagnosisAgent{ID: "leader"},
		Issue:              model.DiagnosisIssue{ID: "iss-1", Kind: "squad_leader"},
		Run:                model.DiagnosisRun{ID: "run-1"},
		SessionFingerprint: "fp-match",
	}
	ws := &TaskWorkspace{InstanceID: "inst-1", WorkspaceDir: t.TempDir()}
	warmID := "11111111-2222-3333-4444-555555555555"
	pool.Release(e.ID, taskWarmScopeKey(tTask), warmID, "fp-match")

	sess, err := c.runSession(tTask, e, ws)
	if err != nil {
		t.Fatalf("runSession failed: %v", err)
	}
	if sess.ID != warmID || !sess.RanOnce {
		t.Fatalf("expected warm pooled session %s (RanOnce=true), got id=%s ranOnce=%v", warmID, sess.ID, sess.RanOnce)
	}
	hits, _, _ := pool.Stats()
	if hits != 1 {
		t.Fatalf("expected warm pool hit count 1, got %d", hits)
	}

	// ReapIdle wired into reapSessions must not panic on empty/expired pool.
	c.reapSessions(context.Background())
}
