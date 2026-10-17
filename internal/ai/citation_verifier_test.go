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

	// 测试场景 2：连续样本内多行与容差校验（杜绝静默扩充内部行，±3近邻标记未验证且不作为有效证据背书）
	t.Run("InteriorSpanAndNearbyTolerance", func(t *testing.T) {
		multiLineEvents := []model.SingleFileEvent{
			{
				LineNumber:    102,
				SampleEndLine: 105,
				LastLine:      105,
				Level:         "ERROR",
				Content:       "connection refused line 1\nline 2\nline 3\nline 4",
			},
		}

		// 2.1 引用样本连续区间内部行 L104：有效且杜绝静默扩充为 L102-L105
		inputInterior := "由于对端网络失联 [出处: L104]，节点触发重连机制。"
		annotatedInt, repInt := VerifyAndAnnotateCitations(inputInterior, stats, multiLineEvents)
		if repInt.ValidCitations != 1 || repInt.HallucinatedCitations != 0 {
			t.Errorf("expected interior line to be valid, got %+v", repInt)
		}
		if !strings.Contains(annotatedInt, "[出处: L104]") {
			t.Errorf("interior citation should not be silently expanded: %s", annotatedInt)
		}

		// 2.2 容差近邻 (如 L100，偏移 2 行)：不作为有效证据背书，保持原引并显性提示建议
		inputNearby := "在事件发生前异常 [出处: L100]。"
		annotatedNear, repNear := VerifyAndAnnotateCitations(inputNearby, stats, multiLineEvents)
		if repNear.ValidCitations != 0 || repNear.HallucinatedCitations != 1 {
			t.Errorf("nearby tolerance citation must not be counted as valid evidence: %+v", repNear)
		}
		if !strings.Contains(annotatedNear, "⚠️[出处未经验证: [出处: L100] (建议核验 L102)]") {
			t.Errorf("expected nearby unverified warning with suggestion, got: %s", annotatedNear)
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

	// 测试场景 4：跨文件对端证据引用核验 (Exact Match, Nearby Tolerance Unverified, Hallucination)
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

		// 4.2 对端近邻 (±3行): 模型引用 L60 (偏移 2 行)，不作为有效证据背书，保持原引并显性提示建议
		input2 := "对端节点记录到心跳超时 [出处: osd.2#L60]。"
		annotated2, rep2 := VerifyAndAnnotateCitations(input2, stats, events, peerEvs)
		if rep2.ValidCitations != 0 || rep2.HallucinatedCitations != 1 {
			t.Errorf("expected unverified peer citation for nearby line, got rep: %+v", rep2)
		}
		if !strings.Contains(annotated2, "⚠️[出处未经验证: [出处: osd.2#L60] (建议核验 L58)]") {
			t.Errorf("expected unverified warning with suggestion L58, got: %s", annotated2)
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

// TestCitationVerifier_UnknownID_OnePass_Ambiguity_Spans 验证未知ID拦截、单pass一次计数、跨文件同名歧义拦截与非法/反向跨度
func TestCitationVerifier_UnknownID_OnePass_Ambiguity_Spans(t *testing.T) {
	stats := &model.SingleFileAIScanStats{
		FilePath:          "osd.0.log",
		TotalLinesScanned: 1000,
		FileTotalLines:    1000,
		SaliencyInfoEvents: []model.PreIncidentSaliencyEvent{
			{
				EvidenceID: "ev_info_1",
				LineNumber: 40,
				Content:    "heartbeat flapping warning precursor",
			},
		},
	}

	events := []model.SingleFileEvent{
		{
			EvidenceID:        "ev_main_1",
			LineNumber:        102,
			SampleEndLine:     105,
			LastLine:          105,
			Level:             "ERROR",
			Content:           "connection refused to peer 10.0.1.5",
			CapturedLineCount: 4,
		},
		{
			EvidenceID:        "ev_stack_120",
			LineNumber:        200,
			SampleEndLine:     225, // 仅实际认证 L200 到 L225
			LastLine:          320, // 超过 100 行堆栈截断
			Level:             "ERROR",
			Content:           "kernel panic: thread hang\nstack trace prefix ...",
			IsStackTruncated:  true,
			CapturedLineCount: 25,
		},
	}

	peers := []model.PeerLogEvidence{
		{
			EvidenceID: "ev_peer_1",
			NodeID:     "node-a",
			RelPath:    "node-a/storage.log",
			LineNumber: 80,
			Content:    "peer A disk full",
		},
		{
			EvidenceID: "ev_peer_2",
			NodeID:     "node-b",
			RelPath:    "node-b/storage.log",
			LineNumber: 90,
			Content:    "peer B disk full",
		},
	}

	// 1. 未知 Evidence ID: 拦截并标记未知证据
	t.Run("UnknownEvidenceID", func(t *testing.T) {
		input := "根据 [证据: ev_unknown_999] 判定系统崩溃。"
		annotated, rep := VerifyAndAnnotateCitations(input, stats, events, peers)
		if rep.TotalCitations != 1 || rep.ValidCitations != 0 || rep.HallucinatedCitations != 1 {
			t.Errorf("expected 1 hallucinated citation for unknown ID, got %+v", rep)
		}
		if !strings.Contains(annotated, "⚠️[未知证据: ev_unknown_999]") {
			t.Errorf("expected unknown evidence warning, got: %s", annotated)
		}
	})

	// 2. 单 pass 一次性计数：[证据: ID] 映射为 [出处: ...] 不被二次计数
	t.Run("OnePassCounting", func(t *testing.T) {
		input := "主异常见 [证据: ev_main_1]，对端异常见 [出处: L102]。"
		annotated, rep := VerifyAndAnnotateCitations(input, stats, events, peers)
		if rep.TotalCitations != 2 {
			t.Errorf("expected exactly 2 total citations in one pass, got %d", rep.TotalCitations)
		}
		if rep.ValidCitations != 2 {
			t.Errorf("expected exactly 2 valid citations, got %d", rep.ValidCitations)
		}
		if !strings.Contains(annotated, "[出处: L102-L105]") {
			t.Errorf("expected evidence ID mapped to [出处: L102-L105], got: %s", annotated)
		}
	})

	// 3. 跨文件同名文件歧义 (Same Basename Ambiguity)：
	// node-a/storage.log 与 node-b/storage.log，模型仅引用 [出处: storage.log#L80] 时必须拦截歧义
	t.Run("SameBasenameAmbiguity", func(t *testing.T) {
		input := "对端异常见 [出处: storage.log#L80]。"
		annotated, rep := VerifyAndAnnotateCitations(input, stats, events, peers)
		if rep.ValidCitations != 0 || rep.HallucinatedCitations != 1 {
			t.Errorf("ambiguous citation must not be valid, got %+v", rep)
		}
		if !strings.Contains(annotated, "⚠️[出处歧义: [出处: storage.log#L80]]") {
			t.Errorf("expected ambiguity warning, got: %s", annotated)
		}

		// 指定唯一规范路径或节点时，必须精确通过
		inputResolved := "对端异常见 [出处: node-a/storage.log#L80]。"
		_, repResolved := VerifyAndAnnotateCitations(inputResolved, stats, events, peers)
		if repResolved.ValidCitations != 1 {
			t.Errorf("expected unique canonical path to be valid, got %+v", repResolved)
		}
	})

	// 4. 边界跨度检查：反向区间与零行号
	t.Run("InvalidReversedAndZeroSpans", func(t *testing.T) {
		inputReversed := "区间反向引用 [出处: L105-L100] 以及零行号 [出处: L0]。"
		annotated, rep := VerifyAndAnnotateCitations(inputReversed, stats, events, peers)
		if rep.HallucinatedCitations != 2 || rep.ValidCitations != 0 {
			t.Errorf("expected 2 invalid citations, got %+v", rep)
		}
		if !strings.Contains(annotated, "⚠️[出处跨度无效: [出处: L105-L100]]") {
			t.Errorf("expected reversed span warning, got: %s", annotated)
		}
		if !strings.Contains(annotated, "⚠️[出处跨度无效: [出处: L0]]") {
			t.Errorf("expected zero line warning, got: %s", annotated)
		}
	})

	// 5. 对端与前序 INFO 跨度超限
	t.Run("PeerAndInfoOverlongSpan", func(t *testing.T) {
		inputPeerOverlong := "对端跨度超限 [出处: node-a/storage.log#L80-L120]。"
		annotatedP, repP := VerifyAndAnnotateCitations(inputPeerOverlong, stats, events, peers)
		if repP.ValidCitations != 0 || repP.HallucinatedCitations != 1 {
			t.Errorf("expected peer overlong span to be invalid, got %+v", repP)
		}
		if !strings.Contains(annotatedP, "⚠️[引用跨度超限: [出处: node-a/storage.log#L80-L120]]") {
			t.Errorf("expected peer overlong warning, got: %s", annotatedP)
		}

		inputInfoOverlong := "前序诱因跨度超限 [出处: L40-L60]。"
		annotatedI, repI := VerifyAndAnnotateCitations(inputInfoOverlong, stats, events, peers)
		if repI.ValidCitations != 0 || repI.HallucinatedCitations != 1 {
			t.Errorf("expected info overlong span to be invalid, got %+v", repI)
		}
		if !strings.Contains(annotatedI, "⚠️[引用跨度超限: [出处: L40-L60]]") {
			t.Errorf("expected info overlong warning, got: %s", annotatedI)
		}
	})

	// 6. >100行堆栈折叠截断回归：验证折叠省略的 L280 坚决不背书
	t.Run("Truncated120LineStackRegression", func(t *testing.T) {
		inputStack := "堆栈深处抛错 [出处: L280]。"
		annotated, rep := VerifyAndAnnotateCitations(inputStack, stats, events, peers)
		if rep.ValidCitations != 0 || rep.HallucinatedCitations != 1 {
			t.Errorf("omitted stack line L280 must not be valid, got %+v", rep)
		}
		if !strings.Contains(annotated, "⚠️[出处未经验证: L280 (处于截断省略堆栈内)]") {
			t.Errorf("expected stack truncation notice, got: %s", annotated)
		}
	})
}
