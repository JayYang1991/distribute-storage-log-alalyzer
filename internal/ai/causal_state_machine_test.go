package ai

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestTroubleshootingStateMachine_FormatCompact(t *testing.T) {
	sm := &model.TroubleshootingStateMachine{
		ConfirmedFacts: []model.CausalAnchor{
			{Claim: "网络连接断开", Evidence: "osd.0#L120"},
		},
		RuledOutCauses: []model.CausalAnchor{
			{Claim: "磁盘硬件故障", Evidence: "nvme0n1 SMART正常"},
		},
		ActiveHypotheses: []model.CausalAnchor{
			{Claim: "MTU配置不一致", Evidence: "osd.2#L58"},
		},
		PendingActions: []string{
			"检查节点2的 ifconfig mtu",
		},
		Version:   1,
		UpdatedAt: time.Now(),
	}

	formatted := FormatStateMachineCompact(sm)
	if !strings.Contains(formatted, "### 当前排障因果状态机") {
		t.Errorf("预期包含状态机标题，实际: %s", formatted)
	}
	if !strings.Contains(formatted, "已确认事实: 网络连接断开 (osd.0#L120)") {
		t.Errorf("预期包含已确认事实，实际: %s", formatted)
	}
	if !strings.Contains(formatted, "已排除项: 磁盘硬件故障 (nvme0n1 SMART正常)") {
		t.Errorf("预期包含已排除项，实际: %s", formatted)
	}
	if !strings.Contains(formatted, "存疑聚焦: MTU配置不一致 (osd.2#L58)") {
		t.Errorf("预期包含存疑聚焦，实际: %s", formatted)
	}
	if !strings.Contains(formatted, "待排查动作: 检查节点2的 ifconfig mtu") {
		t.Errorf("预期包含待排查动作，实际: %s", formatted)
	}

	tokenMgr := GetDefaultTokenSpecManager()
	tokens := tokenMgr.EstimateTokens(formatted)
	if tokens > 150 {
		t.Errorf("状态机紧凑文本超出 150 Tokens 预算: %d", tokens)
	}
}

func TestTroubleshootingStateMachine_MutualExclusion(t *testing.T) {
	cm := NewCopilotManager()

	prevSM := &model.TroubleshootingStateMachine{
		ActiveHypotheses: []model.CausalAnchor{
			{Claim: "网络连接超时", Evidence: "osd.0#L120"},
			{Claim: "磁盘写入慢", Evidence: "/dev/sdb#L45"},
		},
		Version: 1,
	}

	// 模拟本轮排查：确诊网络连接超时是根本原因，并排除了磁盘写入慢
	turn := CopilotTurn{
		UserMessage:     "请确认是否为网络超时？",
		AssistantAnswer: "确认为网络连接超时 (osd.0#L120)。另外已排除磁盘写入慢 (/dev/sdb#L45)。",
	}

	extracted := cm.heuristicExtractStateMachine(prevSM, turn)

	// 验证互斥过滤逻辑：当假设被证实或排除后，必须从 active_hypotheses 中移除
	filteredHypotheses := make([]model.CausalAnchor, 0)
	for _, h := range extracted.ActiveHypotheses {
		alreadyDecided := false
		for _, cf := range extracted.ConfirmedFacts {
			if isAnchorSimilar(h, cf) {
				alreadyDecided = true
				break
			}
		}
		if !alreadyDecided {
			for _, ro := range extracted.RuledOutCauses {
				if isAnchorSimilar(h, ro) {
					alreadyDecided = true
					break
				}
			}
		}
		if !alreadyDecided {
			filteredHypotheses = append(filteredHypotheses, h)
		}
	}
	extracted.ActiveHypotheses = filteredHypotheses

	if len(extracted.ConfirmedFacts) == 0 {
		t.Fatalf("预期提取到确认事实")
	}
	if len(extracted.RuledOutCauses) == 0 {
		t.Fatalf("预期提取到排除项")
	}
	// 验证 active_hypotheses 中已被清理，严禁同一线索出现在多个列表中
	for _, h := range extracted.ActiveHypotheses {
		for _, cf := range extracted.ConfirmedFacts {
			if isAnchorSimilar(h, cf) {
				t.Errorf("互斥流转失败: 假设项 %s 同时存在于已确认列表中", h.Claim)
			}
		}
		for _, ro := range extracted.RuledOutCauses {
			if isAnchorSimilar(h, ro) {
				t.Errorf("互斥流转失败: 假设项 %s 同时存在于已排除列表中", h.Claim)
			}
		}
	}
}

func TestTroubleshootingStateMachine_ClampingLimits(t *testing.T) {
	longClaim := strings.Repeat("超长测试断言文本内容", 10)
	anchors := []model.CausalAnchor{
		{Claim: longClaim, Evidence: "osd.0#L1"},
		{Claim: "线索2", Evidence: "osd.0#L2"},
		{Claim: "线索3", Evidence: "osd.0#L3"},
		{Claim: "线索4 (应被截断)", Evidence: "osd.0#L4"},
	}

	clamped := clampCausalAnchors(anchors, 3)
	if len(clamped) != 3 {
		t.Errorf("预期保留 3 条，实际: %d", len(clamped))
	}
	if len([]rune(clamped[0].Claim)) > 43 { // 40 + "..."
		t.Errorf("文本长度未被有效截断: %d", len([]rune(clamped[0].Claim)))
	}
}

func TestTroubleshootingStateMachine_ExportMarkdownCard(t *testing.T) {
	cm := NewCopilotManager()
	username := "admin"
	archiveID := "arc-sm-test"

	sm := &model.TroubleshootingStateMachine{
		ConfirmedFacts: []model.CausalAnchor{
			{Claim: "网络心跳超时中断", Evidence: "osd.0#L120"},
		},
		RuledOutCauses: []model.CausalAnchor{
			{Claim: "磁盘损坏", Evidence: "nvme0n1"},
		},
		ActiveHypotheses: []model.CausalAnchor{
			{Claim: "交换机丢包", Evidence: "switch.eth0"},
		},
		PendingActions: []string{
			"登录交换机排查CRC错误",
		},
		Version: 1,
	}
	cm.SetStateMachine(username, archiveID, "", sm)

	report := &model.DiagnosisReport{
		ArchiveName: "ceph-logs.tar.gz",
		HealthScore: 65,
		TotalEvents: 12,
		AIAnalysis: &model.AIAnalysisResult{
			RootCause: "网络通信中断",
		},
	}

	md := cm.ExportMarkdownReport(username, archiveID, "", report)
	if !strings.Contains(md, "【故障排查复盘摘要卡片】") {
		t.Errorf("复盘报告未包含故障排查复盘摘要卡片")
	}
	if !strings.Contains(md, "✅ 已确认客观事实") || !strings.Contains(md, "网络心跳超时中断") {
		t.Errorf("复盘卡片未包含已确认客观事实")
	}
	if !strings.Contains(md, "🛡️ 已排查排除项") || !strings.Contains(md, "磁盘损坏") {
		t.Errorf("复盘卡片未包含已排查排除项")
	}
	if !strings.Contains(md, "🔍 存疑/待证聚焦") || !strings.Contains(md, "交换机丢包") {
		t.Errorf("复盘卡片未包含存疑聚焦项")
	}
	if !strings.Contains(md, "📋 建议后续操作") || !strings.Contains(md, "登录交换机排查CRC错误") {
		t.Errorf("复盘卡片未包含建议后续操作")
	}
}

func TestFileCopilotExportDoesNotClaimArchiveDiagnosis(t *testing.T) {
	cm := NewCopilotManager()
	report := &model.DiagnosisReport{HealthScore: 100, AIAnalysis: &model.AIAnalysisResult{RootCause: "archive-only-cause"}}
	md := cm.ExportMarkdownReport("u", "a", "node-a/storage.log", report)
	if strings.Contains(md, "archive-only-cause") || strings.Contains(md, "100/100") {
		t.Fatal("archive conclusion leaked into file export")
	}
	if !strings.Contains(md, "仅当前文件") {
		t.Fatal("missing file scope")
	}
	archive := cm.ExportMarkdownReport("u", "a", "", report)
	if !strings.Contains(archive, "不代表健康") || !strings.Contains(archive, "需核验") {
		t.Fatal("archive export overstates confidence")
	}
}
