package ai

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// ---------- 编排任务生命周期 ----------

func newTestActiveRun(runID string) *ActiveRun {
	return &ActiveRun{
		RunID:     runID,
		SessionID: "sess_" + runID,
		ArchiveID: "arc_001",
		Username:  "admin",
		Status:    model.RunStatusRunning,
		CreatedAt: time.Now(),
	}
}

func TestActiveRun_LifecycleAndBroadcast(t *testing.T) {
	run := newTestActiveRun("run_life_001")

	// 1. 快照
	snap := run.Snapshot()
	if snap.RunID != "run_life_001" || snap.EventCount != 0 || snap.Status != model.RunStatusRunning {
		t.Fatalf("初始快照不符: %+v", snap)
	}

	// 2. 订阅者接收实时广播
	ch, history, unsubscribe := run.Subscribe()
	if len(history) != 0 {
		t.Fatalf("初始历史事件应为空，实际: %d", len(history))
	}
	run.Broadcast(model.CopilotSSEEvent{Event: "run.progress", Data: map[string]interface{}{"step": 1}})
	select {
	case ev := <-ch:
		if ev.Event != "run.progress" {
			t.Fatalf("订阅者应收到 run.progress，实际: %s", ev.Event)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("订阅者未在超时前收到广播事件")
	}
	if _, h2, _ := run.Subscribe(); len(h2) != 1 {
		t.Errorf("新订阅者应补发 1 条历史事件，实际: %d", len(h2))
	}
	unsubscribe()

	// 3. 失败终态 + run.failed 广播，且二次终态转换被拒绝
	if !run.Fail("llm_unreachable", "无法连接模型", true) {
		t.Fatal("首次 Fail 应成功")
	}
	if run.GetStatus() != model.RunStatusFailed {
		t.Errorf("终态预期 failed，实际: %s", run.GetStatus())
	}
	if !run.IsFinal() {
		t.Error("failed 应判定为终态")
	}
	if run.Fail("again", "重复失败", false) {
		t.Error("终态后二次 Fail 应返回 false")
	}
	if run.Complete(nil) {
		t.Error("终态后 Complete 应返回 false")
	}

	// 快照应记录终态与事件数 (取消订阅前广播了 progress + failed)
	snap = run.Snapshot()
	if snap.Status != model.RunStatusFailed {
		t.Errorf("快照终态不符: %s", snap.Status)
	}

	// 4. completed 路径独立验证
	run2 := newTestActiveRun("run_life_002")
	if !run2.Complete(map[string]interface{}{"summary": "done"}) {
		t.Fatal("首次 Complete 应成功")
	}
	if snap2 := run2.Snapshot(); snap2.Status != model.RunStatusCompleted || snap2.CompletedAt.IsZero() {
		t.Errorf("completed 快照不符: %+v", snap2)
	}
}

func TestCopilotOrchestrator_SessionContextRoundTrip(t *testing.T) {
	co := NewCopilotOrchestrator(nil, nil)

	if ctx := co.GetSessionContext("nonexistent"); ctx != nil {
		t.Errorf("不存在会话应返回 nil，实际: %+v", ctx)
	}

	co.UpdateSessionContext("sess_x", model.CopilotClientContext{ActiveTab: "diagnosis", ActiveFile: "osd.log"})
	got := co.GetSessionContext("sess_x")
	if got == nil || got.ActiveFile != "osd.log" {
		t.Fatalf("会话上下文读写不符: %+v", got)
	}

	// 覆盖更新
	co.UpdateSessionContext("sess_x", model.CopilotClientContext{ActiveFile: "sar.log"})
	if got := co.GetSessionContext("sess_x"); got == nil || got.ActiveFile != "sar.log" {
		t.Errorf("会话上下文覆盖更新不符: %+v", got)
	}
}

func TestSampleRecentErrorLines(t *testing.T) {
	// 1. 文件不存在返回 nil
	if out := sampleRecentErrorLines("/nonexistent/file.log", "file.log", 3); out != nil {
		t.Errorf("文件不存在预期 nil，实际: %+v", out)
	}

	// 2. 正常采样错误行 (含大小写与 FAILED/TIMEOUT 关键字)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "osd.log")
	content := "line1 ok\nline2 disk ERROR happened\nline3 fine\nline4 task FAILED today\nline5 timeout reached\n"
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	out := sampleRecentErrorLines(logPath, "osd.log", 10)
	if len(out) != 3 {
		t.Fatalf("预期采样 3 条错误行，实际: %d (%+v)", len(out), out)
	}
	if out[0].LineStart != 2 || out[1].LineStart != 4 || out[2].LineStart != 5 {
		t.Errorf("错误行行号不符: %d,%d,%d", out[0].LineStart, out[1].LineStart, out[2].LineStart)
	}
	if out[0].EvidenceID == "" || out[0].FilePath != "osd.log" {
		t.Errorf("证据条目字段不符: %+v", out[0])
	}
	if !out[0].IsSample {
		t.Errorf("采样条目应标记 IsSample")
	}

	// 3. limit 截断
	outLimited := sampleRecentErrorLines(logPath, "osd.log", 2)
	if len(outLimited) != 2 {
		t.Errorf("limit=2 预期只返回 2 条，实际: %d", len(outLimited))
	}
}

// ---------- Copilot 回合转换与 ReAct 解析 ----------

func TestCopilotManager_ConvertTurnsToMessages(t *testing.T) {
	cm := &CopilotManager{}
	ts := time.Now()
	msgs := cm.ConvertTurnsToMessages([]model.AICopilotTurn{
		{
			UserMessage:     "检查 osd 日志",
			ReActTraces:     []string{"Thought: 先看磁盘行", "Action Input: {\"path\":\"osd.log\"}"},
			AssistantAnswer: "osd.0 磁盘异常",
			Timestamp:       ts,
		},
	})

	// 期望结构: user -> assistant(轨迹1) -> assistant(轨迹2) -> assistant(最终答案)
	if len(msgs) != 4 {
		t.Fatalf("预期展开 4 条消息，实际: %d", len(msgs))
	}
	if msgs[0].Role != "user" || msgs[0].Content != "检查 osd 日志" {
		t.Errorf("首条应为 user 消息: %+v", msgs[0])
	}
	if msgs[1].Role != "assistant" || msgs[1].Content != "Thought: 先看磁盘行" {
		t.Errorf("第二/三条应为 assistant 轨迹: %+v", msgs[1])
	}
	if msgs[3].Role != "assistant" || msgs[3].Content != "osd.0 磁盘异常" {
		t.Errorf("末条应为 assistant 最终答案: %+v", msgs[3])
	}
	if !msgs[0].Timestamp.Equal(ts) {
		t.Errorf("消息时间戳应来自所属回合: %v", msgs[0].Timestamp)
	}
}

func TestExtractJSONFromText(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"前后缀环绕", `杂文 {"status":"ok","data":{"n":1}} 尾巴`, `{"status":"ok","data":{"n":1}}`},
		{"纯 JSON", `{"a":1}`, `{"a":1}`},
		{"无花括号原样返回", "plain text answer", "plain text answer"},
	}
	for _, c := range cases {
		if got := extractJSONFromText(c.in); got != c.want {
			t.Errorf("[%s] extractJSONFromText(%q) = %q, 预期 %q", c.name, c.in, got, c.want)
		}
	}
}

func TestExtractParamInput(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"标准 ReAct 输入", "Thought: x\nAction: read_log\nAction Input: {\"path\":\"/osd.log\"}\nObservation: ...", `{"path":"/osd.log"}`},
		{"仅 Action Input 无后续标记", "Action Input: /var/log/osd.log", "/var/log/osd.log"},
		{"缺失输入回退", "没有结构化输出的文本", "{}"},
	}
	for _, c := range cases {
		if got := extractParamInput(c.in); got != c.want {
			t.Errorf("[%s] extractParamInput() = %q, 预期 %q", c.name, got, c.want)
		}
	}
}

func TestExtractParamThought(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"标准 Thought", "Thought: 应检查磁盘 IO\nAction: io_stats", "应检查磁盘 IO"},
		{"Thought 到 Final Answer", "Thought: 诊断完成\nFinal Answer: 磁盘坏", "诊断完成"},
		{"无 Thought", "ordinary output", ""},
	}
	for _, c := range cases {
		if got := extractParamThought(c.in); got != c.want {
			t.Errorf("[%s] extractParamThought() = %q, 预期 %q", c.name, got, c.want)
		}
	}
}

func TestExtractParamVal(t *testing.T) {
	cases := []struct {
		name string
		in   string
		key  string
		want string
	}{
		{"JSON 值", `{"target": "/dev/sda", "size": 3}`, "target", "/dev/sda"},
		{"大小写不敏感", "Target: /dev/sdb", "tArGeT", "/dev/sdb"},
		{"键缺失", `{"other": 1}`, "target", ""},
	}
	for _, c := range cases {
		if got := extractParamVal(c.in, c.key); got != c.want {
			t.Errorf("[%s] extractParamVal(%s) = %q, 预期 %q", c.name, c.key, got, c.want)
		}
	}
}

// ---------- 故障 AC 自动机 ----------

func sortedIntsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[int]int{}
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
	}
	for _, c := range seen {
		if c != 0 {
			return false
		}
	}
	return true
}

func TestFaultACAutomaton_Search(t *testing.T) {
	ac := newFaultACAutomaton(
		[][]byte{[]byte("error"), []byte("osd fail"), []byte("ab")},
		[]int{100, 200, 300},
	)

	cases := []struct {
		name    string
		content string
		want    []int
	}{
		{"全部命中", "disk error caused by osd failing abnormally", []int{100, 200, 300}},
		{"重叠后缀模式", "xxabyy", []int{300}},
		{"无命中", "everything is normal", nil},
	}
	for _, c := range cases {
		got := ac.search([]byte(c.content))
		if !sortedIntsEqual(got, c.want) {
			t.Errorf("[%s] search(%q) = %v, 预期 %v", c.name, c.content, got, c.want)
		}
	}

	var nilAC *faultACAutomaton
	if got := nilAC.search([]byte("abc")); got != nil {
		t.Errorf("nil 自动机应返回 nil，实际: %v", got)
	}
	if got := ac.search(nil); got != nil {
		t.Errorf("空内容应返回 nil，实际: %v", got)
	}
}

// ---------- 流式死循环熔断 ----------

func TestStreamLoopDetector_TrimAllLoopRunesCount(t *testing.T) {
	// 未触发状态下所有修剪口径均为 0
	fresh := NewStreamLoopDetector()
	if got := fresh.TrimAllLoopRunesCount(); got != 0 {
		t.Errorf("未触发预期 TrimAllLoopRunesCount=0，实际: %d", got)
	}
	if got := fresh.TrimRedundantRunesCount(); got != 0 {
		t.Errorf("未触发预期 TrimRedundantRunesCount=0，实际: %d", got)
	}

	period := "abcdefgh12345678" // 16 rune, 远超 minPeriod=15 且字符多样性足够
	d := NewStreamLoopDetector()
	var isLoop bool
	var alert string
	isLoop, alert = d.Feed(period) // 第 1 次
	if isLoop {
		t.Fatalf("第 1 个周期不应触发熔断: %s", alert)
	}
	isLoop, _ = d.Feed(period) // 第 2 次
	if isLoop {
		t.Fatalf("第 2 个周期不应触发熔断")
	}
	isLoop, _ = d.Feed(period) // 第 3 次完整重复 -> 熔断
	if !isLoop {
		t.Fatal("连续 3 次完整周期应触发熔断")
	}
	if got := d.TrimAllLoopRunesCount(); got != 3*16 {
		t.Errorf("TrimAllLoopRunesCount 预期 48，实际: %d", got)
	}
	if got := d.TrimRedundantRunesCount(); got != 2*16 {
		t.Errorf("TrimRedundantRunesCount 预期 32，实际: %d", got)
	}
	if d.GetRepeatedPattern() != period {
		t.Errorf("重复模式不符: %q", d.GetRepeatedPattern())
	}
}

// ---------- 高熵词库热更新 ----------

func TestSetCustomSaliencyKeywords(t *testing.T) {
	// 记忆当前默认词表，测试后恢复
	orig := globalSaliencyDict.keywords
	globalSaliencyDict.mu.RLock()
	t.Cleanup(func() {
		globalSaliencyDict.mu.Lock()
		globalSaliencyDict.keywords = orig
		globalSaliencyDict.mu.Unlock()
	})
	globalSaliencyDict.mu.RUnlock()

	customDict := []SaliencyKeyword{{Keyword: "zombie ossd process", Category: "ZOMBIE_PROC"}}
	SetCustomSaliencyKeywords(customDict)

	cat, hit := MatchSaliencyCategory("observed zombie ossd process pid=123")
	if !hit || cat != "ZOMBIE_PROC" {
		t.Fatalf("自定义词表应生效，实际: hit=%v cat=%s", hit, cat)
	}

	// 空入参不应覆盖现有词表 (保持原词库)
	SetCustomSaliencyKeywords(nil)
	globalSaliencyDict.mu.RLock()
	cur := globalSaliencyDict.keywords
	globalSaliencyDict.mu.RUnlock()
	if len(cur) != len(customDict) {
		t.Errorf("空入参应保持词库不变，当前词库大小: %d", len(cur))
	}
}

// ---------- 指标突变提取 ----------

func TestExtractCriticalSpikesFromFile(t *testing.T) {
	// 1. 文件不存在时报错
	if _, err := ExtractCriticalSpikesFromFile("/nonexistent/iostat.log", 5); err == nil {
		t.Fatal("缺失文件预期返回错误")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "iostat.log")
	content := "\n" +
		"Time: 10:02:00\n" +
		"Device      r/s   await  util    w_await\n" +
		"sda         12    12.5   23.00   5\n" +
		"nvme0n1     99    600.0  87.00   800\n" +
		"nvme1n1     88    2500.5 99.50   3000\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	spikes, err := ExtractCriticalSpikesFromFile(path, 10)
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	if len(spikes) == 0 {
		t.Fatalf("预期提取到突变指标，实际为空")
	}
	foundCritical, foundWarn := false, false
	for _, s := range spikes {
		if s.Severity == "CRITICAL" {
			foundCritical = true
			if !strings.Contains(s.Device, "nvme1n1") {
				t.Errorf("CRITICAL 突变应来自 nvme1n1，实际: %s", s.Device)
			}
		}
		if s.Severity == "WARN" {
			foundWarn = true
		}
	}
	if !foundCritical || !foundWarn {
		t.Errorf("预期同时包含 CRITICAL 与 WARN 突变: %+v", spikes)
	}

	// 2. maxSpikes 截断
	spikes2, _ := ExtractCriticalSpikesFromFile(path, 1)
	if len(spikes2) > 1 {
		t.Errorf("maxSpikes=1 预期最多 1 条，实际: %d", len(spikes2))
	}
}

// ---------- 单文件提示词装配与末尾定位 ----------

func TestSeekTailOffset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	content := "l1 line\nl2 line\nl3 line\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer f.Close()

	offset := seekTailOffset(f, 2)
	if offset <= 0 || offset >= int64(len(content)) {
		t.Fatalf("末尾偏移应在文件内部: %d (len=%d)", offset, len(content))
	}
	rest := make([]byte, int64(len(content))-offset)
	if _, err := f.ReadAt(rest, offset); err != nil {
		t.Fatalf("ReadAt failed: %v", err)
	}
	if string(rest) != "l2 line\nl3 line\n" {
		t.Errorf("倒数第 2 行起始偏移内容不符: %q", string(rest))
	}
}

func TestBuildPromptText_AssemblesContext(t *testing.T) {
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 100}
	events := []SingleFileEvent{
		{
			EvidenceID:  "ev_osd.log_L10",
			LineNumber:  10,
			Level:       "ERROR",
			Content:     "osd marked down",
			Template:    "osd marked down",
			Count:       3,
			AnomalyType: "SURGE",
		},
	}
	text := buildPromptText("osd.log", stats, events,
		nil, []model.AIWorkflowDefinition{}, 5, true)

	if text == "" {
		t.Fatal("提示词文本不应为空")
	}
	if !strings.Contains(text, "osd.log") {
		t.Error("提示词应包含目标文件相对路径")
	}
	if !strings.Contains(text, "osd marked down") {
		t.Error("提示词应包含采样事件内容")
	}
}

func TestService_AuxiliaryGettersAndLimits(t *testing.T) {
	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	svc, err := NewService(s, model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: "http://127.0.0.1:1", Model: "m1", TimeoutSec: 5})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// 1. GetOrchestrator 指针可达
	if svc.GetOrchestrator() == nil {
		t.Error("GetOrchestrator 应返回编排器实例")
	}

	// 2. SetLimits/GetLimits 往返
	svc.SetLimits(model.SingleFileAILimits{MaxInputBytes: 100})
	limits := svc.GetLimits()
	if limits.MaxInputBytes <= 0 {
		t.Errorf("SetLimits 后 GetLimits 应返回归一化后的取值: %+v", limits)
	}

	// 3. 缓存管理器与缓存记录
	if svc.GetCacheManager() == nil {
		t.Error("GetCacheManager 应返回缓存管理器")
	}
	if rec, ok := svc.GetCachedRecord("unknown_cache_key"); ok || rec != nil {
		t.Errorf("未知 key 预期无缓存命中，实际: %+v", rec)
	}
	// 指标记录器注入不 panic 即可
	svc.SetCacheMetricsRecorder(fakeCacheMetricsRecorder{})
}

type fakeCacheMetricsRecorder struct{}

func (fakeCacheMetricsRecorder) RecordCacheLookup(tier, status string) {}

func TestCalculateEffectiveOutput(t *testing.T) {
	// 已知模型: 有效输出配额受上下文对半上限约束
	cfg := model.AIConfig{Provider: "ollama", Model: "deepseek-r1"}
	cfg.MaxTokens = 4096
	if got := CalculateEffectiveOutput(cfg); got != 4096 {
		t.Errorf("小配额预期原样保留 4096，实际: %d", got)
	}
	cfg.MaxTokens = 999999
	if got := CalculateEffectiveOutput(cfg); got != 32768 { // 65536/2
		t.Errorf("超大配额预期被钳制到 32768，实际: %d", got)
	}

	// 未知模型且未配置 MaxTokens: 回落到默认 fallback 规格 (ContextWindow 8192, MaxOutputTokens 4096)
	unknown := model.AIConfig{Provider: "ollama", Model: "totally-unknown-model-xyz"}
	if got := CalculateEffectiveOutput(unknown); got != 4096 {
		t.Errorf("未知模型默认配额预期按 fallback 规格 4096，实际: %d", got)
	}
}

func TestGetClusterTopology(t *testing.T) {
	// nil store 报错
	if _, err := GetClusterTopology(nil); err == nil {
		t.Fatal("nil store 预期返回错误")
	}

	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	// 空集群
	topo, err := GetClusterTopology(s)
	if err != nil {
		t.Fatalf("查询空集群失败: %v", err)
	}
	if topo["total_nodes"] != 0 {
		t.Errorf("空集群预期 0 节点，实际: %v", topo["total_nodes"])
	}

	// 写入一在线一离线节点
	if err := s.SaveNode(&model.Node{ID: "m1", Role: "manager", IP: "10.0.0.1", Port: 8080, Name: "mgr", Status: "online", StorageUsedBytes: 100}); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}
	if err := s.SaveNode(&model.Node{ID: "w1", Role: "worker", IP: "10.0.0.2", Port: 9001, Name: "wk1", Status: "offline", StorageUsedBytes: 2048}); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}
	topo, err = GetClusterTopology(s)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if topo["total_nodes"] != 2 || topo["online_nodes"] != 1 || topo["offline_nodes"] != 1 {
		t.Errorf("集群拓扑统计不符: %+v", topo)
	}
	// ListNodes 会基于归档真实占用重算 storage，此处仅为空目录 -> 0
	if got := topo["total_storage"].(int64); got != 0 {
		t.Errorf("空归档目录的节点总存储预期 0，实际: %v", topo["total_storage"])
	}
	nodes := topo["nodes"].([]map[string]interface{})
	if len(nodes) != 2 {
		t.Fatalf("节点列表数量不符: %+v", nodes)
	}
	sawManager := false
	for _, n := range nodes {
		if n["id"] == "m1" && n["role"] == "manager" {
			sawManager = true
		}
	}
	if !sawManager {
		t.Errorf("节点列表中未包含 m1 manager: %+v", nodes)
	}
}

func TestSingleFileAICacheManager_Invalidate(t *testing.T) {
	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	cm := NewSingleFileAICacheManager(s)
	key := "invalidate_case_key"
	rec := &model.SingleFileAICachedRecord{
		CacheKey:     key,
		ArchiveID:    "arc_inv",
		FilePath:     "osd.log",
		Status:       "completed",
		Prompt:       "p",
		FinalContent: "c",
	}
	if err := cm.Put(rec); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if _, ok := cm.Get(key); !ok {
		t.Fatal("写入后应可命中 L1 缓存")
	}

	// 空键不 panic
	cm.Invalidate("")

	cm.Invalidate(key)
	if _, ok := cm.Get(key); ok {
		t.Error("Invalidate 后 L1 缓存应未命中")
	}
}

func TestCopilotOrchestrator_RecoverInterruptedRuns(t *testing.T) {
	co := NewCopilotOrchestrator(nil, nil)

	running := newTestActiveRun("run_rec_001")
	completed := newTestActiveRun("run_rec_002")
	_, _, unsub := completed.Subscribe()
	_ = unsub
	if !completed.Complete(nil) {
		t.Fatal("预置 completed run 失败")
	}

	co.mu.Lock()
	co.runs = map[string]*ActiveRun{"run_rec_001": running, "run_rec_002": completed}
	co.activeSessions = map[string]string{"run_rec_001": "runs_sess_id"}
	co.mu.Unlock()

	co.RecoverInterruptedRuns()

	if running.GetStatus() != model.RunStatusInterrupted {
		t.Errorf("进行中的任务应转为 interrupted，实际: %s", running.GetStatus())
	}
	if !running.IsFinal() {
		t.Error("interrupted 应判定为终态")
	}
	if snap := running.Snapshot(); snap.CompletedAt.IsZero() {
		t.Error("interrupted 任务应记录完成时间戳")
	}
	if completed.GetStatus() != model.RunStatusCompleted {
		t.Errorf("已完成任务不应被改写，实际: %s", completed.GetStatus())
	}

	co.mu.RLock()
	busy := len(co.activeSessions)
	co.mu.RUnlock()
	if busy != 0 {
		t.Errorf("恢复后忙碌会话应清空，实际: %d", busy)
	}
}

func TestService_ScanMetricAnomalies(t *testing.T) {
	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()
	svc, err := NewService(s, model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: "http://127.0.0.1:1", Model: "m1", TimeoutSec: 5})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	// 空 extractPath 直接返回空
	if out := svc.scanMetricAnomalies(""); len(out) != 0 {
		t.Errorf("空路径预期无突变，实际: %+v", out)
	}

	// 解压目录中包含 iostat 日志
	dir := t.TempDir()
	content := "Time: 10:02:00\n" +
		"Device      r/s   await  util\n" +
		"nvme1n1     88    2500.5 99.50\n"
	if err := os.WriteFile(filepath.Join(dir, "tenant_iostat_1024.log"), []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	out := svc.scanMetricAnomalies(dir)
	if len(out) == 0 {
		t.Fatal("预期扫描出 iostat 指标突变")
	}
	found := false
	for _, a := range out {
		if strings.Contains(a.Device, "nvme1n1") {
			found = true
		}
	}
	if !found {
		t.Errorf("突变应来自 nvme1n1: %+v", out)
	}
}
