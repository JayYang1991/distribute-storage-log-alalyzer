package store

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestDeleteDiagnosis(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	job := &model.DiagnosisJob{
		ID:        "job-test-delete",
		Owner:     "alice",
		ArchiveID: "archive-123",
		Symptom:   "disk latency timeout",
		CreatedAt: time.Now(),
		Issues: []model.DiagnosisIssue{
			{ID: "issue-1", Kind: "root", Status: "done"},
		},
	}

	created, reused, err := s.CreateDiagnosisOnce(job, "idemp-key-1", "fp-1")
	if err != nil || reused || created == nil {
		t.Fatalf("failed to create diagnosis: %v", err)
	}

	// Verify it exists
	got, err := s.GetDiagnosis("job-test-delete")
	if err != nil || got.ID != "job-test-delete" {
		t.Fatalf("failed to get diagnosis: %v", err)
	}

	// Delete it
	if err := s.DeleteDiagnosis("job-test-delete"); err != nil {
		t.Fatalf("failed to delete diagnosis: %v", err)
	}

	// Verify not found
	_, err = s.GetDiagnosis("job-test-delete")
	if err != ErrDiagnosisNotFound {
		t.Fatalf("expected ErrDiagnosisNotFound, got %v", err)
	}

	// Delete again should return ErrDiagnosisNotFound
	if err := s.DeleteDiagnosis("job-test-delete"); err != ErrDiagnosisNotFound {
		t.Fatalf("expected ErrDiagnosisNotFound on second delete, got %v", err)
	}
}

func TestDatabase_SquadUpgradeCompatibility(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. Simulate legacy config JSON created prior to workflow_type and diagnostic_config introduction
	legacyConfigJSON := []byte(`{
		"revision": 1,
		"agent_timeout_sec": 7200,
		"agents": [{"id": "agent-1", "name": "Worker 1"}],
		"squads": [
			{
				"id": "squad-legacy-1",
				"name": "Legacy General Squad",
				"description": "Created on older version",
				"instructions": "Help with general tasks",
				"member_ids": ["agent-1"],
				"leader_agent_id": "agent-1"
			}
		]
	}`)

	err := s.update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if e != nil {
			return e
		}
		return b.Put([]byte("config"), legacyConfigJSON)
	})
	if err != nil {
		t.Fatalf("failed to inject legacy config: %v", err)
	}

	cfg, err := s.GetDiagnosisConfig()
	if err != nil {
		t.Fatalf("GetDiagnosisConfig failed on legacy data: %v", err)
	}
	if len(cfg.Squads) != 1 {
		t.Fatalf("expected 1 squad, got %d", len(cfg.Squads))
	}
	legacySquad := cfg.Squads[0]
	if legacySquad.WorkflowType != "" {
		t.Fatalf("expected empty raw workflow_type on legacy data, got %s", legacySquad.WorkflowType)
	}
	if legacySquad.EffectiveWorkflowType() != "generic" {
		t.Fatalf("expected generic effective workflow_type, got %s", legacySquad.EffectiveWorkflowType())
	}
	diagCfg := legacySquad.EffectiveDiagnosticConfig()
	if !diagCfg.EnableAutoTriage || !diagCfg.EnableEvidenceGate || !diagCfg.EnableTemporalCausalGate {
		t.Fatalf("expected default golden diagnostic config to be enabled, got %+v", diagCfg)
	}

	// 2. Simulate legacy diagnosis job JSON created on older version
	legacyJobJSON := []byte(`{
		"id": "job-legacy-1",
		"owner": "admin",
		"kind": "squad",
		"symptom": "Legacy squad task",
		"squad": {
			"id": "squad-legacy-1",
			"name": "Legacy General Squad",
			"member_ids": ["agent-1"],
			"leader_agent_id": "agent-1"
		},
		"acceptance": {
			"version": 1,
			"status": "pending",
			"criteria": [{"id": "C1", "description": "Goal 1", "verification": "Check output"}],
			"checks": [{"criterion_id": "C1", "status": "passed", "reason": "verified", "evidence_issue_ids": ["issue-1"]}]
		},
		"issues": [
			{"id": "issue-1", "kind": "root", "status": "done"}
		]
	}`)

	err = s.update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucketIfNotExists(diagnosisBucket)
		if e != nil {
			return e
		}
		return b.Put([]byte("job-legacy-1"), legacyJobJSON)
	})
	if err != nil {
		t.Fatalf("failed to inject legacy job: %v", err)
	}

	job, err := s.GetDiagnosis("job-legacy-1")
	if err != nil {
		t.Fatalf("GetDiagnosis failed on legacy job: %v", err)
	}
	if job.EffectiveWorkflowType() != "generic" {
		t.Fatalf("expected effective workflow_type generic for legacy job, got %s", job.EffectiveWorkflowType())
	}
	if len(job.Acceptance.Checks) != 1 || job.Acceptance.Checks[0].CriterionID != "C1" {
		t.Fatalf("acceptance checks not preserved properly: %+v", job.Acceptance.Checks)
	}

	// 3. Mutate job via UpdateDiagnosis and verify it writes and reads back safely
	err = s.UpdateDiagnosis("job-legacy-1", func(j *model.DiagnosisJob) error {
		j.Priority = 2
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateDiagnosis failed: %v", err)
	}
	reloaded, err := s.GetDiagnosis("job-legacy-1")
	if err != nil || reloaded.Priority != 2 {
		t.Fatalf("reloaded job mismatch: priority=%d, err=%v", reloaded.Priority, err)
	}
}
