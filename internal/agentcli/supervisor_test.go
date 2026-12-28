package agentcli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHelperSidecarProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SIDECAR_HELPER") != "1" {
		return
	}
	mode := os.Getenv("SIDECAR_MODE")
	if val := os.Getenv("SIDECAR_SECRET_TEST"); val != "" {
		fmt.Printf("secret=%s\n", val)
	}
	fmt.Printf("manager=%s mode=%s\n", os.Getenv("SIDECAR_MANAGER"), mode)
	switch mode {
	case "crash":
		os.Exit(2)
	case "exit0":
		os.Exit(0)
	case "run":
		time.Sleep(30 * time.Second)
	default:
		os.Exit(0)
	}
}

func waitForSidecarState(t *testing.T, sup *ProcessSupervisor, name string, pred func(ManagedProcessStatus) bool, timeout time.Duration) ManagedProcessStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, st := range sup.Statuses() {
			if st.Name == name && pred(st) {
				return st
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for sidecar %q condition; got %+v", name, sup.Statuses())
	return ManagedProcessStatus{}
}

func TestValidateManagedProcesses(t *testing.T) {
	disabled := false
	valid := []ManagedProcessConfig{
		{Name: "im-adapter", Command: "${SELF_EXE}", Args: []string{"chat-bridge"}, RestartPolicy: "always"},
		{Name: "exporter_1", Enabled: &disabled, Command: "/usr/bin/true", RestartPolicy: "never"},
	}
	if err := ValidateManagedProcesses(valid); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}

	invalids := [][]ManagedProcessConfig{
		{{Name: "../evil", Command: "/bin/true"}},
		{{Name: "dup", Command: "/bin/true"}, {Name: "dup", Command: "/bin/true"}},
		{{Name: "nocmd", Command: "   "}},
		{{Name: "badpol", Command: "/bin/true", RestartPolicy: "sometimes"}},
	}
	for i, tc := range invalids {
		if err := ValidateManagedProcesses(tc); err == nil {
			t.Errorf("case %d: expected validation error for %+v", i, tc)
		}
	}
}

func TestProcessSupervisorStartLogEnvFromAndStop(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("SIDECAR_SECRET_TEST", "top-secret-from-host")

	sup, err := NewProcessSupervisor([]ManagedProcessConfig{
		{
			Name:          "helper-run",
			Command:       os.Args[0],
			Args:          []string{"-test.run=TestHelperSidecarProcess"},
			RestartPolicy: "on_failure",
			StopGraceSec:  2,
			Env: map[string]string{
				"GO_WANT_SIDECAR_HELPER": "1",
				"SIDECAR_MODE":           "run",
				"SIDECAR_MANAGER":        "${MANAGER_URL}",
			},
			EnvFrom: []string{"SIDECAR_SECRET_TEST"},
		},
	}, SupervisorVars{
		SelfExe:    os.Args[0],
		ManagerURL: "https://dla.test.local",
		ConfigDir:  tmp,
		StateDir:   filepath.Join(tmp, "state"),
	}, nil)
	if err != nil {
		t.Fatalf("NewProcessSupervisor failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup.Start(ctx)

	st := waitForSidecarState(t, sup, "helper-run", func(s ManagedProcessStatus) bool {
		return s.State == "running" && s.PID > 0
	}, 5*time.Second)

	time.Sleep(100 * time.Millisecond)
	logBytes, err := os.ReadFile(st.LogFile)
	if err != nil {
		t.Fatalf("expected sidecar log file %s: %v", st.LogFile, err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "manager=https://dla.test.local") || !strings.Contains(logText, "secret=top-secret-from-host") {
		t.Fatalf("unexpected sidecar log output: %q", logText)
	}

	sup.Stop()
	stopped := waitForSidecarState(t, sup, "helper-run", func(s ManagedProcessStatus) bool {
		return s.State == "stopped" && s.PID == 0
	}, 5*time.Second)
	if stopped.PID != 0 {
		t.Fatalf("expected PID=0 after stop, got %+v", stopped)
	}
}

func TestProcessSupervisorBackoffAndMaxRestarts(t *testing.T) {
	tmp := t.TempDir()
	sup, err := NewProcessSupervisor([]ManagedProcessConfig{
		{
			Name:          "crasher",
			Command:       os.Args[0],
			Args:          []string{"-test.run=TestHelperSidecarProcess"},
			RestartPolicy: "on_failure",
			MaxRestarts:   2,
			Env: map[string]string{
				"GO_WANT_SIDECAR_HELPER": "1",
				"SIDECAR_MODE":           "crash",
			},
		},
		{
			Name:          "oneshot",
			Command:       os.Args[0],
			Args:          []string{"-test.run=TestHelperSidecarProcess"},
			RestartPolicy: "never",
			Env: map[string]string{
				"GO_WANT_SIDECAR_HELPER": "1",
				"SIDECAR_MODE":           "exit0",
			},
		},
	}, SupervisorVars{ConfigDir: tmp, StateDir: filepath.Join(tmp, "state")}, nil)
	if err != nil {
		t.Fatalf("NewProcessSupervisor failed: %v", err)
	}
	sup.backoffMin = 20 * time.Millisecond
	sup.backoffMax = 50 * time.Millisecond
	sup.procs["crasher"].backoffMin = 20 * time.Millisecond
	sup.procs["crasher"].backoffMax = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup.Start(ctx)
	defer sup.Stop()

	failed := waitForSidecarState(t, sup, "crasher", func(s ManagedProcessStatus) bool {
		return s.State == "failed"
	}, 5*time.Second)
	if failed.Restarts != 2 || !strings.Contains(failed.LastError, "max_restarts") {
		t.Fatalf("expected 2 restarts and max_restarts error, got %+v", failed)
	}

	exited := waitForSidecarState(t, sup, "oneshot", func(s ManagedProcessStatus) bool {
		return s.State == "exited"
	}, 5*time.Second)
	if exited.Restarts != 0 {
		t.Fatalf("expected 0 restarts for never policy, got %+v", exited)
	}
}

func TestProcessSupervisorReloadIncrementalDiff(t *testing.T) {
	tmp := t.TempDir()
	baseItem := ManagedProcessConfig{
		Name:          "keep-me",
		Command:       os.Args[0],
		Args:          []string{"-test.run=TestHelperSidecarProcess"},
		RestartPolicy: "on_failure",
		StopGraceSec:  2,
		Env:           map[string]string{"GO_WANT_SIDECAR_HELPER": "1", "SIDECAR_MODE": "run"},
	}
	removeItem := ManagedProcessConfig{
		Name:          "drop-me",
		Command:       os.Args[0],
		Args:          []string{"-test.run=TestHelperSidecarProcess"},
		RestartPolicy: "on_failure",
		StopGraceSec:  2,
		Env:           map[string]string{"GO_WANT_SIDECAR_HELPER": "1", "SIDECAR_MODE": "run"},
	}
	sup, err := NewProcessSupervisor([]ManagedProcessConfig{baseItem, removeItem}, SupervisorVars{ConfigDir: tmp, StateDir: filepath.Join(tmp, "state")}, nil)
	if err != nil {
		t.Fatalf("NewProcessSupervisor failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup.Start(ctx)
	defer sup.Stop()

	keepBefore := waitForSidecarState(t, sup, "keep-me", func(s ManagedProcessStatus) bool { return s.State == "running" }, 5*time.Second)
	_ = waitForSidecarState(t, sup, "drop-me", func(s ManagedProcessStatus) bool { return s.State == "running" }, 5*time.Second)

	addItem := ManagedProcessConfig{
		Name:          "new-proc",
		Command:       os.Args[0],
		Args:          []string{"-test.run=TestHelperSidecarProcess"},
		RestartPolicy: "on_failure",
		StopGraceSec:  2,
		Env:           map[string]string{"GO_WANT_SIDECAR_HELPER": "1", "SIDECAR_MODE": "run"},
	}
	if err := sup.Reload([]ManagedProcessConfig{baseItem, addItem}); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	keepAfter := waitForSidecarState(t, sup, "keep-me", func(s ManagedProcessStatus) bool { return s.State == "running" }, 5*time.Second)
	if keepAfter.PID != keepBefore.PID {
		t.Fatalf("expected unchanged keep-me PID %d to stay running, got %d", keepBefore.PID, keepAfter.PID)
	}
	_ = waitForSidecarState(t, sup, "new-proc", func(s ManagedProcessStatus) bool { return s.State == "running" }, 5*time.Second)
	for _, st := range sup.Statuses() {
		if st.Name == "drop-me" {
			t.Fatalf("expected drop-me to be removed after Reload, got %+v", st)
		}
	}
}

func TestIsUpgradeTrialGuard(t *testing.T) {
	t.Setenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID", "")
	if isUpgradeTrial(false) {
		t.Fatal("expected standalone daemon not to be treated as upgrade trial")
	}
	if isUpgradeTrial(true) {
		t.Fatal("expected normal supervised daemon worker (empty DISTLOG_AGENT_UPGRADE_TRIAL_ID) not to be treated as upgrade trial")
	}

	t.Setenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID", "   ")
	if isUpgradeTrial(true) {
		t.Fatal("expected whitespace DISTLOG_AGENT_UPGRADE_TRIAL_ID not to be treated as upgrade trial")
	}

	t.Setenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID", "upgrade-12345")
	if !isUpgradeTrial(true) {
		t.Fatal("expected supervised worker with DISTLOG_AGENT_UPGRADE_TRIAL_ID to be treated as upgrade trial")
	}
	if isUpgradeTrial(false) {
		t.Fatal("expected unsupervised process not to be treated as upgrade trial")
	}
}
