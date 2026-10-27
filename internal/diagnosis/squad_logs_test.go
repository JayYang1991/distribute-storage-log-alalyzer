package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"testing"
)

func TestSquadArchiveScopeAndSnapshot(t *testing.T) {
	cfg := squadConfig()
	cfg.Bindings = []model.DiagnosisBinding{
		{Component: "storage", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"storage/**"}, Exclude: []string{"storage/denied.log"}}},
		{Component: "leader", AgentID: "leader", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"leader/**"}}},
		{Component: "outside", AgentID: "outsider", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"outside/**"}}},
	}
	job, err := NewSquadJobWithArchive("admin", "inspect", "logs", "delivery", "arc", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(job.Config.Bindings) != 2 {
		t.Fatal("unrelated bindings retained")
	}
	cfg.Bindings[0].FileAccess.Include[0] = "outside/**"
	member := model.DiagnosisIssue{ID: "member", Kind: "squad_member", AgentID: "worker"}
	leader := job.Issues[1]
	for _, test := range []struct {
		issue *model.DiagnosisIssue
		file  string
		allow bool
	}{
		{&member, "storage/a.log", true}, {&member, "leader/a.log", false}, {&member, "storage/denied.log", false},
		{&leader, "storage/a.log", true}, {&leader, "leader/a.log", true}, {&leader, "outside/a.log", false},
		{&member, "storage/secret.key", false}, {&member, "../storage/a.log", false},
	} {
		if got := IsFileAllowedForIssue(job, test.issue, test.file); got != test.allow {
			t.Fatalf("%s %s allowed=%v", test.issue.AgentID, test.file, got)
		}
	}
	job.Issues = append(job.Issues, member)
	task := MakeTask(job, model.DiagnosisRun{IssueID: member.ID})
	if task.ArchiveID != "arc" || len(task.ConfiguredFiles) != 1 || task.ConfiguredFiles[0] != "storage/**" || FindTool(task.Tools, "plan_log_analysis") == nil || FindTool(task.Tools, "list_component_logs") == nil {
		t.Fatal("missing portable archive inputs")
	}
	task.FileAccess.Include[0] = "changed/**"
	if job.Config.Bindings[0].FileAccess.Include[0] != "storage/**" {
		t.Fatal("task config aliases snapshot")
	}
	generic, err := NewSquadJob("admin", "generic", "", "delivery", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if FindTool(MakeTask(generic, model.DiagnosisRun{IssueID: generic.Issues[1].ID}).Tools, "plan_log_analysis") != nil || IsFileAllowedForIssue(generic, &generic.Issues[1], "storage/a.log") {
		t.Fatal("generic squad gained archive access")
	}
}
