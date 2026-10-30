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
)

var contextResultsBucket = []byte("diagnosis_context_results_v1")

type ContextResult struct {
	IssueID string `json:"issue_id"`
	Tool    string `json:"tool"`
	Request string `json:"request"`
	Content []byte `json:"content"`
}

// SaveContextResult atomically commits the full result and its task reference.
func (s *Store) SaveContextResult(jobID string, result ContextResult, update func(*model.DiagnosisJob, string) error) error {
	if len(result.Content) > 2<<20 {
		return errors.New("context result exceeds 2 MiB")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:])
	return s.update(func(tx *bolt.Tx) error {
		jobs := tx.Bucket(diagnosisBucket)
		if jobs == nil || jobs.Get([]byte(jobID)) == nil {
			return ErrDiagnosisNotFound
		}
		var job model.DiagnosisJob
		if err := json.Unmarshal(jobs.Get([]byte(jobID)), &job); err != nil {
			return err
		}
		if err := update(&job, id); err != nil {
			return err
		}
		if _, err := putContextResult(tx, jobID, result); err != nil {
			return err
		}
		return putDiagnosis(jobs, &job)
	})
}
func (s *Store) ReadContextResult(jobID, issueID, id string) (ContextResult, error) {
	var result ContextResult
	err := s.view(func(tx *bolt.Tx) error {
		root := tx.Bucket(contextResultsBucket)
		if root == nil {
			return ErrDiagnosisNotFound
		}
		b := root.Bucket([]byte(jobID))
		if b == nil || b.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		sum := sha256.Sum256(b.Get([]byte(id)))
		if hex.EncodeToString(sum[:]) != id {
			return fmt.Errorf("%w: context result checksum mismatch", aicontext.ErrPersistence)
		}
		if err := json.Unmarshal(b.Get([]byte(id)), &result); err != nil {
			return err
		}
		if result.IssueID != issueID {
			return ErrDiagnosisNotFound
		}
		return nil
	})
	return result, err
}

func putContextResult(tx *bolt.Tx, job string, result ContextResult) (string, error) {
	if len(result.Content) > 2<<20 {
		return "", errors.New("context result exceeds 2 MiB")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:])
	root, err := tx.CreateBucketIfNotExists(contextResultsBucket)
	if err != nil {
		return "", err
	}
	bucket, err := root.CreateBucketIfNotExists([]byte(job))
	if err != nil {
		return "", err
	}
	if bucket.Get([]byte(id)) == nil {
		total := len(data)
		if err := bucket.ForEach(func(_, v []byte) error {
			total += len(v)
			if total > 64<<20 {
				return errors.New("task context result quota exhausted")
			}
			return nil
		}); err != nil {
			return "", err
		}
	}
	if err := bucket.Put([]byte(id), data); err != nil {
		return "", err
	}
	return id, nil
}
