//go:build linux

package diagnosisclient

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var lookPathBwrap = func() (string, error) {
	return exec.LookPath("bwrap")
}

func hasSandboxBinary() bool {
	_, err := lookPathBwrap()
	return err == nil
}

// buildBwrapSandboxArgs builds bubblewrap arguments that isolate a command executor
// with read-only host root, read-only task inputs, writable outputs/tmp/workdir,
// and optional network namespace unsharing for workspace_strict.
func buildBwrapSandboxArgs(mode string, ws *TaskWorkspace, workDir, exePath string, exeArgs []string) ([]string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" || m == "none" {
		return nil, nil
	}
	if m != "workspace_ro_inputs" && m != "workspace_strict" {
		return nil, fmt.Errorf("unknown sandbox_mode %q", mode)
	}
	bwrapArgs := []string{
		"--die-with-parent",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
	}
	if m == "workspace_strict" {
		bwrapArgs = append(bwrapArgs, "--unshare-net")
	}

	seenBind := map[string]bool{}
	addBind := func(flag, dir string) {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			return
		}
		abs, err := filepath.Abs(clean)
		if err != nil {
			return
		}
		if info, statErr := os.Stat(abs); statErr != nil || !info.IsDir() {
			return
		}
		key := flag + ":" + abs
		if seenBind[key] {
			return
		}
		seenBind[key] = true
		bwrapArgs = append(bwrapArgs, flag, abs, abs)
	}

	if ws != nil {
		addBind("--bind", ws.OutputsDir)
		addBind("--bind", ws.TmpDir)
	}
	addBind("--bind", workDir)
	if ws != nil && ws.InputsDir != "" {
		// Re-bind inputs read-only last so even if InputsDir lives beneath workDir it stays immutable.
		addBind("--ro-bind", ws.InputsDir)
	}
	if workDir != "" {
		if abs, err := filepath.Abs(workDir); err == nil {
			bwrapArgs = append(bwrapArgs, "--chdir", abs)
		}
	}
	bwrapArgs = append(bwrapArgs, "--", exePath)
	bwrapArgs = append(bwrapArgs, exeArgs...)
	return bwrapArgs, nil
}

func wrapCommandWithSandbox(mode string, ws *TaskWorkspace, workDir, exePath string, exeArgs []string) (string, []string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" || m == "none" {
		return exePath, exeArgs, nil
	}
	bwrapPath, err := lookPathBwrap()
	if err != nil {
		return "", nil, fmt.Errorf("sandbox_mode %q requires bubblewrap (bwrap), which is unavailable: %w", m, err)
	}
	sbArgs, err := buildBwrapSandboxArgs(m, ws, workDir, exePath, exeArgs)
	if err != nil {
		return "", nil, err
	}
	return bwrapPath, sbArgs, nil
}
