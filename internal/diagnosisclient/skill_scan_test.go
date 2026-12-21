package diagnosisclient

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestScanAndLoadLocalRuntimeSkills(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "ceph-osd")
	refDir := filepath.Join(skillDir, "references")
	if err := os.MkdirAll(refDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: ceph-osd\ndescription: \"OSD checks\"\ntags: [\"storage\"]\n---\n\n# OSD\nCheck slow ops.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(refDir, "checklist.md"), []byte("item 1"), 0600); err != nil {
		t.Fatal(err)
	}

	// Add an invalid-ID dir and a symlinked dir (should be ignored on scan).
	_ = os.MkdirAll(filepath.Join(root, "Invalid_Name"), 0700)
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		_ = os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("secret"), 0600)
		_ = os.Symlink(outside, filepath.Join(root, "sym-escape"))
	}

	found1 := ScanLocalRuntimeSkills(root)
	found2 := ScanLocalRuntimeSkills(root)
	if len(found1) != 1 || found1[0].ID != "ceph-osd" || found1[0].FileCount != 2 || found1[0].Description != "OSD checks" {
		t.Fatalf("unexpected scan result: %+v", found1)
	}
	if found1[0].ContentSHA256 == "" || found1[0].ContentSHA256 != found2[0].ContentSHA256 {
		t.Fatalf("expected deterministic non-empty sha256, got %q vs %q", found1[0].ContentSHA256, found2[0].ContentSHA256)
	}

	// Load from allowed root succeeds.
	sk, err := LoadLocalRuntimeSkill([]string{root}, root, "ceph-osd")
	if err != nil {
		t.Fatal(err)
	}
	if sk.ContentSHA256 != found1[0].ContentSHA256 || sk.Files["references/checklist.md"] != "item 1" || sk.Source == nil || sk.Source.Kind != "runtime" {
		t.Fatalf("unexpected loaded skill: %+v", sk)
	}

	// Load from disallowed root must fail.
	if _, err := LoadLocalRuntimeSkill([]string{root}, t.TempDir(), "ceph-osd"); err == nil {
		t.Fatal("expected disallowed root to be rejected")
	}
}
