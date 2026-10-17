package worker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
)

func TestWorkerSecurityAuthAndPathTraversal(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "worker_sec_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-sec-token-999"
	cfg.DataDir = tempDir

	agent := NewAgent(cfg)

	// 创建合法的工作区子目录及测试日志文件
	subDir := filepath.Join(tempDir, "user_alice", "archive_1")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	safeLogPath := filepath.Join(subDir, "app.log")
	if err := os.WriteFile(safeLogPath, []byte("line1: test info\nline2: test warn\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. 测试未提供 Token 或 Token 错误拒绝 (401)
	reqNoToken := httptest.NewRequest(http.MethodGet, "/api/worker/storage/file-content?path=app.log&extract_path="+url.QueryEscape(subDir), nil)
	wNoToken := httptest.NewRecorder()
	agent.handleStorageFileContent(wNoToken, reqNoToken)
	if wNoToken.Code != http.StatusUnauthorized {
		t.Errorf("预期无 Token 返回 401，实际返回: %d", wNoToken.Code)
	}

	reqBadToken := httptest.NewRequest(http.MethodGet, "/api/worker/storage/file-content?path=app.log&extract_path="+url.QueryEscape(subDir), nil)
	reqBadToken.Header.Set("X-Cluster-Token", "wrong-token")
	wBadToken := httptest.NewRecorder()
	agent.handleStorageFileContent(wBadToken, reqBadToken)
	if wBadToken.Code != http.StatusUnauthorized {
		t.Errorf("预期错误 Token 返回 401，实际返回: %d", wBadToken.Code)
	}

	// 2. 测试合法 Token 访问合法路径 (200)
	reqValid := httptest.NewRequest(http.MethodGet, "/api/worker/storage/file-content?path=app.log&extract_path="+url.QueryEscape(subDir), nil)
	reqValid.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wValid := httptest.NewRecorder()
	agent.handleStorageFileContent(wValid, reqValid)
	if wValid.Code != http.StatusOK {
		t.Errorf("预期合法 Token 访问合法文件返回 200，实际返回: %d body: %s", wValid.Code, wValid.Body.String())
	}

	// 3. 测试目录穿越越权攻击防御 (403)
	// 3.1 试图通过 extract_path 指向系统根目录
	reqEscapeExtract := httptest.NewRequest(http.MethodGet, "/api/worker/storage/file-content?path=passwd&extract_path=/etc", nil)
	reqEscapeExtract.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wEscapeExtract := httptest.NewRecorder()
	agent.handleStorageFileContent(wEscapeExtract, reqEscapeExtract)
	if wEscapeExtract.Code != http.StatusForbidden {
		t.Errorf("预期非法 extract_path 返回 403，实际返回: %d", wEscapeExtract.Code)
	}

	// 3.2 试图通过 path 参数相对路径穿越跳出 DataDir
	reqEscapeRel := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/worker/storage/file-content?path=../../../../etc/passwd&extract_path=%s", url.QueryEscape(subDir)), nil)
	reqEscapeRel.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wEscapeRel := httptest.NewRecorder()
	agent.handleStorageFileContent(wEscapeRel, reqEscapeRel)
	if wEscapeRel.Code != http.StatusForbidden {
		t.Errorf("预期相对路径目录穿越返回 403，实际返回: %d", wEscapeRel.Code)
	}

	// 3.3 测试下载单文件接口的目录穿越防御
	reqDlEscape := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/worker/storage/download-file?path=../../../../etc/passwd&extract_path=%s", url.QueryEscape(subDir)), nil)
	reqDlEscape.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wDlEscape := httptest.NewRecorder()
	agent.handleStorageDownloadFile(wDlEscape, reqDlEscape)
	if wDlEscape.Code != http.StatusForbidden {
		t.Errorf("预期 download-file 目录穿越返回 403，实际返回: %d", wDlEscape.Code)
	}

	// 3.4 测试 HEAD 请求及元信息响应头 (X-File-Size, X-File-ModTime-Nano, X-File-Version)
	reqHead := httptest.NewRequest(http.MethodHead, fmt.Sprintf("/api/worker/storage/download-file?path=app.log&extract_path=%s", url.QueryEscape(subDir)), nil)
	reqHead.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	wHead := httptest.NewRecorder()
	agent.handleStorageDownloadFile(wHead, reqHead)
	if wHead.Code != http.StatusOK {
		t.Errorf("预期 HEAD 返回 200 OK，实际返回: %d", wHead.Code)
	}
	if wHead.Header().Get("X-File-Size") == "" || wHead.Header().Get("X-File-ModTime-Nano") == "" || wHead.Header().Get("X-File-Version") == "" {
		t.Errorf("预期 HEAD 返回 X-File 元信息响应头，实际返回: %+v", wHead.Header())
	}
	if wHead.Body.Len() > 0 {
		t.Errorf("预期 HEAD 请求 Body 为空，实际返回 %d 字节", wHead.Body.Len())
	}

	t.Log("✔ Worker 节点集群鉴权与路径越权防御及 HEAD 元数据探测测试全部通过")
}
