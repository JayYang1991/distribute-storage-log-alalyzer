package manager

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestAISingleFileStream_RemoteWorkerOptimization 验证远程 Worker HEAD 探测、免传输命中与旧 Worker 回退
func TestAISingleFileStream_RemoteWorkerOptimization(t *testing.T) {
	tmpDir := t.TempDir()

	mockLogContent := "[2026-09-28 01:00:00] ERROR: Disk read fail on /dev/nvme0n1\n[2026-09-28 01:00:01] WARN: Re-trying block sync\n"
	var headRequests int32
	var getRequests int32
	var currentModTimeNano int64 = 1727485200000000000 // 初始纳秒修改时间
	isOldWorker := false

	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Cluster-Token") != "test-cluster-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		// 老版本 Worker 明确不提供 /scan-file 接口 (无 X-Worker-Scan-Supported 响应头)，触发降级回退
		if r.URL.Path == "/api/worker/storage/scan-file" {
			http.NotFound(w, r)
			return
		}

		if isOldWorker {
			// 旧 Worker 不支持 HEAD，或无 X-File-ModTime-Nano
			if r.Method == http.MethodHead {
				http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
				return
			}
			atomic.AddInt32(&getRequests, 1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(mockLogContent))
			return
		}

		w.Header().Set("X-File-Size", strconv.Itoa(len(mockLogContent)))
		modNano := atomic.LoadInt64(&currentModTimeNano)
		w.Header().Set("X-File-ModTime-Nano", strconv.FormatInt(modNano, 10))
		w.Header().Set("X-File-Version", fmt.Sprintf("%d-%d", len(mockLogContent), modNano))

		if r.Method == http.MethodHead {
			atomic.AddInt32(&headRequests, 1)
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Method == http.MethodGet {
			atomic.AddInt32(&getRequests, 1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(mockLogContent))
			return
		}
	}))
	defer workerServer.Close()

	workerURL, _ := url.Parse(workerServer.URL)
	workerHost := workerURL.Hostname()
	workerPort, _ := strconv.Atoi(workerURL.Port())

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"流式推演中: 磁盘故障已分析\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLMServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token"
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-remote-opt-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_remote_opt_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:              archiveID,
		Filename:        "remote_node_logs.tar.gz",
		ExtractPath:     "/remote/worker/extracted/arc_remote_opt_test",
		StorageNodeID:   "worker-01",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		Status:          "ready",
	})

	// 1. 第一次请求：无缓存，发生 1 次 HEAD 探测 + 1 次 GET 下载
	reqURL := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("osd.0.log"), adminToken)
	req1 := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w1, req1)

	if w1.Code != http.StatusOK {
		t.Fatalf("第一次请求失败: code=%d, body=%s", w1.Code, w1.Body.String())
	}

	if h1 := atomic.LoadInt32(&headRequests); h1 != 1 {
		t.Errorf("第一次请求预期 1 次 HEAD，实际: %d", h1)
	}
	if g1 := atomic.LoadInt32(&getRequests); g1 != 1 {
		t.Errorf("第一次请求预期 1 次 GET 下载，实际: %d", g1)
	}

	// 2. 第二次请求：命中推理缓存，再发生 1 次 HEAD 探测，但绝对不发起 GET 下载！
	req2 := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("第二次请求失败: code=%d, body=%s", w2.Code, w2.Body.String())
	}

	if h2 := atomic.LoadInt32(&headRequests); h2 != 2 {
		t.Errorf("第二次请求预期累计 2 次 HEAD，实际: %d", h2)
	}
	if g2 := atomic.LoadInt32(&getRequests); g2 != 1 {
		t.Fatalf("第二次请求命中缓存时，预期 GET 下载次数仍为 1 (完全跳过文件传输)，实际发生下载: %d", g2)
	}
	if !strings.Contains(w2.Body.String(), `"from_cache":true`) {
		t.Errorf("第二次请求预期输出 from_cache: true")
	}

	// 3. 源文件发生修改 (修改修改时间)，发起第三次请求：缓存失效，必须重新触发 GET 下载
	atomic.StoreInt64(&currentModTimeNano, 1727485300000000000)
	req3 := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w3 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w3, req3)

	if w3.Code != http.StatusOK {
		t.Fatalf("源文件修改后请求失败: code=%d", w3.Code)
	}
	if g3 := atomic.LoadInt32(&getRequests); g3 != 2 {
		t.Errorf("源文件修改后预期触发新下载，GET 累计应为 2，实际: %d", g3)
	}

	// 4. 旧 Worker 回退：不支持 HEAD，安全回退到 GET 下载 + 内容指纹
	isOldWorker = true
	reqURLOld := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("osd.old.log"), adminToken)
	reqOld := httptest.NewRequest(http.MethodGet, reqURLOld, nil)
	wOld := httptest.NewRecorder()
	srv.handleAISingleFileStream(wOld, reqOld)

	if wOld.Code != http.StatusOK {
		t.Fatalf("旧 Worker 回退预期 200 OK，实际: %d, body: %s", wOld.Code, wOld.Body.String())
	}
	if !strings.Contains(wOld.Body.String(), `"type":"done"`) {
		t.Errorf("旧 Worker 回退未能顺利完成流式推演")
	}
}

// TestAISingleFileStream_InterruptedDownloadCleanup 验证远程下载中断时，临时文件被严格清理
func TestAISingleFileStream_InterruptedDownloadCleanup(t *testing.T) {
	tmpDir := t.TempDir()

	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		// 发送几字节后立即异常关闭，不发送剩余数据
		_, _ = w.Write([]byte("partial data..."))
		hj, ok := w.(http.Hijacker)
		if ok {
			conn, _, _ := hj.Hijack()
			conn.Close()
		}
	}))
	defer workerServer.Close()

	workerURL, _ := url.Parse(workerServer.URL)
	workerHost := workerURL.Hostname()
	workerPort, _ := strconv.Atoi(workerURL.Port())

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, _ := store.NewStore(cfg)
	defer st.Close()
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	archive := &model.LogArchive{
		ID:              "arc_interrupt",
		ExtractPath:     "/remote/extracted",
		StorageNodeID:   "worker-02",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
	}

	// 记录当前系统中所有的临时文件
	pattern := filepath.Join(os.TempDir(), "single_file_ai_*")
	beforeFiles, _ := filepath.Glob(pattern)

	// 调用 resolveSingleLogFile，预期因连接硬断发生错误
	_, _, cleanup, err := srv.resolveSingleLogFile(context.Background(), archive, "osd.crash.log")
	if err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatalf("expected error on interrupted connection")
	}

	// 验证未遗留任何新创建的临时文件
	afterFiles, _ := filepath.Glob(pattern)
	if len(afterFiles) > len(beforeFiles) {
		t.Errorf("temporary file leaked after interrupted download: before=%d, after=%d", len(beforeFiles), len(afterFiles))
	}
}

// TestAISingleFileStream_HeadGetMutationRejection 验证 HEAD 与 GET 阶段远程版本或大小发生突变时被主动拒绝 (TOCTOU / 缓存投毒防御)
func TestAISingleFileStream_HeadGetMutationRejection(t *testing.T) {
	tmpDir := t.TempDir()

	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Cluster-Token") != "test-cluster-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// 老版本 Worker 不支持 /scan-file
		if r.URL.Path == "/api/worker/storage/scan-file" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			// HEAD 阶段声称大小为 100 字节，时间戳为 1000
			w.Header().Set("X-File-Size", "100")
			w.Header().Set("X-File-ModTime-Nano", "1000")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet {
			// GET 阶段突变为 200 字节，时间戳为 2000 (模拟文件被追加/轮转)
			w.Header().Set("X-File-Size", "200")
			w.Header().Set("X-File-ModTime-Nano", "2000")
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(strings.Repeat("M", 200)))
			return
		}
	}))
	defer workerServer.Close()

	workerURL, _ := url.Parse(workerServer.URL)
	workerHost := workerURL.Hostname()
	workerPort, _ := strconv.Atoi(workerURL.Port())

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token"
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  "http://127.0.0.1:9999",
		Model:    "mock-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-mutation-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_mutation_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:              archiveID,
		Filename:        "remote_mutation.tar.gz",
		ExtractPath:     "/remote/extracted",
		StorageNodeID:   "worker-03",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		Status:          "ready",
	})

	reqURL := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("mutating.log"), adminToken)
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w := httptest.NewRecorder()
	srv.handleAISingleFileStream(w, req)

	// 验证请求被拒绝 (返回 500 且包含突变/变更拦截原因)
	if w.Code == http.StatusOK {
		t.Fatalf("expected request to be rejected due to HEAD/GET mutation, but got 200 OK")
	}
	body := w.Body.String()
	if !strings.Contains(body, "远程日志在下载期间发生变更") && !strings.Contains(body, "突变") {
		t.Errorf("expected mutation rejection error message, got: %s", body)
	}
}
