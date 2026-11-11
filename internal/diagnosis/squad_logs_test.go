package diagnosis

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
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

// TestSquadLeaderAndMemberLogInputIsolation 看护队长与队员日志预下载输入隔离：
// 1. 队长未配置专属绑定时，作为编排者绝不预下载队员的日志，更不兜底拉取 "**"
// 2. 队长配置了专属绑定时，严格仅预下载客户为队长配置的关联日志，不包含队员日志
// 3. 队员严格仅预下载分配给自身的关联日志
func TestSquadLeaderAndMemberLogInputIsolation(t *testing.T) {
	// 场景 1：客户仅为 worker 配置了关联日志，未为 leader 配置专属绑定
	cfg := squadConfig()
	cfg.Bindings = []model.DiagnosisBinding{
		{Component: "storage", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"storage/**"}}},
	}
	job, err := NewSquadJobWithArchive("admin", "test-isolation", "check", "delivery", "arc-iso", cfg)
	if err != nil {
		t.Fatal(err)
	}
	leaderIssue := job.Issues[1] // squad_leader issue
	taskLeader := MakeTask(job, model.DiagnosisRun{IssueID: leaderIssue.ID})

	if len(taskLeader.ConfiguredFiles) != 0 {
		t.Fatalf("队长未配置专属绑定时，严禁预下载队员日志；当前 ConfiguredFiles = %v", taskLeader.ConfiguredFiles)
	}
	if taskLeader.FileAccess != nil {
		t.Fatalf("队长未配置专属绑定时，FileAccess 应为 nil；当前 FileAccess = %+v", taskLeader.FileAccess)
	}
	// 但队长在服务端依然保留查验队员证据和上下文的权限
	if !IsFileAllowedForIssue(job, &leaderIssue, "storage/osd.1.log") {
		t.Fatal("队长在服务端应保留查验小队成员授权文件的只读工具权限")
	}

	// 场景 2：客户同时为 leader 与 worker 配置了各自专属的关联日志
	cfgDual := squadConfig()
	cfgDual.Bindings = []model.DiagnosisBinding{
		{Component: "cluster-control", AgentID: "leader", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"mon.log", "mgr/**"}}},
		{Component: "storage-daemon", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"osd/**"}}},
	}
	jobDual, err := NewSquadJobWithArchive("admin", "test-dual", "check", "delivery", "arc-dual", cfgDual)
	if err != nil {
		t.Fatal(err)
	}
	dualLeaderIssue := jobDual.Issues[1]
	dualLeaderTask := MakeTask(jobDual, model.DiagnosisRun{IssueID: dualLeaderIssue.ID})

	// 强断言：队长严格且仅预下载自身绑定的关联日志
	if len(dualLeaderTask.ConfiguredFiles) != 2 || dualLeaderTask.ConfiguredFiles[0] != "mon.log" || dualLeaderTask.ConfiguredFiles[1] != "mgr/**" {
		t.Fatalf("队长必须精准预下载客户配置的关联日志，得到: %v", dualLeaderTask.ConfiguredFiles)
	}
	if dualLeaderTask.Issue.Component != "cluster-control" {
		t.Fatalf("队长组件应为 cluster-control，得到: %s", dualLeaderTask.Issue.Component)
	}

	// 针对 worker 生成任务，断言队员严格仅下载自己的 osd/**
	workerIssue := model.DiagnosisIssue{ID: "worker-issue", Kind: "squad_member", AgentID: "worker"}
	jobDual.Issues = append(jobDual.Issues, workerIssue)
	dualWorkerTask := MakeTask(jobDual, model.DiagnosisRun{IssueID: workerIssue.ID})

	if len(dualWorkerTask.ConfiguredFiles) != 1 || dualWorkerTask.ConfiguredFiles[0] != "osd/**" {
		t.Fatalf("队员必须精准预下载客户配置的 osd/**，得到: %v", dualWorkerTask.ConfiguredFiles)
	}

	// 场景 3：无任何组件绑定时，队长绝不生成全量 "**" 预下载规则
	cfgNone := squadConfig()
	cfgNone.Bindings = nil
	jobNone, err := NewSquadJobWithArchive("admin", "test-none", "check", "delivery", "arc-none", cfgNone)
	if err != nil {
		t.Fatal(err)
	}
	noneLeaderIssue := jobNone.Issues[1]
	noneLeaderTask := MakeTask(jobNone, model.DiagnosisRun{IssueID: noneLeaderIssue.ID})

	if len(noneLeaderTask.ConfiguredFiles) != 0 {
		t.Fatalf("无任何配置时队长严禁下发任何预下载文件规则 (严禁通配 **); 得到: %v", noneLeaderTask.ConfiguredFiles)
	}
}

// TestSquadMemberMultipleBindingsAndLegacySupport 验证队员关联多组件、Legacy兼容模式以及分派继承
func TestSquadMemberMultipleBindingsAndLegacySupport(t *testing.T) {
	cfg := squadConfig()
	cfg.Agents = append(cfg.Agents,
		model.DiagnosisAgent{ID: "worker-multi", Name: "多组件专家", Executor: "builtin", Instructions: "负责多组件排查"},
		model.DiagnosisAgent{ID: "worker-legacy", Name: "兼容模式专家", Executor: "builtin", Instructions: "负责旧版兼容排查"},
	)
	cfg.Squads[0].MemberIDs = append(cfg.Squads[0].MemberIDs, "worker-multi", "worker-legacy")

	cfg.Bindings = []model.DiagnosisBinding{
		{Component: "storage-osd", AgentID: "worker-multi", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"osd/**"}}},
		{Component: "storage-mon", AgentID: "worker-multi", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"mon/**"}}},
		{Component: "network-daemon", AgentID: "worker-legacy", FileAccess: &model.ComponentFileAccess{Mode: "legacy"}},
	}

	job, err := NewSquadJobWithArchive("admin", "test-multi", "check", "delivery", "arc-multi", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 验证非队长 Agent 关联多个组件时，所有组件日志均被正确聚合下载，Component 不被置空
	multiIssue := model.DiagnosisIssue{ID: "multi-issue", Kind: "squad_member", AgentID: "worker-multi"}
	job.Issues = append(job.Issues, multiIssue)
	multiTask := MakeTask(job, model.DiagnosisRun{IssueID: multiIssue.ID})

	if len(multiTask.ConfiguredFiles) != 2 {
		t.Fatalf("多组件队员必须聚合下载所有关联组件日志，期望 2 项，得到: %v", multiTask.ConfiguredFiles)
	}
	if !strings.Contains(multiTask.Issue.Component, "storage-osd") || !strings.Contains(multiTask.Issue.Component, "storage-mon") {
		t.Fatalf("多组件队员 Component 应包含所有关联组件名，得到: %q", multiTask.Issue.Component)
	}
	if multiTask.FileAccess == nil || len(multiTask.FileAccess.Include) != 2 {
		t.Fatalf("多组件队员 FileAccess 应聚合所有 Include 规则，得到: %+v", multiTask.FileAccess)
	}

	// 2. 验证非队长 Agent 为 legacy 规则时，Component 不为空且 FileAccess.Mode == legacy，确保客户端正常触发 find_files
	legacyIssue := model.DiagnosisIssue{ID: "legacy-issue", Kind: "squad_member", AgentID: "worker-legacy"}
	job.Issues = append(job.Issues, legacyIssue)
	legacyTask := MakeTask(job, model.DiagnosisRun{IssueID: legacyIssue.ID})

	if legacyTask.Issue.Component != "network-daemon" {
		t.Fatalf("Legacy 队员 Component 必须准确保留为 network-daemon，得到: %q", legacyTask.Issue.Component)
	}
	if legacyTask.FileAccess == nil || legacyTask.FileAccess.Mode != "legacy" {
		t.Fatalf("Legacy 队员 FileAccess.Mode 必须为 legacy，得到: %+v", legacyTask.FileAccess)
	}

	// 3. 验证通过队长 assignment 指定 component 时，队员自动继承并加载对应组件规则
	dispatchIssue := model.DiagnosisIssue{ID: "dispatch-issue", Kind: "squad_member", AgentID: "worker", Component: "storage-osd"}
	job.Issues = append(job.Issues, dispatchIssue)
	dispatchTask := MakeTask(job, model.DiagnosisRun{IssueID: dispatchIssue.ID})

	if len(dispatchTask.ConfiguredFiles) != 1 || dispatchTask.ConfiguredFiles[0] != "osd/**" {
		t.Fatalf("按组件分派队员必须继承对应组件的 osd/** 规则，得到: %v", dispatchTask.ConfiguredFiles)
	}
}
