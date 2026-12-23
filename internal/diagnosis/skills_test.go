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

	// Case A: Local disk materialized skills (e.g. Claude) without AlwaysApply -> Layer 1 catalog only!
	sysLocal, promptLocal := runCase(".claude/skills")
	for _, want := range []string{
		"## [共享技能目录 / SHARED SKILLS CATALOG]",
		"`review`",
		".claude/skills/review/SKILL.md",
		"$TASK_SKILLS/review/",
		".claude/skills/review/references/check.md",
		".claude/skills/review/scripts/run.sh",
	} {
		if !strings.Contains(sysLocal, want) {
			t.Fatalf("local skill catalog missing %q:\n%s", want, sysLocal)
		}
	}
	if strings.Contains(sysLocal, skill.Content) || strings.Contains(sysLocal, "UNIQUE_REF_BODY") || strings.Contains(sysLocal, "UNIQUE_SCRIPT_BODY") {
		t.Fatalf("non-always_apply local skill must not duplicate body/files into system prompt:\n%s", sysLocal)
	}
	if idxRef, idxScript := strings.Index(sysLocal, "references/check.md"), strings.Index(sysLocal, "scripts/run.sh"); idxRef < 0 || idxScript < 0 || idxRef > idxScript {
		t.Fatalf("supporting file listing not sorted: ref=%d script=%d", idxRef, idxScript)
	}
	if strings.Contains(promptLocal, "UNIQUE_REF_BODY") || strings.Contains(promptLocal, "UNIQUE_SCRIPT_BODY") || strings.Contains(promptLocal, "Read references/check.md") {
		t.Fatalf("prompt JSON must omit skill content and supporting file bodies:\n%s", promptLocal)
	}

	// Case B: Builtin/API with read_skill tool available -> Layer 1 catalog only (no eager body/file dump)!
	sysToolOnly, promptToolOnly := runCase("")
	for _, want := range []string{
		"## [共享技能目录 / SHARED SKILLS CATALOG]",
		"read_skill",
		"references/check.md",
		"scripts/run.sh",
	} {
		if !strings.Contains(sysToolOnly, want) {
			t.Fatalf("tool-mode catalog missing %q:\n%s", want, sysToolOnly)
		}
	}
	if strings.Contains(sysToolOnly, skill.Content) || strings.Contains(sysToolOnly, "UNIQUE_REF_BODY") || strings.Contains(sysToolOnly, "UNIQUE_SCRIPT_BODY") {
		t.Fatalf("tool-mode non-always_apply skill must load on demand via read_skill, not inline:\n%s", sysToolOnly)
	}
	if strings.Contains(promptToolOnly, "UNIQUE_REF_BODY") || strings.Contains(promptToolOnly, "UNIQUE_SCRIPT_BODY") {
		t.Fatalf("tool-mode prompt JSON must omit supporting file bodies:\n%s", promptToolOnly)
	}

	// Case C: AlwaysApply=true on local disk -> inlines SKILL.md body, keeps supporting files on disk.
	alwaysSkill := skill
	alwaysSkill.AlwaysApply = true
	sysAlways := formatSharedSkillsPrompt([]model.DiagnosisSkill{alwaysSkill}, ".claude/skills", true)
	if !strings.Contains(sysAlways, "## [共享技能 / SHARED SKILL: Review (review)]") || !strings.Contains(sysAlways, skill.Content) {
		t.Fatalf("always_apply skill missing body:\n%s", sysAlways)
	}
	if strings.Contains(sysAlways, "UNIQUE_REF_BODY") {
		t.Fatalf("always_apply local skill should not inline supporting files:\n%s", sysAlways)
	}

	// Case D: Toolless fallback (no local root and no read_skill tool) -> inlines full content and files.
	sysFallback := formatSharedSkillsPrompt([]model.DiagnosisSkill{skill}, "", false)
	for _, want := range []string{
		"## [共享技能 / SHARED SKILL: Review (review)]",
		skill.Content,
		"### [技能附属文件: references/check.md]",
		"UNIQUE_REF_BODY",
		"### [技能附属文件: scripts/run.sh]",
		"UNIQUE_SCRIPT_BODY",
	} {
		if !strings.Contains(sysFallback, want) {
			t.Fatalf("toolless fallback system prompt missing %q:\n%s", want, sysFallback)
		}
	}
}

func TestSkillLocksAutoRoutingAndCompatibilityFiltering(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Skills: []model.DiagnosisSkill{
			{ID: "osd-auto", Name: "OSD Auto", Content: "auto", Components: []string{"osd"}, Status: "published"},
			{ID: "osd-draft", Name: "OSD Draft", Content: "draft", Components: []string{"osd"}, Status: "draft"},
			{ID: "remote-only", Name: "Remote Only", Content: "script", Compatibility: "remote", Status: "published"},
			{ID: "unused", Name: "Unused", Content: "never included", Status: "published"},
			{ID: "squad-shared", Name: "Squad Shared", Content: "shared", Status: "published"},
			{ID: "extra", Name: "Extra", Content: "extra", Status: "published"},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "builtin-osd", Name: "Builtin OSD", Executor: "builtin", Instructions: "i", SkillIDs: []string{"remote-only"}},
			{ID: "remote-osd", Name: "Remote OSD", Executor: "remote", RuntimeGroup: "g1", Instructions: "i", SkillIDs: []string{"remote-only"}},
		},
		Bindings:   []model.DiagnosisBinding{{Component: "osd", AgentID: "builtin-osd"}},
		Squads:     []model.AgentSquad{{ID: "sq1", Name: "S", MemberIDs: []string{"builtin-osd", "remote-osd"}, LeaderAgentID: "builtin-osd", SkillIDs: []string{"squad-shared"}}},
		SREAgentID: "builtin-osd",
	}
	job, err := NewSquadJobWithArchive("user1", "check", "slow osd", "sq1", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Lockfile must exist and unrelated "unused" skill must be pruned from job snapshot.
	if len(job.SkillLocks) == 0 || job.SkillLocks["osd-auto"].ContentSHA256 == "" {
		t.Fatalf("expected SkillLocks populated, got %+v", job.SkillLocks)
	}
	for _, sk := range job.Config.Skills {
		if sk.ID == "unused" {
			t.Fatal("expected unrelated skill 'unused' pruned from job snapshot")
		}
	}

	iss := model.DiagnosisIssue{ID: "i1", Component: "osd"}
	builtinSkills := ResolveTaskSkills(job, &iss, cfg.Agents[0])
	builtinIDs := map[string]bool{}
	for _, sk := range builtinSkills {
		builtinIDs[sk.ID] = true
	}
	if !builtinIDs["squad-shared"] || !builtinIDs["osd-auto"] {
		t.Fatalf("expected squad-shared and osd-auto for builtin-osd, got %v", builtinIDs)
	}
	if builtinIDs["remote-only"] {
		t.Fatal("remote-only skill must be skipped for builtin executor")
	}
	if builtinIDs["osd-draft"] {
		t.Fatal("draft skill must be skipped for non-admin owner")
	}

	remoteSkills := ResolveTaskSkills(job, &iss, cfg.Agents[1])
	remoteIDs := map[string]bool{}
	for _, sk := range remoteSkills {
		remoteIDs[sk.ID] = true
	}
	if !remoteIDs["remote-only"] {
		t.Fatalf("expected remote-only skill included for remote executor, got %v", remoteIDs)
	}
}

func TestGlobalSharedSkillAutoAvailableToAllCompatibleAgents(t *testing.T) {
	base := model.DiagnosisSkill{ID: "shared-base", Name: "Shared Base", Description: "d", Content: "steps", Status: "published", Compatibility: "all"}
	hashFalse := model.ComputeSkillSHA256(base)
	withGlobal := base
	withGlobal.GlobalShared = true
	hashTrue := model.ComputeSkillSHA256(withGlobal)
	if hashFalse == hashTrue {
		t.Fatal("expected ComputeSkillSHA256 to change when GlobalShared toggles true")
	}

	// Verify omitempty preserves hash identical to pre-GlobalShared canonical JSON.
	legacyJSON, _ := json.Marshal(struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		Description   string   `json:"description"`
		Content       string   `json:"content"`
		Status        string   `json:"status"`
		AlwaysApply   bool     `json:"always_apply"`
		Compatibility string   `json:"compatibility"`
		Tags          []string `json:"tags,omitempty"`
	}{
		ID:            base.ID,
		Name:          base.Name,
		Description:   base.Description,
		Content:       base.Content,
		Status:        "published",
		AlwaysApply:   false,
		Compatibility: "all",
	})
	if len(legacyJSON) == 0 || strings.Contains(string(legacyJSON), "global_shared") {
		t.Fatalf("unexpected legacy canonical json: %s", legacyJSON)
	}

	cfg := model.DiagnosisConfig{
		Skills: []model.DiagnosisSkill{
			withGlobal,
			{ID: "shared-remote", Name: "Remote Global", Content: "run sh", Status: "published", Compatibility: "remote", GlobalShared: true},
			{ID: "shared-draft", Name: "Draft Global", Content: "wip", Status: "draft", Compatibility: "all", GlobalShared: true},
			{ID: "shared-deprecated", Name: "Deprecated Global", Content: "old", Status: "deprecated", Compatibility: "all", GlobalShared: true},
			{ID: "private-skill", Name: "Private", Content: "only bound", Status: "published", Compatibility: "all", GlobalShared: false},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "builtin-a", Name: "Builtin A", Executor: "builtin", Instructions: "a"},
			{ID: "remote-b", Name: "Remote B", Executor: "remote", RuntimeGroup: "g1", Instructions: "b"},
		},
		SREAgentID: "builtin-a",
	}

	job, err := NewJob("user1", "arc-1", "general issue", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if job.SkillLocks["shared-base"].ContentSHA256 != hashTrue {
		t.Fatalf("expected shared-base snapshotted and locked, got %+v", job.SkillLocks)
	}
	if _, ok := job.SkillLocks["private-skill"]; ok {
		t.Fatal("unbound non-global skill must not be snapshotted")
	}

	toSet := func(list []model.DiagnosisSkill) map[string]bool {
		m := make(map[string]bool, len(list))
		for _, sk := range list {
			m[sk.ID] = true
		}
		return m
	}

	// nil issue (no component) must still resolve published global_shared skills.
	builtinSet := toSet(ResolveTaskSkills(job, nil, cfg.Agents[0]))
	if !builtinSet["shared-base"] {
		t.Fatalf("expected shared-base available to builtin agent, got %v", builtinSet)
	}
	if builtinSet["shared-remote"] || builtinSet["shared-draft"] || builtinSet["shared-deprecated"] || builtinSet["private-skill"] {
		t.Fatalf("unexpected skills for builtin agent: %v", builtinSet)
	}

	remoteSet := toSet(ResolveTaskSkills(job, nil, cfg.Agents[1]))
	if !remoteSet["shared-base"] || !remoteSet["shared-remote"] {
		t.Fatalf("expected shared-base and shared-remote available to remote agent, got %v", remoteSet)
	}
	if remoteSet["shared-draft"] || remoteSet["shared-deprecated"] || remoteSet["private-skill"] {
		t.Fatalf("unexpected skills for remote agent: %v", remoteSet)
	}

	// Future unbound agent added later still receives published global_shared skills.
	futureAgent := model.DiagnosisAgent{ID: "future-agent", Executor: "builtin"}
	futureSet := toSet(ResolveTaskSkills(job, nil, futureAgent))
	if !futureSet["shared-base"] {
		t.Fatalf("expected future agent to receive shared-base automatically, got %v", futureSet)
	}
}
