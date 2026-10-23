package agentcli

import (
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/diagnosisclient"
)

func TestTokenlessConfigValidationAndAutoSave(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.json")

	// 初始无 Token 配置
	initialCfg := Config{
		ManagerURL: "http://127.0.0.1:8080",
		TokenEnv:   "DIAGNOSIS_RUNTIME_TOKEN",
		Executors: []diagnosisclient.Executor{
			{ID: "codex", Kind: "codex", Command: "codex"},
		},
	}
	if err := SaveConfig(configPath, initialCfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	// 确保环境变量未设置
	_ = os.Unsetenv("DIAGNOSIS_RUNTIME_TOKEN")

	loaded, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	client := loaded.Client(configPath, "test")
	// 验证无需 Token 时 Validate() 仍能通过
	if err := client.Validate(); err != nil {
		t.Fatalf("expected Validate() to succeed without token, got: %v", err)
	}
	if client.Token != "" {
		t.Fatalf("expected empty token on client, got: %q", client.Token)
	}

	// 模拟触发 OnTokenReceived 回调
	generatedToken := "rt-key-abcdef1234567890"
	if client.OnTokenReceived == nil {
		t.Fatal("expected OnTokenReceived callback to be set")
	}
	if err := client.OnTokenReceived(generatedToken); err != nil {
		t.Fatalf("OnTokenReceived failed: %v", err)
	}

	// 验证配置文件中已写入 runtime_token，且未设置的 TokenEnv 被清除避免干扰
	savedAfterApproval, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig after approval failed: %v", err)
	}
	if savedAfterApproval.Token != generatedToken {
		t.Fatalf("expected runtime_token %q in config file, got %q", generatedToken, savedAfterApproval.Token)
	}
	if savedAfterApproval.TokenEnv != "" {
		t.Fatalf("expected empty TokenEnv after token save, got %q", savedAfterApproval.TokenEnv)
	}

	// 重新生成 Client，验证自动获得 Token
	reloadedClient := savedAfterApproval.Client(configPath, "test")
	if reloadedClient.Token != generatedToken {
		t.Fatalf("expected reloaded client to have token %q, got %q", generatedToken, reloadedClient.Token)
	}
	if err := reloadedClient.Validate(); err != nil {
		t.Fatalf("Validate() failed on reloaded client: %v", err)
	}
}
