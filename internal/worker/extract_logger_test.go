package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestExtractProcessLogger_Basic(t *testing.T) {
	tempDir := t.TempDir()
	username := "admin"
	archiveID := "arc_test_logger_01"

	logger := NewExtractProcessLogger(tempDir, username, archiveID)
	if logger == nil {
		t.Fatal("expected non-nil logger")
	}

	logger.StartSection("初始化解包流水线")
	logger.Info("准备解包: %s", "test.tar.gz")
	logger.Warn("发现嵌套压缩包: %s", "nested.zip")
	logger.Success("解包完成: 提取文件数 %d", 42)
	logger.Error("测试错误记录: %s", "demo error")

	// 记录一个脚本运行结果
	rec := &model.ExtractScriptExecRecord{
		ScriptID:    "scr_01",
		ScriptName:  "7z_custom_unpacker",
		Interpreter: "bash",
		TargetFile:  "sample.7z",
		Command:     "bash unpack.sh in.7z out/",
		StartTime:   time.Now().Add(-2 * time.Second),
		EndTime:     time.Now(),
		DurationMs:  2000,
		ExitCode:    0,
		Stdout:      "Archive extracted successfully\nFiles: 10",
		Stderr:      "",
	}
	logger.RecordScriptRun(rec)

	// 读取验证
	procLog, records, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("GetLogs failed: %v", err)
	}

	if !strings.Contains(procLog, "初始化解包流水线") {
		t.Errorf("expected banner in procLog, got: %s", procLog)
	}
	if !strings.Contains(procLog, "准备解包: test.tar.gz") {
		t.Errorf("expected info log in procLog, got: %s", procLog)
	}
	if !strings.Contains(procLog, "解包完成: 提取文件数 42") {
		t.Errorf("expected success log in procLog, got: %s", procLog)
	}

	if len(records) != 1 {
		t.Fatalf("expected 1 script record, got %d", len(records))
	}
	if records[0].ScriptName != "7z_custom_unpacker" {
		t.Errorf("expected script name 7z_custom_unpacker, got %s", records[0].ScriptName)
	}
	if records[0].ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d", records[0].ExitCode)
	}

	// 静态读取验证
	staticLog, staticRecs, err := ReadExtractLogs(tempDir, username, archiveID)
	if err != nil {
		t.Fatalf("ReadExtractLogs failed: %v", err)
	}
	if staticLog != procLog {
		t.Errorf("staticLog mismatch with procLog")
	}
	if len(staticRecs) != 1 {
		t.Errorf("staticRecs count mismatch: %d", len(staticRecs))
	}

	// 清理验证
	if err := RemoveExtractLogs(tempDir, username, archiveID); err != nil {
		t.Fatalf("RemoveExtractLogs failed: %v", err)
	}
	logDir := filepath.Join(tempDir, "users", username, "logs", archiveID)
	if _, err := os.Stat(logDir); !os.IsNotExist(err) {
		t.Errorf("expected logDir to be removed, but still exists")
	}
}

func TestExtractProcessLogger_Truncation(t *testing.T) {
	tempDir := t.TempDir()
	username := "admin"
	archiveID := "arc_test_truncate"

	logger := NewExtractProcessLogger(tempDir, username, archiveID)

	// 构建超过 1MB 的巨型输出
	hugeStdout := strings.Repeat("A", 1024*1024+500)
	hugeStderr := strings.Repeat("E", 1024*1024+200)

	rec := &model.ExtractScriptExecRecord{
		ScriptID:    "scr_huge",
		ScriptName:  "huge_logger",
		Interpreter: "bash",
		Command:     "bash huge.sh",
		ExitCode:    1,
		Stdout:      hugeStdout,
		Stderr:      hugeStderr,
	}
	logger.RecordScriptRun(rec)

	_, records, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("GetLogs failed: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}

	if len(records[0].Stdout) > 1024*1024+200 {
		t.Errorf("stdout was not truncated, length: %d", len(records[0].Stdout))
	}
	if !strings.Contains(records[0].Stdout, "TRUNCATED") {
		t.Errorf("expected TRUNCATED notice in stdout")
	}
	if !strings.Contains(records[0].Stderr, "TRUNCATED") {
		t.Errorf("expected TRUNCATED notice in stderr")
	}
}

func TestExecuteCustomExtractScriptWithLogger(t *testing.T) {
	tempDir := t.TempDir()
	archiveFile := filepath.Join(tempDir, "sample.tar.gz")
	_ = os.WriteFile(archiveFile, []byte("dummy archive content"), 0644)
	outDir := filepath.Join(tempDir, "extracted")
	_ = os.MkdirAll(outDir, 0755)

	archiveID := "arc_script_exec_test"
	logger := NewExtractProcessLogger(tempDir, "tester", archiveID)

	rule := &model.ExtractScriptRule{
		ID:             "rule_test_01",
		Name:           "测试回显脚本",
		ArchivePattern: "*.tar.gz",
		Interpreter:    "sh",
		ScriptContent: `echo "Hello Custom Extract Script"
echo "Creating dummy extracted file" > "$EXTRACT_DIR/extracted.log"
>&2 echo "Warning: test stderr output"
exit 0`,
		TimeoutSec: 10,
		Enabled:    true,
	}

	ctx := context.Background()
	err := ExecuteCustomExtractScriptWithLogger(ctx, rule, archiveFile, outDir, archiveID, logger)
	if err != nil {
		t.Fatalf("ExecuteCustomExtractScriptWithLogger failed: %v", err)
	}

	// 验证解压出来的文件
	resFile := filepath.Join(outDir, "extracted.log")
	content, err := os.ReadFile(resFile)
	if err != nil {
		t.Fatalf("failed to read extracted.log: %v", err)
	}
	if !strings.Contains(string(content), "Creating dummy extracted file") {
		t.Errorf("unexpected content in extracted.log: %s", string(content))
	}

	// 验证流水线日志与脚本记录
	procLog, records, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("GetLogs failed: %v", err)
	}

	if !strings.Contains(procLog, "执行成功 (耗时") {
		t.Errorf("expected success completion log in procLog, got: %s", procLog)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 script record, got %d", len(records))
	}
	if records[0].ExitCode != 0 {
		t.Errorf("expected exit code 0, got %d", records[0].ExitCode)
	}
	if !strings.Contains(records[0].Stdout, "Hello Custom Extract Script") {
		t.Errorf("expected stdout in record, got: %s", records[0].Stdout)
	}
	if !strings.Contains(records[0].Stderr, "Warning: test stderr output") {
		t.Errorf("expected stderr in record, got: %s", records[0].Stderr)
	}
}

// TestExtractProcessLogger_ResetLogs 测试同一个压缩包重新解压时清理掉上一次解压日志，避免持续膨胀
func TestExtractProcessLogger_ResetLogs(t *testing.T) {
	tempDir := t.TempDir()
	username := "admin"
	archiveID := "arc_reextract_clean_test"

	logger := NewExtractProcessLogger(tempDir, username, archiveID)

	// 1. 第一轮解压：写入流水线日志与两个脚本执行记录
	logger.StartSection("第一轮解压流水线")
	logger.Info("解压旧包文件 A")
	logger.RecordScriptRun(&model.ExtractScriptExecRecord{
		ScriptID:   "run_round_1_a",
		ScriptName: "解压脚本1",
		Command:    "bash r1.sh",
		ExitCode:   0,
		Stdout:     "round 1 stdout A",
	})
	logger.RecordScriptRun(&model.ExtractScriptExecRecord{
		ScriptID:   "run_round_1_b",
		ScriptName: "解压脚本2",
		Command:    "bash r2.sh",
		ExitCode:   0,
		Stdout:     "round 1 stdout B",
	})

	procLog1, recs1, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("第一轮 GetLogs 失败: %v", err)
	}
	if !strings.Contains(procLog1, "第一轮解压流水线") {
		t.Fatalf("第一轮 procLog 未包含预期内容")
	}
	if len(recs1) != 2 {
		t.Fatalf("第一轮预期 2 条脚本执行记录，实际: %d", len(recs1))
	}

	// 2. 模拟用户触发重新解压：调用 ResetLogs()
	logger.ResetLogs()

	// 3. 验证重置后为空
	procLogEmpty, recsEmpty, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("ResetLogs 后 GetLogs 失败: %v", err)
	}
	if procLogEmpty != "" {
		t.Fatalf("ResetLogs 后预期流水线日志为空，实际为: %s", procLogEmpty)
	}
	if len(recsEmpty) != 0 {
		t.Fatalf("ResetLogs 后预期脚本记录为空，实际为: %d 条", len(recsEmpty))
	}

	// 4. 第二轮解压：写入全新的流水线日志与全新的一条脚本执行记录
	logger.StartSection("第二轮重新解压流水线")
	logger.Info("解压新包文件 B")
	logger.RecordScriptRun(&model.ExtractScriptExecRecord{
		ScriptID:   "run_round_2_new",
		ScriptName: "最新解压脚本",
		Command:    "bash r_new.sh",
		ExitCode:   0,
		Stdout:     "round 2 new output",
	})

	procLog2, recs2, err := logger.GetLogs()
	if err != nil {
		t.Fatalf("第二轮 GetLogs 失败: %v", err)
	}

	// 5. 验证绝对不包含第一轮历史残余日志
	if strings.Contains(procLog2, "第一轮解压流水线") || strings.Contains(procLog2, "解压旧包文件 A") {
		t.Errorf("第二轮流水线日志中残留了第一轮历史内容: %s", procLog2)
	}
	if !strings.Contains(procLog2, "第二轮重新解压流水线") || !strings.Contains(procLog2, "解压新包文件 B") {
		t.Errorf("第二轮流水线日志缺少第二轮新内容: %s", procLog2)
	}

	// 6. 验证脚本记录列表仅包含第二轮的 1 条记录，未累积第一轮的历史 2 条记录
	if len(recs2) != 1 {
		t.Fatalf("第二轮预期仅有 1 条脚本记录，实际有 %d 条（历史记录未被清理）", len(recs2))
	}
	if recs2[0].ScriptID != "run_round_2_new" || recs2[0].Stdout != "round 2 new output" {
		t.Errorf("第二轮脚本记录内容不匹配: %+v", recs2[0])
	}
}

