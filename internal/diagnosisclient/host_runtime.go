package diagnosisclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// HostProcessRuntime manages the lifecycle of native CLI processes executed directly on the host.
type HostProcessRuntime interface {
	Prepare(ctx context.Context, ws *TaskWorkspace, cmdName string, args []string, env map[string]string) (*exec.Cmd, error)
	Start(cmd *exec.Cmd) error
	Wait(cmd *exec.Cmd) error
	Stop(cmd *exec.Cmd) error
}

type defaultHostProcessRuntime struct{}

// NewDefaultHostProcessRuntime returns a new HostProcessRuntime instance.
func NewDefaultHostProcessRuntime() HostProcessRuntime {
	return &defaultHostProcessRuntime{}
}

func (r *defaultHostProcessRuntime) Prepare(ctx context.Context, ws *TaskWorkspace, cmdName string, args []string, env map[string]string) (*exec.Cmd, error) {
	if ws == nil {
		return nil, errors.New("workspace is required")
	}
	path, err := resolveExecutable(cmdName)
	if err != nil {
		return nil, fmt.Errorf("executable %q not found on host: %w", cmdName, err)
	}

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = ws.WorkspaceDir

	// Build safe host environment without propagating platform secrets
	baseEnv := os.Environ()
	cleanEnv := make([]string, 0, len(baseEnv)+10)
	for _, kv := range baseEnv {
		upper := strings.ToUpper(kv)
		// Strip platform tokens to prevent accidental leak
		if strings.HasPrefix(upper, "DIAGNOSIS_TOKEN=") ||
			strings.HasPrefix(upper, "RUNTIME_TOKEN=") ||
			strings.HasPrefix(upper, "CLUSTER_TOKEN=") ||
			strings.HasPrefix(upper, "MANAGER_TOKEN=") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}

	// Bound temporary files to this task execution instance
	cleanEnv = append(cleanEnv,
		"TMPDIR="+ws.TmpDir,
		"TEMP="+ws.TmpDir,
		"TMP="+ws.TmpDir,
		"TASK_WORKSPACE="+ws.WorkspaceDir,
		"TASK_INPUTS="+ws.InputsDir,
		"TASK_OUTPUTS="+ws.OutputsDir,
		"TASK_INSTANCE_ID="+ws.InstanceID,
	)

	if executable, e := os.Executable(); e == nil && (filepath.Base(executable) == "agent-cli" || filepath.Base(executable) == "agent-cli.exe") {
		cleanEnv = append(cleanEnv, "TASK_LOG_ANALYZER="+executable)
	}
	for k, v := range env {
		cleanEnv = append(cleanEnv, fmt.Sprintf("%s=%s", k, v))
	}
	cmd.Env = cleanEnv

	// Attach OS-specific process group and tree termination capabilities
	hideExecutor(cmd)

	return cmd, nil
}

func (r *defaultHostProcessRuntime) Start(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmd is nil")
	}
	return startExecutor(cmd)
}

func (r *defaultHostProcessRuntime) Wait(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmd is nil")
	}
	return waitExecutor(cmd)
}

func (r *defaultHostProcessRuntime) Stop(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if cmd.Cancel != nil {
		return cmd.Cancel()
	}
	return cmd.Process.Kill()
}
