package store

import (
	"encoding/json"
	"errors"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
)

var ErrSandboxImageNotFound = errors.New("sandbox image not found")

// SaveSandboxImage persists or updates a SandboxImageRecord.
func (s *Store) SaveSandboxImage(rec *model.SandboxImageRecord) error {
	if rec == nil || rec.ID == "" {
		return errors.New("sandbox image id is required")
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return errors.New("sandbox_images bucket missing")
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		return b.Put([]byte(rec.ID), data)
	})
}

// GetSandboxImage loads a single SandboxImageRecord by ID.
func (s *Store) GetSandboxImage(id string) (*model.SandboxImageRecord, error) {
	var rec model.SandboxImageRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return ErrSandboxImageNotFound
		}
		raw := b.Get([]byte(id))
		if raw == nil {
			return ErrSandboxImageNotFound
		}
		return json.Unmarshal(raw, &rec)
	})
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListSandboxImages returns all uploaded sandbox images ordered newest first.
func (s *Store) ListSandboxImages() ([]*model.SandboxImageRecord, error) {
	items := []*model.SandboxImageRecord{}
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.SandboxImageRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			items = append(items, &rec)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].IsDefault != items[j].IsDefault {
			return items[i].IsDefault
		}
		return items[i].UploadedAt.After(items[j].UploadedAt)
	})
	return items, nil
}

// DeleteSandboxImage removes a sandbox image record by ID.
func (s *Store) DeleteSandboxImage(id string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return ErrSandboxImageNotFound
		}
		if b.Get([]byte(id)) == nil {
			return ErrSandboxImageNotFound
		}
		return b.Delete([]byte(id))
	})
}

// SetDefaultSandboxImage marks the specified image as default and clears IsDefault on others.
func (s *Store) SetDefaultSandboxImage(id string) (*model.SandboxImageRecord, error) {
	var target *model.SandboxImageRecord
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return ErrSandboxImageNotFound
		}
		if b.Get([]byte(id)) == nil {
			return ErrSandboxImageNotFound
		}
		return b.ForEach(func(k, v []byte) error {
			var rec model.SandboxImageRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			wantDefault := string(k) == id
			if rec.IsDefault != wantDefault {
				rec.IsDefault = wantDefault
				raw, err := json.Marshal(&rec)
				if err != nil {
					return err
				}
				if err := b.Put(k, raw); err != nil {
					return err
				}
			}
			if wantDefault {
				cp := rec
				target = &cp
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return target, nil
}

// GetDefaultSandboxImage returns the image marked as default, or nil if none exists.
func (s *Store) GetDefaultSandboxImage() (*model.SandboxImageRecord, error) {
	items, err := s.ListSandboxImages()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.IsDefault {
			return item, nil
		}
	}
	return nil, nil
}

// UpdateSandboxImageNodeStatus atomically updates the status of a single node for a sandbox image.
func (s *Store) UpdateSandboxImageNodeStatus(id, nodeID string, st model.SandboxImageNodeStatus) error {
	if st.UpdatedAt.IsZero() {
		st.UpdatedAt = time.Now().UTC()
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSandboxImages)
		if b == nil {
			return ErrSandboxImageNotFound
		}
		raw := b.Get([]byte(id))
		if raw == nil {
			return ErrSandboxImageNotFound
		}
		var rec model.SandboxImageRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.NodeStatuses == nil {
			rec.NodeStatuses = make(map[string]model.SandboxImageNodeStatus)
		}
		rec.NodeStatuses[nodeID] = st
		updated, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), updated)
	})
}
