//go:build linux

package diagnosisclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxBwrapArgsAndMissingBinaryFailClosed(t *testing.T) {
	dir := t.TempDir()
	ws := &TaskWorkspace{
		RootDir:      dir,
		WorkspaceDir: filepath.Join(dir, "work"),
		InputsDir:    filepath.Join(dir, "inputs"),
		OutputsDir:   filepath.Join(dir, "outputs"),
		TmpDir:       filepath.Join(dir, "tmp"),
	}
	for _, d := range []string{ws.WorkspaceDir, ws.InputsDir, ws.OutputsDir, ws.TmpDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	roArgs, err := buildBwrapSandboxArgs("workspace_ro_inputs", ws, ws.WorkspaceDir, "/opt/cli", []string{"--flag"})
	if err != nil {
		t.Fatalf("buildBwrapSandboxArgs ro_inputs failed: %v", err)
	}
	roJoined := strings.Join(roArgs, " ")
	for _, want := range []string{"--die-with-parent", "--ro-bind / /", "--bind " + ws.OutputsDir, "--bind " + ws.TmpDir, "--ro-bind " + ws.InputsDir, "-- /opt/cli --flag"} {
		if !strings.Contains(roJoined, want) {
			t.Errorf("expected %q in bwrap ro_inputs args: %s", want, roJoined)
		}
	}
	if strings.Contains(roJoined, "--unshare-net") {
		t.Errorf("workspace_ro_inputs should not set --unshare-net: %s", roJoined)
	}

	strictArgs, err := buildBwrapSandboxArgs("workspace_strict", ws, ws.WorkspaceDir, "/opt/cli", []string{"--flag"})
	if err != nil {
		t.Fatalf("buildBwrapSandboxArgs strict failed: %v", err)
	}
	if !strings.Contains(strings.Join(strictArgs, " "), "--unshare-net") {
		t.Errorf("workspace_strict must set --unshare-net: %v", strictArgs)
	}

	// Simulate missing bwrap: wrapCommandWithSandbox, Discover, and Doctor must fail closed.
	origLookPath := lookPathBwrap
	lookPathBwrap = func() (string, error) { return "", errors.New("bwrap not found") }
	defer func() { lookPathBwrap = origLookPath }()

	if _, _, err := wrapCommandWithSandbox("workspace_strict", ws, ws.WorkspaceDir, "/bin/echo", []string{"hi"}); err == nil || !strings.Contains(err.Error(), "bwrap") {
		t.Fatalf("expected explicit bwrap missing error, got %v", err)
	}

	c := &Client{
		WorkDir: dir,
		Executors: []Executor{{
			ID:          "sb-missing",
			Kind:        "command",
			Command:     "sh",
			SandboxMode: "workspace_ro_inputs",
		}},
	}
	caps := c.Discover(context.Background())
	if len(caps) != 1 || caps[0].Available || !strings.Contains(caps[0].HealthError, "bwrap") {
		t.Fatalf("expected Discover to mark sandbox executor unavailable without bwrap, got %+v", caps)
	}
	doc := c.Doctor(context.Background())
	if doc.HasBwrap || doc.Executors[0].Available || !strings.Contains(doc.Executors[0].Error, "bwrap") {
		t.Fatalf("expected Doctor to report HasBwrap=false and unavailable executor, got %+v", doc)
	}
}
