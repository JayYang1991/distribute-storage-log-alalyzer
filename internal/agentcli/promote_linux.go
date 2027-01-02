//go:build linux

package agentcli

import (
	"fmt"
	"os"
	"syscall"
)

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
