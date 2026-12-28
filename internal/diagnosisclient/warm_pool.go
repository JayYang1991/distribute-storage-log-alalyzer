package diagnosisclient

import (
	"fmt"
	"sync"
	"time"

	"dist-log-analyzer/internal/diagnosis"
)

const (
	defaultWarmPoolIdleTTL = 45 * time.Minute
	defaultWarmPoolMaxSize = 8
)

// WarmPoolEntry represents a reusable local CLI session held in memory.
type WarmPoolEntry struct {
	Key         string
	ExecutorID  string
	SessionID   string
	Fingerprint string
	LastUsedAt  time.Time
}

// WarmSessionPool caches healthy local CLI sessions keyed by (executorID, scopeKey)
// to avoid cold-starting identical executor contexts during burst turns.
type WarmSessionPool struct {
	mu      sync.Mutex
	entries map[string]WarmPoolEntry
	active  map[string]struct{}
	idleTTL time.Duration
	maxSize int
	hits    int64
	misses  int64
	now     func() time.Time
}

// NewWarmSessionPool creates a bounded warm session pool with idle TTL eviction.
func NewWarmSessionPool(idleTTL time.Duration, maxSize int) *WarmSessionPool {
	if idleTTL <= 0 {
		idleTTL = defaultWarmPoolIdleTTL
	}
	if maxSize <= 0 {
		maxSize = defaultWarmPoolMaxSize
	}
	return &WarmSessionPool{
		entries: make(map[string]WarmPoolEntry),
		active:  make(map[string]struct{}),
		idleTTL: idleTTL,
		maxSize: maxSize,
		now:     time.Now,
	}
}

func warmPoolKey(executorID, scopeKey string) string {
	return executorID + "\x00" + scopeKey
}

func (p *WarmSessionPool) nowTime() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// Acquire returns a reusable warm session if present, unexpired, and fingerprint-compatible.
func (p *WarmSessionPool) Acquire(executorID, scopeKey, fingerprint string) (WarmPoolEntry, bool) {
	if p == nil || executorID == "" || scopeKey == "" {
		return WarmPoolEntry{}, false
	}
	key := warmPoolKey(executorID, scopeKey)
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.entries[key]
	if !ok {
		p.misses++
		return WarmPoolEntry{}, false
	}
	now := p.nowTime()
	if p.idleTTL > 0 && now.Sub(entry.LastUsedAt) >= p.idleTTL {
		delete(p.entries, key)
		p.misses++
		return WarmPoolEntry{}, false
	}
	if fingerprint != "" && entry.Fingerprint != "" && entry.Fingerprint != fingerprint {
		delete(p.entries, key)
		p.misses++
		return WarmPoolEntry{}, false
	}
	delete(p.entries, key)
	p.active[key] = struct{}{}
	p.hits++
	return entry, true
}

// Release returns a healthy session back to the idle pool, evicting the oldest entry if full.
func (p *WarmSessionPool) Release(executorID, scopeKey, sessionID, fingerprint string) {
	if p == nil || executorID == "" || scopeKey == "" {
		return
	}
	key := warmPoolKey(executorID, scopeKey)
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, key)
	if sessionID == "" {
		return
	}
	p.entries[key] = WarmPoolEntry{
		Key:         key,
		ExecutorID:  executorID,
		SessionID:   sessionID,
		Fingerprint: fingerprint,
		LastUsedAt:  p.nowTime(),
	}
	for p.maxSize > 0 && len(p.entries) > p.maxSize {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, v := range p.entries {
			if first || v.LastUsedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.LastUsedAt
				first = false
			}
		}
		if oldestKey == "" {
			break
		}
		delete(p.entries, oldestKey)
	}
}

// Invalidate drops any pooled or active tracking record for the given executor/scope pair.
func (p *WarmSessionPool) Invalidate(executorID, scopeKey string) {
	if p == nil || executorID == "" || scopeKey == "" {
		return
	}
	key := warmPoolKey(executorID, scopeKey)
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.entries, key)
	delete(p.active, key)
}

// InvalidateBySessionID drops any pooled entry whose cached SessionID matches.
func (p *WarmSessionPool) InvalidateBySessionID(executorID, sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.entries {
		if v.SessionID == sessionID && (executorID == "" || v.ExecutorID == executorID) {
			delete(p.entries, k)
		}
	}
}

// ReapIdle removes all idle entries whose age reached or exceeded idleTTL.
func (p *WarmSessionPool) ReapIdle() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idleTTL <= 0 {
		return 0
	}
	now := p.nowTime()
	removed := 0
	for k, v := range p.entries {
		if now.Sub(v.LastUsedAt) >= p.idleTTL {
			delete(p.entries, k)
			removed++
		}
	}
	return removed
}

// Stats returns cumulative hit/miss counters and the number of currently checked-out sessions.
func (p *WarmSessionPool) Stats() (hits, misses int64, active int) {
	if p == nil {
		return 0, 0, 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits, p.misses, len(p.active)
}

func (c *Client) ensureWarmPool() *WarmSessionPool {
	c.warmPoolMu.Lock()
	defer c.warmPoolMu.Unlock()
	if c.warmPool == nil {
		maxSize := c.MaxConcurrency * 2
		if maxSize < 16 {
			maxSize = 16
		}
		if maxSize > 128 {
			maxSize = 128
		}
		c.warmPool = NewWarmSessionPool(c.effectiveSessionIdleTTL(), maxSize)
	}
	return c.warmPool
}

func taskWarmScopeKey(t diagnosis.Task) string {
	scopeKey := t.Issue.ID
	if t.Kind == "solo" {
		scopeKey = "solo-" + t.Agent.ID
		if t.SoloSessionGen > 0 {
			scopeKey = fmt.Sprintf("solo-%s-g%d", t.Agent.ID, t.SoloSessionGen)
		}
	} else if t.Kind == "squad" && t.Issue.Kind == "squad_leader" {
		scopeKey = "squad-" + t.Issue.Kind
	}
	return t.JobID + "\x00" + scopeKey + "\x00" + t.Agent.ID
}
