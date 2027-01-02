package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestJavaScript_SyntaxAndIntegrity 深度校验前端所有内嵌 JavaScript 脚本的语法与变量作用域完整性
func TestJavaScript_SyntaxAndIntegrity(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过静态 JavaScript 语法深度体检")
		return
	}

	// 定位 tools/js_linter/check_js.js
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("无法获取当前工作目录: %v", err)
	}

	// 向上查找仓库根目录中的 tools/js_linter/check_js.js
	rootDir := wd
	for i := 0; i < 4; i++ {
		if _, err := os.Stat(filepath.Join(rootDir, "tools", "js_linter", "check_js.js")); err == nil {
			break
		}
		rootDir = filepath.Dir(rootDir)
	}

	linterScript := filepath.Join(rootDir, "tools", "js_linter", "check_js.js")
	if _, err := os.Stat(linterScript); err != nil {
		t.Fatalf("未找到 JS 静态体检脚本: %s", linterScript)
	}

	// 执行严格模式语法与未定义变量扫描
	cmd := exec.Command(nodePath, linterScript, "--strict")
	cmd.Dir = rootDir
	out, err := cmd.CombinedOutput()
	outputStr := string(out)

	if err != nil {
		t.Fatalf("❌ 前端 JavaScript 静态校验失败 (SyntaxError 或 ReferenceError):\n%s", outputStr)
	}

	t.Logf("✔ 前端 JavaScript 脚本语法与作用域体检 100%% 通过:\n%s", outputStr)
}

// TestJavaScript_NegativeMutationSensitivity 负向测试：故意构造错误 JS 样本，确保体检工具 100% 能够灵敏阻断
func TestJavaScript_NegativeMutationSensitivity(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过负向敏锐度测试")
		return
	}

	wd, _ := os.Getwd()
	rootDir := wd
	for i := 0; i < 4; i++ {
		if _, err := os.Stat(filepath.Join(rootDir, "tools", "js_linter", "check_js.js")); err == nil {
			break
		}
		rootDir = filepath.Dir(rootDir)
	}
	linterScript := filepath.Join(rootDir, "tools", "js_linter", "check_js.js")

	tmpDir := t.TempDir()

	// 样本 1: 语法错误 (漏掉括号)
	badSyntaxFile := filepath.Join(tmpDir, "bad_syntax.js")
	if err := os.WriteFile(badSyntaxFile, []byte("function broken(a { return a + 1; }"), 0644); err != nil {
		t.Fatalf("写入测试样本失败: %v", err)
	}

	cmd1 := exec.Command(nodePath, linterScript, badSyntaxFile)
	out1, err1 := cmd1.CombinedOutput()
	if err1 == nil {
		t.Errorf("负向测试失败: 语法错误文件应该被拦截，但返回了 success:\n%s", string(out1))
	} else if !strings.Contains(string(out1), "语法错误") && !strings.Contains(string(out1), "SyntaxError") {
		t.Errorf("负向测试异常: 未能准确识别 SyntaxError: %s", string(out1))
	} else {
		t.Logf("✔ 负向测试 1 通过: 语法错误被成功拦截")
	}

	// 样本 2: 作用域未声明变量直接读取 (复现 btnHeatmap 未声明问题)
	badRefFile := filepath.Join(tmpDir, "bad_ref.js")
	refContent := `function render() {
  const isOk = true;
  if (btnHeatmap) {
    console.log("hello");
  }
}`
	if err := os.WriteFile(badRefFile, []byte(refContent), 0644); err != nil {
		t.Fatalf("写入测试样本失败: %v", err)
	}

	cmd2 := exec.Command(nodePath, linterScript, "--strict", badRefFile)
	out2, err2 := cmd2.CombinedOutput()
	if err2 == nil {
		t.Errorf("负向测试失败: 未定义变量应该在 strict 模式下被拦截，但返回了 success:\n%s", string(out2))
	} else if !strings.Contains(string(out2), "未定义变量错误") && !strings.Contains(string(out2), "btnHeatmap") {
		t.Errorf("负向测试异常: 未能准确捕获未声明变量 btnHeatmap: %s", string(out2))
	} else {
		t.Logf("✔ 负向测试 2 通过: 未定义变量 (ReferenceError) 在严格模式下被成功拦截")
	}
}

func TestJavaScript_ChartPatternCompatibility(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_chart_patterns.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("chart pattern regression: %v\n%s", err, output)
	}
}

// TestJavaScript_ChartMultiDeviceSearch 看护 CPU 热力图、磁盘热力图与时序折线图的多设备/多CPU及范围检索能力
func TestJavaScript_ChartMultiDeviceSearch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_chart_multi_device_search.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("chart multi device search regression: %v\n%s", err, output)
	}
	t.Logf("✔ CPU 热力图与时序图表多设备/多核心检索看护用例 100%% 通过:\n%s", string(output))
}

func TestJavaScript_AIConfigInheritance(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_ai_config_inheritance.js")
	if output, err := exec.Command(node, script).CombinedOutput(); err != nil {
		t.Fatalf("AI configuration inheritance: %v\n%s", err, output)
	}
}

func TestJavaScript_MultiAgentAdmin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	for _, name := range []string{"test_multi_agent_admin.js", "test_ai_design_workbench.js", "test_skill_management_upgrade.js", "test_skill_ui_ux_polish.js", "test_expert_skill_creation.js"} {
		script := filepath.Join("..", "..", "tools", "js_tests", name)
		if output, err := exec.Command(node, script).CombinedOutput(); err != nil {
			t.Fatalf("multi-agent configuration %s: %v\n%s", name, err, output)
		}
	}
}

// TestJavaScript_ModelRuntimeGroupLoadBalancing 看护多模型分组与客户端分组负载均衡的前端读写与回填
func TestJavaScript_ModelRuntimeGroupLoadBalancing(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_model_runtime_group.js")
	if output, err := exec.Command(node, script).CombinedOutput(); err != nil {
		t.Fatalf("model & runtime group frontend test failed: %v\n%s", err, output)
	}
}

// TestJavaScript_ExecutorLoadBalancing 看护宿主机执行工具去重聚合与组负载均衡解耦
func TestJavaScript_ExecutorLoadBalancing(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_executor_load_balancing.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("executor load balancing frontend test failed: %v\n%s", err, output)
	}
	t.Logf("✔ 宿主机执行工具去重聚合与组负载均衡看护用例 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ReActPolicyUI 看护前端 ReAct 策略全局回填、预设模板切换与 Agent 角色专属覆盖
func TestJavaScript_ReActPolicyUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_react_policy_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("ReAct policy frontend test failed: %v\n%s", err, output)
	}
	t.Logf("✔ 前端 ReAct 策略与参数配置看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ReportPolicyUI 看护全局报告输出与提示词规范配置界面、预设、预览与局部覆写字段
func TestJavaScript_ReportPolicyUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_report_policy_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("Report policy frontend test failed: %v\n%s", err, output)
	}
	t.Logf("✔ 前端报告输出规范配置看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ArchiveChatMediaUI 看护归档群聊截图弹窗、manifest 拉取与 XSS 转义
func TestJavaScript_ArchiveChatMediaUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_archive_chat_media_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("Archive chat media UI test failed: %v\n%s", err, output)
	}
	t.Logf("✔ 归档群聊截图前端看护测试通过:\n%s", string(output))
}

// TestJavaScript_ReportDeliveryUI 看护专职报告员预设、全局/小队报告投递配置、时间线与沙箱预览
func TestJavaScript_ReportDeliveryUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_report_delivery_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("Report delivery UI test failed: %v\n%s", err, output)
	}
	t.Logf("✔ 专职报告员与投递 UI 看护测试通过:\n%s", string(output))
}

// TestJavaScript_ChatGatewayUI 看护 IM 聊天网关管理界面配置、脱敏回显、管理员权限与环境变量覆盖提示
func TestJavaScript_ChatGatewayUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_chat_gateway_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("Chat Gateway frontend test failed: %v\n%s", err, output)
	}
	t.Logf("✔ IM 聊天网关界面配置看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ChartGroupAdjustGuards 看护前端 PUMP 分组微调保存 (undefined split 防御) 与 0ms 纯前端瞬切
func TestJavaScript_ChartGroupAdjustGuards(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过前端图表看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_chart_group_adjust_guards.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 前端图表分组与微调看护用例失败: %v\n%s", err, output)
	}
	t.Logf("✔ 前端图表分组与微调看护用例 100%% 通过:\n%s", string(output))
}

// TestJavaScript_FlameSwitchPerf 看护 perf 火焰图/冰柱模式切换零 DOM 重构、原地坐标位移与事件委托防卡顿
func TestJavaScript_FlameSwitchPerf(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过火焰图切换看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_flame_switch_perf.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 火焰图/冰柱模式切换看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 火焰图/冰柱模式切换看护测试通过:\n%s", string(output))
}

// TestJavaScript_FlameDSOMode 看护无符号 DSO 模式火焰图提示条、Top 模块速览、高亮筛选与稳定着色
func TestJavaScript_FlameDSOMode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过火焰图 DSO 模式看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_flame_dso_mode.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 火焰图 DSO 模式看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 火焰图 DSO 模式看护测试通过:\n%s", string(output))
}

// TestJavaScript_FileTreeLargePerf 看护 3w+ 文件目录树虚拟滚动、O(N) 零克隆搜索、防抖与诊断文件下拉限流
func TestJavaScript_FileTreeLargePerf(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过大目录树搜索性能看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_file_tree_large_perf.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 大目录树搜索性能看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 大目录树搜索性能看护测试通过:\n%s", string(output))
}

// TestJavaScript_SearchFileGroupedView 看护全包检索两级文件分组预览、命中文件导航与单文件内独立翻页
func TestJavaScript_SearchFileGroupedView(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过全包检索文件分组视图看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_file_grouped_view.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全包检索文件分组视图看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全包检索文件分组视图看护测试通过:\n%s", string(output))
}

// TestJavaScript_SearchFocusFileScrollWindow 看护“只看此文件”聚焦模式的下拉自动加载与双向 DOM 滑动窗口限流
func TestJavaScript_SearchFocusFileScrollWindow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("本地环境未安装 Node.js，跳过单文件聚焦滚动窗口看护测试")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_focus_file_scroll_window.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 单文件聚焦滚动自动加载与 DOM 滑动窗口看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 单文件聚焦滚动自动加载与 DOM 滑动窗口看护测试通过:\n%s", string(output))
}

func TestJavaScript_SquadDiscussion(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	for _, name := range []string{"test_squad_discussion.js", "test_squad_archive.js", "test_squad_console_clarity.js", "test_global_squad_tasks.js", "test_diagnosis_task_permissions.js", "test_configuration_permissions.js", "test_ui_permission_visibility.js", "test_ai_center_squad_and_bindings_layout.js", "test_agent_workbench_share.js", "test_squad_task_duration.js", "test_modal_scroll_and_download_responsive.js", "test_runtime_tags_and_groups.js", "test_zoom_responsive_layout.js", "test_squad_init_and_create_guard.js", "test_squad_run_status_pills.js"} {
		script := filepath.Join("..", "..", "tools", "js_tests", name)
		if output, err := exec.Command(node, script).CombinedOutput(); err != nil {
			t.Fatalf("squad interactions %s: %v\n%s", name, err, output)
		}
	}
}

// TestJavaScript_ZoomResponsiveLayout 校验高分屏缩放与窄视口下页面无截断、表单降维、工作台滚动保护
func TestJavaScript_ZoomResponsiveLayout(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_zoom_responsive_layout.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 浏览器缩放与响应式无截断看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 浏览器缩放与响应式无截断看护测试通过:\n%s", string(output))
}

// TestJavaScript_CSVChineseAndTreePath 看护前端 CSV 中文解析、BOM 剥离及目录树中文路径
func TestJavaScript_CSVChineseAndTreePath(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_csv_chinese_and_tree_path.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 前端 CSV 中文解析与目录树看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ 前端 CSV 中文解析与目录树看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_AgentModalMentalModel 看护 Agent 弹窗心智模型重构、执行底座解耦、三档推理大脑选择与调度拓扑透视
func TestJavaScript_AgentModalMentalModel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_agent_modal_mental_model.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Agent 弹窗心智模型前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Agent 弹窗心智模型前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_RuntimeCardOverflowProtection 看护 Agent 执行环境卡片弹性收缩与防超长溢出遮挡
func TestJavaScript_RuntimeCardOverflowProtection(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_runtime_card_overflow_protection.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Agent 执行环境卡片布局防溢出遮挡看护失败: %v\n%s", err, output)
	}
	t.Logf("✔ Agent 执行环境卡片布局防溢出遮挡看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_RuntimeStorageUI 看护 Agent 执行环境任务存储与磁盘容量前端界面与交互
func TestJavaScript_RuntimeStorageUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_runtime_storage_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Agent 执行环境任务存储与磁盘容量前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Agent 执行环境任务存储与磁盘容量前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadDiagnosisUISRERedesign 看护 AI 小队诊断界面 SRE 专家工作台重构：终审交付报告置顶、验收准则折叠后置、阶段 Issue 直达详细报告
func TestJavaScript_SquadDiagnosisUISRERedesign(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_diagnosis_ui_sre_redesign.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 小队诊断界面 SRE 重构前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 小队诊断界面 SRE 重构前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadReportViewAndConsoleJourney 看护 AI 诊断交付报告三态直达视图、队长多轮业务推进历程与执行尝试/重试解耦
func TestJavaScript_SquadReportViewAndConsoleJourney(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_report_view_and_console_journey.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 诊断交付报告直达与多轮控制台历程看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 诊断交付报告直达与多轮控制台历程看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadReportAdaptiveReader 看护 AI 小队诊断报告沉浸式自适应阅读器、消除固定尺寸与嵌套滚动、TOC 大纲与全屏多档缩放
func TestJavaScript_SquadReportAdaptiveReader(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_report_adaptive_reader.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 诊断报告沉浸自适应阅读器前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 诊断报告沉浸自适应阅读器前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_NonblockingDialogs 看护全局非阻塞模态框替换原生阻塞弹窗、排障文本全保真与人工核验契约
func TestJavaScript_NonblockingDialogs(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_nonblocking_dialogs.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全局非阻塞模态框与高保真排障弹窗看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全局非阻塞模态框与高保真排障弹窗看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_LaptopTableAdaptive 看护仪表盘与日志包列表笔记本小屏全保真自适应流排版、0水平滚动与12项字段零丢失
func TestJavaScript_LaptopTableAdaptive(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_laptop_table_adaptive.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 笔记本自适应与全保真表格渲染前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 笔记本自适应与全保真表格渲染前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ProgressiveDisclosureTables 看护渐进式呈现与多维自适应抽屉表格架构（骨干列精简、视口优先级隐藏与行内展开抽屉深读）
func TestJavaScript_ProgressiveDisclosureTables(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_progressive_disclosure_tables.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 渐进式呈现与多维自适应抽屉表格看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 渐进式呈现与多维自适应抽屉表格看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ReportScrollAndTOCNavigation 看护诊断交付报告全屏查阅模式下纵向平滑滚动贯通、双栏自适应拉伸、TOC精准跳转与视图切换
func TestJavaScript_ReportScrollAndTOCNavigation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_report_scroll_and_toc_navigation.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 诊断报告滚动与TOC精准跳转看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 诊断报告滚动与TOC精准跳转看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_LogDownloadBudgetUI 看护日志物化与预下载配额治理界面DOM完整性、回填、预设模板切换与跨字段约束校验
func TestJavaScript_LogDownloadBudgetUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_log_download_budget_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志下载配额治理界面看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志下载配额治理界面看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadArchiveTagDisplay 看护 AI 小队任务与全项目 AI 诊断关联归档日志标签优先显示逻辑
func TestJavaScript_SquadArchiveTagDisplay(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_archive_tag_display.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 小队任务与 AI 诊断归档日志标签优先看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 小队任务与 AI 诊断归档日志标签优先看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ArchiveDiagnosisIsolation 看护 Agent 协同工作台多 Agent 诊断报告与任务列表按日志包归档强隔离
func TestJavaScript_ArchiveDiagnosisIsolation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_archive_diagnosis_isolation.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Agent 协同工作台归档强隔离看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Agent 协同工作台归档强隔离看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadTimeWindowUIEvolution 看护小队任务时间窗口交互演进（实时推导联动、高级折叠与手动微调）
func TestJavaScript_SquadTimeWindowUIEvolution(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_time_window_ui_evolution.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 小队任务时间窗口交互演进看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 小队任务时间窗口交互演进看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadInterventionCockpit 看护 SRE 实时指挥舱交互（干预队长下轮分配、直接人工插单与阶段命令纠偏）
func TestJavaScript_SquadInterventionCockpit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_intervention_cockpit.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ SRE 实时指挥舱前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ SRE 实时指挥舱前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_EmbeddingTEI 看护 Embedding 模型分片上传与 TEI CPU 部署界面逻辑
func TestJavaScript_EmbeddingTEI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_embedding_tei.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Embedding TEI 前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Embedding TEI 前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_RecentArchivesOrder 看护概览仪表盘“最近上传的系统日志”按上传时间倒序取最新 5 条
func TestJavaScript_RecentArchivesOrder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_recent_archives_order.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 最近上传日志排序前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 最近上传日志排序前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_AllArchivesOrder 看护“日志包管理列表”默认按上传时间降序排列及列头时间排序准确性
func TestJavaScript_AllArchivesOrder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_all_archives_order.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志包管理列表排序前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志包管理列表排序前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_LogKBUI 看护组件映射 LogKB 知识库管理与小队 Stage 0 预检索 UI 交互逻辑
func TestJavaScript_LogKBUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_logkb_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ LogKB 前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ LogKB 前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchContextLinesPagination 看护全包检索上下文展开为“无”(0) 时自动翻页与时段联动保持 0 行
func TestJavaScript_SearchContextLinesPagination(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_context_lines_pagination.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全包检索上下文展开翻页前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全包检索上下文展开翻页前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerDefaultSearchView 看护打开浏览日志时不默认打开文件，初始仅展示全局检索界面
func TestJavaScript_ViewerDefaultSearchView(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_default_search_view.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 浏览日志默认展示全局检索界面前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 浏览日志默认展示全局检索界面前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchCascadeAndTooltip 看护多关键词 && 级联过滤高亮与关键词旁悬停说明图标
func TestJavaScript_SearchCascadeAndTooltip(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_cascade_and_tooltip.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多关键词级联过滤与说明图标前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多关键词级联过滤与说明图标前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ShareGuestViewAndDownload 看护分享链接免登录查看日志与下载原压缩包行为
func TestJavaScript_ShareGuestViewAndDownload(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_share_guest_view_and_download.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 分享链接免登录查看与下载前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 分享链接免登录查看与下载前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchCompactGroupedView 看护全局检索按文件分组、默认紧凑单行模式强制上下文为无及自适应上下文块视图
func TestJavaScript_SearchCompactGroupedView(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_compact_grouped_view.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全局检索紧凑分组视图前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全局检索紧凑分组视图前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchResetOnArchiveSwitch 看护切换日志包进入文件浏览时不残留上一次全包检索结果
func TestJavaScript_SearchResetOnArchiveSwitch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_reset_on_archive_switch.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 切换日志包清理检索残留前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 切换日志包清理检索残留前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerUXBatch1 看护日志浏览栏结构整理、侧边栏调宽、过滤状态条与快捷键分层响应
func TestJavaScript_ViewerUXBatch1(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_ux_batch1.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志浏览界面 Batch 1 优化看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志浏览界面 Batch 1 优化看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerUXBatch2 看护悬浮导航胶囊、ERROR 跳转、时间点跳转与粘性行号
func TestJavaScript_ViewerUXBatch2(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_ux_batch2.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志浏览界面 Batch 2 优化看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志浏览界面 Batch 2 优化看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerUXBatch3 看护过滤模式原位上下文展开、单行 JSON 格式化与 Shift+点击多行连选复制
func TestJavaScript_ViewerUXBatch3(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_ux_batch3.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志浏览界面 Batch 3 优化看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志浏览界面 Batch 3 优化看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerUXBatch4 看护日志浏览界面左右双栏分屏对比与同步滚动
func TestJavaScript_ViewerUXBatch4(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_ux_batch4.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 日志浏览界面 Batch 4 优化看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 日志浏览界面 Batch 4 优化看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ArchiveAppendUI 看护归档追加合并弹窗、版本与合并历史渲染行为
func TestJavaScript_ArchiveAppendUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_archive_append_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 归档追加合并前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 归档追加合并前端看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ThemeSystemPhase1 看护多套配色方案、防闪烁与系统主题联动
func TestJavaScript_ThemeSystemPhase1(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_theme_system_phase1.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多套配色方案 Phase 1 看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多套配色方案 Phase 1 看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ThemeTokensPhase2 看护 CSS 与 HTML 去硬编码深色值及日志高亮语义化变量
func TestJavaScript_ThemeTokensPhase2(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_theme_tokens_phase2.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多套配色方案 Phase 2 去硬编码看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多套配色方案 Phase 2 去硬编码看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ThemeChartsPhase3 看护 Canvas 图表动态主题感知与重绘联动
func TestJavaScript_ThemeChartsPhase3(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_theme_charts_phase3.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多套配色方案 Phase 3 图表联动看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多套配色方案 Phase 3 图表联动看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ThemePolishPhase4 看护主题精修：滚动条、Markdown、JS 模板与色板选择器
func TestJavaScript_ThemePolishPhase4(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_theme_polish_phase4.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多套配色方案精修看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多套配色方案精修看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchCompactLayoutMentalModel 看护全包检索单行紧凑命令栏、独立滚动与可折叠直方图布局
func TestJavaScript_SearchCompactLayoutMentalModel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_compact_layout_mental_model.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全包检索紧凑布局与心智模型看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全包检索紧凑布局与心智模型看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerSingleFileCascadeSearch 看护单文件全文件检索多关键词级联过滤、高亮与帮助说明
func TestJavaScript_ViewerSingleFileCascadeSearch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_single_file_cascade_search.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 单文件级联检索与帮助说明看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 单文件级联检索与帮助说明看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadKanbanLayoutAndIssueDesc 看护小队任务看板自适应宽度、全高空间利用与任务描述展开
func TestJavaScript_SquadKanbanLayoutAndIssueDesc(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_kanban_layout_and_issue_desc.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 小队任务看板自适应布局与描述看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 小队任务看板自适应布局与描述看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ExecutorConfigPollTimeoutAndSync 看护执行器配置热更新 2 分钟轮询、哈希兜底与状态刷新
func TestJavaScript_ExecutorConfigPollTimeoutAndSync(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_executor_config_poll_timeout_and_sync.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 执行器配置热更新轮询与超时看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 执行器配置热更新轮询与超时看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadUIMentalModel 看护小队任务双视图切换、交互式 KPI、阶段进度、防抖刷新、工作台 Master-Detail 与单步纠偏
func TestJavaScript_SquadUIMentalModel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_ui_mental_model.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 小队任务界面心智模型优化看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 小队任务界面心智模型优化看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_SquadDirectDispatch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_direct_dispatch.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 小队专家直达免验收前端看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 小队专家直达免验收前端看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_RuntimeExecutorDrawer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "runtime_executor_drawer_test.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 运行环境执行器配置抽屉看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 运行环境执行器配置抽屉看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_RuntimeExecutorTestUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "runtime_executor_test_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 单个执行器在线测试界面看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 单个执行器在线测试界面看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_SkillAutoBuildUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_skill_auto_build_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Skill 自动生成并打包上传界面看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Skill 自动生成并打包上传界面看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_RuntimeUpgradeLogsModal(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "runtime_upgrade_logs_test.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 执行器升级日志弹窗看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 执行器升级日志弹窗看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadWorkbenchP0P1Redesign 看护 AI 小队协调工作台 P0+P1 重构（紧凑 App Shell、视图分离、统一指令栏向上浮层与右侧上下文抽屉）
func TestJavaScript_SquadWorkbenchP0P1Redesign(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_workbench_p0_p1_redesign.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 小队协调工作台 P0+P1 重构看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 小队协调工作台 P0+P1 重构看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SquadWorkbenchUXEnhancements 看护 AI 协同工作台交互与空间体验增强（可拖拽分栏、看板全宽、时间预设、快捷键与成员定位）
func TestJavaScript_SquadWorkbenchUXEnhancements(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_workbench_ux_enhancements.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 协同工作台 UX 增强看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 协同工作台 UX 增强看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_VersionRulesUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_version_rules_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 软件版本识别规则 UI 看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 软件版本识别规则 UI 看护测试 100%% 通过:\n%s", string(output))
}

func TestJavaScript_SoloMultiTurnUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_solo_multiturn_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 独立专家多轮对话 UI 看护测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 独立专家多轮对话 UI 看护测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerTrueTail 看护单文件查看器真实文件尾部跳转、顶部哨兵提示与返回跳前位置交互
func TestJavaScript_ViewerTrueTail(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_true_tail.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 单文件真实尾部导航回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 单文件真实尾部导航回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_ViewerLevelFilterAll 看护单文件查看器点击 ERROR 后切回 ALL 恢复全部日志显示
func TestJavaScript_ViewerLevelFilterAll(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_viewer_level_filter_all.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 单文件日志级别过滤切回 ALL 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 单文件日志级别过滤切回 ALL 回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SearchAndViewerLoadingRecovery 看护全包检索单文件展开更多与单文件查看器异常恢复/并发防串行
func TestJavaScript_SearchAndViewerLoadingRecovery(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_search_and_viewer_loading_recovery.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 检索加载更多与文件查看器加载恢复回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 检索加载更多与文件查看器加载恢复回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_MulticaHubBehavior 看护 Autopilots、Inbox、阻塞澄清问答、用量分析与可见性配置前端行为
func TestJavaScript_MulticaHubBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_multica_hub.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Multica Hub 前端行为回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Multica Hub 前端行为回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_CommandExecutorConfig 看护 command 执行器扩展配置抽屉视图、草稿回填与补丁差异校验
func TestJavaScript_CommandExecutorConfig(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_command_executor_config.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ command 执行器扩展配置前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ command 执行器扩展配置前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_MulticaArchitectParity 看护离线 Mermaid 图表/灯箱、MCP 接入中心与 A2A 治理 UI
func TestJavaScript_MulticaArchitectParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_multica_architect_parity.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Multica 架构补齐前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Multica 架构补齐前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_UIMentalModelPolish 看护导航分组、待确认状态、可视化 MCP 构建器、渐进式执行器抽屉与 MCP 闭环引导
func TestJavaScript_UIMentalModelPolish(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_ui_mental_model_polish.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ UI 心智模型优化前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ UI 心智模型优化前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_UIMentalModelRound2 看护全局命令面板、归档页列表优先折叠上传、规则流水线分组、AI 三支柱、仪表盘下钻与差分模式卡片
func TestJavaScript_UIMentalModelRound2(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_ui_mental_model_round2.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ Round 2 UI 心智模型优化前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ Round 2 UI 心智模型优化前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SchedulingAnalyticsUI 看护调度可观测性 KPI 指标渲染
func TestJavaScript_SchedulingAnalyticsUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_scheduling_analytics_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 调度可观测性前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 调度可观测性前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SchedulingPolicyUI 看护小队智能调度策略开关、并发护栏与全局巡检配额表单读写
func TestJavaScript_SchedulingPolicyUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_scheduling_policy_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 小队智能调度策略前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 小队智能调度策略前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_QueueDrilldownAndHandoffFold 看护排队明细下钻面板与小队中间交接阶段折叠交互
func TestJavaScript_QueueDrilldownAndHandoffFold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_queue_drilldown_and_handoff_fold.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 排队明细下钻与阶段折叠前端回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 排队明细下钻与阶段折叠前端回归测试 100%% 通过:\n%s", string(output))
}

// TestJavaScript_SandboxImagesUI 看护离线沙箱镜像管理 UI 面板与 cluster.js 方法绑定
func TestJavaScript_SandboxImagesUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_sandbox_images_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 离线沙箱镜像 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 离线沙箱镜像 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_TimingBreakdownAndConcurrencyUI 看护端到端五段耗时可视化、排队态、429 提示、2 MiB 日志留存及并发治理配置 UI
func TestJavaScript_TimingBreakdownAndConcurrencyUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_timing_breakdown_and_concurrency_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 五段耗时与并发治理 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 五段耗时与并发治理 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_TaskArtifactsUI 看护任务生成文件产物卡片、文件作用说明、免登录分享下载链接与指标胶囊 UI
func TestJavaScript_TaskArtifactsUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_task_artifacts_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 任务生成文件 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 任务生成文件 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_SystemLogsUI 看护系统日志中心一级菜单、权限守卫、KPI 与执行器流式工作台
func TestJavaScript_SystemLogsUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_system_logs_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 系统日志中心 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 系统日志中心 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_SquadDispatchConfigUI 看护 AI 小队分工矩阵、分发策略、路由规则、蓝图 DAG、预览与单次覆盖 UI
func TestJavaScript_SquadDispatchConfigUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_squad_dispatch_config_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ AI 小队分工与分发配置 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ AI 小队分工与分发配置 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_RecentUIMentalModelAudit 看护近期改动的心智模型一致性优化（产物前置、抽屉定位、小队规则/蓝图交互、日志中心非阻塞与状态同步）
func TestJavaScript_RecentUIMentalModelAudit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_recent_ui_mental_model_audit.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 近期 UI 心智模型审计回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 近期 UI 心智模型审计回归测试通过:\n%s", string(output))
}

// TestJavaScript_ShareWorkbench 看护无痕/分享访客模式下独立专家工作台分享链接直达与竞态守卫
func TestJavaScript_ShareWorkbench(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_share_workbench.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 独立工作台分享链接回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 独立工作台分享链接回归测试通过:\n%s", string(output))
}

// TestJavaScript_ChatGatewayGroupArchiveUI 看护群单包追加模式与私聊标签策略配置 UI
func TestJavaScript_ChatGatewayGroupArchiveUI(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_chat_gateway_group_archive_ui.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 群单包追加与私聊标签策略 UI 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 群单包追加与私聊标签策略 UI 回归测试通过:\n%s", string(output))
}

// TestJavaScript_UIAestheticsErgonomics 看护全局设计系统、四主题语义变量、粘性顶栏、收起侧栏与无障碍聚焦样式
func TestJavaScript_UIAestheticsErgonomics(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_ui_aesthetics_ergonomics.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 全局界面美观与易用性回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 全局界面美观与易用性回归测试通过:\n%s", string(output))
}

// TestJavaScript_UIMentalModelRound3 看护多层导航心智模型修复（侧栏图标与提示、顶栏实时面包屑、上下文感知刷新、告警筛选高亮、审计/任务/AI配置中心层级语义与命令面板深链）
func TestJavaScript_UIMentalModelRound3(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_ui_mental_model_round3.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 多层导航心智模型 Round 3 回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 多层导航心智模型 Round 3 回归测试通过:\n%s", string(output))
}

// TestJavaScript_CoreUtilsAndGuards 看护 core.js 公共工具上移、请求头不可变性、引号安全转义与去重守卫
func TestJavaScript_CoreUtilsAndGuards(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required for frontend behavior checks")
	}
	script := filepath.Join("..", "..", "tools", "js_tests", "test_core_utils_and_guards.js")
	output, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("❌ 核心前端公共工具与去重回归测试失败: %v\n%s", err, output)
	}
	t.Logf("✔ 核心前端公共工具与去重回归测试通过:\n%s", string(output))
}
