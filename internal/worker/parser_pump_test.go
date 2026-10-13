package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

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

	if len(resp.Series) != 20 {
		t.Errorf("expected 20 series, got %d", len(resp.Series))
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
	if len(respDrill.Series) != 3 {
		t.Errorf("expected drilldown series count 3, got %d", len(respDrill.Series))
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

