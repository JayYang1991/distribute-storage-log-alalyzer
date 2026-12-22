package diagnosis

import (
	"errors"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestLeaseFencingEpochBlocksStaleLeader(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	j, err := NewSquadJob("alice", "ha-fenced", "desc", "sq1", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Active leader at epoch 2 claims run.
	r2, err := ClaimWithOptions(j, "builtin/0", nil, now, 1, ClaimOptions{FencingEpoch: 2})
	if err != nil || r2 == nil {
		t.Fatalf("expected epoch-2 claim success, got run=%v err=%v", r2, err)
	}
	if r2.FencingEpoch != 2 || j.LastFencingEpoch != 2 {
		t.Fatalf("expected fencing epoch 2 recorded, got run=%d job=%d", r2.FencingEpoch, j.LastFencingEpoch)
	}

	// Stale leader at epoch 1 is fenced out on claim.
	if _, err := ClaimWithOptions(j, "builtin/1", nil, now, 1, ClaimOptions{FencingEpoch: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected stale epoch-1 claim rejected with ErrConflict, got %v", err)
	}

	// Current epoch 2 passes ActiveRunForEpoch; newer epoch 3 fences out epoch-2 run.
	if _, err := ActiveRunForEpoch(j, r2.ID, "builtin/0", 2, now.Add(time.Second)); err != nil {
		t.Fatalf("expected epoch-2 run valid under epoch 2, got %v", err)
	}
	if _, err := ActiveRunForEpoch(j, r2.ID, "builtin/0", 3, now.Add(time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected epoch-2 run fenced out under epoch 3, got %v", err)
	}

	// Once job advances to epoch 3, even ActiveRun rejects the old epoch-2 run.
	j.LastFencingEpoch = 3
	if err := Checkpoint(j, r2.ID, "builtin/0", "", "progress", "", 0, now.Add(2*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected Checkpoint from stale epoch-2 run rejected, got %v", err)
	}
	if err := Fail(j, r2.ID, "builtin/0", "late error", now.Add(2*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected Fail from stale epoch-2 run rejected, got %v", err)
	}
}
