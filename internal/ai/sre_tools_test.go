package ai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestValidateSafePath_NormalAndTraversal(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "osd.0.log")
	if err := os.WriteFile(logFile, []byte("test log"), 0644); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	// 1. 正常子路径
	realPath, err := ValidateSafePath(tmpDir, "osd.0.log")
	if err != nil || !strings.HasSuffix(realPath, "osd.0.log") {
		t.Errorf("预期正常访问成功，实际 err: %v, path: %s", err, realPath)
	}

	// 2. 路径穿越 (..) 拦截
	_, err = ValidateSafePath(tmpDir, "../../../etc/passwd")
	if err == nil {
		t.Errorf("预期拦截 .. 路径穿越，实际未报错")
	}
}

func TestValidateSafePath_SymlinkEscapeDefense(t *testing.T) {
	// 归档安全沙箱目录
	archiveDir := t.TempDir()

	// 模拟系统外部敏感目录
	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "secret.conf")
	if err := os.WriteFile(secretFile, []byte("secret_token=123456"), 0644); err != nil {
		t.Fatalf("failed to write secret file: %v", err)
	}

	// 在归档目录内创建指向外部敏感目录的软链接
	symlinkPath := filepath.Join(archiveDir, "symlink_to_outside")
	if err := os.Symlink(outsideDir, symlinkPath); err != nil {
		t.Skipf("系统不支持软链接创建，跳过软链接测试: %v", err)
	}

	// 尝试通过软链接读取外部敏感文件
	_, err := ValidateSafePath(archiveDir, "symlink_to_outside/secret.conf")
	if err == nil {
		t.Errorf("严重安全漏洞：未能通过 filepath.EvalSymlinks 拦截指向外部的恶意软链接逃逸！")
	} else if !strings.Contains(err.Error(), "软链接") {
		t.Logf("成功拒绝软链接逃逸: %v", err)
	}
}

func TestReadLogWindow_LineClamping(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "osd.1.log")

	var sb strings.Builder
	for i := 1; i <= 200; i++ {
		sb.WriteString(fmt.Sprintf("log line number %d with some data\n", i))
	}
	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	// 请求读取 100 行 (超过 80 行限制)
	out, err := ReadLogWindow(tmpDir, "osd.1.log", 10, 110)
	if err != nil {
		t.Fatalf("ReadLogWindow failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out), "\n")
	// 标题行 + 最多 80 行数据 = 81 行
	if len(lines) > 82 {
		t.Errorf("未按 80 行硬上限截断，总行数: %d", len(lines))
	}
	if !strings.Contains(out, "L10:") {
		t.Errorf("输出未包含起始行号 L10")
	}
}

func TestSearchLogPattern_ScanningTimeoutAndActiveCheck(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "huge.log")

	// 生成 5,000 行日志
	var sb strings.Builder
	for i := 1; i <= 5000; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-16 12:00:00 [INF] heartbeat message index %d\n", i))
	}
	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	// 1. 正常检索
	ctx := context.Background()
	res, err := SearchLogPattern(ctx, tmpDir, "huge.log", "heartbeat", 5)
	if err != nil {
		t.Fatalf("SearchLogPattern 正常检索失败: %v", err)
	}
	if !strings.Contains(res, "已达到最大匹配数 5 条") {
		t.Errorf("未正确按照 maxMatches=5 截断结果: %s", res)
	}

	// 2. 超时主动检查测试：传入已取消的 Context，验证其在 1000 行内主动响应并快速退出
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel() // 立刻取消

	resTimeout, err := SearchLogPattern(canceledCtx, tmpDir, "huge.log", "heartbeat", 20)
	if err != nil {
		t.Fatalf("SearchLogPattern 返回错误: %v", err)
	}
	// 验证在 1000 行主动检查处拦截退出
	if !strings.Contains(resTimeout, "已提前截断保护") && !strings.Contains(resTimeout, "匹配规则") {
		t.Errorf("预期包含扫描超时或截断保护提示，实际: %s", resTimeout)
	}
}

func TestInspectDeviceMetric(t *testing.T) {
	report := &model.DiagnosisReport{
		PatternMutations: []model.LogPatternMutation{
			{
				Pattern:    "disk_io_error",
				Level:      "ERROR",
				SampleLog:  "/dev/nvme0n1 write timeout after 30s",
				SampleFile: "kernel.log",
				SampleLine: 58,
				SurgeRatio: 12.5,
				FirstSeen:  "12:00:00",
				PeakTime:   "12:01:00",
			},
		},
		Events: []model.DiagnosisEvent{
			{
				FilePath:       "osd.0.log",
				LineNumber:     120,
				Severity:       "CRITICAL",
				RuleName:       "CephHeartbeatTimeout",
				MatchedContent: "heartbeat_check: osd.0 timed out",
				Description:    "OSD 0 节点心跳超时脱网",
			},
		},
	}

	// 检索 nvme 设备
	outNVMe, err := InspectDeviceMetric(report, "nvme0n1")
	if err != nil {
		t.Fatalf("InspectDeviceMetric failed: %v", err)
	}
	if !strings.Contains(outNVMe, "模式突变") || !strings.Contains(outNVMe, "12.5x") {
		t.Errorf("未检索到 nvme0n1 的突变指标: %s", outNVMe)
	}

	// 检索 osd.0 设备
	outOSD, err := InspectDeviceMetric(report, "osd.0")
	if err != nil {
		t.Fatalf("InspectDeviceMetric failed: %v", err)
	}
	if !strings.Contains(outOSD, "CephHeartbeatTimeout") || !strings.Contains(outOSD, "L120") {
		t.Errorf("未检索到 osd.0 的诊断事件: %s", outOSD)
	}
}

func TestRenderSREToolsPrompt_ConvergenceAtStep3(t *testing.T) {
	promptEnabled := RenderSREToolsPrompt(true)
	if !strings.Contains(promptEnabled, "read_log_window") || !strings.Contains(promptEnabled, "search_log_pattern") {
		t.Errorf("预期包含工具说明")
	}

	// 达到第 3 步时关闭工具
	promptDisabled := RenderSREToolsPrompt(false)
	if strings.Contains(promptDisabled, "read_log_window") {
		t.Errorf("关闭状态不应包含 read_log_window 说明")
	}
	if !strings.Contains(promptDisabled, "当前探针调用已达到最大轮次上限或已关闭") {
		t.Errorf("预期包含工具关闭提示")
	}
}

func TestSearchArchiveLogs(t *testing.T) {
	tmpDir := t.TempDir()
	logSubDir := filepath.Join(tmpDir, "ceph")
	if err := os.MkdirAll(logSubDir, 0755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}

	log1 := filepath.Join(logSubDir, "osd.0.log")
	content1 := `2026-10-15 08:00:10.123 [INFO] osd.0 starting up
2026-10-15 08:00:15.456 [WARN] slow request 1.2s on pg 1.1
2026-10-15 08:00:20.789 [ERROR] connection refused to 192.168.1.10:6800
2026-10-15 08:00:25.000 [ERROR] failed to commit transaction to disk
`
	if err := os.WriteFile(log1, []byte(content1), 0644); err != nil {
		t.Fatalf("failed to write log1: %v", err)
	}

	log2 := filepath.Join(logSubDir, "osd.1.log")
	content2 := `2026-10-15 08:00:12.000 [INFO] osd.1 boot
2026-10-15 08:00:22.000 [ERROR] connection refused to 192.168.1.20:6800
`
	if err := os.WriteFile(log2, []byte(content2), 0644); err != nil {
		t.Fatalf("failed to write log2: %v", err)
	}

	ctx := context.Background()

	// 1. 空参数报错
	_, err := SearchArchiveLogs(ctx, tmpDir, "", "", "", "", "", false, 10)
	if err == nil {
		t.Errorf("预期 keyword 和 level 均为空时报错")
	}

	// 2. 关键词检索
	out, err := SearchArchiveLogs(ctx, tmpDir, "connection refused", "", "", "", "", false, 10)
	if err != nil {
		t.Fatalf("SearchArchiveLogs 失败: %v", err)
	}
	if !strings.Contains(out, "命中总数: 2 条") || !strings.Contains(out, "osd.0.log#L3") || !strings.Contains(out, "osd.1.log#L2") {
		t.Errorf("检索结果不符合预期: %s", out)
	}

	// 3. 级别过滤与单文件过滤
	outLevel, err := SearchArchiveLogs(ctx, tmpDir, "", "ERROR", "osd.0", "", "", false, 10)
	if err != nil {
		t.Fatalf("SearchArchiveLogs 级别检索失败: %v", err)
	}
	if !strings.Contains(outLevel, "命中总数: 2 条") || !strings.Contains(outLevel, "failed to commit transaction") {
		t.Errorf("级别过滤结果不符合预期: %s", outLevel)
	}

	// 4. 正则检索
	outReg, err := SearchArchiveLogs(ctx, tmpDir, `connection refused to \d+\.\d+\.\d+\.10`, "", "", "", "", true, 10)
	if err != nil {
		t.Fatalf("SearchArchiveLogs 正则检索失败: %v", err)
	}
	if !strings.Contains(outReg, "命中总数: 1 条") || !strings.Contains(outReg, "192.168.1.10:6800") {
		t.Errorf("正则检索结果不符合预期: %s", outReg)
	}

	// 5. 大小写敏感验证
	logCase := filepath.Join(logSubDir, "case_test.log")
	caseContent := `2026-10-15 08:00:30.000 [ERROR] disk timeout ERROR
2026-10-15 08:00:31.000 [INFO] disk timeout error
`
	if err := os.WriteFile(logCase, []byte(caseContent), 0644); err != nil {
		t.Fatalf("failed to write case_test.log: %v", err)
	}

	// 5.1 忽略大小写搜索 ERROR -> 预期命中 2 条
	outCaseInsensitive, _, err := SearchArchiveLogsWithQuery(ctx, tmpDir, model.SearchQuery{
		Keyword:       "ERROR",
		CaseSensitive: false,
		FilePath:      "case_test.log",
	})
	if err != nil {
		t.Fatalf("忽略大小写检索失败: %v", err)
	}
	if !strings.Contains(outCaseInsensitive, "命中总数: 2 条") {
		t.Errorf("忽略大小写预期命中 2 条，实际: %s", outCaseInsensitive)
	}

	// 5.2 大小写敏感搜索 ERROR -> 预期仅命中首行 1 条大写 ERROR，绝不命中 error
	outCaseSensitive, _, err := SearchArchiveLogsWithQuery(ctx, tmpDir, model.SearchQuery{
		Keyword:       "ERROR",
		CaseSensitive: true,
		FilePath:      "case_test.log",
	})
	if err != nil {
		t.Fatalf("大小写敏感检索失败: %v", err)
	}
	if !strings.Contains(outCaseSensitive, "命中总数: 1 条") || strings.Contains(outCaseSensitive, "disk timeout error") {
		t.Errorf("大小写敏感搜索 ERROR 预期仅命中 1 条大写 ERROR，实际: %s", outCaseSensitive)
	}
}

func TestAnalyzeLogClusters(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "storage.log")

	var sb strings.Builder
	for i := 1; i <= 50; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-15 08:00:%02d.000 [INFO] heartbeat ping to node-%d latency 0.%dms\n", i%60, i%5, i))
	}
	for i := 1; i <= 15; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-15 08:05:%02d.000 [ERROR] disk timeout on /dev/sd%c sector %d\n", i%60, 'a'+(i%3), i*1000))
	}

	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	ctx := context.Background()

	// 1. 全量聚类
	out, err := AnalyzeLogClusters(ctx, tmpDir, "storage.log", "", 5, 5000)
	if err != nil {
		t.Fatalf("AnalyzeLogClusters 失败: %v", err)
	}
	if !strings.Contains(out, "聚类模式分析: storage.log") || !strings.Contains(out, "模式模板:") {
		t.Errorf("聚类输出缺少模式模板: %s", out)
	}
	if !strings.Contains(out, "heartbeat ping to") {
		t.Errorf("未提取到 heartbeat 模式: %s", out)
	}

	// 2. 仅 ERROR 级别聚类
	outErr, err := AnalyzeLogClusters(ctx, tmpDir, "storage.log", "ERROR", 5, 5000)
	if err != nil {
		t.Fatalf("AnalyzeLogClusters ERROR 过滤失败: %v", err)
	}
	if !strings.Contains(outErr, "disk timeout on") {
		t.Errorf("未提取到 disk timeout 错误模式: %s", outErr)
	}
	if strings.Contains(outErr, "heartbeat ping") {
		t.Errorf("ERROR 过滤不应包含 INFO 级别的 heartbeat 模式: %s", outErr)
	}
}

func TestGetLogTimeSeries(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "cluster.log")

	var sb strings.Builder
	// 08:00:00 ~ 08:00:59: 少量日志
	for i := 0; i < 10; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-15 08:00:%02d [INFO] regular heartbeat %d\n", i*5, i))
	}
	// 08:01:00 ~ 08:01:30: 突发大量错误
	for i := 0; i < 40; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-15 08:01:%02d [ERROR] network dropped packet %d\n", i%30, i))
	}

	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	ctx := context.Background()
	out, err := GetLogTimeSeries(ctx, tmpDir, "cluster.log", "ALL", "", "", 5)
	if err != nil {
		t.Fatalf("GetLogTimeSeries failed: %v", err)
	}

	if !strings.Contains(out, "日志时序波动分布: cluster.log") {
		t.Errorf("未包含时序标题: %s", out)
	}
	if !strings.Contains(out, "ERROR:") || !strings.Contains(out, "INFO:") {
		t.Errorf("未包含各级别统计: %s", out)
	}
	if !strings.Contains(out, "突增高峰") && !strings.Contains(out, "异常高发") {
		t.Errorf("未标记突变高峰: %s", out)
	}
}

func TestExecuteSRETool_NewTools(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "node.log")
	content := `2026-10-15 10:00:00 [INFO] started
2026-10-15 10:00:10 [ERROR] fatal assert in pg 1.0
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write node.log: %v", err)
	}

	ctx := context.Background()

	// 1. search_archive_logs
	res1 := ExecuteSRETool(ctx, tmpDir, nil, "search_archive_logs", `{"keyword": "fatal assert"}`)
	if !strings.Contains(res1, "命中总数: 1 条") || !strings.Contains(res1, "node.log#L2") {
		t.Errorf("search_archive_logs 派发失败: %s", res1)
	}

	// 2. analyze_log_clusters
	res2 := ExecuteSRETool(ctx, tmpDir, nil, "analyze_log_clusters", `{"file_path": "node.log"}`)
	if !strings.Contains(res2, "聚类模式分析: node.log") {
		t.Errorf("analyze_log_clusters 派发失败: %s", res2)
	}

	// 3. get_log_timeseries
	res3 := ExecuteSRETool(ctx, tmpDir, nil, "get_log_timeseries", `{"file_path": "node.log", "buckets": 2}`)
	if !strings.Contains(res3, "日志时序波动分布: node.log") {
		t.Errorf("get_log_timeseries 派发失败: %s", res3)
	}
}

func TestSearchArchiveLogs_PrefixedLogAndTimeFiltering(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "cluster.log")
	content := `[worker-1] 2026-10-17 01:00:00 ERROR timeout
[worker-2] 2026-10-17 02:30:00 ERROR timeout
[worker-3] 2026-10-17 02:30:00 INFO timeout
[worker-4] 2026-10-17 02:30:00 WARN timeout
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write cluster.log: %v", err)
	}

	ctx := context.Background()

	// 1. 查询 02:00:00 - 03:00:00，worker-1 在范围外，不能被命中；worker-2, worker-3, worker-4 均在范围内，必须精准命中
	qOutOfRange := model.SearchQuery{
		Keyword:   "timeout",
		StartTime: "2026-10-17 02:00:00",
		EndTime:   "2026-10-17 03:00:00",
	}
	out, _, err := SearchArchiveLogsWithQuery(ctx, tmpDir, qOutOfRange)
	if err != nil {
		t.Fatalf("SearchArchiveLogsWithQuery failed: %v", err)
	}

	if strings.Contains(out, "worker-1") {
		t.Fatalf("前缀日志 [worker-1] 在时间窗口外，不应被命中: %s", out)
	}
	if !strings.Contains(out, "worker-2") {
		t.Fatalf("前缀日志 [worker-2] 在时间窗口内，应当被命中: %s", out)
	}
	if !strings.Contains(out, "worker-3") {
		t.Fatalf("前缀日志 [worker-3] (INFO) 在时间窗口内，应当被命中: %s", out)
	}
	if !strings.Contains(out, "worker-4") {
		t.Fatalf("前缀日志 [worker-4] (WARN) 在时间窗口内，应当被命中: %s", out)
	}
}

