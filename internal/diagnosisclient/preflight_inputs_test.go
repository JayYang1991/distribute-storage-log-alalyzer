package diagnosisclient

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPrefetch500MiBBoundaries(t *testing.T) {
	for _, test := range []struct {
		size, used int64
		want       bool
	}{
		{500 << 20, 0, true}, {(500 << 20) + 1, 0, false}, {100 << 20, 400 << 20, true}, {100 << 20, (400 << 20) + 1, false},
		{0, 500 << 20, true}, {1, 500 << 20, false}, {-1, 0, false}, {1, -1, false}, {1, 1 << 62, false},
	} {
		if got := fitsPrefetchBudget(test.size, test.used); got != test.want {
			t.Fatalf("size=%d used=%d allowed=%v", test.size, test.used, got)
		}
	}
}

func TestPrefetchExpandsPagedDirectoriesWithoutDuplicateBasenames(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tool diagnosis.ToolRequest `json:"tool"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls++
		if body.Tool.File != "" {
			json.NewEncoder(w).Encode(preflightPlan{})
			return
		}
		if body.Tool.Offset == 0 {
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: "node-a/storage/osd.log", Size: 1}, {File: "node-b/storage/osd.log", Size: 2}}, HasMore: true, NextOffset: 100})
		} else {
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: "node-c/storage/osd.log", Size: 3}}})
		}
	}))
	defer server.Close()
	c := &Client{ManagerURL: server.URL, Token: "token"}
	files := c.configuredPrefetchInputs(context.Background(), diagnosis.Task{JobID: "job", Run: model.DiagnosisRun{ID: "run"}}, []string{"**/storage/**", "node-a/storage", "node-a/**"}, func(string) {})
	if len(files) != 3 || calls != 3 {
		t.Fatalf("lost paged files or repeated catalog: files=%v calls=%d", files, calls)
	}
	if files[0].File == files[1].File {
		t.Fatal("paths collapsed by basename")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestPrefetchDownloadsFilesBeyondOld64MiBLimit(t *testing.T) {
	const size int64 = 65 << 20
	hash := sha256.New()
	_, _ = io.CopyN(hash, zeros{}, size)
	digest := hex.EncodeToString(hash.Sum(nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: "storage/osd.log", Size: size}}})
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			json.NewEncoder(w).Encode(model.MaterializationManifest{MaterializationID: "mat-large", FileID: "storage/osd.log", LocalRelativePath: "inputs/storage/osd.log", ContentSize: size, ContentSHA256: digest})
		case strings.HasSuffix(r.URL.Path, "/content"):
			_, _ = io.CopyN(w, zeros{}, size)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}
	var logs strings.Builder
	c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{JobID: "job", Run: model.DiagnosisRun{ID: "run"}, ConfiguredFiles: []string{"storage/**"}}, NewTaskBroker(c, ws), func(s string) { logs.WriteString(s) })
	info, err := os.Stat(ws.RootDir + "/inputs/storage/osd.log")
	if err != nil || info.Size() != size {
		t.Fatalf("65 MiB input not downloaded: %v, logs=%s", err, logs.String())
	}
	if !strings.Contains(logs.String(), "500 MiB") || !strings.Contains(logs.String(), "已成功预下载 1 个文件") {
		t.Fatal("missing truthful preflight summary")
	}
}

func TestPrefetchRejectsGrowingManifestBeforeContentDownload(t *testing.T) {
	downloaded := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/materializations") {
			json.NewEncoder(w).Encode(model.MaterializationManifest{MaterializationID: "mat-grown", ContentSize: maxPrefetchBytes + 1})
			return
		}
		downloaded = true
		http.Error(w, "unexpected download", 500)
	}))
	defer server.Close()
	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	broker := NewTaskBroker(&Client{ManagerURL: server.URL, Token: "token"}, ws)
	if _, _, err = broker.requestMaterialization(context.Background(), "growing.log", model.MaterializationSelection{Kind: "full"}, maxPrefetchBytes); err == nil || downloaded {
		t.Fatal("manifest exceeded cap or began download")
	}
}

func TestPrefetchCustomLimitsBoundaries(t *testing.T) {
	singleLimit := int64(100 << 20)
	totalLimit := int64(500 << 20)
	for _, test := range []struct {
		size, used int64
		want       bool
	}{
		{100 << 20, 0, true},
		{(100 << 20) + 1, 0, false},
		{50 << 20, 450 << 20, true},
		{50 << 20, (450 << 20) + 1, false},
		{0, 500 << 20, true},
		{1, 500 << 20, false},
		{-1, 0, false},
		{1, -1, false},
	} {
		if got := fitsPrefetchLimits(test.size, test.used, singleLimit, totalLimit); got != test.want {
			t.Fatalf("size=%d used=%d allowed=%v, want=%v", test.size, test.used, got, test.want)
		}
	}
}

func TestPrefetchEnforcesConfiguredSingleFileLimit(t *testing.T) {
	const size int64 = 65 << 20
	hash := sha256.New()
	_, _ = io.CopyN(hash, zeros{}, size)
	digest := hex.EncodeToString(hash.Sum(nil))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: "storage/osd.log", Size: size}}})
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			json.NewEncoder(w).Encode(model.MaterializationManifest{MaterializationID: "mat-osd", FileID: "storage/osd.log", LocalRelativePath: "inputs/storage/osd.log", ContentSize: size, ContentSHA256: digest})
		case strings.HasSuffix(r.URL.Path, "/content"):
			_, _ = io.CopyN(w, zeros{}, size)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// 1. Single file limit = 50 MiB, file size = 65 MiB -> should be rejected
	ws1, err := NewTaskWorkspace(t.TempDir(), "runtime", "job1", "issue1", "run1")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}
	var logs1 strings.Builder
	c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{
		JobID:                   "job1",
		Run:                     model.DiagnosisRun{ID: "run1"},
		ConfiguredFiles:         []string{"storage/**"},
		MaxPrefetchSingleFileMB: 50,
		MaxPrefetchTotalMB:      500,
	}, NewTaskBroker(c, ws1), func(s string) { logs1.WriteString(s) })

	if _, err := os.Stat(ws1.RootDir + "/inputs/storage/osd.log"); err == nil {
		t.Fatalf("expected 65 MiB file to NOT be downloaded when single limit is 50 MiB, logs=%s", logs1.String())
	}
	if !strings.Contains(logs1.String(), "超出单文件预下载上限 (50 MiB)") {
		t.Fatalf("expected log to indicate single file limit exceeded, got logs:\n%s", logs1.String())
	}

	// 2. Single file limit = 100 MiB, file size = 65 MiB -> should be downloaded
	ws2, err := NewTaskWorkspace(t.TempDir(), "runtime", "job2", "issue2", "run2")
	if err != nil {
		t.Fatal(err)
	}
	var logs2 strings.Builder
	c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{
		JobID:                   "job2",
		Run:                     model.DiagnosisRun{ID: "run2"},
		ConfiguredFiles:         []string{"storage/**"},
		MaxPrefetchSingleFileMB: 100,
		MaxPrefetchTotalMB:      500,
	}, NewTaskBroker(c, ws2), func(s string) { logs2.WriteString(s) })

	info, err := os.Stat(ws2.RootDir + "/inputs/storage/osd.log")
	if err != nil || info.Size() != size {
		t.Fatalf("expected 65 MiB file to be downloaded when single limit is 100 MiB: %v, logs=%s", err, logs2.String())
	}
	if !strings.Contains(logs2.String(), "单文件上限 100 MiB") || !strings.Contains(logs2.String(), "本次累计预下载上限 500 MiB") {
		t.Fatalf("expected log to display configured limits, got logs:\n%s", logs2.String())
	}
}

func TestPrefetchConcurrentMultiFileDownload(t *testing.T) {
	files := []string{"storage/node1.log", "storage/node2.log", "storage/node3.log"}
	contents := map[string]string{
		"storage/node1.log": "node1 log content line 1\nnode1 line 2\n",
		"storage/node2.log": "node2 log content line 1\nnode2 line 2\n",
		"storage/node3.log": "node3 log content line 1\nnode3 line 2\n",
	}

	var activeDownloads int32
	var maxActiveDownloads int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			var entries []preflightInput
			for _, f := range files {
				entries = append(entries, preflightInput{File: f, Size: int64(len(contents[f]))})
			}
			json.NewEncoder(w).Encode(preflightPlan{Entries: entries})
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			fileID, _ := req["file_id"].(string)
			content := contents[fileID]
			h := sha256.Sum256([]byte(content))
			digest := hex.EncodeToString(h[:])
			json.NewEncoder(w).Encode(model.MaterializationManifest{
				MaterializationID: "mat-" + filepath.Base(fileID),
				FileID:            fileID,
				LocalRelativePath: "inputs/" + fileID,
				ContentSize:       int64(len(content)),
				ContentSHA256:     digest,
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			cur := atomic.AddInt32(&activeDownloads, 1)
			for {
				old := atomic.LoadInt32(&maxActiveDownloads)
				if cur <= old || atomic.CompareAndSwapInt32(&maxActiveDownloads, old, cur) {
					break
				}
			}
			// Small sleep to ensure overlap during concurrent streaming
			time.Sleep(30 * time.Millisecond)
			atomic.AddInt32(&activeDownloads, -1)

			for _, f := range files {
				if strings.Contains(r.URL.Path, filepath.Base(f)) {
					w.Header().Set("Content-Length", fmt.Sprint(len(contents[f])))
					fmt.Fprint(w, contents[f])
					return
				}
			}
			w.WriteHeader(200)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job-conc", "issue-conc", "run-conc")
	if err != nil {
		t.Fatal(err)
	}

	c := &Client{
		ManagerURL:             server.URL,
		Token:                  "token",
		MaxDownloadConcurrency: 3,
	}

	var logs strings.Builder
	var logMu sync.Mutex
	safeLog := func(s string) {
		logMu.Lock()
		logs.WriteString(s)
		logMu.Unlock()
	}

	skipped := c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{
		JobID:           "job-conc",
		Run:             model.DiagnosisRun{ID: "run-conc"},
		ConfiguredFiles: []string{"storage/**"},
	}, NewTaskBroker(c, ws), safeLog)

	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped files: %v", skipped)
	}

	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(ws.RootDir, "inputs", f))
		if err != nil {
			t.Fatalf("file %s not downloaded to inputs: %v", f, err)
		}
		if string(data) != contents[f] {
			t.Fatalf("file %s content mismatch: got %q, want %q", f, string(data), contents[f])
		}
	}

	output := logs.String()
	if !strings.Contains(output, "启动并行预下载管道 (并发数: 3") {
		t.Fatalf("missing parallel initiation banner in logs:\n%s", output)
	}
	if !strings.Contains(output, "[并行 1/3:") || !strings.Contains(output, "[并行 2/3:") || !strings.Contains(output, "[并行 3/3:") {
		t.Fatalf("missing tagged parallel output in logs:\n%s", output)
	}
	if !strings.Contains(output, "[STEP 5/5 下载完成汇总] 已成功预下载 3 个文件") {
		t.Fatalf("missing completed summary banner in logs:\n%s", output)
	}

	maxConc := atomic.LoadInt32(&maxActiveDownloads)
	if maxConc < 2 {
		t.Fatalf("expected concurrency >= 2, got max active downloads: %d", maxConc)
	}
}

func TestPrefetchConcurrentBudgetEnforcement(t *testing.T) {
	files := []string{"storage/a.log", "storage/b.log", "storage/c.log"}
	const singleSize = int64(30 << 20) // 30 MiB

	zerosChunk := make([]byte, 64*1024)
	h := sha256.New()
	rem := singleSize
	for rem > 0 {
		c := int64(len(zerosChunk))
		if c > rem {
			c = rem
		}
		h.Write(zerosChunk[:c])
		rem -= c
	}
	realDigest := hex.EncodeToString(h.Sum(nil))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			var entries []preflightInput
			for _, f := range files {
				entries = append(entries, preflightInput{File: f, Size: singleSize})
			}
			json.NewEncoder(w).Encode(preflightPlan{Entries: entries})
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			fileID, _ := req["file_id"].(string)
			json.NewEncoder(w).Encode(model.MaterializationManifest{
				MaterializationID: "mat-" + filepath.Base(fileID),
				FileID:            fileID,
				LocalRelativePath: "inputs/" + fileID,
				ContentSize:       singleSize,
				ContentSHA256:     realDigest,
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			rem := singleSize
			for rem > 0 {
				chunk := int64(len(zerosChunk))
				if chunk > rem {
					chunk = rem
				}
				w.Write(zerosChunk[:chunk])
				rem -= chunk
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job-budget", "issue-budget", "run-budget")
	if err != nil {
		t.Fatal(err)
	}

	c := &Client{
		ManagerURL:             server.URL,
		Token:                  "token",
		MaxDownloadConcurrency: 3,
	}

	var logs strings.Builder
	skipped := c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{
		JobID:                   "job-budget",
		Run:                     model.DiagnosisRun{ID: "run-budget"},
		ConfiguredFiles:         []string{"storage/**"},
		MaxPrefetchSingleFileMB: 50,
		MaxPrefetchTotalMB:      50, // Only 1 file of 30 MiB fits under 50 MiB total!
	}, NewTaskBroker(c, ws), func(s string) { logs.WriteString(s) })

	// Files 2 and 3 should be skipped due to total budget
	if len(skipped) != 2 {
		t.Fatalf("expected 2 files skipped due to 50 MiB total budget, got %d: %v", len(skipped), skipped)
	}
	if !strings.Contains(logs.String(), "超出累计预下载预算剩余额度") {
		t.Fatalf("expected log to indicate cumulative budget limit, got:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "已成功预下载 1 个文件") {
		t.Fatalf("expected 1 file successfully downloaded, got logs:\n%s", logs.String())
	}
}

func TestPreMaterializeConfiguredInputs_BundlePathway(t *testing.T) {
	files := []string{"storage/osd.1.log", "storage/osd.2.log"}
	file1Data := []byte("2026-11-10 10:00:00 [ERROR] disk full\n")
	file2Data := []byte("2026-11-10 10:00:05 [WARN] peer timeout\n")

	h1 := sha256.Sum256(file1Data)
	h2 := sha256.Sum256(file2Data)
	hash1 := hex.EncodeToString(h1[:])
	hash2 := hex.EncodeToString(h2[:])

	mat1 := model.MaterializationManifest{
		SchemaVersion:     2,
		MaterializationID: "mat-bundle-1",
		FileID:            "storage/osd.1.log",
		ContentSHA256:     hash1,
		ContentSize:       int64(len(file1Data)),
		LocalRelativePath: "inputs/mat-bundle-1/osd.1.log",
		Complete:          true,
	}
	mat2 := model.MaterializationManifest{
		SchemaVersion:     2,
		MaterializationID: "mat-bundle-2",
		FileID:            "storage/osd.2.log",
		ContentSHA256:     hash2,
		ContentSize:       int64(len(file2Data)),
		LocalRelativePath: "inputs/mat-bundle-2/osd.2.log",
		Complete:          true,
	}

	bundleManifest := model.MaterializationBundleManifest{
		SchemaVersion: 1,
		JobID:         "job-bundle-e2e",
		RunID:         "run-bundle-e2e",
		Component:     "storage",
		TotalFiles:    2,
		TotalBytes:    int64(len(file1Data) + len(file2Data)),
		Entries:       []model.MaterializationManifest{mat1, mat2},
	}

	bundleCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			entries := []preflightInput{
				{File: files[0], Size: int64(len(file1Data))},
				{File: files[1], Size: int64(len(file2Data))},
			}
			_ = json.NewEncoder(w).Encode(preflightPlan{Entries: entries})
		case strings.HasSuffix(r.URL.Path, "/materializations/bundle"):
			bundleCalled = true
			w.Header().Set("Content-Type", "application/gzip")
			gw := gzip.NewWriter(w)
			tw := tar.NewWriter(gw)

			_ = tw.WriteHeader(&tar.Header{Name: mat1.LocalRelativePath, Mode: 0400, Size: int64(len(file1Data)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(file1Data)

			_ = tw.WriteHeader(&tar.Header{Name: mat2.LocalRelativePath, Mode: 0400, Size: int64(len(file2Data)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(file2Data)

			mBytes, _ := json.Marshal(bundleManifest)
			_ = tw.WriteHeader(&tar.Header{Name: "bundle-manifest.json", Mode: 0600, Size: int64(len(mBytes)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(mBytes)

			_ = tw.Close()
			_ = gw.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job-bundle-e2e", "issue-storage", "run-bundle-e2e")
	if err != nil {
		t.Fatal(err)
	}

	c := &Client{
		ManagerURL: server.URL,
		Token:      "token",
	}

	var logs strings.Builder
	skipped := c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{
		JobID:           "job-bundle-e2e",
		Run:             model.DiagnosisRun{ID: "run-bundle-e2e"},
		ConfiguredFiles: []string{"storage/**"},
	}, NewTaskBroker(c, ws), func(s string) { logs.WriteString(s) })

	if !bundleCalled {
		t.Fatal("expected /materializations/bundle to be called")
	}
	if len(skipped) != 0 {
		t.Fatalf("expected 0 skipped files, got %d: %v", len(skipped), skipped)
	}
	if !strings.Contains(logs.String(), "组件整包流式传输成功！") {
		t.Fatalf("expected logs to indicate bundle stream success, got:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "已成功预下载 2 个文件") {
		t.Fatalf("expected summary to indicate 2 files downloaded, got:\n%s", logs.String())
	}
}


// TestPrefetchTimeWindowSlice_IgnoresRawFileSizeLimit 验证当指定了时间窗口时，
// 客户端不会因为原始日志原文件过大（如 200 MiB 超出默认 100 MiB 限制）而提前拒绝，
// 而是按切片后的实际大小（512 字节）顺利物化并放置于 inputs/ 目录。
func TestPrefetchTimeWindowSlice_IgnoresRawFileSizeLimit(t *testing.T) {
	const rawSize int64 = 200 << 20 // 200 MiB raw log
	sliceData := strings.Repeat("2026-10-18 13:28:00 osd.0 error message\n", 10)
	sum := sha256.Sum256([]byte(sliceData))
	digest := hex.EncodeToString(sum[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: "storage/osd-huge.log", Size: rawSize}}})
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			var body struct {
				Selection model.MaterializationSelection `json:"selection"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Selection.Kind != "time_window" || body.Selection.StartTime != "2026-10-18 13:25:00" {
				http.Error(w, "bad selection", 400)
				return
			}
			json.NewEncoder(w).Encode(model.MaterializationManifest{
				MaterializationID: "mat-slice",
				FileID:            "storage/osd-huge.log",
				LocalRelativePath: "inputs/storage/osd-huge.log",
				ContentSize:       int64(len(sliceData)),
				ContentSHA256:     digest,
				Selection:         body.Selection,
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Write([]byte(sliceData))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}
	var logs strings.Builder

	task := diagnosis.Task{
		JobID:                   "job",
		Run:                     model.DiagnosisRun{ID: "run"},
		ConfiguredFiles:         []string{"storage/**"},
		WindowStart:             "2026-10-18 13:25:00",
		WindowEnd:               "2026-10-18 13:35:00",
		MaxPrefetchSingleFileMB: 100, // 原文件 200 MiB 超出此阈值
		MaxPrefetchTotalMB:      500,
	}

	skipped := c.preMaterializeConfiguredInputs(context.Background(), task, NewTaskBroker(c, ws), func(s string) { logs.WriteString(s) })
	if len(skipped) != 0 {
		t.Fatalf("expected 0 skipped files when time_window specified, got %v, logs=%s", skipped, logs.String())
	}

	info, err := os.Stat(ws.RootDir + "/inputs/storage/osd-huge.log")
	if err != nil || info.Size() != int64(len(sliceData)) {
		t.Fatalf("slice not materialized: %v, size=%d, want=%d, logs=%s", err, info.Size(), len(sliceData), logs.String())
	}
}

func TestPreMaterializeMultiComponentAndLegacyDiscovery(t *testing.T) {
	var mu sync.Mutex
	searchedPatterns := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tool diagnosis.ToolRequest `json:"tool"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Tool.Name == "find_files" {
			mu.Lock()
			searchedPatterns = append(searchedPatterns, body.Tool.Pattern)
			mu.Unlock()
			if strings.Contains(body.Tool.Pattern, "osd") {
				json.NewEncoder(w).Encode(struct {
					Entries []struct {
						Path string `json:"path"`
						Name string `json:"name"`
					} `json:"entries"`
				}{
					Entries: []struct {
						Path string `json:"path"`
						Name string `json:"name"`
					}{
						{Path: "var/log/ceph/osd.0.log", Name: "osd.0.log"},
					},
				})
				return
			}
			if strings.Contains(body.Tool.Pattern, "mon") {
				json.NewEncoder(w).Encode(struct {
					Entries []struct {
						Path string `json:"path"`
						Name string `json:"name"`
					} `json:"entries"`
				}{
					Entries: []struct {
						Path string `json:"path"`
						Name string `json:"name"`
					}{
						{Path: "var/log/ceph/mon.a.log", Name: "mon.a.log"},
					},
				})
				return
			}
			json.NewEncoder(w).Encode(struct {
				Entries []struct {
					Path string `json:"path"`
					Name string `json:"name"`
				} `json:"entries"`
			}{Entries: nil})
			return
		}
		// mock plan & download
		switch {
		case strings.HasSuffix(r.URL.Path, "/plan"):
			json.NewEncoder(w).Encode(preflightPlan{Entries: []preflightInput{{File: body.Tool.File, Size: 1024}}})
		case strings.HasSuffix(r.URL.Path, "/materialize"):
			json.NewEncoder(w).Encode(struct {
				FileID            string `json:"file_id"`
				LocalRelativePath string `json:"local_relative_path"`
				ContentSize       int64  `json:"content_size"`
				ContentSHA256     string `json:"content_sha256"`
			}{
				FileID:            body.Tool.File,
				LocalRelativePath: "inputs/" + body.Tool.File,
				ContentSize:       4,
				ContentSHA256:     "abcd",
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Write([]byte("mock"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}
	var logs strings.Builder

	// 测试多组件逗号连接且 ConfiguredFiles 为空的兼容模式
	task := diagnosis.Task{
		JobID: "job",
		Run:   model.DiagnosisRun{ID: "run"},
		Issue: model.DiagnosisIssue{
			ID:        "member-multi-issue",
			Kind:      "squad_member",
			Component: "storage-osd, storage-mon",
		},
		MaxPrefetchSingleFileMB: 100,
		MaxPrefetchTotalMB:      500,
	}

	c.preMaterializeConfiguredInputs(context.Background(), task, NewTaskBroker(c, ws), func(s string) { logs.WriteString(s) })

	// 断言两个组件都被分别作为模式检索了
	foundOSD := false
	foundMON := false
	for _, p := range searchedPatterns {
		if strings.Contains(p, "storage-osd") {
			foundOSD = true
		}
		if strings.Contains(p, "storage-mon") {
			foundMON = true
		}
	}
	if !foundOSD || !foundMON {
		t.Fatalf("expected find_files to search both components, searched: %v, logs=%s", searchedPatterns, logs.String())
	}

	// 确认日志输出中已成功找到文件并准备预下载，而不是报“未指定目标组件”
	if strings.Contains(logs.String(), "未指定目标组件或为协同编排阶段") {
		t.Fatalf("unexpected '未指定目标组件或为协同编排阶段' in logs: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "自动检索到 2 个授权日志文件") {
		t.Fatalf("expected '自动检索到 2 个授权日志文件' in logs: %s", logs.String())
	}
}

func TestPreMaterializeConfiguredInputs_PreservesStaticSnapshots(t *testing.T) {
	var (
		mu                  sync.Mutex
		requestedSelections []model.MaterializationSelection
		requestedFiles      []string
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			var body struct {
				Tool struct {
					File string `json:"file"`
				} `json:"tool"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Tool.File != "" {
				json.NewEncoder(w).Encode(preflightPlan{
					Entries: []preflightInput{
						{File: body.Tool.File, Size: 1024},
					},
				})
			} else {
				json.NewEncoder(w).Encode(preflightPlan{
					Entries: []preflightInput{
						{File: "10.8.79.206/sys_data/sys-buddyinfo.log", Size: 1024},
						{File: "10.8.79.206/cluster/messages", Size: 2048},
					},
				})
			}
		case strings.HasSuffix(r.URL.Path, "/materializations/bundle"):
			http.Error(w, "bundle disabled", http.StatusNotImplemented)
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			var req struct {
				FileID    string                         `json:"file_id"`
				Selection model.MaterializationSelection `json:"selection"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			requestedFiles = append(requestedFiles, req.FileID)
			requestedSelections = append(requestedSelections, req.Selection)
			mu.Unlock()

			h := sha256.Sum256([]byte("dummy content"))
			json.NewEncoder(w).Encode(model.MaterializationManifest{
				MaterializationID: "mat-" + filepath.Base(req.FileID),
				FileID:            req.FileID,
				LocalRelativePath: "inputs/" + req.FileID,
				ContentSize:       13,
				ContentSHA256:     hex.EncodeToString(h[:]),
				Selection:         req.Selection,
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Write([]byte("dummy content"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}
	var (
		logMu sync.Mutex
		logs  strings.Builder
	)

	task := diagnosis.Task{
		JobID: "job",
		Run:   model.DiagnosisRun{ID: "run"},
		Issue: model.DiagnosisIssue{
			ID:        "issue-snapshot",
			Component: "sys_data",
		},
		WindowStart:             "2026-11-09 10:00:00",
		WindowEnd:               "2026-11-09 10:05:00",
		ConfiguredFiles:         []string{"10.8.79.206/sys_data/sys-buddyinfo.log", "10.8.79.206/cluster/messages"},
		MaxPrefetchSingleFileMB: 100,
		MaxPrefetchTotalMB:      500,
	}

	c.preMaterializeConfiguredInputs(context.Background(), task, NewTaskBroker(c, ws), func(s string) {
		logMu.Lock()
		logs.WriteString(s)
		logMu.Unlock()
	})

	mu.Lock()
	defer mu.Unlock()

	if len(requestedSelections) != 2 {
		t.Fatalf("expected 2 materializations requested, got %d", len(requestedSelections))
	}

	// sys-buddyinfo.log is a static snapshot and should have Kind="full" despite WindowStart/End
	// messages is a sequential log and should have Kind="time_window"
	foundSnapshotFull := false
	foundMessagesTimeWindow := false
	for i, f := range requestedFiles {
		if strings.Contains(f, "sys-buddyinfo.log") {
			if requestedSelections[i].Kind == "full" {
				foundSnapshotFull = true
			} else {
				t.Fatalf("expected sys-buddyinfo.log to have selection kind 'full', got %s", requestedSelections[i].Kind)
			}
		}
		if strings.Contains(f, "messages") {
			if requestedSelections[i].Kind == "time_window" {
				foundMessagesTimeWindow = true
			} else {
				t.Fatalf("expected messages to have selection kind 'time_window', got %s", requestedSelections[i].Kind)
			}
		}
	}
	if !foundSnapshotFull || !foundMessagesTimeWindow {
		t.Fatalf("snapshot or time window check failed: snapshot=%v, messages=%v", foundSnapshotFull, foundMessagesTimeWindow)
	}

	// Verify that summary output exists in logs
	logMu.Lock()
	logContent := logs.String()
	logMu.Unlock()
	if !strings.Contains(logContent, "[STEP 5/5 下载完成汇总]") {
		t.Fatalf("expected summary in logs, got %s", logContent)
	}
}

func TestPreMaterializeConfiguredInputs_SummaryBatchedChunks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/tool"):
			var body struct {
				Tool struct {
					File string `json:"file"`
				} `json:"tool"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			json.NewEncoder(w).Encode(preflightPlan{
				Entries: []preflightInput{
					{File: body.Tool.File, Size: 1024},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/materializations/bundle"):
			http.Error(w, "bundle disabled", http.StatusNotImplemented)
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			var req struct {
				FileID string `json:"file_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			h := sha256.Sum256([]byte("content"))
			json.NewEncoder(w).Encode(model.MaterializationManifest{
				MaterializationID: "mat-" + filepath.Base(req.FileID),
				FileID:            req.FileID,
				LocalRelativePath: "inputs/" + req.FileID,
				ContentSize:       7,
				ContentSHA256:     hex.EncodeToString(h[:]),
				Selection:         model.MaterializationSelection{Kind: "full"},
			})
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Write([]byte("content"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ManagerURL: server.URL, Token: "token"}

	var (
		emitMu     sync.Mutex
		emitChunks []string
	)
	emitFn := func(chunk string) {
		emitMu.Lock()
		emitChunks = append(emitChunks, chunk)
		emitMu.Unlock()
	}

	task := diagnosis.Task{
		JobID: "job",
		Run:   model.DiagnosisRun{ID: "run"},
		Issue: model.DiagnosisIssue{
			ID:        "issue-batch",
			Component: "sys_data",
		},
		ConfiguredFiles:         []string{"file1.log", "file2.log", "file3.log"},
		MaxPrefetchSingleFileMB: 100,
		MaxPrefetchTotalMB:      500,
	}

	c.preMaterializeConfiguredInputs(context.Background(), task, NewTaskBroker(c, ws), emitFn)

	// Verify that summary chunk contains all downloaded items in a single emit chunk rather than 3 separate emit calls
	foundSummaryChunk := false
	for _, chunk := range emitChunks {
		if strings.Contains(chunk, "[STEP 5/5 下载完成汇总]") {
			foundSummaryChunk = true
			if !strings.Contains(chunk, "[1/3]") || !strings.Contains(chunk, "[2/3]") || !strings.Contains(chunk, "[3/3]") {
				t.Fatalf("expected summary chunk to contain all 3 items batched, got: %s", chunk)
			}
		}
	}
	if !foundSummaryChunk {
		t.Fatalf("did not find batched summary chunk in emit calls")
	}
}
