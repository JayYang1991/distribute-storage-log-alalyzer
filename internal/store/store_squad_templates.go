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

var squadTemplatesBucket = []byte("squad_templates_v1")

// SaveSquadTemplate persists or updates a reusable squad acceptance plan template.
func (s *Store) SaveSquadTemplate(tpl model.SquadPlanTemplate) error {
	tpl.Key = strings.TrimSpace(tpl.Key)
	if tpl.Key == "" {
		return errors.New("squad template key is required")
	}
	if len(tpl.Criteria) == 0 {
		return errors.New("squad template criteria cannot be empty")
	}
	if tpl.UpdatedAt == "" {
		tpl.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(squadTemplatesBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(tpl)
		if err != nil {
			return err
		}
		return b.Put([]byte(tpl.Key), data)
	})
}

// GetSquadTemplate returns a cached squad plan template by key, or nil if absent.
func (s *Store) GetSquadTemplate(key string) (*model.SquadPlanTemplate, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, nil
	}
	var out *model.SquadPlanTemplate
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(squadTemplatesBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte(key))
		if raw == nil {
			return nil
		}
		var tpl model.SquadPlanTemplate
		if err := json.Unmarshal(raw, &tpl); err != nil {
			return err
		}
		out = &tpl
		return nil
	})
	return out, err
}

// ListSquadTemplates returns all saved squad plan templates sorted by key.
func (s *Store) ListSquadTemplates() ([]model.SquadPlanTemplate, error) {
	items := []model.SquadPlanTemplate{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(squadTemplatesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var tpl model.SquadPlanTemplate
			if err := json.Unmarshal(v, &tpl); err != nil {
				return err
			}
			items = append(items, tpl)
			return nil
		})
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Key < items[j].Key })
	return items, err
}

// DeleteSquadTemplate removes a cached squad plan template by key.
func (s *Store) DeleteSquadTemplate(key string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(squadTemplatesBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(strings.TrimSpace(key)))
	})
}
