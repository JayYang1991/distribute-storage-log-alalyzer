package store

import (
	"fmt"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStoreAutopilotCRUDAndRunPruning(t *testing.T) {
	cfg := &config.Config{DataDir: t.TempDir()}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"
	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer s.Close()

	ap := model.Autopilot{
		ID:            "ap-1",
		Name:          "Nightly Check",
		Enabled:       true,
		Owner:         "admin",
		TargetKind:    "squad",
		SquadID:       "sq-1",
		Runbook:       "Check cluster errors",
		ScheduleCron:  "0 2 * * *",
		ExecutionMode: "create_task",
	}
	if err := s.SaveAutopilot(ap); err != nil {
		t.Fatalf("SaveAutopilot: %v", err)
	}
	got, err := s.GetAutopilot("ap-1")
	if err != nil || got.Name != "Nightly Check" {
		t.Fatalf("GetAutopilot: (%+v, %v)", got, err)
	}
	list, err := s.ListAutopilots()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAutopilots: len=%d err=%v", len(list), err)
	}

	// Insert 105 runs and verify pruning keeps the latest 100.
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 105; i++ {
		run := model.AutopilotRun{
			ID:            fmt.Sprintf("aprun-%03d", i),
			AutopilotID:   "ap-1",
			TriggerSource: "cron",
			JobID:         fmt.Sprintf("job-%03d", i),
			Status:        "running",
			StartedAt:     base.Add(time.Duration(i) * time.Minute),
		}
		if err := s.SaveAutopilotRun(run); err != nil {
			t.Fatalf("SaveAutopilotRun %d: %v", i, err)
		}
	}
	runs, err := s.ListAutopilotRuns("ap-1", 100)
	if err != nil {
		t.Fatalf("ListAutopilotRuns: %v", err)
	}
	if len(runs) != 100 {
		t.Fatalf("expected 100 pruned runs, got %d", len(runs))
	}
	if runs[0].ID != "aprun-104" {
		t.Fatalf("expected newest run aprun-104 first, got %s", runs[0].ID)
	}

	// Update run by job ID.
	upd, err := s.UpdateAutopilotRunByJobID("job-104", func(r *model.AutopilotRun) {
		r.Status = "done"
		r.DurationMs = 1234
	})
	if err != nil || upd == nil || upd.Status != "done" {
		t.Fatalf("UpdateAutopilotRunByJobID: (%+v, %v)", upd, err)
	}

	if err := s.DeleteAutopilot("ap-1"); err != nil {
		t.Fatalf("DeleteAutopilot: %v", err)
	}
	if _, err := s.GetAutopilot("ap-1"); err != ErrAutopilotNotFound {
		t.Fatalf("expected ErrAutopilotNotFound, got %v", err)
	}
	runsAfter, _ := s.ListAutopilotRuns("ap-1", 50)
	if len(runsAfter) != 0 {
		t.Fatalf("expected runs cleaned up after delete, got %d", len(runsAfter))
	}
}
