//go:build linux || windows

package diagnosisclient

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// These helpers run only in isolated subprocesses; they never invoke real agents.
func TestExecutorLifecycleHelper(t *testing.T) {
	role := os.Getenv("LIFECYCLE_ROLE")
	if role == "" {
		return
	}
	dir := os.Getenv("LIFECYCLE_DIR")
	exe, _ := os.Executable()
	if err := os.WriteFile(filepath.Join(dir, role+".pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if role == "leaf" {
		time.Sleep(time.Minute)
		return
	}
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestExecutorLifecycleHelper$")
	childRole := "leaf"
	if role == "client" {
		childRole = "root"
	}
	cmd.Env = replaceEnvironment(os.Environ(), "LIFECYCLE_ROLE", childRole)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if role == "root" && os.Getenv("LIFECYCLE_DETACH") == "1" {
		detachLifecycleChild(cmd)
	}
	if role == "client" {
		hideExecutor(cmd)
		if err := startExecutor(cmd); err != nil {
			t.Fatal(err)
		}
		defer waitExecutor(cmd)
	} else {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(filepath.Join(dir, role+".exit")); err == nil {
			os.Exit(0)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("helper exit trigger timed out")
}

func lifecyclePID(t *testing.T, dir, role string) int {
	t.Helper()
	var pid int
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if data, err := os.ReadFile(filepath.Join(dir, role+".pid")); err == nil {
			if pid, err = strconv.Atoi(string(data)); err == nil {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid <= 0 {
		t.Fatalf("%s did not start", role)
	}
	t.Cleanup(func() {
		if lifecycleAlive(pid) {
			p, _ := os.FindProcess(pid)
			if p != nil {
				_ = p.Kill()
				_ = p.Release()
			}
		}
	})
	return pid
}

func lifecycleGone(t *testing.T, pids ...int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		alive := false
		for _, pid := range pids {
			alive = alive || lifecycleAlive(pid)
		}
		if !alive {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, pid := range pids {
		if lifecycleAlive(pid) {
			t.Errorf("process %d survived cleanup", pid)
		}
	}
}

func TestExecutorLifecycle(t *testing.T) {
	for _, scenario := range []string{"cancel", "deadline", "success", "client-kill", "client-exit", "detached-success", "detached-kill"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			exe, _ := os.Executable()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 2*time.Second)
				defer stop()
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExecutorLifecycleHelper$")
			role := "root"
			parent := scenario == "client-kill" || scenario == "client-exit" || scenario == "detached-kill"
			if parent {
				role = "client"
			}
			cmd.Env = append(os.Environ(), "LIFECYCLE_ROLE="+role, "LIFECYCLE_DIR="+dir)
			if scenario == "detached-success" || scenario == "detached-kill" {
				cmd.Env = append(cmd.Env, "LIFECYCLE_DETACH=1")
			}
			// Exercise captured output: descendants deliberately inherit the handles.
			var output limitedBuffer
			output.limit = 4096
			cmd.Stdout, cmd.Stderr = &output, &output
			var err error
			if parent {
				err = cmd.Start()
			} else {
				hideExecutor(cmd)
				err = startExecutor(cmd)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill() }()
			root := lifecyclePID(t, dir, "root")
			leaf := lifecyclePID(t, dir, "leaf")
			switch scenario {
			case "cancel":
				cancel()
			case "success", "detached-success":
				err = os.WriteFile(filepath.Join(dir, "root.exit"), nil, 0600)
			case "client-kill", "detached-kill":
				err = cmd.Process.Kill()
			case "client-exit":
				err = os.WriteFile(filepath.Join(dir, "client.exit"), nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if parent {
					done <- cmd.Wait()
				} else {
					done <- waitExecutor(cmd)
				}
			}()
			select {
			case err = <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("executor wait hung")
			}
			if (scenario == "success" || scenario == "detached-success" || scenario == "client-exit") && err != nil {
				t.Fatalf("exit: %v; %s", err, output.String())
			}
			if (scenario == "cancel" || scenario == "deadline") && err == nil {
				t.Fatal("cancelled execution succeeded")
			}
			lifecycleGone(t, root, leaf)
		})
	}
}

func TestExecutorStartFailureReleasesResources(t *testing.T) {
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExecutorLifecycleHelper$")
		hideExecutor(cmd)
		if err := startExecutor(cmd); err == nil {
			t.Fatal("cancelled start succeeded")
		}
		if _, exists := executorReleases.Load(cmd); exists {
			t.Fatal("failed start retained resources")
		}
	}
}

func TestExecutorCancelDuringStartup(t *testing.T) {
	for i := 0; i < 10; i++ {
		dir := t.TempDir()
		exe, _ := os.Executable()
		ctx, cancel := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestExecutorLifecycleHelper$")
		cmd.Env = append(os.Environ(), "LIFECYCLE_ROLE=root", "LIFECYCLE_DIR="+dir)
		hideExecutor(cmd)
		if err := startExecutor(cmd); err != nil {
			cancel()
			t.Fatal(err)
		}
		cancel()
		if err := waitExecutor(cmd); err == nil {
			t.Fatal("startup cancellation succeeded")
		}
		if _, exists := executorReleases.Load(cmd); exists {
			t.Fatal("cancelled executor retained resources")
		}
		for _, role := range []string{"root", "leaf"} {
			if data, err := os.ReadFile(filepath.Join(dir, role+".pid")); err == nil {
				pid, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				lifecycleGone(t, pid)
			}
		}
	}
}

func TestExecutorExitStatus(t *testing.T) {
	if os.Getenv("LIFECYCLE_EXIT_CODE") == "1" {
		os.Exit(7)
	}
	exe, _ := os.Executable()
	cmd := exec.CommandContext(context.Background(), exe, "-test.run=^TestExecutorExitStatus$")
	cmd.Env = append(os.Environ(), "LIFECYCLE_EXIT_CODE=1")
	hideExecutor(cmd)
	err := runExecutor(cmd)
	if err == nil || cmd.ProcessState.ExitCode() != 7 {
		t.Fatal(fmt.Sprintf("exit status lost: %v", err))
	}
}
