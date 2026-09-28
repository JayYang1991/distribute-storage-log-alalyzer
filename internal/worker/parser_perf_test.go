package worker

import (
	"context"
	"os"
	"testing"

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
