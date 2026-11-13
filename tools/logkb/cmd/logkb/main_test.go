package main

import (
	"bytes"
	"encoding/json"
	"os"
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

func TestCLI_EndToEndLifecycleAndBundleValidation(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	bundlePath := filepath.Join(tmpDir, "dist", "logkb.bundle.tar.gz")
	evalDatasetPath := filepath.Join(tmpDir, "eval.jsonl")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)
	_ = os.MkdirAll(filepath.Dir(bundlePath), 0755)

	// Write mock source files
	goCode := `package storage
import "log/slog"
func SyncData(id string) error {
	slog.Error("chunk allocation failure", "chunk_id", id)
	return nil
}
`
	if err := os.WriteFile(filepath.Join(repoDir, "storage.go"), []byte(goCode), 0644); err != nil {
		t.Fatalf("failed to write mock go code: %v", err)
	}

	// Write config
	cfg := map[string]interface{}{
		"schema_version": "logkb.config/v1",
		"source": map[string]interface{}{
			"repo_path":        repoDir,
			"repo_id":          "test-storage",
			"ref":              "main",
			"languages":        []string{"go"},
			"exclude":          []string{},
			"product_versions": []string{"v1.0.0"},
		},
		"workspace": workspaceDir,
		"analysis": map[string]interface{}{
			"base_url":          "mock://llm",
			"model":             "mock-model",
			"context_window":    32768,
			"max_input_tokens":  8000,
			"max_output_tokens": 4096,
			"temperature":       0.1,
			"timeout_seconds":   30,
			"concurrency":       2,
		},
		"embedding": map[string]interface{}{
			"base_url":   "mock://embed",
			"model":      "mock-embed",
			"dimensions": 128,
			"distance":   "Cosine",
			"batch_size": 16,
		},
		"limits": map[string]interface{}{
			"parse_workers":       2,
			"max_call_depth":      3,
			"max_context_symbols": 5,
			"requests_per_minute": 60,
			"tokens_per_minute":   100000,
			"max_total_tokens":    1000000,
			"max_retries":         2,
		},
		"qdrant": map[string]interface{}{
			"url":   "mock://qdrant",
			"alias": "test_kb",
		},
	}
	cfgData, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(tmpDir, "config.json")
	if err := os.WriteFile(cfgPath, cfgData, 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	// 1. Build
	buildCmd := exec.Command("go", "run", ".", "build", "--config", cfgPath, "--run-id", "test-run-1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build command failed: %v, output: %s", err, string(out))
	}
	var buildRes map[string]interface{}
	if err := json.Unmarshal(out, &buildRes); err != nil || buildRes["status"] != "succeeded" {
		t.Fatalf("expected build succeeded, got: %s", string(out))
	}

	// 2. Export
	exportCmd := exec.Command("go", "run", ".", "export", "--workspace", workspaceDir, "--run-id", "test-run-1", "--output", bundlePath)
	if out, err := exportCmd.CombinedOutput(); err != nil {
		t.Fatalf("export failed: %v, output: %s", err, string(out))
	}

	// 3. Verify
	verifyCmd := exec.Command("go", "run", ".", "verify", "--bundle", bundlePath, "--json")
	out, err = verifyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("verify failed: %v, output: %s", err, string(out))
	}
	var verifyRes map[string]interface{}
	if err := json.Unmarshal(out, &verifyRes); err != nil || verifyRes["verified"] != true {
		t.Fatalf("expected verify verified=true, got: %s", string(out))
	}

	// 4. Import & Activate
	importCmd := exec.Command("go", "run", ".", "import", "--bundle", bundlePath, "--config", cfgPath)
	if out, err := importCmd.CombinedOutput(); err != nil {
		t.Fatalf("import failed: %v, output: %s", err, string(out))
	}

	activateCmd := exec.Command("go", "run", ".", "activate", "--config", cfgPath, "--generation", "test-run-1")
	if out, err := activateCmd.CombinedOutput(); err != nil {
		t.Fatalf("activate failed: %v, output: %s", err, string(out))
	}

	// 5. Query via --bundle (clean-room direct offline query)
	queryBundleCmd := exec.Command("go", "run", ".", "query", "--config", cfgPath, "--bundle", bundlePath, "--text", "chunk allocation failure")
	out, err = queryBundleCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("query --bundle failed: %v, output: %s", err, string(out))
	}
	var queryRes map[string]interface{}
	if err := json.Unmarshal(out, &queryRes); err != nil {
		t.Fatalf("expected valid JSON from query, got: %s", string(out))
	}
	matches, _ := queryRes["matches"].([]interface{})
	if len(matches) == 0 {
		t.Fatalf("expected at least 1 match from query --bundle, got: %s", string(out))
	}

	// 6. Evaluate via --bundle
	matchedCardID := ""
	if m0, ok := matches[0].(map[string]interface{}); ok {
		matchedCardID, _ = m0["card_id"].(string)
	}

	evalSample := map[string]interface{}{
		"log_text":         "chunk allocation failure",
		"expected_card_id": matchedCardID,
	}
	sampleLine, _ := json.Marshal(evalSample)
	_ = os.WriteFile(evalDatasetPath, append(sampleLine, '\n'), 0644)

	evalCmd := exec.Command("go", "run", ".", "evaluate", "--config", cfgPath, "--bundle", bundlePath, "--dataset", evalDatasetPath)
	out, err = evalCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("evaluate failed: %v, output: %s", err, string(out))
	}
	var evalRes map[string]interface{}
	if err := json.Unmarshal(out, &evalRes); err != nil {
		t.Fatalf("expected valid JSON from evaluate, got: %s", string(out))
	}
	recallAt1, _ := evalRes["recall_at_1"].(float64)
	if recallAt1 != 1.0 {
		t.Errorf("expected recall_at_1 == 1.0, got %v", recallAt1)
	}
}

func TestCLI_IncrementalUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)

	f1 := filepath.Join(repoDir, "a.go")
	_ = os.WriteFile(f1, []byte("package storage\nimport \"log/slog\"\nfunc A() { slog.Error(\"msg from A\") }\n"), 0644)
	f2 := filepath.Join(repoDir, "b.go")
	_ = os.WriteFile(f2, []byte("package storage\nimport \"log/slog\"\nfunc B() { slog.Error(\"msg from B\") }\n"), 0644)

	cfg := map[string]interface{}{
		"schema_version": "logkb.config/v1",
		"source": map[string]interface{}{
			"repo_path":        repoDir,
			"repo_id":          "test-storage",
			"ref":              "main",
			"languages":        []string{"go"},
			"exclude":          []string{},
			"product_versions": []string{"v1.0.0"},
		},
		"workspace": workspaceDir,
		"analysis": map[string]interface{}{
			"base_url":          "mock://llm",
			"model":             "mock-model",
			"context_window":    32768,
			"max_input_tokens":  8000,
			"max_output_tokens": 4096,
			"temperature":       0.1,
			"timeout_seconds":   30,
			"concurrency":       2,
		},
		"embedding": map[string]interface{}{
			"base_url":   "mock://embed",
			"model":      "mock-embed",
			"dimensions": 64,
			"distance":   "Cosine",
			"batch_size": 16,
		},
		"limits": map[string]interface{}{
			"parse_workers":       2,
			"max_call_depth":      3,
			"max_context_symbols": 5,
			"requests_per_minute": 60,
			"tokens_per_minute":   100000,
			"max_total_tokens":    1000000,
			"max_retries":         2,
		},
		"qdrant": map[string]interface{}{
			"url":   "mock://qdrant",
			"alias": "test_kb",
		},
	}
	cfgData, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(tmpDir, "config.json")
	_ = os.WriteFile(cfgPath, cfgData, 0644)

	// 1. Initial full build run-1
	buildCmd := exec.Command("go", "run", ".", "build", "--config", cfgPath, "--run-id", "run-1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("initial build failed: %v, output: %s", err, string(out))
	}

	// 2. Modify b.go, keep a.go untouched
	_ = os.WriteFile(f2, []byte("package storage\nimport \"log/slog\"\nfunc B() { slog.Error(\"msg from B updated\") }\n"), 0644)

	// 3. Run incremental update run-2 with base-run-id run-1
	updateCmd := exec.Command("go", "run", ".", "update", "--config", cfgPath, "--run-id", "run-2", "--base-run-id", "run-1")
	out, err = updateCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("incremental update failed: %v, output: %s", err, string(out))
	}

	var updateRes map[string]interface{}
	if err := json.Unmarshal(out, &updateRes); err != nil || updateRes["status"] != "succeeded" {
		t.Fatalf("expected update succeeded, got: %s", string(out))
	}
	if succeededCards, ok := updateRes["succeeded_cards"].(float64); !ok || succeededCards < 2 {
		t.Fatalf("expected at least 2 succeeded cards in run-2, got: %v", updateRes["succeeded_cards"])
	}
}
