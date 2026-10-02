package ai

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestGenerateWorkflowMermaid(t *testing.T) {
	wf := model.AIWorkflowDefinition{
		ID:   "wf_test_1",
		Name: "Test Write Workflow",
	}

	components := []model.ComponentSubDiagnosis{
		{
			Step:          1,
			StageName:     "Init",
			ComponentName: "Client",
			Status:        "normal",
		},
		{
			Step:          2,
			StageName:     "WriteChunk",
			ComponentName: "OSD.0",
			Status:        "blocked",
		},
		{
			Step:          3,
			StageName:     "FlushWAL",
			ComponentName: "Disk",
			Status:        "root_cause",
		},
	}

	mermaid := generateWorkflowMermaid(wf, components, "Disk")

	if !strings.Contains(mermaid, "flowchart LR") {
		t.Error("expected flowchart LR header")
	}
	if !strings.Contains(mermaid, "S1") || !strings.Contains(mermaid, "S2") || !strings.Contains(mermaid, "S3") {
		t.Error("expected all step node IDs in diagram")
	}
	if !strings.Contains(mermaid, "故障根因") {
		t.Error("expected 故障根因 label for Disk")
	}
	if !strings.Contains(mermaid, "反压超时") {
		t.Error("expected 反压超时 label for OSD.0")
	}
	if !strings.Contains(mermaid, "== 阻断/异常 ==>") {
		t.Error("expected error link arrow")
	}
}

func TestNoiseIndex_EnsureNormMap(t *testing.T) {
	rules := []model.AINoiseRule{
		{
			ID:              "norm_rule_1",
			Pattern:         "Failed to connect to host",
			MatchType:       "normalized",
			FilePathPattern: "ceph.log",
			Enabled:         true,
		},
	}

	idx := NewNoiseIndex(rules)
	if idx == nil {
		t.Fatal("expected non-nil NoiseIndex")
	}

	// Verify normMap was populated for ceph.log scope
	normMap := idx.ensureNormMap("ceph.log")
	if len(normMap) == 0 {
		t.Errorf("expected normMap to contain rule for scope ceph.log")
	}
}

func TestCopilotManager_GetOrCreateSession(t *testing.T) {
	cm := NewCopilotManager()

	sess1 := cm.getOrCreateSession("user1", "arc1")
	if sess1 == nil || sess1.ArchiveID != "arc1" {
		t.Fatalf("failed to create session: %+v", sess1)
	}

	sess2 := cm.getOrCreateSession("user1", "arc1")
	if sess1 != sess2 {
		t.Error("expected same session instance for identical user and archive")
	}

	cm.ClearSessionForUser("user1", "arc1")
	sess3 := cm.getOrCreateSession("user1", "arc1")
	if sess1 == sess3 {
		t.Error("expected new session instance after clearing session")
	}
}

func TestAIService_UserConfigLifecycle(t *testing.T) {
	st, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	svc, err := NewService(st, model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		Model:    "global-model",
	})
	if err != nil {
		t.Fatalf("failed to create AI service: %v", err)
	}

	// 1. Initially effective config is global
	effCfg, isCustom := svc.GetEffectiveConfig("user1")
	if isCustom || effCfg.Model != "global-model" {
		t.Errorf("expected global model, got: %+v, isCustom=%v", effCfg, isCustom)
	}

	// 2. Update user config
	userCfg := model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		Model:    "user-custom-model",
	}
	if err := svc.UpdateUserConfig("user1", userCfg); err != nil {
		t.Fatalf("failed to update user config: %v", err)
	}

	// 3. Delete user config
	if err := svc.DeleteUserConfig("user1"); err != nil {
		t.Fatalf("failed to delete user config: %v", err)
	}

	// 4. Update with empty username errors
	if err := svc.UpdateUserConfig("", userCfg); err == nil {
		t.Error("expected error with empty username")
	}
	if err := svc.DeleteUserConfig(""); err == nil {
		t.Error("expected error with empty username")
	}
}
