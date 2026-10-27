package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func captureOutput(f func()) string {
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	f()

	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

func TestPrintHelp(t *testing.T) {
	out := captureOutput(func() {
		printHelp()
	})

	if !strings.Contains(out, "分布式系统日志分析系统") {
		t.Errorf("printHelp missing title: %s", out)
	}
	if !strings.Contains(out, "manager") || !strings.Contains(out, "worker") || !strings.Contains(out, "version") {
		t.Errorf("printHelp missing subcommands: %s", out)
	}
}

func TestVersion(t *testing.T) {
	if !strings.HasPrefix(Version, "1.1.4") {
		t.Errorf("expected Version to start with 1.1.4, got %s", Version)
	}
}

func TestMain_HelpAndVersion(t *testing.T) {
	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()

	// Test help argument
	os.Args = []string{"analyzer", "help"}
	outHelp := captureOutput(func() {
		main()
	})
	if !strings.Contains(outHelp, "分布式系统日志分析系统") {
		t.Errorf("expected help output, got: %s", outHelp)
	}

	// Test version argument
	os.Args = []string{"analyzer", "version"}
	outVer := captureOutput(func() {
		main()
	})
	if !strings.Contains(outVer, Version) {
		t.Errorf("expected version %s in output, got: %s", Version, outVer)
	}
}

func TestRunManagerWithContext(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Success execution with timeout cancellation
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	_ = captureOutput(func() {
		err := runManagerWithContext(ctx, []string{
			"--port=28080",
			"--data-dir=" + tmpDir,
			"--ha-mode=standalone",
			"--advertise-ip=127.0.0.1",
		})
		if err != nil {
			t.Errorf("runManagerWithContext failed: %v", err)
		}
	})

	// 2. Success execution with disk mounted on already-mounted directory (root /)
	ctxDisk, cancelDisk := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancelDisk()
	_ = captureOutput(func() {
		err := runManagerWithContext(ctxDisk, []string{
			"--port=28082",
			"--data-dir=" + tmpDir + "/disk_data",
			"--disk-dev=/dev/dummy",
			"--mount-point=/",
			"--ha-mode=standalone",
			"--advertise-ip=127.0.0.1",
		})
		if err != nil {
			t.Errorf("runManagerWithContext with mounted disk failed: %v", err)
		}
	})

	// 3. Invalid flag error
	err := runManagerWithContext(context.Background(), []string{"--invalid-flag-xyz"})
	if err == nil {
		t.Error("expected error for invalid flag")
	}
}

func TestRunWorkerWithContext(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Success execution with timeout cancellation
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	_ = captureOutput(func() {
		err := runWorkerWithContext(ctx, []string{
			"--port=28081",
			"--data-dir=" + tmpDir,
			"--manager-url=http://127.0.0.1:28080",
			"--advertise-ip=127.0.0.1",
			"--node-name=test-worker",
		})
		if err != nil {
			t.Errorf("runWorkerWithContext failed: %v", err)
		}
	})

	// 2. Invalid flag error
	err := runWorkerWithContext(context.Background(), []string{"--invalid-flag-xyz"})
	if err == nil {
		t.Error("expected error for invalid flag")
	}
}
