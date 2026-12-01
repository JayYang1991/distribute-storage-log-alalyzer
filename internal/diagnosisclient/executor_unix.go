//go:build !windows

package diagnosisclient

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

func applyWindowsBatchCmdLine(_ *exec.Cmd) {}

func hideExecutor(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 3 * time.Second
}

func prepareExecutorSupervisor(cmd *exec.Cmd, exe string) (func() error, error) {
	if len(cmd.ExtraFiles) != 0 {
		return nil, errors.New("executor extra files are unsupported")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	var once sync.Once
	closeControl := func() error { once.Do(func() { _ = writer.Close() }); return nil }
	cmd.Args = append([]string{exe, executorSupervisorArg, "pipe", cmd.Path}, cmd.Args...)
	cmd.Path = exe
	cmd.ExtraFiles = []*os.File{reader}
	cmd.Cancel = closeControl
	return func() error { _ = reader.Close(); return closeControl() }, nil
}

func superviseExecutor(control, path string, args []string) int {
	if control != "pipe" {
		return 1
	}
	reader := os.NewFile(3, "executor-parent")
	if reader == nil {
		return 1
	}
	defer reader.Close()
	if err := prepareSupervisor(); err != nil {
		return executorExitCode(err)
	}
	cmd := &exec.Cmd{Path: path, Args: args, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true}}
	if err := cmd.Start(); err != nil {
		return executorExitCode(err)
	}
	// Only the client owns the write end: EOF detects SIGKILL and panic too.
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, reader); close(done) }()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var err error
	select {
	case err = <-waited:
		// Successful executors can also leave background descendants.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	case <-done:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		err = <-waited
	}
	if cleanupErr := reapExecutorDescendants(); cleanupErr != nil {
		return executorExitCode(cleanupErr)
	}
	return executorExitCode(err)
}
