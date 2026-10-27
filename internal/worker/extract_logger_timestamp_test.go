package worker

import (
	"dist-log-analyzer/internal/console"
	"strings"
	"testing"
	"time"
)

func TestExtractLoggerTimestampsEveryLine(t *testing.T) {
	logger := NewExtractProcessLogger(t.TempDir(), "alice", "archive")
	logger.Infof("first\nsecond\n")
	logger.StartSection("phase")
	text, _, err := logger.GetLogs()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("unexpected lines %q", text)
	}
	for _, line := range lines {
		end := strings.Index(line, "] ")
		if end < 0 {
			t.Fatalf("missing timestamp: %q", line)
		}
		if _, err := time.Parse(console.TimeLayout, line[1:end]); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(text, "] [INFO] second") {
		t.Fatal("lost log level on continuation")
	}
}
