package worker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestIsTimestampInWindow(t *testing.T) {
	// 1. Both empty -> always in window
	if !IsTimestampInWindow("2026-10-01 10:00:00", "", "") {
		t.Error("expected true when start and end are empty")
	}

	// 2. Start time filter
	if !IsTimestampInWindow("2026-10-01 10:00:00", "2026-10-01 09:00:00", "") {
		t.Error("expected true when ts >= startTime")
	}
	if IsTimestampInWindow("2026-10-01 08:00:00", "2026-10-01 09:00:00", "") {
		t.Error("expected false when ts < startTime")
	}

	// 3. End time filter
	if !IsTimestampInWindow("2026-10-01 10:00:00", "", "2026-10-01 11:00:00") {
		t.Error("expected true when ts <= endTime")
	}
	if IsTimestampInWindow("2026-10-01 12:00:00", "", "2026-10-01 11:00:00") {
		t.Error("expected false when ts > endTime")
	}

	// 4. Both bounded
	if !IsTimestampInWindow("2026-10-01 10:30:00", "2026-10-01 10:00:00", "2026-10-01 11:00:00") {
		t.Error("expected true when in interval")
	}
}

func TestIsValidDeviceName(t *testing.T) {
	cases := []struct {
		dev      string
		expected bool
	}{
		{"sda", true},
		{"sdb1", true},
		{"nvme0n1", true},
		{"dm-0", true},
		{"/dev/sda", true},
		{"", false},
		{"   ", false},
		{"123", false}, // doesn't start with letter or '/'
		{"dev:0", false}, // contains ':'
		{"dev[0]", false}, // contains '['
		{"device", false}, // in reservedDeviceNames
	}

	for _, c := range cases {
		got := isValidDeviceName(c.dev)
		if got != c.expected {
			t.Errorf("isValidDeviceName(%q) = %v, expected %v", c.dev, got, c.expected)
		}
	}
}

func TestIsHexAddr(t *testing.T) {
	cases := []struct {
		s        string
		expected bool
	}{
		{"0x1234abcd", true},
		{"0XFFFF", true},
		{"deadbeef", true},
		{"0x12", false}, // too short (< 4 chars)
		{"xyz123", false}, // contains non-hex chars
		{"", false},
	}

	for _, c := range cases {
		got := isHexAddr(c.s)
		if got != c.expected {
			t.Errorf("isHexAddr(%q) = %v, expected %v", c.s, got, c.expected)
		}
	}
}

func TestPushToRing(t *testing.T) {
	var ring []string

	// maxCap <= 0 does nothing
	pushToRing(&ring, "line0", 0)
	if len(ring) != 0 {
		t.Error("pushToRing with maxCap 0 should not append")
	}

	// append up to capacity
	pushToRing(&ring, "line1", 3)
	pushToRing(&ring, "line2", 3)
	pushToRing(&ring, "line3", 3)
	if len(ring) != 3 || ring[0] != "line1" || ring[2] != "line3" {
		t.Errorf("unexpected ring content: %v", ring)
	}

	// rollover pushes out the oldest line
	pushToRing(&ring, "line4", 3)
	if len(ring) != 3 || ring[0] != "line2" || ring[2] != "line4" {
		t.Errorf("expected ring rollover: %v", ring)
	}
}

func TestMatchCustomPrefixKey(t *testing.T) {
	// empty prefixes
	key, ok := matchCustomPrefixKey("app.log", nil)
	if ok || key != "" {
		t.Errorf("expected false for empty prefixes, got %s, %v", key, ok)
	}

	// matching prefix
	prefixes := []string{"syslog", "dmesg"}
	matchedKey, ok := matchCustomPrefixKey("syslog-2026-10-01.log", prefixes)
	if !ok || matchedKey != "syslog" {
		t.Errorf("expected match on syslog, got %s (ok=%v)", matchedKey, ok)
	}
}

func TestChartCacheHelpers(t *testing.T) {
	tmpDir := t.TempDir()
	dummyFile := filepath.Join(tmpDir, "sample.log")
	if err := os.WriteFile(dummyFile, []byte("data"), 0644); err != nil {
		t.Fatalf("failed to write dummy file: %v", err)
	}

	fi, err := os.Stat(dummyFile)
	if err != nil {
		t.Fatalf("failed to stat dummy file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "script_01",
		Interpreter: "/usr/bin/python3",
	}

	cacheKey := computeChartCacheKey(dummyFile, fi, rule, "latency", "2026-10-01 10:00:00", "2026-10-01 11:00:00", 1000)
	if cacheKey == "" {
		t.Error("expected non-empty cache key")
	}

	// CleanAllChartDiskCaches
	CleanAllChartDiskCaches() // should run without panic
}

func TestAgent_HTTPHandlers(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "worker-test-node"
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token"

	agent := NewAgent(cfg)

	// 1. handleHealth
	reqHealth := httptest.NewRequest("GET", "/health", nil)
	recHealth := httptest.NewRecorder()
	agent.handleHealth(recHealth, reqHealth)
	if recHealth.Code != http.StatusOK {
		t.Errorf("expected 200 from handleHealth, got %d", recHealth.Code)
	}
	var healthResp map[string]interface{}
	if err := json.Unmarshal(recHealth.Body.Bytes(), &healthResp); err != nil || healthResp["status"] != "ok" {
		t.Errorf("unexpected health body: %s", recHealth.Body.String())
	}

	// 2. handleHealthz
	reqHealthz := httptest.NewRequest("GET", "/healthz", nil)
	recHealthz := httptest.NewRecorder()
	agent.handleHealthz(recHealthz, reqHealthz)
	if recHealthz.Code != http.StatusOK {
		t.Errorf("expected 200 from handleHealthz, got %d", recHealthz.Code)
	}

	// 3. handleReadyz
	reqReadyz := httptest.NewRequest("GET", "/readyz", nil)
	recReadyz := httptest.NewRecorder()
	agent.handleReadyz(recReadyz, reqReadyz)
	if recReadyz.Code != http.StatusOK {
		t.Errorf("expected 200 from handleReadyz, got %d", recReadyz.Code)
	}

	// 4. RecordSearchMetrics & handleMetrics
	agent.RecordSearchMetrics(150 * time.Millisecond)
	reqMetrics := httptest.NewRequest("GET", "/metrics", nil)
	recMetrics := httptest.NewRecorder()
	agent.handleMetrics(recMetrics, reqMetrics)
	if recMetrics.Code != http.StatusOK {
		t.Errorf("expected 200 from handleMetrics, got %d", recMetrics.Code)
	}
	if !strings.Contains(recMetrics.Body.String(), "dist_log_worker_search_tasks_total") {
		t.Errorf("expected dist_log_worker_search_tasks_total in metrics, got %s", recMetrics.Body.String())
	}

	// 5. handleStorageFiles and handleStorageTreeNodes
	extractDir := filepath.Join(tmpDir, "extract_arc1")
	if err := os.MkdirAll(filepath.Join(extractDir, "sub"), 0755); err != nil {
		t.Fatalf("failed to create extract dir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(extractDir, "log1.txt"), []byte("log1"), 0644)
	_ = os.WriteFile(filepath.Join(extractDir, "sub", "log2.txt"), []byte("log2"), 0644)

	// Auth header required for cluster endpoints
	reqFiles := httptest.NewRequest("GET", "/api/worker/storage/files?archive_id=arc1&extract_path="+extractDir, nil)
	reqFiles.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	recFiles := httptest.NewRecorder()
	agent.handleStorageFiles(recFiles, reqFiles)
	if recFiles.Code != http.StatusOK {
		t.Errorf("expected 200 from handleStorageFiles, got %d: %s", recFiles.Code, recFiles.Body.String())
	}
	var files []*model.LogFileItem
	if err := json.Unmarshal(recFiles.Body.Bytes(), &files); err != nil || len(files) < 2 {
		t.Errorf("expected files in extractDir, got %d files, err: %v", len(files), err)
	}

	// Tree nodes
	reqTree := httptest.NewRequest("GET", "/api/worker/storage/treenodes?archive_id=arc1&extract_path="+extractDir+"&dir=.", nil)
	reqTree.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	recTree := httptest.NewRecorder()
	agent.handleStorageTreeNodes(recTree, reqTree)
	if recTree.Code != http.StatusOK {
		t.Errorf("expected 200 from handleStorageTreeNodes, got %d: %s", recTree.Code, recTree.Body.String())
	}
}

func TestComputeChunkStartLines(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "multiline.log")
	content := "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\n"
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// 1. Single chunk offset
	lines1 := ComputeChunkStartLines(logFile, []int64{0})
	if len(lines1) != 1 || lines1[0] != 1 {
		t.Errorf("expected single chunk line 1, got %v", lines1)
	}

	// 2. Multiple chunk offsets
	lines2 := ComputeChunkStartLines(logFile, []int64{0, 15, 30})
	if len(lines2) != 3 || lines2[0] != 1 {
		t.Errorf("unexpected chunk lines: %v", lines2)
	}
	if lines2[1] <= 1 || lines2[2] <= lines2[1] {
		t.Errorf("expected monotonically increasing line numbers, got %v", lines2)
	}

	// 3. Non-existent file fallback
	linesErr := ComputeChunkStartLines(filepath.Join(tmpDir, "missing.log"), []int64{0, 10})
	if len(linesErr) != 2 || linesErr[0] != 1 {
		t.Errorf("expected fallback for missing file, got %v", linesErr)
	}
}

func TestDetectLogLevelAndMatch(t *testing.T) {
	cases := []struct {
		line     string
		expected string
	}{
		{"2026-10-01 [FATAL] server crash", "FATAL"},
		{"2026-10-01 [CRITICAL] disk full", "FATAL"},
		{"2026-10-01 [ERROR] io failure", "ERROR"},
		{"2026-10-01 [WARN] slow query", "WARN"},
		{"2026-10-01 [INFO] connected", "INFO"},
		{"2026-10-01 [DEBUG] dumping state", "DEBUG"},
		{"2026-10-01 FATAL: out of memory", "FATAL"},
		{"2026-10-01 ERROR: retry failed", "ERROR"},
		{"2026-10-01 WARN: latency high", "WARN"},
		{"2026-10-01 INFO: heartbeat ok", "INFO"},
		{"2026-10-01 DEBUG: trace dump", "DEBUG"},
		{"2026-10-01 unformatted message with TRACE", "TRACE"},
		{"2026-10-01 general message", "INFO"},
	}

	for _, c := range cases {
		lvl := detectLogLevel(c.line)
		if lvl != c.expected {
			t.Errorf("detectLogLevel(%q) = %q, expected %q", c.line, lvl, c.expected)
		}
	}

	// matchLogLevel tests
	if !matchLogLevel("FATAL", "ERROR") {
		t.Error("FATAL should match ERROR filter")
	}
	if !matchLogLevel("ERROR", "ERROR") {
		t.Error("ERROR should match ERROR filter")
	}
	if !matchLogLevel("CRITICAL", "ERROR") {
		t.Error("CRITICAL should match ERROR filter")
	}
	if matchLogLevel("INFO", "ERROR") {
		t.Error("INFO should not match ERROR filter")
	}
	if !matchLogLevel("WARN", "WARN") {
		t.Error("WARN should match WARN filter")
	}
	if !matchLogLevel("ERROR", "WARN") {
		t.Error("ERROR should match WARN filter")
	}
	if !matchLogLevel("INFO", "INFO") {
		t.Error("INFO should match INFO filter")
	}
}

func TestMediaClassifier(t *testing.T) {
	// 1. GetMediaThresholds
	thNVMe := GetMediaThresholds(model.MediaNVMeSSD)
	if thNVMe.WarnLatency <= 0 || thNVMe.CritLatency <= 0 {
		t.Errorf("unexpected NVMe thresholds: %+v", thNVMe)
	}
	thGeneric := GetMediaThresholds("non_existent_type")
	if thGeneric.WarnLatency <= 0 {
		t.Errorf("unexpected fallback thresholds: %+v", thGeneric)
	}

	// 2. formatMediaName
	if formatMediaName(model.MediaNVMeSSD) != "NVMe SSD" {
		t.Error("expected NVMe SSD format")
	}
	if formatMediaName(model.MediaSASSSD) != "SAS SSD" {
		t.Error("expected SAS SSD format")
	}
	if formatMediaName(model.MediaSATASSD) != "SATA SSD" {
		t.Error("expected SATA SSD format")
	}
	if formatMediaName(model.MediaSATASASSSD) != "SATA/SAS SSD" {
		t.Error("expected SATA/SAS SSD format")
	}
	if formatMediaName(model.MediaSASHDD) != "SAS HDD" {
		t.Error("expected SAS HDD format")
	}
	if formatMediaName(model.MediaSATAHDD) != "SATA HDD" {
		t.Error("expected SATA HDD format")
	}
	if formatMediaName(model.MediaGeneric) != "通用介质" {
		t.Error("expected 通用介质 format")
	}

	// 3. ClassifyDeviceMedia - metadata
	m1, _ := ClassifyDeviceMedia("disk1", 0, 0, map[string]string{"ROTA": "0", "TRAN": "nvme"})
	if m1 != model.MediaNVMeSSD {
		t.Errorf("expected MediaNVMeSSD from meta, got %s", m1)
	}
	m2, _ := ClassifyDeviceMedia("disk2", 0, 0, map[string]string{"ROTA": "0", "TRAN": "sas"})
	if m2 != model.MediaSASSSD {
		t.Errorf("expected MediaSASSSD from meta, got %s", m2)
	}
	m3, _ := ClassifyDeviceMedia("disk3", 0, 0, map[string]string{"ROTA": "0", "TRAN": "sata"})
	if m3 != model.MediaSATASSD {
		t.Errorf("expected MediaSATASSD from meta, got %s", m3)
	}
	m4, _ := ClassifyDeviceMedia("disk4", 0, 0, map[string]string{"ROTA": "1", "TRAN": "sas"})
	if m4 != model.MediaSASHDD {
		t.Errorf("expected MediaSASHDD from meta, got %s", m4)
	}
	m5, _ := ClassifyDeviceMedia("disk5", 0, 0, map[string]string{"ROTA": "1", "TRAN": "sata"})
	if m5 != model.MediaSATAHDD {
		t.Errorf("expected MediaSATAHDD from meta, got %s", m5)
	}

	// 4. ClassifyDeviceMedia - naming convention
	m6, _ := ClassifyDeviceMedia("nvme0n1", 0, 0, nil)
	if m6 != model.MediaNVMeSSD {
		t.Errorf("expected MediaNVMeSSD from naming, got %s", m6)
	}
	m7, _ := ClassifyDeviceMedia("pmem0", 0, 0, nil)
	if m7 != model.MediaNVMeSSD {
		t.Errorf("expected MediaNVMeSSD for pmem, got %s", m7)
	}
	m8, _ := ClassifyDeviceMedia("vda", 0, 0, nil)
	if m8 != model.MediaGeneric {
		t.Errorf("expected MediaGeneric for vda, got %s", m8)
	}

	// 5. Dynamic fingerprint
	m9, _ := ClassifyDeviceMedia("sdz", 0.15, 60000, nil)
	if m9 != model.MediaSATASASSSD {
		t.Errorf("expected MediaSATASASSSD for dynamic low latency and high IOPS, got %s", m9)
	}
}

func TestParsePerfStackLine(t *testing.T) {
	// Empty line
	f0 := parsePerfStackLine("")
	if f0.name != "" {
		t.Errorf("expected empty name for empty line, got %s", f0.name)
	}

	// Standard addr and module line
	line1 := "ffffffff81064560 do_syscall_64 ([kernel.kallsyms])"
	f1 := parsePerfStackLine(line1)
	if f1.name != "do_syscall_64" || f1.module != "[kernel.kallsyms]" {
		t.Errorf("unexpected parse result for line1: %+v", f1)
	}

	// User space stack line
	line2 := "0x7f8899aabbcc my_worker_func (libpthread.so)"
	f2 := parsePerfStackLine(line2)
	if f2.name != "my_worker_func" || f2.module != "libpthread.so" {
		t.Errorf("unexpected parse result for line2: %+v", f2)
	}

	// Function without module
	line3 := "simple_func"
	f3 := parsePerfStackLine(line3)
	if f3.name != "simple_func" {
		t.Errorf("unexpected parse result for line3: %+v", f3)
	}
}

func TestArchiveTypeAndCleanBase(t *testing.T) {
	cases := []struct {
		path     string
		expected archiveType
		baseName string
		expClean string
	}{
		{"test.tar.gz", archTarGz, "test.tar.gz", "test"},
		{"test.tgz", archTarGz, "test.tgz", "test"},
		{"test.tar.bz2", archTarBz2, "test.tar.bz2", "test"},
		{"test.tbz2", archTarBz2, "test.tbz2", "test"},
		{"test.tar", archTar, "test.tar", "test"},
		{"test.zip", archZip, "test.zip", "test"},
		{"test.7z", arch7z, "test.7z", "test"},
		{"test.gz", archSingleGz, "test.gz", "test"},
		{"test.bz2", archSingleBz2, "test.bz2", "test"},
		{"test.txt", archNone, "test.txt", "test.txt"},
	}

	for _, tc := range cases {
		at := getArchiveType(tc.path)
		if at != tc.expected {
			t.Errorf("getArchiveType(%s) = %v, expected %v", tc.path, at, tc.expected)
		}
		clean := getCleanArchiveBase(tc.baseName, at)
		if clean != tc.expClean {
			t.Errorf("getCleanArchiveBase(%s, %v) = %s, expected %s", tc.baseName, at, clean, tc.expClean)
		}
	}
}

func TestExtractDeviceFromSeries(t *testing.T) {
	if extractDeviceFromSeries(nil) != "" {
		t.Error("expected empty string for nil series")
	}

	s1 := &model.ChartSeries{Target: "sda"}
	if extractDeviceFromSeries(s1) != "sda" {
		t.Errorf("expected sda from Target, got %s", extractDeviceFromSeries(s1))
	}

	s2 := &model.ChartSeries{Tags: map[string]string{"device": "nvme0n1"}}
	if extractDeviceFromSeries(s2) != "nvme0n1" {
		t.Errorf("expected nvme0n1 from Tags[device], got %s", extractDeviceFromSeries(s2))
	}

	s3 := &model.ChartSeries{Tags: map[string]string{"interface": "eth0"}}
	if extractDeviceFromSeries(s3) != "eth0" {
		t.Errorf("expected eth0 from Tags[interface], got %s", extractDeviceFromSeries(s3))
	}

	s4 := &model.ChartSeries{Tags: map[string]string{"core": "cpu0"}}
	if extractDeviceFromSeries(s4) != "cpu0" {
		t.Errorf("expected cpu0 from Tags[core], got %s", extractDeviceFromSeries(s4))
	}

	s5 := &model.ChartSeries{Name: "sda: %util"}
	if extractDeviceFromSeries(s5) != "sda" {
		t.Errorf("expected sda from metric name, got %s", extractDeviceFromSeries(s5))
	}
}

func TestGetScriptExecTimeout(t *testing.T) {
	orig := os.Getenv("CHART_SCRIPT_TIMEOUT_SEC")
	defer os.Setenv("CHART_SCRIPT_TIMEOUT_SEC", orig)

	os.Setenv("CHART_SCRIPT_TIMEOUT_SEC", "")
	if getScriptExecTimeout() != defaultScriptExecTimeout {
		t.Errorf("expected default timeout %v, got %v", defaultScriptExecTimeout, getScriptExecTimeout())
	}

	os.Setenv("CHART_SCRIPT_TIMEOUT_SEC", "45")
	if getScriptExecTimeout() != 45*time.Second {
		t.Errorf("expected 45s, got %v", getScriptExecTimeout())
	}
}

func TestAgentStorageDownloadAndCleanArchive(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "worker-storage-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := &config.Config{
		Role:         "worker",
		DataDir:      tmpDir,
		ClusterToken: "cluster-secret-token",
		Port:         9099,
	}
	agent := NewAgent(cfg)

	// Prepare user archive
	userArchiveDir := filepath.Join(tmpDir, "users", "admin", "archives")
	if err := os.MkdirAll(userArchiveDir, 0755); err != nil {
		t.Fatal(err)
	}
	archiveFile := filepath.Join(userArchiveDir, "syslog.tar.gz")
	if err := os.WriteFile(archiveFile, []byte("dummy-archive-payload"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. handleStorageDownloadArchive - unauthorized
	req := httptest.NewRequest(http.MethodGet, "/api/storage/download_archive?username=admin&filename=syslog.tar.gz", nil)
	rr := httptest.NewRecorder()
	agent.handleStorageDownloadArchive(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got %d", rr.Code)
	}

	// 2. handleStorageDownloadArchive - missing params
	req = httptest.NewRequest(http.MethodGet, "/api/storage/download_archive", nil)
	req.Header.Set("X-Cluster-Token", "cluster-secret-token")
	rr = httptest.NewRecorder()
	agent.handleStorageDownloadArchive(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request, got %d", rr.Code)
	}

	// 3. handleStorageDownloadArchive - safe subpath check
	req = httptest.NewRequest(http.MethodGet, "/api/storage/download_archive?username=admin&filename=../../etc/passwd", nil)
	req.Header.Set("X-Cluster-Token", "cluster-secret-token")
	rr = httptest.NewRecorder()
	agent.handleStorageDownloadArchive(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden, got %d", rr.Code)
	}

	// 4. handleStorageDownloadArchive - success
	req = httptest.NewRequest(http.MethodGet, "/api/storage/download_archive?username=admin&filename=syslog.tar.gz", nil)
	req.Header.Set("X-Cluster-Token", "cluster-secret-token")
	rr = httptest.NewRecorder()
	agent.handleStorageDownloadArchive(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", rr.Code)
	}
	if rr.Body.String() != "dummy-archive-payload" {
		t.Errorf("unexpected body content: %s", rr.Body.String())
	}

	// 5. handleStorageCleanArchive - unauthorized
	req = httptest.NewRequest(http.MethodPost, "/api/storage/clean_archive?username=admin&filename=syslog.tar.gz", nil)
	rr = httptest.NewRecorder()
	agent.handleStorageCleanArchive(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got %d", rr.Code)
	}

	// 6. handleStorageCleanArchive - single file clean
	req = httptest.NewRequest(http.MethodPost, "/api/storage/clean_archive?username=admin&filename=syslog.tar.gz", nil)
	req.Header.Set("X-Cluster-Token", "cluster-secret-token")
	rr = httptest.NewRecorder()
	agent.handleStorageCleanArchive(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", rr.Code)
	}
	if _, err := os.Stat(archiveFile); !os.IsNotExist(err) {
		t.Errorf("expected file %s to be deleted", archiveFile)
	}

	// 7. handleStorageCleanArchive - all
	req = httptest.NewRequest(http.MethodPost, "/api/storage/clean_archive?all=true", nil)
	req.Header.Set("X-Cluster-Token", "cluster-secret-token")
	rr = httptest.NewRecorder()
	agent.handleStorageCleanArchive(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", rr.Code)
	}
}

func TestExtractTar(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "worker-tar-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	tarFile := filepath.Join(tmpDir, "archive.tar")
	tf, err := os.Create(tarFile)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(tf)
	data := []byte("hello line 1\nhello line 2\n")
	hdr := &tar.Header{
		Name:     "test.txt",
		Mode:     0644,
		Size:     int64(len(data)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = tf.Close()

	destDir := filepath.Join(tmpDir, "dest")
	lineMap := make(map[string]int64)
	if err := extractTar(tarFile, destDir, lineMap); err != nil {
		t.Fatalf("extractTar failed: %v", err)
	}
	targetFile := filepath.Join(destDir, "test.txt")
	if lineMap[targetFile] != 2 {
		t.Errorf("expected 2 lines, got %d", lineMap[targetFile])
	}

	// Error case - invalid tar path
	if err := extractTar(filepath.Join(tmpDir, "nonexistent.tar"), destDir, lineMap); err == nil {
		t.Error("expected error for non-existent tar file")
	}
}

func TestPerfParseStream(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "worker-perf-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	perfScript := `swapper     0 [000] 12345.678901:   1000000 cpu-clock:
	ffffffff81064560 do_syscall_64 ([kernel.kallsyms])
	ffffffff81e00077 entry_SYSCALL_64_after_hwframe ([kernel.kallsyms])

fio  1234 [001] 12345.679100:   1000000 cpu-clock:
	0x7f8899aabbcc io_submit (libpthread.so)
	ffffffff81064560 do_syscall_64 ([kernel.kallsyms])
`
	txtFile := filepath.Join(tmpDir, "perf.script")
	if err := os.WriteFile(txtFile, []byte(perfScript), 0644); err != nil {
		t.Fatal(err)
	}

	p := &perfNativeParser{}
	ctx := context.Background()
	resp, err := p.ParseStream(ctx, NativeParseContext{TargetFilePath: txtFile})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if resp == nil || resp.Flamegraph == nil {
		t.Fatalf("expected non-nil Flamegraph response, got %+v", resp)
	}

	// Error case: non-existent file
	_, err = p.ParseStream(ctx, NativeParseContext{TargetFilePath: filepath.Join(tmpDir, "nonexistent")})
	if err == nil {
		t.Error("expected error for nonexistent file")
	}

	// Binary header check
	binFile := filepath.Join(tmpDir, "perf.data")
	if err := os.WriteFile(binFile, []byte("PERFILE2\x00\x00\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	_, _ = p.ParseStream(ctx, NativeParseContext{TargetFilePath: binFile})
}

func TestAgent_HandleLogs(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "test-worker-logs"
	cfg.DataDir = filepath.Join(tmpDir, "data")
	cfg.ClusterToken = "test-secret-token"
	_ = os.MkdirAll(cfg.DataDir, 0755)

	// 在模拟的 logs 目录中放置测试日志文件
	logDir := filepath.Join(tmpDir, "logs")
	_ = os.MkdirAll(logDir, 0755)
	testLogContent := "2026-10-08 19:00:00 [Worker] Ready\n2026-10-08 19:00:01 [Worker] Heartbeat sent\n"
	_ = os.WriteFile(filepath.Join(logDir, "worker.log"), []byte(testLogContent), 0644)

	agent := NewAgent(cfg)

	// 1. 测试未携带 Token 拦截 (401 Unauthorized)
	reqUnauthorized := httptest.NewRequest("GET", "/api/worker/logs?lines=10", nil)
	rrUnauthorized := httptest.NewRecorder()
	agent.handleLogs(rrUnauthorized, reqUnauthorized)
	if rrUnauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("expected status 401 Unauthorized, got %d", rrUnauthorized.Code)
	}

	// 2. 测试合法 Token 读取日志
	reqAuthorized := httptest.NewRequest("GET", "/api/worker/logs?lines=10", nil)
	reqAuthorized.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	rrAuthorized := httptest.NewRecorder()
	agent.handleLogs(rrAuthorized, reqAuthorized)
	if rrAuthorized.Code != http.StatusOK {
		t.Fatalf("expected status 200 OK, got %d", rrAuthorized.Code)
	}
	body := rrAuthorized.Body.String()
	if !strings.Contains(body, "Heartbeat sent") && !strings.Contains(body, "日志") {
		t.Fatalf("expected log output to contain test content or log banner, got: %s", body)
	}
}




