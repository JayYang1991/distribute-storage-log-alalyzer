package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

func TestSearchWithinArchiveAndFileFilter(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "search_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)

	adminUser, _ := st.GetUserByUsername("admin")
	testToken := "test-session-token-search-001"
	srv.sessions.Store(testToken, adminUser.Username)

	// 构造测试解压目录，写入多个日志文件
	extractDir := filepath.Join(tmpDir, "extracted", "arc-search-01")
	_ = os.MkdirAll(filepath.Join(extractDir, "ceph"), 0755)

	monLog := "2026-09-09 10:00:01 [INF] mon.a started at 192.168.1.10:6789\n2026-09-09 10:00:02 [WRN] slow request 12 ops blocked > 30 sec\n2026-09-09 10:00:03 [ERR] cluster health degraded\n"
	osdLog := "2026-09-09 10:00:01 [INF] osd.0 heartbeat ok\n2026-09-09 10:00:02 [ERR] osd.1 marked down by monitor\n2026-09-09 10:00:03 [WRN] slow request waiting on peering\n"

	_ = os.WriteFile(filepath.Join(extractDir, "ceph", "ceph-mon.log"), []byte(monLog), 0644)
	_ = os.WriteFile(filepath.Join(extractDir, "ceph", "ceph-osd.log"), []byte(osdLog), 0644)

	archive := &model.LogArchive{
		ID:          "arc-search-01",
		Filename:    "ceph_debug_logs.tar.gz",
		Username:    adminUser.Username,
		UserID:      adminUser.ID,
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(archive)

	// 1. 归档包内全局检索 (不指定文件路径)：查找 "slow request"，应该匹配 2 个文件
	qGlobal := model.SearchQuery{
		ArchiveID: archive.ID,
		Keyword:   "slow request",
		Page:      1,
		PageSize:  10,
	}
	body, _ := json.Marshal(qGlobal)
	req := httptest.NewRequest(http.MethodPost, "/api/search", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()

	srv.handleSearch(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("全包检索预期 200，实际: %d, body: %s", w.Code, w.Body.String())
	}

	var respGlobal model.SearchResponse
	_ = json.Unmarshal(w.Body.Bytes(), &respGlobal)
	if respGlobal.TotalHits != 2 {
		t.Fatalf("全包搜索 'slow request' 预期匹配 2 处，实际得到: %d", respGlobal.TotalHits)
	}

	// 2. 指定单个文件检索 (FilePath = "ceph-mon.log")：只在 mon.log 中搜索
	qSingleFile := model.SearchQuery{
		ArchiveID: archive.ID,
		Keyword:   "slow request",
		FilePath:  "ceph-mon.log",
		Page:      1,
		PageSize:  10,
	}
	body, _ = json.Marshal(qSingleFile)
	req = httptest.NewRequest(http.MethodPost, "/api/search", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	w = httptest.NewRecorder()

	srv.handleSearch(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("单文件检索预期 200，实际: %d", w.Code)
	}

	var respSingle model.SearchResponse
	_ = json.Unmarshal(w.Body.Bytes(), &respSingle)
	if respSingle.TotalHits != 1 {
		t.Fatalf("过滤单文件后预期匹配 1 处，实际: %d", respSingle.TotalHits)
	}
	if filepath.Base(respSingle.Hits[0].FilePath) != "ceph-mon.log" {
		t.Errorf("匹配结果文件名预期为 ceph-mon.log，实际: %s", respSingle.Hits[0].FilePath)
	}

	// 3. 级别过滤搜索 (Level = "ERROR")
	qLevel := model.SearchQuery{
		ArchiveID: archive.ID,
		Level:     "ERROR",
		Page:      1,
		PageSize:  10,
	}
	respLevel, err := worker.SearchLogs(extractDir, &qLevel)
	if err != nil {
		t.Fatalf("SearchLogs 失败: %v", err)
	}
	if respLevel.TotalHits != 2 {
		t.Fatalf("级别过滤 ERROR 预期 2 处，实际: %d", respLevel.TotalHits)
	}
}

func TestFileContentPagingAndHasMore(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "content_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)
	adminUser, _ := st.GetUserByUsername("admin")
	testToken := "test-session-token-content-002"
	srv.sessions.Store(testToken, adminUser.Username)

	extractDir := filepath.Join(tmpDir, "extracted", "arc-content-02")
	_ = os.MkdirAll(extractDir, 0755)

	// 写入 20 行日志
	var buffer bytes.Buffer
	for i := 1; i <= 20; i++ {
		buffer.WriteString(filepath.Join("line content", string(rune('A'+i-1))) + "\n")
	}
	_ = os.WriteFile(filepath.Join(extractDir, "audit.log"), buffer.Bytes(), 0644)

	archive := &model.LogArchive{
		ID:          "arc-content-02",
		Filename:    "audit.tar.gz",
		Username:    adminUser.Username,
		UserID:      adminUser.ID,
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(archive)

	// 请求第 1~5 行 (limit=5)
	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc-content-02/file-content?path=audit.log&start_line=1&limit=5&token="+testToken, nil)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("file-content 预期 200，实际: %d, body: %s", w.Code, w.Body.String())
	}

	var data map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &data)
	lines := data["lines"].([]interface{})
	if len(lines) != 5 {
		t.Errorf("预期返回 5 行，实际: %d", len(lines))
	}
	if data["has_more"] != true {
		t.Errorf("还有剩余行时 has_more 预期为 true，实际: %v", data["has_more"])
	}

	// 请求第 16~25 行 (limit=10，后无更多行)
	req2 := httptest.NewRequest(http.MethodGet, "/api/archives/arc-content-02/file-content?path=audit.log&start_line=16&limit=10&token="+testToken, nil)
	w2 := httptest.NewRecorder()
	srv.handleArchiveItem(w2, req2)

	var data2 map[string]interface{}
	_ = json.Unmarshal(w2.Body.Bytes(), &data2)
	lines2 := data2["lines"].([]interface{})
	if len(lines2) != 5 {
		t.Errorf("最后区间预期返回 5 行，实际: %d", len(lines2))
	}
	if data2["has_more"] != false {
		t.Errorf("已到文件末尾 has_more 预期为 false，实际: %v", data2["has_more"])
	}

	// 请求负数 start_line=-5 (小于 4MB 文件直接定位真实文件尾部)
	reqTail := httptest.NewRequest(http.MethodGet, "/api/archives/arc-content-02/file-content?path=audit.log&start_line=-5&limit=5&token="+testToken, nil)
	wTail := httptest.NewRecorder()
	srv.handleArchiveItem(wTail, reqTail)
	if wTail.Code != http.StatusOK {
		t.Fatalf("tail file-content 预期 200，实际: %d, body: %s", wTail.Code, wTail.Body.String())
	}
	var dataTail map[string]interface{}
	_ = json.Unmarshal(wTail.Body.Bytes(), &dataTail)
	if int(dataTail["start_line"].(float64)) != 16 {
		t.Errorf("tail start_line 预期 16，实际: %v", dataTail["start_line"])
	}
	if int(dataTail["total_lines"].(float64)) != 20 {
		t.Errorf("tail total_lines 预期 20，实际: %v", dataTail["total_lines"])
	}
	tailLines := dataTail["lines"].([]interface{})
	if len(tailLines) != 5 {
		t.Errorf("tail 预期返回 5 行，实际: %d", len(tailLines))
	}
	if dataTail["has_more"] != false {
		t.Errorf("tail has_more 预期为 false，实际: %v", dataTail["has_more"])
	}

	// 请求超长负数 start_line=-50 (超出总行数时应回退到第 1 行)
	reqTailOver := httptest.NewRequest(http.MethodGet, "/api/archives/arc-content-02/file-content?path=audit.log&start_line=-50&limit=50&token="+testToken, nil)
	wTailOver := httptest.NewRecorder()
	srv.handleArchiveItem(wTailOver, reqTailOver)
	if wTailOver.Code != http.StatusOK {
		t.Fatalf("tail overflow file-content 预期 200，实际: %d, body: %s", wTailOver.Code, wTailOver.Body.String())
	}
	var dataTailOver map[string]interface{}
	_ = json.Unmarshal(wTailOver.Body.Bytes(), &dataTailOver)
	if int(dataTailOver["start_line"].(float64)) != 1 {
		t.Errorf("tail overflow start_line 预期 1，实际: %v", dataTailOver["start_line"])
	}
	if int(dataTailOver["total_lines"].(float64)) != 20 {
		t.Errorf("tail overflow total_lines 预期 20，实际: %v", dataTailOver["total_lines"])
	}
	tailOverLines := dataTailOver["lines"].([]interface{})
	if len(tailOverLines) != 20 {
		t.Errorf("tail overflow 预期返回 20 行，实际: %d", len(tailOverLines))
	}
	if dataTailOver["has_more"] != false {
		t.Errorf("tail overflow has_more 预期为 false，实际: %v", dataTailOver["has_more"])
	}
}

func TestSingleFileLargeSearchAndLastLineLoop(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "large_search_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)
	adminUser, _ := st.GetUserByUsername("admin")
	testToken := "test-session-large-001"
	srv.sessions.Store(testToken, adminUser.Username)

	extractDir := filepath.Join(tmpDir, "extracted", "arc-large-01")
	_ = os.MkdirAll(extractDir, 0755)

	// 生成 3000 行日志，其中偶数行包含 TARGET_KEYWORD，共 1500 处匹配 (超过原 1000 上限)
	// 第 2 行为首个匹配行，第 3000 行为末尾最后一个匹配行
	var buf bytes.Buffer
	for i := 1; i <= 3000; i++ {
		if i%2 == 0 {
			buf.WriteString(fmt.Sprintf("%05d: 2026-09-28 10:00:00 [ERROR] disk timeout TARGET_KEYWORD task-%d\n", i, i))
		} else {
			buf.WriteString(fmt.Sprintf("%05d: 2026-09-28 10:00:00 [INFO] normal heartbeat task-%d\n", i, i))
		}
	}
	_ = os.WriteFile(filepath.Join(extractDir, "storage.log"), buf.Bytes(), 0644)

	archive := &model.LogArchive{
		ID:          "arc-large-01",
		Filename:    "storage.tar.gz",
		Username:    adminUser.Username,
		UserID:      adminUser.ID,
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(archive)

	// 单文件全量检索 (page=1, page_size=20000)
	q := model.SearchQuery{
		ArchiveID: archive.ID,
		Keyword:   "TARGET_KEYWORD",
		FilePath:  "storage.log",
		Page:      1,
		PageSize:  20000,
	}
	body, _ := json.Marshal(q)
	req := httptest.NewRequest(http.MethodPost, "/api/search", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()

	srv.handleSearch(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("单文件全量搜索预期 200，实际: %d, body: %s", w.Code, w.Body.String())
	}

	var resp model.SearchResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	if resp.TotalHits != 1500 {
		t.Fatalf("单文件搜索总命中数预期 1500 处，实际得到: %d (可能被截断)", resp.TotalHits)
	}
	if len(resp.Hits) != 1500 {
		t.Fatalf("单文件大配额检索返回 hits 预期 1500 处，实际得到: %d", len(resp.Hits))
	}

	// 验证第 1 个匹配行与最后一个匹配行
	firstHit := resp.Hits[0]
	lastHit := resp.Hits[len(resp.Hits)-1]

	if firstHit.LineNumber != 2 {
		t.Errorf("首个匹配行号预期为 2，实际为: %d", firstHit.LineNumber)
	}
	if lastHit.LineNumber != 3000 {
		t.Errorf("全文件最后一个匹配行号预期为 3000，实际为: %d", lastHit.LineNumber)
	}
}

func TestHandleArchiveFileContent_RemoteWorkerErrorsPropagated(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建测试 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)
	testToken := "remote_content_err_token"
	adminUser := &model.User{ID: "usr_admin", Username: "admin", Role: model.RoleAdmin, Status: "active"}
	_ = st.SaveUser(adminUser)
	srv.sessions.Store(testToken, adminUser.Username)

	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "worker disk io error", http.StatusInternalServerError)
	}))
	defer mockWorker.Close()

	host, portStr, err := net.SplitHostPort(mockWorker.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)

	// 即使本地磁盘存在同名路径，远程归档失败时也不得静默回退读取本地文件，而必须透传存储节点错误
	localDir := filepath.Join(tmpDir, "shadow_extract")
	_ = os.MkdirAll(localDir, 0755)
	_ = os.WriteFile(filepath.Join(localDir, "app.log"), []byte("should not leak local file\n"), 0644)

	archive := &model.LogArchive{
		ID:              "arc-remote-err-01",
		Filename:        "remote.tar.gz",
		Username:        adminUser.Username,
		UserID:          adminUser.ID,
		Format:          "tar.gz",
		Status:          "ready",
		ExtractPath:     localDir,
		StorageNodeID:   "worker_remote_1",
		StorageNodeIP:   host,
		StorageNodePort: port,
		UploadTime:      time.Now(),
	}
	_ = st.SaveArchive(archive)

	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc-remote-err-01/file-content?path=app.log&start_line=1&limit=10&token="+testToken, nil)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("预期透传远程 Worker 500 错误，实际 status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "worker disk io error") {
		t.Fatalf("预期返回体包含远程错误信息 'worker disk io error'，实际 body=%s", w.Body.String())
	}
}
