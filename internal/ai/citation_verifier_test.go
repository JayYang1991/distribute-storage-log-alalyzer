package ai

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestCitationVerifier(t *testing.T) {
	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 1000,
	}

	events := []model.SingleFileEvent{
		{
			LineNumber: 102,
			LastLine:   105,
			Level:      "ERROR",
			Content:    "connection refused to peer 10.0.1.5",
		},
		{
			LineNumber: 350,
			LastLine:   350,
			Level:      "CRITICAL",
			Content:    "disk I/O hang on /dev/sdb1",
		},
	}

	// 测试场景 1：完全精确匹配
	t.Run("ExactMatch", func(t *testing.T) {
		input := "组件在第 350 行发生严重磁盘挂起 [出处: L350]，导致后续任务阻塞。"
		annotated, report := VerifyAndAnnotateCitations(input, stats, events)

		if report.TotalCitations != 1 || report.ValidCitations != 1 || report.HallucinatedCitations != 0 {
			t.Errorf("Report stats mismatch: %+v", report)
		}
		if report.AccuracyRate != 100.0 {
			t.Errorf("AccuracyRate = %.1f, expected 100.0", report.AccuracyRate)
		}
		if !strings.Contains(annotated, "[出处: L350]") {
			t.Errorf("Output unexpected: %s", annotated)
		}
	})

	// 测试场景 2：跨度内静默纠偏（前端极简，无原引暴露；后台留痕）
	t.Run("SilentCorrection", func(t *testing.T) {
		// 模型引述 L106 或 L104 (落在事件堆栈跨度或容差内)
		input := "由于对端网络失联 [出处: L106]，节点触发重连机制。"
		annotated, report := VerifyAndAnnotateCitations(input, stats, events)

		if report.TotalCitations != 1 || report.ValidCitations != 1 || report.CorrectedCitations != 1 {
			t.Errorf("Report corrected stats mismatch: %+v", report)
		}
		if report.AccuracyRate != 100.0 {
			t.Errorf("AccuracyRate = %.1f, expected 100.0", report.AccuracyRate)
		}
		// 前端应直接静默对齐为真实事件范围，不暴露 "(模型原引: L106)"
		if strings.Contains(annotated, "模型原引") {
			t.Errorf("前端不应暴露模型原引干扰认知: %s", annotated)
		}
		if !strings.Contains(annotated, "[出处: L102-L105]") && !strings.Contains(annotated, "[出处: L102]") {
			t.Errorf("未正确纠偏为真实事件行号: %s", annotated)
		}

		// 后台应留痕
		if len(report.Details) != 1 || !report.Details[0].IsCorrected || report.Details[0].CorrectedTo != 102 {
			t.Errorf("后台留痕明细不符: %+v", report.Details)
		}
	})

	// 测试场景 3：纯虚构显性拦截
	t.Run("HallucinationOutBounds", func(t *testing.T) {
		input := "在 L9999 发生超时 [出处: L9999]，同时在 L500 也存在未知异常 [出处: L500]。"
		annotated, report := VerifyAndAnnotateCitations(input, stats, events)

		if report.TotalCitations != 2 || report.ValidCitations != 0 || report.HallucinatedCitations != 2 {
			t.Errorf("Report hallucination stats mismatch: %+v", report)
		}
		if report.AccuracyRate != 0.0 {
			t.Errorf("AccuracyRate = %.1f, expected 0.0", report.AccuracyRate)
		}
		if !strings.Contains(annotated, "⚠️[出处疑似虚构: L9999") {
			t.Errorf("越界行号未被显性标红警告: %s", annotated)
		}
		if !strings.Contains(annotated, "⚠️[出处疑似虚构: L500]") {
			t.Errorf("无事实依据行号未被显性标红警告: %s", annotated)
		}
	})

	// 测试场景 4：跨文件对端证据引用核验 (Exact Match, Silent Correction, Hallucination)
	t.Run("PeerCitations", func(t *testing.T) {
		peerEvs := []model.PeerLogEvidence{
			{
				NodeID:     "osd.2",
				RelPath:    "osd.2/osd.2.log",
				LineNumber: 58,
				Timestamp:  "2026-10-15 08:00:22.000",
				Level:      "ERROR",
				Content:    "heartbeat timeout: peer 192.168.1.10 is dead",
			},
		}

		// 4.1 对端精确匹配: [出处: osd.2.log#L58]
		input1 := "对端节点同样记录到心跳中断 [出处: osd.2.log#L58]。"
		annotated1, rep1 := VerifyAndAnnotateCitations(input1, stats, events, peerEvs)
		if rep1.ValidCitations != 1 || rep1.HallucinatedCitations != 0 {
			t.Errorf("expected valid peer citation, got rep: %+v", rep1)
		}
		if !strings.Contains(annotated1, "[出处: osd.2.log#L58]") {
			t.Errorf("output unexpected: %s", annotated1)
		}

		// 4.2 对端静默纠偏: 模型引用 L60 (偏移 2 行，落在容差 ±3 范围内)
		input2 := "对端节点记录到心跳超时 [出处: osd.2#L60]。"
		annotated2, rep2 := VerifyAndAnnotateCitations(input2, stats, events, peerEvs)
		if rep2.ValidCitations != 1 || rep2.CorrectedCitations != 1 {
			t.Errorf("expected corrected peer citation, got rep: %+v", rep2)
		}
		if !strings.Contains(annotated2, "[出处: osd.2#L58]") {
			t.Errorf("expected silent correction to L58, got: %s", annotated2)
		}

		// 4.3 对端目标纯虚构 (未曾下钻过的文件或超出下钻范围的超大行号)
		input3 := "在未探查节点发生异常 [出处: mon.1.log#L10] 且 osd.2 超出证据 [出处: osd.2#L9999]。"
		annotated3, rep3 := VerifyAndAnnotateCitations(input3, stats, events, peerEvs)
		if rep3.HallucinatedCitations != 2 {
			t.Errorf("expected 2 hallucinations, got rep: %+v", rep3)
		}
		if !strings.Contains(annotated3, "⚠️[出处疑似虚构: [出处: mon.1.log#L10]]") {
			t.Errorf("expected mon.1.log to be flagged as hallucinated, got: %s", annotated3)
		}
		if !strings.Contains(annotated3, "⚠️[出处疑似虚构: [出处: osd.2#L9999]]") {
			t.Errorf("expected osd.2#L9999 to be flagged as hallucinated, got: %s", annotated3)
		}
	})
}
