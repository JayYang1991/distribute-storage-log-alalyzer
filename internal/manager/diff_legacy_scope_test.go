package manager

import (
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupScopedDiffServer(t *testing.T) (*Server, string, *model.LogArchive) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "diff_scope_legacy_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(tmpDir) })

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	srv := &Server{cfg: cfg, store: s}

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(filepath.Join(extractDir, "cluster"), 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	osdContent := "" +
		"2026-09-15 08:00:00 [INFO] service startup success on port 8080\n" +
		"2026-09-15 09:30:00 [INFO] periodic cache flush ok\n" +
		"2026-09-15 14:00:00 [ERROR] disk_sector_corrupt at lba 0x1000\n"
	if err := os.WriteFile(filepath.Join(extractDir, "cluster", "osd.log"), []byte(osdContent), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	svcContent := "2026-09-15 10:00:00 [INFO] svc heartbeat ok\n"
	if err := os.WriteFile(filepath.Join(extractDir, "svc.log"), []byte(svcContent), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	osdInfo, _ := os.Stat(filepath.Join(extractDir, "cluster", "osd.log"))
	svcInfo, _ := os.Stat(filepath.Join(extractDir, "svc.log"))

	arc := &model.LogArchive{
		ID:          "arc_scope_legacy_01",
		Filename:    "ceph_cluster.tar.gz",
		Username:    "admin",
		ExtractPath: extractDir,
	}
	if err := s.SaveArchive(arc); err != nil {
		t.Fatalf("SaveArchive failed: %v", err)
	}
	_ = osdInfo
	_ = svcInfo
	return srv, extractDir, arc
}

func TestCollectScopedFiles_LegacyWrapper(t *testing.T) {
	srv, _, arc := setupScopedDiffServer(t)

	// 1. 基于 scope 子路径收集 (osd.log 58+ 字节, svc 为归档顶层文件)
	osdInfo, _ := os.Stat(filepath.Join(arc.ExtractPath, "cluster", "osd.log"))
	normMap, rawMap := srv.collectScopedFiles(arc, "cluster")
	if len(normMap) != 1 {
		t.Fatalf("scope=cluster 预期归一化文件 1 个，实际: %v", normMap)
	}
	if got := normMap["osd.log"]; got != osdInfo.Size() {
		t.Errorf("osd.log 大小预期 %d，实际: %d", osdInfo.Size(), got)
	}
	if got := rawMap["cluster/osd.log"]; got != osdInfo.Size() {
		t.Errorf("raw 路径键 'cluster/osd.log' 大小不符: %d", got)
	}

	// 2. 空 scope: 收集全包
	allNorm, allRaw := srv.collectScopedFiles(arc, "")
	if len(allNorm) != 2 || len(allRaw) != 2 {
		t.Errorf("空 scope 预期 2 个文件，实际 norm=%v raw=%v", allNorm, allRaw)
	}
	if _, ok := allNorm["svc.log"]; !ok {
		t.Errorf("全包收集应包含 svc.log: %v", allNorm)
	}

	// 3. 边界: nil 归档 / 空 ExtractPath
	nilNorm, _ := srv.collectScopedFiles(nil, "x")
	if len(nilNorm) != 0 {
		t.Errorf("nil 归档预期空结果，实际: %v", nilNorm)
	}
	arc2 := *arc
	arc2.ExtractPath = ""
	emptyNorm, _ := srv.collectScopedFiles(&arc2, "x")
	if len(emptyNorm) != 0 {
		t.Errorf("空 ExtractPath 预期空结果，实际: %v", emptyNorm)
	}
}

func TestMineScopedArchiveSamples_LegacyWrapper(t *testing.T) {
	srv, extractDir, arc := setupScopedDiffServer(t)

	// 0. 包级函数包装 (仅目录入参): 空目录直接返回，正常目录产出模板
	plainMiner := indexer.NewDrainMiner(0.55, 4)
	mineScopedArchiveSamples("", "cluster", plainMiner, 10)
	if plainMiner.TreeClusterCount() != 0 {
		t.Errorf("空目录预期不产出聚类，实际: %d", plainMiner.TreeClusterCount())
	}
	mineScopedArchiveSamples(extractDir, "cluster", plainMiner, 10)
	if plainMiner.TreeClusterCount() == 0 {
		t.Fatalf("包级 mineScopedArchiveSamples 预期产出聚类，实际 0")
	}

	// 1. nil 归档不 panic
	minerNil := indexer.NewDrainMiner(0.55, 4)
	srv.mineScopedArchiveSamples(nil, "cluster", minerNil, 100)
	if minerNil.TreeClusterCount() != 0 {
		t.Errorf("nil 归档预期不产出聚类，实际: %d", minerNil.TreeClusterCount())
	}

	// 2. 正常本地作用域挖掘 (同一模板重复行应产出聚类)
	miner := indexer.NewDrainMiner(0.55, 4)
	srv.mineScopedArchiveSamples(arc, "cluster", miner, 10)
	if miner.TreeClusterCount() == 0 {
		t.Fatalf("预期挖掘出日志模板聚类，实际 0 (truncated=%d)", miner.GetTruncatedClusters())
	}
	templates := miner.GetTemplates()
	if len(templates) == 0 {
		t.Fatal("预期产出日志模板")
	}

	// 3. 挖掘范围外 (scope 只圈 cluster) 不包含 svc.log 心跳
	for _, tp := range templates {
		if containsAll(tp.Pattern, "heartbeat") {
			t.Errorf("scope=cluster 不应挖掘出 svc.log 的心跳模板: %s", tp.Pattern)
		}
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestCompareFileTimeRanges_LegacyWrapper(t *testing.T) {
	srv, _, arc := setupScopedDiffServer(t)
	_ = arc

	// 缺失归档报错
	if _, err := srv.CompareFileTimeRanges("arc_missing", "cluster/osd.log", "a", "b", "c", "d"); err == nil {
		t.Fatal("归档不存在预期报错")
	}
	// 缺失文件路径报错
	if _, err := srv.CompareFileTimeRanges("arc_scope_legacy_01", "", "a", "b", "c", "d"); err == nil {
		t.Fatal("缺失文件路径预期报错")
	}

	// 正常比较: 08:00~10:00 (2 行) vs 14:00 (1 行 ERROR)
	report, err := srv.CompareFileTimeRanges(
		"arc_scope_legacy_01",
		"cluster/osd.log",
		"2026-09-15 08:00:00", "2026-09-15 10:00:00",
		"2026-09-15 14:00:00", "2026-09-15 16:00:00",
	)
	if err != nil {
		t.Fatalf("CompareFileTimeRanges failed: %v", err)
	}
	if report.ScopeType != "time_range" {
		t.Errorf("ScopeType 预期 time_range，实际: %s", report.ScopeType)
	}
	if report.FilePath != "cluster/osd.log" {
		t.Errorf("FilePath 预期 cluster/osd.log，实际: %s", report.FilePath)
	}
	if report.TotalLinesA != 2 {
		t.Errorf("窗口 A 预期 2 行，实际: %d", report.TotalLinesA)
	}
	if report.TotalLinesB != 1 {
		t.Errorf("窗口 B 预期 1 行，实际: %d", report.TotalLinesB)
	}
}
