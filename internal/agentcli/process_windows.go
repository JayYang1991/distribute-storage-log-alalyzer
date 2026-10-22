package agentcli

import (
	"os/exec"
	"syscall"
)

func init() {
	// Set Windows console output and input code page to UTF-8 (65001) to prevent Mojibake
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	setConsoleOutputCP := kernel32.NewProc("SetConsoleOutputCP")
	setConsoleCP := kernel32.NewProc("SetConsoleCP")
	if setConsoleOutputCP.Find() == nil {
		_, _, _ = setConsoleOutputCP.Call(65001)
	}
	if setConsoleCP.Find() == nil {
		_, _, _ = setConsoleCP.Call(65001)
	}
}

func detachDaemon(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00000200}
}
