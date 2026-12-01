//go:build linux

package agentcli

import (
	"fmt"
	"os"
	"syscall"
)

func swapInstallBinary(candidateExe, installExe string) (string, error) {
	backupPath := ""
	prevPath := installExe + ".prev"
	if copyFileAtomic(installExe, prevPath, 0755) == nil {
		backupPath = prevPath
	}
	if err := copyFileAtomic(candidateExe, installExe, 0755); err != nil {
		return "", err
	}
	return backupPath, nil
}

func handoffPromotedSupervisor(stateDir, installExe string, args []string, releaseLock func()) error {
	if len(args) == 0 {
		args = []string{installExe}
	}
	if releaseLock != nil {
		releaseLock()
	}
	appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=supervisor_reexec exe=%q", installExe))
	return syscall.Exec(installExe, args, os.Environ())
}
