package diagnosisclient

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func detachLifecycleChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func lifecycleAlive(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// An orphan zombie has exited and only awaits the host init's reaping.
	tail := string(data)[strings.LastIndex(string(data), ")")+1:]
	fields := strings.Fields(tail)
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}
