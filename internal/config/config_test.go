package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg == nil {
		t.Fatalf("DefaultConfig returned nil")
	}
	if cfg.Role != "manager" {
		t.Errorf("expected role manager, got %s", cfg.Role)
	}
	if cfg.Port != 8080 {
		t.Errorf("expected port 8080, got %d", cfg.Port)
	}
	if cfg.ClusterToken != "dist-log-cluster-secret-token" {
		t.Errorf("expected default cluster token, got %s", cfg.ClusterToken)
	}
	if cfg.InitialAdmin.Username != "admin" || cfg.InitialAdmin.Password != "admin123" {
		t.Errorf("initial admin credentials mismatch")
	}
}

func TestLoadConfig_EmptyPath(t *testing.T) {
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig(\"\") returned error: %v", err)
	}
	if cfg == nil || cfg.Role != "manager" {
		t.Errorf("unexpected config on empty path")
	}
}

func TestLoadConfig_CreateIfNotExists(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "sub", "config.json")

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig returned error: %v", err)
	}
	if cfg == nil {
		t.Fatalf("expected non-nil config")
	}

	// 确认文件被自动创建
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		t.Fatalf("expected config file to be automatically written to %s", configPath)
	}

	// 再次读取
	cfg2, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
	if cfg2.Role != cfg.Role || cfg2.ClusterToken != cfg.ClusterToken {
		t.Errorf("reloaded config mismatch")
	}
}

func TestLoadConfig_ClusterTokenFallback(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "legacy_config.json")

	// 写入没有 cluster_token 的旧配置
	legacyJSON := `{"role": "worker", "port": 8081, "manager_url": "http://10.0.0.1:8080"}`
	if err := os.WriteFile(configPath, []byte(legacyJSON), 0644); err != nil {
		t.Fatalf("failed to write test config: %v", err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig returned error: %v", err)
	}
	if cfg.Role != "worker" {
		t.Errorf("expected role worker, got %s", cfg.Role)
	}
	if cfg.ClusterToken != "dist-log-cluster-secret-token" {
		t.Errorf("expected fallback cluster token, got %s", cfg.ClusterToken)
	}
}

func TestLoadConfig_InvalidJSON(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "invalid.json")

	if err := os.WriteFile(configPath, []byte("invalid json content"), 0644); err != nil {
		t.Fatalf("failed to write invalid json: %v", err)
	}

	_, err := LoadConfig(configPath)
	if err == nil {
		t.Errorf("expected error on invalid json, got nil")
	}
}

func TestHAConfig_GetAndApply(t *testing.T) {
	cfg := DefaultConfig()
	hac := cfg.GetHAConfig()

	if hac.HAMode != "standalone" {
		t.Errorf("expected standalone, got %s", hac.HAMode)
	}

	// 更新高可用参数
	newHac := HAConfig{
		HAMode:               "primary",
		PeerURL:              "http://192.168.1.100:8080",
		GatewayIP:            "192.168.1.1",
		EnableGatewayCheck:   true,
		EnableWorkerQuorum:   true,
		VIP:                  "192.168.1.200/24",
		VIPInterface:         "eth0",
		HeartbeatIntervalSec: 3,
		FailoverTimeoutSec:   10,
		SyncIntervalSec:      8,
	}

	cfg.ApplyHAConfig(newHac)

	if cfg.HAMode != "primary" || cfg.PeerURL != "http://192.168.1.100:8080" {
		t.Errorf("ApplyHAConfig mode or peer URL failed")
	}
	if cfg.VIP != "192.168.1.200/24" || cfg.VIPInterface != "eth0" {
		t.Errorf("ApplyHAConfig VIP failed")
	}
	if cfg.HeartbeatIntervalSec != 3 || cfg.FailoverTimeoutSec != 10 || cfg.SyncIntervalSec != 8 {
		t.Errorf("ApplyHAConfig intervals failed")
	}
}
