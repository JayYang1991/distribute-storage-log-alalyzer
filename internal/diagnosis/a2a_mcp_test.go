package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestA2APoliciesAndSelfInvocation(t *testing.T) {
	if p, err := NormalizeA2APolicy(""); err != nil || p != "any_agent" {
		t.Fatalf("empty policy should default to any_agent, got %q err=%v", p, err)
	}
	if _, err := NormalizeA2APolicy("everyone"); err == nil {
		t.Fatalf("expected invalid policy rejected")
	}

	caller := model.DiagnosisAgent{ID: "agent-a", Name: "A"}
	other := model.DiagnosisAgent{ID: "agent-b", Name: "B"}

	// Legacy unset policy preserves backward-compatible shared-agent reuse across components.
	if ok, reason := CanAgentInvokeAgent(caller, caller, false); !ok {
		t.Fatalf("legacy unset policy should permit shared-agent reuse, got ok=%v reason=%q", ok, reason)
	}

	// Explicit policy always blocks self-invocation.
	explicitSelf := model.DiagnosisAgent{ID: "agent-a", Name: "A", A2APolicy: "any_agent"}
	if ok, reason := CanAgentInvokeAgent(caller, explicitSelf, true); ok || reason != "self_invocation_not_allowed" {
		t.Fatalf("explicit policy self invocation should fail, got ok=%v reason=%q", ok, reason)
	}

	// disabled
	target := model.DiagnosisAgent{ID: "agent-c", A2APolicy: "disabled"}
	if ok, reason := CanAgentInvokeAgent(caller, target, true); ok || reason != "a2a_disabled" {
		t.Fatalf("disabled policy should fail, got ok=%v reason=%q", ok, reason)
	}

	// squad_leaders
	target.A2APolicy = "squad_leaders"
	if ok, reason := CanAgentInvokeAgent(caller, target, false); ok || reason != "caller_not_squad_leader" {
		t.Fatalf("non-leader should be rejected, got ok=%v reason=%q", ok, reason)
	}
	if ok, _ := CanAgentInvokeAgent(caller, target, true); !ok {
		t.Fatalf("squad leader should be allowed")
	}

	// specific_agents
	target.A2APolicy = "specific_agents"
	target.AllowedCallerAgents = []string{"agent-b"}
	if ok, reason := CanAgentInvokeAgent(caller, target, true); ok || reason != "caller_not_in_allowlist" {
		t.Fatalf("unlisted caller should be rejected, got ok=%v reason=%q", ok, reason)
	}
	if ok, _ := CanAgentInvokeAgent(other, target, false); !ok {
		t.Fatalf("allowlisted caller should be allowed")
	}
}

func TestRequestVerificationEnforcesA2APolicy(t *testing.T) {
	now := time.Now().UTC()
	j := &model.DiagnosisJob{
		ID:      "job-a2a-1",
		Symptom: "OSD slow",
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "osd-agent", Name: "OSD", Instructions: "check osd", Executor: "builtin"},
				{ID: "mon-agent", Name: "MON", Instructions: "check mon", Executor: "builtin", A2APolicy: "disabled"},
			},
		},
		Runs: []model.DiagnosisRun{
			{ID: "run-1", IssueID: "issue-osd", RuntimeID: "rt-1", Status: "running", LeaseUntil: now.Add(5 * time.Minute), Deadline: now.Add(30 * time.Minute)},
		},
		Issues: []model.DiagnosisIssue{
			{
				ID:        "issue-osd",
				Kind:      "component",
				Component: "osd",
				AgentID:   "osd-agent",
				Status:    "in_progress",
			},
			{
				ID:        "issue-mon",
				Kind:      "component",
				Component: "mon",
				AgentID:   "mon-agent",
				Status:    "done",
			},
		},
	}

	_, err := RequestVerification(j, "run-1", "rt-1", model.DiagnosisFollowup{
		RequestID:       "req-1",
		TargetComponent: "mon",
		Question:        "did mon report quorum loss?",
	}, now)
	if err == nil || !strings.Contains(err.Error(), "invocation_not_allowed") {
		t.Fatalf("expected invocation_not_allowed error, got %v", err)
	}
	foundProblem := false
	for _, p := range j.Problems {
		if p.Code == "invocation_not_allowed" {
			foundProblem = true
			break
		}
	}
	if !foundProblem {
		t.Fatalf("expected invocation_not_allowed problem recorded, got %+v", j.Problems)
	}
}

func TestSquadLeaderDispatchEnforcesA2APolicy(t *testing.T) {
	now := time.Now().UTC()
	j := &model.DiagnosisJob{
		ID:   "job-sq-a2a",
		Kind: "squad",
		Squad: &model.AgentSquad{
			ID:            "sq-1",
			Name:          "Test Squad",
			LeaderAgentID: "lead",
			MemberIDs:     []string{"lead", "restricted"},
		},
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "lead", Name: "Lead", Instructions: "lead", Executor: "builtin"},
				{ID: "restricted", Name: "Restricted", Instructions: "sub", Executor: "builtin", A2APolicy: "specific_agents", AllowedCallerAgents: []string{"other-lead"}},
			},
		},
		Issues: []model.DiagnosisIssue{
			{ID: "root", Kind: "root", Status: "in_progress"},
			{ID: "leader-1", Kind: "squad_leader", AgentID: "lead", Status: "in_progress"},
		},
		Acceptance: &model.SquadAcceptance{
			Status:   "frozen",
			Criteria: []model.SquadAcceptanceCriterion{{ID: "C1", Description: "done"}},
		},
	}
	err := ValidateSquadFinding(j, &j.Issues[1], model.DiagnosisFinding{
		Summary:        "dispatch",
		Memory:         "mem",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{{
			RequestID:    "a1",
			AgentID:      "restricted",
			Title:        "check logs",
			Instructions: "inspect",
		}},
	})
	_ = now
	if err == nil || !strings.Contains(err.Error(), "invocation_not_allowed") {
		t.Fatalf("expected squad dispatch blocked by A2A policy, got %v", err)
	}
}

func TestValidateAgentMCPServers(t *testing.T) {
	valid := []model.AgentMCPServer{
		{Name: "github", Transport: "stdio", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}, Env: map[string]string{"GITHUB_TOKEN": "tok"}},
		{Name: "remote-http", Transport: "http", URL: "https://mcp.internal/api"},
		{Name: "remote-sse", Transport: "sse", URL: "http://127.0.0.1:9000/sse"},
	}
	if err := ValidateAgentMCPServers(valid); err != nil {
		t.Fatalf("expected valid MCP servers to pass, got %v", err)
	}

	invalid := []struct {
		name    string
		servers []model.AgentMCPServer
	}{
		{"bad name", []model.AgentMCPServer{{Name: "bad name!", Command: "node"}}},
		{"duplicate", []model.AgentMCPServer{{Name: "dup", Command: "node"}, {Name: "dup", Command: "node"}}},
		{"stdio missing cmd", []model.AgentMCPServer{{Name: "s1", Transport: "stdio"}}},
		{"http missing scheme", []model.AgentMCPServer{{Name: "h1", Transport: "http", URL: "ftp://bad"}}},
		{"bad transport", []model.AgentMCPServer{{Name: "t1", Transport: "grpc", URL: "https://x"}}},
		{"control plane env", []model.AgentMCPServer{{Name: "e1", Command: "node", Env: map[string]string{"DIAGNOSIS_TOKEN": "x"}}}},
		{"too many", make([]model.AgentMCPServer, 17)},
	}
	for _, tc := range invalid {
		if err := ValidateAgentMCPServers(tc.servers); err == nil {
			t.Errorf("case %q: expected validation error, got nil", tc.name)
		}
	}
}
