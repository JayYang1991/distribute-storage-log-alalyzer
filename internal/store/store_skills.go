package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var (
	diagnosisSkillsBucket         = []byte("diagnosis_skills_v1")
	diagnosisSkillRevisionsBucket = []byte("diagnosis_skill_revisions_v1")
	diagnosisSkillTelemetryBucket = []byte("diagnosis_skill_telemetry_v1")
)

const maxSkillRevisionsPerSkill = 50

func skillRevisionKey(skillID string, version int) []byte {
	return []byte(fmt.Sprintf("%s\x00%08d", skillID, version))
}

func skillRevisionPrefix(skillID string) []byte {
	return []byte(skillID + "\x00")
}

func normalizeSkillForSave(s model.DiagnosisSkill) model.DiagnosisSkill {
	s.Status = model.NormalizeSkillStatus(s.Status)
	s.Compatibility = model.NormalizeSkillCompatibility(s.Compatibility)
	if len(s.Files) == 0 {
		s.Files = nil
	}
	s.ContentSHA256 = model.ComputeSkillSHA256(s)
	return s
}

func putSkillWithRevision(skillsB, revB *bolt.Bucket, skill model.DiagnosisSkill, changedBy, changeNote string) (*model.DiagnosisSkill, error) {
	if err := model.ValidateSingleDiagnosisSkill(skill); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	next := normalizeSkillForSave(skill)
	var existing model.DiagnosisSkill
	hasExisting := false
	if raw := skillsB.Get([]byte(next.ID)); raw != nil {
		if err := json.Unmarshal(raw, &existing); err != nil {
			return nil, err
		}
		hasExisting = true
	}

	if hasExisting {
		if existing.ContentSHA256 == "" {
			existing.ContentSHA256 = model.ComputeSkillSHA256(existing)
		}
		if existing.ContentSHA256 == next.ContentSHA256 && changeNote == "" {
			// Preserve version/timestamp when content and metadata are identical.
			if existing.Version <= 0 {
				existing.Version = 1
			}
			// Preserve source metadata updates if caller explicitly provided one.
			if next.Source != nil {
				existing.Source = next.Source
				data, err := json.Marshal(existing)
				if err != nil {
					return nil, err
				}
				if err := skillsB.Put([]byte(existing.ID), data); err != nil {
					return nil, err
				}
			}
			res := existing
			return &res, nil
		}
		if existing.Version <= 0 {
			existing.Version = 1
		}
		next.Version = existing.Version + 1
		if next.Source == nil && existing.Source != nil {
			next.Source = existing.Source
		}
	} else {
		next.Version = 1
	}
	next.UpdatedAt = now
	if changedBy != "" {
		next.UpdatedBy = changedBy
	}

	data, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if err := skillsB.Put([]byte(next.ID), data); err != nil {
		return nil, err
	}

	if revB != nil {
		rev := model.SkillRevision{
			SkillID:       next.ID,
			Version:       next.Version,
			ContentSHA256: next.ContentSHA256,
			Skill:         next,
			ChangedBy:     changedBy,
			ChangeNote:    changeNote,
			CreatedAt:     now,
		}
		revData, err := json.Marshal(rev)
		if err != nil {
			return nil, err
		}
		if err := revB.Put(skillRevisionKey(next.ID, next.Version), revData); err != nil {
			return nil, err
		}
		pruneSkillRevisions(revB, next.ID, maxSkillRevisionsPerSkill)
	}

	return &next, nil
}

func pruneSkillRevisions(revB *bolt.Bucket, skillID string, keep int) {
	if revB == nil || keep <= 0 {
		return
	}
	prefix := skillRevisionPrefix(skillID)
	var keys [][]byte
	c := revB.Cursor()
	for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
		cp := make([]byte, len(k))
		copy(cp, k)
		keys = append(keys, cp)
	}
	if len(keys) <= keep {
		return
	}
	for _, k := range keys[:len(keys)-keep] {
		_ = revB.Delete(k)
	}
}

func listDiagnosisSkillsFromBucket(b *bolt.Bucket) ([]model.DiagnosisSkill, error) {
	skills := make([]model.DiagnosisSkill, 0)
	if b == nil {
		return skills, nil
	}
	err := b.ForEach(func(_, v []byte) error {
		var s model.DiagnosisSkill
		if err := json.Unmarshal(v, &s); err != nil {
			return err
		}
		if s.Version <= 0 {
			s.Version = 1
		}
		if s.ContentSHA256 == "" {
			s.ContentSHA256 = model.ComputeSkillSHA256(s)
		}
		skills = append(skills, s)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].ID < skills[j].ID })
	return skills, nil
}

// ListDiagnosisSkills returns all skills stored in the independent skills bucket, sorted by ID.
// If the bucket does not yet exist (unmigrated legacy DB), it falls back to legacy cfg.Skills.
func (s *Store) ListDiagnosisSkills() ([]model.DiagnosisSkill, error) {
	var skills []model.DiagnosisSkill
	err := s.view(func(tx *bolt.Tx) error {
		if sb := tx.Bucket(diagnosisSkillsBucket); sb != nil {
			var e error
			skills, e = listDiagnosisSkillsFromBucket(sb)
			return e
		}
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil || b.Get([]byte("config")) == nil {
			skills = []model.DiagnosisSkill{}
			return nil
		}
		var cfg model.DiagnosisConfig
		if err := json.Unmarshal(b.Get([]byte("config")), &cfg); err != nil {
			return err
		}
		skills = append([]model.DiagnosisSkill{}, cfg.Skills...)
		for i := range skills {
			if skills[i].Version <= 0 {
				skills[i].Version = 1
			}
			if skills[i].ContentSHA256 == "" {
				skills[i].ContentSHA256 = model.ComputeSkillSHA256(skills[i])
			}
		}
		sort.Slice(skills, func(i, j int) bool { return skills[i].ID < skills[j].ID })
		return nil
	})
	return skills, err
}

// GetDiagnosisSkill retrieves one skill by ID from the independent bucket (or legacy config fallback).
func (s *Store) GetDiagnosisSkill(id string) (*model.DiagnosisSkill, error) {
	var out *model.DiagnosisSkill
	err := s.view(func(tx *bolt.Tx) error {
		if sb := tx.Bucket(diagnosisSkillsBucket); sb != nil {
			raw := sb.Get([]byte(id))
			if raw == nil {
				return ErrDiagnosisNotFound
			}
			var sk model.DiagnosisSkill
			if err := json.Unmarshal(raw, &sk); err != nil {
				return err
			}
			if sk.Version <= 0 {
				sk.Version = 1
			}
			if sk.ContentSHA256 == "" {
				sk.ContentSHA256 = model.ComputeSkillSHA256(sk)
			}
			out = &sk
			return nil
		}
		b := tx.Bucket(diagnosisSettingsBucket)
		if b == nil || b.Get([]byte("config")) == nil {
			return ErrDiagnosisNotFound
		}
		var cfg model.DiagnosisConfig
		if err := json.Unmarshal(b.Get([]byte("config")), &cfg); err != nil {
			return err
		}
		for i := range cfg.Skills {
			if cfg.Skills[i].ID == id {
				sk := cfg.Skills[i]
				if sk.Version <= 0 {
					sk.Version = 1
				}
				if sk.ContentSHA256 == "" {
					sk.ContentSHA256 = model.ComputeSkillSHA256(sk)
				}
				out = &sk
				return nil
			}
		}
		return ErrDiagnosisNotFound
	})
	return out, err
}

// UpsertDiagnosisSkill creates or updates a skill in diagnosis_skills_v1 and records a revision.
func (s *Store) UpsertDiagnosisSkill(skill model.DiagnosisSkill, changedBy, changeNote string) (*model.DiagnosisSkill, error) {
	var saved *model.DiagnosisSkill
	err := s.update(func(tx *bolt.Tx) error {
		sb, err := tx.CreateBucketIfNotExists(diagnosisSkillsBucket)
		if err != nil {
			return err
		}
		rb, err := tx.CreateBucketIfNotExists(diagnosisSkillRevisionsBucket)
		if err != nil {
			return err
		}
		// Migrate legacy config skills if this is the first write to the dedicated bucket.
		if err := migrateLegacySkillsInTx(tx, sb, rb); err != nil {
			return err
		}
		saved, err = putSkillWithRevision(sb, rb, skill, changedBy, changeNote)
		return err
	})
	return saved, err
}

func migrateLegacySkillsInTx(tx *bolt.Tx, sb, rb *bolt.Bucket) error {
	settings := tx.Bucket(diagnosisSettingsBucket)
	if settings == nil {
		return nil
	}
	raw := settings.Get([]byte("config"))
	if raw == nil {
		return nil
	}
	var cfg model.DiagnosisConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	if len(cfg.Skills) == 0 {
		return nil
	}
	for _, sk := range cfg.Skills {
		if sb.Get([]byte(sk.ID)) == nil {
			if _, err := putSkillWithRevision(sb, rb, sk, "system-migration", "从 DiagnosisConfig 迁移至独立技能库"); err != nil {
				return err
			}
		}
	}
	cfg.Skills = nil
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return settings.Put([]byte("config"), data)
}

// DeleteDiagnosisSkill removes a skill from the independent skills bucket.
func (s *Store) DeleteDiagnosisSkill(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		sb, err := tx.CreateBucketIfNotExists(diagnosisSkillsBucket)
		if err != nil {
			return err
		}
		rb, err := tx.CreateBucketIfNotExists(diagnosisSkillRevisionsBucket)
		if err != nil {
			return err
		}
		if err := migrateLegacySkillsInTx(tx, sb, rb); err != nil {
			return err
		}
		if sb.Get([]byte(id)) == nil {
			return ErrDiagnosisNotFound
		}
		return sb.Delete([]byte(id))
	})
}

// ListSkillRevisions returns revisions for a skill sorted newest-first.
func (s *Store) ListSkillRevisions(id string) ([]model.SkillRevision, error) {
	revs := make([]model.SkillRevision, 0)
	err := s.view(func(tx *bolt.Tx) error {
		rb := tx.Bucket(diagnosisSkillRevisionsBucket)
		if rb == nil {
			return nil
		}
		prefix := skillRevisionPrefix(id)
		c := rb.Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var rev model.SkillRevision
			if err := json.Unmarshal(v, &rev); err != nil {
				return err
			}
			revs = append(revs, rev)
		}
		return nil
	})
	sort.Slice(revs, func(i, j int) bool { return revs[i].Version > revs[j].Version })
	return revs, err
}

// GetSkillRevision fetches a single historical revision by skill ID and version number.
func (s *Store) GetSkillRevision(id string, version int) (*model.SkillRevision, error) {
	var out *model.SkillRevision
	err := s.view(func(tx *bolt.Tx) error {
		rb := tx.Bucket(diagnosisSkillRevisionsBucket)
		if rb == nil {
			return ErrDiagnosisNotFound
		}
		raw := rb.Get(skillRevisionKey(id, version))
		if raw == nil {
			return ErrDiagnosisNotFound
		}
		var rev model.SkillRevision
		if err := json.Unmarshal(raw, &rev); err != nil {
			return err
		}
		out = &rev
		return nil
	})
	return out, err
}

// RollbackDiagnosisSkill restores a target revision as a new monotonically increasing version.
func (s *Store) RollbackDiagnosisSkill(id string, targetVersion int, changedBy string) (*model.DiagnosisSkill, error) {
	var saved *model.DiagnosisSkill
	err := s.update(func(tx *bolt.Tx) error {
		sb, err := tx.CreateBucketIfNotExists(diagnosisSkillsBucket)
		if err != nil {
			return err
		}
		rb, err := tx.CreateBucketIfNotExists(diagnosisSkillRevisionsBucket)
		if err != nil {
			return err
		}
		raw := rb.Get(skillRevisionKey(id, targetVersion))
		if raw == nil {
			return ErrDiagnosisNotFound
		}
		var rev model.SkillRevision
		if err := json.Unmarshal(raw, &rev); err != nil {
			return err
		}
		note := fmt.Sprintf("回滚至 v%d", targetVersion)
		saved, err = putSkillWithRevision(sb, rb, rev.Skill, changedBy, note)
		return err
	})
	return saved, err
}

// RecordSkillTelemetry atomically increments usage counters for a skill.
func (s *Store) RecordSkillTelemetry(skillID string, injectedDelta, activatedDelta, successDelta, failureDelta int64) error {
	if skillID == "" {
		return nil
	}
	return s.update(func(tx *bolt.Tx) error {
		tb, err := tx.CreateBucketIfNotExists(diagnosisSkillTelemetryBucket)
		if err != nil {
			return err
		}
		var t model.SkillTelemetry
		t.SkillID = skillID
		if raw := tb.Get([]byte(skillID)); raw != nil {
			_ = json.Unmarshal(raw, &t)
			t.SkillID = skillID
		}
		t.InjectedCount += injectedDelta
		t.ActivatedCount += activatedDelta
		t.SuccessCount += successDelta
		t.FailureCount += failureDelta
		if injectedDelta > 0 || activatedDelta > 0 || successDelta > 0 || failureDelta > 0 {
			t.LastUsedAt = time.Now().UTC()
		}
		data, err := json.Marshal(t)
		if err != nil {
			return err
		}
		return tb.Put([]byte(skillID), data)
	})
}

// ListSkillTelemetry returns telemetry counters indexed by skill ID.
func (s *Store) ListSkillTelemetry() (map[string]model.SkillTelemetry, error) {
	out := make(map[string]model.SkillTelemetry)
	err := s.view(func(tx *bolt.Tx) error {
		tb := tx.Bucket(diagnosisSkillTelemetryBucket)
		if tb == nil {
			return nil
		}
		return tb.ForEach(func(k, v []byte) error {
			var t model.SkillTelemetry
			if err := json.Unmarshal(v, &t); err != nil {
				return err
			}
			out[string(k)] = t
			return nil
		})
	})
	return out, err
}

// ListAllSkillRevisions returns all persisted skill revisions across all skills ordered by skill ID and version.
func (s *Store) ListAllSkillRevisions() ([]model.SkillRevision, error) {
	items := []model.SkillRevision{}
	err := s.view(func(tx *bolt.Tx) error {
		rb := tx.Bucket(diagnosisSkillRevisionsBucket)
		if rb == nil {
			return nil
		}
		return rb.ForEach(func(_, v []byte) error {
			var rev model.SkillRevision
			if err := json.Unmarshal(v, &rev); err != nil {
				return err
			}
			items = append(items, rev)
			return nil
		})
	})
	return items, err
}

// RestoreSkillRevisions persists backed-up skill revisions idempotently and prunes each skill to maxSkillRevisionsPerSkill.
func (s *Store) RestoreSkillRevisions(revs []model.SkillRevision) error {
	if len(revs) == 0 {
		return nil
	}
	return s.update(func(tx *bolt.Tx) error {
		rb, err := tx.CreateBucketIfNotExists(diagnosisSkillRevisionsBucket)
		if err != nil {
			return err
		}
		touched := make(map[string]struct{})
		for _, rev := range revs {
			if rev.SkillID == "" || rev.Version <= 0 {
				continue
			}
			data, err := json.Marshal(rev)
			if err != nil {
				return err
			}
			if err := rb.Put(skillRevisionKey(rev.SkillID, rev.Version), data); err != nil {
				return err
			}
			touched[rev.SkillID] = struct{}{}
		}
		for skillID := range touched {
			pruneSkillRevisions(rb, skillID, maxSkillRevisionsPerSkill)
		}
		return nil
	})
}
