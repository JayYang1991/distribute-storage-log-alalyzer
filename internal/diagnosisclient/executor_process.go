package diagnosisclient

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
)

const executorSupervisorArg = "--internal-diagnosis-executor-supervisor"

// Re-exec keeps supervision available in packaged binaries and tests.
func init() {
	if len(os.Args) >= 5 && os.Args[1] == executorSupervisorArg {
		os.Exit(superviseExecutor(os.Args[2], os.Args[3], os.Args[4:]))
	}
}

var executorReleases sync.Map // *exec.Cmd -> func() error

func startExecutor(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmd is nil")
	}
	if cmd.Process != nil {
		return errors.New("executor already started")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	release, err := prepareExecutorSupervisor(cmd, exe)
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = release()
		return err
	}
	executorReleases.Store(cmd, release)
	return nil
}

func waitExecutor(cmd *exec.Cmd) error {
	err := cmd.Wait()
	if release, ok := executorReleases.LoadAndDelete(cmd); ok {
		if cleanupErr := release.(func() error)(); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("executor cleanup: %w", cleanupErr))
		}
	}
	return err
}

func runExecutor(cmd *exec.Cmd) error {
	if err := startExecutor(cmd); err != nil {
		return err
	}
	return waitExecutor(cmd)
}

func executorExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "executor supervisor:", err)
	return 1
}
