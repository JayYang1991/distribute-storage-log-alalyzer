package store

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var chatPipelinesBucket = []byte("chat_pipelines_v1")

const chatPipelinesMaxEntries = 2000

// SaveChatPipeline persists a ChatPipelineRun record in bbolt.
func (s *Store) SaveChatPipeline(p *model.ChatPipelineRun) error {
	if p == nil || strings.TrimSpace(p.ID) == "" {
		return errors.New("chat pipeline id is required")
	}
	copyRec := *p
	if copyRec.Steps != nil {
		copyRec.Steps = append([]model.ChatPipelineStep(nil), p.Steps...)
	}
	if copyRec.ArchiveIDs != nil {
		copyRec.ArchiveIDs = append([]string(nil), p.ArchiveIDs...)
	}
	now := time.Now().UTC()
	if copyRec.CreatedAt.IsZero() {
		copyRec.CreatedAt = now
	}
	copyRec.UpdatedAt = now
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatPipelinesBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&copyRec)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(copyRec.ID), data); err != nil {
			return err
		}
		pruneBucketOldest(b, chatPipelinesMaxEntries)
		return nil
	})
}

// GetChatPipeline retrieves a ChatPipelineRun by ID.
func (s *Store) GetChatPipeline(id string) (*model.ChatPipelineRun, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var out *model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte(id))
		if raw == nil {
			return nil
		}
		var rec model.ChatPipelineRun
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// FindChatPipelineByIdempotencyKey looks up a pipeline run with the same owner and idempotency key.
func (s *Store) FindChatPipelineByIdempotencyKey(owner, key string) (*model.ChatPipelineRun, error) {
	owner = strings.TrimSpace(owner)
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, nil
	}
	var out *model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if rec.IdempotencyKey == key && (owner == "" || rec.Owner == owner) {
				cp := rec
				out = &cp
			}
			return nil
		})
	})
	return out, err
}

// ListChatPipelines returns chat pipeline runs sorted newest-first with optional filters.
func (s *Store) ListChatPipelines(owner, status string, limit int) ([]model.ChatPipelineRun, error) {
	owner = strings.TrimSpace(owner)
	status = strings.ToLower(strings.TrimSpace(status))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var list []model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if owner != "" && rec.Owner != owner {
				return nil
			}
			if status != "" && strings.ToLower(rec.Status) != status {
				return nil
			}
			list = append(list, rec)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

// IsChatPipelineTerminal reports whether a pipeline status is terminal.
func IsChatPipelineTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "succeeded", "failed", "cancelled", "timed_out":
		return true
	default:
		return false
	}
}

// ListActiveChatPipelines returns all non-terminal chat pipeline runs.
func (s *Store) ListActiveChatPipelines() ([]model.ChatPipelineRun, error) {
	var list []model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if !IsChatPipelineTerminal(rec.Status) {
				list = append(list, rec)
			}
			return nil
		})
	})
	return list, err
}

// FindChatPipelineByUploadAction finds the active pipeline waiting on a given bridge upload action_id.
func (s *Store) FindChatPipelineByUploadAction(actionID string) (*model.ChatPipelineRun, error) {
	actionID = strings.TrimSpace(actionID)
	if actionID == "" {
		return nil, nil
	}
	var out *model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if rec.UploadActionID == actionID && !IsChatPipelineTerminal(rec.Status) {
				cp := rec
				out = &cp
			}
			return nil
		})
	})
	return out, err
}

// FindChatPipelinesByArchive finds active pipelines associated with archiveID.
func (s *Store) FindChatPipelinesByArchive(archiveID string) ([]model.ChatPipelineRun, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, nil
	}
	var out []model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if IsChatPipelineTerminal(rec.Status) {
				return nil
			}
			for _, aid := range rec.ArchiveIDs {
				if aid == archiveID {
					out = append(out, rec)
					break
				}
			}
			return nil
		})
	})
	return out, err
}

// FindChatPipelinesByJob finds active pipelines associated with jobID.
func (s *Store) FindChatPipelinesByJob(jobID string) ([]model.ChatPipelineRun, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, nil
	}
	var out []model.ChatPipelineRun
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatPipelinesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatPipelineRun
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if rec.JobID == jobID && !IsChatPipelineTerminal(rec.Status) {
				out = append(out, rec)
			}
			return nil
		})
	})
	return out, err
}
