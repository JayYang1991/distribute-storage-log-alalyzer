//go:build windows

package agentcli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

func swapInstallBinary(candidateExe, installExe string) (string, error) {
	dir := filepath.Dir(installExe)
	tmp, err := os.CreateTemp(dir, ".agent-cli-promote-")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)

	if err := copyFileAtomic(candidateExe, tmpName, 0755); err != nil {
		return "", err
	}

	oldPath := installExe + ".old"
	_ = os.Remove(oldPath)

	renamedOld := false
	for i := 0; i < 10; i++ {
		if err = os.Rename(installExe, oldPath); err == nil {
			renamedOld = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !renamedOld {
		return "", fmt.Errorf("rename running binary %q aside: %w", installExe, err)
	}

	if err := os.Rename(tmpName, installExe); err != nil {
		_ = os.Rename(oldPath, installExe)
		return "", fmt.Errorf("activate promoted binary %q: %w", installExe, err)
	}
	return oldPath, nil
}

func handoffPromotedSupervisor(stateDir, installExe string, args []string, releaseLock func()) error {
	// Under Windows SCM, keep the service host alive so SCM never considers the service stopped;
	// the promoted installExe will be used as state.Active directly for workers and next restart.
	if isSvc, err := svc.IsWindowsService(); err == nil && isSvc {
		appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=supervisor_handoff_skipped_scm exe=%q", installExe))
		return nil
	}

	var childArgs []string
	if len(args) > 1 {
		childArgs = append([]string(nil), args[1:]...)
	}
	cmd := exec.Command(installExe, childArgs...)
	cmd.Dir = filepath.Dir(installExe)
	cmd.Env = append(os.Environ(), "DISTLOG_AGENT_WAIT_LOCK=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
	}
	if err := cmd.Start(); err != nil {
		appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=supervisor_handoff_failed exe=%q err=%v", installExe, err))
		return err
	}
	appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=supervisor_handoff_spawned pid=%d exe=%q", cmd.Process.Pid, installExe))
	if releaseLock != nil {
		releaseLock()
	}
	return errSupervisorHandoffDone
}
