package store

import (
	"bytes"
	"dist-log-analyzer/internal/model"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestInferenceBudgetAtomicAcrossStagesAndSnapshot(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	j := &model.DiagnosisJob{ID: "budget", Config: model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCalls: 7}}}
	if err := s.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var wins atomic.Int32
	for n := 0; n < 40; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.UpdateDiagnosis(j.ID, func(j *model.DiagnosisJob) error {
				return model.ReserveInference(j, model.InferenceReservation{ModelID: "model", InputTokens: 10, OutputTokens: 20}, time.Now())
			}); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 7 {
		t.Fatal("non-atomic budget", wins.Load())
	}
	var snapshot bytes.Buffer
	if _, err := s.ExportSnapshot(&snapshot); err != nil {
		t.Fatal(err)
	}
	replica, closeReplica := setupTestStore(t)
	defer closeReplica()
	if _, err := replica.ReloadFromSnapshot(bytes.NewReader(snapshot.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err := replica.UpdateDiagnosis(j.ID, func(j *model.DiagnosisJob) error {
		return model.ReserveInference(j, model.InferenceReservation{InputTokens: 1, OutputTokens: 1}, time.Now())
	}); err == nil {
		t.Fatal("restart reset quota")
	}
	saved, _ := replica.GetDiagnosis(j.ID)
	if saved.InferenceBudget.Calls != 7 || saved.InferenceBudget.InputTokens != 70 {
		t.Fatal(saved.InferenceBudget)
	}
}
