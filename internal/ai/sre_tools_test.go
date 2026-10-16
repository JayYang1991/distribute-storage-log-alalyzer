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
