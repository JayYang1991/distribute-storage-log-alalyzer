package diagnosisclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSandboxModeValidationAndSafeOnlyNoDowngrade(t *testing.T) {
	// Invalid enum values rejected.
	for _, ex := range []Executor{
		{ID: "bad-proto", Kind: "command", Command: "c", Protocol: "grpc"},
		{ID: "bad-sb", Kind: "command", Command: "c", SandboxMode: "docker"},
		{ID: "proto-on-codex", Kind: "codex", Protocol: "stdio_rpc_v1"},
		{ID: "sb-on-claude", Kind: "claude", SandboxMode: "workspace_strict"},
	} {
		if err := ValidateExecutors([]Executor{ex}); err == nil {
			t.Errorf("expected validation error for %s", ex.ID)
		}
	}

	// safe_only allows upgrading none -> workspace_ro_inputs -> workspace_strict.
	base := []Executor{{ID: "sb-exec", Kind: "command", Command: "/opt/bin/cli", SandboxMode: "none"}}
	ro := "workspace_ro_inputs"
	strict := "workspace_strict"
	none := "none"

	up1, err := applyExecutorConfigPatch(base, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "sb-exec",
		BaseConfigHash: executorConfigHash(base[0]),
		Patch:          model.RuntimeExecutorConfigPatch{SandboxMode: &ro},
	}, RemoteConfigPolicySafeOnly)
	if err != nil || up1[0].SandboxMode != ro {
		t.Fatalf("expected safe_only upgrade to ro_inputs, got %+v err=%v", up1, err)
	}

	up2, err := applyExecutorConfigPatch(up1, model.RuntimeConfigUpdateRequest{
		ExecutorID:     "sb-exec",
		BaseConfigHash: executorConfigHash(up1[0]),
		Patch:          model.RuntimeExecutorConfigPatch{SandboxMode: &strict},
	}, RemoteConfigPolicySafeOnly)
	if err != nil || up2[0].SandboxMode != strict {
		t.Fatalf("expected safe_only upgrade to strict, got %+v err=%v", up2, err)
	}

	// safe_only blocks downgrading strict -> ro_inputs or none.
	for _, targetMode := range []string{ro, none} {
		m := targetMode
		if _, err := applyExecutorConfigPatch(up2, model.RuntimeConfigUpdateRequest{
			ExecutorID:     "sb-exec",
			BaseConfigHash: executorConfigHash(up2[0]),
			Patch:          model.RuntimeExecutorConfigPatch{SandboxMode: &m},
		}, RemoteConfigPolicySafeOnly); err == nil {
			t.Errorf("expected safe_only to block downgrade from strict to %q", targetMode)
		}
	}
}

func TestSandboxBwrapArgsAndMissingBinaryFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		if _, _, err := wrapCommandWithSandbox("workspace_ro_inputs", nil, t.TempDir(), "/bin/echo", []string{"hi"}); err == nil {
			t.Fatal("expected non-Linux sandbox_mode to fail closed")
		}
		return
	}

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
