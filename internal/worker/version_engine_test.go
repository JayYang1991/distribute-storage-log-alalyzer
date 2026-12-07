package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestMatchVersionFilePattern(t *testing.T) {
	cases := []struct {
		relPath string
		pattern string
		want    bool
	}{
		{"var/log/ceph/ceph-osd.0.log", "*ceph-osd*.log", true},
		{"var/log/ceph/ceph-osd.0.log", "**/ceph-osd*.log", true},
		{"etc/version.txt", "**/version*,*release*", true},
		{"cluster/release_info.txt", "**/version*,*release*", true},
		{"var/log/messages", "regex:.*messages$", true},
		{"var/log/messages", "*.json", false},
		{"var/log/messages", "", false},
	}
	for _, tc := range cases {
		if got := MatchVersionFilePattern(tc.relPath, tc.pattern); got != tc.want {
			t.Errorf("MatchVersionFilePattern(%q, %q) = %v, want %v", tc.relPath, tc.pattern, got, tc.want)
		}
	}
}

func TestValidateVersionRule(t *testing.T) {
	if err := ValidateVersionRule(&model.SoftwareVersionRule{}); err == nil {
		t.Fatal("expected error for empty rule")
	}
	if err := ValidateVersionRule(&model.SoftwareVersionRule{
		Name:         "bad-regex",
		FilePattern:  "*.log",
		ParserMode:   "regex",
		RegexPattern: "[unclosed",
	}); err == nil {
		t.Fatal("expected error for invalid regex")
	}
	if err := ValidateVersionRule(&model.SoftwareVersionRule{
		Name:          "unsafe-script",
		FilePattern:   "*.log",
		ParserMode:    "script",
		ScriptContent: "rm -rf /",
	}); err == nil {
		t.Fatal("expected error for unsafe script")
	}
	if err := ValidateVersionRule(&model.SoftwareVersionRule{
		Name:         "missing-service",
		FilePattern:  "*.log",
		ParserMode:   "regex",
		RegexPattern: `version ([0-9]+)`,
	}); err == nil {
		t.Fatal("expected error for empty service name")
	}
	if err := ValidateVersionRule(&model.SoftwareVersionRule{
		Name:         "valid-regex",
		Software:     "Ceph",
		FilePattern:  "*ceph*.log",
		ParserMode:   "regex",
		RegexPattern: `ceph version ([0-9]+\.[0-9]+\.[0-9]+)`,
	}); err != nil {
		t.Fatalf("unexpected error for valid regex rule: %v", err)
	}
	if err := ValidateVersionRule(&model.SoftwareVersionRule{
		Name:          "valid-script",
		Software:      "MyStor",
		FilePattern:   "version.txt",
		ParserMode:    "script",
		Interpreter:   "/bin/bash",
		ScriptContent: `head -n 1 "$1"`,
	}); err != nil {
		t.Fatalf("unexpected error for valid script rule: %v", err)
	}
}

func TestIdentifyArchiveVersions_RegexAndScript(t *testing.T) {
	dir := t.TempDir()
	cephDir := filepath.Join(dir, "var", "log", "ceph")
	if err := os.MkdirAll(cephDir, 0755); err != nil {
		t.Fatal(err)
	}
	osdLog := filepath.Join(cephDir, "ceph-osd.0.log")
	if err := os.WriteFile(osdLog, []byte("2026-10-12 09:00:01 ceph version 18.2.2 (reef)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	verFile := filepath.Join(dir, "version.txt")
	if err := os.WriteFile(verFile, []byte("BuildVersion: 5.4.1-hotfix2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	files := []*model.LogFileItem{
		{RelativePath: "var/log/ceph", IsDirectory: true},
		{RelativePath: "var/log/ceph/ceph-osd.0.log", IsDirectory: false},
		{RelativePath: "version.txt", IsDirectory: false},
	}

	rules := []*model.SoftwareVersionRule{
		{
			ID:           "r_low",
			Name:         "Ceph Regex",
			Software:     "Ceph",
			FilePattern:  "*ceph-osd*.log",
			ParserMode:   "regex",
			RegexPattern: `ceph version ([0-9]+\.[0-9]+\.[0-9]+)`,
			Priority:     100,
			Enabled:      true,
		},
		{
			ID:            "r_high",
			Name:          "Product Script",
			Software:      "MyStor",
			FilePattern:   "version.txt",
			ParserMode:    "script",
			Interpreter:   "/bin/bash",
			ScriptContent: `sed -n 's/^BuildVersion:[[:space:]]*//p' "$1" | head -n 1`,
			Priority:      200,
			Enabled:       true,
		},
		{
			ID:           "r_disabled",
			Name:         "Disabled Rule",
			Software:     "Other",
			FilePattern:  "version.txt",
			ParserMode:   "regex",
			RegexPattern: `BuildVersion:\s*(\S+)`,
			Priority:     999,
			Enabled:      false,
		},
	}

	primary, detected := IdentifyArchiveVersions(context.Background(), dir, files, rules)
	if primary != "MyStor 5.4.1-hotfix2" {
		t.Fatalf("primary version = %q, want %q", primary, "MyStor 5.4.1-hotfix2")
	}
	if len(detected) != 2 {
		t.Fatalf("detected count = %d, want 2: %+v", len(detected), detected)
	}
	if detected[0].RuleID != "r_high" || detected[1].RuleID != "r_low" {
		t.Fatalf("unexpected priority order: %+v", detected)
	}
	if detected[1].Version != "Ceph 18.2.2" {
		t.Fatalf("detected[1].Version = %q, want %q", detected[1].Version, "Ceph 18.2.2")
	}

	// Service-scoped detection only runs rules matching the archive's service name (case-insensitive)
	cephVer, cephDetected := IdentifyArchiveVersionsForService(context.Background(), dir, files, rules, "ceph")
	if cephVer != "Ceph 18.2.2" || len(cephDetected) != 1 || cephDetected[0].RuleID != "r_low" {
		t.Fatalf("IdentifyArchiveVersionsForService(ceph) = (%q, %+v), want Ceph 18.2.2 only", cephVer, cephDetected)
	}
	if noneVer, noneDetected := IdentifyArchiveVersionsForService(context.Background(), dir, files, rules, "Generic"); noneVer != "" || len(noneDetected) != 0 {
		t.Fatalf("IdentifyArchiveVersionsForService(Generic) = (%q, %+v), want empty", noneVer, noneDetected)
	}
}

func TestTestVersionRule(t *testing.T) {
	rule := &model.SoftwareVersionRule{
		Name:         "test-regex",
		Software:     "Ceph",
		FilePattern:  "**/ceph-*.log",
		ParserMode:   "regex",
		RegexPattern: `ceph version ([0-9]+\.[0-9]+\.[0-9]+)`,
		Enabled:      true,
	}
	matched, ver, err := TestVersionRule(context.Background(), rule, "var/log/ceph/ceph-mon.log", "starting ceph version 19.2.0 squid")
	if err != nil {
		t.Fatalf("TestVersionRule error: %v", err)
	}
	if !matched || ver != "Ceph 19.2.0" {
		t.Fatalf("got matched=%v ver=%q, want matched=true ver='Ceph 19.2.0'", matched, ver)
	}
}

func TestHandleAnalyzeTask_SkipVersionDetect(t *testing.T) {
	tempWorkerDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = tempWorkerDir
	agent := NewAgent(cfg)

	archiveName := "skip-ver-test.tar.gz"
	localArchivePath := filepath.Join(tempWorkerDir, "users", "admin", "archives", archiveName)
	createTestTarGz(t, localArchivePath, "version.txt", []byte("version=3.1.4\n"))

	markerPath := filepath.Join(t.TempDir(), "worker_version_script.flag")
	reqBody := AnalyzeTaskRequest{
		ArchiveID:         "arc_skip_ver_1",
		UserID:            "usr_admin",
		Username:          "admin",
		Filename:          archiveName,
		ArchivePath:       localArchivePath,
		ExtractDir:        filepath.Join(tempWorkerDir, "users", "admin", "extracted", "arc_skip_ver_1"),
		SkipVersionDetect: true,
		VersionRules: []*model.SoftwareVersionRule{
			{
				ID:            "vr_worker_skip",
				Name:          "Should Skip",
				Software:      "StorX",
				FilePattern:   "version.txt",
				ParserMode:    "script",
				Interpreter:   "/bin/bash",
				ScriptContent: fmt.Sprintf("touch %q\necho 3.1.4", markerPath),
				Priority:      100,
				Enabled:       true,
			},
		},
	}
	bodyData, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/worker/tasks/analyze", bytes.NewReader(bodyData))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	w := httptest.NewRecorder()
	agent.handleAnalyzeTask(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handleAnalyzeTask status = %d, body = %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected version script NOT to run when SkipVersionDetect=true, stat err=%v", err)
	}
	var res struct {
		SoftwareVersion string `json:"software_version"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if res.SoftwareVersion != "" {
		t.Fatalf("expected empty software_version when skipped, got %q", res.SoftwareVersion)
	}
}

func TestIdentifyArchiveVersions_ReverseMatchAndMultiFileFirstMatch(t *testing.T) {
	dir := t.TempDir()
	rule := &model.SoftwareVersionRule{
		ID:           "r_ceph_rev",
		Name:         "Ceph Reverse Regex",
		Software:     "Ceph",
		FilePattern:  "*ceph-osd*.log",
		ParserMode:   "regex",
		RegexPattern: `ceph version ([0-9]+\.[0-9]+\.[0-9]+)`,
		Priority:     100,
		Enabled:      true,
	}

	// 1. Large file (> 256 KB) with old version at head and new version at tail -> must pick tail version.
	padding := strings.Repeat("2026-10-12 09:00:00 INFO filler line for padding\n", 6500) // ~318 KB
	largeLog := filepath.Join(dir, "ceph-osd.large.log")
	largeContent := "2026-10-12 08:00:00 ceph version 17.2.0\n" + padding + "2026-10-12 10:00:00 ceph version 18.2.5\n"
	if err := os.WriteFile(largeLog, []byte(largeContent), 0644); err != nil {
		t.Fatal(err)
	}
	verLarge, _ := IdentifyArchiveVersionsForService(context.Background(), dir, []*model.LogFileItem{
		{RelativePath: "ceph-osd.large.log"},
	}, []*model.SoftwareVersionRule{rule}, "Ceph")
	if verLarge != "Ceph 18.2.5" {
		t.Fatalf("expected tail version Ceph 18.2.5, got %q", verLarge)
	}

	// 2. Large file (> 256 KB) with version only at head -> backward chunk scan must still find it.
	headOnlyLog := filepath.Join(dir, "ceph-osd.head.log")
	if err := os.WriteFile(headOnlyLog, []byte("2026-10-12 08:00:00 ceph version 17.2.9\n"+padding), 0644); err != nil {
		t.Fatal(err)
	}
	verHead, _ := IdentifyArchiveVersionsForService(context.Background(), dir, []*model.LogFileItem{
		{RelativePath: "ceph-osd.head.log"},
	}, []*model.SoftwareVersionRule{rule}, "Ceph")
	if verHead != "Ceph 17.2.9" {
		t.Fatalf("expected head-only version Ceph 17.2.9 via backward scan, got %q", verHead)
	}

	// 3. Multiple matching log files (> 5): first 6 have no version, 7th matches (with 2 versions -> picks last), 8th is skipped.
	var multiFiles []*model.LogFileItem
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("ceph-osd.%d.log", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("no version here\n"), 0644); err != nil {
			t.Fatal(err)
		}
		multiFiles = append(multiFiles, &model.LogFileItem{RelativePath: name})
	}
	if err := os.WriteFile(filepath.Join(dir, "ceph-osd.6.log"), []byte("ceph version 18.2.1\nceph version 18.2.6\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ceph-osd.7.log"), []byte("ceph version 19.0.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	multiFiles = append(multiFiles,
		&model.LogFileItem{RelativePath: "ceph-osd.6.log"},
		&model.LogFileItem{RelativePath: "ceph-osd.7.log"},
	)
	verMulti, detectedMulti := IdentifyArchiveVersionsForService(context.Background(), dir, multiFiles, []*model.SoftwareVersionRule{rule}, "Ceph")
	if verMulti != "Ceph 18.2.6" || len(detectedMulti) != 1 || detectedMulti[0].File != "ceph-osd.6.log" {
		t.Fatalf("expected Ceph 18.2.6 from ceph-osd.6.log only, got (%q, %+v)", verMulti, detectedMulti)
	}
}
