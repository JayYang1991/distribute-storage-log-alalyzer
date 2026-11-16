package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
)

func TestLoadConfig_Valid(t *testing.T) {
	templatePath := filepath.Join("..", "..", "configs", "config.template.json")
	cfg, err := config.LoadConfig(templatePath)
	if err != nil {
		t.Fatalf("expected valid config from template, got error: %v", err)
	}

	if cfg.SchemaVersion != "logkb.config/v1" {
		t.Errorf("unexpected schema version: %s", cfg.SchemaVersion)
	}
	if cfg.Source.RepoID != "storage-engine" {
		t.Errorf("unexpected repo_id: %s", cfg.Source.RepoID)
	}
	if cfg.Embedding.Dimensions != 1536 {
		t.Errorf("unexpected embedding dimensions: %d", cfg.Embedding.Dimensions)
	}
}

func TestLoadConfig_InvalidSchema(t *testing.T) {
	tmpDir := t.TempDir()
	badConfig := filepath.Join(tmpDir, "bad.json")
	err := os.WriteFile(badConfig, []byte(`{"schema_version": "v999"}`), 0644)
	if err != nil {
		t.Fatal(err)
	}

	_, err = config.LoadConfig(badConfig)
	if err == nil {
		t.Fatal("expected error on unsupported schema_version, got nil")
	}
}

func TestLoadConfig_LogRulesValidation(t *testing.T) {
	tmpDir := t.TempDir()
	validCfg := `{
		"schema_version": "logkb.config/v1",
		"source": {
			"repo_path": ".",
			"repo_id": "legacy",
			"ref": "main",
			"languages": ["cpp", "go"],
			"log_rule_mode": "merge",
			"log_rules": [
				{
					"id": "cpp-trace",
					"languages": ["cpp"],
					"style": "call",
					"names": ["TRACE_LOG"],
					"level": {"arg_index": 1, "map": {"3": "ERROR"}, "default": "INFO"},
					"format": {"arg_index": 4, "template_style": "printf"},
					"params_from": 5
				}
			]
		},
		"workspace": "/tmp/ws",
		"analysis": {"base_url": "mock://llm", "model": "mock"},
		"embedding": {"base_url": "mock://embed", "model": "mock", "dimensions": 128, "distance": "Cosine"},
		"limits": {"parse_workers": 1, "max_call_depth": 1, "max_context_symbols": 5, "requests_per_minute": 10, "tokens_per_minute": 1000, "max_total_tokens": 10000, "max_retries": 1},
		"qdrant": {"url": "mock://qdrant", "alias": "kb"}
	}`
	validPath := filepath.Join(tmpDir, "valid_rules.json")
	if err := os.WriteFile(validPath, []byte(validCfg), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(validPath)
	if err != nil {
		t.Fatalf("expected valid log_rules config, got error: %v", err)
	}
	if len(cfg.Source.LogRules) != 1 || cfg.Source.LogRules[0].Format.ArgIndex == nil || *cfg.Source.LogRules[0].Format.ArgIndex != 4 {
		t.Fatalf("unexpected parsed log_rules: %+v", cfg.Source.LogRules)
	}

	invalidRegexCfg := `{
		"schema_version": "logkb.config/v1",
		"source": {
			"repo_path": ".",
			"repo_id": "legacy",
			"ref": "main",
			"languages": ["cpp"],
			"log_rules": [
				{"languages": ["cpp"], "name_regex": "[unclosed", "format": {"arg_index": 0}}
			]
		},
		"workspace": "/tmp/ws",
		"analysis": {"base_url": "mock://llm", "model": "mock"},
		"embedding": {"base_url": "mock://embed", "model": "mock", "dimensions": 128, "distance": "Cosine"},
		"limits": {"parse_workers": 1, "max_call_depth": 1, "max_context_symbols": 5, "requests_per_minute": 10, "tokens_per_minute": 1000, "max_total_tokens": 10000, "max_retries": 1},
		"qdrant": {"url": "mock://qdrant", "alias": "kb"}
	}`
	badPath := filepath.Join(tmpDir, "bad_regex.json")
	if err := os.WriteFile(badPath, []byte(invalidRegexCfg), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(badPath); err == nil {
		t.Fatal("expected error for invalid name_regex, got nil")
	}
}
