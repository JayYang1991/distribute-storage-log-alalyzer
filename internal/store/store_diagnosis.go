package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var ErrDiagnosisNotFound = errors.New("diagnosis not found")
var ErrDiagnosisConflict = errors.New("diagnosis state conflict")
var diagnosisBucket = []byte("diagnosis_jobs_v1")
var diagnosisSettingsBucket = []byte("diagnosis_settings_v1")

func (s *Store) CreateDiagnosis(job *model.DiagnosisJob) error {
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisBucket)
		if err != nil {
			return err
		}
		if b.Get([]byte(job.ID)) != nil {
			return ErrDiagnosisConflict
		}
		return putDiagnosis(b, job)
	})
}

func putDiagnosis(b *bolt.Bucket, job *model.DiagnosisJob) error {
	job.Revision++
	job.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	if len(data) > 16<<20 {
		return fmt.Errorf("diagnosis exceeds 16 MiB limit")
	}
	return b.Put([]byte(job.ID), data)
}

func (s *Store) GetDiagnosis(id string) (*model.DiagnosisJob, error) {
	var job model.DiagnosisJob
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		if b == nil || b.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		return json.Unmarshal(b.Get([]byte(id)), &job)
	})
	return &job, err
}

// UpdateDiagnosis atomically checks and mutates one job, including leases and events.
func (s *Store) UpdateDiagnosis(id string, fn func(*model.DiagnosisJob) error) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		if b == nil || b.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		var job model.DiagnosisJob
		if err := json.Unmarshal(b.Get([]byte(id)), &job); err != nil {
			return err
		}
		if err := fn(&job); err != nil {
			return err
		}
		return putDiagnosis(b, &job)
	})
}

func (s *Store) ListDiagnoses() ([]model.DiagnosisJob, error) {
	jobs := []model.DiagnosisJob{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var job model.DiagnosisJob
			if err := json.Unmarshal(v, &job); err != nil {
				return err
			}
			jobs = append(jobs, job)
			return nil
		})
	})
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.Before(jobs[j].CreatedAt) })
	return jobs, err
}

func (s *Store) GetDiagnosisConfig() (model.DiagnosisConfig, error) {
	var cfg model.DiagnosisConfig
	err := s.diagnosisSetting("config", &cfg, false)
	return cfg, err
}

func (s *Store) SaveDiagnosisConfig(cfg model.DiagnosisConfig) error {
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if err != nil {
			return err
		}
		var old model.DiagnosisConfig
		if v := b.Get([]byte("config")); v != nil {
			if err := json.Unmarshal(v, &old); err != nil {
				return err
			}
		}
		if old.Revision != cfg.Revision {
			return ErrDiagnosisConflict
		}
		cfg.Revision++
		v, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return b.Put([]byte("config"), v)
	})
}

func (s *Store) diagnosisSetting(key string, value interface{}, write bool) error {
	if !write {
		return s.view(func(tx *bolt.Tx) error {
			b := tx.Bucket(diagnosisSettingsBucket)
			if b == nil || b.Get([]byte(key)) == nil {
				return nil
			}
			return json.Unmarshal(b.Get([]byte(key)), value)
		})
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if err != nil {
			return err
		}
		v, err := json.Marshal(value)
		if err != nil {
			return err
		}
		return b.Put([]byte(key), v)
	})
}

type storedDiagnosisRuntime struct {
	Runtime model.DiagnosisRuntime `json:"runtime"`
	Hash    string                 `json:"hash"`
}

func (s *Store) SaveDiagnosisRuntime(rt model.DiagnosisRuntime) error {
	return s.diagnosisSetting("runtime:"+rt.ID, &storedDiagnosisRuntime{Runtime: rt, Hash: rt.TokenHash}, true)
}

func (s *Store) ListDiagnosisRuntimes() ([]model.DiagnosisRuntime, error) {
	items := []model.DiagnosisRuntime{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.Seek([]byte("runtime:")); k != nil && len(k) >= 8 && string(k[:8]) == "runtime:"; k, v = c.Next() {
			var entry storedDiagnosisRuntime
			if err := json.Unmarshal(v, &entry); err != nil {
				return err
			}
			entry.Runtime.TokenHash = entry.Hash
			items = append(items, entry.Runtime)
		}
		return nil
	})
	return items, err
}
