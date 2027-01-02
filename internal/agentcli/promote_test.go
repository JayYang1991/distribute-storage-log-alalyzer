package agentcli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/fsutil"
	"dist-log-analyzer/internal/model"
)

func TestPromoteActiveBinaryAtomicSwapAndBackup(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	versionDir := filepath.Join(stateDir, "versions", "sha-v2")
	if err := os.MkdirAll(versionDir, 0700); err != nil {
		t.Fatal(err)
	}

	installExe := filepath.Join(dir, "agent-cli")
	candidateExe := filepath.Join(versionDir, "agent-cli")
	if err := os.WriteFile(installExe, []byte("binary-v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidateExe, []byte("binary-v2"), 0755); err != nil {
		t.Fatal(err)
	}

	promoted, backupPath, err := promoteActiveBinary(stateDir, candidateExe, installExe)
	if err != nil {
		t.Fatalf("promoteActiveBinary failed: %v", err)
	}
	if !promoted {
		t.Fatal("expected promoted=true")
	}
	gotNew, err := os.ReadFile(installExe)
	if err != nil || string(gotNew) != "binary-v2" {
		t.Fatalf("expected installExe updated to binary-v2, got %q (%v)", string(gotNew), err)
	}
	if backupPath == "" {
		t.Fatal("expected backupPath non-empty")
	}
	gotBackup, err := os.ReadFile(backupPath)
	if err != nil || string(gotBackup) != "binary-v1" {
		t.Fatalf("expected backup binary-v1 at %s, got %q (%v)", backupPath, string(gotBackup), err)
	}

	logBytes, err := os.ReadFile(filepath.Join(stateDir, "upgrade.log"))
	if err != nil || !strings.Contains(string(logBytes), "stage=promote_binary_ok") {
		t.Fatalf("expected promote_binary_ok log in upgrade.log, got %q (%v)", string(logBytes), err)
	}

	// Same path should be a clean no-op.
	samePromoted, _, err := promoteActiveBinary(stateDir, installExe, installExe)
	if err != nil || samePromoted {
		t.Fatalf("expected same path no-op, got promoted=%v err=%v", samePromoted, err)
	}
}

func TestPromoteActiveBinaryReadOnlyDirSkipsGracefully(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("non-root POSIX permission test")
	}
	dir := t.TempDir()
	installDir := filepath.Join(dir, "ro-install")
	stateDir := filepath.Join(dir, "state")
	candDir := filepath.Join(stateDir, "versions", "sha-v2")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(candDir, 0700); err != nil {
		t.Fatal(err)
	}
	installExe := filepath.Join(installDir, "agent-cli")
	candidateExe := filepath.Join(candDir, "agent-cli")
	if err := os.WriteFile(installExe, []byte("binary-v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidateExe, []byte("binary-v2"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(installDir, 0555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(installDir, 0755)

	promoted, backupPath, err := promoteActiveBinary(stateDir, candidateExe, installExe)
	if err != nil || promoted || backupPath != "" {
		t.Fatalf("expected graceful skip on read-only dir, got promoted=%v backup=%q err=%v", promoted, backupPath, err)
	}
	data, _ := os.ReadFile(installExe)
	if string(data) != "binary-v1" {
		t.Fatalf("read-only installExe modified unexpectedly: %q", string(data))
	}
	logBytes, err := os.ReadFile(filepath.Join(stateDir, "upgrade.log"))
	if err != nil || !strings.Contains(string(logBytes), "reason=install_dir_not_writable") {
		t.Fatalf("expected install_dir_not_writable log, got %q (%v)", string(logBytes), err)
	}
}

func TestSupervisorWaitLockHandoff(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "supervisor.lock")
	first, err := acquireSupervisorLock(lockPath, false)
	if err != nil {
		t.Fatalf("initial lock failed: %v", err)
	}

	// Non-waiting acquire must fail immediately while held.
	if _, err := acquireSupervisorLock(lockPath, false); err == nil {
		t.Fatal("expected immediate failure when waitLock=false")
	}

	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = first.Close()
	}()

	second, err := acquireSupervisorLock(lockPath, true)
	if err != nil {
		t.Fatalf("expected waiting acquire to succeed once released: %v", err)
	}
	_ = second.Close()
}

func TestPromoteManagedScriptsSafeFingerprintPolicy(t *testing.T) {
	dir := t.TempDir()
	installDir := filepath.Join(dir, "install")
	stateDir := filepath.Join(dir, "state")
	versionDir := filepath.Join(stateDir, "versions", "sha-v2")
	scriptsDir := filepath.Join(versionDir, "scripts")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scriptsDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Install dir currently has:
	// - start.sh matching old baseline (unmodified -> should overwrite)
	// - status.sh customized by user (should NOT overwrite -> write status.sh.new)
	// - run.sh already equal to new version (unchanged)
	// - stop.sh missing (should install cleanly)
	oldStart := []byte("#!/bin/sh\necho start v1\n")
	newStart := []byte("#!/bin/sh\necho start v2\n")
	customStatus := []byte("#!/bin/sh\n# user custom proxy\nexport HTTP_PROXY=http://127.0.0.1:7890\n")
	newStatus := []byte("#!/bin/sh\necho status v2\n")
	newRun := []byte("#!/bin/sh\necho run v2\n")
	newStop := []byte("#!/bin/sh\necho stop v2\n")

	if err := os.WriteFile(filepath.Join(installDir, "start.sh"), oldStart, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "status.sh"), customStatus, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "run.sh"), newRun, 0755); err != nil {
		t.Fatal(err)
	}

	oldStartHash, err := fsutil.FileSHA256(filepath.Join(installDir, "start.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeUpgradeJSON(filepath.Join(stateDir, "managed-scripts.json"), map[string]string{
		"start.sh":  oldStartHash,
		"status.sh": "different-old-baseline-hash",
	}); err != nil {
		t.Fatal(err)
	}

	for name, content := range map[string][]byte{
		"start.sh":  newStart,
		"status.sh": newStatus,
		"run.sh":    newRun,
		"stop.sh":   newStop,
	} {
		if err := os.WriteFile(filepath.Join(scriptsDir, name), content, 0755); err != nil {
			t.Fatal(err)
		}
	}

	promoteManagedScripts(stateDir, versionDir, installDir)

	// 1. start.sh was unmodified -> updated in place.
	gotStart, _ := os.ReadFile(filepath.Join(installDir, "start.sh"))
	if string(gotStart) != string(newStart) {
		t.Fatalf("expected unmodified start.sh overwritten with v2, got %q", string(gotStart))
	}
	// 2. status.sh was customized -> original untouched + status.sh.new written.
	gotStatus, _ := os.ReadFile(filepath.Join(installDir, "status.sh"))
	if string(gotStatus) != string(customStatus) {
		t.Fatalf("customized status.sh was overwritten unexpectedly: %q", string(gotStatus))
	}
	gotSidecar, err := os.ReadFile(filepath.Join(installDir, "status.sh.new"))
	if err != nil || string(gotSidecar) != string(newStatus) {
		t.Fatalf("expected status.sh.new sidecar with v2 script, got %q (%v)", string(gotSidecar), err)
	}
	// 3. stop.sh was missing -> installed cleanly.
	gotStop, err := os.ReadFile(filepath.Join(installDir, "stop.sh"))
	if err != nil || string(gotStop) != string(newStop) {
		t.Fatalf("expected missing stop.sh created, got %q (%v)", string(gotStop), err)
	}

	logBytes, err := os.ReadFile(filepath.Join(stateDir, "upgrade.log"))
	if err != nil || !strings.Contains(string(logBytes), "stage=promote_scripts") || !strings.Contains(string(logBytes), "status.sh.new") {
		t.Fatalf("expected promote_scripts log with status.sh.new, got %q (%v)", string(logBytes), err)
	}
}

func TestReconcileWorkerUpgradeState(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	exeName := "agent-cli"
	if runtime.GOOS == "windows" {
		exeName = "agent-cli.exe"
	}
	installExe := filepath.Join(root, exeName)
	v1Dir := filepath.Join(stateDir, "versions", "sha-v1")
	v2Dir := filepath.Join(stateDir, "versions", "sha-v2")
	v3Dir := filepath.Join(stateDir, "versions", "sha-v3")
	for _, d := range []string{v1Dir, v2Dir, v3Dir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	v1Exe := filepath.Join(v1Dir, exeName)
	v2Exe := filepath.Join(v2Dir, exeName)
	v3Exe := filepath.Join(v3Dir, exeName)
	if err := os.WriteFile(installExe, []byte("old-install-v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v1Exe, []byte("old-v1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2Exe, []byte("old-v2"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v3Exe, []byte("new-v3"), 0755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_ = os.Chtimes(v1Dir, now.Add(-3*time.Hour), now.Add(-3*time.Hour))
	_ = os.Chtimes(v2Dir, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(v3Dir, now.Add(-1*time.Hour), now.Add(-1*time.Hour))

	statePath := filepath.Join(stateDir, "upgrade-state.json")
	if err := writeUpgradeJSON(statePath, upgradeState{Active: v3Exe, Previous: v2Exe, Trial: true}); err != nil {
		t.Fatal(err)
	}
	if reconcileWorkerUpgradeState(stateDir, v3Exe) {
		t.Fatal("expected reconcileWorkerUpgradeState to skip while trial=true")
	}

	if err := writeUpgradeJSON(statePath, upgradeState{Active: v3Exe, Previous: v2Exe, Trial: false}); err != nil {
		t.Fatal(err)
	}
	if err := writeUpgradeJSON(filepath.Join(stateDir, "upgrade-report.json"), model.ClientUpgradeReport{ID: "u-3", Status: "verifying"}); err != nil {
		t.Fatal(err)
	}
	if reconcileWorkerUpgradeState(stateDir, v3Exe) {
		t.Fatal("expected reconcileWorkerUpgradeState to skip while report status=verifying")
	}

	if err := writeUpgradeJSON(filepath.Join(stateDir, "upgrade-report.json"), model.ClientUpgradeReport{ID: "u-3", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if !reconcileWorkerUpgradeState(stateDir, v3Exe) {
		t.Fatal("expected reconcileWorkerUpgradeState to succeed after verification")
	}

	gotInstall, err := os.ReadFile(installExe)
	if err != nil || string(gotInstall) != "new-v3" {
		t.Fatalf("expected installExe promoted to new-v3, got %q (%v)", string(gotInstall), err)
	}
	var updatedState upgradeState
	if err := readUpgradeJSON(statePath, &updatedState); err != nil {
		t.Fatal(err)
	}
	if updatedState.Active != installExe {
		t.Fatalf("expected upgrade-state Active=%q, got %q", installExe, updatedState.Active)
	}
	if _, err := os.Stat(v1Dir); !os.IsNotExist(err) {
		t.Fatalf("expected obsolete sha-v1 dir pruned, got err=%v", err)
	}
	if _, err := os.Stat(v2Dir); err != nil {
		t.Fatalf("expected latest previous sha-v2 dir retained, got err=%v", err)
	}
	if _, err := os.Stat(v3Dir); err != nil {
		t.Fatalf("expected running worker sha-v3 dir pinned and retained, got err=%v", err)
	}
}
