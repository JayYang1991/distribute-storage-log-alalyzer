package manager

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
