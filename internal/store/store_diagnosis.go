package store

import (
	"crypto/sha256"
	"encoding/hex"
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

// CreateDiagnosisOnce atomically indexes a caller-owned idempotency key. A
// matching retry returns the original job; changing its payload is a conflict.
func (s *Store) CreateDiagnosisOnce(job *model.DiagnosisJob, key, fingerprint string) (*model.DiagnosisJob, bool, error) {
	var result *model.DiagnosisJob
	reused := false
	err := s.update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucketIfNotExists(diagnosisBucket)
		if e != nil {
			return e
		}
		index, e := tx.CreateBucketIfNotExists([]byte("diagnosis_idempotency_v1"))
		if e != nil {
			return e
		}
		h := sha256.Sum256([]byte(job.Owner + "\x00" + key))
		indexKey := []byte(hex.EncodeToString(h[:]))
		if key != "" {
			if v := index.Get(indexKey); v != nil {
				var record struct {
					ID          string
					Fingerprint string
				}
				if e = json.Unmarshal(v, &record); e != nil {
					return e
				}
				if record.Fingerprint != fingerprint {
					return ErrDiagnosisConflict
				}
				var existing model.DiagnosisJob
				if e = json.Unmarshal(b.Get([]byte(record.ID)), &existing); e != nil {
					return e
				}
				result = &existing
				reused = true
				return nil
			}
		}
		active := 0
		e = b.ForEach(func(_, v []byte) error {
			var old model.DiagnosisJob
			if e := json.Unmarshal(v, &old); e != nil {
				return e
			}
			if old.Owner == job.Owner && len(old.Issues) > 0 && old.Issues[0].Status == "in_progress" {
				active++
			}
			return nil
		})
		if e != nil {
			return e
		}
		if active >= 16 {
			return fmt.Errorf("owner already has 16 active diagnoses")
		}
		if e = putDiagnosis(b, job); e != nil {
			return e
		}
		result = job
		if key != "" {
			v, _ := json.Marshal(struct {
				ID          string
				Fingerprint string
			}{job.ID, fingerprint})
			return index.Put(indexKey, v)
		}
		return nil
	})
	return result, reused, err
}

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

func (s *Store) DeleteDiagnosis(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		if b == nil {
			return ErrDiagnosisNotFound
		}
		if b.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		if root := tx.Bucket(contextOperationsBucket); root != nil && root.Bucket([]byte(id)) != nil {
			if err := root.DeleteBucket([]byte(id)); err != nil {
				return err
			}
		}
		if root := tx.Bucket(contextResultsBucket); root != nil && root.Bucket([]byte(id)) != nil {
			if err := root.DeleteBucket([]byte(id)); err != nil {
				return err
			}
		}
		if err := b.Delete([]byte(id)); err != nil {
			return err
		}
		index := tx.Bucket([]byte("diagnosis_idempotency_v1"))
		if index != nil {
			var keysToDelete [][]byte
			_ = index.ForEach(func(k, v []byte) error {
				var record struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(v, &record); err == nil && record.ID == id {
					keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				}
				return nil
			})
			for _, k := range keysToDelete {
				_ = index.Delete(k)
			}
		}
		return nil
	})
}

func (s *Store) GetDiagnosisConfig() (model.DiagnosisConfig, error) {
	var cfg model.DiagnosisConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b != nil {
			if raw := b.Get([]byte("config")); raw != nil {
				if err := json.Unmarshal(raw, &cfg); err != nil {
					return err
				}
			}
		}
		// Hydrate skills from independent bucket when it exists (even if empty).
		if sb := tx.Bucket(diagnosisSkillsBucket); sb != nil {
			skills, err := listDiagnosisSkillsFromBucket(sb)
			if err != nil {
				return err
			}
			cfg.Skills = skills
		} else {
			for i := range cfg.Skills {
				if cfg.Skills[i].Version <= 0 {
					cfg.Skills[i].Version = 1
				}
				if cfg.Skills[i].ContentSHA256 == "" {
					cfg.Skills[i].ContentSHA256 = model.ComputeSkillSHA256(cfg.Skills[i])
				}
			}
		}
		return nil
	})
	if cfg.AgentTimeoutSec < 7200 {
		cfg.AgentTimeoutSec = 7200
	}
	return cfg, err
}

func (s *Store) SaveDiagnosisConfig(cfg model.DiagnosisConfig) error {
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if err != nil {
			return err
		}
		sb, err := tx.CreateBucketIfNotExists(diagnosisSkillsBucket)
		if err != nil {
			return err
		}
		rb, err := tx.CreateBucketIfNotExists(diagnosisSkillRevisionsBucket)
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

		// Sync incoming skills into independent buckets, then omit them from the config blob.
		keepIDs := make(map[string]bool, len(cfg.Skills))
		for _, sk := range cfg.Skills {
			keepIDs[sk.ID] = true
			if _, err := putSkillWithRevision(sb, rb, sk, "config-sync", ""); err != nil {
				return err
			}
		}
		var toDelete [][]byte
		_ = sb.ForEach(func(k, _ []byte) error {
			if !keepIDs[string(k)] {
				cp := make([]byte, len(k))
				copy(cp, k)
				toDelete = append(toDelete, cp)
			}
			return nil
		})
		for _, k := range toDelete {
			if err := sb.Delete(k); err != nil {
				return err
			}
		}

		cfg.Skills = nil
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

func (s *Store) GetClientConfigTemplate() (json.RawMessage, error) {
	var value json.RawMessage
	err := s.diagnosisSetting("client_config_template", &value, false)
	return value, err
}

func (s *Store) SaveClientConfigTemplate(value json.RawMessage) error {
	return s.diagnosisSetting("client_config_template", value, true)
}

type storedDiagnosisRuntime struct {
	Runtime             model.DiagnosisRuntime `json:"runtime"`
	Hash                string                 `json:"hash"`
	ApprovedToken       string                 `json:"approved_token,omitempty"`
	RegistrationKeyHash string                 `json:"reg_key_hash,omitempty"`
}

func (s *Store) SaveDiagnosisRuntime(rt model.DiagnosisRuntime) error {
	return s.diagnosisSetting("runtime:"+rt.ID, &storedDiagnosisRuntime{
		Runtime:             rt,
		Hash:                rt.TokenHash,
		ApprovedToken:       rt.ApprovedToken,
		RegistrationKeyHash: rt.RegistrationKeyHash,
	}, true)
}

func (s *Store) DeleteDiagnosisRuntime(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte("runtime:" + id))
	})
}

// GetDiagnosisRuntime returns a single runtime by ID.
func (s *Store) GetDiagnosisRuntime(id string) (model.DiagnosisRuntime, error) {
	var rt model.DiagnosisRuntime
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil {
			return errors.New("bucket not found")
		}
		v := b.Get([]byte("runtime:" + id))
		if v == nil {
			return errors.New("runtime not found")
		}
		var entry storedDiagnosisRuntime
		if err := json.Unmarshal(v, &entry); err != nil {
			return err
		}
		entry.Runtime.TokenHash = entry.Hash
		entry.Runtime.ApprovedToken = entry.ApprovedToken
		entry.Runtime.RegistrationKeyHash = entry.RegistrationKeyHash
		rt = entry.Runtime
		return nil
	})
	return rt, err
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
			entry.Runtime.ApprovedToken = entry.ApprovedToken
			entry.Runtime.RegistrationKeyHash = entry.RegistrationKeyHash
			items = append(items, entry.Runtime)
		}
		return nil
	})
	return items, err
}
