package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSquadDispatch_PreviewAPIAndPermissions(t *testing.T) {
	s, cfg := squadServer(t)
	if latest, err := s.store.GetDiagnosisConfig(); err == nil {
		cfg = latest
	}
	// Add a third member and configure profiles, routing rules, and blueprints.
	cfg.Agents = append(cfg.Agents, model.DiagnosisAgent{
		ID: "reviewer", Name: "Reviewer", Executor: "remote",
		RuntimeIDs: []string{"squad-runtime"}, ExecutorID: "fixture", Instructions: "review",
	})
	cfg.Squads[0].MemberIDs = []string{"leader", "worker", "reviewer"}
	cfg.Squads[0].MemberProfiles = []model.SquadMemberProfile{
		{AgentID: "worker", Role: "主排查", Capabilities: []string{"io"}, DispatchMode: "required", FallbackAgentID: "reviewer"},
		{AgentID: "reviewer", Role: "复核", DispatchMode: "reviewer"},
	}
	cfg.Squads[0].RoutingRules = []model.SquadRoutingRule{
		{ID: "r-io", Name: "IO Rule", Enabled: true, Priority: 20, Keywords: []string{"io"}, TargetAgentIDs: []string{"worker"}, StagePresetID: "io-flow", Enforce: true},
	}
	cfg.Squads[0].StageBlueprints = []model.SquadStageBlueprint{
		{ID: "s1", Group: "io-flow", Title: "查IO", AgentID: "worker", Instructions: "check {{title}}"},
		{ID: "s2", Group: "io-flow", Title: "复核", AgentID: "reviewer", Instructions: "review", DependsOn: []string{"s1"}},
	}
	if w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatalf("save config failed: %d %s", w.Code, w.Body)
	}

	// 1. Saved squad preview.
	w := diagnosisRequest(s, "POST", "squads/delivery/preview-dispatch", "admin-token", map[string]any{
		"title":       "Disk IO hang",
		"description": "osd slow",
	})
	if w.Code != 200 {
		t.Fatalf("preview saved squad failed: %d %s", w.Code, w.Body)
	}
	var resp struct {
		OK       bool                           `json:"ok"`
		Valid    bool                           `json:"valid"`
		Decision diagnosis.SquadRoutingDecision `json:"decision"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !resp.OK || !resp.Valid {
		t.Fatalf("unexpected preview resp: %s", w.Body.String())
	}
	if len(resp.Decision.MatchedRules) != 1 || len(resp.Decision.SeededStages) != 2 {
		t.Fatalf("expected 1 rule & 2 seeded stages, got %+v", resp.Decision)
	}

	// 2. Unsaved squad_draft preview (admin allowed).
	invalidDraft := cfg.Squads[0]
	invalidDraft.RoutingRules = []model.SquadRoutingRule{
		{ID: "bad", Name: "Bad", Enabled: true, Regex: "[bad"},
	}
	w = diagnosisRequest(s, "POST", "squads/draft/preview-dispatch", "admin-token", map[string]any{
		"title":       "test",
		"squad_draft": invalidDraft,
	})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"valid":false`) {
		t.Fatalf("expected invalid draft response, got %d %s", w.Code, w.Body.String())
	}

	// 3. Non-admin user cannot preview unsaved squad_draft.
	s.store.SaveUser(&model.User{Username: "bob", Role: model.RoleUser, Status: "active"})
	bobToken := "bob-preview-token"
	s.sessions.Store(bobToken, "bob")
	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squads/draft/preview-dispatch", bytes.NewBufferString(`{"title":"x","squad_draft":{"id":"d","name":"d","leader_agent_id":"leader","member_ids":["leader"]}}`))
	req.Header.Set("Authorization", "Bearer "+bobToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleDiagnosis(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin squad_draft preview, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSquadDispatch_CreateTaskOverridesAndFastPath(t *testing.T) {
	s, cfg := squadServer(t)
	if latest, err := s.store.GetDiagnosisConfig(); err == nil {
		cfg = latest
	}
	cfg.Squads[0].RoutingRules = []model.SquadRoutingRule{
		{ID: "r-solo", Name: "Solo Ping", Enabled: true, Priority: 50, Keywords: []string{"ping-solo"}, TargetAgentIDs: []string{"worker"}, ForceFastPathSolo: true},
	}
	cfg.Squads[0].StageBlueprints = []model.SquadStageBlueprint{
		{ID: "p1", Group: "preset-a", Title: "阶段A", AgentID: "worker", Instructions: "run {{title}}"},
	}
	if w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatalf("save config failed: %d %s", w.Code, w.Body)
	}

	// Fast-path solo triggered by routing rule.
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"squad_id":    "delivery",
		"title":       "ping-solo check",
		"description": "quick check",
	})
	var soloJob model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &soloJob) != nil || !soloJob.IsSolo() || soloJob.DirectAgentID != "worker" {
		t.Fatalf("expected fast-path solo job for worker, got %d %s", w.Code, w.Body.String())
	}

	// Per-job blueprint override seeds blueprint stage immediately.
	w = diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"squad_id":        "delivery",
		"title":           "Override Blueprint",
		"description":     "run preset",
		"dispatch_mode":   "blueprint_seed",
		"stage_preset_id": "preset-a",
	})
	var bpJob model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &bpJob) != nil {
		t.Fatalf("expected blueprint task created, got %d %s", w.Code, w.Body.String())
	}
	foundBP := false
	for _, iss := range bpJob.Issues {
		if iss.RequestKey == "bp-p1" {
			foundBP = true
		}
	}
	if !foundBP {
		t.Fatalf("expected bp-p1 seeded issue in job issues: %+v", bpJob.Issues)
	}
}

func TestSquadDispatch_MCPUpsertPreservesPoliciesAndListMembersEnriched(t *testing.T) {
	s, cfg := squadServer(t)
	if latest, err := s.store.GetDiagnosisConfig(); err == nil {
		cfg = latest
	}
	cfg.Squads[0].SchedulingPolicy = &model.SquadSchedulingPolicy{EnableEarlyStop: true, EnableIncrementalReview: true}
	cfg.Squads[0].MaxConcurrentMembers = 5
	cfg.Squads[0].MaxConcurrentJobs = 4
	cfg.Squads[0].MemberProfiles = []model.SquadMemberProfile{
		{AgentID: "worker", Role: "执行者", Capabilities: []string{"storage"}, DispatchMode: "required", FallbackAgentID: "leader"},
	}
	cfg.Squads[0].DispatchPolicy = &model.SquadDispatchPolicy{Mode: "blueprint_seed", MaxRounds: 10}
	cfg.Squads[0].StageBlueprints = []model.SquadStageBlueprint{
		{ID: "b1", Title: "Init", AgentID: "worker", Instructions: "go"},
	}
	if w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatalf("save config failed: %d %s", w.Code, w.Body)
	}

	admin, err := s.store.GetUserByUsername("admin")
	if err != nil || admin == nil {
		t.Fatal("missing admin user")
	}

	// Partial MCP upsert_squad must preserve existing SchedulingPolicy, DispatchPolicy, MaxConcurrent*, MemberProfiles, StageBlueprints.
	res, handled, err := s.executePlatformMCPTool(context.Background(), admin, "upsert_squad", map[string]interface{}{
		"id":              "delivery",
		"name":            "Delivery Updated",
		"leader_agent_id": "leader",
		"member_ids":      []interface{}{"leader", "worker"},
	})
	if !handled || err != nil {
		t.Fatalf("upsert_squad failed: handled=%v err=%v res=%v", handled, err, res)
	}
	after, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	var updated model.AgentSquad
	for _, sq := range after.Squads {
		if sq.ID == "delivery" {
			updated = sq
		}
	}
	if updated.Name != "Delivery Updated" || updated.SchedulingPolicy == nil || !updated.SchedulingPolicy.EnableEarlyStop ||
		updated.MaxConcurrentMembers != 5 || updated.DispatchPolicy == nil || updated.DispatchPolicy.MaxRounds != 10 ||
		len(updated.MemberProfiles) != 1 || len(updated.StageBlueprints) != 1 {
		t.Fatalf("upsert_squad lost existing policies: %+v", updated)
	}

	// Verify list_squad_members includes enriched profile fields.
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id": "delivery", "title": "Check roster", "description": "roster",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create task failed: %d %s", w.Code, w.Body.String())
	}
	claimW := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task diagnosis.Task
	if claimW.Code != 200 || json.Unmarshal(claimW.Body.Bytes(), &task) != nil {
		t.Fatalf("claim failed: %d %s", claimW.Code, claimW.Body.String())
	}
	rawRoster, err := s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "list_squad_members"})
	if err != nil {
		t.Fatalf("list_squad_members failed: %v", err)
	}
	if !strings.Contains(string(rawRoster), `"role":"执行者"`) || !strings.Contains(string(rawRoster), `"fallback_agent_id":"leader"`) {
		t.Fatalf("expected enriched roster fields, got %s", string(rawRoster))
	}

	// Verify MCP create_squad_task forwards dispatch_mode override & upsert_squad updates structured fields.
	if _, _, err := s.executePlatformMCPTool(context.Background(), admin, "upsert_squad", map[string]interface{}{
		"id":              "delivery",
		"name":            "Delivery Updated",
		"leader_agent_id": "leader",
		"member_ids":      []interface{}{"leader", "worker"},
		"dispatch_policy": map[string]interface{}{"mode": "blueprint_strict", "max_rounds": 6},
	}); err != nil {
		t.Fatalf("upsert_squad dispatch_policy update failed: %v", err)
	}
	mcpJobRaw, err := s.executeMCPTool(context.Background(), admin, "create_squad_task", map[string]interface{}{
		"squad_id":       "delivery",
		"title":          "MCP Override Check",
		"description":    "via mcp",
		"dispatch_mode":  "leader_free",
		"require_agents": []interface{}{"worker"},
	})
	if err != nil {
		t.Fatalf("MCP create_squad_task failed: %v", err)
	}
	rawJSON, _ := json.Marshal(mcpJobRaw)
	if !strings.Contains(string(rawJSON), `"mode":"leader_free"`) {
		t.Fatalf("expected MCP dispatch_mode override applied, got %s", string(rawJSON))
	}
}
