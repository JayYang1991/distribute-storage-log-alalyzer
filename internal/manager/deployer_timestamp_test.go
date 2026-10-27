package manager

import (
	"bytes"
	"dist-log-analyzer/internal/console"
	"strings"
	"testing"
	"time"
)

func assertDeploymentTimes(t *testing.T, text string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		end := strings.Index(line, "] ")
		if end < 0 {
			t.Fatalf("missing deployment timestamp: %q", line)
		}
		if _, err := time.Parse(console.TimeLayout, line[1:end]); err != nil {
			t.Fatal(err)
		}
	}
}
func TestDeploymentLogStreamingTimestamps(t *testing.T) {
	var out bytes.Buffer
	w := newSafeLogWriter(console.NewWriter(&out))
	w.Printf("first\nsecond\n")
	w.Write([]byte("stream"))
	w.Write([]byte(" continued\n"))
	assertDeploymentTimes(t, out.String())
	if strings.Count(out.String(), "] ") != 3 || !strings.Contains(out.String(), "] stream continued") {
		t.Fatalf("corrupt stream: %q", out.String())
	}
}
func TestDeploymentValidationLogTimestamp(t *testing.T) {
	var out bytes.Buffer
	if err := DeployWorkerViaSSH(SSHDeployOptions{}, &out); err == nil {
		t.Fatal("expected disk validation failure")
	}
	assertDeploymentTimes(t, out.String())
}
