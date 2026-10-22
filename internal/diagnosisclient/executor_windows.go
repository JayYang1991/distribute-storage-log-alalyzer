package diagnosisclient

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func hideExecutor(cmd *exec.Cmd) {
	// 0x08000000: CREATE_NO_WINDOW
	// 0x00004000: BELOW_NORMAL_PRIORITY_CLASS (prevents child process from starving DWM/mouse/GUI thread)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00004000}
	cmd.WaitDelay = 3 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		killer := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		killer.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00004000}
		if killer.Run() != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
