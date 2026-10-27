package main

import (
	"bytes"
	"context"
	"dist-log-analyzer/internal/console"
	"strings"
	"testing"
	"time"
)

func TestCLIHumanOutputTimestamps(t *testing.T) {
	for _, command := range []string{"help", "version"} {
		var out bytes.Buffer
		if err := run(context.Background(), []string{command}, &out); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
			end := strings.Index(line, "] ")
			if end < 0 {
				t.Fatalf("missing CLI timestamp: %q", line)
			}
			if _, err := time.Parse(console.TimeLayout, line[1:end]); err != nil {
				t.Fatal(err)
			}
		}
	}
}
