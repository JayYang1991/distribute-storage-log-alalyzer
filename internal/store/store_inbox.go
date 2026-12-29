package store

import (
	"encoding/json"
	"errors"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var (
	ErrInboxNotFound          = errors.New("inbox item not found")
	diagnosisInboxBucket      = []byte("diagnosis_inbox_v1")
	diagnosisInboxPrefsBucket = []byte("diagnosis_inbox_prefs_v1")
)

const maxInboxItemsPerUser = 500

func inboxItemKey(username, id string) []byte {
	return []byte(username + "\x00" + id)
}

func (s *Store) AddInboxItem(item model.InboxItem) error {
	if item.ID == "" || item.Recipient == "" {
		return errors.New("inbox item id and recipient are required")
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisInboxBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if err := b.Put(inboxItemKey(item.Recipient, item.ID), data); err != nil {
			return err
		}
		// Prune oldest items for this recipient if exceeding cap (archived/read first).
		type entry struct {
			key      []byte
			archived bool
			read     bool
			ts       time.Time
		}
		prefix := item.Recipient + "\x00"
		var items []entry
		c := b.Cursor()
		for k, v := c.Seek([]byte(prefix)); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == prefix; k, v = c.Next() {
			var it model.InboxItem
			if err := json.Unmarshal(v, &it); err == nil {
				cp := make([]byte, len(k))
				copy(cp, k)
				items = append(items, entry{key: cp, archived: it.Archived, read: it.Read, ts: it.CreatedAt})
			}
		}
		if len(items) > maxInboxItemsPerUser {
			sort.Slice(items, func(i, j int) bool {
				if items[i].archived != items[j].archived {
					return items[i].archived // archived pruned first
				}
				if items[i].read != items[j].read {
					return items[i].read // read pruned before unread
				}
				return items[i].ts.Before(items[j].ts) // oldest pruned first
			})
			excess := len(items) - maxInboxItemsPerUser
			for i := 0; i < excess; i++ {
				_ = b.Delete(items[i].key)
			}
		}
		return nil
	})
}

func (s *Store) ListInboxItems(username, filter string, limit int) ([]model.InboxItem, error) {
	if limit <= 0 {
		limit = 100
	} else if limit > maxInboxItemsPerUser {
		limit = maxInboxItemsPerUser
	}
	out := []model.InboxItem{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return nil
		}
		prefix := username + "\x00"
		c := b.Cursor()
		for k, v := c.Seek([]byte(prefix)); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == prefix; k, v = c.Next() {
			var it model.InboxItem
			if err := json.Unmarshal(v, &it); err != nil {
				return err
			}
			switch filter {
			case "unread":
				if it.Archived || it.Read {
					continue
				}
			case "attention":
				if it.Archived {
					continue
				}
				if it.Kind != "task_blocked" && it.Kind != "task_failed" && it.Kind != "autopilot_failed" && it.Kind != "mention" {
					continue
				}
			case "archived":
				if !it.Archived {
					continue
				}
			default: // "all"
				if it.Archived {
					continue
				}
			}
			out = append(out, it)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) GetInboxSummary(username string) (unread int, attention int, err error) {
	err = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return nil
		}
		prefix := username + "\x00"
		c := b.Cursor()
		for k, v := c.Seek([]byte(prefix)); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == prefix; k, v = c.Next() {
			var it model.InboxItem
			if err := json.Unmarshal(v, &it); err != nil {
				return err
			}
			if it.Archived {
				continue
			}
			if !it.Read {
				unread++
				if it.Kind == "task_blocked" || it.Kind == "task_failed" || it.Kind == "autopilot_failed" || it.Kind == "mention" {
					attention++
				}
			}
		}
		return nil
	})
	return unread, attention, err
}

func (s *Store) MarkInboxRead(username, id string, read bool) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return ErrInboxNotFound
		}
		key := inboxItemKey(username, id)
		v := b.Get(key)
		if v == nil {
			return ErrInboxNotFound
		}
		var it model.InboxItem
		if err := json.Unmarshal(v, &it); err != nil {
			return err
		}
		it.Read = read
		if read {
			it.ReadAt = time.Now().UTC()
		} else {
			it.ReadAt = time.Time{}
		}
		data, err := json.Marshal(it)
		if err != nil {
			return err
		}
		return b.Put(key, data)
	})
}

func (s *Store) MarkAllInboxRead(username string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return nil
		}
		now := time.Now().UTC()
		prefix := username + "\x00"
		c := b.Cursor()
		var updates []struct {
			key  []byte
			data []byte
		}
		for k, v := c.Seek([]byte(prefix)); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == prefix; k, v = c.Next() {
			var it model.InboxItem
			if err := json.Unmarshal(v, &it); err != nil {
				return err
			}
			if it.Archived || it.Read {
				continue
			}
			it.Read = true
			it.ReadAt = now
			data, err := json.Marshal(it)
			if err != nil {
				return err
			}
			cp := make([]byte, len(k))
			copy(cp, k)
			updates = append(updates, struct {
				key  []byte
				data []byte
			}{key: cp, data: data})
		}
		for _, u := range updates {
			if err := b.Put(u.key, u.data); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ArchiveInboxItem(username, id string, archived bool) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return ErrInboxNotFound
		}
		key := inboxItemKey(username, id)
		v := b.Get(key)
		if v == nil {
			return ErrInboxNotFound
		}
		var it model.InboxItem
		if err := json.Unmarshal(v, &it); err != nil {
			return err
		}
		it.Archived = archived
		if archived && !it.Read {
			it.Read = true
			it.ReadAt = time.Now().UTC()
		}
		data, err := json.Marshal(it)
		if err != nil {
			return err
		}
		return b.Put(key, data)
	})
}

func (s *Store) DeleteInboxItem(username, id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxBucket)
		if b == nil {
			return ErrInboxNotFound
		}
		key := inboxItemKey(username, id)
		if b.Get(key) == nil {
			return ErrInboxNotFound
		}
		return b.Delete(key)
	})
}

func (s *Store) GetInboxPreferences(username string) (model.InboxPreferences, error) {
	prefs := model.InboxPreferences{Username: username}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxPrefsBucket)
		if b == nil {
			return nil
		}
		v := b.Get([]byte(username))
		if v == nil {
			return nil
		}
		return json.Unmarshal(v, &prefs)
	})
	if prefs.Username == "" {
		prefs.Username = username
	}
	return prefs, err
}

func (s *Store) SaveInboxPreferences(prefs model.InboxPreferences) error {
	if prefs.Username == "" {
		return errors.New("username is required")
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisInboxPrefsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(prefs)
		if err != nil {
			return err
		}
		return b.Put([]byte(prefs.Username), data)
	})
}

// ListInboxPreferences returns all persisted user inbox preferences ordered by username.
func (s *Store) ListInboxPreferences() ([]model.InboxPreferences, error) {
	items := []model.InboxPreferences{}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(diagnosisInboxPrefsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var prefs model.InboxPreferences
			if err := json.Unmarshal(v, &prefs); err != nil {
				return err
			}
			if prefs.Username == "" {
				prefs.Username = string(k)
			}
			items = append(items, prefs)
			return nil
		})
	})
	return items, err
}
