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

func TestContextResultsSurviveSnapshotTransfer(t *testing.T) {
	source, cleanup := setupTestStore(t)
	defer cleanup()
	replica, cleanupReplica := setupTestStore(t)
	defer cleanupReplica()
	if err := source.CreateDiagnosis(&model.DiagnosisJob{ID: "snapshot-job", Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	var ref string
	payload := bytes.Repeat([]byte("physical evidence #L42\n"), 1000)
	if err := source.SaveContextResult("snapshot-job", ContextResult{IssueID: "stage", Tool: "read", Content: payload}, func(j *model.DiagnosisJob, id string) error { ref = id; j.Symptom = id; return nil }); err != nil {
		t.Fatal(err)
	}
	var snapshot bytes.Buffer
	if _, err := source.ExportSnapshot(&snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := replica.ReloadFromSnapshot(bytes.NewReader(snapshot.Bytes())); err != nil {
		t.Fatal(err)
	}
	result, err := replica.ReadContextResult("snapshot-job", "stage", ref)
	if err != nil || !bytes.Equal(result.Content, payload) {
		t.Fatalf("snapshot lost result %v", err)
	}
	job, err := replica.GetDiagnosis("snapshot-job")
	if err != nil || job.Symptom != ref {
		t.Fatal("snapshot result and metadata diverged", err)
	}
}
