package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func directSquadTestConfig() model.DiagnosisConfig {
	return model.DiagnosisConfig{
		SREAgentID: "leader",
		Skills: []model.DiagnosisSkill{
			{ID: "ceph-osd", Name: "Ceph OSD", Content: "check osd latency"},
			{ID: "net-diag", Name: "Network", Content: "check packet loss"},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Executor: "builtin", Instructions: "coordinate", SkillIDs: []string{"net-diag"}},
			{ID: "storage", Name: "Storage", Executor: "builtin", Instructions: "diagnose storage", SkillIDs: []string{"ceph-osd"}},
			{ID: "net", Name: "Network", Executor: "builtin", Instructions: "diagnose net", SkillIDs: []string{"net-diag"}},
			{ID: "outsider", Name: "Outsider", Executor: "builtin", Instructions: "external"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "storage", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"osd/**"}}},
			{Component: "mon", AgentID: "storage", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"mon/**"}}},
			{Component: "network", AgentID: "net", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"net/**"}}},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq1",
				Name:          "Storage Squad",
				WorkflowType:  "diagnostic",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader", "storage", "net"},
				Instructions:  "优先检查心跳超时",
			},
		},
	}
}

func TestNewSquadJobDirectModeCreationAndGuards(t *testing.T) {
	cfg := directSquadTestConfig()

	if _, err := NewSquadJobWithOptions("admin", "bad mode", "desc", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "unknown",
	}); err == nil {
		t.Fatal("expected invalid execution_mode to be rejected")
	}
	if _, err := NewSquadJobWithOptions("admin", "missing agent", "desc", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "direct",
	}); err == nil {
		t.Fatal("expected missing direct_agent_id to be rejected")
	}
	if _, err := NewSquadJobWithOptions("admin", "non-member", "desc", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "direct",
		DirectAgentID: "outsider",
	}); err == nil {
		t.Fatal("expected non-member direct_agent_id to be rejected")
	}

	job, err := NewSquadJobWithOptions("admin", "Analyze OSD lag", "Check 13:20", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "direct",
		DirectAgentID: "storage",
	})
	if err != nil {
		t.Fatalf("NewSquadJobWithOptions failed: %v", err)
	}
	if !job.IsDirectSquad() || job.EffectiveExecutionMode() != "direct" {
		t.Fatalf("expected direct squad job, got mode=%q", job.ExecutionMode)
	}
	if job.Acceptance != nil {
		t.Fatalf("expected nil acceptance in direct mode, got %+v", job.Acceptance)
	}
	if job.DirectAgentID != "storage" || job.DirectComponent != "osd, mon" {
		t.Fatalf("unexpected direct target: agent=%q component=%q", job.DirectAgentID, job.DirectComponent)
	}
	if len(job.Issues) != 2 {
		t.Fatalf("expected [root, member], got %d issues", len(job.Issues))
	}
	if job.Issues[0].Kind != "root" || job.Issues[0].Phase != "direct_execution" {
		t.Fatalf("unexpected root issue: %+v", job.Issues[0])
	}
	if job.Issues[1].Kind != "squad_member" || job.Issues[1].AgentID != "storage" || job.Issues[1].Component != "osd, mon" {
		t.Fatalf("unexpected member issue: %+v", job.Issues[1])
	}
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			t.Fatalf("direct mode must not create squad_leader issue: %+v", iss)
		}
	}
	if len(job.Config.Agents) != 1 || job.Config.Agents[0].ID != "storage" {
		t.Fatalf("expected trimmed snapshot agents to [storage], got %+v", job.Config.Agents)
	}
	if len(job.Config.Skills) != 1 || job.Config.Skills[0].ID != "ceph-osd" {
		t.Fatalf("expected trimmed snapshot skills to [ceph-osd], got %+v", job.Config.Skills)
	}
	if len(job.Config.Bindings) != 2 {
		t.Fatalf("expected 2 storage bindings, got %+v", job.Config.Bindings)
	}
}

func TestDirectSquadCompletionBlockedResumeRetryAndSteer(t *testing.T) {
	cfg := directSquadTestConfig()
	now := time.Now().UTC()
	job, err := NewSquadJobWithOptions("admin", "Analyze OSD lag", "Check 13:20", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "direct",
		DirectAgentID: "storage",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Tool catalog omits multi-agent orchestration tools, retains archive & discussion tools
	task := MakeTask(job, model.DiagnosisRun{IssueID: job.Issues[1].ID})
	if task.Squad == nil || task.Squad.ExecutionMode != "direct" {
		t.Fatalf("expected Squad.ExecutionMode=direct, got %+v", task.Squad)
	}
	if !strings.Contains(task.Squad.Instructions, "优先检查心跳超时") {
		t.Fatalf("expected squad instructions to survive in direct mode, got %q", task.Squad.Instructions)
	}
	if FindTool(task.Tools, "list_squad_members") != nil || FindTool(task.Tools, "read_squad_report_group") != nil {
		t.Fatalf("expected multi-member orchestration tools omitted in direct mode")
	}
	if FindTool(task.Tools, "register_local_evidence") == nil || FindTool(task.Tools, "post_squad_message") == nil {
		t.Fatalf("expected archive and squad message tools retained in direct mode")
	}

	// Execute uses direct prompt instructions
	var capturedSystem string
	_, err = Execute(context.Background(), task,
		func(_ context.Context, system, _ string) (string, error) {
			capturedSystem = system
			return `{"result":{"summary":"done","memory":"ok","report":"full report","workflow_action":"complete"}}`, nil
		},
		func(context.Context, ToolRequest) (json.RawMessage, error) { return json.RawMessage(`{}`), nil },
		func(string, string, ...string) error { return nil },
	)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(capturedSystem, "专家直达模式") {
		t.Fatalf("expected direct executor instructions in system prompt")
	}

	// Direct leader directive must be rejected
	if _, err := AddSquadLeaderDirective(job, "force", nil, nil, nil, "admin", now); err == nil {
		t.Fatal("expected AddSquadLeaderDirective to fail in direct mode")
	}

	// Blocked completion marks root blocked without leader
	run1, err := Claim(job, "builtin", now, nil)
	if err != nil {
		t.Fatalf("expected Claim to succeed for direct member: %v", err)
	}
	if err := CompleteSquad(job, run1.ID, "builtin", model.DiagnosisFinding{
		Summary:          "missing osd log",
		Memory:           "blocked on missing log",
		Report:           "need osd.1.log",
		WorkflowAction:   "blocked",
		BlockingReason:   "missing_input",
		BlockingResource: "osd.1.log",
	}, job.Issues[1].MemoryRevision, now); err != nil {
		t.Fatalf("CompleteSquad blocked failed: %v", err)
	}
	if job.Issues[0].Status != "blocked" || job.Issues[0].Phase != "human_input_required" {
		t.Fatalf("expected root blocked, got %+v", job.Issues[0])
	}

	// ResumeSquad appends direct squad_member, never squad_leader
	if err := ResumeSquad(job, "uploaded osd.1.log", now.Add(time.Second), "admin"); err != nil {
		t.Fatalf("ResumeSquad failed: %v", err)
	}
	lastIdx := len(job.Issues) - 1
	last := job.Issues[lastIdx]
	if last.Kind != "squad_member" || last.AgentID != "storage" {
		t.Fatalf("expected ResumeSquad to append storage squad_member, got %+v", last)
	}

	// CompleteSquad with complete marks root delivered immediately without acceptance
	run2, err := Claim(job, "builtin", now.Add(2*time.Second), nil)
	if err != nil {
		t.Fatalf("expected Claim to succeed for resumed direct member: %v", err)
	}
	if err := CompleteSquad(job, run2.ID, "builtin", model.DiagnosisFinding{
		Summary:        "OSD slow ops root cause found",
		Memory:         "disk stall",
		Report:         "Detailed storage analysis report",
		WorkflowAction: "complete",
	}, job.Issues[lastIdx].MemoryRevision, now.Add(2*time.Second)); err != nil {
		t.Fatalf("CompleteSquad complete failed: %v", err)
	}
	if job.Issues[0].Status != "done" || job.Issues[0].Phase != "delivered" || job.Issues[0].Result == nil || job.Issues[0].Result.Report != "Detailed storage analysis report" {
		t.Fatalf("expected root delivered with member report, got %+v", job.Issues[0])
	}

	// SteerSquadStage on root appends direct squad_member referencing previous report, no squad_leader
	if err := SteerSquadStage(job, job.Issues[0].ID, "check P99 latency", false, now.Add(3*time.Second), "admin"); err != nil {
		t.Fatalf("SteerSquadStage root failed: %v", err)
	}
	steered := job.Issues[len(job.Issues)-1]
	if steered.Kind != "squad_member" || steered.AgentID != "storage" || len(steered.ArtifactIssueIDs) != 1 || steered.ArtifactIssueIDs[0] != last.ID {
		t.Fatalf("unexpected steered stage: %+v", steered)
	}
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			t.Fatalf("direct mode must never spawn squad_leader: %+v", iss)
		}
	}

	// MaintainSquadQueues timeout marks root blocked
	job.Issues[len(job.Issues)-1].QueuedAt = now.Add(-2 * time.Hour)
	job.Config.QueueTimeoutSec = 60
	MaintainSquadQueues(job, now, func(model.DiagnosisAgent) string { return "offline" })
	if job.Issues[0].Status != "blocked" {
		t.Fatalf("expected queue timeout in direct mode to mark root blocked, got %+v", job.Issues[0])
	}

	// RetrySquadJob retries failed member or appends direct member
	if err := RetrySquadJob(job, "retry after runtime up", now.Add(time.Minute), "admin"); err != nil {
		t.Fatalf("RetrySquadJob failed: %v", err)
	}
	if job.Issues[0].Status != "in_progress" {
		t.Fatalf("expected root in_progress after retry, got %+v", job.Issues[0])
	}
	for _, iss := range job.Issues {
		if iss.Kind == "squad_leader" {
			t.Fatalf("retry must never spawn squad_leader in direct mode: %+v", iss)
		}
	}
}

func TestEscalateDirectSquadJob(t *testing.T) {
	cfg := directSquadTestConfig()
	now := time.Now().UTC()

	// Reject escalating an orchestrated job
	orchJob, err := NewSquadJobWithArchive("admin", "Normal squad", "desc", "sq1", "arc-1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EscalateDirectSquadJob(orchJob, "admin", "", cfg, now); err == nil {
		t.Fatal("expected orchestrated job escalation to fail")
	}

	directJob, err := NewSquadJobWithOptions("admin", "Analyze OSD lag", "Original goal", "sq1", "arc-1", cfg, SquadJobOptions{
		ExecutionMode: "direct",
		DirectAgentID: "storage",
	})
	if err != nil {
		t.Fatal(err)
	}
	directJob.WindowStart = "2026-11-28 09:00:00"
	directJob.WindowEnd = "2026-11-28 09:30:00"
	directJob.Priority = 2
	directJob.EnableLogKBPreTriage = true
	directJob.ArchiveName = "cluster.tar.gz"
	directJob.ArchiveTags = []string{"prod"}
	directJob.Evidence = []model.DiagnosisEvidence{{ID: "ev-direct-1", IssueID: directJob.Issues[1].ID, File: "osd/osd.log"}}

	run1, err := Claim(directJob, "builtin", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CompleteSquad(directJob, run1.ID, "builtin", model.DiagnosisFinding{
		Summary:        "Suspected network peer stall",
		Memory:         "osd clean, peer timeout",
		Report:         "Storage logs show peer connection reset from net node.",
		WorkflowAction: "complete",
	}, directJob.Issues[1].MemoryRevision, now); err != nil {
		t.Fatal(err)
	}

	escalated, err := EscalateDirectSquadJob(directJob, "operator", "Please inspect network logs too", cfg, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("EscalateDirectSquadJob failed: %v", err)
	}
	if escalated.EffectiveExecutionMode() != "orchestrated" || escalated.IsDirectSquad() {
		t.Fatalf("expected orchestrated escalated job, got mode=%q", escalated.ExecutionMode)
	}
	if escalated.EscalatedFromJobID != directJob.ID {
		t.Fatalf("expected EscalatedFromJobID=%q, got %q", directJob.ID, escalated.EscalatedFromJobID)
	}
	if escalated.Acceptance == nil || escalated.Acceptance.Status != "planning" {
		t.Fatalf("expected planning acceptance on escalated job, got %+v", escalated.Acceptance)
	}
	if len(escalated.Issues) < 2 || escalated.Issues[1].Kind != "squad_leader" {
		t.Fatalf("expected leader planning issue, got %+v", escalated.Issues)
	}
	if len(escalated.Config.Agents) != 3 {
		t.Fatalf("expected full squad member snapshot (3 agents), got %d", len(escalated.Config.Agents))
	}
	if escalated.WindowStart != directJob.WindowStart || escalated.WindowEnd != directJob.WindowEnd || escalated.Priority != 2 || !escalated.EnableLogKBPreTriage {
		t.Fatalf("expected window/priority/pretriage preserved, got %+v", escalated)
	}
	if len(escalated.Evidence) != 0 {
		t.Fatalf("expected no dangling evidence copied to escalated job, got %+v", escalated.Evidence)
	}
	for _, want := range []string{"Original goal", "Storage logs show peer connection reset from net node.", "Please inspect network logs too"} {
		if !strings.Contains(escalated.TaskDescription, want) {
			t.Fatalf("escalated description missing %q:\n%s", want, escalated.TaskDescription)
		}
	}
}
