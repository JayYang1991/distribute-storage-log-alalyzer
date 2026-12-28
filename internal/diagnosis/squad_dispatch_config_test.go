package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func baseDispatchTestConfig() model.DiagnosisConfig {
	return model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "osd", Name: "OSD Expert", Instructions: "osd", Executor: "builtin"},
			{ID: "net", Name: "Net Expert", Instructions: "net", Executor: "builtin"},
			{ID: "rev", Name: "Reviewer", Instructions: "review", Executor: "builtin"},
			{ID: "ext", Name: "External", Instructions: "ext", Executor: "builtin"},
		},
	}
}

func TestValidateSquads_DispatchExtensions(t *testing.T) {
	cfg := baseDispatchTestConfig()
	valid := model.AgentSquad{
		ID:            "sq-valid",
		Name:          "Valid",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd", "net", "rev"},
		MemberProfiles: []model.SquadMemberProfile{
			{AgentID: "osd", Role: "主排查", Capabilities: []string{"io", "bluestore"}, DispatchMode: "required", Priority: 90, FallbackAgentID: "net", MaxTasksPerJob: 2},
			{AgentID: "rev", Role: "复核", DispatchMode: "reviewer"},
		},
		DispatchPolicy: &model.SquadDispatchPolicy{
			Mode:                     "blueprint_seed",
			MaxRounds:                8,
			MaxAssignmentsPerRound:   6,
			MaxTotalStages:           40,
			RequireIndependentReview: true,
			RoutingStrategy:          "rules_first",
			DefaultCriteria: []model.SquadAcceptanceCriterion{
				{ID: "C1", Description: "定位主因", Verification: "核验报告"},
			},
		},
		RoutingRules: []model.SquadRoutingRule{
			{ID: "r1", Name: "OSD IO", Enabled: true, Priority: 10, Keywords: []string{"osd"}, Regex: `(?i)slow\s+ops`, TargetAgentIDs: []string{"osd"}, Enforce: true},
		},
		StageBlueprints: []model.SquadStageBlueprint{
			{ID: "s1", Group: "fast", Title: "初筛", AgentID: "osd", Instructions: "排查 {{title}}"},
			{ID: "s2", Group: "fast", Title: "复核", AgentID: "rev", Instructions: "复核", DependsOn: []string{"s1"}},
		},
	}
	cfg.Squads = []model.AgentSquad{valid}
	if err := ValidateSquads(cfg); err != nil {
		t.Fatalf("expected valid squad config, got: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*model.AgentSquad)
	}{
		{"self_fallback", func(s *model.AgentSquad) { s.MemberProfiles[0].FallbackAgentID = "osd" }},
		{"non_member_fallback", func(s *model.AgentSquad) { s.MemberProfiles[0].FallbackAgentID = "ext" }},
		{"invalid_regex", func(s *model.AgentSquad) { s.RoutingRules[0].Regex = "[unclosed" }},
		{"dag_cycle", func(s *model.AgentSquad) { s.StageBlueprints[0].DependsOn = []string{"s2"} }},
		{"cross_group_dep", func(s *model.AgentSquad) {
			s.StageBlueprints = append(s.StageBlueprints, model.SquadStageBlueprint{
				ID: "s3", Group: "other", Title: "Cross", AgentID: "net", Instructions: "x", DependsOn: []string{"s1"},
			})
		}},
		{"max_rounds_oob", func(s *model.AgentSquad) { s.DispatchPolicy.MaxRounds = 99 }},
		{"max_total_stages_oob", func(s *model.AgentSquad) { s.DispatchPolicy.MaxTotalStages = 2 }},
		{"invalid_dispatch_mode", func(s *model.AgentSquad) { s.DispatchPolicy.Mode = "unknown" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dup := valid
			dup.MemberProfiles = append([]model.SquadMemberProfile(nil), valid.MemberProfiles...)
			dpCopy := *valid.DispatchPolicy
			dup.DispatchPolicy = &dpCopy
			dup.RoutingRules = append([]model.SquadRoutingRule(nil), valid.RoutingRules...)
			dup.StageBlueprints = append([]model.SquadStageBlueprint(nil), valid.StageBlueprints...)
			tc.mutate(&dup)
			cfg.Squads = []model.AgentSquad{dup}
			if err := ValidateSquads(cfg); err == nil {
				t.Fatalf("expected error for case %s, got nil", tc.name)
			}
		})
	}
}

func TestSquadRouting_RulesPriorityAndFastPath(t *testing.T) {
	cfg := baseDispatchTestConfig()
	sq := model.AgentSquad{
		ID:            "sq-rt",
		Name:          "Routing Squad",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd", "net", "rev"},
		SchedulingPolicy: &model.SquadSchedulingPolicy{
			EnableFastPathSolo: true,
		},
		MemberProfiles: []model.SquadMemberProfile{
			{AgentID: "osd", Capabilities: []string{"bluestore"}, DispatchMode: "required"},
			{AgentID: "net", Capabilities: []string{"rdma"}},
		},
		RoutingRules: []model.SquadRoutingRule{
			{
				ID: "low", Name: "Low Prio", Enabled: true, Priority: 5,
				Keywords: []string{"timeout"}, TargetAgentIDs: []string{"net"}, StagePresetID: "low-preset",
			},
			{
				ID: "high", Name: "High Prio", Enabled: true, Priority: 50,
				Regex: `(?i)ceph.*timeout`, ArchiveTags: []string{"prod"},
				TargetAgentIDs: []string{"osd"}, TargetComponents: []string{"osd"},
				StagePresetID: "high-preset", Enforce: true, ExtraInstructions: "先检查 heartbeat",
			},
			{
				ID: "solo", Name: "Direct Ping", Enabled: true, Priority: 80,
				Keywords: []string{"ping-only"}, TargetAgentIDs: []string{"net"},
				ForceFastPathSolo: true,
			},
		},
	}

	dec := EvaluateSquadRouting("Ceph IO timeout", "prod cluster", []string{"PROD"}, &sq, cfg, nil)
	if len(dec.MatchedRules) != 2 || dec.MatchedRules[0].RuleID != "high" {
		t.Fatalf("expected high-prio rule first, got %+v", dec.MatchedRules)
	}
	if dec.ActivePresetGroup != "high-preset" || !dec.HasEnforcedRule || !containsString(dec.RequiredAgents, "osd") {
		t.Fatalf("unexpected routing decision: %+v", dec)
	}

	// Rule ForceFastPathSolo wins.
	soloDec := EvaluateSquadRouting("ping-only check", "", nil, &sq, cfg, nil)
	if !soloDec.FastPathSolo || soloDec.FastPathAgentID != "net" {
		t.Fatalf("expected fast-path solo to net, got %+v", soloDec)
	}

	// Capability tag fast-path works when no rule forces solo.
	capDec := EvaluateSquadRouting("bluestore corruption", "", nil, &sq, cfg, nil)
	if !capDec.FastPathSolo || capDec.FastPathAgentID != "osd" {
		t.Fatalf("expected capability fast-path solo to osd, got %+v", capDec)
	}

	// Exclude conflict emits warning and wins over required.
	ov := &model.SquadDispatchOverrides{ExcludeAgents: []string{"osd"}}
	ovDec := EvaluateSquadRouting("Ceph IO timeout", "", []string{"prod"}, &sq, cfg, ov)
	if containsString(ovDec.RequiredAgents, "osd") || len(ovDec.Warnings) == 0 {
		t.Fatalf("expected osd excluded with warning, got %+v", ovDec)
	}
}

func TestSquadBlueprint_SeedingAndDefaultCriteria(t *testing.T) {
	cfg := baseDispatchTestConfig()
	sq := model.AgentSquad{
		ID:            "sq-bp",
		Name:          "BP Squad",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd", "rev"},
		DispatchPolicy: &model.SquadDispatchPolicy{
			Mode: "blueprint_seed",
		},
		StageBlueprints: []model.SquadStageBlueprint{
			{ID: "s1", Title: "排查", AgentID: "osd", Instructions: "分析 {{title}} ({{archive_id}})"},
			{ID: "s2", Title: "复核", AgentID: "rev", Instructions: "复核 {{description}}", DependsOn: []string{"s1"}},
		},
	}
	cfg.Squads = []model.AgentSquad{sq}

	j, err := NewSquadJobWithOptions("alice", "OSD Slow", "latency spike", "sq-bp", "", cfg, SquadJobOptions{})
	if err != nil {
		t.Fatalf("NewSquadJobWithOptions failed: %v", err)
	}
	if j.Acceptance == nil || j.Acceptance.Status != "frozen" || len(j.Acceptance.Criteria) != 2 {
		t.Fatalf("expected synthesized frozen acceptance criteria, got %+v", j.Acceptance)
	}
	var s1, s2, leader *model.DiagnosisIssue
	for idx := range j.Issues {
		iss := &j.Issues[idx]
		switch iss.RequestKey {
		case "bp-s1":
			s1 = iss
		case "bp-s2":
			s2 = iss
		}
		if iss.Kind == "squad_leader" {
			leader = iss
		}
	}
	if s1 == nil || s2 == nil || leader == nil {
		t.Fatalf("expected bp-s1, bp-s2, and trailing leader, got %+v", j.Issues)
	}
	if s1.QueuedAt.IsZero() {
		t.Fatalf("root blueprint stage s1 should have non-zero QueuedAt")
	}
	if !s2.QueuedAt.IsZero() {
		t.Fatalf("dependent blueprint stage s2 must keep zero QueuedAt until upstream finishes")
	}
	if !containsString(s2.Dependencies, s1.ID) || !containsString(leader.Dependencies, s1.ID) || !containsString(leader.Dependencies, s2.ID) {
		t.Fatalf("unexpected dependencies: s2=%v leader=%v", s2.Dependencies, leader.Dependencies)
	}
	if !strings.Contains(s1.Question, "OSD Slow") || !strings.Contains(s2.Question, "latency spike") {
		t.Fatalf("blueprint placeholders not rendered: s1=%q s2=%q", s1.Question, s2.Question)
	}

	// Default criteria skip planning turn in leader_free mode.
	cfg2 := baseDispatchTestConfig()
	cfg2.Squads = []model.AgentSquad{{
		ID:            "sq-dc",
		Name:          "Default Criteria Squad",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd"},
		DispatchPolicy: &model.SquadDispatchPolicy{
			Mode:            "leader_free",
			DefaultCriteria: []model.SquadAcceptanceCriterion{{ID: "C1", Description: "d1", Verification: "v1"}},
		},
	}}
	j2, err := NewSquadJob("alice", "T", "D", "sq-dc", cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Acceptance.Status != "frozen" || len(j2.Acceptance.Criteria) != 1 || j2.Issues[1].Kind != "squad_leader" {
		t.Fatalf("expected frozen default criteria in leader_free mode, got %+v", j2.Acceptance)
	}
}

func TestSquadDispatch_EnforcementGuards(t *testing.T) {
	now := time.Now().UTC()
	allowInvite := false
	cfg := baseDispatchTestConfig()
	cfg.Squads = []model.AgentSquad{{
		ID:            "sq-guard",
		Name:          "Guard Squad",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd", "net", "rev"},
		MemberProfiles: []model.SquadMemberProfile{
			{AgentID: "osd", DispatchMode: "required", MaxTasksPerJob: 1},
			{AgentID: "rev", DispatchMode: "reviewer"},
		},
		DispatchPolicy: &model.SquadDispatchPolicy{
			Mode:                     "blueprint_strict",
			MaxRounds:                4,
			MaxAssignmentsPerRound:   2,
			AllowDynamicInvite:       &allowInvite,
			RequireIndependentReview: true,
			DefaultCriteria:          []model.SquadAcceptanceCriterion{{ID: "C1", Description: "done", Verification: "check"}},
		},
		StageBlueprints: []model.SquadStageBlueprint{
			{ID: "s1", Title: "Check OSD", AgentID: "osd", Instructions: "check"},
			{ID: "s2", Title: "Review", AgentID: "rev", Instructions: "review", DependsOn: []string{"s1"}},
		},
	}}

	j, err := NewSquadJob("alice", "Guard Test", "desc", "sq-guard", cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Leader cannot invite external specialist when AllowDynamicInvite is false.
	extAgent := cfg.Agents[4]
	leaderAgent := cfg.Agents[0]
	if err := InviteSquadSpecialist(j, extAgent, nil, "leader", true, leaderAgent, now); err == nil || !strings.Contains(err.Error(), "禁止") {
		t.Fatalf("expected dynamic invite rejection, got %v", err)
	}

	// Verify leader guidance contains division contract.
	var leaderIssue *model.DiagnosisIssue
	for idx := range j.Issues {
		if j.Issues[idx].Kind == "squad_leader" {
			leaderIssue = &j.Issues[idx]
			break
		}
	}
	if leaderIssue == nil {
		t.Fatal("missing leader issue")
	}
	task := MakeTask(j, model.DiagnosisRun{ID: "run-1", IssueID: leaderIssue.ID})
	if !strings.Contains(task.Squad.Instructions, "小队分工与分发策略契约") || task.Squad.RoundLimit != 4 {
		t.Fatalf("expected division guidance and RoundLimit=4, got limit=%d instructions=%q", task.Squad.RoundLimit, task.Squad.Instructions)
	}

	// blueprint_strict blocks dispatching non-blueprint agent "net".
	badStrict := model.DiagnosisFinding{
		Summary: "d", Memory: "m", WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{{RequestID: "bad", AgentID: "net", Title: "t", Instructions: "i"}},
	}
	if err := ValidateSquadFinding(j, leaderIssue, badStrict); err == nil || !strings.Contains(err.Error(), "blueprint_strict") {
		t.Fatalf("expected blueprint_strict error, got %v", err)
	}

	// MaxTasksPerJob blocks assigning "osd" a second time (s1 already exists).
	badCap := model.DiagnosisFinding{
		Summary: "d", Memory: "m", WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{{RequestID: "dup-osd", AgentID: "osd", Title: "t", Instructions: "i"}},
	}
	if err := ValidateSquadFinding(j, leaderIssue, badCap); err == nil || !strings.Contains(err.Error(), "最大分派次数上限") {
		t.Fatalf("expected max_tasks_per_job error, got %v", err)
	}

	// Complete blocked until required member "osd" and reviewer "rev" finish.
	complete := model.DiagnosisFinding{
		Summary: "done", Memory: "m", Report: "ok", WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "passed", Reason: "ok", EvidenceIssueIDs: []string{leaderIssue.ID}}},
	}
	if err := ValidateSquadFinding(j, leaderIssue, complete); err == nil || !strings.Contains(err.Error(), "必派成员 osd") {
		t.Fatalf("expected required member guard error, got %v", err)
	}
	for idx := range j.Issues {
		if j.Issues[idx].RequestKey == "bp-s1" {
			j.Issues[idx].Status = "done"
			j.Issues[idx].Result = &model.DiagnosisFinding{Summary: "osd ok", Report: "osd report"}
		}
	}
	if err := ValidateSquadFinding(j, leaderIssue, complete); err == nil || !strings.Contains(err.Error(), "独立复核") {
		t.Fatalf("expected independent review guard error, got %v", err)
	}
	for idx := range j.Issues {
		if j.Issues[idx].RequestKey == "bp-s2" {
			j.Issues[idx].Status = "done"
			j.Issues[idx].Result = &model.DiagnosisFinding{Summary: "rev ok", Report: "rev report"}
		}
	}
	if err := ValidateSquadFinding(j, leaderIssue, complete); err != nil {
		t.Fatalf("expected complete to pass after osd and rev finish, got %v", err)
	}
}

func TestSquadFallback_MemberProfileWithoutGlobalBindings(t *testing.T) {
	cfg := baseDispatchTestConfig()
	cfg.Squads = []model.AgentSquad{{
		ID:            "sq-fb",
		Name:          "Fallback Squad",
		LeaderAgentID: "leader",
		MemberIDs:     []string{"leader", "osd", "net"},
		MemberProfiles: []model.SquadMemberProfile{
			{AgentID: "osd", FallbackAgentID: "net"},
		},
	}}
	j, err := NewSquadJob("alice", "FB", "desc", "sq-fb", cfg)
	if err != nil {
		t.Fatal(err)
	}
	issue := &model.DiagnosisIssue{ID: "issue-m1", Kind: "squad_member", AgentID: "osd"}
	cands := routeCandidates(j, issue)
	if len(cands) != 2 || cands[0] != "osd" || cands[1] != "net" {
		t.Fatalf("expected fallback [osd net] from MemberProfile without global Bindings, got %v", cands)
	}
}
