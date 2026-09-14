package worker

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
)

func TestWorkerUpgradeEndpoint(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "worker_upgrade_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token-123"
	cfg.DataDir = tempDir

	agent := NewAgent(cfg)

	// 1. 测试未提供 Token 或 Token 错误拒绝
	reqNoToken := httptest.NewRequest(http.MethodPost, "/api/worker/upgrade", bytes.NewReader([]byte("dummy")))
	wNoToken := httptest.NewRecorder()
	agent.handleUpgrade(wNoToken, reqNoToken)
	if wNoToken.Code != http.StatusUnauthorized {
		t.Errorf("预期未提供 Token 返回 401，实际返回: %d", wNoToken.Code)
	}

	// 2. 测试损坏/非法二进制被预检拦截
	reqBadBin := httptest.NewRequest(http.MethodPost, "/api/worker/upgrade", bytes.NewReader([]byte("not an executable")))
	reqBadBin.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wBadBin := httptest.NewRecorder()
	agent.handleUpgrade(wBadBin, reqBadBin)
	if wBadBin.Code != http.StatusBadRequest {
		t.Errorf("预期损坏二进制返回 400，实际返回: %d, body: %s", wBadBin.Code, wBadBin.Body.String())
	}

	// 3. 测试合法有效新版本二进制升级
	// 构造 mock 可执行程序
	mockScript := []byte("#!/bin/sh\nif [ \"$1\" = \"--help\" ]; then echo 'mock analyzer v2.1'; exit 0; fi\nexit 0\n")
	mockBinPath := filepath.Join(tempDir, "dist-log-analyzer")
	_ = os.WriteFile(mockBinPath, mockScript, 0755)

	reqValid := httptest.NewRequest(http.MethodPost, "/api/worker/upgrade", bytes.NewReader(mockScript))
	reqValid.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wValid := httptest.NewRecorder()
	agent.handleUpgrade(wValid, reqValid)

	if wValid.Code != http.StatusOK {
		t.Fatalf("预期有效二进制返回 200，实际返回: %d, body: %s", wValid.Code, wValid.Body.String())
	}
	t.Logf("✔ Worker 节点平滑升级接口测试通过: %s", wValid.Body.String())
}
