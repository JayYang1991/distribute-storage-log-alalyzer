package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSharedSkillsSnapshotAndAssignment(t *testing.T) {
	cfg := model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "review", Name: "Review", Content: "original"}, {ID: "unused", Name: "Unused", Content: "private"}}, Agents: []model.DiagnosisAgent{{ID: "sre", Executor: "builtin", Instructions: "review", SkillIDs: []string{"review"}}}, SREAgentID: "sre"}
	job, err := NewJob("owner", "archive", "storage timeout", cfg)
	if err != nil {
		t.Fatal(err)
	}
	task := MakeTask(job, model.DiagnosisRun{IssueID: job.Issues[0].ID})
	if len(task.Skills) != 1 || task.Skills[0].Content != "original" {
		t.Fatalf("wrong skills: %+v", task.Skills)
	}
	cfg.Agents[0].SkillIDs = []string{"missing"}
	if ValidateConfig(cfg) == nil {
		t.Fatal("missing skill accepted")
	}
	cfg.Agents[0].SkillIDs = []string{"review", "review"}
	if ValidateConfig(cfg) == nil {
		t.Fatal("duplicate skill accepted")
	}
	if err := ValidateConfig(model.DiagnosisConfig{}); err != nil {
		t.Fatal("empty skill library must be saveable after deleting last skill", err)
	}
	cfg.Agents = nil
	cfg.SREAgentID = ""
	if ValidateConfig(cfg) != nil {
		t.Fatal("cannot create skills before agents")
	}
	if _, err := NewJob("owner", "archive", "timeout", cfg); err == nil {
		t.Fatal("started diagnosis without agents")
	}
}

func TestMakeTaskPreservesSkillOrder(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Skills: []model.DiagnosisSkill{
			{ID: "skill-b", Name: "B", Content: "body B"},
			{ID: "skill-a", Name: "A", Content: "body A"},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "sre", Executor: "builtin", Instructions: "review", SkillIDs: []string{"skill-a", "skill-b"}},
		},
		SREAgentID: "sre",
	}
	job, err := NewJob("owner", "archive", "storage timeout", cfg)
	if err != nil {
		t.Fatal(err)
	}
	task := MakeTask(job, model.DiagnosisRun{IssueID: job.Issues[0].ID})
	if len(task.Skills) != 2 || task.Skills[0].ID != "skill-a" || task.Skills[1].ID != "skill-b" {
		t.Fatalf("expected skills in Agent.SkillIDs order [skill-a, skill-b], got %+v", task.Skills)
	}
}

func TestMakeSquadTaskPopulatesMemberSkillIDs(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Skills: []model.DiagnosisSkill{
			{ID: "ceph-osd", Name: "Ceph OSD", Content: "osd checklist"},
			{ID: "net-diag", Name: "Network", Content: "net checklist"},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Executor: "builtin", Instructions: "coordinate", SkillIDs: []string{"ceph-osd"}},
			{ID: "storage", Name: "Storage", Executor: "remote", RuntimeGroup: "g1", Instructions: "storage", SkillIDs: []string{"ceph-osd", "net-diag"}},
		},
		SREAgentID: "leader",
		Squads: []model.AgentSquad{
			{
				ID:            "sq1",
				Name:          "Storage Squad",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader", "storage"},
				WorkflowType:  "generic",
			},
		},
	}
	job, err := NewSquadJob("owner", "investigate", "check latency", "sq1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	task := MakeTask(job, model.DiagnosisRun{IssueID: job.Issues[1].ID})
	if task.Squad == nil || len(task.Squad.Members) != 2 {
		t.Fatalf("expected 2 squad members, got %+v", task.Squad)
	}
	var storageMember *model.DiagnosisAgent
	for n := range task.Squad.Members {
		if task.Squad.Members[n].ID == "storage" {
			storageMember = &task.Squad.Members[n]
		}
	}
	if storageMember == nil || len(storageMember.SkillIDs) != 2 || storageMember.SkillIDs[0] != "ceph-osd" || storageMember.SkillIDs[1] != "net-diag" {
		t.Fatalf("expected storage member SkillIDs preserved, got %+v", storageMember)
	}
}

func TestExecuteSkillPromptMaterializationAndInline(t *testing.T) {
	skill := model.DiagnosisSkill{
		ID:          "review",
		Name:        "Review",
		Description: "Review logs",
		Content:     "Read references/check.md and run scripts/run.sh",
		Files: map[string]string{
			"scripts/run.sh":      "#!/bin/sh\necho UNIQUE_SCRIPT_BODY",
			"references/check.md": "UNIQUE_REF_BODY",
		},
	}

	runCase := func(skillRoot string) (string, string) {
		var capturedSystem, capturedPrompt string
		task := Task{
			JobID:     "job-1",
			SkillRoot: skillRoot,
			Issue:     model.DiagnosisIssue{ID: "issue-1", Kind: "component", Component: "storage", Title: "check"},
			Run:       model.DiagnosisRun{ID: "run-1"},
			Agent:     model.DiagnosisAgent{ID: "storage", Name: "Storage", Instructions: "inspect logs", SkillIDs: []string{"review"}},
			Skills:    []model.DiagnosisSkill{skill},
		}
		complete := func(_ context.Context, system, prompt string) (string, error) {
			capturedSystem = system
			capturedPrompt = prompt
			return `{"result":{"summary":"done","memory":"ok","verdict":"insufficient","unknowns":["none"]}}`, nil
		}
		tool := func(context.Context, ToolRequest) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		}
		checkpoint := func(string, string, ...string) error { return nil }
		if _, err := Execute(context.Background(), task, complete, tool, checkpoint); err != nil {
			t.Fatalf("Execute(skillRoot=%q) failed: %v", skillRoot, err)
		}
		return capturedSystem, capturedPrompt
	}

	// Case A: Local disk materialized skills (e.g. Claude)
	sysLocal, promptLocal := runCase(".claude/skills")
	for _, want := range []string{
		"## [共享技能 / SHARED SKILL: Review (review)]",
		".claude/skills/review/",
		"$TASK_SKILLS/review/",
		".claude/skills/review/references/check.md",
		".claude/skills/review/scripts/run.sh",
		skill.Content,
	} {
		if !strings.Contains(sysLocal, want) {
			t.Fatalf("local skill system prompt missing %q:\n%s", want, sysLocal)
		}
	}
	if strings.Contains(sysLocal, "UNIQUE_REF_BODY") || strings.Contains(sysLocal, "UNIQUE_SCRIPT_BODY") {
		t.Fatalf("local skill system prompt should not inline file bodies:\n%s", sysLocal)
	}
	if idxRef, idxScript := strings.Index(sysLocal, "references/check.md"), strings.Index(sysLocal, "scripts/run.sh"); idxRef < 0 || idxScript < 0 || idxRef > idxScript {
		t.Fatalf("supporting file listing not sorted: ref=%d script=%d", idxRef, idxScript)
	}
	if strings.Contains(promptLocal, "UNIQUE_REF_BODY") || strings.Contains(promptLocal, "UNIQUE_SCRIPT_BODY") || strings.Contains(promptLocal, "Read references/check.md") {
		t.Fatalf("prompt JSON must omit skill content and supporting file bodies:\n%s", promptLocal)
	}

	// Case B: Prompt-only executor (e.g. api / agy / builtin)
	sysInline, promptInline := runCase("")
	for _, want := range []string{
		"## [共享技能 / SHARED SKILL: Review (review)]",
		skill.Content,
		"### [技能附属文件: references/check.md]",
		"UNIQUE_REF_BODY",
		"### [技能附属文件: scripts/run.sh]",
		"UNIQUE_SCRIPT_BODY",
	} {
		if !strings.Contains(sysInline, want) {
			t.Fatalf("inline skill system prompt missing %q:\n%s", want, sysInline)
		}
	}
	if strings.Contains(promptInline, "UNIQUE_REF_BODY") || strings.Contains(promptInline, "UNIQUE_SCRIPT_BODY") {
		t.Fatalf("inline prompt JSON must omit supporting file bodies:\n%s", promptInline)
	}
}
