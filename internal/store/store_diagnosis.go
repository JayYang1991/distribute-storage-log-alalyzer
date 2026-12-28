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
var ErrDiagnosisCapacityExceeded = errors.New("diagnosis capacity exceeded")
var diagnosisBucket = []byte("diagnosis_jobs_v1")
var diagnosisActiveIndexBucket = []byte("diagnosis_active_idx_v1")
var diagnosisSettingsBucket = []byte("diagnosis_settings_v1")

// DiagnosisCapacityError describes a layered admission rejection (HTTP 429).
type DiagnosisCapacityError struct {
	Reason        string
	RetryAfterSec int
	Running       int
	Queued        int
	OwnerActive   int
	Limit         int
}

func (e *DiagnosisCapacityError) Error() string {
	if e == nil || e.Reason == "" {
		return ErrDiagnosisCapacityExceeded.Error()
	}
	return e.Reason
}

func (e *DiagnosisCapacityError) Unwrap() error {
	return ErrDiagnosisCapacityExceeded
}

type activeDiagnosisIndexEntry struct {
	ID          string    `json:"id"`
	Owner       string    `json:"owner,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	Priority    int       `json:"priority"`
	Status      string    `json:"status"`
	AutopilotID string    `json:"autopilot_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func isDiagnosisSchedulable(job *model.DiagnosisJob) bool {
	if job == nil || len(job.Issues) == 0 {
		return false
	}
	st := job.Issues[0].Status
	if st == "in_progress" || st == "todo" || st == "queued" {
		return true
	}
	for _, r := range job.Runs {
		if r.Status == "running" {
			return true
		}
	}
	return false
}

func ensureActiveDiagnosisIndex(tx *bolt.Tx) (*bolt.Bucket, error) {
	if existing := tx.Bucket(diagnosisActiveIndexBucket); existing != nil {
		return existing, nil
	}
	idx, err := tx.CreateBucketIfNotExists(diagnosisActiveIndexBucket)
	if err != nil {
		return nil, err
	}
	b := tx.Bucket(diagnosisBucket)
	if b == nil {
		return idx, nil
	}
	err = b.ForEach(func(_, v []byte) error {
		var job model.DiagnosisJob
		if err := json.Unmarshal(v, &job); err != nil {
			return err
		}
		if !isDiagnosisSchedulable(&job) {
			return nil
		}
		status := ""
		if len(job.Issues) > 0 {
			status = job.Issues[0].Status
		}
		data, err := json.Marshal(activeDiagnosisIndexEntry{
			ID:          job.ID,
			Owner:       job.Owner,
			Kind:        job.Kind,
			Priority:    job.Priority,
			Status:      status,
			AutopilotID: job.AutopilotID,
			CreatedAt:   job.CreatedAt,
			UpdatedAt:   job.UpdatedAt,
		})
		if err != nil {
			return err
		}
		return idx.Put([]byte(job.ID), data)
	})
	if err != nil {
		return nil, err
	}
	return idx, nil
}

func syncActiveDiagnosisIndex(tx *bolt.Tx, job *model.DiagnosisJob) error {
	if tx == nil || job == nil || job.ID == "" {
		return nil
	}
	idx, err := tx.CreateBucketIfNotExists(diagnosisActiveIndexBucket)
	if err != nil {
		return err
	}
	if !isDiagnosisSchedulable(job) {
		return idx.Delete([]byte(job.ID))
	}
	status := ""
	if len(job.Issues) > 0 {
		status = job.Issues[0].Status
	}
	entry := activeDiagnosisIndexEntry{
		ID:          job.ID,
		Owner:       job.Owner,
		Kind:        job.Kind,
		Priority:    job.Priority,
		Status:      status,
		AutopilotID: job.AutopilotID,
		CreatedAt:   job.CreatedAt,
		UpdatedAt:   job.UpdatedAt,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return idx.Put([]byte(job.ID), data)
}

func priorityHeadroom(limit int) int {
	extra := limit / 5
	if extra < 1 {
		extra = 1
	}
	return limit + extra
}

// CreateDiagnosisOnce atomically indexes a caller-owned idempotency key and enforces
// layered admission control (running cap -> bounded queue -> HTTP 429) using only
// diagnosis_active_idx_v1. A matching retry returns the original job; changing its
// payload is a conflict.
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
		activeIdx, e := ensureActiveDiagnosisIndex(tx)
		if e != nil {
			return e
		}
		ownerActive := 0
		globalRunning := 0
		globalQueued := 0
		e = activeIdx.ForEach(func(_, v []byte) error {
			var entry activeDiagnosisIndexEntry
			if err := json.Unmarshal(v, &entry); err != nil {
				return err
			}
			switch entry.Status {
			case "in_progress", "todo":
				globalRunning++
				if entry.Owner == job.Owner {
					ownerActive++
				}
			case "queued":
				globalQueued++
				if entry.Owner == job.Owner {
					ownerActive++
				}
			}
			return nil
		})
		if e != nil {
			return e
		}
		ownerLimit := job.Config.GetOwnerMaxActiveJobs()
		maxRunning := job.Config.GetGlobalMaxRunningJobs()
		maxQueued := job.Config.GetGlobalMaxQueuedJobs()
		if job.Priority >= 80 {
			ownerLimit = priorityHeadroom(ownerLimit)
			maxRunning = priorityHeadroom(maxRunning)
			maxQueued = priorityHeadroom(maxQueued)
		}
		if ownerActive >= ownerLimit {
			return &DiagnosisCapacityError{
				Reason:        fmt.Sprintf("owner already has %d active diagnoses (limit %d)", ownerActive, ownerLimit),
				RetryAfterSec: 15,
				Running:       globalRunning,
				Queued:        globalQueued,
				OwnerActive:   ownerActive,
				Limit:         ownerLimit,
			}
		}
		if globalRunning >= maxRunning {
			if globalQueued >= maxQueued {
				return &DiagnosisCapacityError{
					Reason:        fmt.Sprintf("diagnosis queue is full (%d running, %d queued, limit %d)", globalRunning, globalQueued, maxQueued),
					RetryAfterSec: 30,
					Running:       globalRunning,
					Queued:        globalQueued,
					OwnerActive:   ownerActive,
					Limit:         maxQueued,
				}
			}
			if len(job.Issues) > 0 && job.Issues[0].Status == "in_progress" {
				job.Issues[0].Status = "queued"
				job.Issues[0].Phase = "queued"
			}
		} else if job.StartedAt.IsZero() {
			job.StartedAt = time.Now().UTC()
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

// CountActiveDiagnosesByStatus counts currently running (in_progress/todo) and
// queued jobs from diagnosis_active_idx_v1 without deserializing full job payloads.
func (s *Store) CountActiveDiagnosesByStatus() (running int, queued int, err error) {
	err = s.view(func(tx *bolt.Tx) error {
		idx := tx.Bucket(diagnosisActiveIndexBucket)
		if idx == nil {
			return nil
		}
		return idx.ForEach(func(_, v []byte) error {
			var entry activeDiagnosisIndexEntry
			if e := json.Unmarshal(v, &entry); e != nil {
				return e
			}
			switch entry.Status {
			case "in_progress", "todo":
				running++
			case "queued":
				queued++
			}
			return nil
		})
	})
	return running, queued, err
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

var diagnosisRunLogsBucket = []byte("diagnosis_run_logs_v1")

func runLogKey(jobID, runID string) []byte {
	return []byte(jobID + "\x00" + runID)
}

func hydrateDiagnosisRunLogs(tx *bolt.Tx, job *model.DiagnosisJob) {
	if tx == nil || job == nil || len(job.Runs) == 0 {
		return
	}
	logs := tx.Bucket(diagnosisRunLogsBucket)
	if logs == nil {
		return
	}
	for i := range job.Runs {
		if job.Runs[i].Output == "" && job.Runs[i].ID != "" {
			if raw := logs.Get(runLogKey(job.ID, job.Runs[i].ID)); len(raw) > 0 {
				job.Runs[i].Output = string(raw)
			}
		}
	}
}

func deleteDiagnosisRunLogs(tx *bolt.Tx, jobID string) {
	if tx == nil || jobID == "" {
		return
	}
	logs := tx.Bucket(diagnosisRunLogsBucket)
	if logs == nil {
		return
	}
	prefix := []byte(jobID + "\x00")
	c := logs.Cursor()
	var keysToDelete [][]byte
	for k, _ := c.Seek(prefix); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == string(prefix); k, _ = c.Next() {
		keysToDelete = append(keysToDelete, append([]byte(nil), k...))
	}
	for _, k := range keysToDelete {
		_ = logs.Delete(k)
	}
}

func putDiagnosis(b *bolt.Bucket, job *model.DiagnosisJob) error {
	job.Revision++
	job.UpdatedAt = time.Now().UTC()

	stored := *job
	var logsBucket *bolt.Bucket
	var copiedRuns []model.DiagnosisRun
	for i := range job.Runs {
		if job.Runs[i].Output == "" || job.Runs[i].ID == "" {
			continue
		}
		if logsBucket == nil {
			var err error
			logsBucket, err = b.Tx().CreateBucketIfNotExists(diagnosisRunLogsBucket)
			if err != nil {
				return err
			}
		}
		if err := logsBucket.Put(runLogKey(job.ID, job.Runs[i].ID), []byte(job.Runs[i].Output)); err != nil {
			return err
		}
		if copiedRuns == nil {
			copiedRuns = make([]model.DiagnosisRun, len(job.Runs))
			copy(copiedRuns, job.Runs)
		}
		copiedRuns[i].Output = ""
	}
	if copiedRuns != nil {
		stored.Runs = copiedRuns
	}

	data, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	if len(data) > 16<<20 {
		return fmt.Errorf("diagnosis exceeds 16 MiB limit")
	}
	if err := b.Put([]byte(job.ID), data); err != nil {
		return err
	}
	return syncActiveDiagnosisIndex(b.Tx(), job)
}

func (s *Store) GetDiagnosis(id string) (*model.DiagnosisJob, error) {
	var job model.DiagnosisJob
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		if b == nil || b.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		if err := json.Unmarshal(b.Get([]byte(id)), &job); err != nil {
			return err
		}
		hydrateDiagnosisRunLogs(tx, &job)
		return nil
	})
	return &job, err
}

func applyDiagnosisUpdate(tx *bolt.Tx, id string, fn func(*model.DiagnosisJob) error) error {
	b := tx.Bucket(diagnosisBucket)
	if b == nil || b.Get([]byte(id)) == nil {
		return ErrDiagnosisNotFound
	}
	var job model.DiagnosisJob
	if err := json.Unmarshal(b.Get([]byte(id)), &job); err != nil {
		return err
	}
	hydrateDiagnosisRunLogs(tx, &job)
	if err := fn(&job); err != nil {
		return err
	}
	return putDiagnosis(b, &job)
}

// UpdateDiagnosis atomically checks and mutates one job, including leases and events.
func (s *Store) UpdateDiagnosis(id string, fn func(*model.DiagnosisJob) error) error {
	return s.update(func(tx *bolt.Tx) error {
		return applyDiagnosisUpdate(tx, id, fn)
	})
}

// UpdateDiagnosisBatched behaves like UpdateDiagnosis but uses bbolt.Batch to
// coalesce concurrent fsyncs from heartbeats, checkpoints, and reservations.
func (s *Store) UpdateDiagnosisBatched(id string, fn func(*model.DiagnosisJob) error) error {
	return s.batch(func(tx *bolt.Tx) error {
		return applyDiagnosisUpdate(tx, id, fn)
	})
}

// ListActiveDiagnoses returns only schedulable jobs (in_progress, todo, or holding
// a running run) using diagnosis_active_idx_v1 so terminal jobs are skipped during
// scheduling polls. Upgraded databases are lazily backfilled on first access.
// Run.Output is intentionally NOT hydrated here because scheduling hot paths do
// not inspect streamed run logs.
func (s *Store) ListActiveDiagnoses() ([]model.DiagnosisJob, error) {
	needBackfill := false
	_ = s.view(func(tx *bolt.Tx) error {
		if tx.Bucket(diagnosisBucket) != nil && tx.Bucket(diagnosisActiveIndexBucket) == nil {
			needBackfill = true
		}
		return nil
	})
	if needBackfill {
		if err := s.update(func(tx *bolt.Tx) error {
			_, err := ensureActiveDiagnosisIndex(tx)
			return err
		}); err != nil {
			return nil, err
		}
	}

	jobs := []model.DiagnosisJob{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisBucket)
		idx := tx.Bucket(diagnosisActiveIndexBucket)
		if b == nil || idx == nil {
			return nil
		}
		return idx.ForEach(func(k, _ []byte) error {
			raw := b.Get(k)
			if raw == nil {
				return nil
			}
			var job model.DiagnosisJob
			if err := json.Unmarshal(raw, &job); err != nil {
				return err
			}
			jobs = append(jobs, job)
			return nil
		})
	})
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.Before(jobs[j].CreatedAt) })
	return jobs, err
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
			hydrateDiagnosisRunLogs(tx, &job)
			jobs = append(jobs, job)
			return nil
		})
	})
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.Before(jobs[j].CreatedAt) })
	return jobs, err
}

// ListDiagnosesMeta returns all jobs without hydrating externalized Run.Output
// logs, avoiding unnecessary memory and copy overhead for list/summary APIs.
func (s *Store) ListDiagnosesMeta() ([]model.DiagnosisJob, error) {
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
		deleteDiagnosisRunLogs(tx, id)
		if err := b.Delete([]byte(id)); err != nil {
			return err
		}
		if idx := tx.Bucket(diagnosisActiveIndexBucket); idx != nil {
			_ = idx.Delete([]byte(id))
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
	err := s.diagnosisSetting("runtime:"+rt.ID, &storedDiagnosisRuntime{
		Runtime:             rt,
		Hash:                rt.TokenHash,
		ApprovedToken:       rt.ApprovedToken,
		RegistrationKeyHash: rt.RegistrationKeyHash,
	}, true)
	if err == nil {
		s.runtimeCacheEpoch.Add(1)
	}
	return err
}

func (s *Store) DeleteDiagnosisRuntime(id string) error {
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte("runtime:" + id))
	})
	if err == nil {
		s.runtimeCacheEpoch.Add(1)
	}
	return err
}

// GetSchedulerEpoch returns the persisted monotonic HA scheduler fencing epoch.
func (s *Store) GetSchedulerEpoch() (uint64, error) {
	var epoch uint64
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte("scheduler_epoch"))
		if raw == nil {
			return nil
		}
		return json.Unmarshal(raw, &epoch)
	})
	return epoch, err
}

// AdvanceSchedulerEpoch atomically increments the persisted scheduler fencing epoch
// so that it is strictly greater than both the stored value and minEpoch.
func (s *Store) AdvanceSchedulerEpoch(minEpoch uint64) (uint64, error) {
	var next uint64
	err := s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if err != nil {
			return err
		}
		var cur uint64
		if raw := b.Get([]byte("scheduler_epoch")); raw != nil {
			if err := json.Unmarshal(raw, &cur); err != nil {
				return err
			}
		}
		if minEpoch > cur {
			cur = minEpoch
		}
		next = cur + 1
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		return b.Put([]byte("scheduler_epoch"), data)
	})
	return next, err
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
