package manager

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestAgentAndSquadVisibilityEnforcementAndStructuredResume(t *testing.T) {
	s, _ := diagnosisServer(t)

	// Create two regular users with sessions.
	for _, u := range []struct {
		id, name, token string
	}{
		{"u-alice", "alice", "alice-token"},
		{"u-bob", "bob", "bob-token"},
	} {
		_ = s.store.SaveUser(&model.User{ID: u.id, Username: u.name, Role: model.RoleUser, Status: "active"})
		s.sessions.Store(u.token, u.name)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "pub", Name: "Public", Executor: "builtin", Instructions: "pub", Visibility: "workspace"},
			{ID: "priv", Name: "Admin Private", Executor: "builtin", Instructions: "priv", Visibility: "private"},
			{ID: "rest", Name: "Alice Only", Executor: "builtin", Instructions: "rest", Visibility: "restricted", AllowedUsers: []string{"alice"}},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-pub", Name: "Public Squad", MemberIDs: []string{"pub"}, LeaderAgentID: "pub", Visibility: "workspace"},
			{ID: "sq-priv", Name: "Private Squad", MemberIDs: []string{"priv"}, LeaderAgentID: "priv", Visibility: "private"},
		},
		SREAgentID: "pub",
	}
	if w := skillAPIRequest(s, "PUT", "config", "admin-token", cfg); w.Code != http.StatusOK {
		t.Fatalf("seed config: %d %s", w.Code, w.Body)
	}

	// Bob only sees public agent and public squad.
	wBobCfg := skillAPIRequest(s, "GET", "config", "bob-token", nil)
	if wBobCfg.Code != http.StatusOK {
		t.Fatalf("GET bob config: %d %s", wBobCfg.Code, wBobCfg.Body)
	}
	var bobCfg model.DiagnosisConfig
	_ = json.Unmarshal(wBobCfg.Body.Bytes(), &bobCfg)
	if len(bobCfg.Agents) != 1 || bobCfg.Agents[0].ID != "pub" || len(bobCfg.Squads) != 1 {
		t.Fatalf("bob config not properly filtered: agents=%+v squads=%+v", bobCfg.Agents, bobCfg.Squads)
	}

	// Alice sees public + restricted agent.
	wAliceCfg := skillAPIRequest(s, "GET", "config", "alice-token", nil)
	var aliceCfg model.DiagnosisConfig
	_ = json.Unmarshal(wAliceCfg.Body.Bytes(), &aliceCfg)
	if len(aliceCfg.Agents) != 2 {
		t.Fatalf("alice should see 2 agents, got %+v", aliceCfg.Agents)
	}

	// Bob cannot dispatch private squad or restricted solo agent.
	if w := skillAPIRequest(s, "POST", "squad-tasks", "bob-token", map[string]interface{}{
		"squad_id":    "sq-priv",
		"title":       "Blocked",
		"description": "Should fail",
	}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob private squad, got %d %s", w.Code, w.Body)
	}
	if w := skillAPIRequest(s, "POST", "squad-tasks", "bob-token", map[string]interface{}{
		"kind":            "solo",
		"direct_agent_id": "rest",
		"title":           "Blocked Solo",
		"description":     "Should fail",
	}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob restricted solo, got %d %s", w.Code, w.Body)
	}

	// Alice can dispatch restricted solo agent.
	wAliceTask := skillAPIRequest(s, "POST", "squad-tasks", "alice-token", map[string]interface{}{
		"kind":            "solo",
		"direct_agent_id": "rest",
		"title":           "Allowed Solo",
		"description":     "Should succeed",
	})
	if wAliceTask.Code != http.StatusCreated {
		t.Fatalf("expected 201 for alice restricted solo, got %d %s", wAliceTask.Code, wAliceTask.Body)
	}
	var createdJob model.DiagnosisJob
	_ = json.Unmarshal(wAliceTask.Body.Bytes(), &createdJob)

	// Simulate blocked state and resume with structured answers.
	_ = s.store.UpdateDiagnosis(createdJob.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		j.Issues[0].Phase = "human_input_required"
		return nil
	})
	wResume := skillAPIRequest(s, "POST", "squad-tasks/"+createdJob.ID+"/resume", "alice-token", map[string]interface{}{
		"guidance": "补充说明",
		"answers": []map[string]interface{}{
			{"id": "Q1", "prompt": "目标集群", "values": []string{"prod-a", "prod-b"}},
		},
	})
	if wResume.Code != http.StatusOK {
		t.Fatalf("resume with structured answers: %d %s", wResume.Code, wResume.Body)
	}
	after, _ := s.store.GetDiagnosis(createdJob.ID)
	if after.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job resumed to in_progress, got %s", after.Issues[0].Status)
	}
	if len(after.SoloTurns) == 0 || !strings.Contains(after.SoloTurns[len(after.SoloTurns)-1].Prompt, "目标集群：prod-a、prod-b") {
		t.Fatalf("expected structured answers saved into latest SoloTurn prompt, got %+v", after.SoloTurns)
	}
}
