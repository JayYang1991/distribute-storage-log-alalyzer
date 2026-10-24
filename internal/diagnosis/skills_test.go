package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"testing"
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
