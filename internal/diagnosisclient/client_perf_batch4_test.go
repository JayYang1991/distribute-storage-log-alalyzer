package diagnosisclient

import (
	"fmt"
	"testing"
	"time"
)

func TestWarmPoolScalesWithMaxConcurrency(t *testing.T) {
	c := &Client{MaxConcurrency: 20}
	pool := c.ensureWarmPool()
	if pool.maxSize != 40 {
		t.Fatalf("expected WarmSessionPool maxSize=40 for MaxConcurrency=20, got %d", pool.maxSize)
	}

	cDefault := &Client{}
	poolDef := cDefault.ensureWarmPool()
	if poolDef.maxSize < 16 {
		t.Fatalf("expected default WarmSessionPool maxSize >= 16, got %d", poolDef.maxSize)
	}
}

func TestPersistentRPCPoolEvictsIdleLRUAtMaxSize(t *testing.T) {
	now := time.Now()
	pool := NewPersistentRPCPoolWithLimit(5*time.Minute, 2)
	pool.now = func() time.Time { return now }

	spawn := func() (*rpcProcess, error) {
		return &rpcProcess{waitDone: make(chan struct{})}, nil
	}

	p1, err := pool.getOrSpawn(rpcPoolKey("e", "s1", "h"), "e", "h", spawn)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	p2, err := pool.getOrSpawn(rpcPoolKey("e", "s2", "h"), "e", "h", spawn)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	// Adding p3 must evict idle LRU process p1.
	p3, err := pool.getOrSpawn(rpcPoolKey("e", "s3", "h"), "e", "h", spawn)
	if err != nil {
		t.Fatal(err)
	}

	pool.mu.Lock()
	size := len(pool.procs)
	_, hasP1 := pool.procs[p1.key]
	_, hasP2 := pool.procs[p2.key]
	_, hasP3 := pool.procs[p3.key]
	pool.mu.Unlock()

	if size != 2 {
		t.Fatalf("expected pool capped at 2, got %d", size)
	}
	if hasP1 || !hasP2 || !hasP3 {
		t.Fatalf("expected p1 evicted and p2/p3 retained, got hasP1=%v hasP2=%v hasP3=%v", hasP1, hasP2, hasP3)
	}

	// Verify ensureRPCPool scales with MaxConcurrency.
	c := &Client{MaxConcurrency: 24}
	scaled := c.ensureRPCPool()
	if scaled.maxSize != 48 {
		t.Fatalf("expected RPCPool maxSize=48 for MaxConcurrency=24, got %d (%s)", scaled.maxSize, fmt.Sprint(scaled))
	}
}
