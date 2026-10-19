package worker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

// newTaskTestAgent 构造一个带集群 Token 配置的测试 Agent
func newTaskTestAgent(t *testing.T, managerURL string) *Agent {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.ManagerURL = managerURL
	cfg.DataDir = t.TempDir()
	return NewAgent(cfg)
}

// requestWithToken 构造携带集群凭证的测试请求
func requestWithToken(method, target string, body []byte, token string) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", token)
	return req
}

func TestHandleDiagnoseTask_SuccessReturnsReport(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	extractDir := filepath.Join(cfg.DataDir, "users", "admin", "extracted", "arc_diag_001")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	logContent := "2026-06-04 10:58:16.123 7f1234567890 -1 osd.0 100 benchmark error occurred\n"
	if err := os.WriteFile(filepath.Join(extractDir, "ceph.log"), []byte(logContent), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	reqData, _ := json.Marshal(DiagnoseTaskRequest{
		ArchiveID:   "arc_diag_001",
		UserID:      "usr_admin",
		ArchivePath: filepath.Join(cfg.DataDir, "users", "admin", "archives", "ceph_bundle.tar.gz"),
		ExtractDir:  extractDir,
		Category:    "Ceph",
		Rules: []*model.Rule{
			{
				ID:          "rule_diag_1",
				Name:        "Ceph Error",
				Pattern:     "error occurred",
				Severity:    "CRITICAL",
				StorageType: "Ceph",
				Enabled:     true,
			},
		},
	})
	req := requestWithToken(http.MethodPost, "/api/worker/tasks/diagnose", reqData, cfg.ClusterToken)
	w := httptest.NewRecorder()
	agent.handleDiagnoseTask(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200，实际返回 %d: %s", w.Code, w.Body.String())
	}
	var res struct {
		Status      string                 `json:"status"`
		Report      *model.DiagnosisReport `json:"report"`
		ExtractPath string                 `json:"extract_path"`
	}
	if err := json.NewDecoder(w.Body).Decode(&res); err != nil {
		t.Fatalf("Decode response failed: %v", err)
	}
	if res.Status != "ok" || res.Report == nil {
		t.Fatalf("预期返回 ok 与诊断报告，实际: %s", w.Body.String())
	}
	if res.Report.Category != "Ceph" {
		t.Errorf("诊断报告分类预期 Ceph，实际: %s", res.Report.Category)
	}
	if res.ExtractPath != extractDir {
		t.Errorf("extract_path 预期 %s，实际: %s", extractDir, res.ExtractPath)
	}
}

func TestHandleDiagnoseTask_ErrorPaths(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	// 1. 鉴权失败 -> 401
	w := httptest.NewRecorder()
	agent.handleDiagnoseTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/diagnose", []byte(`{}`), "wrong-token"))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("无效 Token 预期 401，实际: %d", w.Code)
	}

	// 2. 非法方法 -> 405
	w = httptest.NewRecorder()
	agent.handleDiagnoseTask(w, requestWithToken(http.MethodGet, "/api/worker/tasks/diagnose", nil, cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 预期 405，实际: %d", w.Code)
	}

	// 3. 非法 JSON -> 400
	w = httptest.NewRecorder()
	agent.handleDiagnoseTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/diagnose", []byte("{bad json"), cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 JSON 预期 400，实际: %d", w.Code)
	}

	// 4. 缺少 extract_dir -> 400
	w = httptest.NewRecorder()
	agent.handleDiagnoseTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/diagnose", []byte(`{"archive_id":"a1"}`), cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("缺少 extract_dir 预期 400，实际: %d", w.Code)
	}

	// 5. extract_dir 不存在且无法推导 -> 404
	w = httptest.NewRecorder()
	agent.handleDiagnoseTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/diagnose", []byte(`{"archive_id":"a1","extract_dir":"/nonexistent/extract/dir"}`), cfg.ClusterToken))
	if w.Code != http.StatusNotFound {
		t.Errorf("目录不存在预期 404，实际: %d", w.Code)
	}
}

func TestHandleSearchTask_SuccessAndErrors(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	extractDir := filepath.Join(cfg.DataDir, "users", "admin", "extracted", "arc_search_001")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	logContent := "line1 needle_hit\nline2 nothing\nline3 needle_hit again\n"
	if err := os.WriteFile(filepath.Join(extractDir, "app.log"), []byte(logContent), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// 1. 正常检索
	reqData, _ := json.Marshal(struct {
		ExtractDir string            `json:"extract_dir"`
		Query      model.SearchQuery `json:"query"`
	}{
		ExtractDir: extractDir,
		Query: model.SearchQuery{
			ArchiveID: "arc_search_001",
			FilePath:  "app.log",
			Keyword:   "needle_hit",
			Page:      1,
			PageSize:  10,
		},
	})
	w := httptest.NewRecorder()
	agent.handleSearchTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/search", reqData, cfg.ClusterToken))
	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200，实际返回 %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应体应为合法 JSON: %v, body: %s", err, w.Body.String())
	}
	if total, ok := resp["total_hits"].(float64); !ok || total != 2 {
		t.Errorf("预期命中 2 条，实际: %v", resp["total_hits"])
	}

	// 2. 鉴权失败 -> 401
	w = httptest.NewRecorder()
	agent.handleSearchTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/search", []byte(`{}`), "wrong-token"))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("无效 Token 预期 401，实际: %d", w.Code)
	}

	// 3. 非法方法 -> 405
	w = httptest.NewRecorder()
	agent.handleSearchTask(w, requestWithToken(http.MethodGet, "/api/worker/tasks/search", nil, cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 预期 405，实际: %d", w.Code)
	}

	// 4. 非法 JSON -> 400
	w = httptest.NewRecorder()
	agent.handleSearchTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/search", []byte("{bad"), cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 JSON 预期 400，实际: %d", w.Code)
	}

	// 5. extract_dir 不存在时 SearchLogsContext 容错返回空结果 (不报错)
	failReq, _ := json.Marshal(struct {
		ExtractDir string            `json:"extract_dir"`
		Query      model.SearchQuery `json:"query"`
	}{ExtractDir: "/nonexistent/search/dir", Query: model.SearchQuery{Keyword: "x"}})
	w = httptest.NewRecorder()
	agent.handleSearchTask(w, requestWithToken(http.MethodPost, "/api/worker/tasks/search", failReq, cfg.ClusterToken))
	if w.Code != http.StatusOK {
		t.Fatalf("目录不存在预期容错返回 200，实际: %d %s", w.Code, w.Body.String())
	}
	var emptyResp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &emptyResp); err != nil {
		t.Fatalf("响应体应为合法 JSON: %v", err)
	}
	if total, ok := emptyResp["total_hits"].(float64); !ok || total != 0 {
		t.Errorf("目录不存在预期命中 0 条，实际: %v", emptyResp["total_hits"])
	}
}

// fakeClusterManager 记录来自 Worker 的 archive-callback 请求，按路径配置失败序列
type fakeClusterManager struct {
	mu        sync.Mutex
	callbacks []model.ArchiveCallbackReq
	seq       map[string]int
	nextCodes map[string][]int // path -> 按顺序返回的状态码，超出则一律 200
}

func newFakeClusterManager() *fakeClusterManager {
	return &fakeClusterManager{nextCodes: make(map[string][]int), seq: make(map[string]int)}
}

func (m *fakeClusterManager) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cluster/archive-callback" {
			data, _ := io.ReadAll(r.Body)
			var req model.ArchiveCallbackReq
			_ = json.Unmarshal(data, &req)
			m.mu.Lock()
			m.callbacks = append(m.callbacks, req)
			m.seq[r.URL.Path]++
			seq := m.seq[r.URL.Path]
			codes := m.nextCodes[r.URL.Path]
			m.mu.Unlock()
			if seq <= len(codes) {
				w.WriteHeader(codes[seq-1])
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		// heartbeat / alarms / 其他 -> 200
		w.WriteHeader(http.StatusOK)
	})
}

func (m *fakeClusterManager) callbacksOf() []model.ArchiveCallbackReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.ArchiveCallbackReq, len(m.callbacks))
	copy(out, m.callbacks)
	return out
}

func TestHandleStorageUpload_FullPipelineWithManagerCallback(t *testing.T) {
	// 1. 构造假 Manager，记录 archive-callback 请求
	fakeMgr := newFakeClusterManager()
	mgrServer := httptest.NewServer(fakeMgr.handler())
	defer mgrServer.Close()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.ManagerURL = mgrServer.URL
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	// 2. 组织 multipart 上传载荷 (tar.gz 日志包)
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	content := []byte("2026-06-04 10:58:16.123 7f1234567890 -1 osd.0 100 benchmark error occurred\n")
	if err := tw.WriteHeader(&tar.Header{Name: "ceph.log", Mode: 0644, Size: int64(len(content))}); err != nil {
		t.Fatalf("tar WriteHeader failed: %v", err)
	}
	_, _ = tw.Write(content)
	_ = tw.Close()
	_ = gw.Close()

	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	part, err := mw.CreateFormFile("file", "ceph_bundle.tar.gz")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	_, _ = part.Write(buf.Bytes())
	_ = mw.WriteField("archive_id", "arc_upload_001")
	_ = mw.WriteField("username", "admin")
	_ = mw.WriteField("user_id", "usr_admin")
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart writer failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/upload", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)

	w := httptest.NewRecorder()
	agent.handleStorageUpload(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200，实际返回 %d: %s", w.Code, w.Body.String())
	}
	var res struct {
		Status      string `json:"status"`
		ArchiveID   string `json:"archive_id"`
		ExtractPath string `json:"extract_path"`
	}
	if err := json.NewDecoder(w.Body).Decode(&res); err != nil {
		t.Fatalf("Decode response failed: %v", err)
	}
	if res.Status != "extracting" || res.ArchiveID != "arc_upload_001" {
		t.Fatalf("上传响应应为 extracting 状态，实际: %s", w.Body.String())
	}
	expectedExtract := filepath.Join(cfg.DataDir, "users", "admin", "extracted", "arc_upload_001")
	if res.ExtractPath != expectedExtract {
		t.Errorf("extract_path 预期 %s，实际: %s", expectedExtract, res.ExtractPath)
	}

	// 原始归档包应已落盘
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "users", "admin", "archives", "ceph_bundle.tar.gz")); err != nil {
		t.Errorf("压缩包未持久化到硬盘: %v", err)
	}

	// 3. 等待后台异步解包完成，Manager 侧应收到 ready 回调
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, cb := range fakeMgr.callbacksOf() {
			if cb.ArchiveID == "arc_upload_001" && cb.Status == "ready" {
				if cb.FileCount < 1 {
					t.Errorf("ready 回调预期文件数 >=1，实际: %d", cb.FileCount)
				}
				if cb.TotalLines < 1 {
					t.Errorf("ready 回调预期总行数 >=1，实际: %d", cb.TotalLines)
				}
				if _, err := os.Stat(filepath.Join(expectedExtract, "ceph.log")); err != nil {
					t.Errorf("解压目录下未找到 ceph.log: %v", err)
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("30s 内未收到归档包 arc_upload_001 的 ready 状态回调，实际回调: %+v", fakeMgr.callbacksOf())
}

func TestHandleStorageUpload_AuthAndValidationErrors(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)
	target := "/api/worker/storage/upload"

	// 1. 鉴权失败且不落盘
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	part, err := mw.CreateFormFile("file", "evil.tar.gz")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	_, _ = part.Write([]byte("dummy content"))
	_ = mw.WriteField("archive_id", "arc_evil")
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", "wrong-token")
	w := httptest.NewRecorder()
	agent.handleStorageUpload(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无效 Token 预期 401，实际: %d", w.Code)
	}
	if entries, _ := os.ReadDir(filepath.Join(cfg.DataDir, "users")); len(entries) > 0 {
		t.Errorf("未授权上传不应在数据目录创建文件: %v", entries)
	}

	// 2. 方法不允许 -> 405
	w = httptest.NewRecorder()
	agent.handleStorageUpload(w, requestWithToken(http.MethodGet, target, nil, cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 预期 405，实际: %d", w.Code)
	}

	// 3. 缺少 file 字段 -> 400
	body2 := &bytes.Buffer{}
	mw2 := multipart.NewWriter(body2)
	_ = mw2.WriteField("archive_id", "arc_x")
	_ = mw2.Close()
	req2 := httptest.NewRequest(http.MethodPost, target, body2)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	w = httptest.NewRecorder()
	agent.handleStorageUpload(w, req2)
	if w.Code != http.StatusBadRequest {
		t.Errorf("缺少 file 字段预期 400，实际: %d", w.Code)
	}

	// 4. 缺少 archive_id/username -> 400
	body3 := &bytes.Buffer{}
	mw3 := multipart.NewWriter(body3)
	part3, err := mw3.CreateFormFile("file", "log.tar.gz")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	_, _ = part3.Write([]byte("dummy"))
	_ = mw3.Close()
	req3 := httptest.NewRequest(http.MethodPost, target, body3)
	req3.Header.Set("Content-Type", mw3.FormDataContentType())
	req3.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	w = httptest.NewRecorder()
	agent.handleStorageUpload(w, req3)
	if w.Code != http.StatusBadRequest {
		t.Errorf("缺少参数预期 400，实际: %d", w.Code)
	}
}

func TestHandleStorageExtractLogs_Support(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	// 1. 鉴权失败 -> 401
	w := httptest.NewRecorder()
	agent.handleStorageExtractLogs(w, requestWithToken(http.MethodGet, "/api/worker/storage/extract-logs", nil, "wrong-token"))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("无效 Token 预期 401，实际: %d", w.Code)
	}

	// 2. 方法不允许 -> 405
	w = httptest.NewRecorder()
	agent.handleStorageExtractLogs(w, requestWithToken(http.MethodPost, "/api/worker/storage/extract-logs", []byte(""), cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST 预期 405，实际: %d", w.Code)
	}

	// 3. 缺少参数 -> 400
	w = httptest.NewRecorder()
	agent.handleStorageExtractLogs(w, requestWithToken(http.MethodGet, "/api/worker/storage/extract-logs?username=admin", nil, cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("缺少 archive_id 预期 400，实际: %d", w.Code)
	}

	// 4. 正常读取 (无记录时返回空数据与正确的 archive_id)
	w = httptest.NewRecorder()
	agent.handleStorageExtractLogs(w, requestWithToken(http.MethodGet, "/api/worker/storage/extract-logs?username=admin&archive_id=arc_logs_001", nil, cfg.ClusterToken))
	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200，实际: %d %s", w.Code, w.Body.String())
	}
	var resp model.ArchiveExtractLogResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("响应体应为合法 ArchiveExtractLogResponse: %v", err)
	}
	if resp.ArchiveID != "arc_logs_001" {
		t.Errorf("ArchiveID 预期 arc_logs_001，实际: %s", resp.ArchiveID)
	}
}

func TestReportArchiveCallback_RetriesUntilManagerRecovers(t *testing.T) {
	fakeMgr := newFakeClusterManager()
	// 第一次回调返回 500，之后恢复 200，验证失败重试机制
	fakeMgr.nextCodes["/api/cluster/archive-callback"] = []int{500}
	mgrServer := httptest.NewServer(fakeMgr.handler())
	defer mgrServer.Close()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.ManagerURL = mgrServer.URL
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	agent.reportArchiveCallback(&model.ArchiveCallbackReq{ArchiveID: "arc_retry_001", Status: "ready"})

	cbs := fakeMgr.callbacksOf()
	if len(cbs) < 2 {
		t.Fatalf("预期 Manager 首次拒绝后发生重试 (回调次数 >=2)，实际: %d", len(cbs))
	}
	if cbs[0].ArchiveID != "arc_retry_001" || cbs[0].Status != "ready" {
		t.Errorf("回调载荷不符: %+v", cbs[0])
	}
}

func TestSendHeartbeat_ReportsNodeToManager(t *testing.T) {
	var gotHeartbeat atomic.Bool
	var payloadBody []byte
	var mu sync.Mutex

	mgrServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cluster/heartbeat" && r.Header.Get("X-Cluster-Token") == "test-cluster-token" {
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			payloadBody = data
			mu.Unlock()
			gotHeartbeat.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer mgrServer.Close()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.ManagerURL = mgrServer.URL
	cfg.DataDir = t.TempDir()
	cfg.NodeName = "hb-worker"
	agent := NewAgent(cfg)

	agent.sendHeartbeat()

	if !gotHeartbeat.Load() {
		t.Fatal("预期 Manager 收到携带有效 Token 的心跳上报")
	}
	mu.Lock()
	defer mu.Unlock()
	var node model.Node
	if err := json.Unmarshal(payloadBody, &node); err != nil {
		t.Fatalf("心跳载荷应为合法 Node JSON: %v", err)
	}
	if node.ID != agent.nodeID || node.Role != "worker" {
		t.Errorf("心跳节点信息不符: id=%s role=%s", node.ID, node.Role)
	}
	if node.Name != "hb-worker" {
		t.Errorf("心跳节点名称预期 hb-worker，实际: %s", node.Name)
	}
}

func TestHeartbeatLoop_ContextCancelReturns(t *testing.T) {
	// 故意指向不可达地址，验证上报失败也不阻塞循环退出
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.ManagerURL = "http://127.0.0.1:1"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		agent.heartbeatLoop(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
		// 正常退出
	case <-time.After(2 * time.Second):
		t.Fatal("心跳循环未随 Context 取消退出")
	}
}

func TestHandleChartExecute_NativeParserAndGuards(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	extractDir := filepath.Join(cfg.DataDir, "users", "admin", "extracted", "arc_chart_001")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	meminfoContent := `
timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables
2026-09-16 10:00:00 16384000 8192000 12288000 512000 4096000 4096000 4096000 102400 20480 3072000 1024000 1024000 512000 512000 81920
2026-09-16 10:05:00 16384000 2048000 4096000 512000 4096000 4096000 4096000 1024000 204800 8192000 1024000 2048000 1024000 1024000 163840
`
	if err := os.WriteFile(filepath.Join(extractDir, "meminfo.log"), []byte(meminfoContent), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// 1. native:meminfo 原生解析成功
	reqData, _ := json.Marshal(ChartExecReq{
		ExtractPath: extractDir,
		FilePath:    "meminfo.log",
		Rule: &model.ChartScriptRule{
			ID:          "chart_script_meminfo_default",
			Interpreter: "native:meminfo",
		},
	})
	w := httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodPost, "/api/worker/chart/execute", reqData, cfg.ClusterToken))
	if w.Code != http.StatusOK {
		t.Fatalf("预期返回 200，实际: %d %s", w.Code, w.Body.String())
	}
	var resp model.ChartDataResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("响应体应为合法 ChartDataResponse: %v", err)
	}
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("预期 2 个时间点，实际: %v", resp.XAxis.Data)
	}

	// 2. 鉴权失败 -> 401
	w = httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodPost, "/api/worker/chart/execute", []byte(`{}`), "wrong-token"))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("无效 Token 预期 401，实际: %d", w.Code)
	}

	// 3. 非法方法 -> 405
	w = httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodGet, "/api/worker/chart/execute", nil, cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 预期 405，实际: %d", w.Code)
	}

	// 4. 非法 JSON -> 400
	w = httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodPost, "/api/worker/chart/execute", []byte("{bad"), cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("非法 JSON 预期 400，实际: %d", w.Code)
	}

	// 5. 缺少必要参数 -> 400
	w = httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodPost, "/api/worker/chart/execute", []byte(`{"extract_path":"x","file_path":"y"}`), cfg.ClusterToken))
	if w.Code != http.StatusBadRequest {
		t.Errorf("缺少 rule 预期 400，实际: %d", w.Code)
	}

	// 6. 路径越界 -> 403
	evilData, _ := json.Marshal(ChartExecReq{
		ExtractPath: "/etc",
		FilePath:    "passwd",
		Rule:        &model.ChartScriptRule{ID: "x", Interpreter: "native:meminfo"},
	})
	w = httptest.NewRecorder()
	agent.handleChartExecute(w, requestWithToken(http.MethodPost, "/api/worker/chart/execute", evilData, cfg.ClusterToken))
	if w.Code != http.StatusForbidden {
		t.Errorf("路径越界预期 403，实际: %d", w.Code)
	}
}

func TestHandleDecommission_AuthAndMethodGuards(t *testing.T) {
	// 注意：合法 POST 会触发 executeDecommission 的自动退出流程，这里仅覆盖守卫分支
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	// 1. 鉴权失败 -> 401
	w := httptest.NewRecorder()
	agent.handleDecommission(w, requestWithToken(http.MethodPost, "/api/worker/decommission", []byte(""), "wrong-token"))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("无效 Token 预期 401，实际: %d", w.Code)
	}

	// 2. 方法不允许 -> 405
	w = httptest.NewRecorder()
	agent.handleDecommission(w, requestWithToken(http.MethodGet, "/api/worker/decommission", nil, cfg.ClusterToken))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 预期 405，实际: %d", w.Code)
	}

	// 守卫分支不应触发注销状态
	agent.mu.Lock()
	decom := agent.isDecommissioned
	agent.mu.Unlock()
	if decom {
		t.Error("守卫分支不应置位 isDecommissioned")
	}
}
