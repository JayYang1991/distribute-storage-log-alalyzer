package worker

import (
	"context"
	"fmt"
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
