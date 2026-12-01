package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/model"
)

func upgradePackageFixture(t *testing.T, s *Server, version string) string {
	t.Helper()
	file := filepath.Join(s.getPrimaryClientPackagesDir(), "agent-cli-linux-amd64.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	binary := []byte("binary " + version)
	h := sha256.Sum256(binary)
	manifest, _ := json.Marshal(clientupdate.Manifest{Version: version, OS: "linux", Arch: "amd64", BinarySHA256: hex.EncodeToString(h[:])})
	for name, data := range map[string][]byte{"agent-cli": binary, clientupdate.ManifestName: manifest} {
		if err = tw.WriteHeader(&tar.Header{Name: "agent-cli-linux-amd64/" + name, Size: int64(len(data)), Mode: 0700}); err != nil {
			t.Fatal(err)
		}
		tw.Write(data)
	}
	tw.Close()
	gz.Close()
	f.Close()
	return file
}
func TestClientUpgradeDispatchIsolationAndPersistence(t *testing.T) {
	s, _ := diagnosisServer(t)
	upgradePackageFixture(t, s, "v2")
	a := seedLegacyRuntime(t, s, "A")
	b := seedLegacyRuntime(t, s, "B")
	for _, rt := range []model.DiagnosisRuntime{a.Runtime, b.Runtime} {
		rt.Approved = true
		rt.AutoUpgrade = true
		rt.Platform = "linux/amd64"
		rt.ClientVersion = "v1"
		rt.LastSeen = time.Now().Add(-time.Hour)
		s.store.SaveDiagnosisRuntime(rt)
	}
	request := map[string]interface{}{"runtime_ids": []string{a.Runtime.ID}}
	if w := diagnosisRequest(s, "POST", "runtimes/upgrade", "invalid", request); w.Code == 200 {
		t.Fatal("unauthorized dispatch")
	}
	w := diagnosisRequest(s, "POST", "runtimes/upgrade", "admin-token", request)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	runtimes, _ := s.store.ListDiagnosisRuntimes()
	var upgraded model.DiagnosisRuntime
	for _, rt := range runtimes {
		if rt.ID == a.Runtime.ID {
			upgraded = rt
			if rt.Upgrade == nil || rt.Upgrade.Status != "queued" {
				t.Fatal(rt)
			}
		} else if rt.Upgrade != nil {
			t.Fatal("unselected runtime upgraded")
		}
	}
	first := upgraded.Upgrade.ID
	w = diagnosisRequest(s, "POST", "runtimes/upgrade", "admin-token", request)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	runtimes, _ = s.store.ListDiagnosisRuntimes()
	for _, rt := range runtimes {
		if rt.ID == a.Runtime.ID && rt.Upgrade.ID != first {
			t.Fatal("active instruction replaced")
		}
	}
	// Replacing the published package cannot alter an offline client's frozen bytes.
	upgradePackageFixture(t, s, "v3")
	path := "client/upgrade-package/" + first
	w = diagnosisRequest(s, "GET", path, a.Token, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	sum := sha256.Sum256(w.Body.Bytes())
	if hex.EncodeToString(sum[:]) != upgraded.Upgrade.Release.SHA256 {
		t.Fatal("package not frozen")
	}
	if w = diagnosisRequest(s, "GET", path, b.Token, nil); w.Code != 404 {
		t.Fatal("cross-runtime package access", w.Code)
	}
	w = diagnosisRequest(s, "GET", "runtimes", "admin-token", nil)
	var listed []model.DiagnosisRuntime
	json.Unmarshal(w.Body.Bytes(), &listed)
	for _, rt := range listed {
		if rt.LatestClientVersion != "v3" || !rt.UpgradeAvailable {
			t.Fatal("missing version mismatch", rt)
		}
	}
	// Legacy clients are visible but cannot be silently assigned unsupported upgrades.
	rt := b.Runtime
	rt.Approved = true
	rt.Platform = "linux/amd64"
	rt.ClientVersion = "v1"
	s.store.SaveDiagnosisRuntime(rt)
	w = diagnosisRequest(s, "POST", "runtimes/upgrade", "admin-token", map[string]interface{}{"all": true})
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	runtimes, _ = s.store.ListDiagnosisRuntimes()
	for _, rt := range runtimes {
		if rt.ID == b.Runtime.ID && rt.Upgrade != nil {
			t.Fatal("legacy client assigned upgrade")
		}
	}
}
func TestClientUpgradeReportTransitions(t *testing.T) {
	rt := model.DiagnosisRuntime{ClientVersion: "v1", Upgrade: &model.ClientUpgrade{ID: "one", Status: "queued", PreviousVersion: "v1", Release: model.ClientRelease{Version: "v2"}}}
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "other", Status: "failed"})
	if rt.Upgrade.Status != "queued" {
		t.Fatal("stale report accepted")
	}
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "succeeded"})
	if rt.Upgrade.Status != "queued" {
		t.Fatal("wrong version succeeded")
	}
	rt.ClientVersion = "v2"
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "verifying"})
	if rt.Upgrade.Status != "verifying" {
		t.Fatal(rt)
	}
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "installing"})
	if rt.Upgrade.Status != "verifying" {
		t.Fatal("state regressed")
	}
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "succeeded"})
	if rt.Upgrade.Status != "succeeded" {
		t.Fatal(rt)
	}
	rt.ClientVersion = "v1"
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "rolled_back", Message: "crashed"})
	if rt.Upgrade.Status != "rolled_back" {
		t.Fatal(rt)
	}
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "one", Status: "installing"})
	if rt.Upgrade.Status != "rolled_back" {
		t.Fatal("terminal result overwritten")
	}
}

func TestClientUpgradeRegistrationPersistsOutcomeAndVersion(t *testing.T) {
	s, _ := diagnosisServer(t)
	fixture := seedLegacyRuntime(t, s, "node")
	rt := fixture.Runtime
	rt.Approved = true
	rt.ClientVersion = "old"
	rt.Upgrade = &model.ClientUpgrade{ID: "upgrade-current", Status: "queued", PreviousVersion: "old", Release: model.ClientRelease{Version: "new"}}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	register := func(version, status, id string) model.DiagnosisRuntime {
		w := diagnosisRequest(s, "POST", "client/register", fixture.Token, map[string]interface{}{"client_version": version, "platform": "linux/amd64", "auto_upgrade": true, "agents": []model.DiagnosisCapability{}, "upgrade_report": model.ClientUpgradeReport{ID: id, Status: status, FromVersion: "old", Message: "health report"}})
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var current model.DiagnosisRuntime
		if err := json.Unmarshal(w.Body.Bytes(), &current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	current := register("new", "verifying", "upgrade-current")
	if current.Upgrade.Status != "verifying" || !current.AutoUpgrade {
		t.Fatal(current)
	}
	current = register("new", "succeeded", "upgrade-current")
	if current.Upgrade.Status != "succeeded" {
		t.Fatal(current)
	}
	current = register("old", "rolled_back", "upgrade-current")
	if current.Upgrade.Status != "rolled_back" || current.ClientVersion != "old" {
		t.Fatal(current)
	}
	current = register("old", "installing", "stale")
	if current.Upgrade.Status != "rolled_back" {
		t.Fatal("stale result changed current upgrade")
	}
	saved, _ := s.store.ListDiagnosisRuntimes()
	if len(saved) != 1 || saved[0].Upgrade.Message != "health report" || saved[0].ClientVersion != "old" {
		t.Fatal("outcome not durable", saved)
	}
}

func TestClientVersionMatchingWithCommitID(t *testing.T) {
	// 1. Direct helper tests
	if !clientVersionsMatch("v1.1.4-657345b", "v1.1.4-657345b") {
		t.Fatal("expected identical versions with commit ID to match")
	}
	if !clientVersionsMatch("1.1.4-657345b", "v1.1.4-657345b") {
		t.Fatal("expected optional 'v' prefix tolerance to match")
	}
	if clientVersionsMatch("v1.1.4-657345b", "v1.1.4-38099b3") {
		t.Fatal("different commit IDs under same tag must not match")
	}
	if clientVersionsMatch("v1.1.4", "v1.1.4-657345b") {
		t.Fatal("version without commit ID must not match version with commit ID")
	}
	if clientVersionsMatch("", "v1.1.4-657345b") || clientVersionsMatch("v1.1.4-657345b", "") {
		t.Fatal("empty version must never match")
	}

	// 2. Integration with decorateClientVersions
	s, _ := diagnosisServer(t)
	upgradePackageFixture(t, s, "v1.1.4-657345b")

	runtimes := []model.DiagnosisRuntime{
		{
			ID:            "rt-outdated-commit",
			Platform:      "linux/amd64",
			ClientVersion: "v1.1.4-38099b3",
		},
		{
			ID:            "rt-missing-commit",
			Platform:      "linux/amd64",
			ClientVersion: "v1.1.4",
		},
		{
			ID:            "rt-up-to-date",
			Platform:      "linux/amd64",
			ClientVersion: "v1.1.4-657345b",
		},
		{
			ID:            "rt-prefix-tolerance",
			Platform:      "linux/amd64",
			ClientVersion: "1.1.4-657345b",
		},
	}
	s.decorateClientVersions(runtimes)

	if !runtimes[0].UpgradeAvailable {
		t.Errorf("expected rt-outdated-commit to have upgrade available")
	}
	if !runtimes[1].UpgradeAvailable {
		t.Errorf("expected rt-missing-commit to have upgrade available")
	}
	if runtimes[2].UpgradeAvailable {
		t.Errorf("expected rt-up-to-date to NOT have upgrade available")
	}
	if runtimes[3].UpgradeAvailable {
		t.Errorf("expected rt-prefix-tolerance to NOT have upgrade available")
	}
}

func TestApplyClientUpgradeReportLogsRejectionsAndTransitions(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	rt := model.DiagnosisRuntime{
		ID:            "rt-log-test",
		ClientVersion: "v1.0.0",
		Upgrade: &model.ClientUpgrade{
			ID:              "up-1",
			Status:          "queued",
			PreviousVersion: "v1.0.0",
			Release:         model.ClientRelease{Version: "v2.0.0"},
		},
	}

	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "wrong-id", Status: "failed"})
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "up-1", Status: "succeeded"})
	rt.ClientVersion = "v2.0.0"
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "up-1", Status: "succeeded", Message: "healthy"})
	applyClientUpgradeReport(&rt, &model.ClientUpgradeReport{ID: "up-1", Status: "installing"})

	logged := buf.String()
	for _, want := range []string{
		"[ClientUpgrade][WARN] stage=report_ignored runtime=rt-log-test",
		"reason=upgrade_id_mismatch",
		"reason=succeeded_version_mismatch",
		"[ClientUpgrade] stage=status_changed runtime=rt-log-test upgrade_id=up-1 from_status=queued to_status=succeeded",
		"reason=terminal_state_immutable",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected log substring %q, got:\n%s", want, logged)
		}
	}
}
