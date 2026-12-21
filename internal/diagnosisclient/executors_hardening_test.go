package diagnosisclient

import (
	"bytes"
	"strings"
	"testing"
)

func TestRingBufferWriterRetainsTail(t *testing.T) {
	rb := newRingBufferWriter(10)
	_, _ = rb.Write([]byte("012345"))
	if got := string(rb.Bytes()); got != "012345" {
		t.Fatalf("expected 012345, got %q", got)
	}
	_, _ = rb.Write([]byte("6789abcd"))
	if got := string(rb.Bytes()); got != "456789abcd" {
		t.Fatalf("expected tail 456789abcd, got %q", got)
	}
	// Write chunk larger than capacity
	_, _ = rb.Write([]byte("XYZ-CRASH-TAIL-12345"))
	if got := string(rb.Bytes()); got != "TAIL-12345" {
		t.Fatalf("expected TAIL-12345, got %q", got)
	}
	// Large write simulation (> 64 KiB)
	rbLarge := newRingBufferWriter(64 << 10)
	noise := bytes.Repeat([]byte("n"), 128<<10)
	_, _ = rbLarge.Write(noise)
	_, _ = rbLarge.Write([]byte("FATAL: segfault at 0x0"))
	if !strings.HasSuffix(string(rbLarge.Bytes()), "FATAL: segfault at 0x0") {
		t.Fatalf("expected crash tail preserved in large ring buffer")
	}
}

func TestBuildCodexArgsDisablesMemoriesByDefault(t *testing.T) {
	args := buildCodexArgs(Executor{Kind: "codex"}, nil)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-c features.memories=false") {
		t.Fatalf("expected features.memories=false injected by default, got: %s", joined)
	}
	if !strings.Contains(joined, "--ephemeral") {
		t.Fatalf("expected --ephemeral for stateless run, got: %s", joined)
	}

	// Explicit override should not be duplicated.
	overrideArgs := buildCodexArgs(Executor{Kind: "codex", Args: []string{"-c", "features.memories=true"}}, nil)
	count := 0
	for _, a := range overrideArgs {
		if strings.Contains(a, "features.memories") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected explicit features.memories override not duplicated, got %d occurrences: %v", count, overrideArgs)
	}
}
