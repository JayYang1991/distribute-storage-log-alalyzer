package diagnosisclient

import (
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSessionCrossHostGuardAndFreshnessGate(t *testing.T) {
	workDir := t.TempDir()
	ws := &TaskWorkspace{InstanceID: "inst-1", WorkspaceDir: t.TempDir()}
	execCfg := Executor{ID: "codex-1", Kind: "codex", Command: "codex"}
	resumeID := "12345678-1234-1234-1234-555555555555"

	// 1. Different host MUST NOT blindly resume ResumeSessionID.
	cOther := &Client{ManagerURL: "http://manager.local", Token: "tok", WorkDir: workDir, clientID: "rt-b"}
	taskOther := diagnosis.Task{
		JobID:              "job-cross",
		Kind:               "squad",
		ResumeSessionID:    resumeID,
		ResumeRuntimeID:    "rt-a",
		SessionFingerprint: "fp-v1",
		Issue:              model.DiagnosisIssue{ID: "issue-cross", Kind: "squad_member"},
		Run:                model.DiagnosisRun{ID: "run-2"},
		Agent:              model.DiagnosisAgent{ID: "osd", Executor: "remote"},
	}
	sessOther, err := cOther.runSession(taskOther, execCfg, ws)
	if err != nil {
		t.Fatalf("runSession cross-host failed: %v", err)
	}
	if sessOther.ID != "" || sessOther.RanOnce {
		t.Fatalf("expected cross-host run NOT to resume foreign session, got id=%s ranOnce=%t", sessOther.ID, sessOther.RanOnce)
	}

	// 2. Same host DOES resume ResumeSessionID when fingerprint matches.
	cSame := &Client{ManagerURL: "http://manager.local", Token: "tok", WorkDir: workDir, clientID: "rt-a"}
	taskSame := taskOther
	taskSame.JobID = "job-same"
	taskSame.Issue.ID = "issue-same"
	sessSame, err := cSame.runSession(taskSame, execCfg, ws)
	if err != nil {
		t.Fatalf("runSession same-host failed: %v", err)
	}
	if sessSame.ID != resumeID || !sessSame.RanOnce {
		t.Fatalf("expected same-host resume with id=%s, got id=%s ranOnce=%t", resumeID, sessSame.ID, sessSame.RanOnce)
	}

	// 3. Config fingerprint change invalidates and retires the saved local session.
	taskDrifted := taskSame
	taskDrifted.SessionFingerprint = "fp-v2"
	sessDrifted, err := cSame.runSession(taskDrifted, execCfg, ws)
	if err != nil {
		t.Fatalf("runSession drifted failed: %v", err)
	}
	if sessDrifted.ID != "" || sessDrifted.RanOnce {
		t.Fatalf("expected drifted fingerprint to retire stale session and cold-start, got id=%s ranOnce=%t", sessDrifted.ID, sessDrifted.RanOnce)
	}
	if len(sessDrifted.Retired) == 0 || sessDrifted.Retired[0] != resumeID {
		t.Fatalf("expected retired list to contain %s, got %+v", resumeID, sessDrifted.Retired)
	}
}
