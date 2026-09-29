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

// TestSingleFileAnalyzer_ThreeStagePipeline 深度验证三阶段流水线:
// 阶段 1: "误报与假告警过滤日志"规则全面过滤 (包含 Glob 文件通配与剥离时间戳后的正文匹配)
// 阶段 2: 剩余真实异常送入 Drain 聚类分析 (动态泛化 <*> 参数、首末行号聚合、时序保全)
// 阶段 3: 聚类结果装配入 Prompt 送入大模型
func TestSingleFileAnalyzer_ThreeStagePipeline(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "ceph-worker-01.log")

	logLines := []string{
		"[2026-09-28 10:00:01] INFO: worker bootstrap starting",
		"[2026-09-28 10:00:02] WARN: [BENIGN] connection to peer dropped during restart",
		"[2026-09-28 10:00:03] WARN: [BENIGN] connection to peer dropped during restart",
		"[2026-09-28 10:00:04] ERROR: disk /dev/sda1 read timeout after 30s",
		"[2026-09-28 10:00:05] ERROR: disk /dev/sdb1 read timeout after 30s",
		"[2026-09-28 10:00:06] ERROR: disk /dev/sdc1 read timeout after 30s",
		"[2026-09-28 10:00:07] CRITICAL: corrupted segment header at offset 1024",
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	// 规则 1: 使用 glob 文件作用域 "*worker*.log"，使用 contains 匹配
	// 规则 2: 使用纯正文 (剥离时间戳与 WARN 标签后的正文) 精确匹配
	noiseRules := []model.AINoiseRule{
		{
			ID:              "noise-glob-restart",
			Pattern:         "connection to peer dropped during restart",
			MatchType:       "contains",
			FilePathPattern: "*worker*.log",
			Reason:          "节点重启时正常断连",
			Enabled:         true,
		},
	}
	noiseIndex := NewNoiseIndex(noiseRules)

	ctx := context.Background()
	stats, events, err := ScanAndFilterSingleFile(ctx, logPath, "ceph-worker-01.log", []string{"WARN", "ERROR", "CRITICAL"}, noiseIndex, 50)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFile 执行失败: %v", err)
	}

	// 阶段 1 验证:
	// 总扫描 7 行，告警行 6 行 (2 条断连 WARN + 3 条磁盘 ERROR + 1 条段头 CRITICAL)
	if stats.MatchedLevelLines != 6 {
		t.Errorf("MatchedLevelLines = %d, expected 6", stats.MatchedLevelLines)
	}
	// 2 条断连 WARN 应全部被 Glob 误报规则过滤
	if stats.SuppressedNoises != 2 {
		t.Errorf("SuppressedNoises = %d, expected 2", stats.SuppressedNoises)
	}
	// 验证驼峰命名兼容性
	if stats.SuppressedNoise != 2 || stats.MatchedWarnError != 6 {
		t.Errorf("驼峰兼容字段未正确同步: SuppressedNoise=%d, MatchedWarnError=%d", stats.SuppressedNoise, stats.MatchedWarnError)
	}

	// 阶段 2 验证 (Drain 聚类分析):
	// 3 条磁盘读超时异常 (分别位于 sda1, sdb1, sdc1) 应该被 Drain 自动聚类为 1 个带有 <*> 的模式
	// 1 条段头破坏 CRITICAL 异常为第 2 个模式
	// 总聚类数应为 2
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, expected 2", len(events))
	}
	if stats.FilteredCoreLines != 2 || stats.ClusterCount != 2 {
		t.Errorf("FilteredCoreLines / ClusterCount = %d / %d, expected 2", stats.FilteredCoreLines, stats.ClusterCount)
	}

	// 验证磁盘超时聚类簇
	diskEvent := events[0]
	if diskEvent.Count != 3 {
		t.Errorf("磁盘超时聚类次数 Count = %d, expected 3", diskEvent.Count)
	}
	if diskEvent.LineNumber != 4 {
		t.Errorf("磁盘超时首行 LineNumber = %d, expected 4", diskEvent.LineNumber)
	}
	if diskEvent.LastLine != 6 {
		t.Errorf("磁盘超时末行 LastLine = %d, expected 6", diskEvent.LastLine)
	}
	if !strings.Contains(diskEvent.Template, "<*>") {
		t.Errorf("预期 Drain 聚类模式包含 <*> 通配泛化，实际模式: %s", diskEvent.Template)
	}

	// 验证时序严格递增
	if events[0].LineNumber >= events[1].LineNumber {
		t.Errorf("聚类事件时序未保持先后递增: ev[0]=%d, ev[1]=%d", events[0].LineNumber, events[1].LineNumber)
	}

	// 阶段 3 验证:
	prompt := RenderSingleFilePrompt("ceph-worker-01.log", stats, events, nil, nil)
	// 确保误报日志不会进入 Prompt
	if strings.Contains(prompt, "connection to peer dropped during restart") {
		t.Errorf("Prompt 中泄漏了已被白名单过滤的误报日志")
	}
	// 确保包含聚类模式模板与样本
	if !strings.Contains(prompt, "聚类模式模板") || !strings.Contains(prompt, "corrupted segment header") {
		t.Errorf("Prompt 未包含聚类模式模板或核心异常样本: %s", prompt)
	}
}

// TestSingleFileAnalyzer_MultilineFolding 验证多行异常堆栈智能折叠
func TestSingleFileAnalyzer_MultilineFolding(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "java-service.log")

	logContent := `2026-09-28 12:00:00.100 [main] INFO  c.e.s.Bootstrap - Application starting
2026-09-28 12:00:01.200 [http-nio-8080-exec-1] ERROR c.e.s.OrderController - Failed to process order 1001
java.lang.NullPointerException: user profile is null
	at com.example.service.UserService.getUser(UserService.java:42)
	at com.example.controller.OrderController.process(OrderController.java:88)
Caused by: java.lang.IllegalStateException: cache connection lost
	at com.example.cache.RedisClient.get(RedisClient.java:15)
2026-09-28 12:00:02.300 [http-nio-8080-exec-2] INFO  c.e.s.OrderController - Health check OK
`
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("write log failed: %v", err)
	}

	stats, events, err := ScanAndFilterSingleFileWithOptions(
		context.Background(),
		logPath,
		"java-service.log",
		[]string{"ERROR"},
		nil,
		50,
		model.SingleFileAIScanOptions{},
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	if stats.MatchedLevelLines != 1 {
		t.Errorf("MatchedLevelLines = %d, expected 1 (multiline collapsed)", stats.MatchedLevelLines)
	}
	if len(events) != 1 {
		t.Fatalf("len(events) = %d, expected 1 collapsed stacktrace event", len(events))
	}

	ev := events[0]
	if ev.LineNumber != 2 {
		t.Errorf("ev.LineNumber = %d, expected 2", ev.LineNumber)
	}
	if ev.LastLine < 7 {
		t.Errorf("ev.LastLine = %d, expected >= 7 (folded lines)", ev.LastLine)
	}
	if !strings.Contains(ev.Content, "java.lang.NullPointerException") || !strings.Contains(ev.Content, "Caused by") {
		t.Errorf("ev.Content did not retain multiline stacktrace: %s", ev.Content)
	}
}

// TestSingleFileAnalyzer_VelocityAndAnomalyTagging 验证突发速率度量与突变标签分类
func TestSingleFileAnalyzer_VelocityAndAnomalyTagging(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "storage-surge.log")

	// 构造在短时间窗口内密集爆发的错误日志
	var sb strings.Builder
	// 50 条在 2026-09-28 15:00:00 到 15:00:10 之间爆发的突发错误
	for i := 0; i < 50; i++ {
		sec := i / 5
		sb.WriteString("2026-09-28 15:00:")
		if sec < 10 {
			sb.WriteString("0")
		}
		sb.WriteString(strings.TrimSpace(string(rune('0'+sec))) + " ERROR: write journal failed to commit I/O error\n")
	}
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write log failed: %v", err)
	}

	stats, events, err := ScanAndFilterSingleFileWithOptions(
		context.Background(),
		logPath,
		"storage-surge.log",
		[]string{"ERROR"},
		nil,
		50,
		model.SingleFileAIScanOptions{},
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	if len(events) != 1 {
		t.Fatalf("len(events) = %d, expected 1 clustered event", len(events))
	}

	ev := events[0]
	if ev.Count != 50 {
		t.Errorf("ev.Count = %d, expected 50", ev.Count)
	}
	if ev.BurstVelocity <= 0 {
		t.Errorf("ev.BurstVelocity = %.2f, expected > 0", ev.BurstVelocity)
	}
	if ev.AnomalyType != "SURGE" {
		t.Errorf("ev.AnomalyType = %s, expected SURGE", ev.AnomalyType)
	}

	prompt := RenderSingleFilePrompt("storage-surge.log", stats, events, nil, nil)
	if !strings.Contains(prompt, "突发雪崩") {
		t.Errorf("Prompt did not contain 突发雪崩 badge: %s", prompt)
	}
}

// TestSingleFileAnalyzer_TimeWindowAndTailSampling 验证时间窗口过滤与尾部采样
func TestSingleFileAnalyzer_TimeWindowAndTailSampling(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "window-tail.log")

	lines := []string{
		"2026-09-28 08:00:01 ERROR: old morning error",
		"2026-09-28 09:00:01 ERROR: target error 1 in window",
		"2026-09-28 09:30:00 ERROR: target error 2 in window",
		"2026-09-28 10:00:00 ERROR: target error 3 in window",
		"2026-09-28 11:00:00 ERROR: late afternoon error",
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatalf("write log failed: %v", err)
	}

	// 1. 测试时间窗口: 09:00:00 至 10:30:00
	stats, events, err := ScanAndFilterSingleFileWithOptions(
		context.Background(),
		logPath,
		"window-tail.log",
		[]string{"ERROR"},
		nil,
		50,
		model.SingleFileAIScanOptions{
			StartTime: "2026-09-28 09:00:00",
			EndTime:   "2026-09-28 10:30:00",
		},
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	if stats.MatchedLevelLines != 3 {
		t.Errorf("MatchedLevelLines in time window = %d, expected 3", stats.MatchedLevelLines)
	}
	// 3条 target error 会被 Drain 聚类为 1 个 cluster，count=3
	if len(events) != 1 || events[0].Count != 3 {
		t.Errorf("events in time window: expected 1 cluster with count=3, got len=%d", len(events))
	}

	// 2. 测试尾部采样: 仅采最后 2 行
	statsTail, eventsTail, err := ScanAndFilterSingleFileWithOptions(
		context.Background(),
		logPath,
		"window-tail.log",
		[]string{"ERROR"},
		nil,
		50,
		model.SingleFileAIScanOptions{
			TailLines: 2,
		},
	)
	if err != nil {
		t.Fatalf("TailLines Scan failed: %v", err)
	}
	if statsTail.TotalLinesScanned != 2 {
		t.Errorf("TotalLinesScanned for tail = %d, expected 2", statsTail.TotalLinesScanned)
	}
	if len(eventsTail) != 2 {
		t.Errorf("eventsTail = %d, expected 2", len(eventsTail))
	}
}


