package diagnosis

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestReportDeliveryPolicy_ValidateAndEffective(t *testing.T) {
	var nilPolicy *model.ReportDeliveryPolicy
	if nilPolicy.EffectiveIMDeliveryMode() != model.IMDeliveryLinkOnly {
		t.Fatalf("expected default link_only")
	}
	if len(nilPolicy.EffectiveFormats()) != 2 || nilPolicy.EffectiveFormats()[0] != "docx" || nilPolicy.EffectiveFormats()[1] != "md" {
		t.Fatalf("unexpected default formats: %v", nilPolicy.EffectiveFormats())
	}
	if !nilPolicy.EffectiveIncludeEvidence() || !nilPolicy.EffectiveIncludeChatImages() {
		t.Fatalf("expected evidence & images included by default")
	}
	if nilPolicy.EffectiveMaxEvidenceBlocks() != model.DefaultReportMaxEvidenceBlocks ||
		nilPolicy.EffectiveMaxLinesPerEvidence() != model.DefaultReportMaxLinesPerEvidence ||
		nilPolicy.EffectiveMaxImages() != model.DefaultReportMaxImages ||
		nilPolicy.EffectiveMaxIMFileSizeMB() != model.DefaultReportMaxIMFileSizeMB {
		t.Fatalf("unexpected default limits")
	}

	if err := (&model.ReportDeliveryPolicy{Enabled: true}).Validate("p"); err == nil {
		t.Fatalf("expected error when enabled without reporter_agent_id")
	}
	if err := (&model.ReportDeliveryPolicy{Formats: []string{"pdf"}}).Validate("p"); err == nil {
		t.Fatalf("expected error for unsupported format")
	}
	if err := (&model.ReportDeliveryPolicy{IMDeliveryMode: "push_all"}).Validate("p"); err == nil {
		t.Fatalf("expected error for invalid IM delivery mode")
	}
	if err := (&model.ReportDeliveryPolicy{MaxEvidenceBlocks: 999}).Validate("p"); err == nil {
		t.Fatalf("expected error for out-of-range max_evidence_blocks")
	}
	if err := (&model.ReportDeliveryPolicy{WriterInstructions: strings.Repeat("x", model.MaxReportWriterInstructionsBytes+1)}).Validate("p"); err == nil {
		t.Fatalf("expected error for oversized writer_instructions")
	}
}

func TestResolveReportDeliveryAndSnapshotImmutability(t *testing.T) {
	agents := []model.DiagnosisAgent{
		{ID: "ag-lead", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		{ID: "ag-rep-global", Name: "GlobalReporter", Instructions: "write", Executor: "builtin"},
		{ID: "ag-rep-squad", Name: "SquadReporter", Instructions: "write", Executor: "builtin"},
	}
	cfg := model.DiagnosisConfig{
		Agents: agents,
		ReportPolicy: &model.ReportOutputPolicy{
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep-global",
				Formats:         []string{"html"},
			},
			SquadDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep-global",
				Formats:         []string{"docx", "md"},
				IMDeliveryMode:  model.IMDeliveryFileAttachment,
			},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq-inherit",
				Name:          "Inherit Squad",
				MemberIDs:     []string{"ag-lead"},
				LeaderAgentID: "ag-lead",
				// empty mode -> inherit
			},
			{
				ID:                 "sq-custom",
				Name:               "Custom Squad",
				MemberIDs:          []string{"ag-lead"},
				LeaderAgentID:      "ag-lead",
				ReportDeliveryMode: model.SquadReportDeliveryCustom,
				ReportDelivery: &model.ReportDeliveryPolicy{
					Enabled:         true,
					ReporterAgentID: "ag-rep-squad",
					Formats:         []string{"md"},
				},
			},
			{
				ID:                 "sq-disabled",
				Name:               "Disabled Squad",
				MemberIDs:          []string{"ag-lead"},
				LeaderAgentID:      "ag-lead",
				ReportDeliveryMode: model.SquadReportDeliveryDisabled,
			},
		},
	}

	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}

	soloJob, err := NewSoloJob("alice", "Solo test", "desc", "ag-lead", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	if soloJob.Config.ResolvedReportDelivery == nil || soloJob.Config.ResolvedReportDelivery.ReporterAgentID != "ag-rep-global" {
		t.Fatalf("unexpected solo ResolvedReportDelivery: %+v", soloJob.Config.ResolvedReportDelivery)
	}

	sqInherit, err := NewSquadJob("alice", "Inherit", "desc", "sq-inherit", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sqInherit.Config.ResolvedReportDelivery == nil || sqInherit.Config.ResolvedReportDelivery.ReporterAgentID != "ag-rep-global" || sqInherit.Config.ResolvedReportDelivery.IMDeliveryMode != model.IMDeliveryFileAttachment {
		t.Fatalf("unexpected inherit squad ResolvedReportDelivery: %+v", sqInherit.Config.ResolvedReportDelivery)
	}

	sqCustom, err := NewSquadJob("alice", "Custom", "desc", "sq-custom", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sqCustom.Config.ResolvedReportDelivery == nil || sqCustom.Config.ResolvedReportDelivery.ReporterAgentID != "ag-rep-squad" {
		t.Fatalf("unexpected custom squad ResolvedReportDelivery: %+v", sqCustom.Config.ResolvedReportDelivery)
	}

	sqDisabled, err := NewSquadJob("alice", "Disabled", "desc", "sq-disabled", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sqDisabled.Config.ResolvedReportDelivery != nil {
		t.Fatalf("expected nil ResolvedReportDelivery for disabled squad, got %+v", sqDisabled.Config.ResolvedReportDelivery)
	}

	// Mutating original cfg after job creation MUST NOT mutate job snapshot.
	cfg.ReportPolicy.SoloDelivery.ReporterAgentID = "changed"
	if soloJob.Config.ResolvedReportDelivery.ReporterAgentID != "ag-rep-global" {
		t.Fatalf("job snapshot mutated after cfg edit!")
	}

	// Unknown reporter agent ID must fail validation.
	badCfg := cfg
	rpCopy := *cfg.ReportPolicy
	rpCopy.SoloDelivery = &model.ReportDeliveryPolicy{Enabled: true, ReporterAgentID: "does-not-exist"}
	badCfg.ReportPolicy = &rpCopy
	if err := ValidateConfig(badCfg); err == nil {
		t.Fatalf("expected ValidateConfig to reject unknown solo reporter_agent_id")
	}
}
