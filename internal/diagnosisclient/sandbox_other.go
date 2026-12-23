//go:build !linux

package diagnosisclient

import (
	"fmt"
	"strings"
)

func hasSandboxBinary() bool {
	return false
}

func wrapCommandWithSandbox(mode string, _ *TaskWorkspace, _ string, exePath string, exeArgs []string) (string, []string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" || m == "none" {
		return exePath, exeArgs, nil
	}
	return "", nil, fmt.Errorf("sandbox_mode %q is only supported on Linux hosts with bubblewrap (bwrap)", m)
}
