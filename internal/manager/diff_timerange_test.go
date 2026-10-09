package manager

import (
	"bytes"
	"encoding/json"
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

func TestDetectFileTimeRange(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "detect_timerange_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	testLog := filepath.Join(tmpDir, "service.log")
	content := "2026-09-15 08:00:00 [INFO] system initialized\n" +
		"2026-09-15 09:30:00 [INFO] heartbeat normal\n" +
		"2026-09-15 11:45:30 [INFO] scheduled backup\n" +
		"2026-09-15 16:20:00 [WARN] slow disk query\n" +
		"2026-09-15 18:00:00 [INFO] system shutdown\n"
	if err := os.WriteFile(testLog, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	startStr, endStr, err := DetectFileTimeRange(testLog)
	if err != nil {
		t.Fatalf("DetectFileTimeRange failed: %v", err)
	}
	if startStr != "2026-09-15 08:00:00" {
		t.Errorf("expected start time 2026-09-15 08:00:00, got: %s", startStr)
	}
	if endStr != "2026-09-15 18:00:00" {
		t.Errorf("expected end time 2026-09-15 18:00:00, got: %s", endStr)
	}

	// 测试带前置 Banner、级别前缀、逗号毫秒与 JSON 格式日志
	complexLog := filepath.Join(tmpDir, "complex.log")
	complexContent := "=== Service Boot Banner: No Timestamp ===\n" +
		"# Config loaded from /etc/storage.conf\n" +
		"[INFO] 2026-09-20 10:15:30.500 [worker-1] service started\n" +
		"{\"time\":\"2026-09-20T11:20:00Z\",\"level\":\"info\",\"msg\":\"heartbeat ok\"}\n" +
		"2026-09-20 12:45:00,123 [thread-main] storage pool synced\n" +
		"[ERROR] 2026-09-20 14:00:00,999 connection timeout\n" +
		"Traceback (most recent call last):\n" +
		"  File \"main.py\", line 10, in <module>\n"
	if err := os.WriteFile(complexLog, []byte(complexContent), 0644); err != nil {
		t.Fatalf("failed to write complex log: %v", err)
	}
	cStart, cEnd, err := DetectFileTimeRange(complexLog)
	if err != nil {
		t.Fatalf("DetectFileTimeRange for complexLog failed: %v", err)
	}
	if cStart != "2026-09-20 10:15:30" {
		t.Errorf("expected start time 2026-09-20 10:15:30, got: %s", cStart)
	}
	if cEnd != "2026-09-20 14:00:00" {
		t.Errorf("expected end time 2026-09-20 14:00:00, got: %s", cEnd)
	}
}

func TestCompareFileTimeRanges_Core(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_timerange_core_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	extractDir := filepath.Join(tmpDir, "extracted")
	_ = os.MkdirAll(extractDir, 0755)

	// 构造同一日志文件 app.log
	// 基准时间段 (08:00:00 ~ 10:00:00): 正常请求，无报错
	// 过渡期 (11:00:00 ~ 12:00:00)
	// 待测时间段 (14:00:00 ~ 16:00:00): 突发致命故障和独有模式
	logContent := "" +
		// 区间 A (08:00 ~ 10:00) 4 行
		"2026-09-15 08:00:00 [INFO] service startup success on port 8080\n" +
		"2026-09-15 08:30:00 [INFO] handling user request id=1001\n" +
		"2026-09-15 09:00:00 [INFO] handling user request id=1002\n" +
		"2026-09-15 09:30:00 [INFO] periodic cache flush ok\n" +
		// 过渡时间段 (11:00 ~ 12:00) 2 行
		"2026-09-15 11:00:00 [INFO] background task started\n" +
		"2026-09-15 11:30:00 [INFO] background task completed\n" +
		// 区间 B (14:00 ~ 16:00) 4 行 (含有 14:00~16:00 的突发错误)
		"2026-09-15 14:00:00 [ERROR] disk_sector_corrupt at lba 0x1000\n" +
		"2026-09-15 14:15:00 [ERROR] disk_sector_corrupt at lba 0x2000\n" +
		"2026-09-15 14:30:00 [FATAL] OOM killer invoked: process osd killed\n" +
		"2026-09-15 15:00:00 [INFO] handling user request id=2001\n"

	logPath := filepath.Join(extractDir, "cluster", "osd.log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0755)
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write log: %v", err)
	}

	arc := &model.LogArchive{
		ID:          "arc_time_diff_01",
		Filename:    "ceph_cluster.tar.gz",
		Username:    "admin",
		ExtractPath: extractDir,
	}
	_ = s.SaveArchive(arc)

	// 记录诊断报告
	_ = s.SaveReport(&model.DiagnosisReport{
		ArchiveID:   "arc_time_diff_01",
		TotalEvents: 2,
		SeveritySummary: map[string]int{
			"FATAL": 1,
			"INFO":  1,
		},
		Events: []model.DiagnosisEvent{
			{
				RuleName:       "Normal Startup",
				Severity:       model.SeverityInfo,
				FilePath:       "cluster/osd.log",
				LineNumber:     1,
				Timestamp:      "2026-09-15 08:00:00",
				MatchedContent: "service startup success on port 8080",
			},
			{
				RuleName:       "OOM Killer",
				Severity:       model.SeverityFatal,
				FilePath:       "cluster/osd.log",
				LineNumber:     9,
				Timestamp:      "2026-09-15 14:30:00",
				MatchedContent: "OOM killer invoked: process osd killed",
			},
		},
	})

	// 执行时间段差分对比 (指定纳入 INFO, ERROR, FATAL 级别验证全链路诊断事件与模式挖掘)
	report, err := srv.CompareFileTimeRangesWithOptions(
		"arc_time_diff_01",
		"cluster/osd.log",
		"2026-09-15 08:00:00",
		"2026-09-15 10:00:00",
		"2026-09-15 14:00:00",
		"2026-09-15 16:00:00",
		[]string{"INFO", "ERROR", "FATAL"},
	)
	if err != nil {
		t.Fatalf("CompareFileTimeRangesWithOptions failed: %v", err)
	}

	// 验证模式与基础信息
	if report.ScopeType != "time_range" {
		t.Errorf("expected scope_type time_range, got: %s", report.ScopeType)
	}
	if report.FilePath != "cluster/osd.log" {
		t.Errorf("expected file_path cluster/osd.log, got: %s", report.FilePath)
	}

	// 验证行数对比: 区间 A 4 行, 区间 B 4 行
	if report.TotalLinesA != 4 {
		t.Errorf("expected 4 lines in window A, got: %d", report.TotalLinesA)
	}
	if report.TotalLinesB != 4 {
		t.Errorf("expected 4 lines in window B, got: %d", report.TotalLinesB)
	}

	// 验证事件对比: A 包含 Normal Startup (INFO), B 包含 OOM Killer (FATAL)
	if report.TotalEventsA != 1 {
		t.Errorf("expected 1 event in A, got: %d", report.TotalEventsA)
	}
	if report.TotalEventsB != 1 {
		t.Errorf("expected 1 event in B, got: %d", report.TotalEventsB)
	}
	if len(report.NewFatalEvents) != 1 || report.NewFatalEvents[0].RuleName != "OOM Killer" {
		t.Errorf("expected 1 new fatal event 'OOM Killer', got: %v", report.NewFatalEvents)
	}

	// 验证 Drain 异质突发模式挖掘: disk_sector_corrupt 仅在 B 出现且频次 >= 2
	foundCorruptPattern := false
	for _, tpl := range report.NewTemplates {
		if strings.Contains(tpl.Pattern, "disk_sector_corrupt") {
			foundCorruptPattern = true
			if tpl.SampleFile != "cluster/osd.log" {
				t.Errorf("expected template sample file cluster/osd.log, got: %s", tpl.SampleFile)
			}
			break
		}
	}
	if !foundCorruptPattern {
		t.Errorf("expected NewTemplates to contain 'disk_sector_corrupt' pattern, got: %+v", report.NewTemplates)
	}

	// 验证诊断报告总结文本
	if !strings.Contains(report.SummaryText, "cluster/osd.log") || !strings.Contains(report.SummaryText, "FATAL") {
		t.Errorf("SummaryText does not contain expected diagnosis: %s", report.SummaryText)
	}
	t.Logf("✔ 时间段差分对比核心逻辑验证通过！诊断总结:\n%s", report.SummaryText)
}

func TestCompareFileTimeRanges_API(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_timerange_api_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	extractDir := filepath.Join(tmpDir, "extracted")
	_ = os.MkdirAll(extractDir, 0755)

	logContent := "2026-09-15 01:00:00 [INFO] log 1\n2026-09-15 05:00:00 [ERROR] fail 2\n"
	logPath := filepath.Join(extractDir, "sys.log")
	_ = os.WriteFile(logPath, []byte(logContent), 0644)

	arc := &model.LogArchive{
		ID:          "arc_api_test",
		Filename:    "sys.tar.gz",
		Username:    "admin",
		ExtractPath: extractDir,
	}
	_ = s.SaveArchive(arc)

	adminUser := &model.User{
		Username:     "admin",
		PasswordHash: "password",
		Role:         model.RoleAdmin,
	}
	_ = s.SaveUser(adminUser)

	testToken := "test-session-diff-timerange"
	srv.sessions.Store(testToken, adminUser.Username)

	// 1. 测试探测接口 GET /api/archives/{id}/file-timerange?file=sys.log
	wRange := httptest.NewRecorder()
	rRange := httptest.NewRequest(http.MethodGet, "/api/archives/arc_api_test/file-timerange?file=sys.log", nil)
	rRange.Header.Set("Authorization", "Bearer "+testToken)
	srv.handleArchiveItem(wRange, rRange)
	if wRange.Code != http.StatusOK {
		t.Fatalf("GET file-timerange returned code %d: %s", wRange.Code, wRange.Body.String())
	}
	var rangeResp map[string]string
	_ = json.Unmarshal(wRange.Body.Bytes(), &rangeResp)
	if rangeResp["start_time"] != "2026-09-15 01:00:00" || rangeResp["end_time"] != "2026-09-15 05:00:00" {
		t.Errorf("unexpected file-timerange resp: %+v", rangeResp)
	}

	// 2. 测试时间段差分对比 POST /api/analysis/diff
	payload := map[string]interface{}{
		"mode":         "timerange",
		"archive_id":   "arc_api_test",
		"file_path":    "sys.log",
		"start_time_a": "2026-09-15 00:00:00",
		"end_time_a":   "2026-09-15 02:00:00",
		"start_time_b": "2026-09-15 04:00:00",
		"end_time_b":   "2026-09-15 06:00:00",
	}
	bodyBytes, _ := json.Marshal(payload)
	wDiff := httptest.NewRecorder()
	rDiff := httptest.NewRequest(http.MethodPost, "/api/analysis/diff", bytes.NewReader(bodyBytes))
	rDiff.Header.Set("Authorization", "Bearer "+testToken)

	srv.handleAnalysisDiff(wDiff, rDiff)
	if wDiff.Code != http.StatusOK {
		t.Fatalf("POST /api/analysis/diff returned code %d: %s", wDiff.Code, wDiff.Body.String())
	}

	var report model.DiffReport
	if err := json.Unmarshal(wDiff.Body.Bytes(), &report); err != nil {
		t.Fatalf("failed to unmarshal diff report: %v", err)
	}
	if report.ScopeType != "time_range" || report.TotalLinesA != 1 || report.TotalLinesB != 1 {
		t.Errorf("diff report result unexpected: %+v", report)
	}

	// 3. 测试错误处理: 非法路径穿越
	badPayload := map[string]interface{}{
		"mode":         "timerange",
		"archive_id":   "arc_api_test",
		"file_path":    "../../etc/shadow",
		"start_time_a": "2026-09-15 00:00:00",
		"start_time_b": "2026-09-15 04:00:00",
	}
	badBytes, _ := json.Marshal(badPayload)
	wBad := httptest.NewRecorder()
	rBad := httptest.NewRequest(http.MethodPost, "/api/analysis/diff", bytes.NewReader(badBytes))
	rBad.Header.Set("Authorization", "Bearer "+testToken)
	srv.handleAnalysisDiff(wBad, rBad)
	if wBad.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for path traversal, got %d", wBad.Code)
	}

	// 4. 测试时间倒置拦截
	invertedPayload := map[string]interface{}{
		"mode":         "timerange",
		"archive_id":   "arc_api_test",
		"file_path":    "sys.log",
		"start_time_a": "2026-09-15 10:00:00",
		"end_time_a":   "2026-09-15 08:00:00", // 倒置
		"start_time_b": "2026-09-15 12:00:00",
		"end_time_b":   "2026-09-15 14:00:00",
	}
	invBytes, _ := json.Marshal(invertedPayload)
	wInv := httptest.NewRecorder()
	rInv := httptest.NewRequest(http.MethodPost, "/api/analysis/diff", bytes.NewReader(invBytes))
	rInv.Header.Set("Authorization", "Bearer "+testToken)
	srv.handleAnalysisDiff(wInv, rInv)
	if wInv.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for inverted time range, got %d", wInv.Code)
	}

	// 5. 测试远程 Worker 节点存储感知与单文件时间段差分
	mockLogContent := "2026-09-15 08:00:00 [INFO] remote worker service init\n2026-09-15 14:30:00 [ERR] remote worker critical disk fail\n"
	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/download-file") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(mockLogContent))
			return
		}
		http.NotFound(w, r)
	}))
	defer workerServer.Close()

	wURL, _ := url.Parse(workerServer.URL)
	wPort, _ := strconv.Atoi(wURL.Port())

	_ = s.SaveArchive(&model.LogArchive{
		ID:              "arc_remote_diff_test",
		Filename:        "remote_bundle.tar.gz",
		Username:        "admin",
		ExtractPath:     "/non/existent/remote/path",
		StorageNodeID:   "worker-99",
		StorageNodeIP:   wURL.Hostname(),
		StorageNodePort: wPort,
	})

	remotePayload := map[string]interface{}{
		"mode":         "timerange",
		"archive_id":   "arc_remote_diff_test",
		"file_path":    "worker/service.log",
		"start_time_a": "2026-09-15 07:00:00",
		"end_time_a":   "2026-09-15 09:00:00",
		"start_time_b": "2026-09-15 14:00:00",
		"end_time_b":   "2026-09-15 15:00:00",
	}
	remBytes, _ := json.Marshal(remotePayload)
	wRem := httptest.NewRecorder()
	rRem := httptest.NewRequest(http.MethodPost, "/api/analysis/diff", bytes.NewReader(remBytes))
	rRem.Header.Set("Authorization", "Bearer "+testToken)
	srv.handleAnalysisDiff(wRem, rRem)
	if wRem.Code != http.StatusOK {
		t.Fatalf("远程 Worker 日志单文件时间段差分对比预期 200 OK, 实际: %d, body: %s", wRem.Code, wRem.Body.String())
	}
	var remReport model.DiffReport
	_ = json.Unmarshal(wRem.Body.Bytes(), &remReport)
	if remReport.TotalLinesA != 1 || remReport.TotalLinesB != 1 {
		t.Errorf("远程日志差分结果不符合预期: %+v", remReport)
	}

	t.Logf("✔ 时间段差分对比 API 端到端测试与异常防御校验全部通过！")
}
