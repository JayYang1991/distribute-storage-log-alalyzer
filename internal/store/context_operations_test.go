package store

import (
	"bytes"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	bolt "go.etcd.io/bbolt"
	"sync"
	"sync/atomic"
	"testing"
)

func operationFixture(t *testing.T) (*Store, func(), func(*model.DiagnosisJob) error) {
	s, cleanup := setupTestStore(t)
	if err := s.CreateDiagnosis(&model.DiagnosisJob{ID: "job", Owner: "alice", Issues: []model.DiagnosisIssue{{ID: "stage"}}}); err != nil {
		t.Fatal(err)
	}
	return s, cleanup, func(*model.DiagnosisJob) error { return nil }
}
func TestOperationIntentIsExclusiveAndSurvivesSnapshot(t *testing.T) {
	s, cleanup, validate := operationFixture(t)
	defer cleanup()
	request := []byte(`{"name":"post_squad_message","summary":"once"}`)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for n := 0; n < 12; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, acquired, err := s.BeginContextOperation("job", "stage", "run", "post_squad_message", request, validate)
			if acquired && err == nil {
				wins.Add(1)
			} else if !aicontext.IsPersistence(err) {
				t.Errorf("unexpected duplicate result: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("multiple dispatches acquired", wins.Load())
	}
	job, _ := s.GetDiagnosis("job")
	if job.Issues[0].UnverifiedOperations != 1 {
		t.Fatal(job.Issues)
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
	if _, _, err := replica.BeginContextOperation("job", "stage", "new-run", "post_squad_message", request, validate); !aicontext.IsPersistence(err) {
		t.Fatal("uncertain intent replayed after restart", err)
	}
}
func TestCompletedOperationReplaysAndResolutionIsAudited(t *testing.T) {
	s, cleanup, validate := operationFixture(t)
	defer cleanup()
	request := []byte(`{"name":"post_squad_message","summary":"once"}`)
	op, acquired, err := s.BeginContextOperation("job", "stage", "run", "post_squad_message", request, validate)
	if err != nil || !acquired {
		t.Fatal(err)
	}
	var ref string
	if err := s.SaveContextResult("job", ContextResult{IssueID: "stage", Tool: "post_squad_message", Request: string(request), Content: json.RawMessage(`{"ok":true}`)}, func(j *model.DiagnosisJob, id string) error { ref = id; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishContextOperation("job", op.Key, "run", ref, "", false, validate); err != nil {
		t.Fatal(err)
	}
	cached, acquired, err := s.BeginContextOperation("job", "stage", "later-run", "post_squad_message", request, validate)
	if err != nil || acquired || cached.ResultRef != ref || cached.State != "completed" {
		t.Fatal(cached, acquired, err)
	}
	job, _ := s.GetDiagnosis("job")
	if job.Issues[0].UnverifiedOperations != 0 {
		t.Fatal(job.Issues)
	}
	pending, _, err := s.BeginContextOperation("job", "stage", "run", "post_squad_message", []byte(`{"name":"post_squad_message","summary":"second"}`), validate)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveContextOperation("job", pending.Key, "not_executed", "", "admin", "verified no external effect", nil, validate); err != nil {
		t.Fatal(err)
	}
	replay, acquired, err := s.BeginContextOperation("job", "stage", "new-run", "post_squad_message", []byte(pending.Request), validate)
	if err != nil || !acquired || replay.Attempts != 2 || len(replay.Resolutions) != 1 {
		t.Fatal(replay, acquired, err)
	}
	if err := s.DeleteDiagnosis("job"); err != nil {
		t.Fatal(err)
	}
	ops, err := s.ListContextOperations("job")
	if err != nil || len(ops) != 0 {
		t.Fatal("operation journal survived task deletion")
	}
}

func TestManualCompletionRequiresProofAndClearsCompletionGate(t *testing.T) {
	s, cleanup, validate := operationFixture(t)
	defer cleanup()
	op, _, err := s.BeginContextOperation("job", "stage", "run", "post_squad_message", []byte(`{"name":"post_squad_message"}`), validate)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveContextOperation("job", op.Key, "completed", "", "admin", "checked", nil, validate); err == nil {
		t.Fatal("missing proof accepted")
	}
	proof := json.RawMessage(`{"source":"external service receipt","observed_result":"effect confirmed"}`)
	if err := s.ResolveContextOperation("job", op.Key, "completed", "", "admin", "checked external state", proof, validate); err != nil {
		t.Fatal(err)
	}
	ops, _ := s.ListContextOperations("job")
	if ops[0].State != "completed" || ops[0].ResultRef == "" || len(ops[0].Resolutions) != 1 {
		t.Fatal(ops)
	}
	result, err := s.ReadContextResult("job", "stage", ops[0].ResultRef)
	if err != nil || !bytes.Contains(result.Content, []byte(`"operation_result_unavailable":true`)) {
		t.Fatal("manual proof impersonated original response", err)
	}
	job, _ := s.GetDiagnosis("job")
	if job.Issues[0].UnverifiedOperations != 0 {
		t.Fatal("verification did not clear gate")
	}
}

func TestOperationVerificationRejectsUnrelatedReceiptAndCorruption(t *testing.T) {
	s, cleanup, validate := operationFixture(t)
	defer cleanup()
	request := []byte(`{"name":"post_squad_message","summary":"uncertain"}`)
	op, _, err := s.BeginContextOperation("job", "stage", "run", "post_squad_message", request, validate)
	if err != nil {
		t.Fatal(err)
	}
	var unrelated string
	if err := s.SaveContextResult("job", ContextResult{IssueID: "stage", Tool: "search_logs", Request: `{"name":"search_logs"}`, Content: []byte(`{"matches":[]}`)}, func(j *model.DiagnosisJob, ref string) error { unrelated = ref; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveContextOperation("job", op.Key, "completed", unrelated, "admin", "reviewed a different query", nil, validate); err == nil {
		t.Fatal("unrelated read receipt impersonated operation result")
	}
	var ref string
	result := ContextResult{IssueID: "stage", Tool: "post_squad_message", Request: string(request), Content: []byte(`{"ok":true}`)}
	if err := s.SaveContextResult("job", result, func(j *model.DiagnosisJob, id string) error { ref = id; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.update(func(tx *bolt.Tx) error {
		return tx.Bucket(contextResultsBucket).Bucket([]byte("job")).Put([]byte(ref), []byte(`{"issue_id":"stage","content":"Y29ycnVwdA=="}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishContextOperation("job", op.Key, "run", ref, "", false, validate); !aicontext.IsPersistence(err) {
		t.Fatal("corrupt result completed operation", err)
	}
	if err := s.ResolveContextOperation("job", op.Key, "completed", ref, "admin", "reviewed", nil, validate); !aicontext.IsPersistence(err) {
		t.Fatal("corrupt receipt verified", err)
	}
	if _, err := s.ReadContextResult("job", "stage", ref); !aicontext.IsPersistence(err) {
		t.Fatal("corrupt result was readable", err)
	}
	job, _ := s.GetDiagnosis("job")
	if job.Issues[0].UnverifiedOperations != 1 {
		t.Fatal("corruption cleared business gate")
	}
}
