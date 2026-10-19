package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

// writeSearchFixture 构造一个多行日志文件，返回 (路径, 总行数)
func writeSearchFixture(t *testing.T, dir string, total int) (string, int) {
	t.Helper()
	path := filepath.Join(dir, "legacy_app.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	for i := 1; i <= total; i++ {
		if i%10 == 0 {
			fmt.Fprintf(f, "2026-09-16 10:%02d:00 [ERROR] legacy_disk_error_line id=%d\n", i%60, i)
		} else {
			fmt.Fprintf(f, "2026-09-16 10:%02d:00 [INFO] normal processing id=%d\n", i%60, i)
		}
	}
	_ = f.Close()
	return path, total
}

func TestSearchInSingleFile_LegacyWrapper(t *testing.T) {
	dir := t.TempDir()
	path, total := writeSearchFixture(t, dir, 120)

	// 1. 字面量检索 (兼容旧签名包装)
	hits := searchInSingleFile(context.Background(), path, "legacy_app.log", nil, []byte("legacy_disk_error_line"), false, false, false, "", 0, 100)
	if len(hits) != 12 {
		t.Fatalf("预期命中 12 条 ERROR 行，实际: %d", len(hits))
	}
	if hits[0].Content == "" || hits[0].LineNumber == 0 {
		t.Errorf("命中内容与行号不应为空: %+v", hits[0])
	}

	// 2. 正则检索
	re := regexp.MustCompile(`id=\d+`)
	regHits := searchInSingleFile(context.Background(), path, "legacy_app.log", re, nil, true, true, false, "", 0, 10)
	if len(regHits) != 10 {
		t.Fatalf("maxHits=10 预期截断为 10 条，实际: %d", len(regHits))
	}

	// 3. 整词匹配: sloppy 与查找词不构成整词
	wordHits := searchInSingleFile(context.Background(), path, "legacy_app.log", nil, []byte("INFO"), true, false, true, "", 0, 5)
	if len(wordHits) == 0 {
		t.Fatal("整词匹配 INFO 应有命中")
	}

	// 4. 级别过滤 (仅 ERROR 级)
	levelHits := searchInSingleFile(context.Background(), path, "legacy_app.log", nil, nil, false, false, false, "ERROR", 0, 100)
	if len(levelHits) != 12 {
		t.Errorf("级别过滤 ERROR 预期 12 条，实际: %d", len(levelHits))
	}

	// 5. 不存在的文件: 兼容旧签名静默返回 nil
	if got := searchInSingleFile(context.Background(), filepath.Join(dir, "missing.log"), "missing.log", nil, []byte("x"), false, false, false, "", 0, 10); got != nil {
		t.Errorf("文件不存在预期返回 nil，实际: %d", len(got))
	}

	_ = total
}

func TestSearchChunk_LegacyWrapper(t *testing.T) {
	dir := t.TempDir()
	path, total := writeSearchFixture(t, dir, 240)

	chunks, err := calculateFileChunks(path, fileSizeOf(t, path), 3)
	if err != nil {
		t.Fatalf("calculateFileChunks failed: %v", err)
	}
	if len(chunks) != 3 {
		t.Fatalf("预期切 3 块，实际: %d", len(chunks))
	}

	covLines := 0
	for _, chunk := range chunks {
		res := searchChunk(context.Background(), path, "legacy_app.log", chunk, nil, []byte("legacy_disk_error_line"), false, false, false, "", 0)
		if res.err != nil {
			t.Fatalf("分块检索出错: %v", res.err)
		}
		if res.totalLines <= 0 {
			t.Errorf("分块 %d 行数应大于 0", chunk.index)
		}
		for _, hit := range res.hits {
			if !bytes.Contains([]byte(hit.Content), []byte("legacy_disk_error_line")) {
				t.Errorf("分块命中内容不符: %+v", hit)
			}
		}
		covLines += int(res.totalLines)
	}
	if covLines != total {
		t.Errorf("分块覆盖总行数预期 %d，实际: %d", total, covLines)
	}
}

func fileSizeOf(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	return fi.Size()
}

func TestLineMatcherCanSkipFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big_no_hint.log")
	// 布隆索引仅为 >=1MB 的文件构建，构造足量的重复日志行
	content := ""
	for i := 0; i < 22000; i++ {
		content += fmt.Sprintf("2026-09-16 10:%02d:%02d [INFO] alpha beta delta epsilon sample id=%d\n", i%60, i%60, i)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if fi, _ := os.Stat(path); fi.Size() < 1<<20 {
		t.Fatalf("fixture 应超过 1MB: %d", fi.Size())
	}

	bloomIdx, err := GetOrBuildBloomIndex(path)
	if err != nil || bloomIdx == nil || len(bloomIdx.Chunks) == 0 {
		t.Fatalf("构建布隆索引失败: %v (idx=%v)", err, bloomIdx)
	}

	// 1. 您需要的关键词在所有分块布隆过滤器判定不存在 -> 可跳过
	lm := &lineMatcher{}
	lm.Terms = [][]byte{[]byte("zzzz_absent_keyword")}
	if got := lm.canSkipFile(bloomIdx); !got {
		t.Error("完全缺失关键词预期可整文件跳过")
	}

	// 2. 存在的关键词不可跳过
	lm2 := &lineMatcher{}
	lm2.Terms = [][]byte{[]byte("epsilon")}
	if got := lm2.canSkipFile(bloomIdx); got {
		t.Error("存在的关键词预期不可跳过")
	}

	// 3. 边界: 无分块 / 无关键词
	lmEmpty := &lineMatcher{}
	if lmEmpty.canSkipFile(bloomIdx) {
		t.Error("无关键词不可跳过")
	}
	if lmEmpty.canSkipFile(&ChunkBloomIndex{}) {
		t.Error("无分块索引不可跳过")
	}
	if lmEmpty.canSkipFile(nil) {
		t.Error("nil 索引不可跳过")
	}
}

func TestBytesSearchHelpers(t *testing.T) {
	// bytesContainsFoldASCII
	if !bytesContainsFoldASCII([]byte("HeLLo World"), []byte("hello")) {
		t.Error("忽略大小写 ASCII 匹配失败")
	}
	if !bytesContainsFoldASCII([]byte("x"), []byte("")) {
		t.Error("空查找串应恒真")
	}
	if bytesContainsFoldASCII([]byte("short"), []byte("shorter")) {
		t.Error("查找串长于源串应返回 false")
	}

	// isWordByte 与 isDigit
	if !isWordByte('a') || !isWordByte('Z') || !isWordByte('0') || !isWordByte('_') {
		t.Error("字母/数字/下划线应为单词字符")
	}
	if isWordByte('-') || isWordByte(' ') {
		t.Error("标点与空格不应为单词字符")
	}
	for c := byte('0'); c <= '9'; c++ {
		if !isDigit(c) {
			t.Errorf("isDigit(%c) 应为 true", c)
		}
	}
	if isDigit('a') || isDigit(' ') {
		t.Error("非数字应返回 false")
	}

	// bytesContainsWholeWord
	cases := []struct {
		name string
		s    string
		sub  string
		ci   bool
		want bool
	}{
		{"整词命中", "mount sda1 on /data ok", "mount", false, true},
		{"部分词不算命中", "remounted", "mount", false, false},
		{"点号算词边界", "osd.0 failed", "osd", true, true},
		{"前边界拦截", "nosd log", "osd", false, false},
		{"后边界拦截", "osdx", "osd", true, false},
		{"忽略大小写整词", "OSD marked down", "osd", false, true},
		{"大小写敏感不匹配", "OSD marked down", "osd", true, false},
		{"空查找串", "anything", "", false, true},
		{"查找串比源串长", "ab", "abcdef", false, false},
	}
	for _, c := range cases {
		if got := bytesContainsWholeWord([]byte(c.s), []byte(c.sub), c.ci); got != c.want {
			t.Errorf("[%s] bytesContainsWholeWord(%q,%q,%v) = %v, 预期 %v", c.name, c.s, c.sub, c.ci, got, c.want)
		}
	}

	// extractLongestSearchLiteral
	if got := extractLongestSearchLiteral(`disk_(sector|io)_error\b.*verbose`); got != "verbose" {
		t.Errorf("最长字面量预期 \"verbose\"，实际: %q", got)
	}
	if got := extractLongestSearchLiteral(`.*+?^${}()|[]\`); got != "" {
		t.Errorf("纯正则元字符无字面量，实际: %q", got)
	}
}

func TestSearchTaskHandler_UsesLegacyMatchers(t *testing.T) {
	// 端到端: 走 handleSearchTask -> SearchLogsContext (内部使用这些匹配器)
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = t.TempDir()
	agent := NewAgent(cfg)

	extractDir := filepath.Join(cfg.DataDir, "users", "admin", "extracted", "arc_legacy_001")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if _, n := writeSearchFixture(t, extractDir, 50); n != 50 {
		t.Fatalf("fixture 行数不符: %d", n)
	}

	reqData, _ := json.Marshal(struct {
		ExtractDir string            `json:"extract_dir"`
		Query      model.SearchQuery `json:"query"`
	}{
		ExtractDir: extractDir,
		Query: model.SearchQuery{
			ArchiveID: "arc_legacy_001",
			FilePath:  "legacy_app.log",
			Keyword:   "legacy_disk_error_line",
			Page:      1,
			PageSize:  10,
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/worker/tasks/search", bytes.NewReader(reqData))
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	w := httptest.NewRecorder()
	agent.handleSearchTask(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("预期 200，实际: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if total, ok := resp["total_hits"].(float64); !ok || total != 5 {
		t.Errorf("预期 50 行里命中 5 条 legacy_disk_error_line，实际: %v", resp["total_hits"])
	}
}
