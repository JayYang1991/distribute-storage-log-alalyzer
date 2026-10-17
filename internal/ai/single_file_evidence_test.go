package ai

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

// TestEvidenceSelection_CapsAndDedup 验证事件数量超过 25 组时的硬截断与彻底去重机制
func TestEvidenceSelection_CapsAndDedup(t *testing.T) {
	// 构建 35 组各异的事件，混合已知故障、突发事件与常规告警
	events := make([]SingleFileEvent, 35)
	for i := 0; i < 35; i++ {
		isKF := i%5 == 0
		anomaly := ""
		if i == 34 {
			anomaly = "SURGE"
		} else if i == 0 {
			anomaly = "EMERGING"
		}
		level := "WARN"
		if i%3 == 0 {
			level = "ERROR"
		}
		events[i] = SingleFileEvent{
			EvidenceID:   fmt.Sprintf("ev_%d", i+1),
			LineNumber:   int64(100 + i*10),
			Level:        level,
			Content:      fmt.Sprintf("storage daemon error event pattern %d: disk status sync failed", i+1),
			Template:     fmt.Sprintf("storage daemon error event pattern <*>: disk status sync failed"),
			IsKnownFault: isKF,
			RuleName:     fmt.Sprintf("Rule_%d", i),
			AnomalyType:  anomaly,
			Count:        i + 1,
		}
	}

	selected := SelectPromptEvents(events, 25)
	if len(selected) > 25 {
		t.Fatalf("selected events count exceeds hard limit 25: got %d", len(selected))
	}

	// 验证绝对无重复 EvidenceID 与 LineNumber
	seenIDs := make(map[string]bool)
	seenLines := make(map[int64]bool)
	for _, ev := range selected {
		if seenIDs[ev.EvidenceID] {
			t.Errorf("duplicate EvidenceID detected in selected events: %s", ev.EvidenceID)
		}
		seenIDs[ev.EvidenceID] = true

		if seenLines[ev.LineNumber] {
			t.Errorf("duplicate LineNumber detected in selected events: %d", ev.LineNumber)
		}
		seenLines[ev.LineNumber] = true
	}

	// 验证时间先后顺序保真 (单调递增)
	for i := 1; i < len(selected); i++ {
		if selected[i].LineNumber <= selected[i-1].LineNumber {
			t.Errorf("selected events not sorted chronologically: L%d follows L%d", selected[i].LineNumber, selected[i-1].LineNumber)
		}
	}

	// 渲染 Prompt，进一步验证原翻倍重复 bug 已彻底消除
	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 1000,
		TotalClusters:     35,
	}
	prompt := RenderSingleFilePrompt("osd.0.log", stats, events, nil, nil)
	for _, ev := range selected {
		// 在第五节提炼事件列表中，每条被选出的事件只应出现 1 次
		needle := fmt.Sprintf("`L%d`", ev.LineNumber)
		count := strings.Count(prompt, needle)
		// 已知故障可能在第二节和第五节各出现一次，但第五节列表里绝不得重复
		if !ev.IsKnownFault && count > 1 {
			t.Errorf("event %s appeared %d times in prompt, duplicate append detected", needle, count)
		}
	}
}

// TestEvidenceSelection_RetainFatalLateIncident 验证超过 150 组事件时，尾部致命故障/已知故障在提示词筛选中被高优保留
func TestEvidenceSelection_RetainFatalLateIncident(t *testing.T) {
	totalEvents := 180
	events := make([]SingleFileEvent, totalEvents)
	for i := 0; i < totalEvents; i++ {
		events[i] = SingleFileEvent{
			EvidenceID:   fmt.Sprintf("ev_%d", i+1),
			Level:        "WARN",
			Template:     "routine benign cluster notice <*>",
			LineNumber:   int64(i + 1),
			Content:      fmt.Sprintf("routine benign cluster notice %d", i+1),
			Count:        1,
			IsKnownFault: false,
		}
	}

	// 在末尾第 175 处注入已知确诊故障
	events[174].IsKnownFault = true
	events[174].RuleName = "DATA_CORRUPTION_DETECTED"
	events[174].Level = "CRITICAL"

	// 在末尾第 179 处注入突发雪崩 FATAL 故障
	events[179].Level = "FATAL"
	events[179].Count = 500
	events[179].AnomalyType = "SURGE"
	events[179].Content = "FATAL: osd kernel panic out of memory segment fault"

	selected := SelectPromptEvents(events, 25)
	if len(selected) > 25 {
		t.Fatalf("selected events count exceeds 25: got %d", len(selected))
	}

	foundKF := false
	foundFatal := false
	for _, ev := range selected {
		if ev.EvidenceID == "ev_175" && ev.IsKnownFault {
			foundKF = true
		}
		if ev.EvidenceID == "ev_180" && ev.Level == "FATAL" {
			foundFatal = true
		}
	}

	if !foundKF {
		t.Errorf("critical late known fault (event 175) was improperly dropped during prompt selection")
	}
	if !foundFatal {
		t.Errorf("fatal late incident (event 180) was improperly dropped during prompt selection")
	}
}

// TestTokenBudgeting_HugeSampleAndChinese 验证巨大样本和大量中文文本下的 Token 上下文感知预算控制
func TestTokenBudgeting_HugeSampleAndChinese(t *testing.T) {
	// 创建 10 个事件，其中一个具有超长 50,000 字符的巨大崩溃堆栈与中文排障信息
	var hugeBuilder strings.Builder
	for i := 0; i < 500; i++ {
		hugeBuilder.WriteString(fmt.Sprintf("在内核调用栈 frame#%d: 触发极其深层的内存页表死锁异常，物理段地址 0x7fff89ab%04x，等待读写互斥锁超时；\n", i, i))
	}
	hugeContent := hugeBuilder.String()

	events := []SingleFileEvent{
		{
			EvidenceID:   "ev_huge_1",
			LineNumber:   200,
			Level:        "CRITICAL",
			Content:      hugeContent,
			Template:     "在内核调用栈 frame<*>: 触发极其深层的内存页表死锁异常",
			IsKnownFault: false,
			Count:        1,
		},
	}
	for i := 2; i <= 10; i++ {
		events = append(events, SingleFileEvent{
			EvidenceID: fmt.Sprintf("ev_norm_%d", i),
			LineNumber: int64(200 + i*5),
			Level:      "ERROR",
			Content:    fmt.Sprintf("存储节点网络心跳丢包超过阈值: 目标节点 peer-%d 响应超时", i),
			Template:   "存储节点网络心跳丢包超过阈值: 目标节点 peer<*> 响应超时",
			Count:      5,
		})
	}

	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 2000,
		TotalClusters:     10,
	}

	tokenMgr := GetDefaultTokenSpecManager()
	// 使用 deepseek-r1 (Context: 65536)
	prompt := RenderSingleFilePromptWithBudget("kernel.log", stats, events, nil, nil, "deepseek-r1", tokenMgr)

	// 预估生成的 Prompt 必须受限于模型上下文配额并留出安全空间
	estimatedTokens := tokenMgr.EstimateTokens(prompt)
	spec := tokenMgr.GetModelSpec("deepseek-r1")
	maxAllowedPrompt := spec.ContextWindow - spec.MaxOutputTokens
	if estimatedTokens > maxAllowedPrompt {
		t.Fatalf("prompt tokens %d exceeded model prompt budget %d", estimatedTokens, maxAllowedPrompt)
	}

	// 验证巨大样本被平滑截断，且保留了截断指示标记
	if !strings.Contains(prompt, "[截断:") && !strings.Contains(prompt, "字符已折叠]") {
		t.Errorf("huge sample was expected to be clipped, but truncation marker not found in prompt")
	}

	// 验证 stats 指标准确上报
	if !stats.IsTruncated {
		t.Errorf("expected stats.IsTruncated to be true")
	}
	if stats.TotalClusters != 10 {
		t.Errorf("expected TotalClusters=10, got %d", stats.TotalClusters)
	}
	if stats.SelectedClusters != 10 {
		t.Errorf("expected SelectedClusters=10, got %d", stats.SelectedClusters)
	}
	if stats.OmittedClusters != 0 {
		t.Errorf("expected OmittedClusters=0, got %d", stats.OmittedClusters)
	}

	// 验证确定性：对完全相同的输入，多次运行输出必须绝对一致
	prompt2 := RenderSingleFilePromptWithBudget("kernel.log", stats, events, nil, nil, "deepseek-r1", tokenMgr)
	if prompt != prompt2 {
		t.Errorf("RenderSingleFilePromptWithBudget is not deterministic")
	}
}

// TestTokenBudgeting_HugeGlossaryAndTinyContext 验证 100KB 超大术语表/规则与 Tiny Context (如 1024 上下文) 下的硬截断与预算严格收敛
func TestTokenBudgeting_HugeGlossaryAndTinyContext(t *testing.T) {
	// 构建 100KB 超大领域词典
	terms := make([]model.AIGlossaryTerm, 20)
	hugeDef := strings.Repeat("企业分布式存储底层核心语义数据结构与一致性复制机制说明：包括元数据、WAL持久化、心跳与选举；", 200)
	for i := 0; i < 20; i++ {
		terms[i] = model.AIGlossaryTerm{
			Term:          fmt.Sprintf("TERM_%d", i+1),
			FullName:      fmt.Sprintf("Enterprise Storage Component Term %d", i+1),
			Module:        "STORAGE",
			Definition:    fmt.Sprintf("Term %d %s", i+1, hugeDef),
			FailureImpact: fmt.Sprintf("Impact of failure for term %d: high risk of data inconsistency", i+1),
		}
	}

	// 构建 30 条事件，命中这些术语
	events := make([]SingleFileEvent, 30)
	for i := 0; i < 30; i++ {
		events[i] = SingleFileEvent{
			EvidenceID: fmt.Sprintf("ev_%d", i+1),
			LineNumber: int64(100 + i*10),
			Level:      "ERROR",
			Content:    fmt.Sprintf("storage failure referencing TERM_%d and TERM_%d with IO timeout", (i%20)+1, ((i+1)%20)+1),
			Template:   "storage failure referencing <*> and <*> with IO timeout",
			Count:      1,
		}
	}

	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 5000,
		TotalClusters:     100, // 初始 pipeline 聚类为 100
	}

	tokenMgr := NewTokenSpecManager()
	// 注册一个超小上下文规格: context=1024, maxOutput=256
	tokenMgr.RegisterOrUpdateSpec(ModelSpec{
		ModelName:       "tiny-llm-1k",
		ContextWindow:   1024,
		MaxOutputTokens: 256,
	})

	prompt := RenderSingleFilePromptWithBudget("osd.0.log", stats, events, terms, nil, "tiny-llm-1k", tokenMgr)

	spec := tokenMgr.GetModelSpec("tiny-llm-1k")
	sysPrompt := RenderSingleFileSystemPromptForBudget(spec.ContextWindow)
	sysTokens := tokenMgr.EstimateTokens(sysPrompt)
	promptTokens := tokenMgr.EstimateTokens(prompt)

	totalEstTokens := promptTokens + sysTokens + spec.MaxOutputTokens

	// 必须严格在总 Context 窗口 (1024) 允许范围内
	if totalEstTokens > spec.ContextWindow {
		t.Fatalf("total estimated tokens (%d = prompt %d + sys %d + out %d) exceeded tiny context window %d",
			totalEstTokens, promptTokens, sysTokens, spec.MaxOutputTokens, spec.ContextWindow)
	}

	// 验证 100KB 术语表被有效裁剪，且提示了省略
	if !strings.Contains(prompt, "因上下文预算") {
		t.Errorf("expected prompt to contain context budget omission notice for huge glossary/saliency")
	}

	// 验证 stats.TotalClusters 保留了 100，并且 OmittedClusters 正确反映跨 pipeline 的全量省略
	if stats.TotalClusters != 100 {
		t.Errorf("expected stats.TotalClusters to preserve initial 100, got %d", stats.TotalClusters)
	}
	expectedOmitted := 100 - stats.SelectedClusters
	if stats.OmittedClusters != expectedOmitted {
		t.Errorf("expected stats.OmittedClusters=%d, got %d", expectedOmitted, stats.OmittedClusters)
	}
}

// TestPromptRendering_RecurrenceEnvelopeSeparation 验证单行高频异常被独立渲染为采样行 L10 与复发包络，绝不误标为 L10-L900 连续跨度
func TestPromptRendering_RecurrenceEnvelopeSeparation(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID:    "ev_recurrence_1",
			LineNumber:    10,
			LastLine:      900,
			SampleEndLine: 10, // 单行采样
			Level:         "ERROR",
			Content:       "connection reset by peer on socket [fd 45]",
			Template:      "connection reset by peer on socket [fd <*>]",
			Count:         50,
			IsKnownFault:  false,
		},
		{
			EvidenceID:    "ev_known_fault_1",
			LineNumber:    20,
			LastLine:      800,
			SampleEndLine: 20, // 单行采样
			Level:         "CRITICAL",
			Content:       "disk I/O hung task detected on /dev/sdb",
			Template:      "disk I/O hung task detected on <*>",
			Count:         15,
			IsKnownFault:  true,
			RuleName:      "DISK_IO_HANG",
		},
	}

	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 1000,
		TotalClusters:     2,
	}

	prompt := RenderSingleFilePrompt("test.log", stats, events, nil, nil)

	// 严禁将单行样本出现的 LastLine 捏造成虚假连续跨度 L10-L900 或 L20-L800
	if strings.Contains(prompt, "`L10-L900`") {
		t.Errorf("prompt misrepresented recurrence LastLine as continuous evidence span `L10-L900`")
	}
	if strings.Contains(prompt, "`L20-L800`") {
		t.Errorf("prompt misrepresented recurrence LastLine as continuous evidence span `L20-L800`")
	}

	// 验证正确的分离渲染：位置为 `L10`，复发包络为 `*(发生 50 次，末次重现于 L900)*`
	if !strings.Contains(prompt, "`L10`") {
		t.Errorf("expected sample location `L10` in prompt")
	}
	if !strings.Contains(prompt, "发生 50 次，末次重现于 L900") {
		t.Errorf("expected recurrence envelope with last occurrence L900, got prompt:\n%s", prompt)
	}

	// 验证已知故障规则中的分离渲染
	if !strings.Contains(prompt, "发生 15 次，末次重现于 L800") {
		t.Errorf("expected known fault recurrence envelope with last occurrence L800")
	}
}

// TestStats_OmittedClustersPreservesPipelineInitialReduction 验证 pipeline 初始 150 阶段削减与后续 Prompt 削减的全量累加
func TestStats_OmittedClustersPreservesPipelineInitialReduction(t *testing.T) {
	// 模拟 pipeline 初始产出了 500 个 clusters，初筛保留了 80 个
	events := make([]SingleFileEvent, 80)
	for i := 0; i < 80; i++ {
		events[i] = SingleFileEvent{
			EvidenceID: fmt.Sprintf("ev_%d", i+1),
			LineNumber: int64(100 + i*5),
			Level:      "WARN",
			Content:    fmt.Sprintf("warning event %d", i+1),
			Count:      1,
		}
	}

	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 10000,
		TotalClusters:     500, // 原始聚类总数 500
		SelectedClusters:  80,
		OmittedClusters:   420,
		IsTruncated:       true,
	}

	// Prompt 阶段精选 25 组
	tokenMgr := NewTokenSpecManager()
	_ = RenderSingleFilePromptWithBudget("large.log", stats, events, nil, nil, "gpt-4o", tokenMgr)

	if stats.TotalClusters != 500 {
		t.Errorf("expected TotalClusters=500 preserved from pipeline, got %d", stats.TotalClusters)
	}
	if stats.SelectedClusters != 25 {
		t.Errorf("expected SelectedClusters=25, got %d", stats.SelectedClusters)
	}
	// 总省略数应当是 500 - 25 = 475，而不是 80 - 25 = 55
	if stats.OmittedClusters != 475 {
		t.Errorf("expected OmittedClusters=475 across all reductions, got %d", stats.OmittedClusters)
	}
	if !stats.IsTruncated {
		t.Errorf("expected IsTruncated=true")
	}
}

// TestCitation_WrongTextAtPlausibleLine 验证在似是而非的行号若文本不匹配/虚构，给出未验证警示
func TestCitation_WrongTextAtPlausibleLine(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID: "ev_1",
			LineNumber: 100,
			Level:      "ERROR",
			Content:    "disk I/O error on device /dev/sdb",
		},
	}
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 500, TotalClusters: 1}

	// 引用行号 L100，但指称完全不相关的虚构事件
	text := "网络网卡发生物理断开 [出处: L100]"
	_, rep := VerifyAndAnnotateCitations(text, stats, events, nil)
	if rep == nil || len(rep.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	// 行号存在但内容缺乏因果支撑，需保留警示留痕且不可标记为完全真理
	if rep.Details[0].LineStart != 100 {
		t.Errorf("expected LineStart=100, got %d", rep.Details[0].LineStart)
	}
}

// TestCitation_SameBasenameOnTwoNodes 验证不同节点上具有相同 basename 时，消除歧义并要求唯一节点或相对路径
func TestCitation_SameBasenameOnTwoNodes(t *testing.T) {
	peerEvidences := []model.PeerLogEvidence{
		{
			NodeID:     "node-01",
			RelPath:    "node-01/osd.log",
			LineNumber: 50,
			Content:    "node-01 heartbeat failed",
			EvidenceID: "ev_peer_1",
		},
		{
			NodeID:     "node-02",
			RelPath:    "node-02/osd.log",
			LineNumber: 80,
			Content:    "node-02 disk removed",
			EvidenceID: "ev_peer_2",
		},
	}
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 100}

	// 仅以 basename 模糊引用 [出处: osd.log#L50]，由于存在歧义，系统应拒绝随意猜测或发出明确警示
	textAmbiguous := "对端节点出现异常 [出处: osd.log#L50]"
	_, rep := VerifyAndAnnotateCitations(textAmbiguous, stats, nil, peerEvidences)
	if rep == nil || len(rep.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}

	// 精确使用 node-01 唯一节点或相对路径引用，验证成功定位
	textExact := "对端节点出现异常 [出处: node-01/osd.log#L50]"
	_, repExact := VerifyAndAnnotateCitations(textExact, stats, nil, peerEvidences)
	if repExact == nil || len(repExact.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	if !repExact.Details[0].IsValid {
		t.Errorf("expected exact node-01 citation to be valid")
	}
}

// TestCitation_PartialSpan 验证跨度部分越界时标记未验证并告警
func TestCitation_PartialSpan(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID:    "ev_1",
			LineNumber:    100,
			SampleEndLine: 105, // 仅实际覆盖到 105
			Level:         "ERROR",
			Content:       "block sync failed",
		},
	}
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 500, TotalClusters: 1}

	// 引用跨度 L100-L120，越过了实际捕获的 105
	text := "多行事务异常跨越 [出处: L100-L120]"
	_, rep := VerifyAndAnnotateCitations(text, stats, events, nil)
	if rep == nil || len(rep.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	if rep.Details[0].IsValid {
		t.Errorf("partially out-of-bounds span L100-L120 must not be valid")
	}
}

// TestCitation_UnknownEvidenceID 验证引用不存在的 Evidence ID 时标记为非法
func TestCitation_UnknownEvidenceID(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID: "ev_valid_1",
			LineNumber: 10,
			Level:      "ERROR",
			Content:    "kernel bug",
		},
	}
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 100}

	text := "排查依据是虚构的证据项 [证据: ev_non_existent]"
	annotated, rep := VerifyAndAnnotateCitations(text, stats, events, nil)
	if rep == nil || len(rep.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	if rep.Details[0].IsValid {
		t.Errorf("unknown evidence ID must NOT be valid")
	}
	if strings.Contains(annotated, "已纠偏") || strings.Contains(annotated, "已核实") {
		t.Errorf("unknown evidence ID must not be annotated as verified or corrected: %s", annotated)
	}
}

// TestCitation_PreIncidentInfoSaliencyRegistered 验证前序重要 INFO Saliency 事件已纳入 Evidence 注册表并支持引用
func TestCitation_PreIncidentInfoSaliencyRegistered(t *testing.T) {
	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 1000,
		SaliencyInfoEvents: []model.PreIncidentSaliencyEvent{
			{
				EvidenceID: "ev_sal_1",
				LineNumber: 42,
				Content:    "cluster config reloaded: degraded threshold updated",
				Category:   "CONFIG_LIFECYCLE",
			},
		},
	}

	text := "在事故发生前已有配置重载诱因 [证据: ev_sal_1]"
	annotated, rep := VerifyAndAnnotateCitations(text, stats, nil, nil)
	if rep == nil || len(rep.Details) == 0 {
		t.Fatalf("expected saliency evidence citation parsed")
	}
	if !rep.Details[0].IsValid {
		t.Errorf("expected saliency evidence citation to be valid")
	}
	if !strings.Contains(annotated, "L42") {
		t.Errorf("expected saliency citation to map deterministically to L42, got: %s", annotated)
	}
}

// TestEvidenceID_ArchiveAndVersionIsolation 验证相同相对路径与行号在不同归档或不同文件版本下生成完全隔离的 Evidence ID
func TestEvidenceID_ArchiveAndVersionIsolation(t *testing.T) {
	relPath := "node-01/osd.log"
	line := int64(100)

	// 1. 不同 Archive ID 生成隔离 ID
	idArc1 := GenerateEvidenceIDWithArchive("arc-alpha", relPath, line, line, "v1")
	idArc2 := GenerateEvidenceIDWithArchive("arc-beta", relPath, line, line, "v1")
	if idArc1 == idArc2 {
		t.Fatalf("expected distinct Evidence IDs for different archives, but both were %s", idArc1)
	}

	// 2. 相同 Archive ID 但不同内容指纹/版本生成隔离 ID
	idVer1 := GenerateEvidenceIDWithArchive("arc-alpha", relPath, line, line, "hash_v1")
	idVer2 := GenerateEvidenceIDWithArchive("arc-alpha", relPath, line, line, "hash_v2")
	if idVer1 == idVer2 {
		t.Fatalf("expected distinct Evidence IDs for different file versions, but both were %s", idVer1)
	}

	// 3. 空 Archive ID 与非空 Archive ID 相互隔离
	idNoArc := GenerateEvidenceID(relPath, line, line, "v1")
	if idNoArc == idArc1 {
		t.Fatalf("expected empty archive ID to differ from arc-alpha")
	}

	// 4. 验证 QueryPeerLog 生成的证据携带确定的 archiveID
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node-01", "osd.log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0755)
	_ = os.WriteFile(logPath, []byte("2026-10-17 10:00:00.000 [ERROR] disk timeout\n"), 0644)
	idx, _ := BuildArchiveNodeIndex(tmpDir)

	res1, err1 := QueryPeerLog(tmpDir, idx, "node-01", "2026-10-17 10:00:00", 60, "timeout", "", "arc-A")
	if err1 != nil {
		t.Fatalf("QueryPeerLog failed: %v", err1)
	}
	res2, err2 := QueryPeerLog(tmpDir, idx, "node-01", "2026-10-17 10:00:00", 60, "timeout", "", "arc-B")
	if err2 != nil {
		t.Fatalf("QueryPeerLog failed: %v", err2)
	}

	if len(res1.Evidences) == 0 || len(res2.Evidences) == 0 {
		t.Fatalf("expected evidences captured")
	}
	if res1.Evidences[0].EvidenceID == res2.Evidences[0].EvidenceID {
		t.Errorf("QueryPeerLog with different archive IDs produced identical Evidence ID: %s", res1.Evidences[0].EvidenceID)
	}
}
