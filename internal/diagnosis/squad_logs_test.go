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

func TestSquadArchiveScopeFallback(t *testing.T) {
	// Case 1: len(cfg.Bindings) == 0 in archive squad
	cfgEmpty := squadConfig()
	cfgEmpty.Bindings = nil
	jobNoBindings, err := NewSquadJobWithArchive("admin", "diagnose", "check errors", "delivery", "arc-1", cfgEmpty)
	if err != nil {
		t.Fatal(err)
	}
	member := model.DiagnosisIssue{ID: "member-1", Kind: "squad_member", AgentID: "worker"}
	jobNoBindings.Issues = append(jobNoBindings.Issues, member)

	bindings := SquadArchiveBindings(jobNoBindings, &member)
	if len(bindings) == 0 {
		t.Fatal("expected fallback bindings for archive squad without explicit config bindings")
	}
	if bindings[0].Component != "General" || len(bindings[0].FileAccess.Include) == 0 || bindings[0].FileAccess.Include[0] != "**" {
		t.Fatalf("expected General with ** fallback, got %+v", bindings[0])
	}
	if !IsFileAllowedForIssue(jobNoBindings, &member, "any/log/file.log") {
		t.Fatal("expected file to be allowed under fallback full-archive access")
	}

	tools := SquadTaskToolCatalog(jobNoBindings, &member)
	for _, expectedTool := range []string{"read_log_context", "register_local_evidence", "search_logs", "list_directory"} {
		if FindTool(tools, expectedTool) == nil {
			t.Fatalf("expected tool %s to be present in squad member tool catalog", expectedTool)
		}
	}

	// Case 2: len(cfg.Bindings) > 0, but member has no explicit binding
	cfgPartial := squadConfig()
	cfgPartial.Squads[0].MemberIDs = append(cfgPartial.Squads[0].MemberIDs, "triage-agent")
	cfgPartial.Agents = append(cfgPartial.Agents, model.DiagnosisAgent{ID: "triage-agent", Executor: "builtin", Instructions: "triage"})
	cfgPartial.Bindings = []model.DiagnosisBinding{
		{Component: "storage", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"storage/**"}}},
	}
	jobPartial, err := NewSquadJobWithArchive("admin", "diagnose-partial", "check errors", "delivery", "arc-2", cfgPartial)
	if err != nil {
		t.Fatal(err)
	}
	unmappedMember := model.DiagnosisIssue{ID: "member-triage", Kind: "squad_member", AgentID: "triage-agent"}
	jobPartial.Issues = append(jobPartial.Issues, unmappedMember)

	triageBindings := SquadArchiveBindings(jobPartial, &unmappedMember)
	if len(triageBindings) == 0 {
		t.Fatal("expected unmapped squad member to inherit squad authorized bindings")
	}
	if triageBindings[0].Component != "storage" {
		t.Fatalf("expected inherited storage binding, got %+v", triageBindings[0])
	}
	if !IsFileAllowedForIssue(jobPartial, &unmappedMember, "storage/osd.log") {
		t.Fatal("expected storage/osd.log to be allowed for unmapped member inheriting squad scope")
	}
	if IsFileAllowedForIssue(jobPartial, &unmappedMember, "network/net.log") {
		t.Fatal("expected network/net.log to be denied outside squad scope")
	}
	triageTools := SquadTaskToolCatalog(jobPartial, &unmappedMember)
	if FindTool(triageTools, "read_log_context") == nil || FindTool(triageTools, "register_local_evidence") == nil {
		t.Fatal("expected unmapped squad member to have read_log_context and register_local_evidence")
	}
}
