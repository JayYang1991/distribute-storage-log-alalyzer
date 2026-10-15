package ai

import (
	"testing"
	"time"
)

func TestMatchSaliencyCategory(t *testing.T) {
	tests := []struct {
		name        string
		line        string
		wantCat     string
		wantMatched bool
	}{
		{
			name:        "CONFIG_LIFECYCLE - reload",
			line:        "admin reload osd.1 config from file",
			wantCat:     "CONFIG_LIFECYCLE",
			wantMatched: true,
		},
		{
			name:        "CONFIG_LIFECYCLE - scrub",
			line:        "pg 1.2f deep-scrub initiated by scheduler",
			wantCat:     "CONFIG_LIFECYCLE",
			wantMatched: true,
		},
		{
			name:        "CONFIG_LIFECYCLE - draining",
			line:        "node node-3 is draining pods",
			wantCat:     "CONFIG_LIFECYCLE",
			wantMatched: true,
		},
		{
			name:        "TOPOLOGY - election",
			line:        "mon election started for epoch 42",
			wantCat:     "TOPOLOGY",
			wantMatched: true,
		},
		{
			name:        "RESOURCE - cgroup throttle",
			line:        "cgroup memory throttle triggered for process",
			wantCat:     "RESOURCE",
			wantMatched: true,
		},
		{
			name:        "STORAGE - wal commit slow",
			line:        "wal commit slow took 3500ms on /dev/nvme0n1",
			wantCat:     "STORAGE",
			wantMatched: true,
		},
		{
			name:        "NETWORK - connection reset",
			line:        "peer 192.168.1.10:6800 connection reset by peer",
			wantCat:     "NETWORK",
			wantMatched: true,
		},
		{
			name:        "Benign - heartbeat ok",
			line:        "heartbeat ok from peer 192.168.1.10:6800 alive",
			wantCat:     "",
			wantMatched: false,
		},
		{
			name:        "Benign - health check ok",
			line:        "status tick health check ok",
			wantCat:     "",
			wantMatched: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cat, matched := MatchSaliencyCategory(tt.line)
			if matched != tt.wantMatched {
				t.Errorf("MatchSaliencyCategory(%q) matched = %v, want %v", tt.line, matched, tt.wantMatched)
			}
			if matched && cat != tt.wantCat {
				t.Errorf("MatchSaliencyCategory(%q) cat = %v, want %v", tt.line, cat, tt.wantCat)
			}
		})
	}
}

func TestInfoRingBuffer(t *testing.T) {
	rb := NewInfoRingBuffer(5)

	// Add 7 items (should wrap around and keep last 5)
	rb.Add(10, "2026-03-29 10:00:01", "admin reload config")
	rb.Add(11, "2026-03-29 10:00:02", "routine ping ok") // benign, ignored
	rb.Add(12, "2026-03-29 10:00:03", "node draining active")
	rb.Add(13, "2026-03-29 10:00:04", "wal commit slow on /dev/sda")
	rb.Add(14, "2026-03-29 10:00:05", "rebalance started for pool 2")
	rb.Add(15, "2026-03-29 10:00:06", "deep-scrub completed on pg 1.1")
	rb.Add(16, "2026-03-29 10:00:07", "socket closed for client")

	// Target mutation incident is at Line 20, time 10:00:15
	targetTime, _ := time.Parse("2006-01-02 15:04:05", "2026-03-29 10:00:15")
	events := rb.ExtractPreIncidentWindow(targetTime, 20, 60.0, 10)

	if len(events) == 0 {
		t.Fatalf("expected saliency events, got 0")
	}

	// Saliency events should be sorted chronologically
	for i := 1; i < len(events); i++ {
		if events[i].LineNumber <= events[i-1].LineNumber {
			t.Errorf("events not chronologically sorted: %d vs %d", events[i].LineNumber, events[i-1].LineNumber)
		}
	}

	// Check that line 10 was evicted because capacity is 5
	for _, ev := range events {
		if ev.LineNumber == 10 {
			t.Errorf("expected line 10 to be evicted by ring buffer")
		}
	}
}
