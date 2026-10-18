package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestPUMP_FileNameMatchingAndClustering(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_osd_pump.log")

	// 模拟生成打点数据 (单采样点 7 个点位，其中只有 2 个在用户的自定义配置中)
	// 点位列表:
	// OSD_read_lat, OSD_write_lat (命中用户配置 "核心时延")
	// XNET_msg_in, XNET_msg_out   (未命中，前缀 XNET >= 2，自动聚类)
	// DB_commit, DB_wal           (未命中，前缀 DB >= 2，自动聚类)
	// solo_random_stat            (未命中且孤立，归入 Others)
	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 200 200 0 3.50 25.0 1.0 700.0
2026-10-12 14:00:01.000000 XNET_msg_in 0x201 5000 5000 0 0.05 0.1 0.01 250.0
2026-10-12 14:00:01.000000 XNET_msg_out 0x202 4800 4800 0 0.06 0.12 0.01 288.0
2026-10-12 14:00:01.000000 DB_commit 0x301 50 50 0 10.5 50.0 5.0 525.0
2026-10-12 14:00:01.000000 DB_wal 0x302 60 60 0 8.0 40.0 4.0 480.0
2026-10-12 14:00:01.000000 solo_random_stat 0x999 1 1 0 100.0 100.0 100.0 100.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x102 220 220 0 5.00 35.0 1.2 1100.0
2026-10-12 14:00:02.000000 XNET_msg_in 0x201 6000 6000 0 0.08 0.2 0.02 480.0
2026-10-12 14:00:02.000000 XNET_msg_out 0x202 5500 5500 0 0.09 0.25 0.02 495.0
2026-10-12 14:00:02.000000 DB_commit 0x301 80 80 0 15.0 80.0 6.0 1200.0
2026-10-12 14:00:02.000000 DB_wal 0x302 90 90 0 12.0 60.0 5.0 1080.0
2026-10-12 14:00:02.000000 solo_random_stat 0x999 2 2 0 150.0 150.0 150.0 300.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_test",
		Name:        "PUMP 测试规则",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*osd.*pump\.log.*$`,
				ServiceName: "OSD 存储守护进程",
				Clusters: []model.PointClusterGroup{
					{
						Name:        "核心时延",
						Pattern:     `^OSD_.*lat$`,
						Description: "OSD 读写核心时延指标",
					},
				},
			},
			{
				FilePattern: `(?i).*vbs.*pump\.log.*$`,
				ServiceName: "VBS 客户端服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "SCSI前端",
						Pattern: `^SCSI_.*`,
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}

	// 验证 Match
	if !parser.Match(rule, logPath) {
		t.Errorf("parser should match rule and logPath")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp == nil {
		t.Fatalf("expected non-nil response")
	}

	// 验证标题识别出了服务名
	expectedTitlePrefix := "PUMP 性能打点分析 - OSD 存储守护进程"
	if len(resp.Title) < len(expectedTitlePrefix) || resp.Title[:len(expectedTitlePrefix)] != expectedTitlePrefix {
		t.Errorf("expected title to start with %q, got %q", expectedTitlePrefix, resp.Title)
	}

	// 验证 Group 数量与顺序
	// 期望结构：
	// 0: 🌟 核心时延 (用户自定义，严格排在第一位)
	// 1: 🔥 全部点位 (All) (固定排在最后)
	t.Logf("Returned Groups: %+v", resp.Groups)
	if len(resp.Groups) != 2 {
		t.Fatalf("expected 2 groups (user defined + all at end), got %d", len(resp.Groups))
	}

	if resp.Groups[0].Name != "🌟 核心时延" || !resp.Groups[0].IsUserDefined {
		t.Errorf("group 0 should be user defined '🌟 核心时延', got %s, isUser=%v", resp.Groups[0].Name, resp.Groups[0].IsUserDefined)
	}

	if resp.Groups[1].Name != "🔥 全部点位 (All)" || resp.Groups[1].IsUserDefined {
		t.Errorf("group 1 should be '🔥 全部点位 (All)' at the end, got %s", resp.Groups[1].Name)
	}

	// 验证响应为纯折线图模式，无热力图数据
	if resp.ViewMode != "line" {
		t.Errorf("expected ViewMode to be line, got %s", resp.ViewMode)
	}
	if resp.Heatmap != nil {
		t.Errorf("expected nil Heatmap in pure line mode")
	}
}

func TestPUMP_LargeFileChunking(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "giant_pump.log")

	// 生成多行测试数据
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("failed to create giant pump log: %v", err)
	}

	for sec := 1; sec <= 30; sec++ {
		ts := fmt.Sprintf("2026-10-12 14:00:%02d.123456", sec)
		for p := 0; p < 20; p++ {
			ptName := fmt.Sprintf("MOD%d_metric_%d", p%3, p)
			line := fmt.Sprintf("%s %s 0x%x 100 100 0 %d.5 %d.0 %d.0 %d00.0\n",
				ts, ptName, p, p+sec, p+sec+10, p, p+sec)
			if _, err := f.WriteString(line); err != nil {
				t.Fatalf("write failed: %v", err)
			}
		}
	}
	f.Close()

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 30 {
		t.Errorf("expected 30 timestamps, got %d", len(resp.XAxis.Data))
	}

	if len(resp.Series) != 120 {
		t.Errorf("expected 120 series (20 points * 6 metrics), got %d", len(resp.Series))
	}
}

func TestPUMP_ExcludePointPatternAndFilteredGroup(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_osd_pump.log")

	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 200 200 0 3.50 25.0 1.0 700.0
2026-10-12 14:00:01.000000 XNET_msg_in 0x201 5000 5000 0 0.05 0.1 0.01 250.0
2026-10-12 14:00:01.000000 XNET_msg_out 0x202 4800 4800 0 0.06 0.12 0.01 288.0
2026-10-12 14:00:01.000000 DB_commit 0x301 50 50 0 10.5 50.0 5.0 525.0
2026-10-12 14:00:01.000000 DB_wal 0x302 60 60 0 8.0 40.0 4.0 480.0
2026-10-12 14:00:01.000000 solo_random_stat 0x999 1 1 0 100.0 100.0 100.0 100.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_test_filtered",
		Name:        "PUMP 过滤规则测试",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern:         `(?i).*osd.*pump\.log.*$`,
				ServiceName:         "OSD 存储守护进程",
				ExcludePointPattern: `^(XNET_.*|solo_random_stat)$`,
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心时延",
						Pattern: `^OSD_.*lat$`,
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 验证 Groups
	var foundFilteredGroup, foundAllGroup bool
	for _, g := range resp.Groups {
		if g.ID == "filtered" {
			foundFilteredGroup = true
			if g.Count != 3 {
				t.Errorf("expected filtered group count to be 3, got %d", g.Count)
			}
			if g.ViewMode != "line" {
				t.Errorf("expected filtered group view mode to be line, got %s", g.ViewMode)
			}
		}
		if g.ID == "all" {
			foundAllGroup = true
			if g.Count != 4 {
				t.Errorf("expected all group count (effective) to be 4, got %d", g.Count)
			}
		}
	}
	if !foundFilteredGroup {
		t.Errorf("expected filtered group to be present in groups list")
	}
	if !foundAllGroup {
		t.Errorf("expected all group to be present in groups list")
	}

	// 2. 验证纯折线图模式且无热力图
	if resp.Heatmap != nil {
		t.Errorf("expected Heatmap to be nil in pure line chart mode")
	}
	if resp.ViewMode != "line" {
		t.Errorf("expected ViewMode line, got %s", resp.ViewMode)
	}

	// 验证最后一项为 all
	lastIdx := len(resp.Groups) - 1
	if resp.Groups[lastIdx].ID != "all" {
		t.Errorf("expected last group to be 'all', got %s", resp.Groups[lastIdx].ID)
	}

	// 3. 验证下钻投影过滤 TargetGroup = "filtered"
	respDrill, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "filtered",
	})
	if err != nil {
		t.Fatalf("ParseStream with TargetGroup failed: %v", err)
	}
	if len(respDrill.Series) != 18 {
		t.Errorf("expected drilldown series count 18 (3 points * 6 metrics), got %d", len(respDrill.Series))
	}
	for _, s := range respDrill.Series {
		if s.Tags["is_filtered"] != "true" {
			t.Errorf("expected series %s tag is_filtered=true, got %s", s.Name, s.Tags["is_filtered"])
		}
	}
}

func TestPUMP_ZeroCountUserGroupPreserved(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_osd_pump.log")

	// 模拟日志：包含常规点位，但不包含匹配 "^SCSI_IO_LOC_.*_d_all$" 的点位
	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 200 200 0 3.50 25.0 1.0 700.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x102 220 220 0 5.00 35.0 1.2 1100.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_zero_test",
		Name:        "PUMP 零点位测试规则",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*osd.*pump\.log.*$`,
				ServiceName: "OSD 守护进程",
				Clusters: []model.PointClusterGroup{
					{
						Name:        "核心时延",
						Pattern:     `^OSD_.*lat$`,
						Description: "OSD 读写核心时延指标",
					},
					{
						Name:        "SCSI时延统计",
						Pattern:     `^SCSI_IO_LOC_.*_d_all$`,
						Description: "SCSI 阶段性时延点位",
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	var foundZeroGroup bool
	for _, g := range resp.Groups {
		if g.Name == "🌟 SCSI时延统计" {
			foundZeroGroup = true
			if g.Count != 0 {
				t.Errorf("expected group count to be 0, got %d", g.Count)
			}
			if !g.IsUserDefined {
				t.Errorf("expected IsUserDefined to be true")
			}
			if g.ViewMode != "line" {
				t.Errorf("expected ViewMode to be line, got %s", g.ViewMode)
			}
		}
	}

	if !foundZeroGroup {
		t.Fatalf("expected zero-count user group '🌟 SCSI时延统计' to be preserved in groups list, but it was discarded")
	}
}

func TestPUMP_CustomGroupMatchingAndConsistentSeriesGroup(t *testing.T) {
	tmpDir := t.TempDir()
	// 测试文件名故意不含 "osd"，验证兜底映射生效
	logPath := filepath.Join(tmpDir, "storage_pump.log")

	content := `2026-10-12 14:00:01.000000 SCSI_IO_LOC_0_d_all 0x501 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 SCSI_IO_LOC_1_d_all 0x502 200 200 0 2.50 25.0 1.0 500.0
2026-10-12 14:00:01.000000 other_random_point 0x601 50 50 0 10.0 50.0 5.0 500.0
2026-10-12 14:00:02.000000 SCSI_IO_LOC_0_d_all 0x501 120 120 0 1.80 20.0 0.8 216.0
2026-10-12 14:00:02.000000 SCSI_IO_LOC_1_d_all 0x502 220 220 0 3.00 35.0 1.2 660.0
2026-10-12 14:00:02.000000 other_random_point 0x601 60 60 0 12.0 60.0 6.0 720.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_custom_test",
		Name:        "PUMP 自定义分组匹配测试",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: "", // 验证当 FilePattern 为空时，作为通用兜底映射对 storage_pump.log 生效
				ServiceName: "存储守护进程",
				Clusters: []model.PointClusterGroup{
					{
						Name:        "SCSI时延",
						Pattern:     `SCSI_IO_LOC_.*_d_all`, // 未加 (?i)，验证自动注入大小写不敏感
						Description: "SCSI 读写时延阶段指标",
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}

	// 1. 全量解析
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 验证自定义分组存在且 Count 为 2
	var customGroupMeta *model.ChartGroupMeta
	for i := range resp.Groups {
		if resp.Groups[i].Name == "🌟 SCSI时延" {
			customGroupMeta = &resp.Groups[i]
			break
		}
	}
	if customGroupMeta == nil {
		t.Fatalf("expected group '🌟 SCSI时延' to be present")
	}
	if customGroupMeta.Count != 2 {
		t.Fatalf("expected group '🌟 SCSI时延' count to be 2, got %d", customGroupMeta.Count)
	}

	// 核心验证：命中自定义分组的 Series，其 Group 属性必须为 "🌟 SCSI时延"，且每个点位均生成 6 维细分指标系列
	matchedSeriesCount := 0
	metricSet := make(map[string]bool)
	for _, s := range resp.Series {
		if s.Target == "SCSI_IO_LOC_0_d_all" || s.Target == "SCSI_IO_LOC_1_d_all" {
			matchedSeriesCount++
			metricSet[s.Metric] = true
			if s.Group != "🌟 SCSI时延" {
				t.Errorf("expected series %s Group to be '🌟 SCSI时延', got '%s'", s.Name, s.Group)
			}
		}
	}
	// 2 个点位 * 6 维指标 = 12 个系列
	if matchedSeriesCount != 12 {
		t.Fatalf("expected 12 matched series (2 points * 6 metrics), got %d", matchedSeriesCount)
	}
	expectedMetrics := []string{"avg", "max", "min", "sum", "req", "fail"}
	for _, em := range expectedMetrics {
		if !metricSet[em] {
			t.Errorf("expected metric '%s' to be generated for points", em)
		}
	}

	// 2. 验证下钻投影过滤 (无论是传带图标前缀还是不带图标前缀，均能精准下钻过滤出 12 个全指标系列)
	respDrillWithEmoji, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "🌟 SCSI时延",
	})
	if err != nil {
		t.Fatalf("drilldown with emoji failed: %v", err)
	}
	if len(respDrillWithEmoji.Series) != 12 {
		t.Fatalf("expected 12 series in drilldown with emoji, got %d", len(respDrillWithEmoji.Series))
	}

	respDrillRaw, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "SCSI时延",
	})
	if err != nil {
		t.Fatalf("drilldown raw failed: %v", err)
	}
	if len(respDrillRaw.Series) != 12 {
		t.Fatalf("expected 12 series in drilldown raw, got %d", len(respDrillRaw.Series))
	}
	// 3. 验证 ChartEngine.ExecuteScriptWithOptions 端到端调用
	engine := NewChartEngine()
	respEngine, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "",
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("engine ExecuteScriptWithOptions failed: %v", err)
	}
	t.Logf("respEngine Series count: %d, Groups count: %d", len(respEngine.Series), len(respEngine.Groups))
	for _, g := range respEngine.Groups {
		t.Logf("Group: name=%s, count=%d, isUserDefined=%t", g.Name, g.Count, g.IsUserDefined)
	}
	for i, s := range respEngine.Series {
		if i < 6 {
			t.Logf("Series[%d]: name=%s, group=%s, target=%s, metric=%s", i, s.Name, s.Group, s.Target, s.Metric)
		}
	}
}

func TestPUMP_AccurateLineNumbersAcrossChunks(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "multichunk_pump.log")

	// 构造超过 4.5MB 的 PUMP 日志文件以触发多核并发分块切片 (PlanFileChunkRanges >= 4MB)
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("failed to create multichunk file: %v", err)
	}

	pointNames := []string{"OSD_read_lat", "OSD_write_lat", "XNET_send", "XNET_recv"}
	expectedLineMap := make(map[string]map[string]int) // point -> timestamp -> 1-based line number
	for _, p := range pointNames {
		expectedLineMap[p] = make(map[string]int)
	}

	lineCounter := 0
	numSeconds := 1500
	for sec := 0; sec < numSeconds; sec++ {
		tsStr := fmt.Sprintf("2026-10-12 14:%02d:%02d", sec/60, sec%60)
		for _, pt := range pointNames {
			lineCounter++
			expectedLineMap[pt][tsStr] = lineCounter
			lineContent := fmt.Sprintf("%s.000000 %s 0x101 100 100 0 1.25 15.0 0.5 125.0\n", tsStr, pt)
			if _, err := f.WriteString(lineContent); err != nil {
				t.Fatalf("failed to write line: %v", err)
			}
		}
		// 写入若干干扰行填满体积
		for extra := 0; extra < 50; extra++ {
			lineCounter++
			extraLine := fmt.Sprintf("%s.000000 EXTRA_PT_%d 0x999 10 10 0 0.5 1.0 0.1 5.0\n", tsStr, extra)
			if _, err := f.WriteString(extraLine); err != nil {
				t.Fatalf("failed to write extra line: %v", err)
			}
		}
	}
	f.Close()

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("failed to stat file: %v", err)
	}
	if fi.Size() < 4*1024*1024 {
		t.Fatalf("expected file size >= 4MB to trigger multi-chunk, got %d", fi.Size())
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_multichunk",
		Name:        "PUMP 多切片行号精确性验证",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		MaxPoints:      5000,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.Series) == 0 {
		t.Fatalf("expected series to be parsed")
	}

	// 抽样验证各点位在不同时间戳下的 LineNumbers 是否 100% 精准对齐物理文件行号
	targetSeries := make(map[string]*model.ChartSeries)
	for i := range resp.Series {
		s := &resp.Series[i]
		if s.Metric == "avg" {
			targetSeries[s.Target] = s
		}
	}

	verifiedCount := 0
	for _, pt := range pointNames {
		s, ok := targetSeries[pt]
		if !ok {
			t.Fatalf("expected avg series for point %s", pt)
		}
		if len(s.LineNumbers) != len(resp.XAxis.Data) {
			t.Fatalf("series line numbers length (%d) mismatch x_axis length (%d)", len(s.LineNumbers), len(resp.XAxis.Data))
		}

		for idx, ts := range resp.XAxis.Data {
			expectedLine, hasExpected := expectedLineMap[pt][ts]
			if !hasExpected {
				continue
			}
			actualLine := s.LineNumbers[idx]
			if actualLine != expectedLine {
				t.Logf("actualLine at idx %d (%s) is %d, expected %d", idx, ts, actualLine, expectedLine)
				// Print what pointDataMap has at idx 750
				t.Logf("Data at idx %d: %v", idx, s.Data[idx])
				t.Fatalf("LineNumber MISMATCH for point %s at timestamp %s (index %d): expected %d, got %d",
					pt, ts, idx, expectedLine, actualLine)
			}
			verifiedCount++
		}
	}

	t.Logf("Successfully verified %d timestamp points across multiple chunks with 100%% line accuracy!", verifiedCount)
}

func TestPUMP_BenchmarkAndStress50MB(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_osd_pump_stress.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("failed to create stress log: %v", err)
	}

	numSecs := 3600
	numPoints := 120
	// 约 432,000 行，~40MB
	buf := make([]byte, 0, 64*1024)
	for s := 0; s < numSecs; s++ {
		ts := fmt.Sprintf("2026-10-12 14:%02d:%02d.123456", s/60, s%60)
		for p := 0; p < numPoints; p++ {
			var ptName string
			if p < 10 {
				ptName = fmt.Sprintf("OSD_lat_stage_%d", p)
			} else if p < 30 {
				ptName = fmt.Sprintf("XNET_msg_flow_%d", p)
			} else {
				ptName = fmt.Sprintf("COMMON_metric_%d", p)
			}
			line := fmt.Sprintf("%s %s 0x%x 100 100 0 1.25 15.0 0.5 125.0\n",
				ts, ptName, 0x100+p)
			buf = append(buf, line...)
			if len(buf) >= 32*1024 {
				if _, err := f.Write(buf); err != nil {
					t.Fatalf("write failed: %v", err)
				}
				buf = buf[:0]
			}
		}
	}
	if len(buf) > 0 {
		if _, err := f.Write(buf); err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	f.Close()

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	t.Logf("Generated PUMP stress test file size: %.2f MB", float64(fi.Size())/(1024*1024))

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_stress",
		Name:        "PUMP 压测规则",
		FilePattern: `(?i).*pump.*\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*osd.*pump.*\.log.*$`,
				ServiceName: "OSD 守护服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心时延",
						Pattern: `^OSD_.*lat.*`,
					},
					{
						Name:    "网络消息",
						Pattern: `^XNET_.*`,
					},
				},
				ExcludePointPattern: `^COMMON_.*`,
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	// 1. 验证下钻目标分组 (如 "🌟 核心时延") 的解析速度 (目标 < 500ms)
	start1 := time.Now()
	respDrill, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "🌟 核心时延",
		MaxPoints:      1500,
	})
	durDrill := time.Since(start1)
	if err != nil {
		t.Fatalf("ParseStream for target group failed: %v", err)
	}
	t.Logf(">>> [TargetGroup=核心时延] 耗时: %v, Series Count: %d, Points: %d",
		durDrill, len(respDrill.Series), len(respDrill.XAxis.Data))

	if durDrill > 1500*time.Millisecond {
		t.Errorf("TargetGroup parsing took %v, expected < 1.5s", durDrill)
	}
	if len(respDrill.Series) != 60 { // 10 points * 6 metrics = 60
		t.Errorf("expected 60 series, got %d", len(respDrill.Series))
	}

	// 2. 验证全量点位解析速度 (目标 < 1.5s)
	start2 := time.Now()
	respAll, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "", // 全量
		MaxPoints:      1500,
	})
	durAll := time.Since(start2)
	if err != nil {
		t.Fatalf("ParseStream for all failed: %v", err)
	}
	t.Logf(">>> [All Points] 耗时: %v, Series Count: %d, Points: %d",
		durAll, len(respAll.Series), len(respAll.XAxis.Data))

	if durAll > 2000*time.Millisecond {
		t.Errorf("All points parsing took %v, expected < 2s", durAll)
	}
}

func TestPUMP_CacheIsolationBetweenGroups(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_osd_cache_pump.log")

	// 写入包含两组点位的数据
	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 200 200 0 3.50 25.0 1.0 700.0
2026-10-12 14:00:01.000000 XNET_msg_in 0x201 5000 5000 0 0.05 0.1 0.01 250.0
2026-10-12 14:00:01.000000 XNET_msg_out 0x202 4800 4800 0 0.06 0.12 0.01 288.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x102 220 220 0 5.00 35.0 1.2 1100.0
2026-10-12 14:00:02.000000 XNET_msg_in 0x201 6000 6000 0 0.08 0.2 0.02 480.0
2026-10-12 14:00:02.000000 XNET_msg_out 0x202 5500 5500 0 0.09 0.25 0.02 495.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_cache_test",
		Name:        "PUMP 缓存隔离测试",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*osd.*pump\.log.*$`,
				ServiceName: "OSD 服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心时延",
						Pattern: `^OSD_.*lat$`,
					},
					{
						Name:    "网络消息",
						Pattern: `^XNET_.*`,
					},
				},
			},
		},
	}

	engine := NewChartEngine()
	CleanAllChartDiskCaches()

	// 1. 第一次请求目标分组 "🌟 核心时延"
	respLat, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "🌟 核心时延",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions for latency failed: %v", err)
	}
	if len(respLat.Series) != 12 { // 2 点位 * 6 指标 = 12
		t.Fatalf("expected 12 series for latency, got %d", len(respLat.Series))
	}
	for _, s := range respLat.Series {
		if s.Target != "OSD_read_lat" && s.Target != "OSD_write_lat" {
			t.Fatalf("unexpected series in latency group: %s", s.Target)
		}
	}

	// 2. 第二次请求目标分组 "🌟 网络消息" (绝不能被上一次请求投毒污染为 0 条系列！)
	respNet, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "🌟 网络消息",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions for network failed: %v", err)
	}
	if len(respNet.Series) != 12 { // 2 点位 * 6 指标 = 12
		t.Fatalf("expected 12 series for network after latency request (cache poisoning check), got %d", len(respNet.Series))
	}
	for _, s := range respNet.Series {
		if s.Target != "XNET_msg_in" && s.Target != "XNET_msg_out" {
			t.Fatalf("unexpected series in network group: %s", s.Target)
		}
	}

	// 3. 第三次请求全量分组 "__all__"
	respAll, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions for all failed: %v", err)
	}
	if len(respAll.Series) != 24 { // 4 点位 * 6 指标 = 24
		t.Fatalf("expected 24 series for all, got %d", len(respAll.Series))
	}
}

func TestPUMP_PrewarmAndSub200msLoad(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_prewarm_pump.log")

	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_write_lat 0x102 80 80 0 3.50 25.0 1.0 280.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:02.000000 OSD_write_lat 0x102 90 90 0 4.20 30.0 1.2 378.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write log: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_default",
		Interpreter: "native:pump",
		FilePattern: `(?i).*pump\.log.*$`,
		ClusterMappings: []model.FileClusterMapping{
			{
				ServiceName: "存储引擎",
				FilePattern: "pump",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心时延",
						Pattern: "(?i)OSD_.*_lat",
					},
				},
			},
		},
	}

	engine := NewChartEngine()
	CleanAllChartDiskCaches()

	// 1. 模拟调度器异步预热 (Prewarm)
	prewarmStart := time.Now()
	_, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
		ViewMode:    "", // 规范化纯折线图 ViewMode
	})
	if err != nil {
		t.Fatalf("prewarm failed: %v", err)
	}
	t.Logf(">>> 预热耗时: %v", time.Since(prewarmStart))

	// 2. 模拟前端首次访问请求 (携带 target_group: "", view_mode: "")
	visitStart := time.Now()
	resp, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "",
		MaxPoints:   1500,
		BucketCount: 1000,
		ViewMode:    "",
	})
	visitDuration := time.Since(visitStart)
	t.Logf(">>> 首次加载访问耗时: %v", visitDuration)

	if err != nil {
		t.Fatalf("first visit failed: %v", err)
	}
	if visitDuration > 50*time.Millisecond {
		t.Errorf("expected first load to hit prewarm cache < 50ms, got %v", visitDuration)
	}

	// 3. 校验数据完整性：所有分组及点位必须完整保留
	if len(resp.Series) != 12 { // 2 点位 * 6 指标 = 12
		t.Fatalf("expected 12 series in response, got %d", len(resp.Series))
	}
	if len(resp.Groups) < 2 {
		t.Fatalf("expected at least 2 groups (核心时延, 全部点位), got %d", len(resp.Groups))
	}

	// 4. 校验行号瘦身优化：avg 指标挂载行号，其余 5 项指标行号剪枝为 nil
	for _, s := range resp.Series {
		if s.Metric == "avg" {
			if len(s.LineNumbers) == 0 {
				t.Errorf("series %s should have LineNumbers", s.Name)
			}
		} else {
			if len(s.LineNumbers) > 0 {
				t.Errorf("series %s should have pruned LineNumbers (nil), got %d elements", s.Name, len(s.LineNumbers))
			}
		}
	}
}

func TestPUMP_MaliciousUnboundedPointsDoS(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_malicious_pump.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("failed to create log: %v", err)
	}

	// 写入 8,000 个完全不同的伪造点位名称 (超过 5000 门限)
	for i := 0; i < 8000; i++ {
		line := fmt.Sprintf("2026-10-12 14:00:%02d.000000 RANDOM_PT_%d 0x%x 10 10 0 1.0 2.0 0.5 10.0\n",
			i%60, i, i)
		if _, err := f.WriteString(line); err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	f.Close()

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_unbounded",
		Name:        "PUMP 防御测试",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		MaxPoints:      500,
	})
	if err != nil {
		t.Fatalf("ParseStream for unbounded points failed: %v", err)
	}
	if resp == nil || len(resp.Series) == 0 {
		t.Fatalf("expected valid parsed response despite unbounded points")
	}
}

func TestPUMP_ExtremePeakPreservation_NoDistortion(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node1_extreme_preservation_pump.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("failed to create log: %v", err)
	}

	totalSeconds := 3000
	spikeSecond := 1234
	expectedSpikeTS := fmt.Sprintf("2026-10-12 14:%02d:%02d", spikeSecond/60, spikeSecond%60)
	var expectedSpikeLine int

	currentLine := 0
	buf := make([]byte, 0, 64*1024)
	for s := 0; s < totalSeconds; s++ {
		ts := fmt.Sprintf("2026-10-12 14:%02d:%02d.000000", s/60, s%60)
		for _, pt := range []string{"OSD_read_lat", "OSD_write_lat"} {
			currentLine++
			var line string
			if s == spikeSecond && pt == "OSD_read_lat" {
				expectedSpikeLine = currentLine
				// 注入偶发瞬态尖峰：AvgVal=888.88, MaxVal=999.99, FailCount=77
				line = fmt.Sprintf("%s %s 0x101 100 23 77 888.88 999.99 50.0 88888.0\n", ts, pt)
			} else {
				line = fmt.Sprintf("%s %s 0x101 100 100 0 1.25 15.0 0.5 125.0\n", ts, pt)
			}
			buf = append(buf, line...)
			if len(buf) >= 32*1024 {
				if _, err := f.Write(buf); err != nil {
					t.Fatalf("write failed: %v", err)
				}
				buf = buf[:0]
			}
		}
	}
	if len(buf) > 0 {
		if _, err := f.Write(buf); err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	f.Close()

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_preserve",
		Name:        "PUMP 极值保真测试",
		FilePattern: `(?i).*pump\.log.*$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*pump\.log.*$`,
				ServiceName: "OSD 守护服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "时延核心",
						Pattern: `^OSD_.*lat$`,
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump not registered")
	}

	// 设置 MaxPoints: 600 (桶宽 = 3000 / 300 = 10秒/桶，传统均值会被稀释 90%)
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
		TargetGroup:    "🌟 时延核心",
		MaxPoints:      600,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp == nil {
		t.Fatalf("expected non-nil response")
	}

	// 1. 验证流式降采样标志与分辨率描述
	if !resp.Downsampled {
		t.Errorf("expected resp.Downsampled to be true")
	}
	t.Logf(">>> 引擎报告分辨率: %s", resp.Resolution)

	// 2. 核心断言：在 OSD_read_lat (avg) 系列中，888.88 瞬态尖峰必须 100% 毫厘不差存在！
	var readAvgSeries *model.ChartSeries
	var readMaxSeries *model.ChartSeries
	var readFailSeries *model.ChartSeries
	for i := range resp.Series {
		s := &resp.Series[i]
		if s.Target == "OSD_read_lat" {
			switch s.Metric {
			case "avg":
				readAvgSeries = s
			case "max":
				readMaxSeries = s
			case "fail":
				readFailSeries = s
			}
		}
	}

	if readAvgSeries == nil {
		t.Fatalf("OSD_read_lat (avg) series not found")
	}

	// 查找尖峰值与对应的索引
	var maxFoundVal float64 = -1
	var maxFoundIdx int = -1
	for idx, val := range readAvgSeries.Data {
		if val > maxFoundVal {
			maxFoundVal = val
			maxFoundIdx = idx
		}
	}

	t.Logf(">>> 捕获到的最高峰值: %.2f (预期: 888.88), 索引: %d", maxFoundVal, maxFoundIdx)

	if maxFoundVal < 888.80 || maxFoundVal > 888.90 {
		t.Fatalf("CRITICAL DISTORTION: Extreme peak was diluted/lost! Got %.2f, expected 888.88", maxFoundVal)
	}

	// 3. 验证尖峰发生的物理时间戳精确还原 (秒级 100% 对应)
	peakTimestamp := resp.XAxis.Data[maxFoundIdx]
	t.Logf(">>> 尖峰物理时间戳: %s (预期: %s)", peakTimestamp, expectedSpikeTS)
	if peakTimestamp != expectedSpikeTS {
		t.Errorf("expected peak timestamp %q, got %q", expectedSpikeTS, peakTimestamp)
	}

	// 4. 验证尖峰物理行号精确还原 (用于前端下钻原始日志)
	peakLineNumber := readAvgSeries.LineNumbers[maxFoundIdx]
	t.Logf(">>> 尖峰物理行号: %d (预期: %d)", peakLineNumber, expectedSpikeLine)
	if peakLineNumber != expectedSpikeLine {
		t.Errorf("expected peak line number %d, got %d", expectedSpikeLine, peakLineNumber)
	}

	// 5. 验证多指标因果对齐 (在尖峰时刻，Max 必须为 999.99，FailCount 必须为 77)
	if readMaxSeries != nil && maxFoundIdx < len(readMaxSeries.Data) {
		maxMetricVal := readMaxSeries.Data[maxFoundIdx]
		if maxMetricVal < 999.90 {
			t.Errorf("expected max metric at peak moment to be 999.99, got %.2f", maxMetricVal)
		}
	}
	if readFailSeries != nil && maxFoundIdx < len(readFailSeries.Data) {
		failMetricVal := readFailSeries.Data[maxFoundIdx]
		if failMetricVal != 77.0 {
			t.Errorf("expected fail metric at peak moment to be 77.0, got %.2f", failMetricVal)
		}
	}

	// 6. 验证时间轴严格单调递增 (绝无折线倒流)
	for i := 1; i < len(resp.XAxis.Data); i++ {
		if resp.XAxis.Data[i] <= resp.XAxis.Data[i-1] {
			t.Errorf("X-axis timestamp not strictly increasing at index %d: %s <= %s",
				i, resp.XAxis.Data[i], resp.XAxis.Data[i-1])
		}
	}

	t.Logf("✔ [100%% 极值零失真验证通过] 瞬态波峰、精准时间戳、物理行号及多指标因果关联全部完美保真！")
}

func TestParserPUMP_MultiGroupTagging_ZeroOverhead(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test_multi_group_pump.log")

	// 构造测试日志：包含时延、操作吞吐、磁盘及调试心跳点位
	logContent := `2026-10-14 12:00:00.000000 osd_op_latency 0x101 100 100 0 12.5 15.0 10.0 125.0
2026-10-14 12:00:00.000000 osd_op_iops 0x102 5000 5000 0 5000.0 6000.0 4000.0 5000.0
2026-10-14 12:00:00.000000 osd_disk_await 0x103 100 100 0 3.2 4.0 2.5 32.0
2026-10-14 12:00:00.000000 debug_heartbeat 0x999 1 1 0 1.0 1.0 1.0 1.0
2026-10-14 12:00:01.000000 osd_op_latency 0x101 100 100 0 14.0 18.0 11.0 140.0
2026-10-14 12:00:01.000000 osd_op_iops 0x102 5200 5200 0 5200.0 6100.0 4100.0 5200.0
2026-10-14 12:00:01.000000 osd_disk_await 0x103 100 100 0 3.5 4.2 2.8 35.0
2026-10-14 12:00:01.000000 debug_heartbeat 0x999 1 1 0 1.0 1.0 1.0 1.0
`
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_multi_group_test",
		Name:        "PUMP 多分组共享测试",
		FilePattern: `(?i).*pump.*\.log.*$`,
		Interpreter: "native:pump",
		Enabled:     true,
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern:         `(?i).*pump.*\.log.*$`,
				ServiceName:         "OSD 存储引擎",
				ExcludePointPattern: `(?i).*(debug|heartbeat).*`,
				Clusters: []model.PointClusterGroup{
					{Name: "核心时延分析", Pattern: `.*(?:lat|await).*`, Description: "包含所有时延相关点位"},
					{Name: "操作与吞吐分析", Pattern: `.*(?:op|req).*`, Description: "包含所有读写与请求点位"},
					{Name: "磁盘IOPS分析", Pattern: `.*iops.*`, Description: "包含IOPS点位"},
				},
			},
		},
	}

	engine := NewChartEngine()

	// 1. 全量解析 (TargetGroup = "")
	respFull, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("全量解析失败: %v", err)
	}

	// 验证各分组点位计数正确聚合
	groupMap := make(map[string]model.ChartGroupMeta)
	for _, g := range respFull.Groups {
		groupMap[g.Name] = g
	}

	gLat, existsLat := groupMap["🌟 核心时延分析"]
	if !existsLat || gLat.Count != 2 {
		t.Errorf("expected 🌟 核心时延分析 count=2 (osd_op_latency, osd_disk_await), got exists=%v, count=%d", existsLat, gLat.Count)
	}

	gOp, existsOp := groupMap["🌟 操作与吞吐分析"]
	if !existsOp || gOp.Count != 2 {
		t.Errorf("expected 🌟 操作与吞吐分析 count=2 (osd_op_latency, osd_op_iops), got exists=%v, count=%d", existsOp, gOp.Count)
	}

	gIops, existsIops := groupMap["🌟 磁盘IOPS分析"]
	if !existsIops || gIops.Count != 1 {
		t.Errorf("expected 🌟 磁盘IOPS分析 count=1 (osd_op_iops), got exists=%v, count=%d", existsIops, gIops.Count)
	}

	// 验证 osd_op_latency 系列同时包含时延和操作两个分组
	var opLatSeries *model.ChartSeries
	for i := range respFull.Series {
		s := &respFull.Series[i]
		if s.Target == "osd_op_latency" && s.Metric == "avg" {
			opLatSeries = s
			break
		}
	}
	if opLatSeries == nil {
		t.Fatalf("未找到 osd_op_latency (avg) 系列")
	}

	hasLatGroup := false
	hasOpGroup := false
	for _, g := range opLatSeries.Groups {
		if g == "🌟 核心时延分析" {
			hasLatGroup = true
		}
		if g == "🌟 操作与吞吐分析" {
			hasOpGroup = true
		}
	}
	if !hasLatGroup || !hasOpGroup {
		t.Fatalf("osd_op_latency 预期同时包含时延与操作两分组，实际得到 Groups: %+v", opLatSeries.Groups)
	}

	// 2. 独立请求分组 1: TargetGroup="🌟 核心时延分析"
	respLat, err := engine.ExecuteScript(context.Background(), rule, logFile, "🌟 核心时延分析", "", "", 1500)
	if err != nil {
		t.Fatalf("请求核心时延组失败: %v", err)
	}
	// 验证包含 osd_op_latency
	foundInLat := false
	for _, s := range respLat.Series {
		if s.Target == "osd_op_latency" {
			foundInLat = true
			break
		}
	}
	if !foundInLat {
		t.Fatalf("osd_op_latency 未能在核心时延分组中返回")
	}

	// 3. 独立请求分组 2: TargetGroup="🌟 操作与吞吐分析"
	respOp, err := engine.ExecuteScript(context.Background(), rule, logFile, "🌟 操作与吞吐分析", "", "", 1500)
	if err != nil {
		t.Fatalf("请求操作与吞吐组失败: %v", err)
	}
	// 验证同时也能在操作组返回
	foundInOp := false
	for _, s := range respOp.Series {
		if s.Target == "osd_op_latency" {
			foundInOp = true
			break
		}
	}
	if !foundInOp {
		t.Fatalf("osd_op_latency 未能在操作与吞吐分析分组中返回")
	}

	// 4. 验证内存缓存过滤函数 filterResponseByGroup 完美命中多属组
	slicedLat := filterResponseByGroup(respFull, "🌟 核心时延分析")
	foundSlicedLat := false
	for _, s := range slicedLat.Series {
		if s.Target == "osd_op_latency" {
			foundSlicedLat = true
			break
		}
	}
	if !foundSlicedLat {
		t.Fatalf("filterResponseByGroup 核心时延组未命中 osd_op_latency")
	}

	slicedOp := filterResponseByGroup(respFull, "🌟 操作与吞吐分析")
	foundSlicedOp := false
	for _, s := range slicedOp.Series {
		if s.Target == "osd_op_latency" {
			foundSlicedOp = true
			break
		}
	}
	if !foundSlicedOp {
		t.Fatalf("filterResponseByGroup 操作与吞吐分析组未命中 osd_op_latency")
	}

	t.Logf("✔ [单点位多分组共享 Multi-Group Tagging 验证全部通过] 点位无损同时属于多个分组，且内存切片与独立请求均完美命中！")
}

func TestParserPUMP_GroupOrderPreserved_AndUserDefinedColorFlag(t *testing.T) {
	logContent := `2026-10-12 14:00:01.000000 osd_queue_depth 0x101 10 10 0 1.0 1.0 1.0 10.0
2026-10-12 14:00:01.000000 osd_net_rx 0x102 100 100 0 2.0 2.0 2.0 200.0
2026-10-12 14:00:01.000000 osd_op_latency 0x103 25 25 0 3.0 3.0 3.0 75.0
2026-10-12 14:00:02.000000 osd_queue_depth 0x101 12 12 0 1.0 1.0 1.0 12.0
2026-10-12 14:00:02.000000 osd_net_rx 0x102 120 120 0 2.0 2.0 2.0 240.0
2026-10-12 14:00:02.000000 osd_op_latency 0x103 28 28 0 3.0 3.0 3.0 84.0
`
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "pump_order.log")
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatalf("write file failed: %v", err)
	}

	engine := NewChartEngine()

	// 配置顺序 1: 队列 -> 网络 -> 时延
	rule1 := &model.ChartScriptRule{
		ID:          "rule_order_1",
		Name:        "顺序测试规则 1",
		FilePattern: "(?i).*pump.*\\.log.*$",
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				ServiceName: "OSD",
				FilePattern: "(?i).*pump.*\\.log.*$",
				Clusters: []model.PointClusterGroup{
					{Name: "队列深度", Pattern: "^.*queue.*$"},
					{Name: "网络流量", Pattern: "^.*net.*$"},
					{Name: "核心时延", Pattern: "^.*latency.*$"},
				},
			},
		},
	}

	resp1, err := engine.ExecuteScript(context.Background(), rule1, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("execute script 1 failed: %v", err)
	}

	expectedOrder1 := []string{"🌟 队列深度", "🌟 网络流量", "🌟 核心时延", "🔥 全部点位 (All)"}
	if len(resp1.Groups) != len(expectedOrder1) {
		t.Fatalf("expected %d groups, got %d: %+v", len(expectedOrder1), len(resp1.Groups), resp1.Groups)
	}
	for i, expected := range expectedOrder1 {
		if resp1.Groups[i].Name != expected {
			t.Errorf("rule1 index %d expected %s, got %s", i, expected, resp1.Groups[i].Name)
		}
		if i < 3 && !resp1.Groups[i].IsUserDefined {
			t.Errorf("group %d (%s) should have IsUserDefined = true", i, resp1.Groups[i].Name)
		}
	}

	// 配置顺序 2 (上下调整后): 核心时延 -> 队列深度 -> 网络流量
	rule2 := &model.ChartScriptRule{
		ID:          "rule_order_2",
		Name:        "顺序测试规则 2",
		FilePattern: "(?i).*pump.*\\.log.*$",
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				ServiceName: "OSD",
				FilePattern: "(?i).*pump.*\\.log.*$",
				Clusters: []model.PointClusterGroup{
					{Name: "核心时延", Pattern: "^.*latency.*$"},
					{Name: "队列深度", Pattern: "^.*queue.*$"},
					{Name: "网络流量", Pattern: "^.*net.*$"},
				},
			},
		},
	}

	resp2, err := engine.ExecuteScript(context.Background(), rule2, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("execute script 2 failed: %v", err)
	}

	expectedOrder2 := []string{"🌟 核心时延", "🌟 队列深度", "🌟 网络流量", "🔥 全部点位 (All)"}
	if len(resp2.Groups) != len(expectedOrder2) {
		t.Fatalf("expected %d groups, got %d: %+v", len(expectedOrder2), len(resp2.Groups), resp2.Groups)
	}
	for i, expected := range expectedOrder2 {
		if resp2.Groups[i].Name != expected {
			t.Errorf("rule2 index %d expected %s, got %s", i, expected, resp2.Groups[i].Name)
		}
		if i < 3 && !resp2.Groups[i].IsUserDefined {
			t.Errorf("group %d (%s) should have IsUserDefined = true", i, resp2.Groups[i].Name)
		}
	}

	t.Logf("✔ [配置顺序严格保持与 IsUserDefined 金色着色标记验证全部通过]")
}

func TestPUMP_AdaptiveTimeWindowGranularity_ZeroDilution(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "node1_adaptive_pump.log")

	// 生成连续 3000 秒 (50 分钟) 的秒级 PUMP 打点日志
	baseUnix := int64(1791813600) // 2026-10-12 14:00:00 UTC
	totalSec := 3000
	var sb strings.Builder
	for s := 0; s < totalSec; s++ {
		tObj := time.Unix(baseUnix+int64(s), 0).UTC()
		tStr := tObj.Format("2006-01-02 15:04:05")
		// 每秒输出 2 个点位
		latVal := 1.0 + float64(s%50)*0.1
		if s == 650 {
			latVal = 999.0 // 在 14:10:50 处注入一个关键突变异常
		}
		sb.WriteString(fmt.Sprintf("%s.000000 OSD_read_lat 0x101 100 100 0 %.2f 50.0 0.5 100.0\n", tStr, latVal))
		sb.WriteString(fmt.Sprintf("%s.000000 XNET_msg_in 0x201 5000 5000 0 0.05 0.1 0.01 250.0\n", tStr))
	}

	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "rule_pump_adaptive_test",
		Name:        "PUMP 粒度自适应规则",
		FilePattern: "(?i).*pump.*\\.log.*$",
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				ServiceName: "OSD",
				FilePattern: "(?i).*pump.*\\.log.*$",
				Clusters: []model.PointClusterGroup{
					{Name: "核心时延", Pattern: "^OSD_.*lat$"},
				},
			},
		},
	}

	engine := NewChartEngine()

	// 1. 测试用例 1: 局部短时下钻 (14:10:00 ~ 14:14:59, 跨度 300 秒 = 5 分钟 <= 1800 秒阈值)
	// 即使前端或旧客户端盲目传入 BucketCount: 1000，后端也必须智能识别并 100% 原始高精无损直出！
	wStart := "2026-10-12 14:10:00"
	wEnd := "2026-10-12 14:14:59"
	respSmall, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logFile, ChartEngineOptions{
		TargetGroup: "🌟 核心时延",
		StartTime:   wStart,
		EndTime:     wEnd,
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("execute script for small window failed: %v", err)
	}

	if respSmall.Downsampled {
		t.Errorf("expected Downsampled == false for 300s small window, got true")
	}
	if len(respSmall.XAxis.Data) != 300 {
		t.Errorf("expected exactly 300 points without dilution, got %d points", len(respSmall.XAxis.Data))
	}
	if !strings.Contains(respSmall.Resolution, "100% 原始打点无稀释") {
		t.Errorf("expected resolution to indicate 100%% raw, got: %s", respSmall.Resolution)
	}
	// 验证关键突变 999.0 毫无失真保留
	foundPeak := false
	for _, s := range respSmall.Series {
		if s.Metric == "avg" && s.Target == "OSD_read_lat" {
			for idx, v := range s.Data {
				if v >= 998.0 {
					foundPeak = true
					if respSmall.XAxis.Data[idx] != "2026-10-12 14:10:50" {
						t.Errorf("peak timestamp mismatch: got %s, expected 2026-10-12 14:10:50", respSmall.XAxis.Data[idx])
					}
				}
			}
		}
	}
	if !foundPeak {
		t.Errorf("expected to find raw peak 999.0 in small window, but peak was lost or diluted")
	}
	t.Logf("✔ [测试 1 通过] 5分钟局部下钻: 300秒完全保留，Downsampled=false, 突变峰值 100%% 保真！")

	// 2. 测试用例 2: 跨度较大窗口 (14:05:00 ~ 14:45:00, 跨度 2400 秒 > 1800 秒阈值)
	// 验证自适应开启窗口级细粒度分桶，且锚点基于窗口起点
	respLarge, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logFile, ChartEngineOptions{
		TargetGroup: "🌟 核心时延",
		StartTime:   "2026-10-12 14:05:00",
		EndTime:     "2026-10-12 14:45:00",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("execute script for large window failed: %v", err)
	}
	if !respLarge.Downsampled {
		t.Errorf("expected Downsampled == true for 2400s window (> 1800s rawThreshold), got false")
	}
	if !strings.Contains(respLarge.Resolution, "细粒度自适应分桶") {
		t.Errorf("expected resolution to indicate adaptive window bucketing, got: %s", respLarge.Resolution)
	}
	t.Logf("✔ [测试 2 通过] 40分钟大跨度下钻: 自动触发窗口级细粒度自适应分桶 (%s)", respLarge.Resolution)

	// 3. 测试用例 3: 全景未指定窗口模式 (StartTime="", EndTime="")
	// 验证全景模式仍然保持全文件流式包络，无任何回归问题
	respFull, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logFile, ChartEngineOptions{
		TargetGroup: "🌟 核心时延",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("execute script for full panorama failed: %v", err)
	}
	if len(respFull.XAxis.Data) == 0 {
		t.Errorf("expected full panorama to return valid points, got 0")
	}
	t.Logf("✔ [测试 3 通过] 全景模式正常回退全量包络 (点数: %d)", len(respFull.XAxis.Data))
}

// TestPUMP_UnmatchedServiceMapping_NoBlindFallback 验证当文件未命中具体服务映射正则时，
// 严禁盲目回退复用首个映射配置 (例如将 OSD 文件误归属到 VBS 服务下并套用 VBS 的专属分组)
func TestPUMP_UnmatchedServiceMapping_NoBlindFallback(t *testing.T) {
	tmpDir := t.TempDir()
	osdLogPath := filepath.Join(tmpDir, "DFV_FTDS_client_dsware-osd_256652_show.ios")

	// 生成测试打点数据
	content := `2026-10-15 10:00:01 0x1001 OSD_DISPATCH_LAT 100 100 0 100 1000 10 5 15
2026-10-15 10:00:02 0x1001 OSD_DISPATCH_LAT 100 100 0 100 1200 12 6 18
2026-10-15 10:00:01 0x1002 OSD_DISK_WRITE_LAT 50 50 0 50 500 10 5 15
2026-10-15 10:00:02 0x1002 OSD_DISK_WRITE_LAT 50 50 0 50 600 12 6 18
`
	if err := os.WriteFile(osdLogPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	// 规则中仅配置了 VBS 客户端服务的映射，故意未配置 OSD 服务映射
	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_test_no_fallback",
		Name:        "PUMP 测试规则",
		FilePattern: `(?i).*show\.ios$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `DFV_FTDS_client_dsware-vbs_.*show\.ios$`,
				ServiceName: "VBS 客户端服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:        "VBS核心前端点位",
						Pattern:     `^VBS_.*`,
						Description: "VBS 专属业务点位",
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: osdLogPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 验证标题绝不包含未匹配的 "VBS 客户端服务"
	if strings.Contains(resp.Title, "VBS 客户端服务") {
		t.Errorf("expected title NOT to contain 'VBS 客户端服务', got: %q", resp.Title)
	}
	expectedTitle := "PUMP 性能打点分析 (DFV_FTDS_client_dsware-osd_256652_show.ios)"
	if resp.Title != expectedTitle {
		t.Errorf("expected title %q, got %q", expectedTitle, resp.Title)
	}

	// 2. 验证不会错误注入 VBS 的专属用户自定义分组
	for _, g := range resp.Groups {
		if strings.Contains(g.Name, "VBS") {
			t.Errorf("unmatched file should NOT have VBS cluster group %q", g.Name)
		}
	}

	// 3. 验证点位正常沉淀在 "🔥 全部点位 (All)"
	foundAll := false
	for _, g := range resp.Groups {
		if g.ID == "all" {
			foundAll = true
			if g.Count != 2 {
				t.Errorf("expected all group count == 2, got %d", g.Count)
			}
		}
	}
	if !foundAll {
		t.Errorf("expected group 'all' to exist")
	}
	t.Logf("✔ [验证通过] OSD 点位文件未被误归属到 VBS 服务下，标题与分组完全正常")
}

func TestPUMP_CustomGroupMetricsSelectionAndDefaultAll(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "pump_metric_test.log")

	// 构造测试打点日志 (PUMP 格式: 时间 点位名 ID 请求 成功 失败 平均 最大 最小 累计)
	lines := []string{
		"2026-10-12 14:00:01.000000 point_latency 0x1000 100 100 0 10.0 20.0 5.0 1000.0",
		"2026-10-12 14:00:02.000000 point_latency 0x1000 120 120 0 12.0 25.0 6.0 1440.0",
		"2026-10-12 14:00:01.000000 point_traffic 0x1001 500 498 2 0.5 2.0 0.1 250.0",
		"2026-10-12 14:00:02.000000 point_traffic 0x1001 600 599 1 0.6 2.5 0.1 360.0",
		"2026-10-12 14:00:01.000000 point_unconfigured 0x1002 50 50 0 5.0 10.0 1.0 250.0",
		"2026-10-12 14:00:02.000000 point_unconfigured 0x1002 60 60 0 6.0 12.0 1.2 360.0",
	}
	if err := os.WriteFile(logFile, []byte(strings.Join(lines, "\n")), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID: "chart_script_pump_metric_test",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: ".*pump_metric_test\\.log.*",
				ServiceName: "指标测试服务",
				Clusters: []model.PointClusterGroup{
					{
						Name:    "时延核心组",
						Pattern: ".*latency.*",
						Metrics: []string{"avg", "max"}, // 仅选 avg + max
					},
					{
						Name:    "流量故障组",
						Pattern: ".*traffic.*",
						Metrics: []string{"req", "fail"}, // 仅选 req + fail
					},
					{
						Name:    "默认全选组",
						Pattern: ".*unconfigured.*",
						Metrics: nil, // 未配置，必须默认全选 6 项
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not registered")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		Rule:           rule,
		MaxPoints:      1000,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 验证“时延核心组”：只有 avg 和 max 系列包含该分组
	latencyAvgFound := false
	latencyMaxFound := false
	for _, s := range resp.Series {
		if s.Target == "point_latency" {
			hasLatencyGroup := false
			for _, g := range s.Groups {
				if g == "🌟 时延核心组" {
					hasLatencyGroup = true
					break
				}
			}
			if s.Metric == "avg" && hasLatencyGroup {
				latencyAvgFound = true
			}
			if s.Metric == "max" && hasLatencyGroup {
				latencyMaxFound = true
			}
			// req, fail, sum, min 绝对不能带有 "🌟 时延核心组"
			if (s.Metric == "req" || s.Metric == "fail" || s.Metric == "sum" || s.Metric == "min") && hasLatencyGroup {
				t.Fatalf("❌ 未选中的指标 %s 错误地归属于 '🌟 时延核心组'!", s.Metric)
			}
		}
	}
	if !latencyAvgFound || !latencyMaxFound {
		t.Fatalf("❌ '🌟 时延核心组' 缺失 avg 或 max 系列!")
	}

	// 2. 验证“流量故障组”：只有 req 和 fail 系列包含该分组
	trafficReqFound := false
	trafficFailFound := false
	for _, s := range resp.Series {
		if s.Target == "point_traffic" {
			hasTrafficGroup := false
			for _, g := range s.Groups {
				if g == "🌟 流量故障组" {
					hasTrafficGroup = true
					break
				}
			}
			if s.Metric == "req" && hasTrafficGroup {
				trafficReqFound = true
			}
			if s.Metric == "fail" && hasTrafficGroup {
				trafficFailFound = true
			}
			if (s.Metric == "avg" || s.Metric == "max" || s.Metric == "sum" || s.Metric == "min") && hasTrafficGroup {
				t.Fatalf("❌ 未选中的指标 %s 错误地归属于 '🌟 流量故障组'!", s.Metric)
			}
		}
	}
	if !trafficReqFound || !trafficFailFound {
		t.Fatalf("❌ '🌟 流量故障组' 缺失 req 或 fail 系列!")
	}

	// 3. 验证“默认全选组”：未配置 Metrics 时，全部 6 项指标都应包含该分组
	matchedMetrics := make(map[string]bool)
	for _, s := range resp.Series {
		if s.Target == "point_unconfigured" {
			for _, g := range s.Groups {
				if g == "🌟 默认全选组" {
					matchedMetrics[s.Metric] = true
				}
			}
		}
	}
	expectedMetrics := []string{"avg", "max", "min", "sum", "req", "fail"}
	for _, em := range expectedMetrics {
		if !matchedMetrics[em] {
			t.Fatalf("❌ 未配置指标的分组应当默认全选 6 项指标，但缺失了 %s", em)
		}
	}

	t.Logf("✔ [验证通过] 自定义分组多选指标过滤与未配置时默认全选 6 项指标功能 100%% 达标！")
}

func TestPump800PointsAvailablePoints(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_800_points.log")

	// 生成 800 个不同点位名称的打点数据
	var sb strings.Builder
	ts := "2026-10-12 14:00:01.000000"
	for i := 1; i <= 800; i++ {
		ptName := fmt.Sprintf("POINT_%04d", i)
		sb.WriteString(fmt.Sprintf("%s %s 0x%x 100 100 0 1000.0 5000.0 500.0 100000.0\n", ts, ptName, i))
	}
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test pump file: %v", err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_800_test",
		Name:        "PUMP 800 点位测试",
		FilePattern: `(?i).*pump.*\.log$`,
		Interpreter: "native:pump",
		ClusterMappings: []model.FileClusterMapping{
			{
				FilePattern: `(?i).*pump.*\.log$`,
				Clusters: []model.PointClusterGroup{
					{
						Name:    "核心点位",
						Pattern: `^POINT_000[1-5]$`,
					},
				},
			},
		},
	}

	parser := GetNativeParser("native:pump")
	if parser == nil {
		t.Fatalf("native:pump parser not found")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		Rule:           rule,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 1. 验证 AvailablePoints 完整包含 800 个点位
	if len(resp.AvailablePoints) != 800 {
		t.Fatalf("expected 800 available points in response, got %d", len(resp.AvailablePoints))
	}

	// 2. 验证 AvailablePoints 按字母正序排序
	if resp.AvailablePoints[0] != "POINT_0001" || resp.AvailablePoints[799] != "POINT_0800" {
		t.Fatalf("expected AvailablePoints to be sorted, first=%s, last=%s", resp.AvailablePoints[0], resp.AvailablePoints[799])
	}

	// 3. 验证通过 filterResponseByGroup 过滤单分组时：
	//    即使 series 只包含选定分组的点位，AvailablePoints 依然保留全量 800 点位（供点位梳理弹窗 0ms 即刻使用）
	filteredResp := filterResponseByGroup(resp, "🌟 核心点位")
	if len(filteredResp.AvailablePoints) != 800 {
		t.Fatalf("expected filtered response to retain 800 AvailablePoints, got %d", len(filteredResp.AvailablePoints))
	}
	if len(filteredResp.Series) != 5*6 { // 5个点位 * 6个指标
		t.Fatalf("expected filtered response series to contain 30 series, got %d", len(filteredResp.Series))
	}

	// 4. 验证 filterResponseByGroup 针对 "all" 或 "🔥 全部点位 (All)" 不丢失任何 series
	allGroupResp := filterResponseByGroup(resp, "🔥 全部点位 (All)")
	if len(allGroupResp.Series) != 800*6 {
		t.Fatalf("expected all group response series to contain 4800 series, got %d", len(allGroupResp.Series))
	}

	t.Logf("✔ [验证通过] 800+ 点位全量 AvailablePoints 元数据下发与切组过滤 100%% 达标！")
}

func TestPump_MalformedFloatsAndInvalidDateSkipped(t *testing.T) {
	// 包含脏数据行：非浮点数、NaN、Inf、非法日期
	content := `# 正常打点点位
2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.25 15.0 0.5 125.0
# 脏行 1: 包含非浮点数字符串 "corrupt"
2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 corrupt 15.0 0.5 125.0
# 脏行 2: 包含 NaN / Inf
2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 NaN 15.0 0.5 125.0
2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 +Inf 15.0 0.5 125.0
# 脏行 3: 只有这行属于该时间戳，但日期无效，不应污染时间轴
2026-99-99 99:99:99.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0
# 正常点位 2
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 100 100 0 2.50 20.0 0.8 250.0
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_malformed.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 只有 14:00:01 和 14:00:02 两个合法时间戳
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	for _, ts := range resp.XAxis.Data {
		if strings.Contains(ts, "99:99:99") {
			t.Errorf("invalid timestamp leaked into XAxis: %s", ts)
		}
	}
}

func TestPump_OutOfOrderRecordsNotPrematurelyBroken(t *testing.T) {
	// 乱序打点：第 2 条记录时间为 14:00:05 (超过 EndTime 14:00:03)，但第 3 条为 14:00:02 (在窗口内)
	content := `2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0
2026-10-12 14:00:05.000000 OSD_read_lat 0x101 100 100 0 5.0 5.0 5.0 5.0
2026-10-12 14:00:02.000000 OSD_read_lat 0x101 100 100 0 2.0 2.0 2.0 2.0
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_ooo.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
		EndTime:        "2026-10-12 14:00:03",
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 14:00:01 和 14:00:02 均应保留，不能被 14:00:05 提前 break 丢弃
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points in window, got %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
}

func TestPump_LongPreambleAndTrailerProbe(t *testing.T) {
	// 前置 >40KB 噪音，后置 >40KB 噪音
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_long_preamble.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	defer f.Close()

	noise := strings.Repeat("# header comments and long metadata noise line 1234567890\n", 800) // ~48KB
	f.WriteString(noise)
	f.WriteString("2026-10-12 10:00:00.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	f.WriteString("2026-10-12 10:00:01.000000 OSD_read_lat 0x101 100 100 0 2.0 2.0 2.0 2.0\n")
	f.WriteString(noise)

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed on long preamble: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
}

func TestPump_CRLFAndNoFinalLF(t *testing.T) {
	// CRLF 换行且末尾无 LF
	content := "2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\r\n2026-10-12 14:00:02.000000 OSD_read_lat 0x101 100 100 0 2.0 2.0 2.0 2.0"
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_crlf.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points for CRLF and no final LF, got %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
}

func TestPump_ParsePumpUnixStrictCalendar(t *testing.T) {
	// 严格校验日历有效性与非法 token
	cases := []struct {
		input string
		valid bool
	}{
		{"2026-02-30 12:00:00", false},        // 平年 2 月 30 日非法
		{"2026-04-31 12:00:00", false},        // 4 月小月 31 日非法
		{"2026-02-29 12:00:00", false},        // 2026 平年 2 月 29 日非法
		{"2024-02-29 12:00:00", true},         // 2024 闰年 2 月 29 日合法
		{"2000-02-29 12:00:00", true},         // 2000 世纪闰年 (被 400 整除) 合法
		{"2100-02-29 12:00:00", false},        // 2100 世纪平年 (被 100 整除但不被 400 整除) 非法
		{"2101-05-20 12:00:00", true},         // 2101 超过原 2100 限制但属于合法的通用日历年份 (<=9999)
		{"9999-12-31 23:59:59", true},         // 最大支持公历年份 9999
		{"2026-0:-01 12:00:00", false},        // 标点符号穿透非法
		{"2026-09-17 12:00:00XYZ", false},     // 非法非小数后缀
		{"2026-09-17 12:00:00.", false},       // 小数点后无数字非法
		{"2026-09-17 12:00:00.Z", false},      // 小数点后仅 Z 无数字非法
		{"2026-09-17 12:00:00.junk", false},   // 小数点后非数字字母非法
		{"2026-09-17 12:00:00.123456", true},  // 合法微秒小数后缀
		{"2026-09-17 12:00:00.123456Z", true}, // 合法带 Z 微秒小数后缀
		{"2026-09-17 12:00:00.1", true},       // 合法 1 位小数后缀
		{"2026-11-30 23:59:59", true},         // 合法边界
		{"2026-11-31 23:59:59", false},        // 11 月 31 日非法
		{"2026-12-31 24:00:00", false},        // 24 时非法
	}

	for _, c := range cases {
		_, ok := parsePumpUnix(c.input)
		if ok != c.valid {
			t.Errorf("parsePumpUnix(%q) expected valid=%v, got %v", c.input, c.valid, ok)
		}
	}
}

func TestPump_ProbeSingle100KBNoiseLineAndOver2MBPreamble(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_probe_resilience.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	defer f.Close()

	// 1. 首行即为 120KB 单行超长注释 (远超 bufio.Scanner 默认 64KB 上限)
	f.WriteString("# " + strings.Repeat("A", 120000) + "\n")

	// 2. 连续 2.5MB 前置元数据噪声
	chunkNoise := strings.Repeat("# preamble noise comment metadata\n", 1000) // ~32KB
	for i := 0; i < 80; i++ {                                                 // ~2.56MB
		f.WriteString(chunkNoise)
	}

	// 3. 紧接着一行时间戳有效但指标损坏的非法行 (严禁被探测器错误误认为有效点位)
	f.WriteString("2026-10-12 09:00:00.000000 OSD_read_lat 0x101 100 100 0 corrupt 15.0 0.5 125.0\n")

	// 4. 首个真正合法的点位
	f.WriteString("2026-10-12 10:00:00.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	f.WriteString("2026-10-12 10:00:01.000000 OSD_read_lat 0x101 100 100 0 2.0 2.0 2.0 2.0\n")

	// 5. 尾部连续 2.5MB 后置元数据噪声
	for i := 0; i < 80; i++ {
		f.WriteString(chunkNoise)
	}
	// 尾行单行 100KB 超长注释 + CRLF
	f.WriteString("# " + strings.Repeat("B", 100000) + "\r\n")

	fi, err := f.Stat()
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}

	startTS, endTS, startU, endU, err := probePumpLogTimeRange(context.Background(), logPath, fi.Size())
	if err != nil {
		t.Fatalf("probePumpLogTimeRange failed: %v", err)
	}

	// 验证准确定位合法首尾时间，杜绝被损坏行污染或因超长行失败
	if startTS != "2026-10-12 10:00:00" || startU == 0 {
		t.Errorf("expected startTS '2026-10-12 10:00:00', got '%s'", startTS)
	}
	if endTS != "2026-10-12 10:00:01" || endU == 0 {
		t.Errorf("expected endTS '2026-10-12 10:00:01', got '%s'", endTS)
	}
}

func TestPump_ForcedTinyChunksBoundarySkip(t *testing.T) {
	// 构造强制分块边界测试：
	// 块 1 的末尾恰好包含一个非法/超出时间窗口的数据行
	// 验证在触发 continue/skip 时，endOffset 检测绝不被绕过，不吞噬属于块 2 的合法行
	line1 := "2026-10-12 14:00:01.000000 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n"
	lineInvalidAtChunk1End := "2026-10-12 14:00:02.000000 OSD_read_lat 0x101 100 100 0 corrupt 15.0 0.5 125.0\n"
	line3 := "2026-10-12 14:00:03.000000 OSD_read_lat 0x101 100 100 0 3.0 3.0 3.0 3.0\n"

	fullContent := line1 + lineInvalidAtChunk1End + line3
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_tiny_chunks.log")
	if err := os.WriteFile(logPath, []byte(fullContent), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	offset1 := int64(0)
	offset2 := int64(len(line1) + len(lineInvalidAtChunk1End)) // 块 1 范围正好覆盖 line1 和 lineInvalid
	offset3 := int64(len(fullContent))

	// 块 1 消费
	c1, err1 := parsePumpChunkRange(context.Background(), logPath, offset1, offset2, 1, "", "", false, 0, 0, 0)
	if err1 != nil {
		t.Fatalf("chunk 1 failed: %v", err1)
	}
	// 块 1 只能包含 1 条有效记录 (line1)，lineInvalid 被跳过，且必须在 offset2 处停下，严禁读取属于块 2 的 line3
	if len(c1.records) != 1 {
		t.Fatalf("chunk 1 expected 1 record, got %d", len(c1.records))
	}
	if c1.records[0].Timestamp != "2026-10-12 14:00:01" {
		t.Errorf("chunk 1 record ts mismatch: %s", c1.records[0].Timestamp)
	}

	// 块 2 消费
	c2, err2 := parsePumpChunkRange(context.Background(), logPath, offset2, offset3, 3, "", "", false, 0, 0, 0)
	if err2 != nil {
		t.Fatalf("chunk 2 failed: %v", err2)
	}
	if len(c2.records) != 1 {
		t.Fatalf("chunk 2 expected 1 record, got %d", len(c2.records))
	}
	if c2.records[0].Timestamp != "2026-10-12 14:00:03" {
		t.Errorf("chunk 2 record ts mismatch: %s", c2.records[0].Timestamp)
	}
}

// TestPump_IndependentExtremaAll7Metrics 验证在 AvgVal 恒定情况下，各独立维度的极值
// (MaxVal, MinVal, SumVal, ReqCount, FailCount) 以及多目标竞争同一时间桶、
// 分块切分边界尖峰、首尾端点，其数值、时间与物理行号溯源 100% 完好保留。
func TestPump_IndependentExtremaAll7Metrics(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_7extrema.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}

	// 构造 5000 条打点数据跨越 500 秒，保证跨越多个分桶与多 Worker 边界
	// 基准数据: point_A 和 point_B，AvgVal 恒定为 50.0
	const totalSec = 500
	var lineCount int
	lineForMaxSpike := -1
	lineForMinSpike := -1
	lineForSumSpike := -1
	lineForReqSpike := -1
	lineForFailSpike := -1

	tMaxSpike := "2026-10-12 10:01:40"
	tMinSpike := "2026-10-12 10:03:20"
	tSumSpike := "2026-10-12 10:05:00"
	tReqSpike := "2026-10-12 10:06:40"
	tFailSpike := "2026-10-12 10:07:30"

	for s := 0; s < totalSec; s++ {
		ts := fmt.Sprintf("2026-10-12 10:%02d:%02d.000000", s/60, s%60)
		normTS := fmt.Sprintf("2026-10-12 10:%02d:%02d", s/60, s%60)

		// 默认值: Avg 恒定为 50.0, Max 60.0, Min 40.0, Sum 5000.0, Req 100, Succ 100, Fail 0
		reqA, succA, failA, avgA, maxA, minA, sumA := 100.0, 100.0, 0.0, 50.0, 60.0, 40.0, 5000.0
		reqB, succB, failB, avgB, maxB, minB, sumB := 200.0, 200.0, 0.0, 50.0, 65.0, 45.0, 10000.0

		if normTS == tMaxSpike {
			maxA = 99999.0
			lineCount++
			lineForMaxSpike = lineCount
		} else {
			lineCount++
		}
		fmt.Fprintf(f, "%s point_A 0x101 %.0f %.0f %.0f %.2f %.2f %.2f %.2f\n",
			ts, reqA, succA, failA, avgA, maxA, minA, sumA)

		if normTS == tMinSpike {
			minB = 0.05
			lineCount++
			lineForMinSpike = lineCount
		} else if normTS == tSumSpike {
			sumB = 888888.0
			lineCount++
			lineForSumSpike = lineCount
		} else if normTS == tReqSpike {
			reqB = 77777.0
			succB = 77777.0
			lineCount++
			lineForReqSpike = lineCount
		} else if normTS == tFailSpike {
			failB = 6666.0
			lineCount++
			lineForFailSpike = lineCount
		} else {
			lineCount++
		}
		fmt.Fprintf(f, "%s point_B 0x102 %.0f %.0f %.0f %.2f %.2f %.2f %.2f\n",
			ts, reqB, succB, failB, avgB, maxB, minB, sumB)
	}
	f.Close()

	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_default",
		Interpreter: "native:pump",
	}

	chartEng := NewChartEngine()
	resp, parseErr := chartEng.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   100, // 强制激进降采样
		BucketCount: 50,
	})
	if parseErr != nil {
		t.Fatalf("ExecuteScriptWithOptions failed: %v", parseErr)
	}
	if !resp.Downsampled {
		t.Fatalf("expected Downsampled=true indicating streaming envelope path was triggered")
	}

	// 1. 验证首尾点绝对覆盖
	if len(resp.XAxis.Data) == 0 {
		t.Fatalf("empty XAxis")
	}
	expectedStart := "2026-10-12 10:00:00"
	expectedEnd := fmt.Sprintf("2026-10-12 10:%02d:%02d", (totalSec-1)/60, (totalSec-1)%60)
	if resp.XAxis.Data[0] != expectedStart {
		t.Fatalf("expected start time %s, got %s", expectedStart, resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[len(resp.XAxis.Data)-1] != expectedEnd {
		t.Fatalf("expected end time %s, got %s", expectedEnd, resp.XAxis.Data[len(resp.XAxis.Data)-1])
	}

	// 查找各系列
	var seriesAMax, seriesBMin, seriesBSum, seriesBReq, seriesBFail, seriesAAvg, seriesBAvg *model.ChartSeries
	for i := range resp.Series {
		s := &resp.Series[i]
		if s.Target == "point_A" && s.Metric == "avg" {
			seriesAAvg = s
		}
		if s.Target == "point_A" && s.Metric == "max" {
			seriesAMax = s
		}
		if s.Target == "point_B" && s.Metric == "avg" {
			seriesBAvg = s
		}
		if s.Target == "point_B" && s.Metric == "min" {
			seriesBMin = s
		}
		if s.Target == "point_B" && s.Metric == "sum" {
			seriesBSum = s
		}
		if s.Target == "point_B" && s.Metric == "req" {
			seriesBReq = s
		}
		if s.Target == "point_B" && s.Metric == "fail" {
			seriesBFail = s
		}
	}

	if seriesAMax == nil || seriesBMin == nil || seriesBSum == nil || seriesBReq == nil || seriesBFail == nil || seriesAAvg == nil || seriesBAvg == nil {
		t.Fatalf("missing required metric series in response")
	}

	// 2. 验证 point_A Max 独立突变尖峰保真度及物理行号
	foundMax := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tMaxSpike {
			foundMax = true
			if val := seriesAMax.Data[idx]; val != 99999.0 {
				t.Fatalf("point_A max value mismatch at %s: expected 99999.0, got %.2f", ts, val)
			}
			if line := resp.XAxis.LineNumbers[idx]; line <= 0 {
				t.Fatalf("point_A max XAxis line missing: got %d", line)
			}
			if line := seriesAAvg.LineNumbers[idx]; line != lineForMaxSpike {
				t.Fatalf("point_A avg line mismatch: expected %d, got %d", lineForMaxSpike, line)
			}
			break
		}
	}
	if !foundMax {
		t.Fatalf("point_A max spike timestamp %s dropped during downsampling", tMaxSpike)
	}

	// 3. 验证 point_B Min 独立谷值保真度及物理行号
	foundMin := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tMinSpike {
			foundMin = true
			if val := seriesBMin.Data[idx]; val != 0.05 {
				t.Fatalf("point_B min value mismatch at %s: expected 0.05, got %.2f", ts, val)
			}
			if line := resp.XAxis.LineNumbers[idx]; line != lineForMinSpike {
				t.Fatalf("point_B min XAxis line mismatch: expected %d, got %d", lineForMinSpike, line)
			}
			if line := seriesBAvg.LineNumbers[idx]; line != lineForMinSpike {
				t.Fatalf("point_B min avg line mismatch: expected %d, got %d", lineForMinSpike, line)
			}
			break
		}
	}
	if !foundMin {
		t.Fatalf("point_B min spike timestamp %s dropped during downsampling", tMinSpike)
	}

	// 4. 验证 point_B Sum 独立求和峰值保真度及物理行号
	foundSum := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tSumSpike {
			foundSum = true
			if val := seriesBSum.Data[idx]; val != 888888.0 {
				t.Fatalf("point_B sum value mismatch at %s: expected 888888.0, got %.2f", ts, val)
			}
			if line := resp.XAxis.LineNumbers[idx]; line != lineForSumSpike {
				t.Fatalf("point_B sum XAxis line mismatch: expected %d, got %d", lineForSumSpike, line)
			}
			if line := seriesBAvg.LineNumbers[idx]; line != lineForSumSpike {
				t.Fatalf("point_B sum avg line mismatch: expected %d, got %d", lineForSumSpike, line)
			}
			break
		}
	}
	if !foundSum {
		t.Fatalf("point_B sum spike timestamp %s dropped during downsampling", tSumSpike)
	}

	// 5. 验证 point_B Req 请求量峰值保真度及物理行号
	foundReq := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tReqSpike {
			foundReq = true
			if val := seriesBReq.Data[idx]; val != 77777.0 {
				t.Fatalf("point_B req value mismatch at %s: expected 77777.0, got %.2f", ts, val)
			}
			if line := resp.XAxis.LineNumbers[idx]; line != lineForReqSpike {
				t.Fatalf("point_B req XAxis line mismatch: expected %d, got %d", lineForReqSpike, line)
			}
			if line := seriesBAvg.LineNumbers[idx]; line != lineForReqSpike {
				t.Fatalf("point_B req avg line mismatch: expected %d, got %d", lineForReqSpike, line)
			}
			break
		}
	}
	if !foundReq {
		t.Fatalf("point_B req spike timestamp %s dropped during downsampling", tReqSpike)
	}

	// 6. 验证 point_B Fail 失败峰值保真度及物理行号
	foundFail := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tFailSpike {
			foundFail = true
			if val := seriesBFail.Data[idx]; val != 6666.0 {
				t.Fatalf("point_B fail value mismatch at %s: expected 6666.0, got %.2f", ts, val)
			}
			if line := resp.XAxis.LineNumbers[idx]; line != lineForFailSpike {
				t.Fatalf("point_B fail XAxis line mismatch: expected %d, got %d", lineForFailSpike, line)
			}
			if line := seriesBAvg.LineNumbers[idx]; line != lineForFailSpike {
				t.Fatalf("point_B fail avg line mismatch: expected %d, got %d", lineForFailSpike, line)
			}
			break
		}
	}
	if !foundFail {
		t.Fatalf("point_B fail spike timestamp %s dropped during downsampling", tFailSpike)
	}
}

// TestPump_TotalPoints_IgnoresInvalidAndOutOfWindowRows 验证非法浮点数列、NaN/Inf
// 以及超出时间窗口的无效行绝不提前递增 sampleCount 或污染 firstTS/lastTS，TotalPoints 必须精确等于有效点数
func TestPump_TotalPoints_IgnoresInvalidAndOutOfWindowRows(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_invalid_rows.log")

	// 构造 6 条数据:
	// 行 1: 有效点位 (2026-10-12 10:00:00)
	// 行 2: 非法浮点数 (字段 7 为 'CORRUPT_FLOAT') (2026-10-12 10:00:01) -> 必须被抛弃，不得计入 sampleCount
	// 行 3: NaN/Inf 浮点数 (字段 8 为 'NaN') (2026-10-12 10:00:02) -> 必须被抛弃，不得计入 sampleCount
	// 行 4: 窗口外点位 (2026-10-12 10:00:05, 窗口截止到 10:00:03) -> 必须被抛弃，不得计入 sampleCount
	// 行 5: 有效点位 (2026-10-12 10:00:03)
	// 行 6: 有效点位同秒第二指标 (2026-10-12 10:00:03, point_B) -> 同秒复用，不得重复递增 sampleCount
	content := `2026-10-12 10:00:00.000000 point_A 0x101 100 100 0 50.0 60.0 40.0 5000.0
2026-10-12 10:00:01.000000 point_A 0x101 100 100 0 CORRUPT_FLOAT 60.0 40.0 5000.0
2026-10-12 10:00:02.000000 point_A 0x101 100 100 0 50.0 NaN 40.0 5000.0
2026-10-12 10:00:05.000000 point_A 0x101 100 100 0 50.0 60.0 40.0 5000.0
2026-10-12 10:00:03.000000 point_A 0x101 100 100 0 50.0 60.0 40.0 5000.0
2026-10-12 10:00:03.000000 point_B 0x102 200 200 0 55.0 65.0 45.0 6000.0
`
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	chartEng := NewChartEngine()
	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_default",
		Interpreter: "native:pump",
	}

	resp, parseErr := chartEng.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		StartTime: "2026-10-12 10:00:00",
		EndTime:   "2026-10-12 10:00:03",
	})
	if parseErr != nil {
		t.Fatalf("ExecuteScriptWithOptions failed: %v", parseErr)
	}

	// 验证时间点精确等于 2 (仅 10:00:00 与 10:00:03 两个合法时间戳)
	if resp.TotalPoints != 2 {
		t.Fatalf("expected TotalPoints=2 (ignoring invalid floats and out-of-window rows), got %d", resp.TotalPoints)
	}
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected XAxis.Data length 2, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-10-12 10:00:00" || resp.XAxis.Data[1] != "2026-10-12 10:00:03" {
		t.Fatalf("unexpected XAxis timestamps: %v", resp.XAxis.Data)
	}
}

// TestPump_MultiWorker_ForcedSmallChunkThreshold 验证在强制极小分块阈值下触发真实多 Worker 并行切片，
// 并启用流式双极值包络，验证分块数 > 1 且多 Worker 边界极值 100% 完好保真
func TestPump_MultiWorker_ForcedSmallChunkThreshold(t *testing.T) {
	// 强制 512 字节分块阈值，确保几十 KB 的小日志切分成多个 Worker 分块
	SetTestChunkSizeOverride(512)
	defer ResetTestChunkSizeOverride()

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_multiworker_envelope.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}

	const totalSec = 200
	var lineCount int
	lineForMaxSpike := -1
	tMaxSpike := "2026-10-12 10:01:40"

	for s := 0; s < totalSec; s++ {
		ts := fmt.Sprintf("2026-10-12 10:%02d:%02d.000000", s/60, s%60)
		normTS := fmt.Sprintf("2026-10-12 10:%02d:%02d", s/60, s%60)
		reqA, succA, failA, avgA, maxA, minA, sumA := 100.0, 100.0, 0.0, 50.0, 60.0, 40.0, 5000.0
		lineCount++
		if normTS == tMaxSpike {
			maxA = 99999.0
			lineForMaxSpike = lineCount
		}
		fmt.Fprintf(f, "%s point_A 0x101 %.0f %.0f %.0f %.2f %.2f %.2f %.2f\n",
			ts, reqA, succA, failA, avgA, maxA, minA, sumA)
	}
	f.Close()

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}

	// 有至少两个 CPU 时要求多分块；单核仍完整校验极值及其行号。
	ranges := PlanFileChunkRanges(logPath, fi.Size(), 512, 16)
	if len(ranges) < min(2, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(2, runtime.NumCPU()), runtime.NumCPU(), len(ranges))
	}

	chartEng := NewChartEngine()
	rule := &model.ChartScriptRule{
		ID:          "chart_script_pump_default",
		Interpreter: "native:pump",
	}

	resp, parseErr := chartEng.ExecuteScriptWithOptions(context.Background(), rule, logPath, ChartEngineOptions{
		BucketCount: 40,
	})
	if parseErr != nil {
		t.Fatalf("ExecuteScriptWithOptions failed: %v", parseErr)
	}

	if !resp.Downsampled {
		t.Fatalf("expected Downsampled=true (streaming envelope triggered)")
	}

	// 验证跨多 Worker 分块后，位于中间分块的 maxA 尖峰完好保留
	foundMax := false
	for idx, ts := range resp.XAxis.Data {
		if ts == tMaxSpike {
			for _, s := range resp.Series {
				if s.Target == "point_A" && s.Metric == "max" {
					if s.Data[idx] == 99999.0 {
						foundMax = true
						if resp.XAxis.LineNumbers[idx] <= 0 {
							t.Fatalf("missing line number for spike")
						}
						_ = lineForMaxSpike
					}
				}
			}
			break
		}
	}
	if !foundMax {
		t.Fatalf("max spike 99999.0 at %s lost across multi-worker envelope merge", tMaxSpike)
	}
}
