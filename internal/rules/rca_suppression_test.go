package rules

import (
	"dist-log-analyzer/internal/model"
	"testing"
)

// TestRCACrossLayerSuppression 验证跨层拓扑抑制: 底层硬件故障 (L1) 自动抑制上层计算节点报错 (L5) 与网关限流 (L4)
func TestRCACrossLayerSuppression(t *testing.T) {
	report := &model.DiagnosisReport{
		Events: []model.DiagnosisEvent{
			{
				ID:             "evt-1",
				RuleID:         "rule-disk-err",
				RuleName:       "底层物理磁盘坏道或介质错误",
				Severity:       model.SeverityCritical,
				StorageType:    "Generic",
				Layer:          model.LayerHardware, // L1
				Role:           model.RuleRoleOrigin,
				Timestamp:      "2026-09-18 09:15:00",
				MatchedContent: "Buffer I/O error on dev sda",
			},
			{
				ID:             "evt-2",
				RuleID:         "rule-compute-blocked",
				RuleName:       "计算节点进程阻塞挂起超时",
				Severity:       model.SeverityCritical,
				StorageType:    "Generic",
				Layer:          model.LayerCompute, // L5
				Role:           model.RuleRoleSymptom,
				Timestamp:      "2026-09-18 09:15:05",
				MatchedContent: "INFO: task blocked for more than 120 seconds",
			},
			{
				ID:             "evt-3",
				RuleID:         "rule-qos-fail",
				RuleName:       "BLOCK LUN QoS令牌获取失败",
				Severity:       model.SeverityCritical,
				StorageType:    "BLOCK",
				Layer:          model.LayerStorageAccess, // L4
				Role:           model.RuleRoleSymptom,
				Timestamp:      "2026-09-18 09:15:03",
				MatchedContent: "Fail to get node qos token retVal(-1)",
			},
		},
	}

	ArbitrateReportEvents(report, nil)

	if len(report.RootCauses) != 1 {
		t.Fatalf("期望仅评选出 1 项核心根因，实际评选出 %d 项", len(report.RootCauses))
	}
	root := report.RootCauses[0]
	if root.RuleID != "rule-disk-err" {
		t.Fatalf("期望核心根因为 rule-disk-err，实际为: %s", root.RuleName)
	}

	// 检查事件状态回写
	for _, ev := range report.Events {
		if ev.RuleID == "rule-disk-err" {
			if !ev.IsRootCause || ev.Suppressed {
				t.Fatalf("底层磁盘故障应该为根因且未被抑制，实际: IsRootCause=%v, Suppressed=%v", ev.IsRootCause, ev.Suppressed)
			}
		} else {
			if !ev.Suppressed {
				t.Fatalf("上层次生报错【%s】应该被抑制收敛，实际未被抑制", ev.RuleName)
			}
			if ev.SuppressedByRule != "底层物理磁盘坏道或介质错误" {
				t.Fatalf("期望 SuppressedByRule 为底层物理磁盘，实际为: %s", ev.SuppressedByRule)
			}
		}
	}

	if report.SuppressedCount != 2 {
		t.Fatalf("期望 SuppressedCount 为 2，实际为: %d", report.SuppressedCount)
	}
	t.Logf("✔ 跨层拓扑自底向上抑制测试通过: 根因=%s, 抑制次生数=%d", root.RuleName, report.SuppressedCount)
}

// TestRCAIntraLayerArbitration 验证同层因果仲裁: 原发型 (Origin) 自动抑制反压现象型 (Symptom)
func TestRCAIntraLayerArbitration(t *testing.T) {
	report := &model.DiagnosisReport{
		Events: []model.DiagnosisEvent{
			{
				ID:             "evt-10",
				RuleID:         "rule-index-err",
				RuleName:       "BLOCK 读index失败",
				Severity:       model.SeverityCritical,
				StorageType:    "BLOCK",
				Layer:          model.LayerStorageAccess,
				Role:           model.RuleRoleOrigin, // 原发型
				Timestamp:      "2026-09-18 10:00:00",
				MatchedContent: "Read from index failed result: 1",
			},
			{
				ID:             "evt-11",
				RuleID:         "rule-qos-token",
				RuleName:       "BLOCK LUN QoS令牌获取失败",
				Severity:       model.SeverityCritical,
				StorageType:    "BLOCK",
				Layer:          model.LayerStorageAccess,
				Role:           model.RuleRoleSymptom, // 反压现象型
				Timestamp:      "2026-09-18 10:00:02",
				MatchedContent: "Fail to get node qos token",
			},
		},
	}

	ArbitrateReportEvents(report, nil)

	if len(report.RootCauses) != 1 {
		t.Fatalf("期望同层仲裁评选出 1 项根因，实际: %d", len(report.RootCauses))
	}
	if report.RootCauses[0].RuleID != "rule-index-err" {
		t.Fatalf("期望原发型 rule-index-err 胜出，实际: %s", report.RootCauses[0].RuleName)
	}

	for _, ev := range report.Events {
		if ev.RuleID == "rule-qos-token" && !ev.Suppressed {
			t.Fatalf("期望同层反压现象型 rule-qos-token 被抑制")
		}
	}
	t.Logf("✔ 同层原发型抑制反压现象型测试通过！")
}

// TestRCAFirstSeenPriority 验证同层同角色时，首发时间早的胜出
func TestRCAFirstSeenPriority(t *testing.T) {
	report := &model.DiagnosisReport{
		Events: []model.DiagnosisEvent{
			{
				ID:             "evt-later",
				RuleID:         "rule-later",
				RuleName:       "OSD异常退出崩溃",
				Severity:       model.SeverityCritical,
				StorageType:    "Ceph",
				Layer:          model.LayerStorageCore,
				Role:           model.RuleRoleOrigin,
				Timestamp:      "2026-09-18 11:20:05",
				MatchedContent: "osd.3 down",
			},
			{
				ID:             "evt-first",
				RuleID:         "rule-first",
				RuleName:       "OSD心跳严重超时",
				Severity:       model.SeverityCritical,
				StorageType:    "Ceph",
				Layer:          model.LayerStorageCore,
				Role:           model.RuleRoleOrigin,
				Timestamp:      "2026-09-18 11:20:00", // 先发生 5 秒
				MatchedContent: "heartbeat timeout on osd.3",
			},
		},
	}

	ArbitrateReportEvents(report, nil)

	if len(report.RootCauses) != 1 {
		t.Fatalf("期望评选出 1 项首发根因，实际: %d", len(report.RootCauses))
	}
	if report.RootCauses[0].RuleID != "rule-first" {
		t.Fatalf("期望先发规则 rule-first 胜出，实际: %s", report.RootCauses[0].RuleName)
	}
	t.Logf("✔ 同层首发时序仲裁测试通过！")
}

// TestRCAMultiRootCausePreservation 验证多根因保护: 独立并列并发严重故障不相互误杀
func TestRCAMultiRootCausePreservation(t *testing.T) {
	report := &model.DiagnosisReport{
		Events: []model.DiagnosisEvent{
			{
				ID:             "evt-disk",
				RuleID:         "rule-disk",
				RuleName:       "物理磁盘损坏",
				Severity:       model.SeverityCritical,
				StorageType:    "Generic",
				Layer:          model.LayerHardware, // 磁盘
				Role:           model.RuleRoleOrigin,
				Timestamp:      "2026-09-18 12:00:00",
				MatchedContent: "Buffer I/O error on dev sda",
			},
			{
				ID:             "evt-nic",
				RuleID:         "rule-nic",
				RuleName:       "物理网卡链路断开",
				Severity:       model.SeverityCritical,
				StorageType:    "Generic",
				Layer:          model.LayerHardware, // 网卡
				Role:           model.RuleRoleOrigin,
				Timestamp:      "2026-09-18 12:00:00",
				MatchedContent: "nic eth0 link is down",
			},
		},
	}

	ArbitrateReportEvents(report, nil)

	if len(report.RootCauses) != 2 {
		t.Fatalf("期望独立硬件故障保留为 2 项并列根因，实际保留: %d", len(report.RootCauses))
	}
	t.Logf("✔ 独立并发双根因保护测试通过！")
}

// TestRCAAutoInference 验证未设置 Layer 与 Role 的老规则自动推断
func TestRCAAutoInference(t *testing.T) {
	layer, role := model.InferRuleLayerAndRole("Linux内核内存耗尽", "kernel: Out of memory: Kill process", "Generic", "系统发生OOM")
	if layer != model.LayerKernel || role != model.RuleRoleOrigin {
		t.Fatalf("期望推断为 L2 内核原发型，实际: layer=%d, role=%s", layer, role)
	}

	layer, role = model.InferRuleLayerAndRole("BLOCK QoS限流", "Fail to get node qos token", "BLOCK", "令牌获取失败")
	if layer != model.LayerStorageAccess || role != model.RuleRoleSymptom {
		t.Fatalf("期望推断为 L4 存储网关次生型，实际: layer=%d, role=%s", layer, role)
	}

	layer, role = model.InferRuleLayerAndRole("宿主机任务阻塞超时", "task blocked for more than 120 seconds", "Generic", "I/O挂起")
	if layer != model.LayerCompute || role != model.RuleRoleSymptom {
		t.Fatalf("期望推断为 L5 计算层次生型，实际: layer=%d, role=%s", layer, role)
	}
	t.Logf("✔ 老规则智能推断测试全部通过！")
}
