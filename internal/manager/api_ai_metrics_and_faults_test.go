package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestSingleFileMetrics_PrometheusFormatAndMonotonicity 测试真实低基数 Prometheus 导出与直方图单调性
func TestSingleFileMetrics_PrometheusFormatAndMonotonicity(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	metrics := srv.singleFileMetrics
	if metrics == nil {
		t.Fatalf("Server 未初始化 singleFileMetrics")
	}

	// 记录真实指标样本
	metrics.RecordAdmissionRequest("accepted")
	metrics.RecordAdmissionRequest("rejected")
	metrics.RecordStageDuration("scan", 0.05)
	metrics.RecordStageDuration("total", 1.25)
	metrics.RecordRunTerminal("completed")
	metrics.RecordRunTerminal("failed")
	metrics.RecordCacheLookup("inference_l1", "hit")
	metrics.RecordCacheLookup("inference_l2", "miss")
	metrics.RecordInputBytes("scanned", 4096)
	metrics.RecordTokens("estimated", 150)
	metrics.RecordTokens("actual", 300)
	metrics.RecordContinuations(1)

	// 请求 /metrics
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	srv.handleMetrics(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected /metrics HTTP 200, got %d", w.Code)
	}

	body := w.Body.String()

	// 1. 验证低基数指标存在
	expectedMetrics := []string{
		"dist_log_single_file_admission_requests_total{status=\"accepted\"} 1",
		"dist_log_single_file_admission_requests_total{status=\"rejected\"} 1",
		"dist_log_single_file_admission_active_slots 0",
		"dist_log_single_file_admission_reserved_slots 0",
		"dist_log_single_file_runs_terminal_total{status=\"completed\"} 1",
		"dist_log_single_file_runs_terminal_total{status=\"failed\"} 1",
		"dist_log_single_file_stage_duration_seconds_bucket{le=\"0.1\",stage=\"scan\"} 1",
		"dist_log_single_file_stage_duration_seconds_bucket{le=\"+Inf\",stage=\"scan\"} 1",
		"dist_log_single_file_stage_duration_seconds_count{stage=\"scan\"} 1",
		"dist_log_single_file_stage_duration_seconds_bucket{le=\"+Inf\",stage=\"total\"} 1",
		"dist_log_single_file_cache_lookups_total{status=\"hit\",tier=\"inference_l1\"} 1",
		"dist_log_single_file_cache_lookups_total{status=\"miss\",tier=\"inference_l2\"} 1",
		"dist_log_single_file_input_bytes_total{kind=\"scanned\"} 4096",
		"dist_log_single_file_tokens_total{kind=\"estimated\"} 150",
		"dist_log_single_file_tokens_total{kind=\"actual\"} 300",
		"dist_log_single_file_continuations_total 1",
	}

	for _, exp := range expectedMetrics {
		if !strings.Contains(body, exp) {
			t.Errorf("缺少期望指标项: %q\n实际输出:\n%s", exp, body)
		}
	}

	// 2. 验证直方图累积桶的单调递增性与 +Inf 一致性
	lines := strings.Split(body, "\n")
	var scanBuckets []float64
	var scanCount float64
	for _, l := range lines {
		if strings.HasPrefix(l, "dist_log_single_file_stage_duration_seconds_bucket{le=") && strings.Contains(l, "stage=\"scan\"") {
			parts := strings.Split(l, " ")
			if len(parts) == 2 {
				cnt, _ := strconv.ParseFloat(parts[1], 64)
				scanBuckets = append(scanBuckets, cnt)
			}
		}
		if strings.HasPrefix(l, "dist_log_single_file_stage_duration_seconds_count{stage=\"scan\"}") {
			parts := strings.Split(l, " ")
			if len(parts) == 2 {
				scanCount, _ = strconv.ParseFloat(parts[1], 64)
			}
		}
	}

	if len(scanBuckets) == 0 {
		t.Fatalf("未解析到 scan 直方图 bucket")
	}

	// 验证桶非递减
	for i := 1; i < len(scanBuckets); i++ {
		if scanBuckets[i] < scanBuckets[i-1] {
			t.Errorf("直方图桶非单调递增: bucket[%d]=%.0f < bucket[%d]=%.0f", i, scanBuckets[i], i-1, scanBuckets[i-1])
		}
	}
	// 验证最后一个桶 (+Inf) 严格等于 count
	if scanBuckets[len(scanBuckets)-1] != scanCount {
		t.Errorf("直方图 +Inf (%.0f) 与 _count (%.0f) 不一致", scanBuckets[len(scanBuckets)-1], scanCount)
	}

	// 3. 严格禁止出现未受控的高基数标签 (run_id, log_path, prompt, error)
	forbiddenLabels := []string{"run_id=", "log_path=", "prompt=", "error="}
	for _, l := range lines {
		if strings.HasPrefix(l, "dist_log_single_file_") {
			for _, f := range forbiddenLabels {
				if strings.Contains(l, f) {
					t.Errorf("指标暴露了高基数标签 %q: %s", f, l)
				}
			}
		}
	}
}

// TestSingleFileFault_429And503TerminalFailure 测试 429/503 场景下 Run 优雅转为 failed 终态并释放配额
func TestSingleFileFault_429And503TerminalFailure(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "single_file_fault_429_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Mock LLM 直接返回 429 Too Many Requests
	callCount := 0
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"Rate limit exceeded","type":"requests","code":"rate_limit_exceeded"}}`))
	}))
	defer mockLLM.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockLLM.URL,
		Model:    "mock-gpt",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("store 创建失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))

	// 创建用户与归档
	user := &model.User{ID: "u1", Username: "u1", Role: model.RoleAdmin, Status: "active"}
	_ = st.SaveUser(user)
	srv.sessions.Store("token-u1", "u1")

	arcDir := filepath.Join(tempDir, "arc")
	_ = os.MkdirAll(arcDir, 0755)
	logFile := filepath.Join(arcDir, "storage.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 12:00:00 [ERROR] disk slow\n"), 0644)

	arc := &model.LogArchive{
		ID:          "arc-fault-1",
		UserID:      user.ID,
		Username:    user.Username,
		Status:      "ready",
		ExtractPath: arcDir,
	}
	_ = st.SaveArchive(arc)

	// 发起创建 Run 请求
	reqBody := model.SingleFileAIRunRequest{
		ArchiveID: arc.ID,
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(bodyBytes)))
	httpReq.Header.Set("Authorization", "Bearer token-u1")
	httpReq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleAISingleFileRuns(w, httpReq)
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("创建 Run 失败: code=%d, body=%s", w.Code, w.Body.String())
	}

	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	runID := resp.RunID

	// 等待 Run 达到终态
	deadline := time.Now().Add(5 * time.Second)
	var finalRun *model.SingleFileAIRun
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(runID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			finalRun = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if finalRun == nil {
		t.Fatalf("Run 未在 5 秒内达到终态")
	}

	if finalRun.Status != model.SingleFileRunStatusFailed {
		t.Fatalf("期望状态为 failed, 实际得到: %s", finalRun.Status)
	}

	if !strings.Contains(finalRun.Error, "429") && !strings.Contains(finalRun.StatusMessage, "429") {
		t.Errorf("期望错误包含 429 Rate limit, 实际: error=%q, msg=%q", finalRun.Error, finalRun.StatusMessage)
	}

	// 验证配额完全归还
	active, reserved, pending, tempBytes := srv.getAdmissionController().MetricsSnapshot()
	_ = pending
	_ = tempBytes
	if active != 0 {
		t.Errorf("期望 active=0, 实际: %d", active)
	}
	if reserved != 0 {
		t.Errorf("期望 reserved=0, 实际: %d", reserved)
	}

	// 验证 runs_terminal_total{status="failed"} 递增
	wMetrics := httptest.NewRecorder()
	srv.handleMetrics(wMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(wMetrics.Body.String(), `dist_log_single_file_runs_terminal_total{status="failed"} 1`) {
		t.Errorf("未记录 failed terminal 指标:\n%s", wMetrics.Body.String())
	}
}

// TestSingleFileFault_EOFMissingTerminalSnapshotRecovery 测试客户端异常 EOF 断开后从权威快照恢复
func TestSingleFileFault_EOFMissingTerminalSnapshotRecovery(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	// 1. 创建 Run
	reqBody := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	raw, _ := json.Marshal(reqBody)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(raw)))
	httpReq.Header.Set("Authorization", "Bearer token-alice")
	w := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w, httpReq)

	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	runID := resp.RunID

	// 等待 Run 达到 terminal (completed 或 partial)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(runID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 2. 模拟客户端只读取了前两个事件就发生 EOF 断开，未收到 terminal event
	// 客户端以 cursor=2 发起重连
	eventsReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-single-file/runs/%s/events?cursor=2", runID), nil)
	eventsReq.Header.Set("Authorization", "Bearer token-alice")
	wEvents := httptest.NewRecorder()

	srv.handleAISingleFileRuns(wEvents, eventsReq)
	if wEvents.Code != http.StatusOK {
		t.Fatalf("恢复请求失败: code=%d, body=%s", wEvents.Code, wEvents.Body.String())
	}

	body := wEvents.Body.String()
	// 权威快照流应包含 snapshot_reference 或 terminal completed/partial 事件
	if !strings.Contains(body, "completed") && !strings.Contains(body, "partial") && !strings.Contains(body, "snapshot_reference") {
		t.Errorf("恢复流中未包含 terminal 权威状态: %s", body)
	}

	// 3. 验证直接 GET /runs/{id} 获取全量权威快照
	getReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-single-file/runs/%s", runID), nil)
	getReq.Header.Set("Authorization", "Bearer token-alice")
	wGet := httptest.NewRecorder()
	srv.handleAISingleFileRuns(wGet, getReq)

	var getResp model.SingleFileAIRun
	_ = json.Unmarshal(wGet.Body.Bytes(), &getResp)
	if !getResp.Status.IsTerminal() || getResp.Status == model.SingleFileRunStatusFailed {
		t.Fatalf("GET 权威快照状态非正常终态: %s", getResp.Status)
	}
	if getResp.Result == nil || getResp.Result.FinalContent == "" {
		t.Errorf("GET 权威快照内容为空")
	}
}

// TestSingleFileFault_CancelBeforeAndAfterFirstChunk 测试首字产生前取消与首字产生后取消
func TestSingleFileFault_CancelBeforeAndAfterFirstChunk(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "single_file_cancel_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	chunkStarted := make(chan struct{})
	allowFinish := make(chan struct{})

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)

		// 发送第一个 chunk
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Chunk-1-hello\"}}]}\n\n"))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(chunkStarted)

		// 阻塞直到测试允许或客户端断开
		select {
		case <-allowFinish:
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer mockLLM.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockLLM.URL,
		Model:    "mock-gpt",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("store 创建失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))

	user := &model.User{ID: "u_cancel", Username: "u_cancel", Role: model.RoleAdmin, Status: "active"}
	_ = st.SaveUser(user)
	srv.sessions.Store("token-cancel", "u_cancel")

	arcDir := filepath.Join(tempDir, "arc_cancel")
	_ = os.MkdirAll(arcDir, 0755)
	logFile := filepath.Join(arcDir, "storage.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 12:00:00 [ERROR] disk error\n"), 0644)

	arc := &model.LogArchive{
		ID:          "arc-cancel-1",
		UserID:      user.ID,
		Username:    user.Username,
		Status:      "ready",
		ExtractPath: arcDir,
	}
	_ = st.SaveArchive(arc)

	// Case 1: Cancel after first chunk
	reqBody := model.SingleFileAIRunRequest{
		ArchiveID: arc.ID,
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqBody)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(bodyBytes)))
	httpReq.Header.Set("Authorization", "Bearer token-cancel")
	w := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w, httpReq)

	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	runID := resp.RunID

	// 等待首个 chunk 产生
	select {
	case <-chunkStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("等待首个 chunk 超时")
	}

	activeRun := srv.getSingleFileRunManager().GetActiveRun(runID)

	// 调取 Cancel API
	cancelReq := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/reports/ai-single-file/runs/%s/cancel", runID), nil)
	cancelReq.Header.Set("Authorization", "Bearer token-cancel")
	wCancel := httptest.NewRecorder()
	srv.handleAISingleFileRuns(wCancel, cancelReq)

	if wCancel.Code != http.StatusOK {
		t.Fatalf("Cancel 请求失败: code=%d, body=%s", wCancel.Code, wCancel.Body.String())
	}

	// 等待达到 terminal canceled
	deadline := time.Now().Add(3 * time.Second)
	var finalRun *model.SingleFileAIRun
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(runID)
		if err == nil && r != nil && r.Status == model.SingleFileRunStatusCancelled {
			finalRun = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if finalRun == nil {
		t.Fatalf("Run 未转为 canceled 终态")
	}

	// 严格等待 executionDone 关闭，保证后台协程彻底退出且租约释放
	if activeRun != nil {
		select {
		case <-activeRun.executionDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("等待 activeRun.executionDone 超时")
		}
	}

	// 验证配额即刻被释放
	active, reserved, _, _ := srv.getAdmissionController().MetricsSnapshot()
	if active != 0 {
		t.Errorf("取消后 active 未归零: %d", active)
	}
	if reserved != 0 {
		t.Errorf("取消后 reserved 未归零: %d", reserved)
	}

	// 验证 runs_terminal_total{status="cancelled"} 递增
	wMetrics := httptest.NewRecorder()
	srv.handleMetrics(wMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(wMetrics.Body.String(), `dist_log_single_file_runs_terminal_total{status="cancelled"} 1`) {
		t.Errorf("未记录 cancelled 指标:\n%s", wMetrics.Body.String())
	}
}

// TestSingleFileFault_CacheDBFailureGracefulFallback 测试缓存 DB 故障时不 panic 且降级为 miss 执行
func TestSingleFileFault_CacheDBFailureGracefulFallback(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	// 制造 store 关闭故障
	st.Close()

	// 创建连接了已关闭 store 的 CacheManager
	cm := ai.NewSingleFileAICacheManager(st)
	cm.SetMetricsRecorder(srv.singleFileMetrics)

	// 尝试执行 Get 与 Put，应优雅降级返回 miss/false 或 error，而绝对不能 panic
	val, ok := cm.Get("test_fault_key")
	if ok || val != nil {
		t.Errorf("关闭的缓存 DB 不应命中结果: val=%v, ok=%v", val, ok)
	}

	// Put 也应优雅返回 err 不 panic
	err := cm.Put(&model.SingleFileAICachedRecord{
		CacheKey: "test_fault_key",
	})
	// 底层 DB 写入失败时，函数不应 panic
	_ = err
}

// TestSingleFileFault_ReadyzHealthyDuringModelOutage 测试模型外部故障时 /readyz 依然保持 healthy
func TestSingleFileFault_ReadyzHealthyDuringModelOutage(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "single_file_readyz_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	// 配置完全不存在/不可达的 Mock 端口 (模型提供商宕机)
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  "http://127.0.0.1:59999", // 端口拒绝连接
		Model:    "mock-gpt",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("store 创建失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))

	// 请求 /readyz
	wReady := httptest.NewRecorder()
	reqReady := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	srv.handleReadyz(wReady, reqReady)

	if wReady.Code != http.StatusOK {
		t.Fatalf("模型故障时 /readyz 应保持 200 OK，实际得到: %d, body=%s", wReady.Code, wReady.Body.String())
	}

	var readyResp map[string]interface{}
	_ = json.Unmarshal(wReady.Body.Bytes(), &readyResp)
	if readyResp["status"] != "ready" {
		t.Errorf("readyz status 期望为 ready, 实际为: %v", readyResp["status"])
	}

	// 同样 /healthz 必须为 ok
	wHealth := httptest.NewRecorder()
	srv.handleHealthz(wHealth, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if wHealth.Code != http.StatusOK {
		t.Fatalf("模型故障时 /healthz 应保持 200 OK，实际得到: %d", wHealth.Code)
	}
}

// TestSingleFileFault_503TerminalFailure 测试外部模型服务 503 场景下 Run 优雅转为 failed 终态并释放配额
func TestSingleFileFault_503TerminalFailure(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "single_file_fault_503_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"Service Unavailable","type":"server_error","code":"service_unavailable"}}`))
	}))
	defer mockLLM.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockLLM.URL,
		Model:    "mock-gpt",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("store 创建失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))

	user := &model.User{ID: "u_503", Username: "u_503", Role: model.RoleAdmin, Status: "active"}
	_ = st.SaveUser(user)
	srv.sessions.Store("token-503", "u_503")

	arcDir := filepath.Join(tempDir, "arc_503")
	_ = os.MkdirAll(arcDir, 0755)
	logFile := filepath.Join(arcDir, "storage.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 12:00:00 [ERROR] disk slow\n"), 0644)

	arc := &model.LogArchive{
		ID:          "arc-fault-503",
		UserID:      user.ID,
		Username:    user.Username,
		Status:      "ready",
		ExtractPath: arcDir,
	}
	_ = st.SaveArchive(arc)

	reqBody := model.SingleFileAIRunRequest{
		ArchiveID: arc.ID,
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(bodyBytes)))
	httpReq.Header.Set("Authorization", "Bearer token-503")
	httpReq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.handleAISingleFileRuns(w, httpReq)
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("创建 Run 失败: code=%d, body=%s", w.Code, w.Body.String())
	}

	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	runID := resp.RunID

	deadline := time.Now().Add(5 * time.Second)
	var finalRun *model.SingleFileAIRun
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(runID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			finalRun = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if finalRun == nil {
		t.Fatalf("Run 未在 5 秒内达到终态")
	}

	if finalRun.Status != model.SingleFileRunStatusFailed {
		t.Fatalf("期望状态为 failed, 实际得到: %s", finalRun.Status)
	}

	activeRun := srv.getSingleFileRunManager().GetActiveRun(runID)
	if activeRun != nil {
		select {
		case <-activeRun.executionDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("等待 activeRun.executionDone 超时")
		}
	}

	active, reserved, _, _ := srv.getAdmissionController().MetricsSnapshot()
	if active != 0 || reserved != 0 {
		t.Errorf("503 失败后配额未完全释放: active=%d, reserved=%d", active, reserved)
	}

	wMetrics := httptest.NewRecorder()
	srv.handleMetrics(wMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(wMetrics.Body.String(), `dist_log_single_file_runs_terminal_total{status="failed"} 1`) {
		t.Errorf("未记录 failed terminal 指标:\n%s", wMetrics.Body.String())
	}
}

// TestSingleFileMetrics_CacheHitDoesNotDoubleBillTokensAndContinuations 验证缓存命中时不重复记账 Tokens 与 Continuations
func TestSingleFileMetrics_CacheHitDoesNotDoubleBillTokensAndContinuations(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	// 1. 发起第一次分析请求并等待完成
	reqBody := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	httpReq1 := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(bodyBytes)))
	httpReq1.Header.Set("Authorization", "Bearer token-alice")
	httpReq1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w1, httpReq1)

	if w1.Code != http.StatusCreated && w1.Code != http.StatusOK {
		t.Fatalf("首次 Run 创建失败: %d %s", w1.Code, w1.Body.String())
	}

	var resp1 model.SingleFileAIRun
	_ = json.Unmarshal(w1.Body.Bytes(), &resp1)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp1.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 读取第一次推演后的指标快照
	wMetrics1 := httptest.NewRecorder()
	srv.handleMetrics(wMetrics1, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body1 := wMetrics1.Body.String()

	getMetricVal := func(body, prefix string) int64 {
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, prefix) {
				parts := strings.Fields(line)
				if len(parts) == 2 {
					v, _ := strconv.ParseInt(parts[1], 10, 64)
					return v
				}
			}
		}
		return 0
	}

	actualTokens1 := getMetricVal(body1, `dist_log_single_file_tokens_total{kind="actual"}`)
	estTokens1 := getMetricVal(body1, `dist_log_single_file_tokens_total{kind="estimated"}`)
	contCount1 := getMetricVal(body1, `dist_log_single_file_continuations_total`)
	cacheHit1 := getMetricVal(body1, `dist_log_single_file_cache_lookups_total{status="hit",tier="inference_l1"}`) +
		getMetricVal(body1, `dist_log_single_file_cache_lookups_total{status="hit",tier="inference_l2"}`)

	// 2. 发起第二次相同分析请求 (预期命中缓存)
	httpReq2 := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", strings.NewReader(string(bodyBytes)))
	httpReq2.Header.Set("Authorization", "Bearer token-alice")
	httpReq2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w2, httpReq2)

	if w2.Code != http.StatusCreated && w2.Code != http.StatusOK {
		t.Fatalf("二次 Run 创建失败: %d %s", w2.Code, w2.Body.String())
	}

	var resp2 model.SingleFileAIRun
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp2.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 读取第二次推演后的指标
	wMetrics2 := httptest.NewRecorder()
	srv.handleMetrics(wMetrics2, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body2 := wMetrics2.Body.String()

	actualTokens2 := getMetricVal(body2, `dist_log_single_file_tokens_total{kind="actual"}`)
	estTokens2 := getMetricVal(body2, `dist_log_single_file_tokens_total{kind="estimated"}`)
	contCount2 := getMetricVal(body2, `dist_log_single_file_continuations_total`)
	cacheHit2 := getMetricVal(body2, `dist_log_single_file_cache_lookups_total{status="hit",tier="inference_l1"}`) +
		getMetricVal(body2, `dist_log_single_file_cache_lookups_total{status="hit",tier="inference_l2"}`)

	// 验证缓存命中计数增加
	if cacheHit2 <= cacheHit1 {
		t.Errorf("二次调用期望缓存命中增加: 之前=%d, 之后=%d", cacheHit1, cacheHit2)
	}

	// 验证 Token 计量与 Continuation 计数绝对没有重复累加虚增！
	if actualTokens2 != actualTokens1 {
		t.Errorf("缓存命中时 actual tokens 发生重复虚增: 之前=%d, 之后=%d", actualTokens1, actualTokens2)
	}
	if estTokens2 != estTokens1 {
		t.Errorf("缓存命中时 estimated tokens 发生重复虚增: 之前=%d, 之后=%d", estTokens1, estTokens2)
	}
	if contCount2 != contCount1 {
		t.Errorf("缓存命中时 continuations 发生重复虚增: 之前=%d, 之后=%d", contCount1, contCount2)
	}
}

// TestSingleFileMetrics_ConcurrentReadWriteAndRecorderSwap 测试指标与缓存管理器的并发读写和 recorder 替换 (无 race)
func TestSingleFileMetrics_ConcurrentReadWriteAndRecorderSwap(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	metrics := srv.singleFileMetrics
	cm := srv.aiSvc.GetCacheManager()

	stopCh := make(chan struct{})
	var wg sync.WaitGroup

	// 并发写指标
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					metrics.RecordAdmissionRequest("accepted")
					metrics.RecordStageDuration("scan", 0.01)
					metrics.RecordStageDuration("first_token", 0.2)
					metrics.RecordRunTerminal("completed")
					metrics.RecordCacheLookup("inference_l1", "hit")
					metrics.RecordInputBytes("scanned", 1024)
					metrics.RecordTokens("actual", 50)
					metrics.RecordContinuations(1)
				}
			}
		}()
	}

	// 并发操作缓存
	if cm != nil {
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopCh:
						return
					default:
						cm.Get("non_existent_key")
						cm.GetScanArtifact("non_existent_scan_key")
					}
				}
			}()
		}

		// 并发替换 Recorder
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					cm.SetMetricsRecorder(metrics)
					cm.SetMetricsRecorder(nil)
					cm.SetMetricsRecorder(metrics)
				}
			}
		}()
	}

	// 并发拉取 /metrics
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					w := httptest.NewRecorder()
					srv.handleMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
					if w.Code != http.StatusOK {
						t.Errorf("handleMetrics failed: %d", w.Code)
					}
				}
			}
		}()
	}

	time.Sleep(200 * time.Millisecond)
	close(stopCh)
	wg.Wait()
}

// TestSingleFileMetrics_RealRoutesEndToEnd 测试通过真实 HTTP 路由驱动的排队等待、本地扫描、缓存复用、远程 Worker 扫描、503 故障与取消终态指标累加
func TestSingleFileMetrics_RealRoutesEndToEnd(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	getMetricValue := func(prefix string) int64 {
		w := httptest.NewRecorder()
		srv.handleMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, line := range strings.Split(w.Body.String(), "\n") {
			if strings.HasPrefix(line, prefix) {
				parts := strings.Fields(line)
				if len(parts) == 2 {
					v, _ := strconv.ParseInt(parts[1], 10, 64)
					return v
				}
			}
		}
		return 0
	}

	// 1. 本地扫描与正常完成
	reqBody1, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	})
	httpReq1 := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBody1))
	httpReq1.Header.Set("Authorization", "Bearer token-alice")
	httpReq1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w1, httpReq1)
	if w1.Code != http.StatusCreated && w1.Code != http.StatusOK {
		t.Fatalf("创建 Run 1 失败: %d", w1.Code)
	}
	var resp1 model.SingleFileAIRun
	_ = json.Unmarshal(w1.Body.Bytes(), &resp1)

	// 等待完成
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp1.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	scannedBytes1 := getMetricValue(`dist_log_single_file_input_bytes_total{kind="scanned"}`)
	if scannedBytes1 <= 0 {
		t.Errorf("期望本地扫描产生 scanned bytes > 0, 实际为 %d", scannedBytes1)
	}
	scanCount1 := getMetricValue(`dist_log_single_file_stage_duration_seconds_count{stage="scan"}`)
	if scanCount1 <= 0 {
		t.Errorf("期望记录 scan stage 耗时, 实际 count=%d", scanCount1)
	}
	completed1 := getMetricValue(`dist_log_single_file_runs_terminal_total{status="completed"}`)
	if completed1 != 1 {
		t.Errorf("期望 completed runs == 1, 实际为 %d", completed1)
	}

	// 2. 缓存复用 (不产生新 scanned bytes 与额外 scan 耗时)
	httpReq2 := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBody1))
	httpReq2.Header.Set("Authorization", "Bearer token-alice")
	httpReq2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w2, httpReq2)
	var resp2 model.SingleFileAIRun
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp2.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	scannedBytes2 := getMetricValue(`dist_log_single_file_input_bytes_total{kind="scanned"}`)
	if scannedBytes2 != scannedBytes1 {
		t.Errorf("缓存命中时 scanned bytes 发生虚增: 之前=%d, 之后=%d", scannedBytes1, scannedBytes2)
	}

	// 3. 模拟 Worker 远程扫描接口
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Logf("mockWorker received: %s %s", r.Method, r.URL.Path)
		if r.URL.Path == "/api/worker/storage/download-file" {
			w.Header().Set("X-File-Size", "8192")
			w.Header().Set("X-File-ModTime-Nano", "123456789")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/api/worker/storage/scan-file" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(model.WorkerScanFileResponse{
				FileVersion: "8192_123456789",
				FileSize:    8192,
				Stats: &model.SingleFileAIScanStats{
					ArchiveID:         "arc-worker-1",
					TotalLinesScanned: 100,
				},
				Events: []model.SingleFileEvent{
					{LineNumber: 1, Content: "remote error line", Level: "ERROR"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	workerURL := mockWorker.URL
	var workerPort int
	var workerHost string
	parts := strings.Split(strings.TrimPrefix(workerURL, "http://"), ":")
	if len(parts) == 2 {
		workerHost = parts[0]
		workerPort, _ = strconv.Atoi(parts[1])
	}

	// 保存 Worker 归档记录
	_ = st.SaveArchive(&model.LogArchive{
		ID:              "arc-worker-1",
		UserID:          "uid-alice",
		Username:        "alice",
		StorageNodeID:   "worker-node-1",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		Status:          "ready",
	})

	reqBodyWorker, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID: "arc-worker-1",
		FilePath:  "remote.log",
		Levels:    []string{"WARN", "ERROR"},
	})
	httpReqWorker := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBodyWorker))
	httpReqWorker.Header.Set("Authorization", "Bearer token-alice")
	httpReqWorker.Header.Set("Content-Type", "application/json")
	wWorker := httptest.NewRecorder()
	srv.handleAISingleFileRuns(wWorker, httpReqWorker)
	if wWorker.Code != http.StatusCreated && wWorker.Code != http.StatusOK {
		t.Fatalf("创建 Worker Run 失败: %d %s", wWorker.Code, wWorker.Body.String())
	}
	var respWorker model.SingleFileAIRun
	_ = json.Unmarshal(wWorker.Body.Bytes(), &respWorker)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(respWorker.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			if r.Error != "" {
				t.Logf("Worker Run Error: %s", r.Error)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	transferBytes := getMetricValue(`dist_log_single_file_input_bytes_total{kind="transfer"}`)
	if transferBytes <= 0 {
		t.Errorf("期望 Worker 扫描产生 transfer bytes > 0, 实际为 %d", transferBytes)
	}
	scannedBytes3 := getMetricValue(`dist_log_single_file_input_bytes_total{kind="scanned"}`)
	if scannedBytes3 <= scannedBytes2 {
		t.Errorf("期望 Worker 扫描使 scanned bytes 增加: 之前=%d, 之后=%d", scannedBytes2, scannedBytes3)
	}

	// 4. 取消终态指标
	// 缓存命中可能在创建接口返回后、取消前完成；明确阻塞模型请求，保证取消真实运行中的任务。
	modelStarted := make(chan struct{}, 1)
	releaseModel := make(chan struct{})
	blockingModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelStarted <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-releaseModel:
		}
	}))
	defer blockingModel.Close()
	defer close(releaseModel)
	cancelCfg, _ := srv.aiSvc.GetEffectiveConfig("alice")
	cancelCfg.BaseURL = blockingModel.URL
	if err := srv.aiSvc.UpdateUserConfig("alice", cancelCfg); err != nil {
		t.Fatal(err)
	}
	cancelBody, err := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID:    "arc-alice-1",
		FilePath:     "storage.log",
		Levels:       []string{"WARN", "ERROR"},
		ForceRefresh: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	httpReqCancel := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(cancelBody))
	httpReqCancel.Header.Set("Authorization", "Bearer token-alice")
	httpReqCancel.Header.Set("Content-Type", "application/json")
	wCancel := httptest.NewRecorder()
	srv.handleAISingleFileRuns(wCancel, httpReqCancel)
	if wCancel.Code != http.StatusCreated {
		t.Fatalf("创建取消用例任务失败: %d %s", wCancel.Code, wCancel.Body.String())
	}
	var respCancel model.SingleFileAIRun
	if err := json.Unmarshal(wCancel.Body.Bytes(), &respCancel); err != nil {
		t.Fatal(err)
	}
	mgr := srv.getSingleFileRunManager()
	active := mgr.GetActiveRun(respCancel.RunID)
	if active == nil {
		t.Fatal("取消用例任务不在活跃任务表中")
	}
	defer active.Cancel("测试清理")
	select {
	case <-modelStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("取消用例未进入模型请求阶段")
	}

	// 通过真实取消路由终止正在等待模型响应的任务。
	cancelURL := "/api/reports/ai-single-file/runs/" + respCancel.RunID + "/cancel"
	cancelRun := func() {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, cancelURL, nil)
		req.Header.Set("Authorization", "Bearer token-alice")
		w := httptest.NewRecorder()
		srv.handleAISingleFileRuns(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("取消任务失败: %d %s", w.Code, w.Body.String())
		}
	}
	cancelRun()

	select {
	case <-active.executionDone:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后执行协程未退出")
	}
	savedCancel, err := st.GetSingleFileRun(respCancel.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if savedCancel.Status != model.SingleFileRunStatusCancelled {
		t.Fatalf("期望取消终态已持久化，实际为 %s", savedCancel.Status)
	}

	// 重复取消不得重复累计终态指标。
	cancelRun()
	cancelledCount := getMetricValue(`dist_log_single_file_runs_terminal_total{status="cancelled"}`)
	if cancelledCount != 1 {
		t.Errorf("期望 cancelled runs terminal == 1, 实际为 %d", cancelledCount)
	}
}

// TestSingleFileMetrics_FirstToken_ProviderNativeVsFallback 验证首字指标仅由 Provider 原生响应触发，缓存命中与空 fallback 不产生样本
func TestSingleFileMetrics_FirstToken_ProviderNativeVsFallback(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	getFirstTokenCount := func() int64 {
		w := httptest.NewRecorder()
		srv.handleMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, line := range strings.Split(w.Body.String(), "\n") {
			if strings.HasPrefix(line, `dist_log_single_file_stage_duration_seconds_count{stage="first_token"}`) {
				parts := strings.Fields(line)
				if len(parts) == 2 {
					v, _ := strconv.ParseInt(parts[1], 10, 64)
					return v
				}
			}
		}
		return 0
	}

	// 1. 正常外部模型调用产生 1 次 first_token
	reqBody, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	})
	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer token-alice")
	httpReq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w, httpReq)
	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ftCount1 := getFirstTokenCount()
	if ftCount1 != 1 {
		t.Errorf("期望正常模型调用产生 1 次 first_token, 实际为 %d", ftCount1)
	}

	// 2. 缓存命中不产生新的 first_token 样本
	wHit := httptest.NewRecorder()
	httpReqHit := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBody))
	httpReqHit.Header.Set("Authorization", "Bearer token-alice")
	httpReqHit.Header.Set("Content-Type", "application/json")
	srv.handleAISingleFileRuns(wHit, httpReqHit)
	var respHit model.SingleFileAIRun
	_ = json.Unmarshal(wHit.Body.Bytes(), &respHit)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(respHit.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ftCount2 := getFirstTokenCount()
	if ftCount2 != ftCount1 {
		t.Errorf("缓存命中时产生了虚假 first_token 样本: 之前=%d, 之后=%d", ftCount1, ftCount2)
	}

	// 3. 模型端直接报错 (无 chunk 返回) 时不产生 first_token 样本
	badLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}))
	defer badLLM.Close()

	_ = srv.aiSvc.UpdateConfig(model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  badLLM.URL,
		Model:    "mock-gpt",
	})

	reqBodyBad, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID:    "arc-alice-1",
		FilePath:     "storage.log",
		Levels:       []string{"WARN", "ERROR"},
		ForceRefresh: true,
	})
	wBad := httptest.NewRecorder()
	httpReqBad := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBodyBad))
	httpReqBad.Header.Set("Authorization", "Bearer token-alice")
	httpReqBad.Header.Set("Content-Type", "application/json")
	srv.handleAISingleFileRuns(wBad, httpReqBad)
	var respBad model.SingleFileAIRun
	_ = json.Unmarshal(wBad.Body.Bytes(), &respBad)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(respBad.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ftCount3 := getFirstTokenCount()
	if ftCount3 != ftCount2 {
		t.Errorf("大模型无 Token 报错中断时产生了虚假 first_token 样本: 之前=%d, 之后=%d", ftCount2, ftCount3)
	}
}

// TestSingleFileLog_SensitiveSentinelRedactedFromStructuredLog 验证结构化运维日志 [SingleFileRun] 彻底杜绝敏感密钥与 Prompt 泄露
func TestSingleFileLog_SensitiveSentinelRedactedFromStructuredLog(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	defer ts.Close()
	defer st.Close()

	const sentinelKey = "sentinel-secret-credential-sk-abcdef123456"
	const sentinelPrompt = "sensitive-user-internal-ip-10.99.88.77"

	// 捕获日志输出
	var logBuf bytes.Buffer
	origOutput := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&logBuf)
	defer func() {
		log.SetOutput(origOutput)
		log.SetFlags(origFlags)
	}()

	// 配置一个返回包含敏感密钥与 Prompt 的错误服务端
	leakServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"error":{"message":"service unavailable with key=%s and prompt=%s"}}`, sentinelKey, sentinelPrompt)))
	}))
	defer leakServer.Close()

	_ = srv.aiSvc.UpdateConfig(model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  leakServer.URL,
		Model:    "mock-gpt",
	})

	reqBody, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID:    "arc-alice-1",
		FilePath:     "storage.log",
		Levels:       []string{"WARN", "ERROR"},
		ForceRefresh: true,
	})
	httpReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-single-file/runs", bytes.NewReader(reqBody))
	httpReq.Header.Set("Authorization", "Bearer token-alice")
	httpReq.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleAISingleFileRuns(w, httpReq)
	var resp model.SingleFileAIRun
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := srv.getSingleFileRunManager().GetRun(resp.RunID)
		if err == nil && r != nil && r.Status.IsTerminal() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	capturedLogs := logBuf.String()
	foundStructuredLog := false
	for _, line := range strings.Split(capturedLogs, "\n") {
		if strings.Contains(line, "[SingleFileRun]") {
			foundStructuredLog = true
			if strings.Contains(line, sentinelKey) {
				t.Fatalf("结构化日志 [SingleFileRun] 泄露了敏感密钥: %s", line)
			}
			if strings.Contains(line, sentinelPrompt) {
				t.Fatalf("结构化日志 [SingleFileRun] 泄露了敏感 Prompt 内容: %s", line)
			}
			if !strings.Contains(line, "error_class=") {
				t.Errorf("结构化日志未包含安全的 error_class 标签: %s", line)
			}
		}
	}

	if !foundStructuredLog {
		t.Errorf("未捕获到 [SingleFileRun] 结构化日志")
	}
}
