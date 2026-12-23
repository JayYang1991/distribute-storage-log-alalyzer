package diagnosisclient

import (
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

	// Empty and "none" sandbox modes pass through unchanged on all platforms.
	dir := t.TempDir()
	for _, mode := range []string{"", "none"} {
		gotExe, gotArgs, err := wrapCommandWithSandbox(mode, nil, dir, "/bin/echo", []string{"hi"})
		if err != nil {
			t.Fatalf("expected mode %q to pass through without error, got %v", mode, err)
		}
		if gotExe != "/bin/echo" || len(gotArgs) != 1 || gotArgs[0] != "hi" {
			t.Fatalf("expected mode %q passthrough (/bin/echo [hi]), got %q %v", mode, gotExe, gotArgs)
		}
	}
}
