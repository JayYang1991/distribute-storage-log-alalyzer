package diagnosis

import (
	"reflect"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestVisibilityAndFilterConfig(t *testing.T) {
	admin := &model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"}
	alice := &model.User{Username: "alice", Role: model.RoleUser, Status: "active"}
	bob := &model.User{Username: "bob", Role: model.RoleUser, Status: "active"}
	guest := &model.User{Username: "guest", Role: "guest", Status: "active"}

	if v, err := NormalizeVisibility(""); err != nil || v != "workspace" {
		t.Fatalf("empty visibility -> (%q, %v)", v, err)
	}
	if _, err := NormalizeVisibility("public_all"); err == nil {
		t.Fatal("expected error for invalid visibility")
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "pub", Name: "Public", Visibility: ""},
			{ID: "priv", Name: "Private", Visibility: "private", Owner: "alice"},
			{ID: "rest", Name: "Restricted", Visibility: "restricted", Owner: "alice", AllowedUsers: []string{"charlie"}},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-pub", Name: "Public Squad", Visibility: "workspace"},
			{ID: "sq-rest", Name: "Restricted Squad", Visibility: "restricted", Owner: "admin", AllowedUsers: []string{"alice"}},
			{ID: "sq-priv", Name: "Private Squad", Visibility: "private", Owner: "admin"},
		},
	}

	if !CanUserUseAgent(alice, cfg.Agents[0]) || !CanUserUseAgent(alice, cfg.Agents[1]) || !CanUserUseAgent(alice, cfg.Agents[2]) {
		t.Fatal("alice should access public, own private, and own restricted agents")
	}
	if CanUserUseAgent(bob, cfg.Agents[1]) || CanUserUseAgent(bob, cfg.Agents[2]) {
		t.Fatal("bob must not access alice's private or restricted agents")
	}
	if CanUserUseAgent(guest, cfg.Agents[0]) {
		t.Fatal("guest must not access agents")
	}
	if !CanUserUseAgent(admin, cfg.Agents[1]) {
		t.Fatal("admin should bypass visibility restrictions")
	}

	bobCfg := FilterDiagnosisConfigForUser(cfg, bob)
	if len(bobCfg.Agents) != 1 || bobCfg.Agents[0].ID != "pub" {
		t.Fatalf("unexpected bob agents: %+v", bobCfg.Agents)
	}
	if len(bobCfg.Squads) != 1 || bobCfg.Squads[0].ID != "sq-pub" {
		t.Fatalf("unexpected bob squads: %+v", bobCfg.Squads)
	}

	aliceCfg := FilterDiagnosisConfigForUser(cfg, alice)
	if len(aliceCfg.Squads) != 2 {
		t.Fatalf("alice should see 2 squads, got %d", len(aliceCfg.Squads))
	}

	adminCfg := FilterDiagnosisConfigForUser(cfg, admin)
	if len(adminCfg.Agents) != 3 || len(adminCfg.Squads) != 3 {
		t.Fatalf("admin should see all agents and squads")
	}
}

func TestSanitizeBlockingQuestions(t *testing.T) {
	input := []model.DiagnosisBlockingQuestion{
		{ID: "", Prompt: "  请选择故障集群  ", Options: []string{"prod-a", "prod-a", "prod-b", ""}},
		{ID: "Q1", Prompt: "需要确认的时间范围？", Options: nil},
		{ID: "Q2", Prompt: "   "},
		{ID: "Q3", Prompt: strings.Repeat("长", 400), Options: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}},
	}
	out := SanitizeBlockingQuestions(input)
	if len(out) != 3 {
		t.Fatalf("expected 3 questions, got %d: %+v", len(out), out)
	}
	if out[0].ID != "Q1" || len(out[0].Options) != 2 {
		t.Fatalf("unexpected Q1: %+v", out[0])
	}
	if out[1].ID == "Q1" || !out[1].AllowCustom {
		t.Fatalf("duplicate ID should be deduplicated and empty options must allow custom: %+v", out[1])
	}
	if len(out[2].Options) != 10 {
		t.Fatalf("options should be capped at 10, got %d", len(out[2].Options))
	}
	if len(out[2].Prompt) > 504 {
		t.Fatalf("prompt should be bounded, got %d bytes", len(out[2].Prompt))
	}
}

func TestExtractMentions(t *testing.T) {
	got := ExtractMentions("请 @alice 和 @ops-team.1 复核，忽略 email foo@bar.com 以及重复的 @alice。")
	want := []string{"alice", "ops-team.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractMentions got %v, want %v", got, want)
	}
	if got := ExtractMentions("纯邮箱测试 admin@example.com"); len(got) != 0 {
		t.Fatalf("expected no mentions, got %v", got)
	}
}
