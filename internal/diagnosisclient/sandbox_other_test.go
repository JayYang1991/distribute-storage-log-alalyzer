//go:build !linux

package diagnosisclient

import (
	"context"
	"strings"
	"testing"
)

func TestSandboxNonLinuxFailClosed(t *testing.T) {
	if hasSandboxBinary() {
		t.Fatal("expected hasSandboxBinary() to be false on non-Linux hosts")
	}

	dir := t.TempDir()
	for _, mode := range []string{"workspace_ro_inputs", "workspace_strict"} {
		_, _, err := wrapCommandWithSandbox(mode, nil, dir, "/bin/echo", []string{"hi"})
		if err == nil || !strings.Contains(err.Error(), "Linux") || !strings.Contains(err.Error(), "bwrap") {
			t.Fatalf("expected fail-closed Linux/bwrap error for mode %q, got %v", mode, err)
		}
	}

	gotExe, gotArgs, err := wrapCommandWithSandbox("none", nil, dir, "/bin/echo", []string{"hi"})
	if err != nil {
		t.Fatalf("expected mode \"none\" to pass through without error, got %v", err)
	}
	if gotExe != "/bin/echo" || len(gotArgs) != 1 || gotArgs[0] != "hi" {
		t.Fatalf("expected mode \"none\" passthrough (/bin/echo [hi]), got %q %v", gotExe, gotArgs)
	}

	c := &Client{
		WorkDir: dir,
		Executors: []Executor{{
			ID:          "sb-nonlinux",
			Kind:        "command",
			Command:     "cmd",
			SandboxMode: "workspace_ro_inputs",
		}},
	}
	caps := c.Discover(context.Background())
	if len(caps) != 1 || caps[0].Available || !strings.Contains(caps[0].HealthError, "bwrap") {
		t.Fatalf("expected Discover to mark sandbox executor unavailable on non-Linux, got %+v", caps)
	}
	doc := c.Doctor(context.Background())
	if doc.HasBwrap || doc.Executors[0].Available || !strings.Contains(doc.Executors[0].Error, "bwrap") {
		t.Fatalf("expected Doctor to report HasBwrap=false and unavailable executor on non-Linux, got %+v", doc)
	}
}
