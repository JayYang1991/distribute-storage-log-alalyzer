package manager

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestCompareArchivesDiff(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_test_*")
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

	// 1. 创建基准包 A 的目录与日志
	dirA := filepath.Join(tmpDir, "extract_a")
	_ = os.MkdirAll(dirA, 0755)
	_ = os.WriteFile(filepath.Join(dirA, "app.log"), []byte(
		"2026-09-11 10:00:00 [INFO] service startup success\n"+
			"2026-09-11 10:01:00 [INFO] query processed normal\n",
	), 0644)

	arcA := &model.LogArchive{
		ID:          "arc_a",
		Filename:    "baseline_normal.tar.gz",
		Username:    "admin",
		ExtractPath: dirA,
	}
	_ = s.SaveArchive(arcA)

	// 2. 创建故障包 B 的目录与日志 (多了 crash.log，且包含 OOM 致命错误)
	dirB := filepath.Join(tmpDir, "extract_b")
	_ = os.MkdirAll(dirB, 0755)
	_ = os.WriteFile(filepath.Join(dirB, "app.log"), []byte(
		"2026-09-12 10:00:00 [INFO] service startup success\n"+
			"2026-09-12 10:01:00 [ERROR] Out of memory: Kill process 1234 (app)\n"+
			"2026-09-12 10:02:00 [ERROR] Out of memory: Kill process 5678 (worker)\n",
	), 0644)
	_ = os.WriteFile(filepath.Join(dirB, "crash.log"), []byte(
		"2026-09-12 10:03:00 [FATAL] Core dumped on SIGSEGV\n",
	), 0644)

	arcB := &model.LogArchive{
		ID:          "arc_b",
		Filename:    "incident_crash.tar.gz",
		Username:    "admin",
		ExtractPath: dirB,
	}
	_ = s.SaveArchive(arcB)

	// 模拟 B 的诊断报告
	_ = s.SaveReport(&model.DiagnosisReport{
		ArchiveID:   "arc_b",
		TotalEvents: 2,
		SeveritySummary: map[string]int{
			"FATAL": 1,
			"ERROR": 1,
		},
		Events: []model.DiagnosisEvent{
			{
				RuleName: "OOM Killer",
				Severity: model.SeverityFatal,
				FilePath: "app.log",
			},
		},
	})

	// 3. 执行对比
	diffRep, err := srv.CompareArchives("arc_a", "arc_b")
	if err != nil {
		t.Fatalf("CompareArchives failed: %v", err)
	}

	// 4. 验证对比结果
	if len(diffRep.AddedFiles) != 1 || diffRep.AddedFiles[0] != "crash.log" {
		t.Errorf("expected added file crash.log, got: %v", diffRep.AddedFiles)
	}

	if len(diffRep.NewFatalEvents) != 1 {
		t.Errorf("expected 1 new fatal event in B, got: %d", len(diffRep.NewFatalEvents))
	}

	// 验证挖掘出 B 中特有的新增日志模板
	if len(diffRep.NewTemplates) == 0 {
		t.Errorf("expected new anomaly templates in B, got none")
	} else {
		topTpl := diffRep.NewTemplates[0]
		if topTpl.SampleFile == "" {
			t.Errorf("expected top template SampleFile not empty, got %q", topTpl.SampleFile)
		}
		if topTpl.SampleLine <= 0 {
			t.Errorf("expected top template SampleLine > 0, got %d", topTpl.SampleLine)
		}
		if topTpl.ArchiveID != arcB.ID {
			t.Errorf("expected top template ArchiveID %q, got %q", arcB.ID, topTpl.ArchiveID)
		}
		t.Logf("✔ 样本定位验证通过: File=%s, Line=%d, ArchiveID=%s, Sample=%s",
			topTpl.SampleFile, topTpl.SampleLine, topTpl.ArchiveID, topTpl.Sample)
	}

	t.Logf("✔ 差分对比成功，总结: %s", diffRep.SummaryText)
}

func TestCompareArchivesDiff_LogLevelFilter(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_lvl_test_*")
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

	dirA := filepath.Join(tmpDir, "extract_a")
	_ = os.MkdirAll(dirA, 0755)
	_ = os.WriteFile(filepath.Join(dirA, "app.log"), []byte(
		"2026-09-12 10:00:00 [INFO] service startup success\n",
	), 0644)

	arcA := &model.LogArchive{
		ID:          "arc_a_lvl",
		Filename:    "a.tar.gz",
		Username:    "admin",
		ExtractPath: dirA,
	}
	_ = s.SaveArchive(arcA)

	dirB := filepath.Join(tmpDir, "extract_b")
	_ = os.MkdirAll(dirB, 0755)
	_ = os.WriteFile(filepath.Join(dirB, "app.log"), []byte(
		"2026-09-12 10:00:00 [INFO] service startup success\n"+
			"2026-09-12 10:01:00 [INFO] regular query completed in 5ms\n"+
			"2026-09-12 10:01:01 [INFO] regular query completed in 8ms\n"+
			"2026-09-12 10:02:00 [DEBUG] debug packet trace 0x1122\n"+
			"2026-09-12 10:02:01 [DEBUG] debug packet trace 0x1123\n"+
			"2026-09-12 10:03:00 [WARN] buffer pool nearly full 92%\n"+
			"2026-09-12 10:04:00 [ERROR] disk write failure /dev/sdb1\n"+
			"2026-09-12 10:05:00 [FATAL] panic: nil pointer dereference\n",
	), 0644)

	arcB := &model.LogArchive{
		ID:          "arc_b_lvl",
		Filename:    "b.tar.gz",
		Username:    "admin",
		ExtractPath: dirB,
	}
	_ = s.SaveArchive(arcB)

	_ = s.SaveReport(&model.DiagnosisReport{
		ArchiveID:   "arc_b_lvl",
		TotalEvents: 3,
		Events: []model.DiagnosisEvent{
			{
				RuleName: "Info Notice",
				Severity: model.SeverityInfo,
				FilePath: "app.log",
			},
			{
				RuleName: "Warn Buffer",
				Severity: model.SeverityWarning,
				FilePath: "app.log",
			},
			{
				RuleName: "Panic Crash",
				Severity: model.SeverityFatal,
				FilePath: "app.log",
			},
		},
	})

	// 1. 默认高危级别过滤 (WARN, ERROR, CRITICAL/FATAL)
	diffDefault, err := srv.CompareArchiveScopesWithOptions("arc_a_lvl", "", "arc_b_lvl", "", nil)
	if err != nil {
		t.Fatalf("CompareArchiveScopesWithOptions default failed: %v", err)
	}

	// 验证事件过滤：Info Notice 被过滤，仅保留 Warn Buffer 与 Panic Crash 2起
	if diffDefault.TotalEventsB != 2 {
		t.Errorf("expected 2 filtered events in B for default, got: %d", diffDefault.TotalEventsB)
	}
	if diffDefault.SeverityB["INFO"] != 0 {
		t.Errorf("expected 0 INFO events in SeverityB, got: %d", diffDefault.SeverityB["INFO"])
	}

	// 验证 Drain 模式过滤：INFO 与 DEBUG 模式被过滤，仅保留 WARN, ERROR, FATAL 3条
	for _, tpl := range diffDefault.NewTemplates {
		if tpl.Level == "INFO" || tpl.Level == "DEBUG" {
			t.Errorf("found unwanted %s template in default high-severity filter: %+v", tpl.Level, tpl)
		}
	}
	if len(diffDefault.NewTemplates) != 3 {
		t.Errorf("expected 3 new templates (WARN, ERROR, FATAL), got: %d", len(diffDefault.NewTemplates))
	}

	// 2. 自定义指定仅对比 ERROR 级别
	diffErrOnly, err := srv.CompareArchiveScopesWithOptions("arc_a_lvl", "", "arc_b_lvl", "", []string{"ERR"})
	if err != nil {
		t.Fatalf("CompareArchiveScopesWithOptions ERR failed: %v", err)
	}
	if len(diffErrOnly.NewTemplates) != 1 || diffErrOnly.NewTemplates[0].Level != "ERROR" {
		t.Errorf("expected exactly 1 ERROR template, got: %+v", diffErrOnly.NewTemplates)
	}

	// 3. 全选级别对比 (含 INFO, DEBUG)
	diffAll, err := srv.CompareArchiveScopesWithOptions("arc_a_lvl", "", "arc_b_lvl", "", []string{"FATAL", "ERROR", "WARN", "INFO", "DEBUG"})
	if err != nil {
		t.Fatalf("CompareArchiveScopesWithOptions ALL failed: %v", err)
	}
	if diffAll.TotalEventsB != 3 {
		t.Errorf("expected all 3 events in B, got: %d", diffAll.TotalEventsB)
	}
	// 新增模板包含 INFO, DEBUG, WARN, ERROR, FATAL 共 5 条
	if len(diffAll.NewTemplates) != 5 {
		t.Errorf("expected 5 new templates for all levels, got: %d", len(diffAll.NewTemplates))
	}
}

// TestPerformanceGuardian_ParallelMineFileListLargeFileChunking 差分对比性能看护用例：
// 模拟单个 4.8MB 的大文件，验证 parallelMineFileList 能够自动触发分块分治，
// 多核满载执行并在性能门禁时间内正确挖掘出所有日志模板
func TestPerformanceGuardian_ParallelMineFileListLargeFileChunking(t *testing.T) {
	tmpDir := t.TempDir()
	largeFilePath := filepath.Join(tmpDir, "large_osd_diff.log")

	f, err := os.Create(largeFilePath)
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 256*1024)
	totalLines := 50000
	for i := 1; i <= totalLines; i++ {
		switch i % 3 {
		case 0:
			fmt.Fprintf(w, "2026-10-15 10:00:%02d [ERROR] slow request 25.105 sec on disk /dev/nvme0n1 op=%d\n", i%60, i)
		case 1:
			fmt.Fprintf(w, "2026-10-15 10:00:%02d [WARN] heartbeat probe timeout on peer 192.168.1.%d:6800\n", i%60, i%250)
		default:
			fmt.Fprintf(w, "2026-10-15 10:00:%02d [INFO] tick pg status healthy pg_id=1.%x\n", i%60, i)
		}
	}
	_ = w.Flush()

	fi, err := os.Stat(largeFilePath)
	if err != nil {
		t.Fatalf("读取文件状态失败: %v", err)
	}
	t.Logf("构造差分性能看护文件大小: %d 字节 (%.2f MB)", fi.Size(), float64(fi.Size())/(1024*1024))

	miner := indexer.NewDrainMiner(0.55, 4)
	miner.SetAllowedLevels(map[string]bool{"ERROR": true, "WARN": true})

	startT := time.Now()
	parallelMineFileList([]string{largeFilePath}, miner, 0)
	duration := time.Since(startT)

	t.Logf("差分多核并行挖掘 50,000 行大文件耗时: %v", duration)

	// 性能看护门禁：50000 行（4.8MB）日志在多核分块流水线下必须在 2.5 秒内完成
	if duration > 2500*time.Millisecond {
		t.Errorf("差分挖掘性能劣化告警: 耗时 %v 超出性能门禁 2500ms", duration)
	}

	templates := miner.GetTemplates()
	if len(templates) == 0 {
		t.Errorf("未挖掘出任何模板")
	}

	totalCount := int64(0)
	for _, tpl := range templates {
		totalCount += tpl.Count
	}
	// 50,000 行中约 2/3 为 WARN 和 ERROR (约 33,333 行)
	expectedMin := int64(30000)
	if totalCount < expectedMin {
		t.Errorf("挖掘模板覆盖行数不足: 实际=%d, 期望>=%d", totalCount, expectedMin)
	}
	t.Logf("成功挖掘模板数量: %d, 覆盖告警行数: %d", len(templates), totalCount)
}


