//go:build !windows

package worker

import (
	"os/exec"
	"syscall"
)

func getDiskCapacity(path string) (totalBytes, usedBytes, freeBytes int64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, 0, err
	}
	totalBytes = int64(stat.Blocks * uint64(stat.Bsize))
	freeBytes = int64(stat.Bavail * uint64(stat.Bsize))
	usedBytes = totalBytes - freeBytes
	if usedBytes < 0 {
		usedBytes = 0
	}
	return totalBytes, usedBytes, freeBytes, nil
}

func prepareSubprocess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
}

func setDetachedProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
