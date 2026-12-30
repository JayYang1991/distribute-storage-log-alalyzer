package diagnosis

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestBuildRoleInstructionsDefaultsAndPrecedence(t *testing.T) {
	// 1. Nil policy & empty overrides return exact built-in prompts unchanged.
	if got := BuildRoleInstructions("solo", nil, "", ""); got != DefaultSoloExecutorInstructions() {
		t.Fatalf("expected default solo prompt verbatim when policy is nil")
	}
	if got := BuildRoleInstructions("squad_leader", nil, "", ""); got != DefaultSquadLeaderInstructions() {
		t.Fatalf("expected default squad_leader prompt verbatim when policy is nil")
	}
	if got := BuildRoleInstructions("squad_member", nil, "", ""); got != DefaultSquadMemberInstructions() {
		t.Fatalf("expected default squad_member prompt verbatim when policy is nil")
	}

	// 2. Global policy applies style, summary guidance, and template while keeping protocol core locked.
	pol := &model.ReportOutputPolicy{
		StyleInstructions:   "使用严谨 SRE 语气",
		SoloPromptOverride:  "自定义独立专家基线说明",
		SoloReportTemplate:  "## 全局Solo模板",
		SquadLeaderStyle:    "队长汇总需突出因果链",
		SquadLeaderTemplate: "## 全局队长模板",
		SquadMemberTemplate: "## 全局成员模板",
		SummaryGuidance:     "控制在200字内",
		SummaryMaxChars:     320,
	}
	soloGot := BuildRoleInstructions("solo", pol, "", "")
	if !strings.HasPrefix(soloGot, "自定义独立专家基线说明") ||
		!strings.Contains(soloGot, "使用严谨 SRE 语气") ||
		!strings.Contains(soloGot, "控制在200字内") ||
		!strings.Contains(soloGot, "## 全局Solo模板") {
		t.Fatalf("unexpected assembled solo prompt: %s", soloGot)
	}

	leaderGot := BuildRoleInstructions("squad_leader", pol, "", "")
	if !strings.HasPrefix(leaderGot, DefaultSquadLeaderInstructions()) ||
		!strings.Contains(leaderGot, "队长汇总需突出因果链") ||
		!strings.Contains(leaderGot, "严禁改变外层 JSON 协议") ||
		!strings.Contains(leaderGot, "## 全局队长模板") {
		t.Fatalf("unexpected assembled squad_leader prompt: %s", leaderGot)
	}

	// 3. Squad template overrides global template; agent template overrides squad template.
	leaderSquadOverride := BuildRoleInstructions("squad_leader", pol, "## 小队覆盖模板", "")
	if !strings.Contains(leaderSquadOverride, "## 小队覆盖模板") || strings.Contains(leaderSquadOverride, "## 全局队长模板") {
		t.Fatalf("expected squad template to override global template, got: %s", leaderSquadOverride)
	}
	leaderAgentOverride := BuildRoleInstructions("squad_leader", pol, "## 小队覆盖模板", "## 专家覆盖模板")
	if !strings.Contains(leaderAgentOverride, "## 专家覆盖模板") || strings.Contains(leaderAgentOverride, "## 小队覆盖模板") {
		t.Fatalf("expected agent template to override squad template, got: %s", leaderAgentOverride)
	}
}

func TestValidateReportOutputPolicyAndPresets(t *testing.T) {
	if err := ValidateReportOutputPolicy(nil); err != nil {
		t.Fatalf("nil policy should be valid: %v", err)
	}
	if err := ValidateReportOutputPolicy(&model.ReportOutputPolicy{SummaryMaxChars: 300}); err != nil {
		t.Fatalf("valid policy failed: %v", err)
	}
	if err := ValidateReportOutputPolicy(&model.ReportOutputPolicy{SummaryMaxChars: 50}); err == nil {
		t.Fatalf("expected error for SummaryMaxChars < min")
	}
	if err := ValidateReportOutputPolicy(&model.ReportOutputPolicy{SummaryMaxChars: 5000}); err == nil {
		t.Fatalf("expected error for SummaryMaxChars > max")
	}
	if err := ValidateReportOutputPolicy(&model.ReportOutputPolicy{StyleInstructions: strings.Repeat("a", maxReportPolicyStyleBytes+1)}); err == nil {
		t.Fatalf("expected error for oversized style_instructions")
	}
	presets := PresetReportTemplates()
	if len(presets) < 3 {
		t.Fatalf("expected at least 3 built-in report presets, got %d", len(presets))
	}
	for _, p := range presets {
		if p.ID == "" || p.Name == "" || p.Template == "" {
			t.Fatalf("invalid preset entry: %+v", p)
		}
	}
}

func TestEffectiveSummaryMaxCharsClamping(t *testing.T) {
	var nilPol *model.ReportOutputPolicy
	if got := nilPol.EffectiveSummaryMaxChars(); got != model.DefaultReportSummaryMaxChars {
		t.Fatalf("nil policy got %d want %d", got, model.DefaultReportSummaryMaxChars)
	}
	if got := (&model.ReportOutputPolicy{SummaryMaxChars: 50}).EffectiveSummaryMaxChars(); got != model.MinReportSummaryMaxChars {
		t.Fatalf("low clamp got %d want %d", got, model.MinReportSummaryMaxChars)
	}
	if got := (&model.ReportOutputPolicy{SummaryMaxChars: 9999}).EffectiveSummaryMaxChars(); got != model.MaxReportSummaryMaxChars {
		t.Fatalf("high clamp got %d want %d", got, model.MaxReportSummaryMaxChars)
	}
	if got := (&model.ReportOutputPolicy{SummaryMaxChars: 350}).EffectiveSummaryMaxChars(); got != 350 {
		t.Fatalf("valid value got %d want 350", got)
	}
}
