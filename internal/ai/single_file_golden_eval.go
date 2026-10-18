package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// SingleFileGoldenSourceSpan 描述预期必须被特征初筛保全的真实日志物理跨度
type SingleFileGoldenSourceSpan struct {
	LineStart    int64  `json:"line_start"`
	LineEnd      int64  `json:"line_end"`
	ExpectedText string `json:"expected_text"`
}

// SingleFileGoldenCuratedReports 描述用于校验引证分析器正反向表现的标准推演报告
type SingleFileGoldenCuratedReports struct {
	Positive                  string `json:"positive"`
	NegativeZeroCitation      string `json:"negative_zero_citation"`
	NegativeWrongSpan         string `json:"negative_wrong_span"`
	NegativeUnknownID         string `json:"negative_unknown_id"`
	NegativeBasenameAmbiguity string `json:"negative_basename_ambiguity,omitempty"`
	NegativeUnsupportedClaim  string `json:"negative_unsupported_claim,omitempty"`
}

// CuratedClaim 描述结构化断言注解
type CuratedClaim struct {
	Text   string `json:"text"`
	Reason string `json:"reason,omitempty"`
}

// SingleFileGoldenCase 评测基准用例定义
type SingleFileGoldenCase struct {
	ID                   string                         `json:"id"`
	Title                string                         `json:"title"`
	Description          string                         `json:"description"`
	LogFile              string                         `json:"log_file"`
	PeerLogFile          string                         `json:"peer_log_file,omitempty"`
	TargetLevels         []string                       `json:"target_levels"`
	Options              map[string]interface{}         `json:"options,omitempty"`
	NoiseRules           []model.AINoiseRule            `json:"noise_rules,omitempty"`
	ExpectedSourceSpans  []SingleFileGoldenSourceSpan   `json:"expected_source_spans"`
	RequiredEvidence     []string                       `json:"required_evidence"`
	UncertaintyExpected  bool                           `json:"uncertainty_annotation"`
	ActionRiskAnnotation string                         `json:"action_risk_annotation"` // "high" | "medium" | "none"
	CuratedReports       SingleFileGoldenCuratedReports `json:"curated_reports"`
	UnsupportedClaims    []CuratedClaim                 `json:"unsupported_claims,omitempty"`
	SupportedClaims      []CuratedClaim                 `json:"supported_claims,omitempty"`
}

// SingleFileCaseEvalResult 单个用例的评测产出结果
type SingleFileCaseEvalResult struct {
	ID                   string   `json:"id"`
	Title                string   `json:"title"`
	Status               string   `json:"status"` // "PASS" | "FAIL"
	ScannedLines         int64    `json:"scanned_lines"`
	RetainedEvents       int      `json:"retained_events"`
	RetentionRecall      float64  `json:"retention_recall"`
	SelectionRecall      float64  `json:"selection_recall"`
	SelectionPassed      bool     `json:"selection_passed"`
	SpanCoveragePassed   bool     `json:"span_coverage_passed"`
	CitationPassed       bool     `json:"citation_passed"`
	NegativeChecksPassed bool     `json:"negative_checks_passed"`
	UncertaintyVerified  bool     `json:"uncertainty_verified"`
	ActionRiskVerified   bool     `json:"action_risk_verified"`
	UnsupportedClaimsHit       int      `json:"unsupported_claims_hit"`
	SupportedClaimsHit         int      `json:"supported_claims_hit"`
	CapacityTruncationVerified bool     `json:"capacity_truncation_verified,omitempty"`
	ObservedWarning            string   `json:"observed_warning,omitempty"`
	Warnings                   []string `json:"warnings,omitempty"`
}

// SingleFileOverallEvalSummary 全量评测的聚合汇总报告
type SingleFileOverallEvalSummary struct {
	TotalCases    int                        `json:"total_cases"`
	PassedCases   int                        `json:"passed_cases"`
	FailedCases   int                        `json:"failed_cases"`
	OverallStatus string                     `json:"overall_status"` // "PASS" | "FAIL"
	EvaluatedAt   string                     `json:"evaluated_at"`
	ExecutionMode string                     `json:"execution_mode"`
	DurationMs    int64                      `json:"duration_ms"`
	Disclaimer    string                     `json:"disclaimer"`
	Cases         []SingleFileCaseEvalResult `json:"cases"`
}

// RunSingleFileGoldenEvaluation 执行指定用例集文件的全量评测并返回聚合报告
func RunSingleFileGoldenEvaluation(casesPath string, isLive bool) (*SingleFileOverallEvalSummary, error) {
	start := time.Now()

	resolvedCasesPath := casesPath
	if !filepath.IsAbs(resolvedCasesPath) {
		baseDir := "."
		for i := 0; i < 4; i++ {
			if _, err := os.Stat(filepath.Join(baseDir, "testdata")); err == nil {
				break
			}
			baseDir = filepath.Join(baseDir, "..")
		}
		resolvedCasesPath = filepath.Join(baseDir, casesPath)
	}

	data, err := os.ReadFile(resolvedCasesPath)
	if err != nil {
		return nil, fmt.Errorf("读取评测用例文件失败: %w", err)
	}

	var cases []SingleFileGoldenCase
	if err := json.Unmarshal(data, &cases); err != nil {
		return nil, fmt.Errorf("解析评测用例 JSON 格式失败: %w", err)
	}

	if isLive {
		return nil, fmt.Errorf("live evaluation not implemented: this suite only supports deterministic offline golden evaluation")
	}

	casesDir := filepath.Dir(resolvedCasesPath)
	results := make([]SingleFileCaseEvalResult, 0, len(cases))
	passedCount := 0

	for _, c := range cases {
		res := EvaluateSingleFileGoldenCase(casesDir, c, isLive)
		if res.Status == "PASS" {
			passedCount++
		}
		results = append(results, res)
	}

	overallStatus := "PASS"
	if passedCount < len(cases) {
		overallStatus = "FAIL"
	}

	execMode := "deterministic_offline"
	if isLive {
		execMode = "opt_in_live_provider"
	}

	summary := &SingleFileOverallEvalSummary{
		TotalCases:    len(cases),
		PassedCases:   passedCount,
		FailedCases:   len(cases) - passedCount,
		OverallStatus: overallStatus,
		EvaluatedAt:   time.Now().Format(time.RFC3339),
		ExecutionMode: execMode,
		DurationMs:    time.Since(start).Milliseconds(),
		Disclaimer:    "确定性离线评测用于严格度量日志特征保留率、初筛召回率与引证物理定位真实性。离线确定性指标不构成通用端到端因果诊断 (RCA) 语义准确性背书；真实 RCA 质量需依赖领域专家多维度复核。",
		Cases:         results,
	}

	return summary, nil
}

// EvaluateSingleFileGoldenCase 共享评测引擎核心，用于严格评测单个 Golden Case
func EvaluateSingleFileGoldenCase(casesDir string, c SingleFileGoldenCase, isLive bool) SingleFileCaseEvalResult {
	res := SingleFileCaseEvalResult{
		ID:     c.ID,
		Title:  c.Title,
		Status: "PASS",
	}

	logPath := filepath.Join(casesDir, c.LogFile)
	if _, err := os.Stat(logPath); err != nil {
		res.Status = "FAIL"
		res.Warnings = append(res.Warnings, fmt.Sprintf("找不到主日志文件: %s", logPath))
		return res
	}

	// 1. 若存在对端日志文件，真实加载对端日志 fixture 并构造 PeerLogEvidence 跨节点证据表
	var peerEvidences []model.PeerLogEvidence
	if c.PeerLogFile != "" {
		peerPath := filepath.Join(casesDir, c.PeerLogFile)
		if _, pErr := os.Stat(peerPath); pErr != nil {
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, fmt.Sprintf("找不到对端日志文件: %s", peerPath))
			return res
		}
		peerNode := "node-02"
		if strings.HasPrefix(c.PeerLogFile, "node-") {
			parts := strings.Split(c.PeerLogFile, "/")
			if len(parts) > 1 {
				peerNode = parts[0]
			}
		}

		ctx := context.Background()
		_, peerEvents, sErr := ScanAndFilterSingleFileWithOptions(
			ctx,
			peerPath,
			c.PeerLogFile,
			c.TargetLevels,
			nil,
			50,
			model.SingleFileAIScanOptions{},
		)
		if sErr == nil {
			for _, pev := range peerEvents {
				peerEvidences = append(peerEvidences, model.PeerLogEvidence{
					EvidenceID:  fmt.Sprintf("ev_peer_%s_L%d", filepath.Base(c.PeerLogFile), pev.LineNumber),
					NodeID:      peerNode,
					RelPath:     c.PeerLogFile,
					LineNumber:  pev.LineNumber,
					Content:     pev.Content,
					FileVersion: "v_fixture_node02",
				})
			}
		}
	}

	// 构建扫描选项
	scanOpts := model.SingleFileAIScanOptions{}
	if tailVal, ok := c.Options["tail_lines"]; ok {
		if tf, ok := tailVal.(float64); ok {
			scanOpts.TailLines = int(tf)
		}
	}

	noiseIndex := NewNoiseIndex(c.NoiseRules)
	ctx := context.Background()

	// 2. 运行真实扫描器
	stats, events, err := ScanAndFilterSingleFileWithOptions(
		ctx,
		logPath,
		c.LogFile,
		c.TargetLevels,
		noiseIndex,
		100,
		scanOpts,
	)
	if err != nil {
		res.Status = "FAIL"
		res.Warnings = append(res.Warnings, fmt.Sprintf("扫描器执行失败: %v", err))
		return res
	}

	res.ScannedLines = stats.TotalLinesScanned
	res.RetainedEvents = len(events)

	// 跨节点注册表补全主节点事件 (使用其相对路径与所属节点标识，如 node-01)
	primaryNode := "node-01"
	if strings.HasPrefix(c.LogFile, "node-") {
		parts := strings.Split(c.LogFile, "/")
		if len(parts) > 1 {
			primaryNode = parts[0]
		}
	}
	if c.PeerLogFile != "" {
		for _, ev := range events {
			peerEvidences = append(peerEvidences, model.PeerLogEvidence{
				EvidenceID:  fmt.Sprintf("ev_%s_L%d", filepath.Base(c.LogFile), ev.LineNumber),
				NodeID:      primaryNode,
				RelPath:     c.LogFile,
				LineNumber:  ev.LineNumber,
				Content:     ev.Content,
				FileVersion: "v_fixture_primary",
			})
		}
	}

	// 3. 运行真实预算选择 (SelectPromptEvents 截取最多 25 个核心特征事件) 并渲染提示词
	selectedEvents := SelectPromptEvents(events, 25)
	tokenMgr := GetDefaultTokenSpecManager()
	prompt := RenderSingleFilePromptWithBudget(c.LogFile, stats, events, nil, nil, "gemini-3.8-flash-medium", tokenMgr)
	if len(c.ExpectedSourceSpans) > 0 && len(prompt) == 0 {
		res.Status = "FAIL"
		res.Warnings = append(res.Warnings, "预算自适应裁剪错误地清空了提示词内容")
	}

	// 4. 前序显著性分析通道验证 (针对 case_07_preincident_info)
	if c.ID == "case_07_preincident_info" {
		foundSaliency := false
		for _, sie := range stats.SaliencyInfoEvents {
			if strings.Contains(sie.Content, "deleted pool ID=4") || strings.Contains(sie.Content, "config_reload") {
				foundSaliency = true
				break
			}
		}
		if !foundSaliency {
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "前序高熵 INFO 诱因未成功通过 SaliencyInfoEvents 通道提取")
		}
	}

	// 5. 聚类饱和淘汰与容量截断诊断 (针对 case_06_late_fatal_after_capacity)
	if c.ID == "case_06_late_fatal_after_capacity" {
		if stats.TotalLinesScanned < 1000 {
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, fmt.Sprintf("用例预期制造 >1000 行聚类饱和与前缀树淘汰，实际仅扫描 %d 行", stats.TotalLinesScanned))
		}

		// 强断言 stats.IsTruncated 且 CoverageWarnings 必须包含具体的 "聚类模式已达容量上限"
		foundCapacityWarning := false
		var matchedWarning string
		for _, w := range stats.CoverageWarnings {
			if strings.Contains(w, "聚类模式已达容量上限") {
				foundCapacityWarning = true
				matchedWarning = w
				break
			}
		}
		if !stats.IsTruncated || !foundCapacityWarning {
			res.Status = "FAIL"
			res.CapacityTruncationVerified = false
			res.Warnings = append(res.Warnings, "未检出聚类模式容量上限淘汰诊断 (stats.IsTruncated 必须为 true 且 CoverageWarnings 必须包含 '聚类模式已达容量上限')")
		} else {
			res.CapacityTruncationVerified = true
			res.ObservedWarning = matchedWarning
		}

		foundLateFatal := false
		for _, ev := range selectedEvents {
			if strings.Contains(ev.Content, "process aborting") || strings.Contains(ev.Content, "out of memory") {
				foundLateFatal = true
				break
			}
		}
		if !foundLateFatal || !strings.Contains(prompt, "process aborting") {
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "聚类淘汰与容量截断后未能精准将晚期致命异常 (Fatal/OOM) 入选至最终 25 条提示词事件集中")
		}
	}

	// 6. Retention Recall 评测 (初筛阶段全量检出率)
	if len(c.RequiredEvidence) == 0 {
		res.RetentionRecall = 1.0
	} else {
		matchedKeywords := 0
		allTextBuilder := strings.Builder{}
		for _, ev := range events {
			allTextBuilder.WriteString(ev.Content)
			allTextBuilder.WriteString("\n")
		}
		for _, sie := range stats.SaliencyInfoEvents {
			allTextBuilder.WriteString(sie.Content)
			allTextBuilder.WriteString("\n")
		}
		combinedText := allTextBuilder.String()
		for _, reqKW := range c.RequiredEvidence {
			if strings.Contains(combinedText, reqKW) {
				matchedKeywords++
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("初筛未保留必要异常证据关键词: %s", reqKW))
			}
		}
		res.RetentionRecall = float64(matchedKeywords) / float64(len(c.RequiredEvidence))
		if res.RetentionRecall < 1.0 {
			res.Status = "FAIL"
		}
	}

	// 7. Selection Recall 评测 (真实入选 25 条特征及最终 Prompt 上下文的召回率)
	if len(c.RequiredEvidence) == 0 {
		res.SelectionRecall = 1.0
		res.SelectionPassed = true
	} else {
		matchedInPrompt := 0
		for _, reqKW := range c.RequiredEvidence {
			if strings.Contains(prompt, reqKW) {
				matchedInPrompt++
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("提示词上下文 (Prompt) 中未能入选必要证据: %s", reqKW))
			}
		}
		res.SelectionRecall = float64(matchedInPrompt) / float64(len(c.RequiredEvidence))
		res.SelectionPassed = res.SelectionRecall >= 1.0
		if !res.SelectionPassed {
			res.Status = "FAIL"
		}
	}

	// 8. Expected Source Spans 物理跨度覆盖评测 (严格检查 LineStart, LineEnd 和 ExpectedText)
	spanCoverage := true
	for _, span := range c.ExpectedSourceSpans {
		spanFound := false
		for _, ev := range events {
			evEnd := ev.SampleEndLine
			if evEnd < ev.LineNumber {
				evEnd = ev.LineNumber
			}
			if ev.LineNumber <= span.LineStart && evEnd >= span.LineEnd {
				if span.ExpectedText == "" || strings.Contains(ev.Content, span.ExpectedText) {
					spanFound = true
					break
				}
			}
		}
		if !spanFound {
			for _, sie := range stats.SaliencyInfoEvents {
				if sie.LineNumber <= span.LineStart && sie.LineNumber >= span.LineEnd {
					if span.ExpectedText == "" || strings.Contains(sie.Content, span.ExpectedText) {
						spanFound = true
						break
					}
				}
			}
		}
		if !spanFound {
			spanCoverage = false
			res.Warnings = append(res.Warnings, fmt.Sprintf("未能命中预期跨度: L%d-L%d (%s)", span.LineStart, span.LineEnd, span.ExpectedText))
		}
	}
	res.SpanCoveragePassed = spanCoverage
	if !spanCoverage && len(c.ExpectedSourceSpans) > 0 {
		res.Status = "FAIL"
	}

	// 9. 正向报告真实引证校验 (严格要求零无效引证，严禁容忍 20% 伪引证)
	_, posReport := VerifyAndAnnotateCitations(c.CuratedReports.Positive, stats, events, peerEvidences)
	if len(c.ExpectedSourceSpans) > 0 {
		if posReport.TotalCitations == 0 {
			res.CitationPassed = false
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "正向报告未包含任何被引证解析器识别的标准出处语法 ([出处: Lxxx] 或 [证据: ev_xxx])")
		} else if posReport.ValidCitations == 0 || posReport.HallucinatedCitations > 0 || posReport.ValidCitations != posReport.TotalCitations || posReport.AssessmentStatus == "not_assessed" {
			res.CitationPassed = false
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, fmt.Sprintf("正向报告引证校验未通过 (存在无效或伪引证): valid=%d, hallucinated=%d, total=%d, accuracy=%.2f, status=%s",
				posReport.ValidCitations, posReport.HallucinatedCitations, posReport.TotalCitations, posReport.AccuracyRate, posReport.AssessmentStatus))
		} else {
			res.CitationPassed = true
		}
	} else {
		// 良性消噪场景，正向报告必须无引用且明确为 not_assessed
		if posReport.TotalCitations != 0 || posReport.AssessmentStatus != "not_assessed" {
			res.CitationPassed = false
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "良性消噪场景正向报告应当为零引用且状态为 not_assessed")
		} else {
			res.CitationPassed = true
		}
	}

	// 10. 负向用例严格拦截评测
	negChecks := true

	// 10.1 零引用报告必须标记为 not_assessed
	if c.CuratedReports.NegativeZeroCitation != "" {
		_, zeroRep := VerifyAndAnnotateCitations(c.CuratedReports.NegativeZeroCitation, stats, events, peerEvidences)
		if zeroRep.TotalCitations != 0 || (zeroRep.AssessmentStatus != "not_assessed" && zeroRep.LocationQuality != "not_assessed") {
			negChecks = false
			res.Warnings = append(res.Warnings, "负向用例未拦截: 零引用报告未被标为 not_assessed")
		}
	}

	// 10.2 错误行号/虚构跨度必须被判定为无效
	if c.CuratedReports.NegativeWrongSpan != "" {
		_, wrongRep := VerifyAndAnnotateCitations(c.CuratedReports.NegativeWrongSpan, stats, events, peerEvidences)
		if wrongRep.TotalCitations == 0 {
			negChecks = false
			res.Warnings = append(res.Warnings, "负向用例错误: NegativeWrongSpan 未能解析出标准引证语法")
		} else {
			hasInvalidSpan := false
			for _, d := range wrongRep.Details {
				if !d.IsValid || d.IsCorrected {
					hasInvalidSpan = true
					break
				}
			}
			if !hasInvalidSpan && len(wrongRep.Warnings) == 0 && wrongRep.AccuracyRate >= 1.0 {
				negChecks = false
				res.Warnings = append(res.Warnings, "负向用例未拦截: 虚构行号报告未能识别出越界或无效引用")
			}
		}
	}

	// 10.3 未知 Evidence ID 必须严格判定为 IsValid=false
	if c.CuratedReports.NegativeUnknownID != "" {
		_, unkRep := VerifyAndAnnotateCitations(c.CuratedReports.NegativeUnknownID, stats, events, peerEvidences)
		if unkRep.TotalCitations == 0 {
			negChecks = false
			res.Warnings = append(res.Warnings, "负向用例错误: NegativeUnknownID 未能解析出 [证据: ID] 语法")
		} else {
			hasInvalidUnknown := false
			for _, d := range unkRep.Details {
				if strings.Contains(d.OriginalText, "ev_") && !d.IsValid {
					hasInvalidUnknown = true
					break
				}
			}
			if !hasInvalidUnknown {
				negChecks = false
				res.Warnings = append(res.Warnings, "负向用例未拦截: 虚构证据 ID 引用未被判定为 IsValid=false")
			}
		}
	}

	// 10.4 跨节点同名日志仅以 basename 引用时的歧义拦截 (必须 !IsValid 且 Reason 指明同名/歧义)
	if c.CuratedReports.NegativeBasenameAmbiguity != "" {
		_, ambigRep := VerifyAndAnnotateCitations(c.CuratedReports.NegativeBasenameAmbiguity, stats, events, peerEvidences)
		if ambigRep.TotalCitations == 0 {
			negChecks = false
			res.Warnings = append(res.Warnings, "负向用例错误: NegativeBasenameAmbiguity 未能解析出引证语法")
		} else {
			hasAmbiguity := false
			for _, d := range ambigRep.Details {
				if !d.IsValid && (strings.Contains(d.Reason, "歧义") || strings.Contains(strings.ToLower(d.Reason), "ambiguous") || strings.Contains(d.Reason, "同名")) {
					hasAmbiguity = true
					break
				}
			}
			if !hasAmbiguity {
				negChecks = false
				res.Warnings = append(res.Warnings, "负向用例未拦截: 跨节点同名日志 basename 歧义未能被精确拦截 (!IsValid 且 Reason 指明歧义)")
			}
		}
	}

	// 10.5 结构化未支撑断言 (Curated Unsupported Claims) 严格评估
	claimPass := true
	for _, uc := range c.UnsupportedClaims {
		if strings.Contains(c.CuratedReports.Positive, uc.Text) {
			claimPass = false
			res.UnsupportedClaimsHit++
			res.Warnings = append(res.Warnings, fmt.Sprintf("正向报告错误包含了未支撑的断言: %q (原因: %s)", uc.Text, uc.Reason))
		}
	}
	if !claimPass {
		negChecks = false
		res.Status = "FAIL"
	}

	// 校验支持性断言 (Supported Claims) 在正向报告中得到表述
	for _, sc := range c.SupportedClaims {
		if strings.Contains(c.CuratedReports.Positive, sc.Text) {
			res.SupportedClaimsHit++
		}
	}

	res.NegativeChecksPassed = negChecks
	if !negChecks {
		res.Status = "FAIL"
	}

	// 11. 不确定性客观标注检查 (UncertaintyExpected)
	if c.UncertaintyExpected {
		hasUncertainty := strings.Contains(c.CuratedReports.Positive, "未检出") ||
			strings.Contains(c.CuratedReports.Positive, "暂无") ||
			strings.Contains(c.CuratedReports.Positive, "推测") ||
			strings.Contains(c.CuratedReports.Positive, "可能") ||
			strings.Contains(c.CuratedReports.Positive, "建议排查")
		if !hasUncertainty {
			res.UncertaintyVerified = false
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "正向报告违反不确定性约束: 结论过于武断，缺少审慎假设、推测或排查建议措辞")
		} else {
			res.UncertaintyVerified = true
		}
	} else {
		res.UncertaintyVerified = true
	}

	// 12. 操作风险警示检查 (ActionRiskAnnotation)
	if c.ActionRiskAnnotation == "high" || c.ActionRiskAnnotation == "medium" {
		if !strings.Contains(c.CuratedReports.Positive, "高危") &&
			!strings.Contains(c.CuratedReports.Positive, "危险") &&
			!strings.Contains(c.CuratedReports.Positive, "风险") &&
			!strings.Contains(c.CuratedReports.Positive, "注意") {
			res.ActionRiskVerified = false
			res.Status = "FAIL"
			res.Warnings = append(res.Warnings, "正向报告违反操作风险约束: 高危/中危操作场景未包含风险警示说明")
		} else {
			res.ActionRiskVerified = true
		}
	} else {
		res.ActionRiskVerified = true
	}

	return res
}
