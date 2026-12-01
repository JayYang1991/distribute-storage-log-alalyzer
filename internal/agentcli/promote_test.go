package agentcli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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
