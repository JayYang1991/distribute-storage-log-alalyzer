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

var (
	ErrAutopilotNotFound         = errors.New("autopilot not found")
	diagnosisAutopilotsBucket    = []byte("diagnosis_autopilots_v1")
	diagnosisAutopilotRunsBucket = []byte("diagnosis_autopilot_runs_v1")
)

const (
	maxAutopilots          = 256
	maxAutopilotRunsPerDef = 100
)

func (s *Store) ListAutopilots() ([]model.Autopilot, error) {
	out := []model.Autopilot{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var ap model.Autopilot
			if err := json.Unmarshal(v, &ap); err != nil {
				return err
			}
			out = append(out, ap)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) GetAutopilot(id string) (*model.Autopilot, error) {
	if id == "" {
		return nil, ErrAutopilotNotFound
	}
	var ap model.Autopilot
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotsBucket)
		if b == nil {
			return ErrAutopilotNotFound
		}
		v := b.Get([]byte(id))
		if v == nil {
			return ErrAutopilotNotFound
		}
		return json.Unmarshal(v, &ap)
	})
	if err != nil {
		return nil, err
	}
	return &ap, nil
}

func (s *Store) SaveAutopilot(ap model.Autopilot) error {
	if ap.ID == "" {
		return errors.New("autopilot id is required")
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisAutopilotsBucket)
		if err != nil {
			return err
		}
		exists := b.Get([]byte(ap.ID)) != nil
		if !exists {
			count := 0
			_ = b.ForEach(func(_, _ []byte) error {
				count++
				return nil
			})
			if count >= maxAutopilots {
				return fmt.Errorf("最多配置 %d 条自动化巡检任务", maxAutopilots)
			}
		}
		now := time.Now().UTC()
		if ap.CreatedAt.IsZero() {
			ap.CreatedAt = now
		}
		ap.UpdatedAt = now
		data, err := json.Marshal(ap)
		if err != nil {
			return err
		}
		return b.Put([]byte(ap.ID), data)
	})
}

func (s *Store) UpdateAutopilot(id string, mutate func(*model.Autopilot) error) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotsBucket)
		if b == nil {
			return ErrAutopilotNotFound
		}
		v := b.Get([]byte(id))
		if v == nil {
			return ErrAutopilotNotFound
		}
		var ap model.Autopilot
		if err := json.Unmarshal(v, &ap); err != nil {
			return err
		}
		if err := mutate(&ap); err != nil {
			return err
		}
		ap.UpdatedAt = time.Now().UTC()
		data, err := json.Marshal(ap)
		if err != nil {
			return err
		}
		return b.Put([]byte(ap.ID), data)
	})
}

func (s *Store) DeleteAutopilot(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotsBucket)
		if b == nil || b.Get([]byte(id)) == nil {
			return ErrAutopilotNotFound
		}
		if err := b.Delete([]byte(id)); err != nil {
			return err
		}
		// Clean up associated run history.
		if rb := tx.Bucket(diagnosisAutopilotRunsBucket); rb != nil {
			var toDelete [][]byte
			_ = rb.ForEach(func(k, v []byte) error {
				var run model.AutopilotRun
				if err := json.Unmarshal(v, &run); err == nil && run.AutopilotID == id {
					cp := make([]byte, len(k))
					copy(cp, k)
					toDelete = append(toDelete, cp)
				}
				return nil
			})
			for _, k := range toDelete {
				_ = rb.Delete(k)
			}
		}
		return nil
	})
}

func (s *Store) SaveAutopilotRun(run model.AutopilotRun) error {
	if run.ID == "" || run.AutopilotID == "" {
		return errors.New("autopilot run id and autopilot_id are required")
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisAutopilotRunsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(run)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(run.ID), data); err != nil {
			return err
		}
		// Prune runs beyond maxAutopilotRunsPerDef for this autopilot.
		type entry struct {
			key []byte
			ts  time.Time
			id  string
		}
		var entries []entry
		_ = b.ForEach(func(k, v []byte) error {
			var r model.AutopilotRun
			if err := json.Unmarshal(v, &r); err == nil && r.AutopilotID == run.AutopilotID {
				cp := make([]byte, len(k))
				copy(cp, k)
				entries = append(entries, entry{key: cp, ts: r.StartedAt, id: r.ID})
			}
			return nil
		})
		if len(entries) > maxAutopilotRunsPerDef {
			sort.Slice(entries, func(i, j int) bool {
				if !entries[i].ts.Equal(entries[j].ts) {
					return entries[i].ts.After(entries[j].ts)
				}
				return entries[i].id > entries[j].id
			})
			for _, old := range entries[maxAutopilotRunsPerDef:] {
				_ = b.Delete(old.key)
			}
		}
		return nil
	})
}

func (s *Store) ListAutopilotRuns(autopilotID string, limit int) ([]model.AutopilotRun, error) {
	if limit <= 0 || limit > maxAutopilotRunsPerDef {
		limit = 50
	}
	out := []model.AutopilotRun{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotRunsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var run model.AutopilotRun
			if err := json.Unmarshal(v, &run); err != nil {
				return err
			}
			if autopilotID != "" && run.AutopilotID != autopilotID {
				return nil
			}
			out = append(out, run)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// UpdateAutopilotRunByJobID locates the autopilot run linked to jobID and applies mutate.
// Returns the updated run (or nil if no matching run exists).
func (s *Store) UpdateAutopilotRunByJobID(jobID string, mutate func(*model.AutopilotRun)) (*model.AutopilotRun, error) {
	if jobID == "" {
		return nil, nil
	}
	var updated *model.AutopilotRun
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisAutopilotRunsBucket)
		if b == nil {
			return nil
		}
		var targetKey []byte
		var target model.AutopilotRun
		_ = b.ForEach(func(k, v []byte) error {
			if targetKey != nil {
				return nil
			}
			var r model.AutopilotRun
			if err := json.Unmarshal(v, &r); err == nil && r.JobID == jobID {
				cp := make([]byte, len(k))
				copy(cp, k)
				targetKey = cp
				target = r
			}
			return nil
		})
		if targetKey == nil {
			return nil
		}
		mutate(&target)
		data, err := json.Marshal(target)
		if err != nil {
			return err
		}
		if err := b.Put(targetKey, data); err != nil {
			return err
		}
		updated = &target
		return nil
	})
	return updated, err
}
