package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupTestManagerWithMockWorker(t *testing.T, workerHandler http.Handler) (*Server, *store.Store, *httptest.Server, func()) {
	tmpDir, err := os.MkdirTemp("", "mgr_scan_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	mockWorker := httptest.NewServer(workerHandler)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token-xyz"
	cfg.SingleFileAI = (&model.SingleFileAILimits{
		MaxInputBytes: 10 * 1024 * 1024,
	}).Normalize()

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}

	srv := NewServer(cfg, st, nil)

	cleanup := func() {
		mockWorker.Close()
		st.Close()
		_ = os.RemoveAll(tmpDir)
	}
	return srv, st, mockWorker, cleanup
}

func parseMockWorkerHostPort(t *testing.T, rawURL string) (string, int) {
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("解析 mock worker url 失败: %v", err)
	}
	host := u.Hostname()
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("解析 mock worker port 失败: %v", err)
	}
	return host, port
}

func TestManager_RemoteWorkerScan_Supported_NoDownload(t *testing.T) {
	var getDownloadCount int32
	var scanRPCCount int32

	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "1024")
			w.Header().Set("X-File-ModTime-Nano", "123456789")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			atomic.AddInt32(&getDownloadCount, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("dummy log line"))
			return
		}
		http.Error(w, "bad method", http.StatusMethodNotAllowed)
	})

	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&scanRPCCount, 1)

		// 检查是否有任何模型凭证泄露
		bodyBytes, _ := io.ReadAll(r.Body)
		bodyStr := string(bodyBytes)
		if strings.Contains(bodyStr, "api_key") || strings.Contains(bodyStr, "sk-") {
			t.Errorf("Worker 接收到了敏感模型密钥: %s", bodyStr)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Worker-Scan-Supported", "true")
		w.Header().Set("X-File-Version", "1024_123456789")
		w.WriteHeader(http.StatusOK)

		resp := model.WorkerScanFileResponse{
			Stats: &model.SingleFileAIScanStats{
				FilePath:          "test.log",
				FileVersion:       "1024_123456789",
				TotalLinesScanned: 100,
				MatchedLevelLines: 5,
				FilteredCoreLines: 2,
				TotalClusters:     2,
				SelectedClusters:  2,
			},
			Events: []model.SingleFileEvent{
				{
					EvidenceID: "ev_mock_1",
					LineNumber: 10,
					Level:      "ERROR",
					Content:    "Mock error event from worker",
				},
			},
			FileVersion: "1024_123456789",
			FileSize:    1024,
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)

	// 创建测试用户与归档记录
	user := &model.User{
		ID:          "u1",
		Username:    "alice",
		Role:        "admin",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(user)

	arc := &model.LogArchive{
		ID:              "arc-remote-1",
		Username:        "alice",
		ExtractPath:     "/data/extracted/arc-remote-1",
		StorageNodeID:   "worker-node-1",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)

	token := "token-" + user.Username
	srv.sessions.Store(token, user.Username)

	// 发起单文件 AI 分析请求
	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-1&file_path=test.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 验证：
	// 1. Worker 的 scan-file RPC 必须被调用
	if atomic.LoadInt32(&scanRPCCount) != 1 {
		t.Errorf("预期 Worker /scan-file RPC 被调用 1 次，实际: %d", atomic.LoadInt32(&scanRPCCount))
	}
	// 2. 严禁发起全量 GET download-file 请求！
	if atomic.LoadInt32(&getDownloadCount) != 0 {
		t.Errorf("预期支持 /scan-file 的 Worker 不执行文件 GET 下载，实际被调用: %d 次", atomic.LoadInt32(&getDownloadCount))
	}

	respBody := w.Body.String()
	// 检查返回给前端的 SSE 事件中是否包含了 Worker 扫描出来的 Mock error event
	if !strings.Contains(respBody, "Mock error event from worker") && !strings.Contains(respBody, "ev_mock_1") {
		t.Errorf("SSE 流式响应中未包含 Worker 返回的预计算事件: %s", respBody)
	}
}

func TestManager_RemoteWorkerScan_OldWorkerFallback(t *testing.T) {
	var getDownloadCount int32
	var scanRPCCount int32

	workerMux := http.NewServeMux()
	logLines := "2026-09-28 10:00:00 [INFO] Old worker log starting\n" +
		"2026-09-28 10:00:01 [ERROR] Old worker error line detected\n"
	sizeStr := strconv.Itoa(len(logLines))

	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", sizeStr)
			w.Header().Set("X-File-ModTime-Nano", "987654321")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			atomic.AddInt32(&getDownloadCount, 1)
			w.Header().Set("X-File-Size", sizeStr)
			w.Header().Set("X-File-ModTime-Nano", "987654321")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(logLines))
			return
		}
		http.Error(w, "bad method", http.StatusMethodNotAllowed)
	})

	// 老版本 Worker: 未实现 /scan-file 接口，直接返回 404 Not Found
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&scanRPCCount, 1)
		http.Error(w, "404 page not found", http.StatusNotFound)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)

	user := &model.User{
		ID:          "u2",
		Username:    "bob",
		Role:        "admin",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(user)

	arc := &model.LogArchive{
		ID:              "arc-remote-old",
		Username:        "bob",
		ExtractPath:     "/data/extracted/arc-remote-old",
		StorageNodeID:   "worker-node-old",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)

	token := "token-" + user.Username
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-old&file_path=old.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 验证：
	// 1. Worker 的 /scan-file 被探测 (返回 404)
	if atomic.LoadInt32(&scanRPCCount) != 1 {
		t.Errorf("预期 Worker /scan-file 探测 1 次，实际: %d", atomic.LoadInt32(&scanRPCCount))
	}
	// 2. 触发老版本安全降级回退 -> 成功调用 GET download-file 下载临时文件
	if atomic.LoadInt32(&getDownloadCount) != 1 {
		t.Errorf("老版本 Worker 预期回退并执行 1 次文件下载，实际: %d", atomic.LoadInt32(&getDownloadCount))
	}

	respBody := w.Body.String()
	if !strings.Contains(respBody, "Old worker error line detected") {
		t.Errorf("SSE 流式响应中未包含回退扫描出来的日志内容: %s", respBody)
	}
}

func TestManager_RemoteWorkerScan_SecurityErrorsDoNotFallback(t *testing.T) {
	testCases := []struct {
		name          string
		workerStatus  int
		expectedState int
	}{
		{"Unauthorized", http.StatusUnauthorized, http.StatusUnauthorized},
		{"Forbidden", http.StatusForbidden, http.StatusForbidden},
		{"RequestEntityTooLarge", http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge},
		{"InternalServerError", http.StatusInternalServerError, http.StatusInternalServerError},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var getDownloadCount int32

			workerMux := http.NewServeMux()
			workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.Header().Set("X-File-Size", "100")
					w.Header().Set("X-File-ModTime-Nano", "111111")
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.Method == http.MethodGet {
					atomic.AddInt32(&getDownloadCount, 1)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("should not be called"))
					return
				}
			})

			workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "worker error", tc.workerStatus)
			})

			srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
			defer cleanup()

			wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)

			user := &model.User{
				ID:          "u3",
				Username:    "charlie",
				Role:        "admin",
				Status:      "active",
				Permissions: []string{model.PermArchiveView},
			}
			_ = st.SaveUser(user)

			arc := &model.LogArchive{
				ID:              "arc-remote-err",
				Username:        "charlie",
				ExtractPath:     "/data/extracted/arc-remote-err",
				StorageNodeID:   "worker-node-err",
				StorageNodeIP:   wHost,
				StorageNodePort: wPort,
			}
			_ = st.SaveArchive(arc)

			token := "token-" + user.Username
			srv.sessions.Store(token, user.Username)

			req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-err&file_path=err.log", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()

			srv.handleAISingleFileStream(w, req)

			if w.Result().StatusCode != tc.expectedState {
				t.Errorf("预期状态码 %d，实际: %d", tc.expectedState, w.Result().StatusCode)
			}
			if atomic.LoadInt32(&getDownloadCount) != 0 {
				t.Errorf("非 404 错误坚决不应降级回退下载，实际下载了 %d 次", atomic.LoadInt32(&getDownloadCount))
			}
		})
	}
}

func TestManager_RemoteWorkerScan_Supported404_DoesNotFallback(t *testing.T) {
	var getDownloadCount int32
	var scanRPCCount int32

	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "1024")
			w.Header().Set("X-File-ModTime-Nano", "123456789")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			atomic.AddInt32(&getDownloadCount, 1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("download called"))
			return
		}
	})

	// 支持扫描接口的新版 Worker，但该日志文件在 Worker 上不存在，返回 404 并携带 X-Worker-Scan-Supported: true
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&scanRPCCount, 1)
		w.Header().Set("X-Worker-Scan-Supported", "true")
		http.Error(w, "日志文件不存在或为目录", http.StatusNotFound)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)

	user := &model.User{
		ID:          "u4",
		Username:    "dave",
		Role:        "admin",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(user)

	arc := &model.LogArchive{
		ID:              "arc-remote-notfound",
		Username:        "dave",
		ExtractPath:     "/data/extracted/arc-remote-notfound",
		StorageNodeID:   "worker-node-404",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)

	token := "token-" + user.Username
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-notfound&file_path=missing.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 验证：
	// 1. Worker 的 /scan-file 被调用
	if atomic.LoadInt32(&scanRPCCount) != 1 {
		t.Errorf("预期 Worker /scan-file 被调用 1 次，实际: %d", atomic.LoadInt32(&scanRPCCount))
	}
	// 2. 严禁回退下载！
	if atomic.LoadInt32(&getDownloadCount) != 0 {
		t.Errorf("支持扫描的 Worker 返回 404 绝不能回退下载，实际下载被调用: %d 次", atomic.LoadInt32(&getDownloadCount))
	}
	// 3. Manager 返回 404
	if w.Result().StatusCode != http.StatusNotFound {
		t.Errorf("预期返回 404，实际: %d", w.Result().StatusCode)
	}
}

func TestManager_RemoteWorkerScan_NetworkError502_DoesNotFallback(t *testing.T) {
	// Worker 监听端口后立刻关闭，制造连接失败 (502)
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)
	mockWorker.Close() // 立即关闭模拟连接失败

	tmpDir, err := os.MkdirTemp("", "mgr_scan_neterr_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token-xyz"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)

	user := &model.User{
		ID:          "u5",
		Username:    "eve",
		Role:        "admin",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(user)

	arc := &model.LogArchive{
		ID:              "arc-remote-neterr",
		Username:        "eve",
		ExtractPath:     "/data/extracted/arc-remote-neterr",
		StorageNodeID:   "worker-node-neterr",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)

	token := "token-" + user.Username
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-neterr&file_path=neterr.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 预期返回 502 Bad Gateway
	if w.Result().StatusCode != http.StatusBadGateway {
		t.Errorf("网络传输错误预期返回 502 Bad Gateway，实际: %d", w.Result().StatusCode)
	}
}

func TestManager_LocalFile_ExceedsMaxInputBytes_Returns413(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "mgr_local_maxinput_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token-xyz"
	cfg.SingleFileAI = (&model.SingleFileAILimits{
		MaxInputBytes: 1024, // 限制 1KB
	}).Normalize()

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)

	user := &model.User{
		ID:          "u6",
		Username:    "frank",
		Role:        "admin",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(user)

	extractDir := filepath.Join(tmpDir, "extracted", "arc-local-big")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}
	// 写入 5KB 大小的日志，超过 1KB
	bigLog := filepath.Join(extractDir, "huge.log")
	if err := os.WriteFile(bigLog, bytes.Repeat([]byte("2026-09-28 10:00:00 [ERROR] huge log line\n"), 150), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	arc := &model.LogArchive{
		ID:            "arc-local-big",
		Username:      "frank",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary", // 本地
	}
	_ = st.SaveArchive(arc)

	token := "token-" + user.Username
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-local-big&file_path=huge.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 预期返回 413 Request Entity Too Large
	if w.Result().StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("本地文件超限预期返回 413，实际: %d", w.Result().StatusCode)
	}
}

func TestManager_RemoteWorkerScan_UnknownHeadOversizedWorkerFile_Returns413(t *testing.T) {
	var getDownloadCount int32
	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			// HEAD 阶段未知大小 (例如旧格式或未提供大小响应头)
			w.WriteHeader(http.StatusOK)
			return
		}
		atomic.AddInt32(&getDownloadCount, 1)
		w.WriteHeader(http.StatusOK)
	})

	// Worker 扫描返回 FileSize=5000，超过 Manager 设置的 1000
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Worker-Scan-Supported", "true")
		resp := model.WorkerScanFileResponse{
			Stats: &model.SingleFileAIScanStats{
				FilePath:    "oversized.log",
				FileVersion: "5000_12345",
			},
			Events:      []model.SingleFileEvent{},
			FileVersion: "5000_12345",
			FileSize:    5000, // 超过 Manager limits.MaxInputBytes (1000)
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()
	srv.cfg.SingleFileAI.MaxInputBytes = 1000
	srv.admissionCtrl = NewSingleFileAdmissionController(srv.cfg.SingleFileAI)

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)
	user := &model.User{ID: "u7", Username: "grace", Role: "admin", Status: "active", Permissions: []string{model.PermArchiveView}}
	_ = st.SaveUser(user)
	arc := &model.LogArchive{
		ID:              "arc-remote-oversized",
		Username:        "grace",
		ExtractPath:     "/data/extracted/arc-remote-oversized",
		StorageNodeID:   "worker-node-over",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)
	token := "token-grace"
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-oversized&file_path=oversized.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 必须返回 413，且绝对不发起 GET 下载回退！
	if w.Result().StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("未知 HEAD 但 Worker 返回文件超限预期 413，实际: %d", w.Result().StatusCode)
	}
	if atomic.LoadInt32(&getDownloadCount) != 0 {
		t.Errorf("超限情况下绝不可回退 GET 下载，实际被调用: %d 次", atomic.LoadInt32(&getDownloadCount))
	}
}

func TestManager_RemoteWorkerScan_ValidJSONWithOversizedGarbage_Returns502(t *testing.T) {
	var getDownloadCount int32
	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "100")
			w.Header().Set("X-File-ModTime-Nano", "123")
			w.WriteHeader(http.StatusOK)
			return
		}
		atomic.AddInt32(&getDownloadCount, 1)
	})

	// 返回合法 JSON 前缀紧跟额外垃圾数据
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Worker-Scan-Supported", "true")
		resp := model.WorkerScanFileResponse{
			Stats: &model.SingleFileAIScanStats{
				FilePath:    "corrupt.log",
				FileVersion: "100_123",
			},
			Events:      []model.SingleFileEvent{},
			FileVersion: "100_123",
			FileSize:    100,
		}
		b, _ := json.Marshal(resp)
		// 紧随非法尾部垃圾数据
		b = append(b, []byte("  EXTRA_CORRUPTED_GARBAGE_BYTES_TRAILING...")...)
		_, _ = w.Write(b)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)
	user := &model.User{ID: "u8", Username: "heidi", Role: "admin", Status: "active", Permissions: []string{model.PermArchiveView}}
	_ = st.SaveUser(user)
	arc := &model.LogArchive{
		ID:              "arc-remote-garbage",
		Username:        "heidi",
		ExtractPath:     "/data/extracted/arc-remote-garbage",
		StorageNodeID:   "worker-node-garbage",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)
	token := "token-heidi"
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-remote-garbage&file_path=corrupt.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 严禁静默忽略垃圾数据或回退下载，必须返回 502 Bad Gateway
	if w.Result().StatusCode != http.StatusBadGateway {
		t.Errorf("合法前缀加超限尾部垃圾预期返回 502，实际: %d", w.Result().StatusCode)
	}
	if atomic.LoadInt32(&getDownloadCount) != 0 {
		t.Errorf("响应格式损坏绝不可静默回退 GET 下载，实际被调用: %d 次", atomic.LoadInt32(&getDownloadCount))
	}
}

func TestManager_RemoteWorkerScan_MalformedClosingSuffix_Returns502(t *testing.T) {
	var getDownloadCount int32
	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "100")
			w.Header().Set("X-File-ModTime-Nano", "123")
			w.WriteHeader(http.StatusOK)
			return
		}
		atomic.AddInt32(&getDownloadCount, 1)
	})

	// 返回合法 JSON 对象后带格式损坏的闭合后缀 (如额外的 ']' 或 '}')
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Worker-Scan-Supported", "true")
		resp := model.WorkerScanFileResponse{
			Stats: &model.SingleFileAIScanStats{
				FilePath:    "suffix.log",
				FileVersion: "100_123",
			},
			Events:      []model.SingleFileEvent{},
			FileVersion: "100_123",
			FileSize:    100,
		}
		b, _ := json.Marshal(resp)
		// 追加非法的闭合符号后缀
		b = append(b, []byte(" ]")...)
		_, _ = w.Write(b)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)
	user := &model.User{ID: "u_suffix", Username: "suffix_user", Role: "admin", Status: "active", Permissions: []string{model.PermArchiveView}}
	_ = st.SaveUser(user)
	arc := &model.LogArchive{
		ID:              "arc-suffix",
		Username:        user.Username,
		ExtractPath:     "/data/extracted/arc-suffix",
		StorageNodeID:   "worker-suffix",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)
	token := "token-suffix"
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-suffix&file_path=suffix.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 第二次 Decode 检测到非法后缀符号，必须返回 502 Bad Gateway
	if w.Result().StatusCode != http.StatusBadGateway {
		t.Errorf("损坏的闭合后缀预期返回 502，实际: %d", w.Result().StatusCode)
	}
	if atomic.LoadInt32(&getDownloadCount) != 0 {
		t.Errorf("格式损坏绝不可静默回退 GET 下载，实际被调用: %d 次", atomic.LoadInt32(&getDownloadCount))
	}
}

func TestManager_RemoteWorkerScan_ZeroByteFile_Accepted(t *testing.T) {
	workerMux := http.NewServeMux()
	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "0")
			w.Header().Set("X-File-ModTime-Nano", "123")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "bad method", http.StatusMethodNotAllowed)
	})

	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Worker-Scan-Supported", "true")
		resp := model.WorkerScanFileResponse{
			Stats: &model.SingleFileAIScanStats{
				FilePath:    "empty.log",
				FileVersion: "0_123",
				TotalLines:  0,
			},
			Events:      []model.SingleFileEvent{},
			FileVersion: "0_123",
			FileSize:    0, // 0 字节合法大小
		}
		b, _ := json.Marshal(resp)
		_, _ = w.Write(b)
	})

	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()

	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)
	user := &model.User{ID: "u_zero", Username: "zero_user", Role: "admin", Status: "active", Permissions: []string{model.PermArchiveView}}
	_ = st.SaveUser(user)
	arc := &model.LogArchive{
		ID:              "arc-zero",
		Username:        user.Username,
		ExtractPath:     "/data/extracted/arc-zero",
		StorageNodeID:   "worker-zero",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)
	token := "token-zero"
	srv.sessions.Store(token, user.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-zero&file_path=empty.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	// 0 字节日志文件不得报 413 或 502，应正常建立 SSE 流 (返回 200 OK)
	if w.Result().StatusCode != http.StatusOK {
		t.Errorf("0 字节日志文件预期返回 200 OK，实际: %d", w.Result().StatusCode)
	}
}

func TestManager_RemoteWorkerScan_ServerShutdownStopsAndReleases(t *testing.T) {
	workerMux := http.NewServeMux()
	srv, st, mockWorker, cleanup := setupTestManagerWithMockWorker(t, workerMux)
	defer cleanup()
	wHost, wPort := parseMockWorkerHostPort(t, mockWorker.URL)

	user := &model.User{ID: "u9", Username: "ivan", Role: "admin", Status: "active", Permissions: []string{model.PermArchiveView}}
	_ = st.SaveUser(user)
	token := "token-ivan"
	srv.sessions.Store(token, user.Username)

	// 1. 服务关闭前 Context 预先取消：直接拦截返回 503，不获取槽位
	srv.serverCancel() // 主动关闭服务器 Context

	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=nonexistent&file_path=test.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	if w.Result().StatusCode != http.StatusServiceUnavailable {
		t.Errorf("服务器关闭后发起请求预期返回 503，实际: %d", w.Result().StatusCode)
	}

	global, queued := srv.getAdmissionController().ActiveStats()
	if global != 0 || queued != 0 {
		t.Errorf("服务器关闭拒绝后计数器泄漏: global=%d, queued=%d", global, queued)
	}

	// 2. 活跃推演中服务器关闭：联动停止推演并安全释放槽位 (Contract 2)
	srvActiveCtx, cancelActiveSrv := context.WithCancel(context.Background())
	srv.serverCtx = srvActiveCtx
	srv.serverCancel = cancelActiveSrv

	workerMux.HandleFunc("/api/worker/storage/download-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-File-Size", "1024")
			w.Header().Set("X-File-ModTime-Nano", "123456789")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "bad method", http.StatusMethodNotAllowed)
	})

	abortScan := make(chan struct{})
	scanStarted := make(chan struct{})
	workerMux.HandleFunc("/api/worker/storage/scan-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Worker-Scan-Supported", "true")
		close(scanStarted)
		// 挂起等待外部主动关闭服务器 Context
		select {
		case <-abortScan:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		w.WriteHeader(http.StatusGatewayTimeout)
	})

	arc := &model.LogArchive{
		ID:              "arc-active-shutdown",
		Username:        user.Username,
		ExtractPath:     "/data/extract",
		StorageNodeID:   "worker-shutdown",
		StorageNodeIP:   wHost,
		StorageNodePort: wPort,
	}
	_ = st.SaveArchive(arc)

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		req2 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id=arc-active-shutdown&file_path=active.log", nil)
		req2.Header.Set("Authorization", "Bearer "+token)
		w2 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w2, req2)
	}()

	select {
	case <-scanStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("等待 Worker 扫描启动超时")
	}

	// 此时任务处于活跃执行态，全局租约已被占有
	globalActive, _ := srv.getAdmissionController().ActiveStats()
	if globalActive != 1 {
		t.Errorf("预期活跃任务数为 1，实际: %d", globalActive)
	}

	// 触发服务器停机，联动取消推演 Context 并解除 mock worker 阻塞
	srv.serverCancel()
	close(abortScan)

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("服务停机后未能及时中断 handleAISingleFileStream")
	}

	// 验证停机后租约被安全释放，活跃槽位归零
	globalFinal, queuedFinal := srv.getAdmissionController().ActiveStats()
	if globalFinal != 0 || queuedFinal != 0 {
		t.Errorf("服务停机中断后槽位未能完全释放: global=%d, queued=%d", globalFinal, queuedFinal)
	}
}


