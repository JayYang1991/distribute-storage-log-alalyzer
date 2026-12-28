package agentcli

import (
	"path/filepath"
	"testing"
	"time"
)

func TestConfigSessionIdleTTLPropagation(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	in := Config{
		ManagerURL:        "http://127.0.0.1:8080",
		SessionIdleTTLSec: 3600,
	}
	if err := SaveConfig(cfgPath, in); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.SessionIdleTTLSec != 3600 {
		t.Fatalf("loaded SessionIdleTTLSec = %d, want 3600", loaded.SessionIdleTTLSec)
	}
	client := loaded.Client(cfgPath, "test")
	if client.SessionIdleTTL != time.Hour {
		t.Fatalf("client.SessionIdleTTL = %v, want %v", client.SessionIdleTTL, time.Hour)
	}
}
