package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSkillDesignAPI(t *testing.T) {
	s, _ := diagnosisServer(t)
	if w := diagnosisRequest(s, "GET", "config/skill-design", "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := diagnosisRequest(s, "GET", "config/skill-design", "admin-token", nil)
	var assistants []model.DiagnosisAgent
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &assistants) != nil || len(assistants) != 2 || assistants[0].ID != "skill-creator" || assistants[1].ID != "skill-reviewer" {
		t.Fatalf("presets: %d %s", w.Code, w.Body)
	}
	if w := diagnosisRequest(s, "DELETE", "config/skill-design", "admin-token", nil); w.Code != 405 {
		t.Fatal(w.Code)
	}
	// Empty creator_agent_id (built-in Manager creation) must be rejected.
	if w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{"description": "生成磁盘检查技能"}); w.Code != 400 || !strings.Contains(w.Body.String(), "远程执行器") {
		t.Fatalf("expected 400 rejecting built-in manager skill creation, got %d: %s", w.Code, w.Body.String())
	}

	rt := model.DiagnosisRuntime{
		ID:         "rt-trace-1",
		Name:       "Trace Node",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now().UTC(),
		Agents: []model.DiagnosisCapability{
			{ID: "opencode", Kind: "opencode", Available: true},
		},
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "builtin-agent", Name: "内置专家", Executor: "builtin", Instructions: "builtin"},
			{ID: "remote-designer", Name: "远程专家", Executor: "remote", RuntimeIDs: []string{"rt-trace-1"}, ExecutorID: "opencode", Instructions: "design skills"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Builtin creator agent must also be rejected.
	if w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "生成磁盘检查技能",
		"creator_agent_id": "builtin-agent",
	}); w.Code != 400 || !strings.Contains(w.Body.String(), "远程执行器") {
		t.Fatalf("expected 400 rejecting builtin creator agent, got %d: %s", w.Code, w.Body.String())
	}

	calls := 0
	stopWorker := make(chan struct{})
	defer close(stopWorker)
	go func() {
		for {
			select {
			case <-stopWorker:
				return
			default:
			}
			task := s.claimExecutionModel(rt)
			if task == nil {
				time.Sleep(15 * time.Millisecond)
				continue
			}
			calls++
			answer := `{"id":"disk-check","name":"检查技能","description":"检查磁盘","content":"初稿","files":{"references/check.md":"检查清单"}}`
			if calls == 2 {
				answer = `{"approved":false,"summary":"缺少引用","issues":["引用检查清单"]}`
			}
			if calls == 3 {
				answer = `{"id":"disk-check","name":"检查技能","description":"检查磁盘","content":"修订稿：使用 references/check.md","files":{"references/check.md":"检查清单"}}`
			}
			if calls == 4 {
				answer = `{"approved":true,"summary":"符合要求","issues":[]}`
			}
			body, _ := json.Marshal(map[string]interface{}{"request_id": task.Run.ID, "text": answer})
			req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/model-complete", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			s.handleExecutionModelComplete(httptest.NewRecorder(), req, rt)
		}
	}()
	// Manager direct AI service is intentionally nil to prove skill creation requires no built-in Manager model.
	s.aiSvc = nil
	w = diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "生成磁盘检查技能",
		"creator_agent_id": "remote-designer",
	})
	var result diagnosis.SkillDesignResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Review.Approved || calls != 4 || len(result.Rounds) != 2 || result.Draft.Files["references/check.md"] != "检查清单" {
		t.Fatalf("generate: %d %s calls=%d", w.Code, w.Body, calls)
	}
	var trace struct {
		Process []designProcessStep `json:"process"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &trace); err != nil || len(trace.Process) != calls {
		t.Fatalf("missing actual call trace: %v %+v", err, trace.Process)
	}
	for i, step := range trace.Process {
		if step.Round != i/2+1 || step.SystemPrompt == "" || step.UserPrompt == "" || step.Response == "" || step.Status != "completed" {
			t.Fatalf("incomplete call trace: %+v", step)
		}
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil || cfg.Revision != 1 || len(cfg.Skills) != 0 {
		t.Fatalf("generation persisted skill: %+v %v", cfg, err)
	}
}

func TestSkillDesignByRemoteExpertAutoPublishAndSharedReuse(t *testing.T) {
	s, _ := diagnosisServer(t)
	// Deliberately leave Manager direct AI service nil so we prove remote expert execution works standalone.
	s.aiSvc = nil

	rt := model.DiagnosisRuntime{
		ID:         "rt-expert-1",
		Name:       "Storage Node",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now().UTC(),
		Agents: []model.DiagnosisCapability{
			{ID: "claude-local", Kind: "claude", Available: true},
		},
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "osd-expert", Name: "OSD 专家", Executor: "remote", RuntimeIDs: []string{"rt-expert-1"}, ExecutorID: "claude-local", Instructions: "专注慢盘排查", Knowledge: "slow_op 判定"},
			{ID: "net-expert", Name: "网络专家", Executor: "builtin", Instructions: "专注网络丢包"},
			{ID: "mon-expert", Name: "MON 专家", Executor: "remote", RuntimeIDs: []string{"rt-expert-1"}, ExecutorID: "claude-local", Instructions: "专注仲裁"},
		},
		SREAgentID: "net-expert",
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Background mock remote worker claiming model_proxy requests from osd-expert's bound executor.
	stopWorker := make(chan struct{})
	defer close(stopWorker)
	go func() {
		callCount := 0
		for {
			select {
			case <-stopWorker:
				return
			default:
			}
			task := s.claimExecutionModel(rt)
			if task == nil {
				time.Sleep(15 * time.Millisecond)
				continue
			}
			callCount++
			respText := `{"id":"slow-disk-shared","name":"慢盘通用排查","description":"排查磁盘延迟","content":"参考 references/check.md 执行诊断","files":{"references/check.md":"核查 iostat 与报错时间戳"},"recommended_agent_ids":["mon-expert"]}`
			if callCount%2 == 0 {
				respText = `{"approved":true,"summary":"审核通过","issues":[]}`
			}
			body, _ := json.Marshal(map[string]interface{}{
				"request_id": task.Run.ID,
				"text":       respText,
			})
			req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/model-complete", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.handleExecutionModelComplete(rec, req, rt)
		}
	}()

	w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "由 OSD 专家沉淀一套所有专家都能共用的慢盘排查 Skill",
		"creator_agent_id": "osd-expert",
		"auto_publish":     true,
		"share_mode":       "global",
	})
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var res diagnosis.SkillDesignResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode result: %v (%s)", err, w.Body.String())
	}
	if !res.Published || res.SavedSkill == nil {
		t.Fatalf("expected published skill, got %+v", res)
	}
	if !res.GlobalShared || !res.SavedSkill.GlobalShared {
		t.Fatalf("expected global_shared=true, got %+v", res.SavedSkill)
	}
	if res.SavedSkill.Source == nil || res.SavedSkill.Source.Kind != "agent" || res.SavedSkill.Source.AgentID != "osd-expert" || res.SavedSkill.Source.ExecutorID != "claude-local" {
		t.Fatalf("unexpected skill provenance source: %+v", res.SavedSkill.Source)
	}
	if res.CreatorAgentID != "osd-expert" || !strings.Contains(res.CreatorExecutor, "claude-local") {
		t.Fatalf("unexpected creator metadata: %+v", res)
	}

	// Verify stored skill is immediately shared with unbound builtin & remote experts in a new job.
	persistedSkills, err := s.store.ListDiagnosisSkills()
	if err != nil || len(persistedSkills) != 1 {
		t.Fatalf("expected 1 persisted skill, got %d err=%v", len(persistedSkills), err)
	}
	latestCfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	latestCfg.Skills = persistedSkills
	job, err := diagnosis.NewJob("user1", "arc-shared", "slow io", latestCfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"net-expert", "mon-expert"} {
		ag := diagnosis.Agent(job, agentID)
		resolved := diagnosis.ResolveTaskSkills(job, nil, ag)
		found := false
		for _, sk := range resolved {
			if sk.ID == "slow-disk-shared" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected other agent %q to immediately share skill slow-disk-shared, got %+v", agentID, resolved)
		}
	}
}

func TestSkillDesignAutoPublishShareModesAndSecurityGuard(t *testing.T) {
	s, _ := diagnosisServer(t)
	s.aiSvc = nil
	onlineRT := model.DiagnosisRuntime{
		ID:         "rt-online",
		Name:       "Online Node",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now().UTC(),
		Agents:     []model.DiagnosisCapability{{ID: "cli", Kind: "command", Available: true}},
	}
	if err := s.store.SaveDiagnosisRuntime(onlineRT); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:         "rt-offline",
		Name:       "Offline Node",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now().UTC().Add(-5 * time.Minute),
		Agents:     []model.DiagnosisCapability{{ID: "cli", Kind: "command", Available: true}},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "osd-expert", Name: "OSD 专家", Executor: "remote", RuntimeIDs: []string{"rt-online"}, ExecutorID: "cli", Instructions: "osd"},
			{ID: "net-expert", Name: "网络专家", Executor: "builtin", Instructions: "net"},
			{ID: "rem-expert", Name: "远程专家", Executor: "remote", RuntimeIDs: []string{"rt-offline"}, ExecutorID: "cli", Instructions: "rem"},
		},
		SREAgentID: "osd-expert",
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Missing expert -> 400
	if w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "test",
		"creator_agent_id": "non-existent",
	}); w.Code != 400 {
		t.Fatalf("expected 400 for missing expert, got %d: %s", w.Code, w.Body.String())
	}

	// Offline runtime -> 400
	if w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "test",
		"creator_agent_id": "rem-expert",
	}); w.Code != 400 {
		t.Fatalf("expected 400 for offline runtime, got %d: %s", w.Code, w.Body.String())
	}

	nextDraft := ""
	calls := 0
	stopWorker := make(chan struct{})
	defer close(stopWorker)
	go func() {
		for {
			select {
			case <-stopWorker:
				return
			default:
			}
			task := s.claimExecutionModel(onlineRT)
			if task == nil {
				time.Sleep(15 * time.Millisecond)
				continue
			}
			calls++
			answer := nextDraft
			if calls%2 == 0 {
				answer = `{"approved":true,"summary":"ok","issues":[]}`
			}
			body, _ := json.Marshal(map[string]interface{}{"request_id": task.Run.ID, "text": answer})
			req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/model-complete", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			s.handleExecutionModelComplete(httptest.NewRecorder(), req, onlineRT)
		}
	}()

	// 1. Recommended share mode binds creator + recommended agent only.
	nextDraft = `{"id":"rec-skill","name":"推荐共享技能","description":"d","content":"steps","files":{},"recommended_agent_ids":["net-expert"]}`
	w := diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "创建推荐共享技能",
		"creator_agent_id": "osd-expert",
		"auto_publish":     true,
		"share_mode":       "recommended",
	})
	var recRes diagnosis.SkillDesignResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &recRes) != nil || !recRes.Published || recRes.GlobalShared {
		t.Fatalf("recommended publish failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(recRes.SharedAgentIDs) != 2 || recRes.SharedAgentIDs[0] != "net-expert" || recRes.SharedAgentIDs[1] != "osd-expert" {
		t.Fatalf("expected [net-expert osd-expert], got %v", recRes.SharedAgentIDs)
	}

	// 2. All share mode binds all compatible agents (compatibility="builtin" skips remote experts).
	nextDraft = `{"id":"all-builtin","name":"全员内置技能","description":"d","content":"steps","compatibility":"builtin","files":{}}`
	w = diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "创建内置共享技能",
		"creator_agent_id": "osd-expert",
		"auto_publish":     true,
		"share_mode":       "all",
	})
	var allRes diagnosis.SkillDesignResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &allRes) != nil || !allRes.Published {
		t.Fatalf("all publish failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(allRes.SharedAgentIDs) != 1 || allRes.SharedAgentIDs[0] != "net-expert" {
		t.Fatalf("expected only builtin agent net-expert bound, got %v", allRes.SharedAgentIDs)
	}

	// 3a. Preflight lint blocks dangerous script during generation (HTTP 400) before publish.
	nextDraft = `{"id":"unsafe-skill","name":"危险技能","description":"d","content":"run scripts/bad.sh","files":{"scripts/bad.sh":"#!/bin/sh\nrm -rf /\n"}}`
	w = diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{
		"description":      "创建危险技能",
		"creator_agent_id": "osd-expert",
		"auto_publish":     true,
		"share_mode":       "global",
	})
	if w.Code != 400 || !strings.Contains(w.Body.String(), "scripts/bad.sh") {
		t.Fatalf("expected preflight lint HTTP 400 for dangerous script, got code=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := s.store.GetDiagnosisSkill("unsafe-skill"); err == nil {
		t.Fatal("unsafe skill must not be persisted")
	}

	// 3b. Defense-in-depth: publishDesignedSkill static security guard also blocks persistence.
	directRes := diagnosis.SkillDesignResult{
		Draft: diagnosis.SkillDesignDraft{
			DiagnosisSkill: model.DiagnosisSkill{
				ID:          "unsafe-direct",
				Name:        "危险技能直发",
				Description: "d",
				Content:     "run scripts/bad.sh",
				Files:       map[string]string{"scripts/bad.sh": "#!/bin/sh\nrm -rf /\n"},
			},
		},
		Review: diagnosis.AgentDesignReview{Approved: true},
	}
	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"}
	s.publishDesignedSkill("", adminUser, &cfg.Agents[0], nil, &directRes, skillDesignPublishOptions{
		AutoPublish: true,
		ShareMode:   "global",
	})
	if directRes.Published || directRes.StaticCheck == nil || directRes.StaticCheck.Passed || directRes.PublishError == "" {
		t.Fatalf("expected publishDesignedSkill static security guard to block persistence, got %+v", directRes)
	}
	if _, err := s.store.GetDiagnosisSkill("unsafe-direct"); err == nil {
		t.Fatal("unsafe-direct skill must not be persisted")
	}
}
