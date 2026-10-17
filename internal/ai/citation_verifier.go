package ai

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"dist-log-analyzer/internal/model"
)

var (
	// citationPattern 匹配各种常见行号引用形式：
	// 本地引用: [出处: L102], [出处: L102-L105], 【出处: L102】, [出处: 102], [出处:L102]
	// 跨文件/对端引用: [出处: osd.2.log#L58], [出处: osd.2/osd.2.log#L58-L62], [出处: 192.168.1.10#L58], 【出处: node-1#L58】
	citationPattern = regexp.MustCompile(`(?:\[|【)(?:出处|来源|引用|REF|Ref):\s*(?:([a-zA-Z0-9_\.\-\/]+)[#:])?L?(\d+)(?:\s*-\s*L?(\d+))?(?:\]|】)`)

	// evidencePattern 匹配模型端基于统一 Evidence ID 的证据引用：[证据: ev_xxx] 或 【证据: ev_xxx】
	evidencePattern = regexp.MustCompile(`(?:\[|【)证据:\s*([a-zA-Z0-9_\-]+)(?:\]|】)`)

	// unifiedCitationPattern 单 pass 合并正则，一次性匹配 [证据: ID] 与 [出处: ...] 形式，彻底根除二次计数
	unifiedCitationPattern = regexp.MustCompile(`(?:\[|【)(?:(证据):\s*([a-zA-Z0-9_\-]+)|(?:出处|来源|引用|REF|Ref):\s*(?:([a-zA-Z0-9_\.\-\/]+)[#:])?L?(\d+)(?:\s*-\s*L?(\d+))?)(?:\]|】)`)
)

type registeredEvidence struct {
	ID                string
	RelPath           string
	NodeID            string
	LineStart         int64
	LineEnd           int64
	LastLine          int64
	IsStackTruncated  bool
	CapturedLineCount int
	Content           string
	IsPeer            bool
	IsSaliency        bool
}

// VerifyAndAnnotateCitations 贯彻“前端极简、后台留痕”原则校验推演文本中的行号出处与证据 ID 引用
// 1. 支持统一 Evidence ID 引用形式 [证据: ID] 并服务端确定性映射为实际物理行号
// 2. 连续采样跨度全覆盖校验：严禁将聚合统计的 LastLine 视作连续有效捕获样本，多行连续跨度必须完整落在实际捕获内
// 3. 截断堆栈省略区保护：对 >25 行截断省略的后续行，坚决不背书，标为 unverified
// 4. 纠偏显性留痕：杜绝静默替换，就近容差纠偏显式记录 Warning 并记入战报
// 5. 跨文件唯一性：仅允许规范相对路径或唯一节点标识定位，多文件同名时禁止以 basename 随意匹配
// 6. 零引用客观状态：无引用时标记为 not_assessed/unknown，严禁标注 100% 真实率
func VerifyAndAnnotateCitations(
	markdown string,
	stats *model.SingleFileAIScanStats,
	events []model.SingleFileEvent,
	peerEvidences ...[]model.PeerLogEvidence,
) (string, *model.CitationVerificationReport) {
	report := &model.CitationVerificationReport{
		Details:         make([]model.CitationVerificationDetail, 0),
		Warnings:        make([]string, 0),
		SemanticSupport: "not_assessed",
	}

	if strings.TrimSpace(markdown) == "" {
		report.AccuracyRate = 0.0
		report.AssessmentStatus = "not_assessed"
		report.LocationQuality = "not_assessed"
		report.SemanticSupport = "not_assessed"
		return markdown, report
	}

	var peers []model.PeerLogEvidence
	if len(peerEvidences) > 0 {
		peers = peerEvidences[0]
	}

	mainRelPath := ""
	totalLines := int64(0)
	if stats != nil {
		mainRelPath = stats.FilePath
		if stats.FileTotalLines > 0 {
			totalLines = stats.FileTotalLines
		} else if stats.TotalLinesScanned > 0 {
			totalLines = stats.TotalLinesScanned
		}
		if stats.ScannedEndLine > totalLines {
			totalLines = stats.ScannedEndLine
		}
	}

	// 构建全局统一证据注册中心 (包含主文件事件、前序 Saliency INFO 诱因与跨文件对端下钻证据)
	evidenceRegistry := make(map[string]*registeredEvidence)

	for _, ev := range events {
		sampleEnd := ev.SampleEndLine
		if sampleEnd < ev.LineNumber {
			sampleEnd = ev.LineNumber + int64(strings.Count(ev.Content, "\n"))
		}
		reg := &registeredEvidence{
			ID:                ev.EvidenceID,
			RelPath:           mainRelPath,
			LineStart:         ev.LineNumber,
			LineEnd:           sampleEnd,
			LastLine:          ev.LastLine,
			IsStackTruncated:  ev.IsStackTruncated,
			CapturedLineCount: ev.CapturedLineCount,
			Content:           ev.Content,
		}
		if ev.EvidenceID != "" {
			evidenceRegistry[ev.EvidenceID] = reg
		}
	}

	if stats != nil {
		for _, sie := range stats.SaliencyInfoEvents {
			reg := &registeredEvidence{
				ID:         sie.EvidenceID,
				RelPath:    mainRelPath,
				LineStart:  sie.LineNumber,
				LineEnd:    sie.LineNumber,
				LastLine:   sie.LineNumber,
				Content:    sie.Content,
				IsSaliency: true,
			}
			if sie.EvidenceID != "" {
				evidenceRegistry[sie.EvidenceID] = reg
			}
		}
	}

	for _, pe := range peers {
		reg := &registeredEvidence{
			ID:        pe.EvidenceID,
			RelPath:   pe.RelPath,
			NodeID:    pe.NodeID,
			LineStart: pe.LineNumber,
			LineEnd:   pe.LineNumber,
			LastLine:  pe.LineNumber,
			Content:   pe.Content,
			IsPeer:    true,
		}
		if pe.EvidenceID != "" {
			evidenceRegistry[pe.EvidenceID] = reg
		}
	}

	// 单 pass 统一解析与核验：同时匹配 [证据: ID] 与 [出处: ...] 形式，彻底根治二次计数
	annotated := unifiedCitationPattern.ReplaceAllStringFunc(markdown, func(match string) string {
		report.TotalCitations++

		submatches := unifiedCitationPattern.FindStringSubmatch(match)
		if len(submatches) < 6 {
			report.HallucinatedCitations++
			report.Details = append(report.Details, model.CitationVerificationDetail{
				OriginalText: match,
				IsValid:      false,
				Reason:       "引文字符串格式解析异常",
			})
			return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
		}

		// 分支 1: [证据: ID] 格式确定性映射
		if submatches[1] == "证据" {
			evID := strings.TrimSpace(submatches[2])
			detail := model.CitationVerificationDetail{
				OriginalText: match,
			}

			reg, ok := evidenceRegistry[evID]
			if !ok {
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("未知证据 ID [%s]，未在本次扫描与探查证据表中注册", evID)
				report.Details = append(report.Details, detail)
				report.Warnings = append(report.Warnings, detail.Reason)
				return fmt.Sprintf("⚠️[未知证据: %s]", evID)
			}

			report.ValidCitations++
			detail.IsValid = true
			detail.LineStart = reg.LineStart
			detail.LineEnd = reg.LineEnd
			detail.FileTarget = reg.RelPath
			detail.Reason = fmt.Sprintf("证据 ID [%s] 确凿匹配", evID)
			report.Details = append(report.Details, detail)

			// 确定性服务端映射为物理位置
			if reg.IsPeer {
				target := reg.RelPath
				if reg.NodeID != "" && !strings.Contains(reg.RelPath, reg.NodeID) {
					target = reg.NodeID + "/" + reg.RelPath
				}
				return fmt.Sprintf("[出处: %s#L%d]", target, reg.LineStart)
			}
			if reg.LineEnd > reg.LineStart {
				return fmt.Sprintf("[出处: L%d-L%d]", reg.LineStart, reg.LineEnd)
			}
			return fmt.Sprintf("[出处: L%d]", reg.LineStart)
		}

		// 分支 2: [出处: ...] 传统与兼容格式
		fileTarget := strings.TrimSpace(submatches[3])
		startL, _ := strconv.ParseInt(submatches[4], 10, 64)
		var endL int64 = 0
		if submatches[5] != "" {
			endL, _ = strconv.ParseInt(submatches[5], 10, 64)
		}

		detail := model.CitationVerificationDetail{
			OriginalText: match,
			FileTarget:   fileTarget,
			LineStart:    startL,
			LineEnd:      endL,
		}

		// 边界与跨度合法性检查：行号必须大于0，跨度严禁反向
		if startL <= 0 || (endL > 0 && endL < startL) {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = "行号必须大于0且跨度不能反向"
			report.Details = append(report.Details, detail)
			report.Warnings = append(report.Warnings, detail.Reason)
			return fmt.Sprintf("⚠️[出处跨度无效: %s]", match)
		}

		// 2.1 跨文件 / 对端节点证据引用核验
		if fileTarget != "" {
			canonicalMatches := make(map[string][]model.PeerLogEvidence)
			for _, pe := range peers {
				canonical := pe.NodeID + "/" + pe.RelPath
				if pe.NodeID == "" {
					canonical = pe.RelPath
				}
				if strings.EqualFold(pe.NodeID, fileTarget) ||
					strings.EqualFold(pe.RelPath, fileTarget) ||
					strings.EqualFold(filepath.Base(pe.RelPath), fileTarget) ||
					strings.EqualFold(canonical, fileTarget) {
					canonicalMatches[canonical] = append(canonicalMatches[canonical], pe)
				}
			}

			if len(canonicalMatches) > 1 {
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("跨文件目标 [%s] 存在跨节点/跨目录歧义 (匹配到 %d 个不同文件)，需指定唯一节点与规范相对路径", fileTarget, len(canonicalMatches))
				report.Details = append(report.Details, detail)
				report.Warnings = append(report.Warnings, detail.Reason)
				return fmt.Sprintf("⚠️[出处歧义: %s]", match)
			}

			if len(canonicalMatches) == 0 {
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("对端目标 [%s] 未在本次下钻探查中检出有效日志证据", fileTarget)
				report.Details = append(report.Details, detail)
				return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
			}

			var matchedEvs []model.PeerLogEvidence
			for _, evs := range canonicalMatches {
				matchedEvs = evs
			}

			var exactMatch *model.PeerLogEvidence
			var closestMatch *model.PeerLogEvidence
			var minDiff int64 = 999999

			for i := range matchedEvs {
				ev := &matchedEvs[i]
				evSpanEnd := ev.LineNumber + int64(strings.Count(ev.Content, "\n"))
				if startL >= ev.LineNumber && startL <= evSpanEnd {
					exactMatch = ev
					break
				}
				diff := int64(math.Abs(float64(startL - ev.LineNumber)))
				if diff <= 3 && diff < minDiff {
					minDiff = diff
					closestMatch = ev
				}
			}

			if exactMatch != nil {
				evSpanEnd := exactMatch.LineNumber + int64(strings.Count(exactMatch.Content, "\n"))
				if endL > 0 && endL > evSpanEnd {
					report.HallucinatedCitations++
					detail.IsValid = false
					detail.Reason = fmt.Sprintf("对端目标 [%s] 引用跨度 L%d-L%d 超出连续捕获范围 (仅捕获至 L%d)", fileTarget, startL, endL, evSpanEnd)
					report.Details = append(report.Details, detail)
					report.Warnings = append(report.Warnings, detail.Reason)
					return fmt.Sprintf("⚠️[引用跨度超限: %s]", match)
				}

				report.ValidCitations++
				detail.IsValid = true
				detail.Reason = fmt.Sprintf("对端目标 [%s] 行号确凿精确匹配", fileTarget)
				report.Details = append(report.Details, detail)
				return match
			}

			if closestMatch != nil {
				// 附近存在真实行号 (±3行)，但不作为有效证据背书，保持原引并显性提示建议
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("对端目标 [%s] 原引行号 L%d 偏离真实证据 (附近存在 L%d，不作为有效证据背书)", fileTarget, startL, closestMatch.LineNumber)
				report.Warnings = append(report.Warnings, detail.Reason)
				report.Details = append(report.Details, detail)
				return fmt.Sprintf("⚠️[出处未经验证: %s (建议核验 L%d)]", match, closestMatch.LineNumber)
			}

			// 超出证据范围
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("对端目标 [%s] 行号 L%d 超出下钻证据获取范围", fileTarget, startL)
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
		}

		// 2.2 主日志文件本地行号校验
		if totalLines > 0 && startL > totalLines {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("行号 L%d 超出文件最大物理行数 (共 %d 行)", startL, totalLines)
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: L%d (超出文件最大行 %d)]", startL, totalLines)
		}

		// 优先检索前序 Saliency INFO 诱因日志
		if stats != nil {
			for _, sie := range stats.SaliencyInfoEvents {
				sieSpanEnd := sie.LineNumber + int64(strings.Count(sie.Content, "\n"))
				if startL >= sie.LineNumber && startL <= sieSpanEnd {
					if endL > 0 && endL > sieSpanEnd {
						report.HallucinatedCitations++
						detail.IsValid = false
						detail.Reason = fmt.Sprintf("前序 INFO 日志引用跨度 L%d-L%d 超出连续捕获范围 (仅捕获至 L%d)", startL, endL, sieSpanEnd)
						report.Details = append(report.Details, detail)
						report.Warnings = append(report.Warnings, detail.Reason)
						return fmt.Sprintf("⚠️[引用跨度超限: %s]", match)
					}
					report.ValidCitations++
					detail.IsValid = true
					detail.Reason = "命中前序高熵 INFO 诱因日志"
					report.Details = append(report.Details, detail)
					return match
				}
			}
		}

		// 检索聚类事件
		var matchedEv *model.SingleFileEvent
		var isExact bool
		var isInsideSample bool
		var isInsideOmittedStack bool
		var sampleEndLine int64

		for i := range events {
			ev := &events[i]
			sampleEnd := inferSampleEndLine(ev.LineNumber, ev.SampleEndLine, ev.Content)

			if startL == ev.LineNumber {
				matchedEv = ev
				isExact = true
				sampleEndLine = sampleEnd
				break
			}
			if startL > ev.LineNumber && startL <= sampleEnd {
				matchedEv = ev
				isInsideSample = true
				sampleEndLine = sampleEnd
				break
			}
			if ev.IsStackTruncated && startL > sampleEnd && startL <= ev.LastLine {
				matchedEv = ev
				isInsideOmittedStack = true
				sampleEndLine = sampleEnd
				break
			}
		}

		// 若命中截断堆栈省略区间，严禁背书，直接判为未验证
		if isInsideOmittedStack && matchedEv != nil {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("行号 L%d 处于多行堆栈折叠省略区间 (捕获前缀仅至 L%d，后续行已被省略)，未能提供连续捕获证据", startL, sampleEndLine)
			report.Details = append(report.Details, detail)
			report.Warnings = append(report.Warnings, detail.Reason)
			return fmt.Sprintf("⚠️[出处未经验证: L%d (处于截断省略堆栈内)]", startL)
		}

		// 命中连续捕获样本区间
		if (isExact || isInsideSample) && matchedEv != nil {
			// 若引用了跨度 [startL - endL]，必须检验整个跨度是否完全落在连续捕获区间内
			if endL > 0 && endL > sampleEndLine {
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("引用跨度 L%d-L%d 超出连续捕获样本范围 (仅捕获至 L%d)", startL, endL, sampleEndLine)
				report.Details = append(report.Details, detail)
				report.Warnings = append(report.Warnings, detail.Reason)
				return fmt.Sprintf("⚠️[引用跨度超限: L%d-L%d (捕获上限 L%d)]", startL, endL, sampleEndLine)
			}

			report.ValidCitations++
			detail.IsValid = true
			if isExact {
				detail.Reason = "行号确凿精确匹配"
			} else {
				detail.Reason = "行号处于连续捕获样本物理多行区间内"
			}
			report.Details = append(report.Details, detail)
			// 杜绝静默扩充内部行，保持原引文
			return match
		}

		// 容差近邻匹配 (±3行)：不作为有效证据背书，保持原引并显性提示建议
		var closestEvent *model.SingleFileEvent
		var minDiff int64 = 999999
		for i := range events {
			ev := &events[i]
			sampleEnd := inferSampleEndLine(ev.LineNumber, ev.SampleEndLine, ev.Content)

			diffStart := int64(math.Abs(float64(startL - ev.LineNumber)))
			diffEnd := int64(math.Abs(float64(startL - sampleEnd)))
			diff := diffStart
			if diffEnd < diff {
				diff = diffEnd
			}

			if diff <= 3 && diff < minDiff {
				minDiff = diff
				closestEvent = ev
			}
		}

		if closestEvent != nil {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("原引 L%d 偏离真实样本 (附近存在 L%d-L%d，不作为有效证据背书)", startL, closestEvent.LineNumber, inferSampleEndLine(closestEvent.LineNumber, closestEvent.SampleEndLine, closestEvent.Content))
			report.Warnings = append(report.Warnings, fmt.Sprintf("行号 L%d 发生偏离 (建议核验 L%d)", startL, closestEvent.LineNumber))
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处未经验证: %s (建议核验 L%d)]", match, closestEvent.LineNumber)
		}

		// 未能命中任何真实事件
		report.HallucinatedCitations++
		detail.IsValid = false
		detail.Reason = fmt.Sprintf("行号 L%d 未能命中任何检出异常事件", startL)
		report.Details = append(report.Details, detail)
		return fmt.Sprintf("⚠️[出处疑似虚构: L%d]", startL)
	})

	// 3. 计算战报整体真实度、位置评估质量与评估状态
	report.SemanticSupport = "not_assessed"
	if report.TotalCitations > 0 {
		report.AssessmentStatus = "assessed"
		rate := float64(report.ValidCitations) / float64(report.TotalCitations) * 100.0
		report.AccuracyRate = math.Round(rate*10) / 10

		if report.ValidCitations == report.TotalCitations {
			report.LocationQuality = "verified"
		} else if report.ValidCitations > 0 {
			report.LocationQuality = "partially_verified"
		} else {
			report.LocationQuality = "unverified"
		}
	} else {
		report.AccuracyRate = 0.0
		report.AssessmentStatus = "not_assessed"
		report.LocationQuality = "not_assessed"
	}

	return annotated, report
}
