package diagnosisclient

import (
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestRunSessionSeedsResumeSessionID(t *testing.T) {
	c := &Client{
		ManagerURL: "http://manager.local",
		Token:      "tok",
		WorkDir:    t.TempDir(),
	}
	resumeID := "12345678-1234-1234-1234-123456789abc"
	task := diagnosis.Task{
		JobID:           "job-1",
		Kind:            "squad",
		ResumeSessionID: resumeID,
		Issue:           model.DiagnosisIssue{ID: "issue-1", Kind: "squad_member"},
		Run:             model.DiagnosisRun{ID: "run-2"},
		Agent:           model.DiagnosisAgent{ID: "osd", Executor: "remote"},
	}
	ws := &TaskWorkspace{
		InstanceID:   "inst-1",
		WorkspaceDir: t.TempDir(),
	}
	execCfg := Executor{ID: "codex-1", Kind: "codex", Command: "codex"}
	sess, err := c.runSession(task, execCfg, ws)
	if err != nil {
		t.Fatalf("runSession failed: %v", err)
	}
	if sess.ID != resumeID || !sess.RanOnce {
		t.Fatalf("expected session seeded with ResumeSessionID=%s and RanOnce=true, got id=%s ranOnce=%t", resumeID, sess.ID, sess.RanOnce)
	}
}
