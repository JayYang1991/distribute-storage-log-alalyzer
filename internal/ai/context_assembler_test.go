package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestContextAssembler(t *testing.T) {
	glossary := GetDefaultGlossary()
	noiseRules := GetDefaultNoiseRules()

	ca := NewContextAssembler(AssemblerOptions{
		GlossaryTerms: glossary,
		NoiseRules:    noiseRules,
	})

	// 模拟混合了专有术语、业务流程和误打日志的真实诊断报告
	report := &model.DiagnosisReport{
		ArchiveID:   "arch-test-1",
		ArchiveName: "ceph-cluster-crash.tar.gz",
		HealthScore: 45,
		SummaryText: "集群检测到严重副本延迟与写入异常",
		Events: []model.DiagnosisEvent{
			// 1. 误打的假错误 (应该被过滤到 IgnoredNoises)
			{
				ID:             "ev-1",
				RuleName:       "ConfigMissing",
				Severity:       "ERROR",
				FilePath:       "client.log",
				LineNumber:     12,
				MatchedContent: "ERR: lease file not found, creating new one for session",
				Suggestion:     "请检查配置文件",
			},
			// 2. 真实严重错误：包含内部专有术语 CHUNK_SEAL
			{
				ID:             "ev-2",
				RuleName:       "ChunkSealTimeout",
				Severity:       "CRITICAL",
				FilePath:       "chunkserver-3.log",
				LineNumber:     891,
				MatchedContent: "failed to seal chunk 102941: timeout waiting for replica commit",
				Suggestion:     "检查从副本落盘延迟",
				Timestamp:      "2026-09-13 10:15:05",
			},
			// 3. 业务流程卡滞事件 (符合 PEER_WAL_COMMIT)
			{
				ID:             "ev-3",
				RuleName:       "PeerWalTimeout",
				Severity:       "FATAL",
				FilePath:       "chunkserver-3.log",
				LineNumber:     905,
				MatchedContent: "peer wal commit timeout on target node 192.168.1.13",
				Suggestion:     "检查物理磁盘健康",
				Timestamp:      "2026-09-13 10:15:06",
			},
		},
		AnalyzedAt: time.Now(),
	}

	res := ca.Assemble(report)

	// 1. 验证误报过滤
	if len(res.IgnoredNoises) != 1 {
		t.Fatalf("预期过滤 1 条误打日志，实际得到 %d 条: %v", len(res.IgnoredNoises), res.IgnoredNoises)
	}
	if !strings.Contains(res.IgnoredNoises[0], "lease file not found") {
		t.Errorf("过滤内容异常: %s", res.IgnoredNoises[0])
	}

	// 2. 验证清洗后的事件列表 (排除假告警后剩 2 条)
	if len(res.CleanedEvents) != 2 {
		t.Fatalf("预期保留 2 条真实事件，实际得到 %d 条", len(res.CleanedEvents))
	}

	// 3. 验证专有术语命中 (应该命中 CHUNK_SEAL 和 PEER_WAL_COMMIT)
	var foundSeal, foundWal bool
	for _, term := range res.MatchedTerms {
		if term.Term == "CHUNK_SEAL" {
			foundSeal = true
		}
		if term.Term == "PEER_WAL_COMMIT" {
			foundWal = true
		}
	}
	if !foundSeal {
		t.Errorf("未能成功识别专有术语 CHUNK_SEAL")
	}
	if !foundWal {
		t.Errorf("未能成功识别专有术语 PEER_WAL_COMMIT")
	}

	// 4. 验证 Prompt 与 SystemPrompt 内容完整度
	if !strings.Contains(res.Prompt, "CHUNK_SEAL") {
		t.Errorf("Prompt 未包含术语释义")
	}
	if !strings.Contains(res.Prompt, "已排除的【误打/良性干扰日志】") {
		t.Errorf("Prompt 未包含消噪说明")
	}
	if !strings.Contains(res.SystemPrompt, "【核心准则与防幻觉铁律】") || !strings.Contains(res.SystemPrompt, "【SRE 思维链 (CoT) 四步推演框架】") {
		t.Errorf("SystemPrompt 缺少防幻觉铁律或 CoT 推演框架: %s", res.SystemPrompt)
	}
	if strings.Contains(res.SystemPrompt, "suggested_actions") || strings.Contains(res.SystemPrompt, "可执行的专家处置行动方案") || strings.Contains(res.SystemPrompt, "结构化行动清单 JSON") {
		t.Errorf("SystemPrompt 不应再包含已移除的专家处置行动方案与结构化行动清单 JSON: %s", res.SystemPrompt)
	}
	if strings.Contains(res.Prompt, "可执行的专家处置行动方案") || strings.Contains(res.Prompt, "结构化行动清单 JSON") {
		t.Errorf("Prompt 不应再包含已移除的专家处置行动方案与结构化行动清单 JSON: %s", res.Prompt)
	}
}

func TestStreamingClient_ExternalLLM(t *testing.T) {
	var receivedSystemRole string
	var receivedSystemContent string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqPayload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqPayload)
		if len(reqPayload.Messages) > 0 {
			receivedSystemRole = reqPayload.Messages[0].Role
			receivedSystemContent = reqPayload.Messages[0].Content
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"### 故障时序传播链路\\n- 阶段1: IOHang\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"\\n### 根本原因分析\\n磁盘I/O响应超时\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Provider: "ollama",
		BaseURL:  ts.URL,
		Model:    "deepseek-r1:70b",
	})

	ca := NewContextAssembler(AssemblerOptions{
		GlossaryTerms: GetDefaultGlossary(),
		NoiseRules:    GetDefaultNoiseRules(),
	})

	rep := &model.DiagnosisReport{
		ArchiveName: "test.tar.gz",
		HealthScore: 60,
		Events: []model.DiagnosisEvent{
			{
				RuleName:       "IOHang",
				Severity:       "CRITICAL",
				MatchedContent: "peer wal commit timeout",
			},
		},
	}
	asm := ca.Assemble(rep)

	var streamOutput strings.Builder
	err := client.StreamChat(context.Background(), asm.Prompt, asm, func(chunk string) error {
		streamOutput.WriteString(chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	result := streamOutput.String()
	if !strings.Contains(result, "故障时序传播链路") {
		t.Errorf("输出未包含传播链路: %s", result)
	}
	if !strings.Contains(result, "根本原因分析") {
		t.Errorf("输出未包含根因分析: %s", result)
	}
	if receivedSystemRole != "system" {
		t.Errorf("expected received system role 'system', got '%s'", receivedSystemRole)
	}
	if !strings.Contains(receivedSystemContent, "【核心准则与防幻觉铁律】") {
		t.Errorf("expected received system content to contain anti-hallucination rules, got: %s", receivedSystemContent)
	}
}

func TestNoiseIndex_FilePathScope(t *testing.T) {
	rules := []model.AINoiseRule{
		{
			ID:              "rule-1",
			Pattern:         "heartbeat timeout probe",
			MatchType:       "exact",
			FilePathPattern: "osd.0.log",
			Reason:          "osd.0 专用抑制",
			Enabled:         true,
		},
		{
			ID:              "rule-2",
			Pattern:         "disk check slow",
			MatchType:       "contains",
			FilePathPattern: "/var/log/custom/mon.log",
			Reason:          "mon 全路径抑制",
			Enabled:         true,
		},
		{
			ID:              "rule-3",
			Pattern:         "global harmless warning",
			MatchType:       "exact",
			FilePathPattern: "*",
			Reason:          "全局抑制",
			Enabled:         true,
		},
	}

	idx := NewNoiseIndex(rules)

	// 1. 测试 osd.0.log 专属规则：在 osd.0.log 命中，在 osd.1.log 不命中
	hit, r := idx.Match("osd.0.log", "heartbeat timeout probe")
	if !hit || r.ID != "rule-1" {
		t.Fatalf("预期在 osd.0.log 命中 rule-1，实际 hit=%v", hit)
	}

	hit, _ = idx.Match("osd.1.log", "heartbeat timeout probe")
	if hit {
		t.Fatalf("预期在 osd.1.log 不应命中 rule-1")
	}

	// 2. 测试全路径专属规则
	hit, r = idx.Match("/var/log/custom/mon.log", "some prefix disk check slow details")
	if !hit || r.ID != "rule-2" {
		t.Fatalf("预期命中 rule-2，实际 hit=%v", hit)
	}

	hit, _ = idx.Match("/var/log/other/mon.log", "some prefix disk check slow details")
	// 注意 baseName 也是 mon.log，所以 baseName 也生效；但如果文件名不同则不生效
	hitDiff, _ := idx.Match("/var/log/other/client.log", "some prefix disk check slow details")
	if hitDiff {
		t.Fatalf("预期在 client.log 不应命中 mon 规则")
	}

	// 3. 全局规则在任何文件都命中
	hit, r = idx.Match("any_file.log", "global harmless warning")
	if !hit || r.ID != "rule-3" {
		t.Fatalf("预期全局命中 rule-3")
	}
}

func TestNoiseIndex_MatchTypes(t *testing.T) {
	rules := []model.AINoiseRule{
		{
			ID:        "r-exact",
			Pattern:   "failed to open cache db: ENOENT",
			MatchType: "exact",
			Enabled:   true,
		},
		{
			ID:        "r-norm",
			Pattern:   "heartbeat timeout to peer 192.168.1.100:6800 after 15s",
			MatchType: "normalized",
			Enabled:   true,
		},
		{
			ID:        "r-contains",
			Pattern:   "safely ignored sub-exception",
			MatchType: "contains",
			Enabled:   true,
		},
		{
			ID:        "r-prefix",
			Pattern:   "INFO: [PROBE]",
			MatchType: "prefix",
			Enabled:   true,
		},
		{
			ID:        "r-template",
			Pattern:   "[<*>][ERR][<*>][BAIZE][opflow_optimizer.c,<*>,OfoIsUpdateParamValid]print: <*> messages suppressed.OfoIsUpdateParamValid,line=<*>.",
			MatchType: "template",
			Enabled:   true,
		},
	}

	idx := NewNoiseIndex(rules)

	// Exact
	hit, _ := idx.Match("app.log", "failed to open cache db: ENOENT")
	if !hit {
		t.Errorf("exact 匹配失败")
	}

	// Normalized: 不同的 IP 和时间数值也能 O(1) 模板命中
	hit, r := idx.Match("app.log", "heartbeat timeout to peer 10.0.0.88:7900 after 30s")
	if !hit || r.ID != "r-norm" {
		t.Errorf("normalized 匹配失败, hit=%v", hit)
	}

	// Contains
	hit, _ = idx.Match("app.log", "2026-09-13 [WARN] thread 12 safely ignored sub-exception reported")
	if !hit {
		t.Errorf("contains 匹配失败")
	}

	// Prefix
	hit, _ = idx.Match("app.log", "INFO: [PROBE] checking disk health")
	if !hit {
		t.Errorf("prefix 匹配失败")
	}

	// Template (Drain聚类模板原生通配)
	hit, r = idx.Match("app.log", "[2026-09-30 08:00:00.123][ERR][14023][BAIZE][opflow_optimizer.c,120,OfoIsUpdateParamValid]print: 15 messages suppressed.OfoIsUpdateParamValid,line=120.")
	if !hit || r.ID != "r-template" {
		t.Errorf("template 聚类模板通配匹配失败, hit=%v", hit)
	}
}

// TestNoiseIndex_DrainClusterTemplateMatching 测试用户提出的聚类模板不经修改直接加入误报库的完整能力
func TestNoiseIndex_DrainClusterTemplateMatching(t *testing.T) {
	clusterTemplate := "[<*>][ERR][<*>][BAIZE][opflow_optimizer.c,<*>,OfoIsUpdateParamValid]print: <*> messages suppressed.OfoIsUpdateParamValid,line=<*>."

	rules := []model.AINoiseRule{
		{
			ID:              "rule-template-explicit",
			Pattern:         clusterTemplate,
			MatchType:       "template",
			FilePathPattern: "opflow*.log",
			Enabled:         true,
		},
		{
			ID:              "rule-template-auto-detect",
			Pattern:         "[<*>][WARN][<*>][STORAGE][cache.c,<*>] failed to flush key=<*>",
			MatchType:       "exact", // 用户若误选了 exact，系统检测到 <*> 也会智能自动兼容为 template
			FilePathPattern: "*",
			Enabled:         true,
		},
	}

	idx := NewNoiseIndex(rules)

	// 1. 验证目标日志文件完全命中（包含动态时间、动态线程号、动态行号、动态打印条数）
	realLog1 := "[2026-09-30 08:00:00.123][ERR][14023][BAIZE][opflow_optimizer.c,120,OfoIsUpdateParamValid]print: 15 messages suppressed.OfoIsUpdateParamValid,line=120."
	hit1, r1 := idx.Match("opflow_worker.log", realLog1)
	if !hit1 || r1.ID != "rule-template-explicit" {
		t.Fatalf("聚类模板直接添加到误报库应能精准命中真实日志，实际 hit=%v, rule=%+v", hit1, r1)
	}

	// 2. 验证另一条不同变量参数但属于同一聚类的真实日志同样命中
	realLog2 := "[2026-10-01 15:20:30.999][ERR][8888][BAIZE][opflow_optimizer.c,350,OfoIsUpdateParamValid]print: 999 messages suppressed.OfoIsUpdateParamValid,line=350."
	hit2, r2 := idx.Match("opflow_worker.log", realLog2)
	if !hit2 || r2.ID != "rule-template-explicit" {
		t.Fatalf("不同参数的同类日志应同样命中聚类模板规则，实际 hit=%v, rule=%+v", hit2, r2)
	}

	// 3. 验证作用文件过滤（匹配特定文件，不影响其他无关日志）
	hitOtherFile, _ := idx.Match("network.log", realLog1)
	if hitOtherFile {
		t.Fatalf("文件作用域限制在 opflow*.log，network.log 不应命中")
	}

	// 4. 验证误选 exact 时的自动识别与命中
	realWarnLog := "[2026-09-30 08:00:01][WARN][1001][STORAGE][cache.c,88] failed to flush key=session_abc_123"
	hitWarn, rWarn := idx.Match("any.log", realWarnLog)
	if !hitWarn || rWarn.ID != "rule-template-auto-detect" {
		t.Fatalf("包含 <*> 的规则在任何 match_type 下都应被智能升级为 template，实际 hit=%v, rule=%+v", hitWarn, rWarn)
	}

	// 5. 验证不相关日志绝不误判
	unrelatedLog := "[2026-09-30 08:00:00.123][ERR][14023][BAIZE][disk_manager.c,50,DiskInit] failed to initialize disk /dev/sdb"
	hitUnrelated, _ := idx.Match("opflow_worker.log", unrelatedLog)
	if hitUnrelated {
		t.Fatalf("无关日志不应命中聚类模板规则")
	}
}

// BenchmarkNoiseFiltering_50K_Rules 性能基准测试：
// 模拟在 50,000 条抑制规则的大规模生产环境下，消噪引擎的 O(1) 匹配性能
func BenchmarkNoiseFiltering_50K_Rules(b *testing.B) {
	const totalRules = 50000
	rules := make([]model.AINoiseRule, totalRules)
	for i := 0; i < totalRules; i++ {
		mType := "exact"
		if i%10 == 0 {
			mType = "normalized"
		}
		rules[i] = model.AINoiseRule{
			ID:              "noise-benchmark",
			Pattern:         "harmless known benign diagnostic message pattern #",
			MatchType:       mType,
			FilePathPattern: "osd.log",
			Enabled:         true,
		}
	}
	// 在第 49999 条插入命中规则
	targetMsg := "critical benign message with param 192.168.1.50 and seq 99999"
	rules[totalRules-1] = model.AINoiseRule{
		ID:              "target-noise",
		Pattern:         "critical benign message with param 10.0.0.1 and seq 12345",
		MatchType:       "normalized",
		FilePathPattern: "osd.log",
		Reason:          "50k命中目标",
		Enabled:         true,
	}

	idx := NewNoiseIndex(rules)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hit, r := idx.Match("osd.log", targetMsg)
		if !hit || r.ID != "target-noise" {
			b.Fatalf("50K 匹配异常")
		}
	}
}

// BenchmarkNoiseFiltering_50K_Exact 50,000 条规则下的精确 O(1) 匹配性能
func BenchmarkNoiseFiltering_50K_Exact(b *testing.B) {
	const totalRules = 50000
	rules := make([]model.AINoiseRule, totalRules)
	for i := 0; i < totalRules; i++ {
		rules[i] = model.AINoiseRule{
			ID:              "noise-benchmark",
			Pattern:         "harmless known benign diagnostic message pattern",
			MatchType:       "exact",
			FilePathPattern: "osd.log",
			Enabled:         true,
		}
	}
	rules[totalRules-1] = model.AINoiseRule{
		ID:              "target-noise",
		Pattern:         "critical benign message for exact match",
		MatchType:       "exact",
		FilePathPattern: "osd.log",
		Reason:          "50k命中目标",
		Enabled:         true,
	}

	idx := NewNoiseIndex(rules)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hit, r := idx.Match("osd.log", "critical benign message for exact match")
		if !hit || r.ID != "target-noise" {
			b.Fatalf("50K 精确匹配异常")
		}
	}
}

func TestContextAssembler_CausalRanking(t *testing.T) {
	ca := NewContextAssembler(AssemblerOptions{})

	report := &model.DiagnosisReport{
		ArchiveID:   "causal-test",
		ArchiveName: "cluster-io-hang.tar.gz",
		Events: []model.DiagnosisEvent{
			// 1. Cascading FATAL symptom (happened later, client timeout)
			{
				ID:             "ev-symptom-1",
				RuleName:       "ClientWriteTimeout",
				Severity:       "FATAL",
				Role:           model.RuleRoleSymptom,
				Layer:          5,
				Timestamp:      "10:02:00",
				FilePath:       "client.log",
				LineNumber:     100,
				MatchedContent: "client write timeout waiting for ack",
			},
			// 2. Origin WARN (happened earlier, disk write latency spike)
			{
				ID:             "ev-origin-1",
				RuleName:       "DiskIOWaitSpike",
				Severity:       "WARNING",
				Role:           model.RuleRoleOrigin,
				Layer:          1,
				Timestamp:      "10:01:45",
				FilePath:       "storage-node-2.log",
				LineNumber:     50,
				MatchedContent: "slow disk write latency 4500ms on /dev/sdb",
				IsRootCause:    true,
			},
		},
	}

	res := ca.Assemble(report)
	if !strings.Contains(res.Prompt, "【原发起因/底层故障事件 (Origin Events)】") {
		t.Errorf("expected Origin Events section in prompt")
	}
	if !strings.Contains(res.Prompt, "slow disk write latency 4500ms on /dev/sdb") {
		t.Errorf("expected disk latency origin event to be included in prompt")
	}
	if !strings.Contains(res.Prompt, "【次生反压/级联受害表象 (Symptom Events)】") {
		t.Errorf("expected Symptom Events section in prompt")
	}
	if !strings.Contains(res.Prompt, "client write timeout waiting for ack") {
		t.Errorf("expected client write timeout symptom event in prompt")
	}
}

func TestRCAIncludesNonRuleAnomalyEvidence(t *testing.T) {
	rep := &model.DiagnosisReport{HealthScore: 100, ObservedPatterns: []model.LogTemplate{
		{Level: "ERROR", Count: 22, SampleFile: "node-a/var/log/storage.log", SampleLine: 56, Sample: "journal commit timeout", Files: []string{"node-a/var/log/storage.log", "node-b/var/log/storage.log"}},
		{Level: "WARN", Count: 10, SampleFile: "node-b/var/log/storage.log", SampleLine: 1, Sample: "slow disk write"},
		{Level: "INFO", Sample: "ordinary informational message"},
	}}
	prompt := NewContextAssembler(AssemblerOptions{}).AssembleWithOptions(rep, []model.MetricAnomaly{
		{SourceFile: "node-a/var/log/iostat.log", Device: "/dev/sdb", MetricType: "%util", PeakValue: 95},
		{SourceFile: "node-b/var/log/iostat.log", Device: "/dev/sdb", MetricType: "%util", PeakValue: 95},
	}).DynamicUserPrompt
	for _, want := range []string{"node-a/var/log/storage.log:L56", "采样计数=22", "node-b/var/log/storage.log:L1", "journal commit timeout", "不能用来否定原始异常", "node-a/var/log/iostat.log", "node-b/var/log/iostat.log", "逐节点数量须另行核验"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("RCA missing %q", want)
		}
	}
	if strings.Contains(prompt, "日志整体平稳") || strings.Contains(prompt, "ordinary informational message") {
		t.Fatal("RCA contains unsupported health claim or unrelated sample")
	}
}
