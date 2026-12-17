package worker

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestPerfParser_CollapsedStack(t *testing.T) {
	sampleCollapsed := `swapper;start_kernel;cpu_startup_entry;default_idle 500
fio;sys_write;vfs_write;ext4_file_write;copy_user 300
fio;sys_write;vfs_write;ext4_file_write;generic_write_checks 100
ceph-osd;seastar::reactor::run;do_op 100
`
	tmpFile, err := os.CreateTemp("", "test_perf_collapsed_*.txt")
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	_, _ = tmpFile.WriteString(sampleCollapsed)
	_ = tmpFile.Close()

	parser := GetNativeParser("native:perf")
	if parser == nil {
		t.Fatalf("未找到已注册的 native:perf 原生引擎")
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_perf_default",
		Interpreter: "native:perf",
	}
	if !parser.Match(rule, tmpFile.Name()) {
		t.Errorf("parser.Match 应返回 true")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("解析折叠栈失败: %v", err)
	}

	if resp.ViewMode != "flamegraph" {
		t.Errorf("ViewMode = %s, expected flamegraph", resp.ViewMode)
	}
	if resp.Flamegraph == nil {
		t.Fatalf("Flamegraph 载荷为 nil")
	}

	if resp.Flamegraph.TotalSamples != 1000 {
		t.Errorf("TotalSamples = %d, expected 1000", resp.Flamegraph.TotalSamples)
	}

	if len(resp.Flamegraph.Processes) != 3 {
		t.Errorf("Processes 数量 = %d, expected 3 (ceph-osd, fio, swapper)", len(resp.Flamegraph.Processes))
	}

	// 验证根节点
	root := resp.Flamegraph.Root
	if root == nil || root.Name != "all" {
		t.Fatalf("Root 节点无效: %+v", root)
	}
	if root.Value != 1000 {
		t.Errorf("Root.Value = %d, expected 1000", root.Value)
	}

	// 验证 Top 热点函数
	if len(resp.Flamegraph.TopFunctions) == 0 {
		t.Errorf("TopFunctions 为空")
	}
	// default_idle 自身采样 500，应排第一
	top1 := resp.Flamegraph.TopFunctions[0]
	if top1.Name != "default_idle" || top1.SelfSamples != 500 {
		t.Errorf("Top 1 热点函数异常: %+v", top1)
	}
	if top1.SelfPercent != 50.0 {
		t.Errorf("Top 1 SelfPercent = %f, expected 50.0", top1.SelfPercent)
	}
}

func TestPerfParser_PerfScriptMultiline(t *testing.T) {
	sampleScript := `# Samples: 200 of event 'cycles:ppp'
#
swapper     0 [000] 12345.678901:   1000000 cpu-clock: 
        ffffffff81064560 native_safe_halt ([kernel.kallsyms])
        ffffffff8101e4a2 default_idle ([kernel.kallsyms])
        ffffffff810b79d8 cpu_startup_entry ([kernel.kallsyms])
        ffffffff81ef3115 start_kernel ([kernel.kallsyms])

fio  1234 12345.679100:   1000000 cpu-clock: 
        ffffffff81340120 copy_user_enhanced_fast_string ([kernel.kallsyms])
        ffffffff81210045 ext4_file_write_iter ([kernel.kallsyms])
        ffffffff811ce512 vfs_write ([kernel.kallsyms])
        ffffffff811ce788 sys_write ([kernel.kallsyms])
            7f1234567890 __write_nocancel (/lib64/libc-2.17.so)
`
	tmpFile, err := os.CreateTemp("", "test_perf_script_*.script")
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	_, _ = tmpFile.WriteString(sampleScript)
	_ = tmpFile.Close()

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("解析 perf script 多行失败: %v", err)
	}

	if resp.Flamegraph == nil {
		t.Fatalf("Flamegraph 载荷为 nil")
	}

	if resp.Flamegraph.TotalSamples != 2 {
		t.Errorf("TotalSamples = %d, expected 2", resp.Flamegraph.TotalSamples)
	}

	// 验证栈逆序反转:
	// perf script 中最下层的是 __write_nocancel (调用者)，顶层是 copy_user_enhanced_fast_string (叶子)
	// 火焰图中，fio 的子节点应为 __write_nocancel，深层叶子应为 copy_user_enhanced_fast_string
	fioNode := findChildByName(resp.Flamegraph.Root, "fio")
	if fioNode == nil {
		t.Fatalf("未找到 fio 进程根节点")
	}

	callerNode := findChildByName(fioNode, "__write_nocancel")
	if callerNode == nil {
		t.Fatalf("fio 的第一级调用者应为 __write_nocancel, 实际子节点: %+v", fioNode.Children)
	}

	// 模块名应被正确提取
	if callerNode.Module != "/lib64/libc-2.17.so" {
		t.Errorf("callerNode.Module = %s, expected /lib64/libc-2.17.so", callerNode.Module)
	}
}

func findChildByName(parent *model.FlameGraphNode, name string) *model.FlameGraphNode {
	if parent == nil {
		return nil
	}
	for _, ch := range parent.Children {
		if ch.Name == name {
			return ch
		}
	}
	return nil
}

func TestPerfParser_Match(t *testing.T) {
	parser := GetNativeParser("native:perf")
	if parser == nil {
		t.Fatalf("native:perf 未注册")
	}

	cases := []struct {
		rulePath string
		rule     *model.ChartScriptRule
		matched  bool
	}{
		{"/data/logs/perf.script", nil, true},
		{"/data/logs/app.perf", nil, true},
		{"/data/logs/perf_dump.txt", nil, true},
		{"/data/logs/cpu_stackcollapse.folded", nil, true},
		{"/data/logs/iostat.log", nil, false},
		{"/data/logs/custom.log", &model.ChartScriptRule{Interpreter: "native:perf"}, true},
		{"/data/logs/custom.log", &model.ChartScriptRule{ID: "chart_script_perf_default"}, true},
	}

	for _, c := range cases {
		res := parser.Match(c.rule, c.rulePath)
		if res != c.matched {
			t.Errorf("Match(%s) = %v, expected %v", c.rulePath, res, c.matched)
		}
	}
}

func TestPerfParser_CppAndSingleFrameCollapsed(t *testing.T) {
	// 第一行即为 C++ 符号，包含 :: 冒号，单帧 app 42，以及非法权重行
	sample := `app;ns::MyClass::handle_req 15
single_frame_app 42
bad_app_zero 0
bad_app_neg -5
bad_app_nan not_a_number
bad_app_overflow 99999999999999999999999999999999999999999
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "collapsed_edge.folded")
	if err := os.WriteFile(logPath, []byte(sample), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 样本总数应该只统计合法行：15 + 42 = 57，非法权重绝不能被伪造为 1！
	if resp.Flamegraph.TotalSamples != 57 {
		t.Errorf("TotalSamples expected 57, got %d", resp.Flamegraph.TotalSamples)
	}
	if len(resp.Flamegraph.Processes) != 2 {
		t.Errorf("expected 2 processes (app, single_frame_app), got %d (%v)", len(resp.Flamegraph.Processes), resp.Flamegraph.Processes)
	}
}

func TestPerfParser_DigitSymbolsAndMixedEvents(t *testing.T) {
	// 栈帧符号带有数字（如 func1234, address），确保缩进帧不被误认为 header
	// 同时混入 sched:sched_switch 事件，确保主事件 cpu-clock 不被混叠
	sample := `fio 1234 12345.679100: cpu-clock:
        ffffffff811ce788 func1234 ([kernel.kallsyms])
        ffffffff81210045 ext4_file_write_iter ([kernel.kallsyms])
            7f1234567890 0x12345678 (/lib64/libc.so)

fio 1234 12345.679200: sched:sched_switch:
        ffffffff811ce788 __schedule ([kernel.kallsyms])
        ffffffff81210045 schedule ([kernel.kallsyms])

fio 1234 12345.679300: cpu-clock:
        ffffffff811ce788 func1234 ([kernel.kallsyms])
        ffffffff81210045 ext4_file_write_iter ([kernel.kallsyms])
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "digit_and_mixed.script")
	if err := os.WriteFile(logPath, []byte(sample), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 混入的 sched:sched_switch 应被自动隔离，仅保留 2 个 cpu-clock 样本
	if resp.Flamegraph.TotalSamples != 2 {
		t.Errorf("TotalSamples expected 2 (sched_switch filtered), got %d", resp.Flamegraph.TotalSamples)
	}
	if !strings.Contains(resp.Description, "sched:sched_switch") {
		t.Errorf("Description expected to mention filtered mixed event, got: %s", resp.Description)
	}
}

func TestPerfParser_BinaryMockPerfProcess(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 创建假的 PERFILE2 文件
	binDataPath := filepath.Join(tmpDir, "perf.data")
	header := []byte("PERFILE2\x00\x00\x00\x00\x00\x00\x00\x00")
	if err := os.WriteFile(binDataPath, header, 0644); err != nil {
		t.Fatalf("write mock perf.data failed: %v", err)
	}

	// 2. 创建 mock perf 脚本 (成功输出)
	mockBinDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(mockBinDir, 0755); err != nil {
		t.Fatalf("mkdir mock bin failed: %v", err)
	}
	mockPerfScript := filepath.Join(mockBinDir, "perf")
	scriptContent := `#!/bin/sh
if [ "$MOCK_PERF_FAIL" = "1" ]; then
    echo "swapper 0 100: cpu-clock:"
    echo "    ffffffff81064560 default_idle"
    echo "fatal error in perf converter" >&2
    exit 1
fi
echo "swapper 0 100: cpu-clock:"
echo "    ffffffff81064560 default_idle"
echo "    ffffffff8101e4a2 native_safe_halt"
exit 0
`
	if err := os.WriteFile(mockPerfScript, []byte(scriptContent), 0755); err != nil {
		t.Fatalf("write mock perf failed: %v", err)
	}

	origPath := os.Getenv("PATH")
	os.Setenv("PATH", mockBinDir+":"+origPath)
	defer os.Setenv("PATH", origPath)

	parser := GetNativeParser("native:perf")

	// Case A: 正常执行 mock perf
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: binDataPath,
	})
	if err != nil {
		t.Fatalf("ParseStream with mock perf failed: %v", err)
	}
	if resp.Flamegraph.TotalSamples != 1 {
		t.Errorf("expected 1 sample, got %d", resp.Flamegraph.TotalSamples)
	}

	// Case B: mock perf 打印有效输出但退出码非 0 并输出 stderr
	os.Setenv("MOCK_PERF_FAIL", "1")
	defer os.Unsetenv("MOCK_PERF_FAIL")

	_, errFail := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: binDataPath,
	})
	if errFail == nil {
		t.Errorf("expected error when mock perf exits nonzero, got nil")
	} else if !strings.Contains(errFail.Error(), "fatal error in perf converter") {
		t.Errorf("expected stderr content in error message, got: %v", errFail)
	}

	// Case C: 预取消 context
	ctxCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, errCanceled := parser.ParseStream(ctxCanceled, NativeParseContext{
		TargetFilePath: binDataPath,
	})
	if errCanceled == nil {
		t.Errorf("expected error on canceled context, got nil")
	}

	// Case D: 子进程打印 >1MB 异常行后挂起 (sleep)，ParseStream 必须在短时间内立即杀死子进程并返回，绝不死锁或泄漏进程
	mockHangingScript := filepath.Join(mockBinDir, "perf")
	hangingContent := `#!/bin/sh
if [ "$MOCK_PERF_HANG" = "1" ]; then
    # 打印一条超过 1MB 的超长行触发 scanner 错误，然后挂起
    head -c 1200000 /dev/zero | tr '\0' 'A'
    echo ""
    sleep 30
    exit 0
fi
if [ "$MOCK_PERF_HUGE_STDERR" = "1" ]; then
    head -c 2000000 /dev/zero | tr '\0' 'E' >&2
    exit 1
fi
if [ "$MOCK_PERF_LOOP" = "1" ]; then
    while true; do
        echo "swapper 0 100: cpu-clock:"
        echo "    ffffffff81064560 default_idle"
        sleep 0.02
    done
    exit 0
fi
echo "swapper 0 100: cpu-clock:"
echo "    ffffffff81064560 default_idle"
exit 0
`
	if err := os.WriteFile(mockHangingScript, []byte(hangingContent), 0755); err != nil {
		t.Fatalf("write mock hanging script failed: %v", err)
	}

	os.Setenv("MOCK_PERF_HANG", "1")
	defer os.Unsetenv("MOCK_PERF_HANG")

	startT := time.Now()
	_, errHang := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: binDataPath,
	})
	elapsed := time.Since(startT)
	if errHang == nil {
		t.Errorf("expected scanner/parse error on >1MB line, got nil")
	}
	// 验证在 3 秒超时内立即终止并退出，绝不阻塞 30 秒
	if elapsed > 4*time.Second {
		t.Errorf("expected hanging child to be terminated immediately, took %v", elapsed)
	}
	os.Unsetenv("MOCK_PERF_HANG")

	// Case E: 巨量 stderr (2MB stderr 输出)，boundedBuffer 封顶截断并正常返回错误，杜绝内存膨胀
	os.Setenv("MOCK_PERF_HUGE_STDERR", "1")
	defer os.Unsetenv("MOCK_PERF_HUGE_STDERR")

	_, errHugeStderr := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: binDataPath,
	})
	if errHugeStderr == nil {
		t.Errorf("expected error on nonzero exit with huge stderr")
	} else if !strings.Contains(errHugeStderr.Error(), "perf script 执行失败") {
		t.Errorf("expected failure message, got: %v", errHugeStderr)
	}
	os.Unsetenv("MOCK_PERF_HUGE_STDERR")

	// Case F: 活跃主动取消 (Active cancellation)
	os.Setenv("MOCK_PERF_LOOP", "1")
	defer os.Unsetenv("MOCK_PERF_LOOP")

	ctxActive, cancelActive := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelActive()

	_, errActive := parser.ParseStream(ctxActive, NativeParseContext{
		TargetFilePath: binDataPath,
	})
	if errActive == nil {
		t.Errorf("expected error on active cancellation, got nil")
	} else if errActive != context.DeadlineExceeded && errActive != context.Canceled && !strings.Contains(errActive.Error(), "canceled") {
		t.Errorf("expected cancellation error, got: %v", errActive)
	}
	os.Unsetenv("MOCK_PERF_LOOP")
}

func TestPerfParser_FirstInvalidFoldedRowAndOverflow(t *testing.T) {
	tmpDir := t.TempDir()
	parser := GetNativeParser("native:perf")

	// 1. 分号折叠首行为无效权重: 0、负数、溢出、垃圾字符，随后是合法折叠行
	// 验证语法判定独立于正向权重，首行被安全过滤跳过，无幻影进程且总采样数严格精确
	foldedWithInvalidFirst := `junk;frame 0
junk;frame -5
junk;frame garbage
junk;frame 99999999999999999999999999999999999999999
app;leaf 5
app;leaf -1
app;other 10
`
	p1 := filepath.Join(tmpDir, "invalid_first.folded")
	if err := os.WriteFile(p1, []byte(foldedWithInvalidFirst), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	resp1, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: p1,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if resp1.Flamegraph.TotalSamples != 15 {
		t.Errorf("expected 15 total samples (5 + 10), got %d", resp1.Flamegraph.TotalSamples)
	}
	if len(resp1.Flamegraph.Processes) != 1 || resp1.Flamegraph.Processes[0] != "app" {
		t.Errorf("expected only 'app' process, got %v", resp1.Flamegraph.Processes)
	}

	// 2. 单帧折叠首行为无效权重: "app garbage" (无分号垃圾权重)、"app 0"、"app -5"、"app 溢出" 随后是 "app 5"
	// 验证在折叠格式未定前，单帧无效行决不遗留为 perf script 孤儿栈帧并在 EOF 刷出虚假样本
	singleFrameInvalidFirst := `app garbage
app 0
app -5
app 99999999999999999999999999999999999999999
app 5
`
	p2 := filepath.Join(tmpDir, "single_invalid_first.folded")
	if err := os.WriteFile(p2, []byte(singleFrameInvalidFirst), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	resp2, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: p2,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if resp2.Flamegraph.TotalSamples != 5 {
		t.Errorf("expected 5 total samples, got %d", resp2.Flamegraph.TotalSamples)
	}
	if len(resp2.Flamegraph.Processes) != 1 || resp2.Flamegraph.Processes[0] != "app" {
		t.Errorf("expected only 'app' process, got %v", resp2.Flamegraph.Processes)
	}

	// 3. perf script 模式前置孤儿非 Header 干扰行：
	// 在首个有效 Header 出现前的任意非 Header 噪声行必须被直接丢弃，严禁作为孤儿栈帧伪造 "all" 样本
	scriptOrphanJunk := `arbitrary non-header garbage preamble notice
another stray line before any header
         swapper     0 [000] 12345.678901:   1000000 cpu-clock:
        ffffffff81064560 default_idle ([kernel.kallsyms])
        ffffffff81ef3115 start_kernel ([kernel.kallsyms])
`
	pScript := filepath.Join(tmpDir, "script_orphan.script")
	if err := os.WriteFile(pScript, []byte(scriptOrphanJunk), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	respScript, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: pScript,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if respScript.Flamegraph.TotalSamples != 1 {
		t.Errorf("expected exactly 1 sample, got %d", respScript.Flamegraph.TotalSamples)
	}
	if len(respScript.Flamegraph.Processes) != 1 || respScript.Flamegraph.Processes[0] != "swapper" {
		t.Errorf("expected process 'swapper', got %v", respScript.Flamegraph.Processes)
	}

	// 4. int64 溢出测试：超大采样权重累加必须返回有意义的溢出错误，严禁静默截断饱和
	overflowContent := fmt.Sprintf("root;funcA %d\nroot;funcB %d\n", math.MaxInt64/2+100, math.MaxInt64/2+200)
	p3 := filepath.Join(tmpDir, "overflow.folded")
	if err := os.WriteFile(p3, []byte(overflowContent), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	_, errOverflow := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: p3,
	})
	if errOverflow == nil {
		t.Errorf("expected int64 overflow error, got nil")
	} else if !strings.Contains(errOverflow.Error(), "溢出") && !strings.Contains(errOverflow.Error(), "overflow") {
		t.Errorf("expected overflow error message, got: %v", errOverflow)
	}
}

func TestPerfParser_PaddedCommAndCppFrames(t *testing.T) {
	// 验证实际 perf script 格式中：
	// 1. comm 带有前导空格对齐 (如 9 空格 "         swapper     0 ...") 正确提取 swapper 作为进程名，绝不误判为 "all"
	// 2. 带数字的 C++ 栈帧和符号 (如 ns::Class1::method2(int), worker_thread_2) 绝不误判为 Header
	// 3. 无前导空格的普通 comm (如 "fio  1234 ...") 保持完全向后兼容
	sample := `         swapper     0 [000] 12345.678901:   1000000 cpu-clock:
        ffffffff81064560 default_idle ([kernel.kallsyms])
            7fff8a123456 ns::Class1::method2(int) (/lib64/libfoo.so)
            7fff8a123458 worker_thread_2 (app)

fio  1234 [001] 12345.679100:   1000000 cpu-clock:
        ffffffff811ce788 sys_write ([kernel.kallsyms])
            7f1234567890 __write_nocancel (/lib64/libc.so)
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "padded_comm_cpp.script")
	if err := os.WriteFile(logPath, []byte(sample), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Flamegraph == nil {
		t.Fatalf("Flamegraph payload is nil")
	}

	// 必须准确解析出 2 个样本
	if resp.Flamegraph.TotalSamples != 2 {
		t.Errorf("TotalSamples = %d, expected 2", resp.Flamegraph.TotalSamples)
	}

	// 进程列表必须是 swapper 与 fio，绝不能出现 "all" 伪造进程
	expectedProcs := map[string]bool{"swapper": false, "fio": false}
	for _, p := range resp.Flamegraph.Processes {
		if _, ok := expectedProcs[p]; ok {
			expectedProcs[p] = true
		} else {
			t.Errorf("unexpected process detected: %s", p)
		}
	}
	for p, found := range expectedProcs {
		if !found {
			t.Errorf("expected process %s not found in %v", p, resp.Flamegraph.Processes)
		}
	}

	// 验证 swapper 树结构：
	// root -> swapper -> worker_thread_2 -> ns::Class1::method2(int) -> default_idle
	swapperNode := findChildByName(resp.Flamegraph.Root, "swapper")
	if swapperNode == nil {
		t.Fatalf("swapper process root node not found under all")
	}
	workerNode := findChildByName(swapperNode, "worker_thread_2")
	if workerNode == nil {
		t.Fatalf("worker_thread_2 node not found under swapper: %+v", swapperNode.Children)
	}
	methodNode := findChildByName(workerNode, "ns::Class1::method2(int)")
	if methodNode == nil {
		t.Fatalf("ns::Class1::method2(int) node not found under worker_thread_2: %+v", workerNode.Children)
	}
	if methodNode.Module != "/lib64/libfoo.so" {
		t.Errorf("methodNode.Module = %s, expected /lib64/libfoo.so", methodNode.Module)
	}

	idleNode := findChildByName(methodNode, "default_idle")
	if idleNode == nil {
		t.Fatalf("default_idle node not found under methodNode: %+v", methodNode.Children)
	}

	// 验证 fio 树结构
	fioNode := findChildByName(resp.Flamegraph.Root, "fio")
	if fioNode == nil {
		t.Fatalf("fio process root node not found")
	}
	writeNode := findChildByName(fioNode, "__write_nocancel")
	if writeNode == nil {
		t.Fatalf("__write_nocancel not found under fio")
	}
}

func TestPerfParser_StreamingAccumulatorAndBudget(t *testing.T) {
	// 验证超小节点预算限制能正确触发保护错误，而不是静默丢弃或内存无界膨胀
	accSmall := newPerfAccumulator(5)
	var err error
	for i := 0; i < 10; i++ {
		frames := []frameItem{
			{name: "root"},
			{name: fmt.Sprintf("child_%d", i)},
		}
		if aErr := accSmall.AddSample(frames, 10); aErr != nil {
			err = aErr
			break
		}
	}
	if err == nil {
		t.Errorf("expected node budget exceeded error, got nil")
	} else if !strings.Contains(err.Error(), "安全预算上限") {
		t.Errorf("unexpected error: %v", err)
	}

	// 验证递归调用栈自身采样与总采样的准确性 (同一函数在同栈内出现多次)
	accRecursive := newPerfAccumulator(100)
	// a -> b -> a -> c
	recursiveFrames := []frameItem{
		{name: "a"},
		{name: "b"},
		{name: "a"},
		{name: "c"},
	}
	if err := accRecursive.AddSample(recursiveFrames, 100); err != nil {
		t.Fatalf("AddSample failed: %v", err)
	}
	resp, err := accRecursive.ToResponse("cpu-clock", nil)
	if err != nil {
		t.Fatalf("ToResponse failed: %v", err)
	}
	if resp.Flamegraph.TotalSamples != 100 {
		t.Errorf("TotalSamples = %d, expected 100", resp.Flamegraph.TotalSamples)
	}
	// 'a' 虽然在调用链路中出现 2 次，但在此单次采样中 total samples 应仅累计 1 次 (100)，self samples 为 0
	var hfA *model.FlameGraphHotFunc
	for i := range resp.Flamegraph.TopFunctions {
		if resp.Flamegraph.TopFunctions[i].Name == "a" {
			hfA = &resp.Flamegraph.TopFunctions[i]
			break
		}
	}
	if hfA == nil {
		t.Fatalf("hot function 'a' not found")
	}
	if hfA.TotalSamples != 100 {
		t.Errorf("function 'a' TotalSamples = %d, expected 100 (recursion de-duplicated)", hfA.TotalSamples)
	}
	if hfA.SelfSamples != 0 {
		t.Errorf("function 'a' SelfSamples = %d, expected 0", hfA.SelfSamples)
	}
}

// assertFlameNodeExactEqual 深度递归断言两个火焰图节点树完全字面一致
func assertFlameNodeExactEqual(t *testing.T, expected, actual *model.FlameGraphNode, path string) {
	t.Helper()
	if expected == nil && actual == nil {
		return
	}
	if expected == nil || actual == nil {
		t.Fatalf("[%s] node nil mismatch: expected=%v, actual=%v", path, expected != nil, actual != nil)
	}
	currPath := path + "/" + expected.Name
	if expected.Name != actual.Name {
		t.Fatalf("[%s] name mismatch: expected %s, got %s", currPath, expected.Name, actual.Name)
	}
	if expected.Value != actual.Value {
		t.Fatalf("[%s] value mismatch: expected %d, got %d", currPath, expected.Value, actual.Value)
	}
	if expected.Self != actual.Self {
		t.Fatalf("[%s] self mismatch: expected %d, got %d", currPath, expected.Self, actual.Self)
	}
	if expected.Module != actual.Module {
		t.Fatalf("[%s] module mismatch: expected %s, got %s", currPath, expected.Module, actual.Module)
	}
	if expected.Percent != actual.Percent {
		t.Fatalf("[%s] percent mismatch: expected %.2f, got %.2f", currPath, expected.Percent, actual.Percent)
	}
	if expected.SelfPercent != actual.SelfPercent {
		t.Fatalf("[%s] self percent mismatch: expected %.2f, got %.2f", currPath, expected.SelfPercent, actual.SelfPercent)
	}
	if len(expected.Children) != len(actual.Children) {
		t.Fatalf("[%s] children count mismatch: expected %d, got %d", currPath, len(expected.Children), len(actual.Children))
	}
	for i := range expected.Children {
		assertFlameNodeExactEqual(t, expected.Children[i], actual.Children[i], currPath)
	}
}

// TestPerfParser_ParallelParity_ForcedMultiChunk 验证单流顺序解析与强制多 Worker 并行分块解析在折叠栈与 script 格式下的绝对字面一致性
func TestPerfParser_ParallelParity_ForcedMultiChunk(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 折叠栈多行复杂样本 (含单帧、C++模板符号、递归调用、深层调用)
	var foldedBuf strings.Builder
	foldedBuf.WriteString("single_app 150\n")
	foldedBuf.WriteString("fio;sys_write;vfs_write;ext4_write;ext4_write 300\n")
	foldedBuf.WriteString("ceph-osd;std::__1::vector<int, std::__1::allocator<int> >::push_back;malloc 500\n")
	foldedBuf.WriteString("worker;task_run;process_item;subtask;leaf 250\n")
	foldedBuf.WriteString("fio;sys_read;vfs_read;do_sync_read 400\n")

	foldedFile := filepath.Join(tmpDir, "parity_test.folded")
	if err := os.WriteFile(foldedFile, []byte(foldedBuf.String()), 0644); err != nil {
		t.Fatal(err)
	}

	f1, _ := os.Open(foldedFile)
	seqRespFolded, err := parsePerfStream(context.Background(), f1)
	f1.Close()
	if err != nil {
		t.Fatalf("seq parsePerfStream folded failed: %v", err)
	}

	fi1, _ := os.Stat(foldedFile)
	parRespFolded, err := parsePerfFileParallelForced(context.Background(), foldedFile, fi1.Size(), 3)
	if err != nil {
		t.Fatalf("parallel parsePerfFileParallelForced folded failed: %v", err)
	}

	if seqRespFolded.TotalPoints != parRespFolded.TotalPoints {
		t.Fatalf("folded TotalPoints mismatch: seq=%d, par=%d", seqRespFolded.TotalPoints, parRespFolded.TotalPoints)
	}
	if seqRespFolded.Flamegraph.TotalSamples != parRespFolded.Flamegraph.TotalSamples {
		t.Fatalf("folded TotalSamples mismatch: seq=%d, par=%d", seqRespFolded.Flamegraph.TotalSamples, parRespFolded.Flamegraph.TotalSamples)
	}
	assertFlameNodeExactEqual(t, seqRespFolded.Flamegraph.Root, parRespFolded.Flamegraph.Root, "folded_root")

	// 2. perf script 多行样本 (含 padded headers, 栈直连无空行, 混合模块)
	var scriptBuf strings.Builder
	scriptBuf.WriteString("   fio  1234 [001] 100.001000: 1000 cpu-clock:\n")
	scriptBuf.WriteString("\tffffffff81001234 sys_write ([kernel.kallsyms])\n")
	scriptBuf.WriteString("\tffffffff81005678 vfs_write ([kernel.kallsyms])\n")
	scriptBuf.WriteString("\t7fff12345678 __libc_write (/lib64/libc.so.6)\n\n")

	// 样本 2 与样本 3 直连，中间故意无空行 (stackcrosscut withoutblanklines)
	scriptBuf.WriteString("storage-engine 5678 100.002000: cycles:\n")
	scriptBuf.WriteString("\tffffffff81009abc do_sync_write ([kernel.kallsyms])\n")
	scriptBuf.WriteString("\t7fff87654321 std::__1::string::append (/usr/lib/libstdc++.so.6)\n")
	scriptBuf.WriteString("fio  1234 [002] 100.003000: 2000 cpu-clock:\n")
	scriptBuf.WriteString("\tffffffff81001234 sys_write ([kernel.kallsyms])\n")
	scriptBuf.WriteString("\t7fff12345678 __libc_write (/lib64/libc.so.6)\n\n")

	scriptFile := filepath.Join(tmpDir, "parity_test.script")
	if err := os.WriteFile(scriptFile, []byte(scriptBuf.String()), 0644); err != nil {
		t.Fatal(err)
	}

	f2, _ := os.Open(scriptFile)
	seqRespScript, err := parsePerfStream(context.Background(), f2)
	f2.Close()
	if err != nil {
		t.Fatalf("seq parsePerfStream script failed: %v", err)
	}

	fi2, _ := os.Stat(scriptFile)
	parRespScript, err := parsePerfFileParallelForced(context.Background(), scriptFile, fi2.Size(), 2)
	if err != nil {
		t.Fatalf("parallel parsePerfFileParallelForced script failed: %v", err)
	}

	if seqRespScript.TotalPoints != parRespScript.TotalPoints {
		t.Fatalf("script TotalPoints mismatch: seq=%d, par=%d", seqRespScript.TotalPoints, parRespScript.TotalPoints)
	}
	if seqRespScript.Flamegraph.TotalSamples != parRespScript.Flamegraph.TotalSamples {
		t.Fatalf("script TotalSamples mismatch: seq=%d, par=%d", seqRespScript.Flamegraph.TotalSamples, parRespScript.Flamegraph.TotalSamples)
	}
	assertFlameNodeExactEqual(t, seqRespScript.Flamegraph.Root, parRespScript.Flamegraph.Root, "script_root")
}

// TestPerfParser_EdgeCasesAndStrictErrorGuards 验证 padded headers, C++ digits, 递归, 深度>64,
// 混合事件、首行非法权重、CRLF、EOF无LF、取消及超限熔断
func TestPerfParser_EdgeCasesAndStrictErrorGuards(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. CRLF 行结尾与 EOF 无换行
	crlfContent := "fio;write_op;leaf 100\r\nceph;read_op;leaf 200" // 末尾无 \n
	crlfFile := filepath.Join(tmpDir, "crlf_no_eof.folded")
	if err := os.WriteFile(crlfFile, []byte(crlfContent), 0644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(crlfFile)
	respCRLF, err := parsePerfFileParallelForced(context.Background(), crlfFile, fi.Size(), 2)
	if err != nil {
		t.Fatalf("parse CRLF with no EOF failed: %v", err)
	}
	if respCRLF.Flamegraph.TotalSamples != 300 {
		t.Fatalf("expected 300 total samples, got %d", respCRLF.Flamegraph.TotalSamples)
	}

	// 2. 超深调用栈 (深度 > 64，测试 80 层)
	var deepFrames []string
	for i := 0; i < 80; i++ {
		deepFrames = append(deepFrames, fmt.Sprintf("deep_func_%03d", i))
	}
	deepLine := strings.Join(deepFrames, ";") + " 50\n"
	deepFile := filepath.Join(tmpDir, "deep_stack.folded")
	if err := os.WriteFile(deepFile, []byte(deepLine), 0644); err != nil {
		t.Fatal(err)
	}
	fiDeep, _ := os.Stat(deepFile)
	respDeep, err := parsePerfFileParallelForced(context.Background(), deepFile, fiDeep.Size(), 2)
	if err != nil {
		t.Fatalf("parse deep stack > 64 failed: %v", err)
	}
	if respDeep.Flamegraph.MaxDepth != 80 {
		t.Fatalf("expected MaxDepth 80, got %d", respDeep.Flamegraph.MaxDepth)
	}

	// 3. 混合事件探测与过滤 (首块为主事件，次块为杂项事件)
	var mixedBuf strings.Builder
	mixedBuf.WriteString("fio 1234 [001] 10.0: cpu-clock:\n\tffffffff81001234 funcA ([kernel])\n\n")
	mixedBuf.WriteString("other 5678 [001] 10.1: page-faults:\n\tffffffff81005678 funcB ([kernel])\n\n")
	mixedBuf.WriteString("fio 1234 [001] 10.2: cpu-clock:\n\tffffffff81009abc funcC ([kernel])\n\n")
	mixedFile := filepath.Join(tmpDir, "mixed_events.script")
	if err := os.WriteFile(mixedFile, []byte(mixedBuf.String()), 0644); err != nil {
		t.Fatal(err)
	}
	fiMixed, _ := os.Stat(mixedFile)
	respMixed, err := parsePerfFileParallelForced(context.Background(), mixedFile, fiMixed.Size(), 2)
	if err != nil {
		t.Fatalf("parse mixed events failed: %v", err)
	}
	if respMixed.Flamegraph.TotalSamples != 2 {
		t.Fatalf("expected 2 valid samples for primary event cpu-clock, got %d", respMixed.Flamegraph.TotalSamples)
	}
	if !strings.Contains(respMixed.Description, "page-faults(1个样本)") {
		t.Fatalf("expected description to report ignored page-faults, got %s", respMixed.Description)
	}

	// 4. 首行非法权重与单帧折叠栈
	badFirstBuf := "corrupt_line_without_numbers\nsingle_app 123\n"
	badFile := filepath.Join(tmpDir, "bad_first_line.folded")
	if err := os.WriteFile(badFile, []byte(badFirstBuf), 0644); err != nil {
		t.Fatal(err)
	}
	fiBad, _ := os.Stat(badFile)
	respBad, err := parsePerfFileParallelForced(context.Background(), badFile, fiBad.Size(), 2)
	if err != nil {
		t.Fatalf("parse bad first line failed: %v", err)
	}
	if respBad.Flamegraph.TotalSamples != 123 {
		t.Fatalf("expected 123 samples, got %d", respBad.Flamegraph.TotalSamples)
	}

	// 5. Pre-cancel 与 In-progress Cancel
	preCtx, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	_, preErr := parsePerfFileParallelForced(preCtx, crlfFile, fi.Size(), 2)
	if preErr == nil || !errors.Is(preErr, context.Canceled) {
		t.Fatalf("expected context.Canceled for pre-cancelled parse, got %v", preErr)
	}

	// 6. 确定性平局排序校验 (两个具有相同 Value 的子节点与热点函数)
	tieContent := "app;beta_func 100\napp;alpha_func 100\n"
	tieFile := filepath.Join(tmpDir, "tie_ordering.folded")
	if err := os.WriteFile(tieFile, []byte(tieContent), 0644); err != nil {
		t.Fatal(err)
	}
	fiTie, _ := os.Stat(tieFile)
	respTie, err := parsePerfFileParallelForced(context.Background(), tieFile, fiTie.Size(), 2)
	if err != nil {
		t.Fatalf("parse tie ordering failed: %v", err)
	}
	appNode := findChildByName(respTie.Flamegraph.Root, "app")
	if appNode == nil || len(appNode.Children) != 2 {
		t.Fatalf("app node children count invalid")
	}
	// 平局时 alpha_func 应排在 beta_func 前面
	if appNode.Children[0].Name != "alpha_func" || appNode.Children[1].Name != "beta_func" {
		t.Fatalf("children tie order mismatch: [0]=%s, [1]=%s", appNode.Children[0].Name, appNode.Children[1].Name)
	}
}

// TestPerf_FindNextScriptHeader_LiteralOffsets 验证样本头对齐的全部极端边界场景：
// 跨 64KiB 边界、< 1MiB 长栈帧紧随 Header、CRLF 换行符、文件末尾无 LF、
// approx 恰好切在 Header 起始、> 1MiB 超长行不掩盖、以及强制多 Worker 与单流顺序解析的火焰图绝对字面一致性
func TestPerf_FindNextScriptHeader_LiteralOffsets(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 跨 64KiB 边界 Header
	// 构造：Header 1 在 offset 0，随后填充栈帧，使得 Header 2 起始偏移恰好在 65530 (跨越 65536 边界)
	crossFile := filepath.Join(tmpDir, "cross_64k.script")
	f1, err := os.Create(crossFile)
	if err != nil {
		t.Fatal(err)
	}
	h1 := "proc1 100 [000] 1.0: cycles:\n\tffff1000 func1\n"
	f1.WriteString(h1)
	curLen := int64(len(h1))
	targetOffset := int64(65530)
	padLine := "\tffff2000 frame_pad\n"
	for curLen+int64(len(padLine)) <= targetOffset-40 {
		f1.WriteString(padLine)
		curLen += int64(len(padLine))
	}
	remaining := targetOffset - curLen
	padHeader := "\tffff2000 "
	extraX := remaining - int64(len(padHeader)) - 1
	f1.WriteString(padHeader + strings.Repeat("x", int(extraX)) + "\n")
	actualH2Offset, _ := f1.Seek(0, io.SeekCurrent)
	if actualH2Offset != targetOffset {
		t.Fatalf("expected actual offset %d, got %d", targetOffset, actualH2Offset)
	}
	h2 := "target_proc 200 [000] 2.0: cycles:\n\tffff3000 func2\n"
	f1.WriteString(h2)
	fi1, _ := f1.Stat()

	// 测试 1a: startOffset 在 60000 处，寻找下一个 Header 必须精确返回 65530
	found1 := findNextScriptHeader(context.Background(), f1, 60000, fi1.Size())
	if found1 != 65530 {
		t.Fatalf("expected header offset 65530 across 64KiB boundary, got %d", found1)
	}

	// 测试 1b: cuts at header start: startOffset 恰好在 65530 (Header 起始)，必须直接返回 65530
	foundAtStart := findNextScriptHeader(context.Background(), f1, 65530, fi1.Size())
	if foundAtStart != 65530 {
		t.Fatalf("expected header offset 65530 when cut at header start, got %d", foundAtStart)
	}
	f1.Close()

	// 2. 长 < 1MiB 栈帧在 Header 之前
	longFrameFile := filepath.Join(tmpDir, "long_frame.script")
	f2, err := os.Create(longFrameFile)
	if err != nil {
		t.Fatal(err)
	}
	f2.WriteString("app 101 [000] 1.0: cycles:\n")
	// 写入一个 70,000 字节的超长符号栈帧 (< 1MiB, > 64KiB)
	longLine := "\tffff4000 " + strings.Repeat("s", 70000) + "\n"
	f2.WriteString(longLine)
	hLongTargetOffset, _ := f2.Seek(0, io.SeekCurrent)
	f2.WriteString("next_app 102 [000] 2.0: cycles:\n\tffff5000 next_func\n")
	fi2, _ := f2.Stat()

	// startOffset 在长栈帧之前，必须能正确消费长行并定位到 next_app 的精确起始偏移
	foundLong := findNextScriptHeader(context.Background(), f2, 10, fi2.Size())
	if foundLong != hLongTargetOffset {
		t.Fatalf("expected header offset %d after 70KiB long frame, got %d", hLongTargetOffset, foundLong)
	}
	f2.Close()

	// 3. CRLF 换行符与无末尾 LF (no final LF)
	crlfFile := filepath.Join(tmpDir, "crlf_nofinallf.script")
	f3, err := os.Create(crlfFile)
	if err != nil {
		t.Fatal(err)
	}
	f3.WriteString("procA 111 [000] 1.0: cycles:\r\n\tffff6000 funcA\r\n\r\n")
	hCrlfTargetOffset, _ := f3.Seek(0, io.SeekCurrent)
	// 第二个样本使用 CRLF，且文件末尾故意不加 \n
	f3.WriteString("procB 222 [000] 2.0: cycles:\r\n\tffff7000 funcB")
	fi3, _ := f3.Stat()

	foundCrlf := findNextScriptHeader(context.Background(), f3, 5, fi3.Size())
	if foundCrlf != hCrlfTargetOffset {
		t.Fatalf("expected header offset %d with CRLF, got %d", hCrlfTargetOffset, foundCrlf)
	}

	// cuts at header start with CRLF
	foundCrlfAtStart := findNextScriptHeader(context.Background(), f3, hCrlfTargetOffset, fi3.Size())
	if foundCrlfAtStart != hCrlfTargetOffset {
		t.Fatalf("expected header offset %d with CRLF at start, got %d", hCrlfTargetOffset, foundCrlfAtStart)
	}
	f3.Close()

	// 4. > 1MiB 超长异常行：绝不跨过超长行打 cut，必须返回 maxOffset 触发安全合并
	overlongFile := filepath.Join(tmpDir, "overlong.script")
	f4, err := os.Create(overlongFile)
	if err != nil {
		t.Fatal(err)
	}
	f4.WriteString("proc 100 [000] 1.0: cycles:\n")
	// 写入 1.1MiB 行
	f4.WriteString("\tffff8000 " + strings.Repeat("x", 1100000) + "\n")
	f4.WriteString("proc2 200 [000] 2.0: cycles:\n\tffff9000 func2\n")
	fi4, _ := f4.Stat()
	foundOverlong := findNextScriptHeader(context.Background(), f4, 10, fi4.Size())
	if foundOverlong != fi4.Size() {
		t.Fatalf("expected maxOffset %d on >1MiB overlong line to avoid masking error, got %d", fi4.Size(), foundOverlong)
	}
	f4.Close()

	// 5. 组合复杂文件：强制并行 (4 Workers) vs 单流顺序解析，断言火焰图完全字面一致
	parityFile := filepath.Join(tmpDir, "combined_parity.script")
	f5, err := os.Create(parityFile)
	if err != nil {
		t.Fatal(err)
	}
	// 样本 1
	f5.WriteString("app_srv 1001 [001] 100.0001: cycles:\n\tffff1000 net_rx\n\tffff2000 tcp_input\n\n")
	// 样本 2 (填充长行)
	f5.WriteString("app_srv 1001 [001] 100.0002: cycles:\n")
	f5.WriteString("\tffff3000 " + strings.Repeat("a", 30000) + "\n\n")
	// 样本 3 (CRLF)
	f5.WriteString("db_engine 2002 [002] 100.0003: cycles:\r\n\tffff4000 storage_write\r\n\tffff5000 disk_io\r\n\r\n")
	// 样本 4
	f5.WriteString("db_engine 2002 [002] 100.0004: cycles:\n\tffff6000 lock_wait\n\n")
	fi5, _ := f5.Stat()

	f5.Seek(0, io.SeekStart)
	seqResp, sErr := parsePerfStream(context.Background(), f5)
	if sErr != nil {
		t.Fatalf("seq parse failed: %v", sErr)
	}

	parResp, pErr := parsePerfFileParallelForced(context.Background(), parityFile, fi5.Size(), 4)
	if pErr != nil {
		t.Fatalf("forced parallel parse failed: %v", pErr)
	}

	if seqResp.Flamegraph.TotalSamples != parResp.Flamegraph.TotalSamples {
		t.Fatalf("total samples mismatch: seq=%d, par=%d", seqResp.Flamegraph.TotalSamples, parResp.Flamegraph.TotalSamples)
	}
	assertFlameNodeExactEqual(t, seqResp.Flamegraph.Root, parResp.Flamegraph.Root, "root")
	f5.Close()
}

// TestPerf_PreambleAndProbe_EdgeCases 验证超过 64KiB 的前导注释、单行 >64KiB 合法注释与折叠栈大首帧、
// 混合事件在 preamble 后的全局过滤，且同时覆盖 Stream 与 File 两种路径
func TestPerf_PreambleAndProbe_EdgeCases(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. > 64KiB 注释前导后的折叠栈 (验证不被误判为 script 模式导致记录丢弃)
	var foldedPreambleBuf strings.Builder
	for i := 0; i < 1200; i++ {
		foldedPreambleBuf.WriteString(fmt.Sprintf("# padded metadata comment line %04d %s\n", i, strings.Repeat("c", 60)))
	}
	// 此时前导注释超过 80KB (> 64KB)
	foldedPreambleBuf.WriteString("cluster_osd;read_op;io_wait 150\n")
	foldedPreambleBuf.WriteString("cluster_osd;write_op;journal_commit 350\n")
	foldedData := foldedPreambleBuf.String()

	// 1a. Stream 路径
	streamResp, err := parsePerfStream(context.Background(), strings.NewReader(foldedData))
	if err != nil {
		t.Fatalf("parsePerfStream folded with >64KB comments failed: %v", err)
	}
	if streamResp.Flamegraph.TotalSamples != 500 {
		t.Fatalf("expected 500 samples in stream folded, got %d", streamResp.Flamegraph.TotalSamples)
	}

	// 1b. File 路径
	fPath1 := filepath.Join(tmpDir, "folded_long_preamble.log")
	if err := os.WriteFile(fPath1, []byte(foldedData), 0644); err != nil {
		t.Fatal(err)
	}
	fi1, _ := os.Stat(fPath1)
	fileResp, err := parsePerfFileParallelForced(context.Background(), fPath1, fi1.Size(), 2)
	if err != nil {
		t.Fatalf("parsePerfFileParallel folded with >64KB comments failed: %v", err)
	}
	if fileResp.Flamegraph.TotalSamples != 500 {
		t.Fatalf("expected 500 samples in file folded, got %d", fileResp.Flamegraph.TotalSamples)
	}

	// 2. 单行 > 64KiB 允许的注释与折叠栈首帧大调用链 (< 1MiB)
	var singleLongBuf strings.Builder
	singleLongBuf.WriteString("# " + strings.Repeat("m", 72000) + "\n") // 72KB 单行注释
	// 70KB 大首帧折叠栈
	singleLongBuf.WriteString(strings.Repeat("deep_frame;", 1000) + "leaf_task 80\n")
	singleLongData := singleLongBuf.String()

	streamResp2, err := parsePerfStream(context.Background(), strings.NewReader(singleLongData))
	if err != nil {
		t.Fatalf("parsePerfStream single >64KB comment failed: %v", err)
	}
	if streamResp2.Flamegraph.TotalSamples != 80 {
		t.Fatalf("expected 80 samples, got %d", streamResp2.Flamegraph.TotalSamples)
	}

	fPath2 := filepath.Join(tmpDir, "single_long_comment.log")
	if err := os.WriteFile(fPath2, []byte(singleLongData), 0644); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(fPath2)
	fileResp2, err := parsePerfFileParallelForced(context.Background(), fPath2, fi2.Size(), 2)
	if err != nil {
		t.Fatalf("parsePerfFileParallel single >64KB comment failed: %v", err)
	}
	if fileResp2.Flamegraph.TotalSamples != 80 {
		t.Fatalf("expected 80 samples in file path, got %d", fileResp2.Flamegraph.TotalSamples)
	}

	// 3. > 64KiB 注释前导后的 perf script 格式
	var scriptPreambleBuf strings.Builder
	for i := 0; i < 1200; i++ {
		scriptPreambleBuf.WriteString(fmt.Sprintf("# script header comment line %04d %s\n", i, strings.Repeat("h", 60)))
	}
	scriptPreambleBuf.WriteString("daemon 333 [000] 1.0: cycles:\n\tffff1111 run_worker\n\n")
	scriptData := scriptPreambleBuf.String()

	streamResp3, err := parsePerfStream(context.Background(), strings.NewReader(scriptData))
	if err != nil {
		t.Fatalf("parsePerfStream script >64KB preamble failed: %v", err)
	}
	if streamResp3.Flamegraph.TotalSamples != 1 || streamResp3.Flamegraph.EventName != "cycles" {
		t.Fatalf("expected 1 sample cycles event, got samples=%d event=%s", streamResp3.Flamegraph.TotalSamples, streamResp3.Flamegraph.EventName)
	}

	// 4. mixed script with first primary after preamble: 验证所有 Worker 全局统一过滤主事件
	var mixedBuf strings.Builder
	for i := 0; i < 1200; i++ {
		mixedBuf.WriteString(fmt.Sprintf("# preamble %04d %s\n", i, strings.Repeat("p", 60)))
	}
	// 首个事件是 cycles
	mixedBuf.WriteString("worker 401 [001] 10.0: cycles:\n\tffff1000 step1\n\n")
	// 次个事件是 instructions (必须在各 Worker 中全局被忽略)
	mixedBuf.WriteString("worker 401 [001] 10.1: instructions:\n\tffff2000 step_other\n\n")
	// 第三个事件依然是 cycles
	mixedBuf.WriteString("worker 401 [001] 10.2: cycles:\n\tffff3000 step2\n\n")
	mixedData := mixedBuf.String()

	fPath4 := filepath.Join(tmpDir, "mixed_after_preamble.script")
	if err := os.WriteFile(fPath4, []byte(mixedData), 0644); err != nil {
		t.Fatal(err)
	}
	fi4, _ := os.Stat(fPath4)

	// forced 2 workers 并行解析
	parRespMixed, err := parsePerfFileParallelForced(context.Background(), fPath4, fi4.Size(), 2)
	if err != nil {
		t.Fatalf("parsePerfFileParallelForced mixed after preamble failed: %v", err)
	}
	if parRespMixed.Flamegraph.TotalSamples != 2 {
		t.Fatalf("expected exactly 2 cycles samples, got %d", parRespMixed.Flamegraph.TotalSamples)
	}
	if parRespMixed.Flamegraph.EventName != "cycles" {
		t.Fatalf("expected primary event 'cycles', got %s", parRespMixed.Flamegraph.EventName)
	}
	if !strings.Contains(parRespMixed.Description, "instructions(1个样本)") {
		t.Fatalf("expected ignored instructions in description, got %s", parRespMixed.Description)
	}

	// stream 路径解析
	streamRespMixed, err := parsePerfStream(context.Background(), strings.NewReader(mixedData))
	if err != nil {
		t.Fatalf("parsePerfStream mixed after preamble failed: %v", err)
	}
	if streamRespMixed.Flamegraph.TotalSamples != 2 {
		t.Fatalf("expected stream to match 2 cycles samples, got %d", streamRespMixed.Flamegraph.TotalSamples)
	}
}

type syntheticPerfAttrSpec struct {
	EventType  uint32
	Config     uint64
	SampleType uint64
	Name       string
	ID         uint64
}

func pad8(b []byte) []byte {
	rem := len(b) % 8
	if rem == 0 {
		return b
	}
	return append(b, make([]byte, 8-rem)...)
}

func makePerfRecord(recType uint32, misc uint16, payload []byte) []byte {
	aligned := pad8(payload)
	rec := make([]byte, 8+len(aligned))
	binary.LittleEndian.PutUint32(rec[0:4], recType)
	binary.LittleEndian.PutUint16(rec[4:6], misc)
	binary.LittleEndian.PutUint16(rec[6:8], uint16(len(rec)))
	copy(rec[8:], aligned)
	return rec
}

func makePerfCommRecord(pid, tid uint32, comm string) []byte {
	p := make([]byte, 8+len(comm)+1)
	binary.LittleEndian.PutUint32(p[0:4], pid)
	binary.LittleEndian.PutUint32(p[4:8], tid)
	copy(p[8:], comm)
	return makePerfRecord(perfRecordComm, 0, p)
}

func makePerfForkRecord(pid, ppid, tid, ptid uint32) []byte {
	p := make([]byte, 24)
	binary.LittleEndian.PutUint32(p[0:4], pid)
	binary.LittleEndian.PutUint32(p[4:8], ppid)
	binary.LittleEndian.PutUint32(p[8:12], tid)
	binary.LittleEndian.PutUint32(p[12:16], ptid)
	binary.LittleEndian.PutUint64(p[16:24], 1000)
	return makePerfRecord(perfRecordFork, 0, p)
}

func makePerfMmap2Record(pid, tid uint32, misc uint16, addr, length uint64, filename string) []byte {
	p := make([]byte, 64+len(filename)+1)
	binary.LittleEndian.PutUint32(p[0:4], pid)
	binary.LittleEndian.PutUint32(p[4:8], tid)
	binary.LittleEndian.PutUint64(p[8:16], addr)
	binary.LittleEndian.PutUint64(p[16:24], length)
	binary.LittleEndian.PutUint64(p[24:32], 0)
	binary.LittleEndian.PutUint32(p[56:60], 5) // PROT_READ|PROT_EXEC
	copy(p[64:], filename)
	return makePerfRecord(perfRecordMmap2, misc, p)
}

func makePerfSampleRecord(misc uint16, st uint64, ip uint64, pid, tid uint32, id uint64, callchain []uint64) []byte {
	var buf []byte
	appendU64 := func(v uint64) {
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], v)
		buf = append(buf, b[:]...)
	}
	appendU32Pair := func(a, b uint32) {
		var x [8]byte
		binary.LittleEndian.PutUint32(x[0:4], a)
		binary.LittleEndian.PutUint32(x[4:8], b)
		buf = append(buf, x[:]...)
	}
	if st&perfSampleBitIdentifier != 0 {
		appendU64(id)
	}
	if st&perfSampleBitIP != 0 {
		appendU64(ip)
	}
	if st&perfSampleBitTID != 0 {
		appendU32Pair(pid, tid)
	}
	if st&perfSampleBitTime != 0 {
		appendU64(123456789)
	}
	if st&perfSampleBitAddr != 0 {
		appendU64(0)
	}
	if st&perfSampleBitID != 0 {
		appendU64(id)
	}
	if st&perfSampleBitStreamID != 0 {
		appendU64(id)
	}
	if st&perfSampleBitCPU != 0 {
		appendU32Pair(0, 0)
	}
	if st&perfSampleBitPeriod != 0 {
		appendU64(1000000)
	}
	if st&perfSampleBitCallchain != 0 {
		appendU64(uint64(len(callchain)))
		for _, c := range callchain {
			appendU64(c)
		}
	}
	return makePerfRecord(perfRecordSample, misc, buf)
}

func buildSyntheticPerfData(t *testing.T, attrs []syntheticPerfAttrSpec, records [][]byte) []byte {
	t.Helper()
	const attrStructSize = 128
	const attrEntrySize = attrStructSize + 16

	// 1. 构造 attrs 的 ids 段
	idsStart := uint64(perfHeaderMinSize)
	idsPayload := make([]byte, len(attrs)*8)
	for i, a := range attrs {
		binary.LittleEndian.PutUint64(idsPayload[i*8:(i+1)*8], a.ID)
	}

	// 2. 构造 attrs 段
	attrsStart := idsStart + uint64(len(idsPayload))
	attrsPayload := make([]byte, len(attrs)*attrEntrySize)
	for i, a := range attrs {
		entry := attrsPayload[i*attrEntrySize : (i+1)*attrEntrySize]
		binary.LittleEndian.PutUint32(entry[0:4], a.EventType)
		binary.LittleEndian.PutUint32(entry[4:8], attrStructSize)
		binary.LittleEndian.PutUint64(entry[8:16], a.Config)
		binary.LittleEndian.PutUint64(entry[24:32], a.SampleType)
		binary.LittleEndian.PutUint64(entry[40:48], perfAttrFlagSampleIDAll)
		binary.LittleEndian.PutUint64(entry[attrStructSize:attrStructSize+8], idsStart+uint64(i*8))
		binary.LittleEndian.PutUint64(entry[attrStructSize+8:attrStructSize+16], 8)
	}

	// 3. 构造 data 段
	dataStart := attrsStart + uint64(len(attrsPayload))
	var dataPayload []byte
	for _, rec := range records {
		dataPayload = append(dataPayload, rec...)
	}

	// 4. 构造 HEADER_EVENT_DESC feature 段
	featTableStart := dataStart + uint64(len(dataPayload))
	eventDescStart := featTableStart + 16
	var eventDesc []byte
	var tmp8 [8]byte
	binary.LittleEndian.PutUint32(tmp8[0:4], uint32(len(attrs)))
	binary.LittleEndian.PutUint32(tmp8[4:8], attrStructSize)
	eventDesc = append(eventDesc, tmp8[:8]...)
	for i, a := range attrs {
		attrBytes := attrsPayload[i*attrEntrySize : i*attrEntrySize+attrStructSize]
		eventDesc = append(eventDesc, attrBytes...)
		nameBytes := append([]byte(a.Name), 0)
		binary.LittleEndian.PutUint32(tmp8[0:4], 1)
		binary.LittleEndian.PutUint32(tmp8[4:8], uint32(len(nameBytes)))
		eventDesc = append(eventDesc, tmp8[:8]...)
		eventDesc = append(eventDesc, nameBytes...)
		binary.LittleEndian.PutUint64(tmp8[:8], a.ID)
		eventDesc = append(eventDesc, tmp8[:8]...)
	}

	featTable := make([]byte, 16)
	binary.LittleEndian.PutUint64(featTable[0:8], eventDescStart)
	binary.LittleEndian.PutUint64(featTable[8:16], uint64(len(eventDesc)))

	// 5. 组装头部
	hdr := make([]byte, perfHeaderMinSize)
	copy(hdr[0:8], "PERFILE2")
	binary.LittleEndian.PutUint64(hdr[8:16], perfHeaderMinSize)
	binary.LittleEndian.PutUint64(hdr[16:24], attrEntrySize)
	binary.LittleEndian.PutUint64(hdr[24:32], attrsStart)
	binary.LittleEndian.PutUint64(hdr[32:40], uint64(len(attrsPayload)))
	binary.LittleEndian.PutUint64(hdr[40:48], dataStart)
	binary.LittleEndian.PutUint64(hdr[48:56], uint64(len(dataPayload)))
	binary.LittleEndian.PutUint64(hdr[72:80], uint64(1)<<perfHeaderFeatEventDesc)

	out := make([]byte, 0, int(eventDescStart)+len(eventDesc))
	out = append(out, hdr...)
	out = append(out, idsPayload...)
	out = append(out, attrsPayload...)
	out = append(out, dataPayload...)
	out = append(out, featTable...)
	out = append(out, eventDesc...)
	return out
}

func TestPerfParser_BinaryPERFILE2_NoHostSymbolContaminationAndTopModules(t *testing.T) {
	tmpDir := t.TempDir()
	// 故意清空 PATH 确保完全不依赖宿主机的 perf 命令
	origPath := os.Getenv("PATH")
	os.Setenv("PATH", tmpDir)
	defer os.Setenv("PATH", origPath)

	sampleType := uint64(perfSampleBitIdentifier | perfSampleBitIP | perfSampleBitTID | perfSampleBitCallchain)
	attrs := []syntheticPerfAttrSpec{
		{EventType: 1, Config: 0, SampleType: sampleType, Name: "cpu-clock", ID: 101},
		{EventType: 0, Config: 1, SampleType: sampleType, Name: "instructions", ID: 202},
	}

	var recs [][]byte
	// 模拟手机生产环境进程与内存映射（含同名异路径与 APK 内嵌 SO）
	recs = append(recs, makePerfCommRecord(2001, 2001, "cameraserver"))
	recs = append(recs, makePerfMmap2Record(2001, 2001, perfMiscCPUModeUser, 0x7000100000, 0x100000, "/system/bin/cameraserver"))
	recs = append(recs, makePerfMmap2Record(2001, 2001, perfMiscCPUModeUser, 0x7100000000, 0x200000, "/vendor/lib64/libcamx.so"))
	recs = append(recs, makePerfMmap2Record(2001, 2001, perfMiscCPUModeUser, 0x7200000000, 0x100000, "/system/lib64/libc.so"))
	recs = append(recs, makePerfMmap2Record(2001, 2001, perfMiscCPUModeKernel, 0xffffffc010000000, 0x200000, "[kernel.kallsyms]"))

	// 样本 1~3: cameraserver -> libcamx.so (连续两帧同模块应折叠) -> 叶子 libcamx.so
	for i := 0; i < 3; i++ {
		recs = append(recs, makePerfSampleRecord(perfMiscCPUModeUser, sampleType, 0x7100050000, 2001, 2001, 101, []uint64{
			perfContextUser,
			0x7100050000, // leaf in libcamx.so
			0x7100020000, // caller also in libcamx.so (连续同模块应折叠)
			0x7000110000, // root caller in cameraserver
		}))
	}
	// 样本 4: cameraserver -> libcamx.so -> [kernel]
	recs = append(recs, makePerfSampleRecord(perfMiscCPUModeKernel, sampleType, 0xffffffc010010000, 2001, 2001, 101, []uint64{
		perfContextKernel,
		0xffffffc010010000, // leaf in kernel
		perfContextUser,
		0x7100040000,
		0x7000110000,
	}))
	// 样本 5: fork 子进程继承父进程 MMAP，调用 base.apk!librender.so
	recs = append(recs, makePerfForkRecord(2002, 2001, 2002, 2001))
	recs = append(recs, makePerfCommRecord(2002, 2002, "surfaceflinger"))
	recs = append(recs, makePerfMmap2Record(2002, 2002, perfMiscCPUModeUser, 0x7300000000, 0x100000, "/data/app/com.demo/base.apk!librender.so"))
	recs = append(recs, makePerfSampleRecord(perfMiscCPUModeUser, sampleType, 0x7300012340, 2002, 2002, 101, []uint64{
		perfContextUser,
		0x7300012340,
		0x7200020000, // inherited /system/lib64/libc.so from parent
	}))
	// 混入的次要事件 instructions (应被主事件隔离过滤)
	recs = append(recs, makePerfSampleRecord(perfMiscCPUModeUser, sampleType, 0x7200020000, 2002, 2002, 202, []uint64{
		perfContextUser,
		0x7200020000,
	}))

	perfPath := filepath.Join(tmpDir, "mobile_prod_perf.data")
	if err := os.WriteFile(perfPath, buildSyntheticPerfData(t, attrs, recs), 0644); err != nil {
		t.Fatalf("write synthetic perf.data failed: %v", err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: perfPath})
	if err != nil {
		t.Fatalf("ParseStream failed on binary PERFILE2 without host perf CLI: %v", err)
	}

	fg := resp.Flamegraph
	if fg == nil || fg.TotalSamples != 5 {
		t.Fatalf("expected 5 cpu-clock samples, got %+v", fg)
	}
	if fg.EventName != "cpu-clock" {
		t.Fatalf("expected event cpu-clock, got %q", fg.EventName)
	}
	if fg.SymbolMode != "dso_only" {
		t.Fatalf("expected SymbolMode dso_only, got %q", fg.SymbolMode)
	}
	if fg.SymbolNotice == "" {
		t.Fatalf("expected non-empty SymbolNotice")
	}
	if len(fg.TopModules) < 3 {
		t.Fatalf("expected at least 3 TopModules, got %+v", fg.TopModules)
	}
	// libcamx.so 自身采样 3 (60%)，总采样 4 (80%)，应稳居 Top 1
	topMod := fg.TopModules[0]
	if topMod.FullPath != "/vendor/lib64/libcamx.so" || topMod.Module != "libcamx.so" || topMod.Category != "so" {
		t.Fatalf("unexpected Top 1 module: %+v", topMod)
	}
	if topMod.SelfSamples != 3 || topMod.TotalSamples != 4 || topMod.SelfPercent != 60.0 || topMod.TotalPercent != 80.0 {
		t.Fatalf("unexpected Top 1 module counts: %+v", topMod)
	}
	if len(topMod.TopProcesses) == 0 || topMod.TopProcesses[0] != "cameraserver" {
		t.Fatalf("expected TopProcesses to include cameraserver, got %+v", topMod.TopProcesses)
	}

	// 验证连续同模块帧折叠：cameraserver -> cameraserver -> libcamx.so (单层) -> [kernel]
	camProc := findChildByName(fg.Root, "cameraserver")
	if camProc == nil {
		t.Fatalf("missing cameraserver process root")
	}
	camBin := findChildByName(camProc, "cameraserver")
	if camBin == nil || camBin.Module != "/system/bin/cameraserver" {
		t.Fatalf("expected /system/bin/cameraserver frame, got %+v", camProc.Children)
	}
	camxNode := findChildByName(camBin, "libcamx.so")
	if camxNode == nil || camxNode.Self != 3 || camxNode.Value != 4 {
		t.Fatalf("expected folded libcamx.so node with value=4 self=3, got %+v", camxNode)
	}
	if findChildByName(camxNode, "libcamx.so") != nil {
		t.Fatalf("consecutive unresolved libcamx.so frames must be folded, but found nested duplicate")
	}

	// 验证 APK 内嵌 SO 名称提取与 fork 继承 MMAP
	sfProc := findChildByName(fg.Root, "surfaceflinger")
	if sfProc == nil {
		t.Fatalf("missing surfaceflinger process root")
	}
	libcNode := findChildByName(sfProc, "libc.so")
	if libcNode == nil {
		t.Fatalf("expected forked surfaceflinger to resolve parent libc.so mmap, children: %+v", sfProc.Children)
	}
	renderNode := findChildByName(libcNode, "base.apk!librender.so")
	if renderNode == nil || renderNode.Self != 1 {
		t.Fatalf("expected base.apk!librender.so leaf, got %+v", libcNode.Children)
	}
}

func TestPerfParser_BinaryPERFILE2_LeafIPWithoutCallchain(t *testing.T) {
	tmpDir := t.TempDir()
	sampleType := uint64(perfSampleBitIP | perfSampleBitTID)
	attrs := []syntheticPerfAttrSpec{
		{EventType: 0, Config: 0, SampleType: sampleType, Name: "cycles", ID: 1},
	}
	recs := [][]byte{
		makePerfCommRecord(3001, 3001, "mediaserver"),
		makePerfMmap2Record(3001, 3001, perfMiscCPUModeUser, 0x6000000000, 0x50000, "/vendor/lib64/libaudiohal.so"),
		makePerfSampleRecord(perfMiscCPUModeUser, sampleType, 0x6000012340, 3001, 3001, 1, nil),
		makePerfSampleRecord(perfMiscCPUModeUser, sampleType, 0x6000012380, 3001, 3001, 1, nil),
	}

	perfPath := filepath.Join(tmpDir, "leaf_only_perf.data")
	if err := os.WriteFile(perfPath, buildSyntheticPerfData(t, attrs, recs), 0644); err != nil {
		t.Fatal(err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: perfPath})
	if err != nil {
		t.Fatalf("ParseStream leaf-IP only failed: %v", err)
	}
	if resp.Flamegraph.TotalSamples != 2 || len(resp.Flamegraph.TopModules) != 1 {
		t.Fatalf("unexpected leaf-IP result: %+v", resp.Flamegraph)
	}
	if resp.Flamegraph.TopModules[0].FullPath != "/vendor/lib64/libaudiohal.so" || resp.Flamegraph.TopModules[0].SelfPercent != 100.0 {
		t.Fatalf("unexpected top module: %+v", resp.Flamegraph.TopModules[0])
	}
}

func TestPerfParser_PerfScript_UnresolvedUnknownAndHexFramesCollapsed(t *testing.T) {
	// 验证无符号 perf.script：[unknown] / 双段格式 / 裸地址 / (deleted) 均保留归因且连续同模块折叠
	// 同时验证同一文件内存在 /vendor/lib64/libc.so 与 /system/lib64/libc.so 时不会串模块
	script := `cameraserver 2001 100.000: cycles:
        7f1234567890 [unknown] (/vendor/lib64/libcamx.so (deleted))
        7f1234567000 (/vendor/lib64/libcamx.so (deleted))
        7f1234001000 0x7f1234001000 (/vendor/lib64/libc.so)
        7f1200001000 (/system/bin/cameraserver)

surfaceflinger 2002 100.001: cycles:
        7f8800001000 [unknown] (/system/lib64/libc.so)
        7f8800002000 [unknown] ([unknown])
`
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "unresolved.script")
	if err := os.WriteFile(path, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)

	seqResp, err := parsePerfStream(context.Background(), strings.NewReader(script))
	if err != nil {
		t.Fatalf("parsePerfStream failed: %v", err)
	}
	parResp, err := parsePerfFileParallelForced(context.Background(), path, fi.Size(), 2)
	if err != nil {
		t.Fatalf("parsePerfFileParallelForced failed: %v", err)
	}

	assertFlameNodeExactEqual(t, seqResp.Flamegraph.Root, parResp.Flamegraph.Root, "unresolved_root")

	if seqResp.Flamegraph.TotalSamples != 2 {
		t.Fatalf("expected 2 samples (no [unknown] drops), got %d", seqResp.Flamegraph.TotalSamples)
	}
	if seqResp.Flamegraph.SymbolMode != "dso_only" {
		t.Fatalf("expected SymbolMode dso_only, got %q", seqResp.Flamegraph.SymbolMode)
	}
	// 验证 /vendor/lib64/libc.so 与 /system/lib64/libc.so 分开统计
	seenMods := map[string]model.FlameGraphHotModule{}
	for _, m := range seqResp.Flamegraph.TopModules {
		seenMods[m.FullPath] = m
	}
	if _, ok := seenMods["/vendor/lib64/libc.so"]; !ok {
		t.Fatalf("expected /vendor/lib64/libc.so in TopModules, got %+v", seqResp.Flamegraph.TopModules)
	}
	if _, ok := seenMods["/system/lib64/libc.so"]; !ok {
		t.Fatalf("expected /system/lib64/libc.so in TopModules, got %+v", seqResp.Flamegraph.TopModules)
	}
	if m, ok := seenMods["/vendor/lib64/libcamx.so"]; !ok || m.SelfSamples != 1 || m.TotalSamples != 1 {
		t.Fatalf("expected /vendor/lib64/libcamx.so self=1 total=1, got %+v", m)
	}
}

func TestPerfParser_BinaryFallbackPerfCLI_StrictIsolationArgs(t *testing.T) {
	tmpDir := t.TempDir()
	binDataPath := filepath.Join(tmpDir, "stub_perf.data")
	// 短桩触发 errPerfBinaryFallback，回退到受沙箱隔离的 perf script
	if err := os.WriteFile(binDataPath, []byte("PERFILE2\x00\x00\x00\x00\x00\x00\x00\x00"), 0644); err != nil {
		t.Fatal(err)
	}

	argsRecordPath := filepath.Join(tmpDir, "captured_args.txt")
	mockBinDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(mockBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	mockPerf := filepath.Join(mockBinDir, "perf")
	script := fmt.Sprintf(`#!/bin/sh
printf "ARGS:%%s\nBUILDID:%%s\n" "$*" "$PERF_BUILDID_DIR" > %q
echo "cameraserver 2001 100.0: cycles:"
echo "    7f100000 host_wrong_symbol (/vendor/lib64/libcamx.so)"
exit 0
`, argsRecordPath)
	if err := os.WriteFile(mockPerf, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	origPath := os.Getenv("PATH")
	os.Setenv("PATH", mockBinDir+":"+origPath)
	defer os.Setenv("PATH", origPath)

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: binDataPath})
	if err != nil {
		t.Fatalf("ParseStream fallback failed: %v", err)
	}

	capturedBytes, err := os.ReadFile(argsRecordPath)
	if err != nil {
		t.Fatalf("failed to read captured args: %v", err)
	}
	captured := string(capturedBytes)
	if !strings.Contains(captured, "--symfs") || !strings.Contains(captured, "--kallsyms") || !strings.Contains(captured, "BUILDID:") || strings.Contains(captured, "BUILDID:\n") {
		t.Fatalf("expected strict isolation args (--symfs, --kallsyms, PERF_BUILDID_DIR), got:\n%s", captured)
	}
	if resp.Flamegraph.SymbolMode != "dso_only" {
		t.Fatalf("expected dso_only mode on fallback binary parse, got %q", resp.Flamegraph.SymbolMode)
	}
	// forceDSOFromBinary 应忽略宿主机可能误解析出的符号名，归一化为模块名 libcamx.so
	if len(resp.Flamegraph.TopModules) == 0 || resp.Flamegraph.TopModules[0].Module != "libcamx.so" {
		t.Fatalf("expected libcamx.so in TopModules, got %+v", resp.Flamegraph.TopModules)
	}
	if len(resp.Flamegraph.TopFunctions) == 0 || resp.Flamegraph.TopFunctions[0].Name != "libcamx.so" {
		t.Fatalf("expected forced DSO normalization to replace host_wrong_symbol with libcamx.so, got %+v", resp.Flamegraph.TopFunctions)
	}
}

func TestQueryPerfHotspots_IncludesTopModulesAndSymbolMode(t *testing.T) {
	tmpDir := t.TempDir()
	perfPath := filepath.Join(tmpDir, "app.perf")
	content := `surfaceflinger 500 1.0: cycles:
        7f100000 [unknown] (/vendor/lib64/libhwcomposer.so)
        7f200000 [unknown] (/system/bin/surfaceflinger)
`
	if err := os.WriteFile(perfPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	res, err := QueryPerfHotspots(tmpDir, []string{"app.perf"}, "app.perf", 10, "self", "")
	if err != nil {
		t.Fatalf("QueryPerfHotspots failed: %v", err)
	}
	if res.SymbolMode != "dso_only" || res.SymbolNotice == "" {
		t.Fatalf("expected dso_only SymbolMode and SymbolNotice, got mode=%q notice=%q", res.SymbolMode, res.SymbolNotice)
	}
	if len(res.TopModules) != 2 || res.TopModules[0].Module != "libhwcomposer.so" {
		t.Fatalf("expected TopModules led by libhwcomposer.so, got %+v", res.TopModules)
	}
}
