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
	citationPattern = regexp.MustCompile(`(?:\[|【)(?:出处|来源|引用|REF|Ref)?:\s*(?:([a-zA-Z0-9_\.\-\/]+)[#:])?L?(\d+)(?:\s*-\s*L?(\d+))?(?:\]|】)`)
)

// VerifyAndAnnotateCitations 贯彻“前端极简、后台留痕”原则校验推演文本中的行号出处
// 1. 就近纠偏（静默修正）：当引用的行号落在真实事件/对端下钻证据的容差跨度内，静默替换为真实行号 [出处: Lxxx] 或 [出处: target#Lxxx]，不给用户冗余认知干扰，对比细节留痕于战报
// 2. 跨文件出处对齐：支持路由到对端下钻证据链 (PeerLogEvidence) 核验，避免主文件行号误判标红
// 3. 纯虚构警示（显性拦截）：对超出物理范围或无事实依托的纯虚构行号，显性替换为 ⚠️[出处疑似虚构: xxx]，并降低战报保真率
func VerifyAndAnnotateCitations(
	markdown string,
	stats *model.SingleFileAIScanStats,
	events []model.SingleFileEvent,
	peerEvidences ...[]model.PeerLogEvidence,
) (string, *model.CitationVerificationReport) {
	report := &model.CitationVerificationReport{
		Details: make([]model.CitationVerificationDetail, 0),
	}

	if strings.TrimSpace(markdown) == "" {
		report.AccuracyRate = 100.0
		return markdown, report
	}

	var peers []model.PeerLogEvidence
	if len(peerEvidences) > 0 {
		peers = peerEvidences[0]
	}

	totalLines := int64(0)
	if stats != nil && stats.TotalLinesScanned > 0 {
		totalLines = stats.TotalLinesScanned
	}

	// 快速查找距离目标行最近的真实聚类事件 (主文件)
	findMatchingEvent := func(targetLine int64) (*model.SingleFileEvent, bool, bool) {
		if len(events) == 0 {
			return nil, false, false
		}

		// 1. 精确匹配：targetLine 恰好等于 LineNumber 或在 [LineNumber, LastLine] 堆栈区间内
		for i := range events {
			ev := &events[i]
			end := ev.LastLine
			if end < ev.LineNumber {
				end = ev.LineNumber
			}
			if targetLine >= ev.LineNumber && targetLine <= end {
				return ev, true, false
			}
		}

		// 2. 容差匹配：在事件起始行 ±3 行区间内 (大模型常因多行堆栈或分块截断产生微小偏移)
		var closestEvent *model.SingleFileEvent
		var minDiff int64 = 999999
		for i := range events {
			ev := &events[i]
			end := ev.LastLine
			if end < ev.LineNumber {
				end = ev.LineNumber
			}

			diffStart := int64(math.Abs(float64(targetLine - ev.LineNumber)))
			diffEnd := int64(math.Abs(float64(targetLine - end)))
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
			return closestEvent, true, true // 匹配但需纠偏
		}

		return nil, false, false
	}

	// 执行正则替换并统计
	annotated := citationPattern.ReplaceAllStringFunc(markdown, func(match string) string {
		report.TotalCitations++

		submatches := citationPattern.FindStringSubmatch(match)
		if len(submatches) < 3 {
			report.HallucinatedCitations++
			report.Details = append(report.Details, model.CitationVerificationDetail{
				OriginalText: match,
				IsValid:      false,
				Reason:       "引文字符串格式解析异常",
			})
			return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
		}

		fileTarget := strings.TrimSpace(submatches[1])
		startL, _ := strconv.ParseInt(submatches[2], 10, 64)
		var endL int64 = 0
		if len(submatches) >= 4 && submatches[3] != "" {
			endL, _ = strconv.ParseInt(submatches[3], 10, 64)
		}

		detail := model.CitationVerificationDetail{
			OriginalText: match,
			FileTarget:   fileTarget,
			LineStart:    startL,
			LineEnd:      endL,
		}

		// 分支 A: 跨文件/对端节点证据引用核验
		if fileTarget != "" {
			var matchedEvs []model.PeerLogEvidence
			for _, pe := range peers {
				if strings.EqualFold(pe.NodeID, fileTarget) ||
					strings.EqualFold(pe.RelPath, fileTarget) ||
					strings.EqualFold(filepath.Base(pe.RelPath), fileTarget) ||
					strings.EqualFold(filepath.Base(pe.RelPath), filepath.Base(fileTarget)) {
					matchedEvs = append(matchedEvs, pe)
				}
			}

			if len(matchedEvs) == 0 {
				report.HallucinatedCitations++
				detail.IsValid = false
				detail.Reason = fmt.Sprintf("对端目标 [%s] 未在本次下钻探查中检出有效日志证据", fileTarget)
				report.Details = append(report.Details, detail)
				return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
			}

			var exactMatch *model.PeerLogEvidence
			var closestMatch *model.PeerLogEvidence
			var minDiff int64 = 999999

			for i := range matchedEvs {
				ev := &matchedEvs[i]
				if ev.LineNumber == startL {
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
				report.ValidCitations++
				detail.IsValid = true
				detail.Reason = fmt.Sprintf("对端目标 [%s] 行号确凿精确匹配", fileTarget)
				report.Details = append(report.Details, detail)
				return match
			}

			if closestMatch != nil {
				// 静默纠偏
				report.ValidCitations++
				report.CorrectedCitations++
				detail.IsValid = true
				detail.IsCorrected = true
				detail.CorrectedTo = closestMatch.LineNumber
				detail.Reason = fmt.Sprintf("原引对端 [%s#L%d] 落在下钻证据容差区间，已静默对齐真实行号 L%d", fileTarget, startL, closestMatch.LineNumber)
				report.Details = append(report.Details, detail)
				return fmt.Sprintf("[出处: %s#L%d]", fileTarget, closestMatch.LineNumber)
			}

			// 超出证据范围
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("对端目标 [%s] 行号 L%d 超出下钻证据获取范围", fileTarget, startL)
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
		}

		// 分支 B: 主日志文件本地行号校验
		// 检查 1：物理行号范围合法性
		if totalLines > 0 && startL > totalLines {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("行号 L%d 超出文件最大物理行数 (共 %d 行)", startL, totalLines)
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: L%d (超出文件最大行 %d)]", startL, totalLines)
		}

		if startL <= 0 {
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = "行号小于等于 0"
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: %s]", match)
		}

		// 检查 2：事件锚定与纠偏检查
		matchedEv, ok, needCorrect := findMatchingEvent(startL)
		if !ok {
			// 未能命中任何真实事件
			report.HallucinatedCitations++
			detail.IsValid = false
			detail.Reason = fmt.Sprintf("行号 L%d 未能命中任何检出异常事件", startL)
			report.Details = append(report.Details, detail)
			return fmt.Sprintf("⚠️[出处疑似虚构: L%d]", startL)
		}

		// 命中真实事件
		report.ValidCitations++
		detail.IsValid = true

		if needCorrect {
			// 静默纠偏：采用真实事件的起始行号进行干净替换，后台留痕
			report.CorrectedCitations++
			detail.IsCorrected = true
			detail.CorrectedTo = matchedEv.LineNumber
			detail.Reason = fmt.Sprintf("原引 L%d 落在事件堆栈容差区间，已静默对齐真实事件行号 L%d", startL, matchedEv.LineNumber)
			report.Details = append(report.Details, detail)

			if matchedEv.LastLine > matchedEv.LineNumber {
				return fmt.Sprintf("[出处: L%d-L%d]", matchedEv.LineNumber, matchedEv.LastLine)
			}
			return fmt.Sprintf("[出处: L%d]", matchedEv.LineNumber)
		}

		// 确凿精确匹配
		detail.Reason = "行号确凿精确匹配"
		report.Details = append(report.Details, detail)
		return match
	})

	if report.TotalCitations > 0 {
		rate := float64(report.ValidCitations) / float64(report.TotalCitations) * 100.0
		report.AccuracyRate = math.Round(rate*10) / 10
	} else {
		report.AccuracyRate = 100.0
	}

	return annotated, report
}
