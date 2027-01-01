package diagnosis

import (
	"fmt"
	"strings"

	"dist-log-analyzer/internal/model"
)

const (
	maxReportPolicyStyleBytes    = 8000
	maxReportPolicyTemplateBytes = 8000
	maxReportPolicyOverrideBytes = 16000
	maxReportPolicySummaryBytes  = 2000
)

// DefaultSoloExecutorInstructions returns the built-in solo expert instruction prompt.
func DefaultSoloExecutorInstructions() string {
	return soloExecutorInstructions
}

// DefaultSquadLeaderInstructions returns the built-in squad leader protocol instruction prompt.
func DefaultSquadLeaderInstructions() string {
	return squadLeaderExecutorInstructions
}

// DefaultSquadMemberInstructions returns the built-in squad member protocol instruction prompt.
func DefaultSquadMemberInstructions() string {
	return squadMemberExecutorInstructions
}

// ValidateReportOutputPolicy validates size limits and IM summary bounds on ReportOutputPolicy.
func ValidateReportOutputPolicy(p *model.ReportOutputPolicy) error {
	if p == nil {
		return nil
	}
	if len(p.StyleInstructions) > maxReportPolicyStyleBytes {
		return fmt.Errorf("report_policy.style_instructions exceeds %d bytes", maxReportPolicyStyleBytes)
	}
	if len(p.SoloPromptOverride) > maxReportPolicyOverrideBytes {
		return fmt.Errorf("report_policy.solo_prompt_override exceeds %d bytes", maxReportPolicyOverrideBytes)
	}
	if len(p.SoloReportTemplate) > maxReportPolicyTemplateBytes {
		return fmt.Errorf("report_policy.solo_report_template exceeds %d bytes", maxReportPolicyTemplateBytes)
	}
	if len(p.SquadLeaderStyle) > maxReportPolicyStyleBytes {
		return fmt.Errorf("report_policy.squad_leader_style exceeds %d bytes", maxReportPolicyStyleBytes)
	}
	if len(p.SquadLeaderTemplate) > maxReportPolicyTemplateBytes {
		return fmt.Errorf("report_policy.squad_leader_template exceeds %d bytes", maxReportPolicyTemplateBytes)
	}
	if len(p.SquadMemberTemplate) > maxReportPolicyTemplateBytes {
		return fmt.Errorf("report_policy.squad_member_template exceeds %d bytes", maxReportPolicyTemplateBytes)
	}
	if len(p.SummaryGuidance) > maxReportPolicySummaryBytes {
		return fmt.Errorf("report_policy.summary_guidance exceeds %d bytes", maxReportPolicySummaryBytes)
	}
	if p.SummaryMaxChars != 0 && (p.SummaryMaxChars < model.MinReportSummaryMaxChars || p.SummaryMaxChars > model.MaxReportSummaryMaxChars) {
		return fmt.Errorf("report_policy.summary_max_chars must be 0 or between %d and %d", model.MinReportSummaryMaxChars, model.MaxReportSummaryMaxChars)
	}
	if err := p.SoloDelivery.Validate("report_policy.solo_delivery"); err != nil {
		return err
	}
	if err := p.SquadDelivery.Validate("report_policy.squad_delivery"); err != nil {
		return err
	}
	return nil
}

// ValidateReportDeliveryAgent ensures an enabled delivery policy references an existing agent ID.
func ValidateReportDeliveryAgent(p *model.ReportDeliveryPolicy, agents map[string]bool, label string) error {
	if p == nil {
		return nil
	}
	if err := p.Validate(label); err != nil {
		return err
	}
	if p.Enabled && !agents[strings.TrimSpace(p.ReporterAgentID)] {
		return fmt.Errorf("%s references unknown reporter_agent_id %q", label, p.ReporterAgentID)
	}
	return nil
}

// ResolveReportDelivery returns a detached snapshot of the effective ReportDeliveryPolicy
// for a Solo or Squad job, or nil when disabled / unconfigured.
func ResolveReportDelivery(cfg *model.DiagnosisConfig, squad *model.AgentSquad, isSolo bool) *model.ReportDeliveryPolicy {
	if cfg == nil {
		return nil
	}
	if isSolo {
		if cfg.ReportPolicy == nil || cfg.ReportPolicy.SoloDelivery == nil || !cfg.ReportPolicy.SoloDelivery.Enabled {
			return nil
		}
		return cfg.ReportPolicy.SoloDelivery.Clone()
	}
	mode := model.SquadReportDeliveryInherit
	if squad != nil {
		if m := strings.ToLower(strings.TrimSpace(squad.ReportDeliveryMode)); m != "" {
			mode = m
		}
	}
	switch mode {
	case model.SquadReportDeliveryDisabled:
		return nil
	case model.SquadReportDeliveryCustom:
		if squad == nil || squad.ReportDelivery == nil || !squad.ReportDelivery.Enabled {
			return nil
		}
		return squad.ReportDelivery.Clone()
	default: // inherit
		if cfg.ReportPolicy == nil || cfg.ReportPolicy.SquadDelivery == nil || !cfg.ReportPolicy.SquadDelivery.Enabled {
			return nil
		}
		return cfg.ReportPolicy.SquadDelivery.Clone()
	}
}

// BuildRoleInstructions composes the final role instructions using three layers:
//  1. Locked protocol/safety core (solo allows SoloPromptOverride when configured).
//  2. Global administrator ReportOutputPolicy (style, summary guidance, role template).
//  3. Optional Squad / Agent-level ReportTemplate override (takes precedence over global template).
//
// When no custom policy or templates are configured, it returns the exact built-in prompt unchanged.
func BuildRoleInstructions(role string, policy *model.ReportOutputPolicy, squadTemplate, agentTemplate string) string {
	var base string
	var globalStyle, globalRoleStyle, globalTemplate, summaryGuidance string

	if policy != nil {
		globalStyle = strings.TrimSpace(policy.StyleInstructions)
		summaryGuidance = strings.TrimSpace(policy.SummaryGuidance)
	}

	switch role {
	case "solo":
		if policy != nil && strings.TrimSpace(policy.SoloPromptOverride) != "" {
			base = strings.TrimSpace(policy.SoloPromptOverride)
		} else {
			base = soloExecutorInstructions
		}
		if policy != nil {
			globalTemplate = strings.TrimSpace(policy.SoloReportTemplate)
		}
	case "squad_leader":
		// Protocol & anti-hallucination gates are always locked.
		base = squadLeaderExecutorInstructions
		if policy != nil {
			globalRoleStyle = strings.TrimSpace(policy.SquadLeaderStyle)
			globalTemplate = strings.TrimSpace(policy.SquadLeaderTemplate)
		}
	case "squad_member":
		// Member boundaries & evidence rules are always locked.
		base = squadMemberExecutorInstructions
		if policy != nil {
			globalTemplate = strings.TrimSpace(policy.SquadMemberTemplate)
		}
	default:
		base = executorInstructions
	}

	// Effective template precedence: agent override > squad override > global policy template.
	effectiveTemplate := globalTemplate
	if role == "squad_leader" || role == "squad_member" {
		if st := strings.TrimSpace(squadTemplate); st != "" {
			effectiveTemplate = st
		}
	}
	if at := strings.TrimSpace(agentTemplate); at != "" {
		effectiveTemplate = at
	}

	var extras []string
	if globalStyle != "" {
		extras = append(extras, "### 报告风格规范\n"+globalStyle)
	}
	if globalRoleStyle != "" {
		extras = append(extras, "### 角色汇总补充规范\n"+globalRoleStyle)
	}
	if summaryGuidance != "" && (role == "solo" || role == "squad_leader") {
		extras = append(extras, "### 结论摘要（IM / 预览）要求\n"+summaryGuidance)
	}
	if effectiveTemplate != "" {
		scopeNote := "请严格按以下 Markdown 章节骨架组织最终报告正文："
		if role == "squad_leader" || role == "squad_member" {
			scopeNote = "以下模板仅约束 JSON 中 result.report 字段内部的 Markdown 排版，严禁改变外层 JSON 协议与必填字段："
		}
		extras = append(extras, "### 报告输出模板\n"+scopeNote+"\n"+effectiveTemplate)
	}

	if len(extras) == 0 {
		return base
	}
	return base + "\n\n【管理员全局报告规范】\n" + strings.Join(extras, "\n\n")
}

// ReportTemplatePreset describes a built-in reusable report template preset.
type ReportTemplatePreset struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	Style           string `json:"style"`
	SummaryGuidance string `json:"summary_guidance"`
	Template        string `json:"template"`
}

// PresetReportTemplates returns built-in report style/template presets administrators can apply in one click.
func PresetReportTemplates() []ReportTemplatePreset {
	return []ReportTemplatePreset{
		{
			ID:              "sre_concise",
			Name:            "SRE 简明排障版",
			Description:     "面向值班 SRE，突出结论、关键证据、快速止血与排查命令。",
			Style:           "语言简洁直接、先给结论再给依据；优先使用表格和短条目；所有定量结论必须附带具体指标值与时间戳。",
			SummaryGuidance: "150~300 字，包含：结论等级、最可能根因、2~3 条核心证据、1 条最优先止血/排查动作。",
			Template: strings.Join([]string{
				"## 结论摘要",
				"（结论等级、根因判断、关键证据与优先动作）",
				"",
				"## 关键证据表",
				"| 编号 | 时间/位置 | 现象与定量指标 |",
				"| --- | --- | --- |",
				"",
				"## 快速止血与下一步排查",
				"1. 立即执行：",
				"2. 需确认的验证命令：",
			}, "\n"),
		},
		{
			ID:              "rca_full",
			Name:            "根因复盘完整版",
			Description:     "面向深度故障复盘，涵盖时间线、因果链、替代假设排除与长期改进。",
			Style:           "严谨客观、证据闭环；明确区分“已证实事实”“合理推断”“未验证假设”，并对排除的备选根因给出依据。",
			SummaryGuidance: "200~400 字，概括故障影响、根因机制、关键因果证据链、已排除方向与长期整改建议。",
			Template: strings.Join([]string{
				"## 结论摘要",
				"（结论判定、根因机制、核心证据链、关键建议）",
				"",
				"## 故障时间线",
				"| 时间 | 组件/节点 | 关键事件 |",
				"| --- | --- | --- |",
				"",
				"## 根因与因果链分析",
				"",
				"## 替代解释与排除依据",
				"",
				"## 证据明细（E1–En）",
				"",
				"## 处置与预防建议",
				"- 短期止血：",
				"- 长期改进：",
			}, "\n"),
		},
		{
			ID:              "executive_summary",
			Name:            "管理层执行摘要版",
			Description:     "面向决策与客户沟通，控制技术细节密度，强调影响范围、结论与风险。",
			Style:           "专业克制、通俗易懂；避免堆砌底层日志原文，用业务影响和可执行建议组织内容。",
			SummaryGuidance: "120~220 字，直述影响范围、当前状态、核心原因及下一步处理计划与预计风险。",
			Template: strings.Join([]string{
				"## 结论摘要",
				"（影响范围、当前判断、核心原因与建议）",
				"",
				"## 业务影响与当前状态",
				"",
				"## 核心原因说明",
				"",
				"## 后续行动计划与风险提示",
				"| 优先级 | 行动项 | 预期效果/风险 |",
				"| --- | --- | --- |",
			}, "\n"),
		},
	}
}
