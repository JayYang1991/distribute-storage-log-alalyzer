package store

import (
	"encoding/json"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func newSkillTestStore(t *testing.T) *Store {
	t.Helper()
	cfg := &config.Config{DataDir: t.TempDir()}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"
	s, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStoreDiagnosisSkillsBucketCRUDRevisionsAndTelemetry(t *testing.T) {
	s := newSkillTestStore(t)

	// 1. Create via dedicated bucket API
	created, err := s.UpsertDiagnosisSkill(model.DiagnosisSkill{
		ID:            "ceph-osd",
		Name:          "Ceph OSD",
		Description:   "OSD diagnostics",
		Content:       "Step 1: check slow ops",
		Files:         map[string]string{"references/osd.md": "ref v1"},
		Components:    []string{"osd"},
		Tags:          []string{"storage"},
		Compatibility: "all",
	}, "admin", "initial create")
	if err != nil {
		t.Fatal(err)
	}
	if created.Version != 1 || created.ContentSHA256 == "" || created.Status != "published" {
		t.Fatalf("unexpected created skill metadata: %+v", created)
	}

	// 2. Idempotent save with identical content preserves version
	same, err := s.UpsertDiagnosisSkill(model.DiagnosisSkill{
		ID:            "ceph-osd",
		Name:          "Ceph OSD",
		Description:   "OSD diagnostics",
		Content:       "Step 1: check slow ops",
		Files:         map[string]string{"references/osd.md": "ref v1"},
		Components:    []string{"osd"},
		Tags:          []string{"storage"},
		Compatibility: "all",
	}, "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	if same.Version != 1 {
		t.Fatalf("expected identical save to keep v1, got v%d", same.Version)
	}

	// 3. Update bumps version and records revision history
	updated, err := s.UpsertDiagnosisSkill(model.DiagnosisSkill{
		ID:          "ceph-osd",
		Name:        "Ceph OSD v2",
		Description: "OSD diagnostics updated",
		Content:     "Step 1: check slow ops and bluestore",
		Files:       map[string]string{"references/osd.md": "ref v2"},
	}, "alice", "add bluestore")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || updated.ContentSHA256 == created.ContentSHA256 {
		t.Fatalf("expected bumped v2 with new hash, got %+v", updated)
	}

	revs, err := s.ListSkillRevisions("ceph-osd")
	if err != nil || len(revs) != 2 || revs[0].Version != 2 || revs[1].Version != 1 {
		t.Fatalf("expected revisions [v2, v1], got %+v err=%v", revs, err)
	}

	// 4. Rollback creates monotonically increasing v3 with v1 content
	rolled, err := s.RollbackDiagnosisSkill("ceph-osd", 1, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Version != 3 || rolled.Content != "Step 1: check slow ops" || rolled.Files["references/osd.md"] != "ref v1" {
		t.Fatalf("rollback mismatch: %+v", rolled)
	}

	// 5. GetDiagnosisConfig hydrates from dedicated bucket even though config blob omits skills
	cfg, err := s.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Skills) != 1 || cfg.Skills[0].ID != "ceph-osd" || cfg.Skills[0].Version != 3 {
		t.Fatalf("expected config hydrated with ceph-osd v3, got %+v", cfg.Skills)
	}

	// 6. SaveDiagnosisConfig persists skills into bucket and keeps config blob empty of skills
	cfg.Skills[0].Content = "via config sync"
	if err := s.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	err = s.view(func(tx *bolt.Tx) error {
		raw := tx.Bucket(diagnosisSettingsBucket).Get([]byte("config"))
		var storedCfg model.DiagnosisConfig
		if e := json.Unmarshal(raw, &storedCfg); e != nil {
			return e
		}
		if len(storedCfg.Skills) != 0 {
			t.Fatalf("expected config blob to omit Skills after decoupling, found %d", len(storedCfg.Skills))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 7. Deleting last skill keeps bucket empty and prevents legacy fallback
	if err := s.DeleteDiagnosisSkill("ceph-osd"); err != nil {
		t.Fatal(err)
	}
	afterDel, err := s.GetDiagnosisConfig()
	if err != nil || len(afterDel.Skills) != 0 {
		t.Fatalf("expected empty skills after delete, got %+v err=%v", afterDel.Skills, err)
	}

	// 8. Telemetry recording
	if err := s.RecordSkillTelemetry("ceph-osd", 2, 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	tel, err := s.ListSkillTelemetry()
	if err != nil {
		t.Fatal(err)
	}
	if tel["ceph-osd"].InjectedCount != 2 || tel["ceph-osd"].ActivatedCount != 1 || tel["ceph-osd"].SuccessCount != 1 {
		t.Fatalf("unexpected telemetry: %+v", tel["ceph-osd"])
	}
}

func TestStoreLegacySkillsMigration(t *testing.T) {
	s := newSkillTestStore(t)

	// Seed a legacy config JSON directly inside diagnosis_settings_v1 without creating diagnosis_skills_v1.
	legacy := model.DiagnosisConfig{
		Revision: 1,
		Skills: []model.DiagnosisSkill{
			{ID: "legacy-skill", Name: "Legacy", Content: "old body"},
		},
	}
	raw, _ := json.Marshal(legacy)
	if err := s.update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucketIfNotExists(diagnosisSettingsBucket)
		if e != nil {
			return e
		}
		return b.Put([]byte("config"), raw)
	}); err != nil {
		t.Fatal(err)
	}

	// Read path falls back seamlessly
	got, err := s.GetDiagnosisConfig()
	if err != nil || len(got.Skills) != 1 || got.Skills[0].ID != "legacy-skill" {
		t.Fatalf("legacy fallback failed: %+v err=%v", got.Skills, err)
	}

	// First write migrates legacy skills into dedicated bucket and strips config blob
	if _, err := s.UpsertDiagnosisSkill(model.DiagnosisSkill{ID: "new-skill", Name: "New", Content: "new body"}, "admin", "add"); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListDiagnosisSkills()
	if err != nil || len(list) != 2 {
		t.Fatalf("expected both migrated and new skills, got %+v err=%v", list, err)
	}
}
