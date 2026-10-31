package manager

import (
	"context"
	"encoding/json"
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
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func diagnosisFileFixture(t *testing.T) (*Server, *diagnosis.Task, string) {
	t.Helper()
	s, _ := diagnosisServer(t)
	a, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		"node-a/storage.log": "2026-10-20 09:00:00 INFO disk ready\n2026-10-20 10:00:00 ERROR disk timeout\n2026-10-20 10:01:00 ERROR disk timeout\n",
		"node-b/storage.log": "2026-10-20 09:00:00 INFO disk ready\n2026-10-20 10:00:00 ERROR disk reset\n",
		"node-a/app.conf":    "timeout=10\nmode=fast\n", "node-b/app.conf": "timeout=20\nmode=fast\n",
		"hidden/secret.log":  "2026-10-20 10:00:00 ERROR private disk timeout\n",
		"storage.log.secret": "2026-10-20 10:00:00 ERROR private disk timeout\n",
	} {
		full := filepath.Join(a.ExtractPath, file)
		if err = os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", "storage 节点异常，存储写入超时", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	return s, task, a.ExtractPath
}

func diagnosisCall(t *testing.T, s *Server, task *diagnosis.Task, req diagnosis.ToolRequest) map[string]any {
	t.Helper()
	raw, err := s.diagnosisTool(context.Background(), task.JobID, task.Run.ID, task.Run.RuntimeID, req)
	if err != nil {
		t.Fatal(req.Name, err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDiagnosisFileDiscoveryAndGlobalSearch(t *testing.T) {
	s, task, root := diagnosisFileFixture(t)
	if diagnosis.FindTool(task.Tools, "find_files") == nil || diagnosis.FindTool(task.Tools, "compare_time_ranges") == nil {
		t.Fatal("task lacks server tool catalog")
	}
	listing := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "list_directory"})
	encoded, _ := json.Marshal(listing)
	if strings.Contains(string(encoded), "hidden") || strings.Contains(string(encoded), "private.log") || strings.Contains(string(encoded), root) || listing["total"] != float64(3) {
		t.Fatal("directory scope leak", string(encoded))
	}
	found := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "find_files", Pattern: "*.log", Query: "node-", Limit: 1})
	if found["total"] != float64(2) || found["has_more"] != true || found["next_offset"] != float64(1) {
		t.Fatal("missing file pagination", found)
	}
	found = diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "find_files", Pattern: "*.LOG", Path: "node-b"})
	if found["total"] != float64(1) {
		t.Fatal("case-insensitive glob failed", found)
	}
	found = diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "find_files", Pattern: "**/storage.log"})
	if found["total"] != float64(3) {
		t.Fatal("double-star recursive glob failed", found)
	}
	first := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "global_search", Terms: []string{"disk", "timeout"}, Operator: "AND", Limit: 1})
	meta := first["details"].(map[string]any)
	if meta["total_hits"] != float64(2) || meta["has_more"] != true || meta["next_page"] != float64(2) || meta["scope_file_count"] != float64(5) {
		t.Fatal("search leaked suffix files or lost pagination", first)
	}
	second := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "global_search", Terms: []string{"disk", "timeout"}, Operator: "AND", Limit: 1, Page: 2})
	if second["details"].(map[string]any)["has_more"] != false {
		t.Fatal("search page did not advance")
	}
	regex := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "search_logs", Query: "timeout|reset", IsRegex: true, Level: "ERROR"})
	if regex["details"].(map[string]any)["total_hits"] != float64(3) {
		t.Fatal("regex/level not applied", regex)
	}
	window := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "read_log_context", File: "node-a/storage.log", StartLine: 1, LineCount: 1})
	if window["details"].(map[string]any)["next_start_line"] != float64(2) {
		t.Fatal("read continuation missing", window)
	}
	for _, bad := range []diagnosis.ToolRequest{{Name: "find_files", Pattern: "["}, {Name: "list_directory", Path: "../hidden"}, {Name: "search_logs", File: "storage.log.secret", Query: "private"}, {Name: "search_logs", Query: "[", IsRegex: true}, {Name: "search_logs", Operator: "XOR", Query: "disk"}} {
		if _, err := s.diagnosisTool(context.Background(), task.JobID, task.Run.ID, task.Run.RuntimeID, bad); err == nil {
			t.Fatal("invalid or unauthorized call succeeded", bad)
		}
	}
}

func TestDiagnosisFileDiffAndExistingEngines(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	result := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "compare_files", File: "node-a/storage.log", FileB: "node-b/storage.log", LineCount: 2})
	meta := result["details"].(map[string]any)
	if meta["left_has_more"] != true || len(meta["operations"].([]any)) != 3 || len(meta["evidence_ids"].([]any)) != 2 {
		t.Fatal("wrong line diff", result)
	}
	stored, err := s.store.GetDiagnosis(task.JobID)
	if err != nil || len(stored.Evidence) != 2 {
		t.Fatal("diff evidence not persisted", err)
	}
	for _, id := range meta["evidence_ids"].([]any) {
		found := false
		for _, e := range stored.Evidence {
			if e.ID == id {
				found = true
			}
		}
		if !found {
			t.Fatal("returned provisional evidence ID", id)
		}
	}
	for _, req := range []diagnosis.ToolRequest{{Name: "compare_files", File: "node-a/storage.log", FileB: "private.log"}, {Name: "compare_scopes", Path: "", PathB: "node-b"}} {
		if _, err = s.diagnosisTool(context.Background(), task.JobID, task.Run.ID, task.Run.RuntimeID, req); err == nil {
			t.Fatal("diff expanded scope", req)
		}
	}
	timed := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "compare_time_ranges", File: "node-a/storage.log", StartTime: "2026-10-20 09:00:00", EndTime: "2026-10-20 09:59:59", StartTimeB: "2026-10-20 10:00:00", EndTimeB: "2026-10-20 10:10:00"})
	report := timed["details"].(map[string]any)["report"].(map[string]any)
	if report["total_lines_a"] != float64(1) || report["total_lines_b"] != float64(2) {
		t.Fatal("time range engine not used", report)
	}
	scopes := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "compare_scopes", Path: "node-a", PathB: "node-b"})
	report = scopes["details"].(map[string]any)["report"].(map[string]any)
	if report["config_diff"] == nil || report["total_files_a"] != float64(2) {
		t.Fatal("scope/config engine not used", report)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.CompareFileTimeRangesWithOptionsContext(ctx, "archive", "node-a/storage.log", "2026-10-20 09:00:00", "", "2026-10-20 10:00:00", "", nil); err != context.Canceled {
		t.Fatal("diff ignored cancellation", err)
	}
	limited := &model.User{Role: "user", Permissions: []string{model.PermArchiveView}}
	if diagnosis.FindTool(diagnosisToolsForOwner(limited), "compare_files") != nil {
		t.Fatal("catalog advertised forbidden diff")
	}
}

func TestDiagnosisGlobalSearchBatchesAndTimeBounds(t *testing.T) {
	j := &model.DiagnosisJob{ID: "job", ArchiveID: "archive", WindowStart: "2026-10-20 09:00:00", WindowEnd: "2026-10-20 11:00:00"}
	files := []string{}
	for n := 0; n < 600; n++ {
		files = append(files, fmt.Sprintf("node/%04d.log", n))
	}
	q, meta, err := diagnosisSearchQuery(j, diagnosis.ToolRequest{Name: "global_search", Query: "disk"}, files)
	if err != nil || len(q.FilePaths) != 512 || !q.ExactFilePaths || meta["next_file_offset"] != 512 {
		t.Fatal("search batch not bounded", meta, err)
	}
	q, meta, err = diagnosisSearchQuery(j, diagnosis.ToolRequest{Name: "global_search", Query: "disk", FileOffset: 512}, files)
	if err != nil || len(q.FilePaths) != 88 || meta["has_more_files"] != false {
		t.Fatal("last batch lost", meta, err)
	}
	if _, _, err = diagnosisSearchQuery(j, diagnosis.ToolRequest{Query: "disk", StartTime: "2026-10-20 08:00:00"}, files); err == nil {
		t.Fatal("search widened job time window")
	}
	q, _, err = diagnosisSearchQuery(j, diagnosis.ToolRequest{Query: "disk | timeout"}, files)
	if err != nil || len(q.NormalizedTerms()) != 1 {
		t.Fatal("literal query implicitly broadened to OR", q, err)
	}
	if _, _, err = diagnosisSearchQuery(j, diagnosis.ToolRequest{Terms: []string{" "}}, files); err == nil {
		t.Fatal("empty terms expanded to all content")
	}
}

func TestDiagnosisToolsUseWorkerAndRejectLegacySearch(t *testing.T) {
	s, task, local := diagnosisFileFixture(t)
	a, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	var legacy atomic.Bool
	remotePath := "/worker-only/nonexistent-on-manager"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Cluster-Token") != s.cfg.ClusterToken {
			t.Error("missing cluster auth")
		}
		switch r.URL.Path {
		case "/api/worker/storage/files":
			var files []*model.LogFileItem
			if err := filepath.Walk(local, func(file string, info os.FileInfo, e error) error {
				if e != nil {
					return e
				}
				rel, _ := filepath.Rel(local, file)
				if rel != "." {
					files = append(files, &model.LogFileItem{RelativePath: rel, Size: info.Size(), ModTime: info.ModTime(), IsDirectory: info.IsDir()})
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(files)
		case "/api/worker/tasks/search":
			var body struct {
				ExtractDir string            `json:"extract_dir"`
				Query      model.SearchQuery `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body.ExtractDir != remotePath || !body.Query.ExactFilePaths {
				t.Error("wrong remote scope")
			}
			out, e := worker.SearchLogsContext(r.Context(), local, &body.Query)
			if e != nil {
				t.Error(e)
				return
			}
			if legacy.Load() {
				out.ExactFilePaths = false
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/api/worker/storage/file-content":
			start, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
			lines, more, _, e := worker.ReadFileLinesWithIndex(filepath.Join(local, r.URL.Query().Get("path")), start, 100)
			if e != nil {
				t.Error(e)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"lines": lines, "has_more": more})
		case "/api/worker/storage/download-file":
			http.ServeFile(w, r, filepath.Join(local, r.URL.Query().Get("path")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer remote.Close()
	u, _ := url.Parse(remote.URL)
	port, _ := strconv.Atoi(u.Port())
	a.ExtractPath = remotePath
	a.StorageNodeIP = u.Hostname()
	a.StorageNodePort = port
	a.StorageNodeID = "worker"
	if err = s.store.SaveArchive(a); err != nil {
		t.Fatal(err)
	}
	result := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "global_search", Terms: []string{"disk", "timeout"}, Operator: "AND"})
	if result["details"].(map[string]any)["total_hits"] != float64(2) {
		t.Fatal("wrong remote search", result)
	}
	diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "compare_files", File: "node-a/storage.log", FileB: "node-b/storage.log"})
	scopes := diagnosisCall(t, s, task, diagnosis.ToolRequest{Name: "compare_scopes", Path: "node-a", PathB: "node-b"})
	if scopes["details"].(map[string]any)["report"].(map[string]any)["config_diff"] == nil {
		t.Fatal("remote configs were silently skipped")
	}
	encoded, _ := json.Marshal(scopes)
	if strings.Contains(string(encoded), remotePath) || strings.Contains(string(encoded), local) || strings.Contains(string(encoded), "single_file_ai_") {
		t.Fatal("derived report exposed a storage or temporary OS path", string(encoded))
	}
	legacy.Store(true)
	if _, err = s.diagnosisTool(context.Background(), task.JobID, task.Run.ID, task.Run.RuntimeID, diagnosis.ToolRequest{Name: "global_search", Query: "timeout"}); err == nil || !strings.Contains(err.Error(), "upgrade Worker") {
		t.Fatal("legacy Worker silently widened search", err)
	}
	if _, err = os.Stat(remotePath); !os.IsNotExist(err) {
		t.Fatal("test did not use a remote-only path")
	}
}

func TestDiagnosisRemoteConfigMaterializationBudget(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	_ = task
	a := &model.LogArchive{StorageNodeIP: "worker", StorageNodePort: 1, StorageNodeID: "worker"}
	_, cleanup, err := s.diagnosisConfigRoot(context.Background(), a, []*model.LogFileItem{{RelativePath: "../secret", Size: 1}}, "", "")
	cleanup()
	if err == nil {
		t.Fatal("unsafe remote staging path")
	}
	files := []*model.LogFileItem{}
	for n := 0; n < 257; n++ {
		files = append(files, &model.LogFileItem{RelativePath: fmt.Sprintf("a/%d.conf", n), Size: 1})
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, err = s.diagnosisConfigRoot(ctx, a, files, "a", "a"); err == nil || !strings.Contains(err.Error(), "256") {
		t.Fatal("unbounded remote config materialization", err)
	}
}

func TestSearchLogsWithContextLines(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	// node-a/storage.log 有 3 行：
	// L1: 2026-10-20 09:00:00 INFO disk ready
	// L2: 2026-10-20 10:00:00 ERROR disk timeout
	// L3: 2026-10-20 10:01:00 ERROR disk timeout
	// 搜索 "disk timeout"，开启 context_lines: 1
	res := diagnosisCall(t, s, task, diagnosis.ToolRequest{
		Name:         "search_logs",
		File:         "node-a/storage.log",
		Query:        "disk timeout",
		ContextLines: 1,
	})
	evidences, ok := res["evidence"].([]any)
	if !ok || len(evidences) == 0 {
		t.Fatalf("expected merged context evidence, got %v", res)
	}
	firstEv := evidences[0].(map[string]any)
	content := firstEv["content"].(string)
	// 验证包含了前一行 (disk ready)
	if !strings.Contains(content, "disk ready") {
		t.Fatalf("expected context_lines to include preceding line 'disk ready', got: %s", content)
	}
	if firstEv["line_start"].(float64) != 1 {
		t.Fatalf("expected line_start to be 1, got %v", firstEv["line_start"])
	}
}

func TestReadLogContextTailNegativeLine(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	// 测试 start_line = -2 (读取末尾 2 行)
	res := diagnosisCall(t, s, task, diagnosis.ToolRequest{
		Name:      "read_log_context",
		File:      "node-a/storage.log",
		StartLine: -2,
		LineCount: 10,
	})
	details := res["details"].(map[string]any)
	actualStart, ok := details["actual_start_line"].(float64)
	if !ok || actualStart != 2 {
		t.Fatalf("expected actual_start_line to be 2 for tail -2 of 3-line file, got %v", details["actual_start_line"])
	}
	evidences := res["evidence"].([]any)
	if len(evidences) == 0 {
		t.Fatal("expected evidence generated for tail read")
	}
	ev := evidences[0].(map[string]any)
	if ev["line_start"].(float64) != 2 {
		t.Fatalf("expected evidence line_start to be positive 2, got %v", ev["line_start"])
	}
}

func TestReadLogByTimeAndClockSkewHint(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	// 1. 命中时间点 10:00:00
	hitRes := diagnosisCall(t, s, task, diagnosis.ToolRequest{
		Name:      "read_log_by_time",
		File:      "node-a/storage.log",
		Timestamp: "2026-10-20 10:00:00",
		WindowSec: 30,
	})
	evidences, ok := hitRes["evidence"].([]any)
	if !ok || len(evidences) == 0 {
		t.Fatalf("expected hit evidence for 10:00:00, got %v", hitRes)
	}
	ev := evidences[0].(map[string]any)
	if !strings.Contains(ev["content"].(string), "disk timeout") {
		t.Fatalf("expected evidence to contain 'disk timeout', got %s", ev["content"])
	}

	// 2. 偏离时间点 10:05:00 (无命中，但应返回 clock_skew_hint)
	missRes := diagnosisCall(t, s, task, diagnosis.ToolRequest{
		Name:      "read_log_by_time",
		File:      "node-a/storage.log",
		Timestamp: "2026-10-20 10:05:00",
		WindowSec: 10,
	})
	details := missRes["details"].(map[string]any)
	skewHint, _ := details["clock_skew_hint"].(string)
	if !strings.Contains(skewHint, "时钟偏移") {
		t.Fatalf("expected clock skew hint when time misses, got: %s", skewHint)
	}
}

func TestAggregateLogPatternTool(t *testing.T) {
	s, task, extractPath := diagnosisFileFixture(t)
	// 覆盖已授权的 node-a/storage.log 内容进行耗时与 osd 分组测试
	testLog := "node-a/storage.log"
	testContent := "2026-10-20 10:00:00 osd.1 op slow request latency=10.5ms\n" +
		"2026-10-20 10:00:01 osd.1 op slow request latency=50.2ms\n" +
		"2026-10-20 10:00:02 osd.1 op slow request latency=200.0ms\n" +
		"2026-10-20 10:00:03 osd.2 op slow request latency=15.0ms\n" +
		"2026-10-20 10:00:04 osd.2 op slow request latency=30.0ms\n"
	if err := os.WriteFile(filepath.Join(extractPath, testLog), []byte(testContent), 0600); err != nil {
		t.Fatal(err)
	}

	res := diagnosisCall(t, s, task, diagnosis.ToolRequest{
		Name:        "aggregate_log_pattern",
		File:        testLog,
		Pattern:     `osd\.(?P<osd_id>\d+).*?latency=(?P<lat>\d+\.\d+)ms`,
		GroupBy:     "osd_id",
		MetricField: "lat",
		Limit:       10,
	})

	details, ok := res["details"].(map[string]any)
	if !ok {
		t.Fatalf("expected details in response: %v", res)
	}
	groups, ok := details["groups"].([]any)
	if !ok || len(groups) != 2 {
		t.Fatalf("expected 2 groups (osd.1 and osd.2), got: %v", details["groups"])
	}

	// 验证第一组 osd.1 (count=3)
	firstGroup := groups[0].(map[string]any)
	if firstGroup["key"] != "1" {
		t.Fatalf("expected first group key to be '1', got %v", firstGroup["key"])
	}
	if firstGroup["count"].(float64) != 3 {
		t.Fatalf("expected osd.1 count to be 3, got %v", firstGroup["count"])
	}
	stats := firstGroup["numeric_stats"].(map[string]any)
	if stats["max"].(float64) != 200.0 || stats["min"].(float64) != 10.5 {
		t.Fatalf("expected min=10.5 max=200.0, got: %v", stats)
	}

	// 验证自动生成了 sample_evidence_id 与 max_value_evidence_id
	sampleEvID, _ := firstGroup["sample_evidence_id"].(string)
	maxEvID, _ := firstGroup["max_value_evidence_id"].(string)
	if sampleEvID == "" || maxEvID == "" {
		t.Fatalf("expected evidence IDs generated, got sample=%s max=%s", sampleEvID, maxEvID)
	}

	// 确认证据真实保存在 job.Evidence 中
	jFresh, _ := s.store.GetDiagnosis(task.JobID)
	foundSample := false
	foundMax := false
	for _, ev := range jFresh.Evidence {
		if ev.ID == sampleEvID {
			foundSample = true
		}
		if ev.ID == maxEvID {
			foundMax = true
		}
	}
	if !foundSample || !foundMax {
		t.Fatalf("evidence not found in job.Evidence: sampleFound=%t, maxFound=%t", foundSample, foundMax)
	}
}
