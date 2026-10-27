package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestSystemVersion_API(t *testing.T) {
	server, _, adminToken, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/system/version", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleSystemVersion(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got: %d, body: %s", w.Code, w.Body.String())
	}

	var info config.VersionInfo
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !strings.HasPrefix(info.Version, "1.1.4") {
		t.Errorf("expected version to start with 1.1.4, got: %s", info.Version)
	}
	if !strings.Contains(info.Version, config.GitCommit) {
		t.Errorf("expected version to contain commit %s, got: %s", config.GitCommit, info.Version)
	}
	if info.BaseVersion != "1.1.4" {
		t.Errorf("expected base version 1.1.4, got: %s", info.BaseVersion)
	}
}

func TestSystemVersion_AuthMeContainsSystemVersion(t *testing.T) {
	server, _, adminToken, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleAuthMe(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got: %d", w.Code)
	}

	var u model.User
	if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !strings.HasPrefix(u.SystemVersion, "v1.1.4") {
		t.Errorf("expected SystemVersion starting with v1.1.4, got: %s", u.SystemVersion)
	}
}

func TestDetectPackageVersion(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 测试存在 VERSION 文件
	versionFilePath := filepath.Join(tmpDir, "VERSION")
	_ = os.WriteFile(versionFilePath, []byte("1.1.4-abc1234\n"), 0644)

	ver := detectPackageVersion(tmpDir, "", "package.tar.gz")
	if ver != "v1.1.4-abc1234" {
		t.Errorf("expected v1.1.4-abc1234, got %s", ver)
	}
	_ = os.Remove(versionFilePath)

	// 2. 测试存在 version.json
	confDir := filepath.Join(tmpDir, "conf")
	_ = os.MkdirAll(confDir, 0755)
	versionJSONPath := filepath.Join(confDir, "version.json")
	_ = os.WriteFile(versionJSONPath, []byte(`{"version":"1.1.4-fedcba"}`), 0644)

	verJSON := detectPackageVersion(tmpDir, "", "package.tar.gz")
	if verJSON != "v1.1.4-fedcba" {
		t.Errorf("expected v1.1.4-fedcba, got %s", verJSON)
	}
	_ = os.RemoveAll(confDir)

	// 3. 测试通过文件名解析
	verRegex := detectPackageVersion(tmpDir, "", "dist-log-analyzer-linux-amd64-v1.1.4-0eb84b4.tar.gz")
	if verRegex != "v1.1.4-0eb84b4" {
		t.Errorf("expected v1.1.4-0eb84b4 from filename, got %s", verRegex)
	}
}

func TestUpgradeLog_SourceAndTargetVersions(t *testing.T) {
	server, st, adminToken, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	// 创建带 VERSION 文件的 mock 升级 tar.gz 包
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	// 添加可执行二进制
	binContent := []byte("#!/bin/sh\nexit 0\n")
	_ = tw.WriteHeader(&tar.Header{
		Name: "dist-log-analyzer",
		Mode: 0755,
		Size: int64(len(binContent)),
	})
	_, _ = tw.Write(binContent)

	// 添加 VERSION 文件
	verContent := []byte("1.1.5-newcommit\n")
	_ = tw.WriteHeader(&tar.Header{
		Name: "VERSION",
		Mode: 0644,
		Size: int64(len(verContent)),
	})
	_, _ = tw.Write(verContent)

	_ = tw.Close()
	_ = gw.Close()

	// 创建 multipart upgrade 请求
	bodyBoundary := "----WebKitFormBoundaryUpgradeTest"
	var reqBody bytes.Buffer
	reqBody.WriteString("--" + bodyBoundary + "\r\n")
	reqBody.WriteString("Content-Disposition: form-data; name=\"package\"; filename=\"dist-log-analyzer-1.1.5.tar.gz\"\r\n")
	reqBody.WriteString("Content-Type: application/gzip\r\n\r\n")
	reqBody.Write(buf.Bytes())
	reqBody.WriteString("\r\n--" + bodyBoundary + "--\r\n")

	req := httptest.NewRequest(http.MethodPost, "/api/system/upgrade", &reqBody)
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+bodyBoundary)
	req.Header.Set("Authorization", "Bearer "+adminToken)

	w := httptest.NewRecorder()
	server.handleSystemUpgrade(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected upgrade status 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode upgrade response: %v", err)
	}

	if resp["source_version"] == nil || resp["target_version"] == nil {
		t.Fatalf("expected source_version and target_version in response, got: %+v", resp)
	}

	targetVer := resp["target_version"].(string)
	if !strings.Contains(targetVer, "1.1.5") {
		t.Errorf("expected target_version to contain 1.1.5, got: %s", targetVer)
	}

	// 验证持久化中的 UpgradeLog
	logs, err := st.GetUpgradeLogs()
	if err != nil || len(logs) == 0 {
		t.Fatalf("expected persisted upgrade logs, got err: %v, count: %d", err, len(logs))
	}
	latest := logs[0]
	if latest.SourceVersion == "" {
		t.Errorf("expected non-empty latest.SourceVersion")
	}
	if latest.TargetVersion != "v1.1.5-newcommit" {
		t.Errorf("expected latest.TargetVersion to be v1.1.5-newcommit, got: %s", latest.TargetVersion)
	}
}

func TestWorkerHeartbeat_VersionRecorded(t *testing.T) {
	server, st, _, _, _, _, cleanup := setupUserExportTestServer(t)
	defer cleanup()

	node := model.Node{
		ID:       "worker_10_0_0_5_8081",
		Name:     "worker-01",
		IP:       "10.0.0.5",
		Port:     8081,
		Role:     "worker",
		Status:   "online",
		Version:  "v1.1.4-0eb84b4",
		Resource: model.SystemResource{OS: "linux", Arch: "amd64"},
	}

	b, _ := json.Marshal(node)
	req := httptest.NewRequest(http.MethodPost, "/api/cluster/heartbeat", bytes.NewReader(b))
	req.Header.Set("X-Cluster-Token", "dist-log-cluster-secret-token")
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	server.handleClusterHeartbeat(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got: %d", w.Code)
	}

	saved, err := st.GetNode("worker_10_0_0_5_8081")
	if err != nil || saved == nil {
		t.Fatalf("expected node to be saved, err: %v", err)
	}
	if saved.Version != "v1.1.4-0eb84b4" {
		t.Errorf("expected saved node version to be v1.1.4-0eb84b4, got: %s", saved.Version)
	}
}

func TestSystemVersion_LoginContainsCurrentBuild(t *testing.T) {
	s, _ := diagnosisServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"admin123"}`))
	w := httptest.NewRecorder()
	s.handleLogin(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d", w.Code)
	}
	var response struct {
		User model.User `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.User.SystemVersion != config.DisplayVersion() || response.User.PasswordHash != "" {
		t.Fatal("login omitted current build or leaked password hash")
	}
}
