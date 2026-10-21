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
