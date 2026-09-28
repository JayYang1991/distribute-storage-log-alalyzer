package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSingleFileAnalyzer_ScanAndFilter(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "osd.0.log")

	// 构造测试日志内容：包含 INFO、白名单噪声 WARN、真实高危 ERROR、重复报错
	logLines := []string{
		"[2026-09-27 01:00:00] INFO: normal cluster heartbeat ok",
		"[2026-09-27 01:00:01] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.5 after 3s",
		"[2026-09-27 01:00:02] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.6 after 3s",
		"[2026-09-27 01:00:03] INFO: re-established connection",
		"[2026-09-27 01:00:10] WARN: slow IO detected on disk /dev/sdb1: latency 1250ms exceeds threshold",
		"[2026-09-27 01:00:11] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:12] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:13] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:14] CRITICAL: quorum replica lost on peer osd.0",
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	// 配置针对 osd.0.log 的白名单规则
	noiseRules := []model.AINoiseRule{
		{
			ID:              "noise-probe",
			Pattern:         "benign heartbeat ping timeout",
			MatchType:       "contains",
			FilePathPattern: "osd.0.log",
			Reason:          "探针常规微抖动，已知无害",
			Enabled:         true,
		},
	}
	noiseIndex := NewNoiseIndex(noiseRules)

	ctx := context.Background()
	stats, events, err := ScanAndFilterSingleFile(ctx, logPath, "osd.0.log", []string{"WARN", "ERROR", "CRITICAL"}, noiseIndex, 50)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFile failed: %v", err)
	}

	// 1. 验证总扫描行数
	if stats.TotalLinesScanned != int64(len(logLines)) {
		t.Errorf("TotalLinesScanned = %d, expected %d", stats.TotalLinesScanned, len(logLines))
	}

	// 2. 验证检出告警行数 (2 条探针WARN + 1 条slow IO + 3 条ERROR + 1 条CRITICAL = 7)
	if stats.MatchedLevelLines != 7 {
		t.Errorf("MatchedLevelLines = %d, expected 7", stats.MatchedLevelLines)
	}

	// 3. 验证白名单过滤行数 (2 条探针WARN 应被精准过滤)
	if stats.SuppressedNoises != 2 {
		t.Errorf("SuppressedNoises = %d, expected 2", stats.SuppressedNoises)
	}

	// 4. 验证消噪率计算 (2 / 7 ≈ 28.6%)
	if stats.NoiseSuppressionRate < 28.0 || stats.NoiseSuppressionRate > 29.0 {
		t.Errorf("NoiseSuppressionRate = %.1f, expected ~28.6%%", stats.NoiseSuppressionRate)
	}

	// 5. 验证聚类后真实异常数：
	// - slow IO (1条)
	// - PEER_WAL_COMMIT (3条重复聚类为1条，Count=3)
	// - quorum replica lost (1条)
	// 总聚类数应为 3
	if len(events) != 3 {
		t.Fatalf("len(events) = %d, expected 3", len(events))
	}

	var walEvent *SingleFileEvent
	for i := range events {
		if strings.Contains(events[i].Content, "PEER_WAL_COMMIT") {
			walEvent = &events[i]
			break
		}
	}
	if walEvent == nil {
		t.Fatalf("未能找到 PEER_WAL_COMMIT 聚类事件")
	}
	if walEvent.Count != 3 {
		t.Errorf("PEER_WAL_COMMIT 聚类次数 = %d, expected 3", walEvent.Count)
	}

	// 6. 验证 Prompt 渲染
	prompt := RenderSingleFilePrompt("osd.0.log", stats, events, nil, nil)
	if !strings.Contains(prompt, "osd.0.log") || !strings.Contains(prompt, "消噪率") || !strings.Contains(prompt, "PEER_WAL_COMMIT") {
		t.Errorf("Prompt 未包含关键战报或日志内容: %s", prompt)
	}

	// 7. 验证 Prompt 包含建议指令与行动方案格式指引
	if !strings.Contains(prompt, "suggested_actions") || !strings.Contains(prompt, "RCA") {
		t.Errorf("Prompt 缺少必要的推演指令或结构提示: %s", prompt)
	}
}

func TestSingleFileAnalyzer_EmptyAfterNoiseFilter(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "clean.log")

	// 只有白名单误报
	logLines := []string{
		"[2026-09-27 01:00:01] WARN: [PROBE] benign heartbeat ping timeout",
	}
	_ = os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")), 0644)

	noiseRules := []model.AINoiseRule{
		{
			ID:              "noise-probe",
			Pattern:         "benign heartbeat ping timeout",
			MatchType:       "contains",
			FilePathPattern: "clean.log",
			Enabled:         true,
		},
	}
	noiseIndex := NewNoiseIndex(noiseRules)

	stats, events, err := ScanAndFilterSingleFile(context.Background(), logPath, "clean.log", nil, noiseIndex, 50)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFile failed: %v", err)
	}
	if stats.SuppressedNoises != 1 || len(events) != 0 {
		t.Errorf("预期消噪全部告警，实际 suppressed=%d, events=%d", stats.SuppressedNoises, len(events))
	}
	if stats.NoiseSuppressionRate != 100.0 {
		t.Errorf("预期消噪率 100%%, 实际: %.1f", stats.NoiseSuppressionRate)
	}

	// 验证健康组件 Prompt 包含健康/无异常提示
	prompt := RenderSingleFilePrompt("clean.log", stats, events, nil, nil)
	if !strings.Contains(prompt, "消噪率: 100.0%") {
		t.Errorf("预期 Prompt 展现 100%% 消噪率，实际: %s", prompt)
	}
}
