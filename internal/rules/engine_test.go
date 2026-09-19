package rules

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func generateBenchmarkLogFiles(tb testing.TB, dir string, fileCount, linesPerFile int) {
	tb.Helper()
	for i := 0; i < fileCount; i++ {
		filePath := filepath.Join(dir, fmt.Sprintf("dmesg_node_%d.log", i))
		f, err := os.Create(filePath)
		if err != nil {
			tb.Fatalf("创建临时日志文件失败: %v", err)
		}
		for j := 1; j <= linesPerFile; j++ {
			if j%500 == 0 {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [ERROR] blk_update_request: I/O error on dev sda%d\n", j%60, i))
			} else if j%200 == 0 {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [WARN] Remounting filesystem read-only on /data%d\n", j%60, i))
			} else {
				_, _ = f.WriteString(fmt.Sprintf("2026-09-09 10:00:%02d [INFO] sync block completed partition=%d seq=%d\n", j%60, i, j))
			}
		}
		_ = f.Close()
	}
}

func TestDiagnoseDirectoryParallel(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "rules_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	generateBenchmarkLogFiles(t, tempDir, 8, 2000)

	engine := NewEngine(DefaultPresets())
	result, err := engine.DiagnoseDirectory("arc-test-01", "user-01", "test_archive.tar.gz", tempDir)
	if err != nil {
		t.Fatalf("DiagnoseDirectory 失败: %v", err)
	}

	if result.Status != "completed" {
		t.Fatalf("期望状态 completed，实际: %s", result.Status)
	}
	if len(result.Events) == 0 {
		t.Fatal("期望检测到异常事件，实际为 0")
	}
	t.Logf("扫描成功，检测到 %d 个事件，健康分: %d，严重级别汇总: %v", len(result.Events), result.HealthScore, result.SeveritySummary)
}

func TestMatchFilePath(t *testing.T) {
	tests := []struct {
		pattern string
		relPath string
		expect  bool
	}{
		// 1. 空 pattern 匹配任意路径
		{"", "ceph/ceph-osd.0.log", true},
		{"   ", "sys/dmesg.log", true},

		// 2. 单纯文件名精确匹配
		{"dmesg.log", "sys/dmesg.log", true},
		{"dmesg.log", "dmesg.log", true},
		{"dmesg.log", "var/log/dmesg.log", true},
		{"dmesg.log", "sys/ceph-osd.log", false},

		// 3. 通配符文件名匹配
		{"*.log", "ceph/ceph-osd.0.log", true},
		{"ceph-*.log", "ceph/ceph-osd.0.log", true},
		{"ceph-*.log", "ceph/ceph-mon.log", true},
		{"ceph-*.log", "sys/dmesg.log", false},

		// 4. 相对全路径与路径通配符匹配
		{"sys/dmesg.log", "sys/dmesg.log", true},
		{"sys/dmesg.log", "root/sys/dmesg.log", true},
		{"sys/dmesg.log", "other/dmesg.log", false},
		{"ceph/*.log", "ceph/ceph-osd.0.log", true},
		{"ceph/*.log", "hdfs/hadoop.log", false},

		// 5. 逗号/分号多模式候选
		{"dmesg.log, syslog, messages", "sys/dmesg.log", true},
		{"dmesg.log; syslog; messages", "var/log/syslog", true},
		{"dmesg.log, syslog", "ceph/ceph-osd.0.log", false},

		// 6. 大小写不敏感
		{"DMESG.LOG", "sys/dmesg.log", true},
		{"Ceph/*.LOG", "ceph/ceph-osd.0.log", true},
	}

	for _, tt := range tests {
		got := MatchFilePath(tt.pattern, tt.relPath)
		if got != tt.expect {
			t.Errorf("MatchFilePath(%q, %q) = %v, 期望 %v", tt.pattern, tt.relPath, got, tt.expect)
		}
	}
}

func TestDiagnoseDirectoryWithFilePathPattern(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "rules_path_scope_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 构造测试文件
	cephDir := filepath.Join(tempDir, "ceph")
	hdfsDir := filepath.Join(tempDir, "hdfs")
	sysDir := filepath.Join(tempDir, "sys")
	_ = os.MkdirAll(cephDir, 0755)
	_ = os.MkdirAll(hdfsDir, 0755)
	_ = os.MkdirAll(sysDir, 0755)

	_ = os.WriteFile(filepath.Join(cephDir, "ceph-osd.0.log"), []byte("2026-09-09 10:00:01 [ERROR] osd.0 marked down\n"), 0644)
	_ = os.WriteFile(filepath.Join(hdfsDir, "hadoop-datanode.log"), []byte("2026-09-09 10:00:02 [ERROR] DataNode-1 is dead\n"), 0644)
	_ = os.WriteFile(filepath.Join(sysDir, "dmesg.log"), []byte("2026-09-09 10:00:03 [CRITICAL] blk_update_request: I/O error\n"), 0644)

	customRules := []*model.Rule{
		{
			ID:              "rule_scoped_ceph",
			Name:            "Ceph OSD 下线 (限定 ceph-osd*.log 文件名)",
			StorageType:     "Ceph",
			Severity:        "FATAL",
			Pattern:         "marked down",
			FilePathPattern: "ceph-osd*.log",
			Enabled:         true,
		},
		{
			ID:              "rule_scoped_hdfs",
			Name:            "HDFS 节点死亡 (限定 hdfs/*.log 路径通配)",
			StorageType:     "HDFS",
			Severity:        "CRITICAL",
			Pattern:         "DataNode.*is dead",
			IsRegex:         true,
			FilePathPattern: "hdfs/*.log",
			Enabled:         true,
		},
		{
			ID:              "rule_scoped_sys",
			Name:            "系统 IO 错误 (限定全路径 sys/dmesg.log)",
			StorageType:     "Generic",
			Severity:        "CRITICAL",
			Pattern:         "I/O error",
			FilePathPattern: "sys/dmesg.log",
			Enabled:         true,
		},
		{
			ID:              "rule_mismatched_scope",
			Name:            "故意限定不匹配的文件路径 (验证过滤拦截)",
			StorageType:     "Ceph",
			Severity:        "FATAL",
			Pattern:         "marked down",
			FilePathPattern: "not_exist_file.log",
			Enabled:         true,
		},
	}

	engine := NewEngine(customRules)
	report, err := engine.DiagnoseDirectory("arc_test_scope", "usr_01", "test.tar.gz", tempDir, "ALL")
	if err != nil {
		t.Fatalf("DiagnoseDirectory error: %v", err)
	}

	if len(report.Events) != 3 {
		t.Fatalf("期望命中 3 个限定作用域的事件，实际命中: %d 条", len(report.Events))
	}

	for _, ev := range report.Events {
		switch ev.RuleID {
		case "rule_scoped_ceph":
			if ev.FilePath != "ceph/ceph-osd.0.log" {
				t.Errorf("rule_scoped_ceph 命中错误文件: %s", ev.FilePath)
			}
		case "rule_scoped_hdfs":
			if ev.FilePath != "hdfs/hadoop-datanode.log" {
				t.Errorf("rule_scoped_hdfs 命中错误文件: %s", ev.FilePath)
			}
		case "rule_scoped_sys":
			if ev.FilePath != "sys/dmesg.log" {
				t.Errorf("rule_scoped_sys 命中错误文件: %s", ev.FilePath)
			}
		case "rule_mismatched_scope":
			t.Errorf("rule_mismatched_scope 路径不匹配却错误触发了诊断事件！")
		}
	}
	t.Log("✔ 规则指定文件名或全路径精准作用域过滤与诊断验证通过！")
}

// TestPresetsFilePathScopeIsolation 验证官方预设规则增加日志名限定后，对无关业务日志的隔离与防误报能力
func TestPresetsFilePathScopeIsolation(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "presets_isolation_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. 构造一个包含常见敏感词的“无关业务日志”文件 (如电商业务订单处理日志)
	unrelatedFile := filepath.Join(tempDir, "business_order_svc.log")
	unrelatedContent := `
2026-09-13 12:00:01 [INFO] Order payment initialized for id=98712
2026-09-13 12:00:02 [WARN] User retry payment, reason: heartbeat_check: no reply
2026-09-13 12:00:03 [ERROR] Remote call failed, inner message: blk_update_request: I/O error on mock disk
2026-09-13 12:00:04 [INFO] Order status updated to CANCELLED
`
	if err := os.WriteFile(unrelatedFile, []byte(unrelatedContent), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. 初始化官方预设规则引擎
	engine := NewEngine(DefaultPresets())

	// 3. 对该目录进行诊断扫描
	report, err := engine.DiagnoseDirectory("arc_isolate_01", "user_test", "isolate_test.tar.gz", tempDir)
	if err != nil {
		t.Fatalf("DiagnoseDirectory 执行失败: %v", err)
	}

	// 4. 断言：由于预设规则已限定在 *ceph*.log, *dmesg*, *messages* 等文件名中，
	//    business_order_svc.log 中的敏感文字绝不能误报！命中的事件数必须严格为 0！
	if len(report.Events) != 0 {
		t.Fatalf("预设规则日志名限定失效！无关业务日志不应命中预设规则，实际错误命中 %d 个事件: %+v", len(report.Events), report.Events)
	}
	t.Log("✔ 成功验证：无关业务日志 business_order_svc.log 中的敏感词被 FilePathPattern 完美隔离，无任何误报！")

	// 5. 紧接着创建合法目标日志文件 (如包含内核报错的 dmesg 日志)
	dmesgFile := filepath.Join(tempDir, "dmesg.log")
	dmesgContent := `
[  120.345678] blk_update_request: I/O error, dev sdb, sector 1048576 op 0x1:(WRITE) flags 0x800
[  120.345690] Buffer I/O error on dev sdb, logical block 131072, lost async page write
`
	if err := os.WriteFile(dmesgFile, []byte(dmesgContent), 0644); err != nil {
		t.Fatal(err)
	}

	// 6. 重新执行诊断扫描，此时应当精准命中 dmesg.log 对应的物理磁盘 I/O 错误规则
	report2, err := engine.DiagnoseDirectory("arc_isolate_02", "user_test", "isolate_test.tar.gz", tempDir)
	if err != nil {
		t.Fatalf("DiagnoseDirectory 执行失败: %v", err)
	}

	if len(report2.Events) == 0 {
		t.Fatal("合法的 dmesg.log 文件未能被 rule_io_001 命中！")
	}

	for _, ev := range report2.Events {
		if ev.FilePath != "dmesg.log" {
			t.Errorf("事件不应来自非 dmesg.log 文件: %s", ev.FilePath)
		}
	}
	t.Logf("✔ 成功验证：合法的 dmesg.log 精准命中预设规则 (命中 %d 条)，隔离与匹配双向符合预期！", len(report2.Events))
}

func BenchmarkDiagnoseDirectory(b *testing.B) {
	tempDir, err := os.MkdirTemp("", "rules_bench_*")
	if err != nil {
		b.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	generateBenchmarkLogFiles(b, tempDir, 8, 5000) // 8 个文件，共 40,000 行日志
	engine := NewEngine(DefaultPresets())

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := engine.DiagnoseDirectory("bench-01", "user-bench", "bench.tar.gz", tempDir)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiagnoseLine_1_Legacy(b *testing.B) {
	sample := []byte("2026-09-12 20:30:15 [ERROR] osd.12 pg 2.1f peering blocked: waiting for replica ack")
	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		// 旧逻辑：每行在堆上重新分配小写切片，正则解析时间戳
		lower := bytes.ToLower(sample)
		ts := timeRegs[0].FindString(string(sample))
		if len(lower) == 0 || ts == "" {
			b.Fatal("invalid")
		}
	}
}

func BenchmarkDiagnoseLine_2_Optimized(b *testing.B) {
	sample := []byte("2026-09-12 20:30:15 [ERROR] osd.12 pg 2.1f peering blocked: waiting for replica ack")
	sampleStr := string(sample)
	buf := make([]byte, len(sample))

	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		// 新逻辑：复用切片零堆分配，Fast-Path 时间戳检测
		lower := toLowerBytes(sample, buf)
		ts := extractTimestamp(sampleStr)
		if len(lower) == 0 || ts == "" {
			b.Fatal("invalid")
		}
	}
}

func TestRenderRuleDescription_SubmatchesAndMapping(t *testing.T) {
	// 测试场景 1：正则捕获子串及 ValueMapping 翻译
	reg := regexp.MustCompile(`disk\s+(\w+)\s+read error,\s+code\s+(0x[0-9a-fA-F]+)`)
	mapping := map[string]string{
		"0x15": "I/O底层响应超时重置",
		"0x20": "坏道ECC校验致命失败",
	}

	line := []byte("2026-09-17 12:00:00 [ERR] disk sdb read error, code 0x15")
	tpl := "存储盘 $1 发生物理读中断，故障原因: $map2 ($2)"
	desc := RenderRuleDescription(tpl, line, reg, mapping)

	expected := "存储盘 sdb 发生物理读中断，故障原因: I/O底层响应超时重置 (0x15)"
	if desc != expected {
		t.Fatalf("描述渲染不符预期: got %q, want %q", desc, expected)
	}

	// 测试场景 2：未显式写 $map 但配置了映射字典
	tpl2 := "检测到底层驱动返回错误: $2"
	desc2 := RenderRuleDescription(tpl2, line, reg, mapping)
	expected2 := "检测到底层驱动返回错误: I/O底层响应超时重置"
	if desc2 != expected2 {
		t.Fatalf("隐式映射渲染不符预期: got %q, want %q", desc2, expected2)
	}

	// 测试场景 3：命名分组
	regNamed := regexp.MustCompile(`(?P<node>osd\.\d+)\s+heartbeat lost,\s+peer\s+(?P<peer>osd\.\d+)`)
	tplNamed := "节点 ${node} 与对端节点 ${peer} 失去心跳联系"
	lineNamed := []byte("osd.12 heartbeat lost, peer osd.15")
	descNamed := RenderRuleDescription(tplNamed, lineNamed, regNamed, nil)
	expectedNamed := "节点 osd.12 与对端节点 osd.15 失去心跳联系"
	if descNamed != expectedNamed {
		t.Fatalf("命名分组渲染不符预期: got %q, want %q", descNamed, expectedNamed)
	}

	// 测试场景 4：按正则分组名称或编号独立配置映射表 (不同组使用各自规则，同值不冲突)
	regMulti := regexp.MustCompile(`node\s+(?P<node>\w+)\s+status\s+(?P<status>\d+)\s+code\s+(?P<code>\d+)`)
	mappingMulti := map[string]string{
		"[node]node1": "主控制节点-1",
		"[status]0":   "就绪状态",
		"[status]1":   "离线报警",
		"[code]0":     "正常无告警",
		"[code]1":     "电源模块故障",
	}

	lineMulti := []byte("node node1 status 1 code 0")
	tplMulti := "服务器 ${map:node} 运行监测: 状态=${map:status}，错误码=${map:code}"
	descMulti := RenderRuleDescription(tplMulti, lineMulti, regMulti, mappingMulti)
	expectedMulti := "服务器 主控制节点-1 运行监测: 状态=离线报警，错误码=正常无告警"
	if descMulti != expectedMulti {
		t.Fatalf("多分组独立映射渲染不符预期: got %q, want %q", descMulti, expectedMulti)
	}
}

func TestDiagnoseDirectory_NoiseFilteringAndMutations(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "diag_noise_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 创建带时间梯度的日志文件
	// 前半段 (10:00 - 10:05): 正常运行 + 偶发误打印的 benign 错误
	// 后半段 (10:06 - 10:15): 突发大量的 disk crash 错误
	var logBuf bytes.Buffer
	for m := 0; m < 5; m++ {
		logBuf.WriteString(fmt.Sprintf("2026-09-17 10:0%d:10 [INFO] regular background sync ok\n", m))
		logBuf.WriteString(fmt.Sprintf("2026-09-17 10:0%d:25 [WARN] test harmless warn: retry succeed\n", m))
		logBuf.WriteString(fmt.Sprintf("2026-09-17 10:0%d:40 [ERR] test harmless error: cache miss fetch from remote\n", m))
	}
	// 后半段突发故障
	for m := 6; m <= 15; m++ {
		sec := 10 + m
		logBuf.WriteString(fmt.Sprintf("2026-09-17 10:%02d:%02d [FATAL] osd.12 marked down: Assertion failure in FileStore\n", m, sec))
		logBuf.WriteString(fmt.Sprintf("2026-09-17 10:%02d:%02d [ERROR] slow request 35.2s initiated currently blocked\n", m, sec+5))
	}

	testLogFile := filepath.Join(tempDir, "ceph-osd.log")
	if err := os.WriteFile(testLogFile, logBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	// 配置诊断规则
	rulesList := []*model.Rule{
		{
			ID:              "rule_osd_down",
			Name:            "OSD Down Assertion",
			StorageType:     "Ceph",
			Severity:        model.SeverityFatal,
			Pattern:         `osd\.\d+ marked down`,
			IsRegex:         true,
			FilePathPattern: "*.log",
			Description:     "OSD 发生断言异常被标记下线",
			Suggestion:      "检查 crash dump",
			Enabled:         true,
		},
		{
			ID:              "rule_slow_req",
			Name:            "Slow Requests Blocked",
			StorageType:     "Ceph",
			Severity:        model.SeverityCritical,
			Pattern:         `slow request`,
			IsRegex:         false,
			FilePathPattern: "*.log",
			Description:     "慢请求严重阻塞",
			Suggestion:      "排查慢盘",
			Enabled:         true,
		},
		{
			ID:              "rule_harmless_err",
			Name:            "Harmless Error Rule",
			StorageType:     "Ceph",
			Severity:        model.SeverityWarning,
			Pattern:         `test harmless error`,
			IsRegex:         false,
			FilePathPattern: "*.log",
			Description:     "被误判的良性规则",
			Enabled:         true,
		},
	}

	// 配置误报过滤规则：将 harmless error 过滤掉
	noiseRules := []model.AINoiseRule{
		{
			ID:          "noise_001",
			Pattern:     "test harmless error",
			MatchType:   "contains",
			StorageType: "ALL",
			Reason:      "开发人员临时误打印错误日志，属于良性缓存未命中",
			Enabled:     true,
		},
	}

	engine := NewEngineWithNoise(rulesList, noiseRules)
	report, err := engine.DiagnoseDirectory("arc_test_01", "u1", "test.tar.gz", tempDir, "Ceph")
	if err != nil {
		t.Fatalf("DiagnoseDirectory failed: %v", err)
	}

	// 1. 验证误报过滤：包含 "test harmless error" 的事件被成功过滤，不出现在 Events 中
	for _, ev := range report.Events {
		if strings.Contains(ev.MatchedContent, "test harmless error") {
			t.Fatalf("误报过滤失败：事件中仍存在白名单日志 %s", ev.MatchedContent)
		}
	}
	t.Logf("✔ 误报过滤验证通过：白名单日志已被成功抑制")

	// 2. 验证同包内故障模式突变识别 (PatternMutations)
	if len(report.PatternMutations) == 0 {
		t.Fatalf("应当识别出同包内故障模式突变，但 PatternMutations 为空")
	}

	foundOSDDown := false
	foundSlowReq := false
	for _, pm := range report.PatternMutations {
		t.Logf("检出突变: %s, 类型: %s, 首次发现: %s, 峰值: %s, 结论: %s",
			pm.Pattern, pm.MutationType, pm.FirstSeen, pm.PeakTime, pm.Description)
		if pm.Pattern == "OSD Down Assertion" {
			foundOSDDown = true
		}
		if pm.Pattern == "Slow Requests Blocked" && pm.MutationType == "EMERGING" {
			foundSlowReq = true
		}
	}

	if !foundOSDDown || !foundSlowReq {
		t.Fatalf("未能识别出预期的同包内故障模式突变！foundOSDDown=%v, foundSlowReq=%v", foundOSDDown, foundSlowReq)
	}
	t.Logf("✔ 模式突变识别验证通过：成功捕获到同包内后半段突发涌现与频次阶跃的故障模式！")
}

func TestCategoryIsolationAndDynamicPlan(t *testing.T) {
	// 定义多分类测试规则
	rules := []*model.Rule{
		{ID: "r_gen", Name: "Generic IO Error", StorageType: "Generic", Pattern: "hardware io error", Enabled: true},
		{ID: "r_k8s_1", Name: "K8s CrashLoopBackOff", StorageType: "Kubernetes", Pattern: "CrashLoopBackOff", Enabled: true},
		{ID: "r_k8s_2", Name: "K8s OOMKilled", StorageType: "Kubernetes", Pattern: "OOMKilled", Enabled: true},
		{ID: "r_kafka", Name: "Kafka LeaderNotAvailable", StorageType: "Kafka", Pattern: "LeaderNotAvailable", Enabled: true},
		{ID: "r_clickhouse", Name: "ClickHouse ReadOnly", StorageType: "ClickHouse", Pattern: "Table is in readonly mode", Enabled: true},
	}

	// 定义多分类误报过滤规则
	noiseRules := []model.AINoiseRule{
		{ID: "n_all", Pattern: "debug hardware io error", StorageType: "ALL", Enabled: true},
		{ID: "n_k8s", Pattern: "test CrashLoopBackOff", StorageType: "Kubernetes", Enabled: true},
		{ID: "n_kafka", Pattern: "test LeaderNotAvailable", StorageType: "Kafka", Enabled: true},
	}

	engine := NewEngineWithNoise(rules, noiseRules)

	// 1. 验证 Generic 计划：仅包含 Generic 规则 (1条)
	planGen := engine.GetCategoryPlan("Generic")
	if len(planGen.CompiledRules) != 1 || planGen.CompiledRules[0].rule.ID != "r_gen" {
		t.Fatalf("Generic 计划异常: 期望 1 条规则 (r_gen)，实际: %d", len(planGen.CompiledRules))
	}
	// NoiseIndex 仅包含 ALL 的误报规则
	if hit, _ := planGen.NoiseIndex.Match("app.log", "debug hardware io error"); !hit {
		t.Errorf("Generic 计划应命中 ALL 误报规则")
	}
	if hit, _ := planGen.NoiseIndex.Match("app.log", "test CrashLoopBackOff"); hit {
		t.Errorf("Generic 计划不应命中 Kubernetes 专属误报规则")
	}
	t.Logf("✔ Generic 分类执行计划隔离验证通过 (规则数: %d)", len(planGen.CompiledRules))

	// 2. 验证 Kubernetes 计划：包含 Kubernetes 规则 (2条) + Generic 规则 (1条) = 3条；完全排除 Kafka 和 ClickHouse
	planK8s := engine.GetCategoryPlan("Kubernetes")
	if len(planK8s.CompiledRules) != 3 {
		t.Fatalf("Kubernetes 计划异常: 期望 3 条规则 (2 K8s + 1 Generic)，实际: %d", len(planK8s.CompiledRules))
	}
	ruleIDs := make(map[string]bool)
	for _, cr := range planK8s.CompiledRules {
		ruleIDs[cr.rule.ID] = true
	}
	if !ruleIDs["r_gen"] || !ruleIDs["r_k8s_1"] || !ruleIDs["r_k8s_2"] {
		t.Errorf("Kubernetes 计划缺失预期规则: %v", ruleIDs)
	}
	if ruleIDs["r_kafka"] || ruleIDs["r_clickhouse"] {
		t.Errorf("Kubernetes 计划违规包含了其他分类规则: %v", ruleIDs)
	}
	// NoiseIndex 包含 ALL + Kubernetes
	if hit, _ := planK8s.NoiseIndex.Match("app.log", "debug hardware io error"); !hit {
		t.Errorf("K8s 计划应命中 ALL 误报规则")
	}
	if hit, _ := planK8s.NoiseIndex.Match("app.log", "test CrashLoopBackOff"); !hit {
		t.Errorf("K8s 计划应命中 Kubernetes 专属误报规则")
	}
	if hit, _ := planK8s.NoiseIndex.Match("app.log", "test LeaderNotAvailable"); hit {
		t.Errorf("K8s 计划不应命中 Kafka 专属误报规则")
	}
	t.Logf("✔ Kubernetes 分类执行计划规则与误报隔离验证通过 (规则数: %d)", len(planK8s.CompiledRules))

	// 3. 验证端到端 DiagnoseDirectory 分类隔离诊断
	tempDir, err := os.MkdirTemp("", "cat_iso_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	testLog := filepath.Join(tempDir, "cluster.log")
	content := `2026-09-09 12:00:00 [ERROR] hardware io error on sda1
2026-09-09 12:00:01 [WARN] CrashLoopBackOff container exited
2026-09-09 12:00:02 [ERROR] LeaderNotAvailable on topic my-topic
`
	_ = os.WriteFile(testLog, []byte(content), 0644)

	// a. Generic 诊断
	reportGen, _ := engine.DiagnoseDirectory("arc1", "u1", "arc1.tar.gz", tempDir, "Generic")
	if len(reportGen.Events) != 1 || reportGen.Events[0].RuleID != "r_gen" {
		t.Fatalf("Generic 诊断期望仅命中 1 个事件 (r_gen)，实际命中: %d", len(reportGen.Events))
	}

	// b. Kubernetes 诊断：命中 Generic (r_gen) + K8s (r_k8s_1)，但绝不命中 Kafka (r_kafka)
	reportK8s, _ := engine.DiagnoseDirectory("arc2", "u1", "arc2.tar.gz", tempDir, "Kubernetes")
	if len(reportK8s.Events) != 2 {
		t.Fatalf("Kubernetes 诊断期望命中 2 个事件 (Generic+K8s)，实际命中: %d", len(reportK8s.Events))
	}
	for _, ev := range reportK8s.Events {
		if ev.RuleID == "r_kafka" {
			t.Fatalf("Kubernetes 诊断错误命中了 Kafka 规则!")
		}
	}
	t.Logf("✔ 端到端按分类执行计划诊断验证通过：仅匹配同分类+Generic规则，其他规则零开销完全隔离！")
}

func TestACAutomatonGenerationMatching(t *testing.T) {
	patterns := [][]byte{[]byte("disk_error"), []byte("timeout"), []byte("network_down")}
	indices := []int{0, 1, 2}
	ac := NewACAutomaton(patterns, indices)
	if ac == nil {
		t.Fatalf("NewACAutomaton failed")
	}

	hitGen := make([]uint32, len(patterns))
	var curGen uint32 = 1
	var out []int

	// 1. 正常单行匹配
	line1 := []byte("error on sda: disk_error occurred")
	out = ac.MatchOneLineWithGen(line1, hitGen, curGen, out)
	if len(out) != 1 || out[0] != 0 {
		t.Fatalf("期望命中索引 0 (disk_error)，实际: %v", out)
	}

	// 2. 第二行无匹配，curGen 递增后状态自动失效
	curGen++
	line2 := []byte("normal healthy operation")
	out = ac.MatchOneLineWithGen(line2, hitGen, curGen, out)
	if len(out) != 0 {
		t.Fatalf("期望命中 0 条，实际: %v", out)
	}

	// 3. 第三行命中两个规则
	curGen++
	line3 := []byte("warning: network_down and timeout simultaneously")
	out = ac.MatchOneLineWithGen(line3, hitGen, curGen, out)
	if len(out) != 2 {
		t.Fatalf("期望命中 2 条规则，实际命中: %d", len(out))
	}

	// 4. 重复命中同一规则去重验证
	curGen++
	line4 := []byte("timeout timeout timeout")
	out = ac.MatchOneLineWithGen(line4, hitGen, curGen, out)
	if len(out) != 1 || out[0] != 1 {
		t.Fatalf("期望去重后命中 1 条索引 1 (timeout)，实际: %v", out)
	}
}



