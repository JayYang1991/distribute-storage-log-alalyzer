package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func createTestMultiTarGz(t *testing.T, targetPath string, files map[string]string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(targetPath), 0755)
	f, err := os.Create(targetPath)
	if err != nil {
		t.Fatalf("failed to create test tar.gz: %v", err)
	}
	defer f.Close()

	gw := gzip.NewWriter(f)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()

	for name, content := range files {
		data := []byte(content)
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("failed to write tar header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("failed to write tar data: %v", err)
		}
	}
}

func TestUploadArchive_MultipleArchivesMergedIntoFirst(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "upload_multi_merge_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to create store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 模拟在线 Worker 节点与接收服务
	var capturedForwardedFilename string
	var capturedForwardedBytes []byte

	mockWorkerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/storage/upload" {
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if part.FormName() == "file" {
					capturedForwardedFilename = part.FileName()
					capturedForwardedBytes, _ = io.ReadAll(part)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":      "extracting",
				"total_lines": 100,
				"files": []map[string]interface{}{
					{"name": "node1.log", "lines": 50},
					{"name": "node2.log", "lines": 50},
				},
				"extract_path": "/tmp/test",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorkerServer.Close()

	workerURL, _ := url.Parse(mockWorkerServer.URL)
	workerPort, _ := strconv.Atoi(workerURL.Port())

	onlineWorker := &model.Node{
		ID:            "worker-multi-test",
		Name:          "Worker Multi",
		Role:          "worker",
		IP:            workerURL.Hostname(),
		Port:          workerPort,
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskTotalMB: 100000,
			DiskFreeMB:  50000,
			DiskUsedMB:  50000,
		},
	}
	_ = st.SaveNode(onlineWorker)

	// 登录获取 Token
	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, loginReq)
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	// 准备两个待合并的 tar.gz 压缩包
	arc1Path := filepath.Join(tempDir, "first_archive.tar.gz")
	createTestMultiTarGz(t, arc1Path, map[string]string{
		"node1.log": "node1 log line\n",
	})
	arc2Path := filepath.Join(tempDir, "second_archive.tar.gz")
	createTestMultiTarGz(t, arc2Path, map[string]string{
		"node2.log": "node2 log line\n",
	})

	arc1Bytes, _ := os.ReadFile(arc1Path)
	arc2Bytes, _ := os.ReadFile(arc2Path)

	// 构造 multipart 请求同时携带两个 "file"
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	p1, _ := writer.CreateFormFile("file", "first_archive.tar.gz")
	_, _ = p1.Write(arc1Bytes)

	p2, _ := writer.CreateFormFile("file", "second_archive.tar.gz")
	_, _ = p2.Write(arc2Bytes)

	_ = writer.WriteField("target_node_id", "worker-multi-test")
	_ = writer.WriteField("tags", "multi-bundle-tag")
	_ = writer.Close()

	uploadReq := httptest.NewRequest(http.MethodPost, "/api/archives/upload", &body)
	uploadReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	uploadReq.Header.Set("Content-Type", writer.FormDataContentType())
	uploadRec := httptest.NewRecorder()

	server.handleUploadArchive(uploadRec, uploadReq)
	if uploadRec.Code != http.StatusOK {
		t.Fatalf("Upload failed with code %d: %s", uploadRec.Code, uploadRec.Body.String())
	}

	// 验证 1：转发给 worker 的文件名字是以第一个压缩包命名
	if capturedForwardedFilename != "first_archive.tar.gz" {
		t.Errorf("Expected forwarded filename to be 'first_archive.tar.gz', got '%s'", capturedForwardedFilename)
	}

	// 验证 2：转发给 worker 的归档包内容确实包含了两个包解压合并后的文件
	gr, err := gzip.NewReader(bytes.NewReader(capturedForwardedBytes))
	if err != nil {
		t.Fatalf("Forwarded content is not valid gzip: %v", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	extractedFiles := make(map[string]bool)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Error reading tar entry: %v", err)
		}
		extractedFiles[hdr.Name] = true
	}

	if !extractedFiles["node1.log"] {
		t.Errorf("Merged archive is missing node1.log: found %v", extractedFiles)
	}
	if !extractedFiles["node2.log"] {
		t.Errorf("Merged archive is missing node2.log: found %v", extractedFiles)
	}

	// 验证 3：创建的归档元数据保存了以第一个压缩包命名的记录
	archives, _ := st.ListArchives("admin", true)
	if len(archives) != 1 {
		t.Fatalf("Expected 1 archive in store, got %d", len(archives))
	}
	arc := archives[0]
	if arc.Filename != "first_archive.tar.gz" {
		t.Errorf("Expected store archive filename to be 'first_archive.tar.gz', got '%s'", arc.Filename)
	}
	if len(arc.Tags) == 0 || arc.Tags[0] != "multi-bundle-tag" {
		t.Errorf("Tags mismatch: %v", arc.Tags)
	}
}
