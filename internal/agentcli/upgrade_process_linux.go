package agentcli

import (
	"os/exec"
	"syscall"
)

func startUpgradeWorker(cmd *exec.Cmd) (func(), error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	return func() {}, cmd.Start()
}

func configureUpgradeProbe(cmd *exec.Cmd) {}
