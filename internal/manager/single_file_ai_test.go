package manager

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAISingleFileStream_Integration(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解包目录失败: %v", err)
	}

	// 1. 创建测试单日志文件: ceph-osd.0.log
	logFileRel := "ceph-osd.0.log"
	logFileFull := filepath.Join(extractDir, logFileRel)
	logLines := []string{
		"[2026-09-27 01:00:00] INFO: normal cluster heartbeat ok",
		"[2026-09-27 01:00:01] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.5 after 3s",
		"[2026-09-27 01:00:02] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.6 after 3s",
		"[2026-09-27 01:00:03] INFO: re-established connection",
		"[2026-09-27 01:00:10] WARN: slow IO detected on disk /dev/sdb1: latency 1250ms exceeds threshold",
		"[2026-09-27 01:00:11] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:12] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:13] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:14] CRITICAL: quorum replica lost on peer osd.0",
	}
	if err := os.WriteFile(logFileFull, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "mock",
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 创建测试管理员用户与归档包
	adminToken := "test-single-file-ai-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})

	archiveID := "arc_single_file_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "ceph_cluster.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 2. 添加针对 ceph-osd.0.log 的白名单误报规则
	_ = st.SaveAINoiseRules([]model.AINoiseRule{
		{
			ID:              "noise-probe-1",
			Pattern:         "benign heartbeat ping timeout",
			MatchType:       "contains",
			FilePathPattern: "ceph-osd.0.log",
			Reason:          "探针常规微抖动，已知无害",
			Enabled:         true,
		},
	})
	_ = srv.aiSvc.ReloadKnowledge()

	// 3. 正常测试 GET /api/reports/ai-stream-file
	reqURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=" + logFileRel + "&token=" + adminToken
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/reports/ai-stream-file failed: code=%d, body=%s", w.Code, w.Body.String())
	}

	bodyStr := w.Body.String()

	// 验证 SSE 响应头
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Errorf("Content-Type = %s, expected text/event-stream", w.Header().Get("Content-Type"))
	}

	// 验证 SSE 事件中包含 start, stats, chunk, done
	if !strings.Contains(bodyStr, `"type":"start"`) {
		t.Errorf("SSE 输出缺少 start 帧")
	}
	if !strings.Contains(bodyStr, `"type":"stats"`) {
		t.Errorf("SSE 输出缺少 stats 战报帧")
	}
	if !strings.Contains(bodyStr, `"suppressed_noises":2`) {
		t.Errorf("SSE stats 战报未能正确统计过滤 2 条白名单误报: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"type":"chunk"`) {
		t.Errorf("SSE 输出缺少 chunk 流式帧")
	}
	if !strings.Contains(bodyStr, `"type":"done"`) {
		t.Errorf("SSE 输出缺少 done 帧")
	}

	// 4. 测试路径穿越防御：针对非法路径（如 ../../passwd）
	badReqURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=../../etc/passwd&token=" + adminToken
	badReq := httptest.NewRequest(http.MethodGet, badReqURL, nil)
	badW := httptest.NewRecorder()
	srv.handleAISingleFileStream(badW, badReq)
	if badW.Code != http.StatusBadRequest && badW.Code != http.StatusForbidden {
		t.Errorf("路径穿越攻击未被拦截: code=%d", badW.Code)
	}

	// 5. 测试不存在的文件
	nonExistURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=not_exist.log&token=" + adminToken
	neReq := httptest.NewRequest(http.MethodGet, nonExistURL, nil)
	neW := httptest.NewRecorder()
	srv.handleAISingleFileStream(neW, neReq)
	if neW.Code != http.StatusNotFound {
		t.Errorf("不存在的文件未返回 404: code=%d", neW.Code)
	}
}

func TestAISingleFileStream_RemoteWorker(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_worker_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	mockLogContent := "[2026-09-28 01:00:00] ERROR: Disk read fail on /dev/nvme0n1\n[2026-09-28 01:00:01] WARN: Re-trying block sync\n"

	// 启动模拟远程 Worker 服务
	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/storage/download-file" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Cluster-Token") != "test-cluster-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		path := r.URL.Query().Get("path")
		if path == "not_found.log" {
			http.Error(w, "file not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(mockLogContent))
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
		Provider: "mock",
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-remote-worker-ai-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})

	archiveID := "arc_remote_worker_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:              archiveID,
		Filename:        "remote_node_logs.tar.gz",
		ExtractPath:     "/remote/worker/extracted/arc_remote_worker_test", // 本地不存在该路径
		StorageNodeID:   "worker-01",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		Status:          "ready",
	})

	// 1. 测试成功拉取远程 Worker 日志并完成流式 AI 分析
	reqURL := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("ceph/osd.0.log"), adminToken)
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("远程 Worker 单文件 AI 预期 200 OK，实际: %d, body: %s", w.Code, w.Body.String())
	}

	bodyStr := w.Body.String()
	if !strings.Contains(bodyStr, `"type":"start"`) || !strings.Contains(bodyStr, `"type":"done"`) {
		t.Errorf("远程 Worker 单文件 AI 输出不完整: %s", bodyStr)
	}

	// 2. 测试 Worker 上不存在的文件
	reqURL404 := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("not_found.log"), adminToken)
	req404 := httptest.NewRequest(http.MethodGet, reqURL404, nil)
	w404 := httptest.NewRecorder()

	srv.handleAISingleFileStream(w404, req404)
	if w404.Code != http.StatusNotFound {
		t.Fatalf("远程 Worker 不存在文件预期 404，实际: %d, body: %s", w404.Code, w404.Body.String())
	}
}

func TestAISingleFileStream_PathResolution(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_path_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	wrapperDir := filepath.Join(extractDir, "nested-bundle")
	if err := os.MkdirAll(wrapperDir, 0755); err != nil {
		t.Fatalf("创建解包目录失败: %v", err)
	}

	// 在 wrapperDir 下放置日志文件
	logFileFull := filepath.Join(wrapperDir, "service.log")
	if err := os.WriteFile(logFileFull, []byte("[2026-09-28 01:00:00] ERROR: DB pool exhausted\n"), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "mock",
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-path-res-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})

	archiveID := "arc_path_res_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "service_bundle.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 1. 测试前导斜杠 `/nested-bundle/service.log`
	req1 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path=/nested-bundle/service.log&token="+adminToken, nil)
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w1, req1)
	if w1.Code != http.StatusOK {
		t.Errorf("前导斜杠路径预期 200 OK，实际: %d, body: %s", w1.Code, w1.Body.String())
	}

	// 2. 测试单层 wrapper 穿透：请求 `service.log` 自动穿透到 `nested-bundle/service.log`
	req2 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path=service.log&token="+adminToken, nil)
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w2, req2)
	if w2.Code != http.StatusOK {
		t.Errorf("单层包裹目录穿透预期 200 OK，实际: %d, body: %s", w2.Code, w2.Body.String())
	}
}

