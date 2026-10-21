package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCLI_VersionCommand(t *testing.T) {
	cmd := exec.Command("go", "run", ".", "version", "--json")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("version command failed: %v, output: %s", err, string(out))
	}

	var res map[string]string
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("expected valid JSON from version --json, got: %v", err)
	}

	if res["tool_version"] == "" {
		t.Errorf("expected non-empty tool_version")
	}
	if res["card_schema"] != "logkb.card/v1" {
		t.Errorf("expected logkb.card/v1, got %s", res["card_schema"])
	}
}

func TestCLI_DoctorCommand(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs", "config.template.json")
	cmd := exec.Command("go", "run", ".", "doctor", "--config", cfgPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("doctor command failed: %v, output: %s", err, string(out))
	}

	var res map[string]interface{}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("expected valid JSON from doctor, got: %v", err)
	}

	if res["status"] != "ok" {
		t.Errorf("expected status ok, got %v", res["status"])
	}
}

func TestCLI_ScanCommand(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs", "config.template.json")
	cmd := exec.Command("go", "run", ".", "scan", "--config", cfgPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// The template path /path/to/source/repo does not exist, so it should exit with ExitInputError (code 3)
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected error on non-existent repo_path, got nil")
	}

	var errOut ErrorOutput
	if err := json.Unmarshal(stdout.Bytes(), &errOut); err == nil {
		if errOut.ErrorCode != "SCAN_FAILED" {
			t.Errorf("expected SCAN_FAILED error code, got %s", errOut.ErrorCode)
		}
	}
}
