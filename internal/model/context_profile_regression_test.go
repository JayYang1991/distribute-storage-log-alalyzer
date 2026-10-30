package model

import "testing"

func TestProfileZeroOutputDoesNotInheritPrevious(t *testing.T) {
	c := AIConfig{ActiveModelID: "auto", MaxTokens: 65536, Models: []AIModelProfile{{ID: "auto", ContextWindow: 8192}}}
	c.SyncActiveFields()
	if c.MaxTokens != 0 || c.ContextWindow != 8192 {
		t.Fatalf("stale output configuration: %+v", c)
	}
}
