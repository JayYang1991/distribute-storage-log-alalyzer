package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func createTestTarGz(t *testing.T, targetPath string, filename string, content []byte) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	hdr := &tar.Header{
		Name: filename,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("WriteHeader failed: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("Write content failed: %v", err)
	}
	_ = tw.Close()
	_ = gw.Close()

	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.WriteFile(targetPath, buf.Bytes(), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
}

func TestHandleAnalyzeTask_ForeignManagerPathAdaptation(t *testing.T) {
	tempWorkerDir := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = tempWorkerDir
	agent := NewAgent(cfg)

	// 模拟文件存放在 Worker 本地规范目录：{DataDir}/users/admin/archives/DataCollect_10.191.1.81_20260604105816.tar.gz
	archiveName := "DataCollect_10.191.1.81_20260604105816.tar.gz"
	localArchivePath := filepath.Join(tempWorkerDir, "users", "admin", "archives", archiveName)
	createTestTarGz(t, localArchivePath, "ceph.log", []byte("2026-06-04 10:58:16.123 7f1234567890 -1 osd.0 100 benchmark error occurred\n"))

	// 模拟来自 Manager 的请求，包含了 Manager 本地的绝对路径 /data/dist-log-manager/data/users/admin/...
	managerForeignArchivePath := "/data/dist-log-manager/data/users/admin/archives/" + archiveName
	managerForeignExtractDir := "/data/dist-log-manager/data/users/admin/extracted/arc_test_001"

	reqBody := AnalyzeTaskRequest{
		ArchiveID:   "arc_test_001",
		UserID:      "usr_admin",
		Username:    "admin",
		Filename:    archiveName,
		ArchivePath: managerForeignArchivePath,
		ExtractDir:  managerForeignExtractDir,
		Rules: []*model.Rule{
			{
				ID:          "rule_1",
				Name:        "Ceph Error",
				Pattern:     "error occurred",
				Severity:    "CRITICAL",
				StorageType: "Ceph",
				Enabled:     true,
			},
		},
	}

	bodyData, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatalf("Marshal request failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/worker/tasks/analyze", bytes.NewReader(bodyData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)

	w := httptest.NewRecorder()
	agent.handleAnalyzeTask(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200 OK，实际返回 %d: %s", w.Code, w.Body.String())
	}

	var res struct {
		Files       []*model.LogFileItem   `json:"files"`
		TotalLines  int64                  `json:"total_lines"`
		Report      *model.DiagnosisReport `json:"report"`
		ExtractPath string                 `json:"extract_path"`
	}
	if err := json.NewDecoder(w.Body).Decode(&res); err != nil {
		t.Fatalf("Decode response failed: %v", err)
	}

	// 校验 Worker 返回的 extract_path 是 Worker 真实的本地数据目录，而不是 manager 的外来路径
	expectedWorkerExtractDir := filepath.Join(tempWorkerDir, "users", "admin", "extracted", "arc_test_001")
	if res.ExtractPath != expectedWorkerExtractDir {
		t.Errorf("预期 extract_path 为 Worker 本地路径 %s，实际为 %s", expectedWorkerExtractDir, res.ExtractPath)
	}

	// 校验解压出来的文件存在
	if len(res.Files) == 0 {
		t.Errorf("预期解压出文件，但 files 为空")
	}
	if _, err := os.Stat(filepath.Join(expectedWorkerExtractDir, "ceph.log")); err != nil {
		t.Errorf("Worker 本地解压目录下未找到 ceph.log: %v", err)
	}
}

func TestHandleAnalyzeTask_CustomMergeTargetTemplate(t *testing.T) {
	tempWorkerDir := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = tempWorkerDir
	agent := NewAgent(cfg)

	archiveName := "dsware_osd_bundle.tar.gz"
	localArchivePath := filepath.Join(tempWorkerDir, "users", "admin", "archives", archiveName)

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	file1 := "DFV_FTDS_client_dsware-osd_1343471_20260603.ios"
	content1 := []byte("[2026-06-03 10:00:00] osd part 1\n")
	_ = tw.WriteHeader(&tar.Header{Name: file1, Mode: 0644, Size: int64(len(content1))})
	_, _ = tw.Write(content1)

	file2 := "DFV_FTDS_client_dsware-osd_1343471_20260604.ios"
	content2 := []byte("[2026-06-04 10:00:00] osd part 2\n")
	_ = tw.WriteHeader(&tar.Header{Name: file2, Mode: 0644, Size: int64(len(content2))})
	_, _ = tw.Write(content2)

	_ = tw.Close()
	_ = gw.Close()

	_ = os.MkdirAll(filepath.Dir(localArchivePath), 0755)
	_ = os.WriteFile(localArchivePath, buf.Bytes(), 0644)

	reqBody := AnalyzeTaskRequest{
		ArchiveID:           "arc_osd_001",
		UserID:              "usr_admin",
		Username:            "admin",
		Filename:            archiveName,
		CustomMergePrefixes: []string{`DFV_FTDS_client_dsware-osd_{pid:\d+} -> {prefix}_show.ios`},
	}

	bodyData, _ := json.Marshal(reqBody)
	req := httptest.NewRequest(http.MethodPost, "/api/worker/tasks/analyze", bytes.NewReader(bodyData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)

	w := httptest.NewRecorder()
	agent.handleAnalyzeTask(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200 OK，实际返回 %d: %s", w.Code, w.Body.String())
	}

	var res struct {
		Files []*model.LogFileItem `json:"files"`
	}
	_ = json.NewDecoder(w.Body).Decode(&res)

	t.Logf("Worker 返回文件列表: %d 个", len(res.Files))
	for _, f := range res.Files {
		t.Logf("  - %s (isDir: %v)", f.RelativePath, f.IsDirectory)
	}

	expectedName := "DFV_FTDS_client_dsware-osd_1343471_show.ios"
	found := false
	for _, f := range res.Files {
		if !f.IsDirectory && filepath.Base(f.RelativePath) == expectedName {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("未找到符合命名规则的文件 %s, 实际列表为: %v", expectedName, res.Files)
	}
}

