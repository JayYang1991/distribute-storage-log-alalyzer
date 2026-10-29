//go:build !linux && !windows

package agentcli

import "os/exec"

func startUpgradeWorker(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }

func configureUpgradeProbe(cmd *exec.Cmd) {}
