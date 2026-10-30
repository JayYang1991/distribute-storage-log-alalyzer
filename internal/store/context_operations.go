package store

import (
	"crypto/sha256"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"sort"
	"time"
)

var contextOperationsBucket = []byte("diagnosis_context_operations_v1")

type ContextOperation struct {
	Key         string                `json:"key"`
	IssueID     string                `json:"issue_id"`
	RunID       string                `json:"run_id"`
	Tool        string                `json:"tool"`
	Request     string                `json:"request"`
	State       string                `json:"state"`
	ResultRef   string                `json:"result_ref,omitempty"`
	LastError   string                `json:"last_error,omitempty"`
	Attempts    int                   `json:"attempts"`
	UpdatedAt   time.Time             `json:"updated_at"`
	Resolutions []OperationResolution `json:"resolutions,omitempty"`
}
type OperationResolution struct {
	Actor   string    `json:"actor"`
	Reason  string    `json:"reason"`
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}

func operationKey(issue string, request []byte) string {
	sum := sha256.Sum256(append([]byte(issue+"\x00"), request...))
	return hex.EncodeToString(sum[:])
}
func readOperationJob(tx *bolt.Tx, id string, validate func(*model.DiagnosisJob) error) error {
	b := tx.Bucket(diagnosisBucket)
	if b == nil || b.Get([]byte(id)) == nil {
		return ErrDiagnosisNotFound
	}
	var j model.DiagnosisJob
	if err := json.Unmarshal(b.Get([]byte(id)), &j); err != nil {
		return err
	}
	return validate(&j)
}

// BeginContextOperation commits an intent before dispatch. An unresolved intent
// is never automatically replayed, including after lease transfer or restart.
func (s *Store) BeginContextOperation(job, issue, run, tool string, request []byte, validate func(*model.DiagnosisJob) error) (ContextOperation, bool, error) {
	var op ContextOperation
	acquired := false
	if len(request) > 64000 {
		return op, false, errors.New("operation request exceeds 64000 bytes")
	}
	key := operationKey(issue, request)
	err := s.update(func(tx *bolt.Tx) error {
		var jobState *model.DiagnosisJob
		if err := readOperationJob(tx, job, func(j *model.DiagnosisJob) error {
			if err := validate(j); err != nil {
				return err
			}
			jobState = j
			return nil
		}); err != nil {
			return err
		}
		found := false
		for _, stage := range jobState.Issues {
			if stage.ID == issue {
				found = true
				break
			}
		}
		if !found {
			return ErrDiagnosisNotFound
		}
		root, err := tx.CreateBucketIfNotExists(contextOperationsBucket)
		if err != nil {
			return err
		}
		b, err := root.CreateBucketIfNotExists([]byte(job))
		if err != nil {
			return err
		}

		if raw := b.Get([]byte(key)); raw != nil {
			if err := json.Unmarshal(raw, &op); err != nil {
				return err
			}
			if op.State == "completed" {
				return nil
			}
			if op.State != "not_executed" {
				return fmt.Errorf("%w: operation %s requires result verification", aicontext.ErrPersistence, key)
			}
		} else {
			if b.Stats().KeyN >= 2048 {
				return errors.New("operation journal quota exhausted")
			}
			op = ContextOperation{Key: key, IssueID: issue, Tool: tool, Request: string(request)}
		}
		journalBytes := 0
		if op.Attempts == 0 {
			journalBytes = len(request) + 1024
		}
		if err := b.ForEach(func(otherKey, raw []byte) error {
			journalBytes += len(raw)
			if journalBytes > 16<<20 {
				return errors.New("operation journal byte quota exhausted")
			}
			if string(otherKey) == key {
				return nil
			}
			var other ContextOperation
			if err := json.Unmarshal(raw, &other); err != nil {
				return err
			}
			if other.Tool == tool && other.Request == string(request) && (other.State == "executing" || other.State == "uncertain") {
				return fmt.Errorf("%w: matching operation in another stage requires verification", aicontext.ErrPersistence)
			}
			return nil
		}); err != nil {
			return err
		}
		op.RunID = run
		op.State = "executing"
		op.Attempts++
		op.UpdatedAt = time.Now().UTC()
		op.LastError = ""
		data, err := json.Marshal(op)
		if err != nil {
			return err
		}
		if err = b.Put([]byte(key), data); err != nil {
			return err
		}
		for n := range jobState.Issues {
			if jobState.Issues[n].ID == issue {
				jobState.Issues[n].UnverifiedOperations++
				break
			}
		}
		if err := putDiagnosis(tx.Bucket(diagnosisBucket), jobState); err != nil {
			return err
		}
		acquired = true
		return nil
	})
	return op, acquired, err
}
func (s *Store) FinishContextOperation(job, key, run, ref, operationError string, notExecuted bool, validate func(*model.DiagnosisJob) error) error {
	return s.update(func(tx *bolt.Tx) error {
		var jobState *model.DiagnosisJob
		if err := readOperationJob(tx, job, func(j *model.DiagnosisJob) error {
			if err := validate(j); err != nil {
				return err
			}
			jobState = j
			return nil
		}); err != nil {
			return err
		}
		root := tx.Bucket(contextOperationsBucket)
		if root == nil {
			return ErrDiagnosisNotFound
		}
		b := root.Bucket([]byte(job))
		if b == nil || b.Get([]byte(key)) == nil {
			return ErrDiagnosisNotFound
		}
		var op ContextOperation
		if err := json.Unmarshal(b.Get([]byte(key)), &op); err != nil {
			return err
		}
		if op.RunID == run && op.State == "completed" && op.ResultRef == ref {
			return nil
		}
		if op.RunID != run || op.State != "executing" {
			return ErrDiagnosisConflict
		}
		if ref != "" {
			results := tx.Bucket(contextResultsBucket)
			if results == nil || results.Bucket([]byte(job)) == nil {
				return ErrDiagnosisNotFound
			}
			raw := results.Bucket([]byte(job)).Get([]byte(ref))
			var result ContextResult
			if raw != nil {
				sum := sha256.Sum256(raw)
				if hex.EncodeToString(sum[:]) != ref {
					return fmt.Errorf("%w: operation result checksum mismatch", aicontext.ErrPersistence)
				}
			}
			if raw == nil || json.Unmarshal(raw, &result) != nil || result.IssueID != op.IssueID || result.Request != op.Request || (result.Tool != op.Tool && result.Tool != "client:"+op.Tool) {
				return ErrDiagnosisNotFound
			}
		}
		op.State = "uncertain"
		if notExecuted {
			op.State = "not_executed"
		}
		if operationError == "" && ref != "" {
			op.State = "completed"
		}
		if op.State == "completed" || op.State == "not_executed" {
			for n := range jobState.Issues {
				if jobState.Issues[n].ID == op.IssueID && jobState.Issues[n].UnverifiedOperations > 0 {
					jobState.Issues[n].UnverifiedOperations--
					break
				}
			}
		}
		if err := putDiagnosis(tx.Bucket(diagnosisBucket), jobState); err != nil {
			return err
		}
		op.ResultRef = ref
		op.LastError = operationError
		if len(op.LastError) > 2000 {
			op.LastError = op.LastError[:2000]
		}
		op.UpdatedAt = time.Now().UTC()
		data, err := json.Marshal(op)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), data)
	})
}
func (s *Store) ListContextOperations(job string) ([]ContextOperation, error) {
	operations := []ContextOperation{}
	err := s.view(func(tx *bolt.Tx) error {
		root := tx.Bucket(contextOperationsBucket)
		if root == nil {
			return nil
		}
		b := root.Bucket([]byte(job))
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, raw []byte) error {
			var op ContextOperation
			if err := json.Unmarshal(raw, &op); err != nil {
				return err
			}
			operations = append(operations, op)
			return nil
		})
	})
	sort.Slice(operations, func(i, j int) bool { return operations[i].Key < operations[j].Key })
	return operations, err
}

// Resolution is an explicit administrator assertion; it does not claim that
// model text is proof of an external effect. Completed resolutions require a
// previously persisted, same-stage result that the administrator has inspected.
func (s *Store) ResolveContextOperation(job, key, outcome, ref, actor, reason string, proof json.RawMessage, validate func(*model.DiagnosisJob) error) error {
	if actor == "" || reason == "" || len(reason) > 4000 || (outcome != "completed" && outcome != "not_executed") {
		return errors.New("invalid operation verification")
	}
	return s.update(func(tx *bolt.Tx) error {
		var jobState *model.DiagnosisJob
		if err := readOperationJob(tx, job, func(j *model.DiagnosisJob) error {
			if err := validate(j); err != nil {
				return err
			}
			jobState = j
			return nil
		}); err != nil {
			return err
		}
		root := tx.Bucket(contextOperationsBucket)
		if root == nil {
			return ErrDiagnosisNotFound
		}
		b := root.Bucket([]byte(job))
		if b == nil || b.Get([]byte(key)) == nil {
			return ErrDiagnosisNotFound
		}
		var op ContextOperation
		if err := json.Unmarshal(b.Get([]byte(key)), &op); err != nil {
			return err
		}
		if (op.State != "executing" && op.State != "uncertain") || len(op.Resolutions) >= 8 {
			return ErrDiagnosisConflict
		}
		for _, run := range jobState.Runs {
			if run.IssueID == op.IssueID && run.Status == "running" {
				return errors.New("stop or expire the active execution before verifying its operation")
			}
		}
		if outcome == "completed" && ref == "" {
			var verification struct {
				Source   string `json:"source"`
				Observed string `json:"observed_result"`
			}
			if len(proof) == 0 || len(proof) > 16000 || json.Unmarshal(proof, &verification) != nil || verification.Source == "" || verification.Observed == "" {
				return errors.New("completed verification requires a result reference or bounded JSON proof")
			}
			observation, _ := json.Marshal(map[string]any{"operator_verified": true, "operation_result_unavailable": true, "actor": actor, "reason": reason, "proof": proof})
			var err error
			ref, err = putContextResult(tx, job, ContextResult{IssueID: op.IssueID, Tool: "operator_verification", Request: op.Request, Content: observation})
			if err != nil {
				return err
			}
		}
		if outcome == "completed" {
			results := tx.Bucket(contextResultsBucket)
			if results == nil || results.Bucket([]byte(job)) == nil {
				return ErrDiagnosisNotFound
			}
			var result ContextResult
			raw := results.Bucket([]byte(job)).Get([]byte(ref))
			if raw != nil {
				sum := sha256.Sum256(raw)
				if hex.EncodeToString(sum[:]) != ref {
					return fmt.Errorf("%w: verified result checksum mismatch", aicontext.ErrPersistence)
				}
			}
			if raw == nil || json.Unmarshal(raw, &result) != nil || result.IssueID != op.IssueID || result.Request != op.Request || (result.Tool != op.Tool && result.Tool != "client:"+op.Tool && result.Tool != "operator_verification") {
				return ErrDiagnosisNotFound
			}
			op.ResultRef = ref
		}
		for n := range jobState.Issues {
			if jobState.Issues[n].ID == op.IssueID && jobState.Issues[n].UnverifiedOperations > 0 {
				jobState.Issues[n].UnverifiedOperations--
				break
			}
		}
		if err := putDiagnosis(tx.Bucket(diagnosisBucket), jobState); err != nil {
			return err
		}
		op.State = outcome
		op.UpdatedAt = time.Now().UTC()
		op.Resolutions = append(op.Resolutions, OperationResolution{actor, reason, outcome, op.UpdatedAt})
		data, err := json.Marshal(op)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), data)
	})
}
