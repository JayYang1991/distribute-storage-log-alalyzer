package worker

import (
	"archive/tar"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestValidateExtractScriptContent(t *testing.T) {
	// 1. 合法脚本测试
	validScripts := []string{
		`#!/bin/bash
ARCHIVE=$1
OUT_DIR=$2
tar -xf "$ARCHIVE" -C "$OUT_DIR"`,
		`#!/usr/bin/env python3
import sys, tarfile
archive, out_dir = sys.argv[1], sys.argv[2]
with tarfile.open(archive) as tar:
    tar.extractall(out_dir)`,
		`unzip -q "$1" -d "$2"`,
		`tar --zstd -xf "$1" -C "$2"`,
	}
	for i, s := range validScripts {
		if err := ValidateExtractScriptContent(s); err != nil {
			t.Fatalf("合法脚本 #%d 误报被拦截: %v", i+1, err)
		}
	}

	// 2. 恶意破坏性命令测试 (黑名单拦截)
	dangerousScripts := []string{
		`sudo rm -rf /`,
		`rm -rf /`,
		`rm -rf /*`,
		`mkfs.ext4 /dev/sda1`,
		`dd if=/dev/zero of=/dev/sda bs=1M`,
		`:(){ :|:& };:`,
		`chmod -R 777 /`,
		`chown -R root /`,
		`shutdown -h now`,
		`reboot`,
		`cat /dev/null > /dev/sda`,
	}
	for i, s := range dangerousScripts {
		if err := ValidateExtractScriptContent(s); err == nil {
			t.Fatalf("高危破坏性脚本 #%d 未被拦截: %s", i+1, s)
		}
	}
}

func TestExecuteCustomExtractScript_SuccessAndEnv(t *testing.T) {
	tmpDir := t.TempDir()
	archiveFile := filepath.Join(tmpDir, "test.custom")
	if err := os.WriteFile(archiveFile, []byte("dummy-archive-payload"), 0644); err != nil {
		t.Fatal(err)
	}

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 自定义脚本：读取 $1，写入文件到 $2，并核验敏感环境变量是否已被清洗
	rule := &model.ExtractScriptRule{
		ID:             "rule_test_env",
		Name:           "环境变量与基础解压测试",
		ArchivePattern: `(?i).*\.custom$`,
		Interpreter:    "/bin/bash",
		ScriptContent: `#!/bin/bash
set -e
ARCHIVE=$1
OUT_DIR=$2

# 生成解压内容
echo "hello custom extractor" > "$OUT_DIR/hello.txt"

# 检查环境变量隔离
if [ -n "$SECRET_TOKEN" ]; then
  echo "敏感环境变量泄露" >&2
  exit 1
fi
`,
		TimeoutSec: 10,
		Enabled:    true,
	}

	// 设置父进程敏感环境变量
	t.Setenv("SECRET_TOKEN", "super-secret-password-12345")

	err := ExecuteCustomExtractScript(context.Background(), rule, archiveFile, extractDir, "test_arc_01")
	if err != nil {
		t.Fatalf("执行定制解压脚本失败: %v", err)
	}

	// 验证解压输出文件存在
	targetFile := filepath.Join(extractDir, "hello.txt")
	content, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("读取输出文件失败: %v", err)
	}
	if !strings.Contains(string(content), "hello custom extractor") {
		t.Fatalf("输出文件内容不符合预期: %s", string(content))
	}
}

func TestExecuteCustomExtractScript_TimeoutKill(t *testing.T) {
	tmpDir := t.TempDir()
	archiveFile := filepath.Join(tmpDir, "test.timeout")
	_ = os.WriteFile(archiveFile, []byte("dummy"), 0644)
	extractDir := filepath.Join(tmpDir, "extracted")
	_ = os.MkdirAll(extractDir, 0755)

	rule := &model.ExtractScriptRule{
		ID:             "rule_timeout",
		Name:           "超时强杀测试",
		ArchivePattern: `(?i).*\.timeout$`,
		Interpreter:    "/bin/bash",
		ScriptContent: `#!/bin/bash
sleep 15
`,
		TimeoutSec: 1, // 1秒超时
		Enabled:    true,
	}

	start := time.Now()
	err := ExecuteCustomExtractScript(context.Background(), rule, archiveFile, extractDir, "test_arc_to")
	duration := time.Since(start)

	if err == nil {
		t.Fatalf("预期超时终止，但脚本未报错")
	}
	if duration > 5*time.Second {
		t.Fatalf("超时强杀未能及时生效，耗时: %v", duration)
	}
	if !strings.Contains(err.Error(), "超时") && !strings.Contains(err.Error(), "killed") && !strings.Contains(err.Error(), "signal") && !strings.Contains(err.Error(), "context") {
		t.Logf("收到超时错误提示: %v", err)
	}
}

func TestExecuteCustomExtractScript_SymlinkEscape(t *testing.T) {
	tmpDir := t.TempDir()
	archiveFile := filepath.Join(tmpDir, "test.symlink")
	_ = os.WriteFile(archiveFile, []byte("dummy"), 0644)
	extractDir := filepath.Join(tmpDir, "extracted")
	_ = os.MkdirAll(extractDir, 0755)

	// 尝试在解压目录下创建指向宿主机其他路径的软链接逃逸
	rule := &model.ExtractScriptRule{
		ID:             "rule_symlink",
		Name:           "软链接逃逸拦截测试",
		ArchivePattern: `(?i).*\.symlink$`,
		Interpreter:    "/bin/bash",
		ScriptContent: `#!/bin/bash
OUT_DIR=$2
ln -s /etc/passwd "$OUT_DIR/passwd_symlink"
`,
		TimeoutSec: 10,
		Enabled:    true,
	}

	err := ExecuteCustomExtractScript(context.Background(), rule, archiveFile, extractDir, "test_arc_sym")
	if err == nil {
		t.Fatalf("非法软链接跨目录逃逸应被拦截并报错，但返回 nil")
	}
	if !strings.Contains(err.Error(), "软链接逃逸") {
		t.Fatalf("错误信息未指出软链接逃逸: %v", err)
	}

	// 验证非法软链接已被安全熔断删除
	symlinkPath := filepath.Join(extractDir, "passwd_symlink")
	if _, err := os.Lstat(symlinkPath); err == nil {
		t.Fatalf("非法逃逸软链接未被清除！")
	}
}

// createSampleTarArchive 创建通用 tar 格式压缩包 (可配合任意后缀如 .custom)
func createSampleTarArchive(t *testing.T, archivePath string, files map[string]string) {
	t.Helper()
	outFile, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer outFile.Close()

	tw := tar.NewWriter(outFile)
	defer tw.Close()

	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExtractArchiveWithCustomRules_OuterAndNested(t *testing.T) {
	baseDir := t.TempDir()
	extractedRootDir := filepath.Join(baseDir, "extracted")

	// 1. 构造内层嵌套子压缩包 inner_service.custom (包含日志文件)
	innerSubArchive := filepath.Join(baseDir, "inner_service.custom")
	createSampleTarArchive(t, innerSubArchive, map[string]string{
		"service.log": "2026-10-10 10:00:00 [ERROR] inner service failed\n2026-10-10 10:00:01 [INFO] inner retrying\n",
	})
	innerData, err := os.ReadFile(innerSubArchive)
	if err != nil {
		t.Fatal(err)
	}

	// 2. 构造外层主归档包 cluster_logs.custom (包含一个主日志和一个嵌套子压缩包)
	outerArchive := filepath.Join(baseDir, "cluster_logs.custom")
	createSampleTarArchive(t, outerArchive, map[string]string{
		"cluster.log":          "2026-10-10 09:59:59 [INFO] cluster initialized\n",
		"inner_service.custom": string(innerData),
	})

	// 3. 配置定制解压规则
	rules := []*model.ExtractScriptRule{
		{
			ID:                "rule_custom_archive",
			Name:              "自定义格式解压引擎 (.custom)",
			ArchivePattern:    `(?i).*\.custom$`,
			Priority:          100,
			Interpreter:       "/bin/bash",
			ScriptContent:     `tar -xf "$1" -C "$2"`,
			TimeoutSec:        60,
			AutoUnpackNested:  true,
			AutoMergePrefixes: true,
			Enabled:           true,
		},
	}

	destDir := filepath.Join(extractedRootDir, "cluster_logs_12345")

	// 4. 执行解包
	files, totalLines, appliedRule, err := ExtractArchiveWithCustomRules(outerArchive, destDir, rules)
	if err != nil {
		t.Fatalf("ExtractArchiveWithCustomRules 执行失败: %v", err)
	}

	// 5. 校验外层定制脚本元数据
	if appliedRule == nil || appliedRule.ID != "rule_custom_archive" || appliedRule.Name != "自定义格式解压引擎 (.custom)" {
		t.Fatalf("未能正确记录应用的定制脚本元数据: %+v", appliedRule)
	}

	// 6. 校验外层文件是否正确解压
	clusterLogPath := filepath.Join(destDir, "cluster.log")
	if _, err := os.Stat(clusterLogPath); err != nil {
		t.Fatalf("主日志 cluster.log 未被正确解压: %v", err)
	}

	// 7. 校验内层嵌套子压缩包处理：
	// 依据原系统规则：
	// a. inner_service.custom 解压完成后源压缩包必须被自动删除 (DeleteSourceArchiveOnExtract)
	subArchiveSourcePath := filepath.Join(destDir, "inner_service.custom")
	if _, err := os.Stat(subArchiveSourcePath); !os.IsNotExist(err) {
		t.Fatalf("嵌套子压缩包 inner_service.custom 解压后未被删除！")
	}

	// b. 嵌套子包内的文件必须被正确提升解压到目录树中 (inner_service/service.log 或 destDir/inner_service/service.log)
	var foundInnerLog bool
	for _, f := range files {
		if strings.Contains(f.RelativePath, "service.log") {
			foundInnerLog = true
			if f.LineCount != 2 {
				t.Fatalf("嵌套子日志 service.log 行数不正确，预期 2，实际: %d", f.LineCount)
			}
		}
	}
	if !foundInnerLog {
		t.Fatalf("嵌套子包内部日志 service.log 未被正确索引！当前文件列表: %+v", files)
	}

	// 8. 校验总行数: cluster.log (1行) + inner service.log (2行) = 3行
	if totalLines != 3 {
		t.Fatalf("总解析行数不符合预期，预期 3，实际: %d", totalLines)
	}
}

// TestExtractArchiveWithCustomRules_TransformerNoLoop 测试脚本定位为“转换器”而非单纯解包器场景：
// 即使脚本执行后保留了原始源压缩包，系统防重机制（visitedArchives）也能确保源包绝对不会被重复解压，杜绝递归死循环。
func TestExtractArchiveWithCustomRules_TransformerNoLoop(t *testing.T) {
	baseDir := t.TempDir()
	extractedRootDir := filepath.Join(baseDir, "extracted")

	// 1. 构造内层数据文件
	innerSubArchive := filepath.Join(baseDir, "inner_stream.dat")
	createSampleTarArchive(t, innerSubArchive, map[string]string{
		"data.log": "line1\nline2\n",
	})
	innerData, err := os.ReadFile(innerSubArchive)
	if err != nil {
		t.Fatal(err)
	}

	// 2. 构造外层归档包
	outerArchive := filepath.Join(baseDir, "outer_test.tar")
	createSampleTarArchive(t, outerArchive, map[string]string{
		"outer.log":        "outer line\n",
		"inner_stream.dat": string(innerData),
	})

	// 3. 构造计数器文件，以验证脚本被执行的次数
	counterFile := filepath.Join(baseDir, "script_run_counter.txt")
	_ = os.WriteFile(counterFile, []byte("0"), 0644)

	// 4. 配置“转换器”解压规则：
	// 脚本将数据转换为 output.txt 写入目标目录，并递增计数器。
	// 重要：脚本把原始 $1 也拷贝到输出目录中（模拟源文件依然残留存在的情况）
	rules := []*model.ExtractScriptRule{
		{
			ID:                "rule_transformer",
			Name:              "数据流转换器规则 (.dat)",
			ArchivePattern:    `(?i).*\.dat$`,
			Priority:          100,
			Interpreter:       "/bin/bash",
			ScriptContent: fmt.Sprintf(`
# 计数器 +1
count=$(cat "%s")
echo $((count + 1)) > "%s"
# 模拟转换器输出
echo "converted data line" > "$2/output.txt"
# 模拟转换器保留或回写原文件到输出目录
cp "$1" "$2/inner_stream.dat"
`, counterFile, counterFile),
			TimeoutSec:        60,
			AutoUnpackNested:  true,
			AutoMergePrefixes: false,
			Enabled:           true,
		},
	}

	destDir := filepath.Join(extractedRootDir, "transformer_test_123")

	// 5. 执行解压与分析
	files, totalLines, appliedRule, err := ExtractArchiveWithCustomRules(outerArchive, destDir, rules)
	if err != nil {
		t.Fatalf("ExtractArchiveWithCustomRules 执行失败: %v", err)
	}
	_ = appliedRule

	// 6. 验证执行次数：即便原始 inner_stream.dat 残留，嵌套循环也只能执行 1 次，绝不能触发 depth 循环（执行 15 次）！
	runCountData, _ := os.ReadFile(counterFile)
	runCountStr := strings.TrimSpace(string(runCountData))
	if runCountStr != "1" {
		t.Fatalf("转换器脚本被重复执行了！预期执行 1 次，实际执行: %s 次 (死循环防重机制失效)", runCountStr)
	}

	// 7. 验证转换生成的文件被正确识别
	var foundOutput bool
	for _, f := range files {
		if strings.Contains(f.RelativePath, "output.txt") {
			foundOutput = true
		}
	}
	if !foundOutput {
		t.Fatalf("未能检索到转换器生成的 output.txt 文件！文件树: %+v", files)
	}

	// 8. 校验保留的二进制文件未污染文本统计
	if totalLines <= 0 {
		t.Fatalf("总行数统计异常: %d", totalLines)
	}
}

