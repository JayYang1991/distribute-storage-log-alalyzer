package ai

import (
	"bufio"
	"context"
	"fmt"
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

	// 7. 验证 Prompt 包含核心三章节推演指令，且彻底去除了现场排查与结构化行动清单 JSON
	if !strings.Contains(prompt, "RCA") || !strings.Contains(prompt, "单组件时序状态演进与转折点") || !strings.Contains(prompt, "波及风险") {
		t.Errorf("Prompt 缺少核心微观推演指令或结构提示: %s", prompt)
	}
	if strings.Contains(prompt, "suggested_actions") || strings.Contains(prompt, "可执行的现场排查与修复指令") || strings.Contains(prompt, "结构化行动清单 JSON") {
		t.Errorf("Prompt 违规包含了已废弃的排查指令或结构化 JSON 清单: %s", prompt)
	}

	// 8. 验证 RenderSingleFileSystemPrompt 包含角色、事实锚定与三章节规范，且无 CLI/JSON 冗余要求
	sysPrompt := RenderSingleFileSystemPrompt()
	if !strings.Contains(sysPrompt, "【核心准则与诊断信任原则】") || !strings.Contains(sysPrompt, "【输出规范与结构约束】") {
		t.Errorf("RenderSingleFileSystemPrompt 缺少诊断信任原则或输出规范: %s", sysPrompt)
	}
	if strings.Contains(sysPrompt, "suggested_actions") || strings.Contains(sysPrompt, "CLI 命令安全红线") {
		t.Errorf("RenderSingleFileSystemPrompt 违规包含了已废弃的 CLI 或 suggested_actions JSON 规范: %s", sysPrompt)
	}

	// 9. 验证约束 3 彻底去除了英文描述、缺失信息与下一步只读排查命令，仅保留【波及风险】
	if !strings.Contains(sysPrompt, "#### 3. 【波及风险】") {
		t.Errorf("RenderSingleFileSystemPrompt 约束 3 必须为 '#### 3. 【波及风险】': %s", sysPrompt)
	}
	if strings.Contains(sysPrompt, "Risk, Missing Info") || strings.Contains(sysPrompt, "缺失信息") || strings.Contains(sysPrompt, "下一步只读排查命令") {
		t.Errorf("RenderSingleFileSystemPrompt 约束 3 违规包含了已废弃的英文描述、缺失信息或排查命令: %s", sysPrompt)
	}
	if !strings.Contains(prompt, "#### 3. 【波及风险】") {
		t.Errorf("User Prompt 约束 3 必须为 '#### 3. 【波及风险】': %s", prompt)
	}
	if strings.Contains(prompt, "Risk, Missing Info") || strings.Contains(prompt, "缺失信息") || strings.Contains(prompt, "下一步只读排查命令") {
		t.Errorf("User Prompt 约束 3 违规包含了已废弃的英文描述、缺失信息或排查命令: %s", prompt)
	}
}

// TestSingleFileAnalyzer_FourStagePipeline_KnownFaultMatching 深度验证四阶段流水线:
// 阶段 1: 误报白名单过滤消噪 (Noise Shield)
// 阶段 2: 故障规则匹配识别已知故障 (Fault Rule Matching)
// 阶段 3: Drain 聚类模式分析与时序突变检测 (Pattern Clustering & Mutation)
// 阶段 4: 提示词装配（突出确定性已知故障锚点）与大模型深度推演 (无 CLI / JSON 行动清单)
func TestSingleFileAnalyzer_FourStagePipeline_KnownFaultMatching(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "ceph-osd-known-fault.log")

	logLines := []string{
		"[2026-09-29 10:00:01] INFO: osd peer handshake initiated",
		"[2026-09-29 10:00:02] WARN: benign probe ping timeout to 10.0.0.2 after 3s",              // 应被阶段 1 误报白名单过滤
		"[2026-09-29 10:00:03] ERROR: disk /dev/sdb write timeout after 45000ms latency",          // 应被阶段 2 命中已知故障规则 DiskTimeout
		"[2026-09-29 10:00:04] ERROR: disk /dev/sdb write timeout after 45000ms latency",          // 重复行，同样命中已知故障
		"[2026-09-29 10:00:05] CRITICAL: unknown unexpected segment header corruption 0xdeadbeef", // 未知高危异常
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	// 白名单消噪规则
	noiseRules := []model.AINoiseRule{
		{
			ID:              "probe-noise",
			Pattern:         "benign probe ping timeout",
			MatchType:       "contains",
			FilePathPattern: "*osd*.log",
			Reason:          "探测微抖动",
			Enabled:         true,
		},
	}
	noiseIndex := NewNoiseIndex(noiseRules)

	// 系统故障诊断规则
	faultRules := []*model.Rule{
		{
			ID:              "rule-disk-timeout",
			Name:            "磁盘写超时与响应夯死",
			StorageType:     "Ceph",
			Severity:        "CRITICAL",
			Pattern:         `disk (?P<disk>\S+) write timeout after (?P<lat>\d+)ms latency`,
			IsRegex:         true,
			FilePathPattern: "*osd*.log",
			Description:     "检测到物理磁盘 ${disk} 写入严重夯死 (延迟高达 ${lat}ms)",
			Suggestion:      "立即使用 iostat 检查磁盘物理健康，确认坏道并排查背板连线",
			Layer:           1, // 硬件层
			Role:            model.RuleRoleOrigin,
			Enabled:         true,
		},
	}

	ctx := context.Background()
	stats, events, err := ScanAndFilterSingleFileWithOptions(
		ctx,
		logPath,
		"ceph-osd-known-fault.log",
		[]string{"WARN", "ERROR", "CRITICAL"},
		noiseIndex,
		50,
		model.SingleFileAIScanOptions{
			FaultRules: faultRules,
		},
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	// 1. 验证阶段 1: 白名单消噪
	if stats.SuppressedNoises != 1 {
		t.Errorf("SuppressedNoises = %d, expected 1", stats.SuppressedNoises)
	}

	// 2. 验证阶段 2: 故障规则匹配识别已知故障
	if stats.MatchedKnownFaults != 2 {
		t.Errorf("MatchedKnownFaults = %d, expected 2 (2 disk timeout lines)", stats.MatchedKnownFaults)
	}
	if stats.MatchedKnownFault != 2 {
		t.Errorf("MatchedKnownFault (驼峰) = %d, expected 2", stats.MatchedKnownFault)
	}

	// 3. 验证阶段 3: 聚类结果继承已知故障元数据
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, expected 2 clusters", len(events))
	}

	diskEvent := events[0]
	if !diskEvent.IsKnownFault {
		t.Fatalf("diskEvent expected IsKnownFault = true")
	}
	if diskEvent.RuleID != "rule-disk-timeout" || diskEvent.RuleName != "磁盘写超时与响应夯死" {
		t.Errorf("diskEvent RuleID/RuleName mismatch: %s / %s", diskEvent.RuleID, diskEvent.RuleName)
	}
	if !strings.Contains(diskEvent.Description, "/dev/sdb") || !strings.Contains(diskEvent.Description, "45000") {
		t.Errorf("diskEvent Description did not resolve submatches: %s", diskEvent.Description)
	}
	if diskEvent.Layer != 1 || diskEvent.Role != model.RuleRoleOrigin {
		t.Errorf("diskEvent Layer/Role mismatch: Layer=%d, Role=%s", diskEvent.Layer, diskEvent.Role)
	}
	if !strings.Contains(diskEvent.Suggestion, "iostat") {
		t.Errorf("diskEvent Suggestion mismatch: %s", diskEvent.Suggestion)
	}

	unknownEvent := events[1]
	if unknownEvent.IsKnownFault {
		t.Errorf("unknownEvent expected IsKnownFault = false")
	}

	// 4. 验证阶段 4: Prompt 装配展示已知故障特征规则，且不含 CLI / JSON 行动清单
	prompt := RenderSingleFilePrompt("ceph-osd-known-fault.log", stats, events, nil, nil)
	if !strings.Contains(prompt, "已匹配的已知故障特征规则") {
		t.Errorf("Prompt 未包含已匹配的已知故障特征规则章节: %s", prompt)
	}
	if !strings.Contains(prompt, "磁盘写超时与响应夯死") || !strings.Contains(prompt, "候选起因 (Origin)") {
		t.Errorf("Prompt 缺少已知故障规则名称或角色: %s", prompt)
	}
	if !strings.Contains(prompt, "🎯 匹配特征: 磁盘写超时与响应夯死") {
		t.Errorf("Prompt 聚类时序中缺少已知故障醒目标识: %s", prompt)
	}
	// 确保严格移除了排查指令与 JSON 代码块
	if strings.Contains(prompt, "suggested_actions") || strings.Contains(prompt, "可执行的现场排查与修复指令") || strings.Contains(prompt, "结构化行动清单 JSON") {
		t.Errorf("Prompt 错误包含了已废除的排查指令或 JSON 行动清单: %s", prompt)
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

func TestSingleFileAnalyzer_Phase2_SaliencyAndParamMetrics(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "osd.1.log")

	logLines := []string{
		"[2026-03-29 10:00:00] INFO: heartbeat ok from peer 10.0.0.1 alive",        // benign INFO, filtered
		"[2026-03-29 10:00:02] INFO: admin reload config update applied for osd.1", // CONFIG_LIFECYCLE
		"[2026-03-29 10:00:05] INFO: pg 3.1b deep-scrub initiated on /dev/nvme0n1", // CONFIG_LIFECYCLE
		"[2026-03-29 10:00:10] WARN: slow IO detected on disk /dev/nvme0n1: latency 1800ms exceeds threshold",
		"[2026-03-29 10:00:12] ERROR: journal write stall on /dev/nvme0n1: latency 3200ms",
		"[2026-03-29 10:00:13] ERROR: journal write stall on /dev/nvme0n1: latency 4500ms",
		"[2026-03-29 10:00:14] CRITICAL: peer osd.2 heartbeat connection reset by peer 192.168.1.10:6800",
	}

	if err := os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("Write log failed: %v", err)
	}

	ctx := context.Background()
	stats, events, err := ScanAndFilterSingleFileWithOptions(
		ctx,
		logPath,
		"osd.1.log",
		[]string{"WARN", "ERROR", "CRITICAL"},
		nil,
		50,
		model.SingleFileAIScanOptions{},
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	// 1. 验证前序高熵 INFO 诱因提取
	if len(stats.SaliencyInfoEvents) < 2 {
		t.Fatalf("expected at least 2 saliency INFO events, got %d", len(stats.SaliencyInfoEvents))
	}
	if stats.SaliencyInfoEvents[0].Category != "CONFIG_LIFECYCLE" {
		t.Errorf("expected first saliency event category CONFIG_LIFECYCLE, got %s", stats.SaliencyInfoEvents[0].Category)
	}
	if !strings.Contains(stats.SaliencyInfoEvents[0].Content, "admin reload config") {
		t.Errorf("unexpected first saliency event content: %s", stats.SaliencyInfoEvents[0].Content)
	}

	// 2. 验证物理实体与参数指标统计
	var journalEvent *SingleFileEvent
	for i := range events {
		if strings.Contains(events[i].Content, "journal write stall") {
			journalEvent = &events[i]
			break
		}
	}
	if journalEvent == nil {
		t.Fatalf("failed to find journal write stall event")
	}

	// 检查 NVMe 盘符提取
	hasNVMe := false
	for _, ent := range journalEvent.AffectedEntities {
		if ent == "/dev/nvme0n1" {
			hasNVMe = true
			break
		}
	}
	if !hasNVMe {
		t.Errorf("expected /dev/nvme0n1 in AffectedEntities, got: %v", journalEvent.AffectedEntities)
	}

	// 检查耗时指标与毛刺
	if journalEvent.ParamMetrics == nil {
		t.Fatalf("expected ParamMetrics on journalEvent, got nil")
	}
	if journalEvent.ParamMetrics.Count != 2 {
		t.Errorf("expected 2 latency samples, got %d", journalEvent.ParamMetrics.Count)
	}
	if journalEvent.ParamMetrics.SpikeCount != 2 {
		t.Errorf("expected 2 spikes (>=1000ms), got %d", journalEvent.ParamMetrics.SpikeCount)
	}
	if journalEvent.ParamMetrics.Min != 3200.0 || journalEvent.ParamMetrics.Max != 4500.0 {
		t.Errorf("unexpected min/max latency: %f / %f", journalEvent.ParamMetrics.Min, journalEvent.ParamMetrics.Max)
	}

	// 3. 验证 Prompt 渲染
	prompt := RenderSingleFilePrompt("osd.1.log", stats, events, nil, nil)
	if !strings.Contains(prompt, "### 三、故障突变前序时序线索 (Pre-Incident Saliency Window") {
		t.Errorf("Prompt missing Pre-Incident Saliency Window section")
	}
	if !strings.Contains(prompt, "admin reload config") {
		t.Errorf("Prompt missing saliency event content")
	}
	if !strings.Contains(prompt, "涉及物理实体: `/dev/nvme0n1`") {
		t.Errorf("Prompt missing affected physical entities: %s", prompt)
	}
	if !strings.Contains(prompt, "关键耗时分布") || !strings.Contains(prompt, "长尾毛刺") {
		t.Errorf("Prompt missing latency metrics & tail spike info: %s", prompt)
	}

	// 4. 验证系统提示词遵循 Diagnostic Trust 原则 (假说排序与因果审慎，严禁强制断言单一确诊)
	sysPrompt := RenderSingleFileSystemPrompt()
	if !strings.Contains(sysPrompt, "假说排序与因果审慎") {
		t.Errorf("System prompt missing hypothesis ranking and diagnostic trust rule: %s", sysPrompt)
	}
}

// TestSingleFileAnalyzer_LargeFileMultiCorePerformanceGuardian 性能看护用例：
// 模拟 4.5MB 真实生产量级日志，验证多核分块流水线在极速吞吐下正确过滤误报、匹配故障并保持保序与实体统计
func TestSingleFileAnalyzer_LargeFileMultiCorePerformanceGuardian(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "ceph_osd_perf_guardian.log")

	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("创建临时日志文件失败: %v", err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 256*1024)
	totalTargetLines := 40000
	for i := 1; i <= totalTargetLines; i++ {
		switch {
		case i%100 == 0:
			// 确诊故障规则命中
			fmt.Fprintf(w, "2026-10-15 12:00:%02d [ERROR] slow request 30.501234 sec on disk /dev/nvme0n1 op_seq=%d\n", i%60, i)
		case i%50 == 0:
			// 误报噪声规则
			fmt.Fprintf(w, "2026-10-15 12:00:%02d [WARN] heartbeat probe benign timeout on peer 192.168.1.%d:6800 after 3s\n", i%60, i%250)
		case i%25 == 0:
			// 常规高危突变事件
			fmt.Fprintf(w, "2026-10-15 12:00:%02d [ERROR] connection reset by peer from 192.168.1.%d:6800 to endpoint /dev/sdb1 latency=125ms\n", i%60, i%250)
		default:
			// 大量常规 INFO 日志
			fmt.Fprintf(w, "2026-10-15 12:00:%02d [INFO] tick cluster pg status healthy pg_id=1.%x ops=250\n", i%60, i)
		}
	}
	_ = w.Flush()

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("获取文件状态失败: %v", err)
	}
	t.Logf("构造性能看护测试文件大小: %d 字节 (%.2f MB)", fi.Size(), float64(fi.Size())/(1024*1024))

	noiseRules := []model.AINoiseRule{
		{
			ID:              "noise-heartbeat-probe",
			Pattern:         "heartbeat probe benign timeout",
			MatchType:       "contains",
			FilePathPattern: "*",
			Enabled:         true,
		},
	}
	noiseIndex := NewNoiseIndex(noiseRules)

	faultRules := []*model.Rule{
		{
			ID:         "rule-slow-req",
			Name:       "OSD磁盘慢请求",
			Pattern:    `slow request (\d+\.?\d*) sec`,
			IsRegex:    true,
			Severity:   "ERROR",
			Role:       "origin",
			Layer:      1,
			Suggestion: "检查底层物理盘坏道或掉速",
			Enabled:    true,
		},
	}

	opts := model.SingleFileAIScanOptions{
		FaultRules: faultRules,
	}

	ctx := context.Background()
	stats, events, err := ScanAndFilterSingleFileWithOptions(
		ctx,
		logPath,
		"ceph_osd_perf_guardian.log",
		[]string{"WARN", "ERROR"},
		noiseIndex,
		100,
		opts,
	)
	if err != nil {
		t.Fatalf("ScanAndFilterSingleFileWithOptions failed: %v", err)
	}

	t.Logf("性能看护测试扫描指标: 耗时=%d ms, 总行数=%d, 命中原始级别行=%d, 误报过滤=%d, 确诊故障=%d, 最终聚类簇=%d",
		stats.DurationMs, stats.TotalLinesScanned, stats.MatchedLevelLines,
		stats.SuppressedNoises, stats.MatchedKnownFaults, len(events))

	// 1. 扫描行数完整性看护
	if stats.TotalLinesScanned != int64(totalTargetLines) {
		t.Errorf("TotalLinesScanned = %d, expected %d", stats.TotalLinesScanned, totalTargetLines)
	}

	// 2. 误报消噪看护 (800 条 %50 中有 400 条是 %100 的 ERROR，所以有 400 条是 %50 的 WARN 噪声)
	if stats.SuppressedNoises < 400 {
		t.Errorf("SuppressedNoises = %d, expected >= 400", stats.SuppressedNoises)
	}

	// 3. 故障规则确诊看护 (400 条 %100 命中 rule-slow-req)
	if stats.MatchedKnownFaults < 400 {
		t.Errorf("MatchedKnownFaults = %d, expected >= 400", stats.MatchedKnownFaults)
	}

	// 4. 性能防衰退看护门禁：4.5MB 日志多核流水线分析必须在 2.5 秒内完成
	if stats.DurationMs > 2500 {
		t.Errorf("性能劣化告警: 耗时 %d ms 超出防线门禁 2500 ms", stats.DurationMs)
	}

	// 5. 事件时序升序保全性看护
	for i := 1; i < len(events); i++ {
		if events[i].LineNumber < events[i-1].LineNumber {
			t.Errorf("事件未按物理行号严格升序排列: [%d] line=%d < [%d] line=%d",
				i, events[i].LineNumber, i-1, events[i-1].LineNumber)
		}
	}
}
