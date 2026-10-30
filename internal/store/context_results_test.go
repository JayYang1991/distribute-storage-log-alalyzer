package store

import (
	"bytes"
	"dist-log-analyzer/internal/model"
	"errors"
	"testing"
)

func TestContextResultAtomicScopeAndDeletion(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	j := &model.DiagnosisJob{ID: "j", Owner: "alice"}
	if err := s.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	result := ContextResult{IssueID: "i", Tool: "read", Content: bytes.Repeat([]byte("x"), 20000)}
	var id string
	err := s.SaveContextResult("j", result, func(j *model.DiagnosisJob, ref string) error { id = ref; j.Symptom = ref; return errors.New("reject") })
	if err == nil {
		t.Fatal("accepted failed transaction")
	}
	if _, err = s.ReadContextResult("j", "i", id); err == nil {
		t.Fatal("orphan committed")
	}
	if err = s.SaveContextResult("j", result, func(j *model.DiagnosisJob, ref string) error { id = ref; j.Symptom = ref; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadContextResult("j", "i", id)
	if err != nil || !bytes.Equal(got.Content, result.Content) {
		t.Fatal(err)
	}
	if _, err = s.ReadContextResult("j", "other", id); err == nil {
		t.Fatal("cross-stage leak")
	}
	if err = s.DeleteDiagnosis("j"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadContextResult("j", "i", id); err == nil {
		t.Fatal("result survived deletion")
	}
}
