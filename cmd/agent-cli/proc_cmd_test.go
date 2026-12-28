package main

import (
	"bytes"
	"strings"
	"testing"

	"dist-log-analyzer/internal/agentcli"
)

func TestProcCommandUsageAndValidation(t *testing.T) {
	var buf bytes.Buffer
	if err := runProcCommand([]string{"help"}, &buf); err != nil {
		t.Fatalf("proc help failed: %v", err)
	}
	if !strings.Contains(buf.String(), "reload") {
		t.Fatalf("expected reload in help output, got %q", buf.String())
	}

	buf.Reset()
	if err := runProcCommand([]string{"start"}, &buf); err == nil || !strings.Contains(err.Error(), "requires a process name") {
		t.Fatalf("expected missing name error, got %v", err)
	}

	buf.Reset()
	if err := runProcCommand([]string{"bogus"}, &buf); err == nil || !strings.Contains(err.Error(), "unknown proc action") {
		t.Fatalf("expected unknown action error, got %v", err)
	}

	buf.Reset()
	printManagedProcesses(&buf, []agentcli.ManagedProcessStatus{
		{Name: "im-adapter", Enabled: true, State: "running", PID: 1234, Restarts: 1, Command: "/bin/agent-cli"},
	})
	if !strings.Contains(buf.String(), "im-adapter") || !strings.Contains(buf.String(), "running") || !strings.Contains(buf.String(), "1234") {
		t.Fatalf("unexpected printed status: %q", buf.String())
	}
}
