package agentcli

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

func createUpgradeTestPackage(t *testing.T, binary []byte, version string) (string, model.ClientRelease) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "package.tar.gz")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(binary)
	manifest, _ := json.Marshal(clientupdate.Manifest{Version: version, OS: runtime.GOOS, Arch: runtime.GOARCH, BinarySHA256: hex.EncodeToString(hash[:])})
	target := runtime.GOOS + "-" + runtime.GOARCH
	entries := map[string][]byte{clientupdate.BinaryName(target): binary, clientupdate.ManifestName: manifest}
	if runtime.GOOS == "windows" {
		writer := zip.NewWriter(f)
		for name, data := range entries {
			h := &zip.FileHeader{Name: "agent-cli-" + target + "/" + name, Method: zip.Deflate}
			h.SetMode(0700)
			entry, err := writer.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			entry.Write(data)
		}
		writer.Close()
	} else {
		gz := gzip.NewWriter(f)
		writer := tar.NewWriter(gz)
		for name, data := range entries {
			writer.WriteHeader(&tar.Header{Name: "agent-cli-" + target + "/" + name, Mode: 0700, Size: int64(len(data))})
			writer.Write(data)
		}
		writer.Close()
		gz.Close()
	}
	f.Close()
	release, err := clientupdate.Inspect(file, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return file, release
}
func TestUpgradeHealthRequiresVersionAndExistingExecutors(t *testing.T) {
	req := &upgradeRequest{Upgrade: model.ClientUpgrade{Release: model.ClientRelease{Version: "v2"}}, Agents: []model.DiagnosisCapability{{ID: "native", Available: true}, {ID: "optional", Available: false}}}
	for _, st := range []Status{{Version: "v1"}, {Version: "v2"}, {Version: "v2", Agents: []model.DiagnosisCapability{{ID: "native", Available: false}}}} {
		if upgradeHealthFailure(st, req) == "" {
			t.Fatal("unhealthy candidate accepted", st)
		}
	}
	if reason := upgradeHealthFailure(Status{Version: "v2", Agents: []model.DiagnosisCapability{{ID: "native", Available: true}}}, req); reason != "" {
		t.Fatal(reason)
	}
}
func TestUpgradeHealthChecksForwardOnlyExecutors(t *testing.T) {
	req := &upgradeRequest{Upgrade: model.ClientUpgrade{Release: model.ClientRelease{Version: "v2"}}, Agents: []model.DiagnosisCapability{{ID: "proxy", Kind: "api", APIForward: true, APIStream: true}}}
	if upgradeHealthFailure(Status{Version: "v2", Agents: []model.DiagnosisCapability{{ID: "proxy", Kind: "api"}}}, req) == "" {
		t.Fatal("lost API forwarding capability accepted")
	}
	if reason := upgradeHealthFailure(Status{Version: "v2", Agents: req.Agents}, req); reason != "" {
		t.Fatal(reason)
	}
}

func TestPrepareUpgradeRejectsTamperingAndRedirect(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive fixture")
	}
	binary := []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo 'agent-cli v2'; fi\n")
	file, release := createUpgradeTestPackage(t, binary, "v2")
	data, _ := os.ReadFile(file)
	for _, failure := range []string{"checksum", "size", "platform", "redirect", "probe", "config_check"} {
		t.Run(failure, func(t *testing.T) {
			requests := 0
			packageData := data
			testRelease := release
			if failure == "probe" || failure == "config_check" {
				script := "#!/bin/sh\necho wrong-version\n"
				if failure == "config_check" {
					script = "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'agent-cli v2'; else exit 1; fi\n"
				}
				testArchive, newRelease := createUpgradeTestPackage(t, []byte(script), "v2")
				testRelease = newRelease
				packageData, _ = os.ReadFile(testArchive)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path == "/api/diagnosis/client/capabilities" && r.Method == http.MethodGet {
					if r.Header.Get("Authorization") != "" {
						t.Error("protocol probe leaked credentials")
					}
					http.NotFound(w, r)
					return
				}
				if r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing runtime auth")
				}
				if failure == "redirect" {
					http.Redirect(w, r, "/other", 302)
					return
				}
				w.Write(packageData)
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "config.json")
			SaveConfig(path, Config{ManagerURL: server.URL, Token: "test"})
			candidate := testRelease
			switch failure {
			case "checksum":
				candidate.SHA256 = strings.Repeat("0", 64)
			case "size":
				candidate.Size++
			case "platform":
				candidate.Platform = "wrong"
			}
			if _, err := prepareClientUpgrade(context.Background(), path, filepath.Dir(path), model.ClientUpgrade{ID: "upgrade-one", Release: candidate}); err == nil {
				t.Fatal("accepted", failure)
			}
			if failure == "redirect" && requests != 1 {
				t.Fatal("followed redirect")
			}
		})
	}
}

// Exercise the actual CLI workers, authenticated download, probation and rollback
// with an isolated mock Manager; no real executor/model or host service is used.
func TestSupervisedClientUpgradeAndRollback(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("supported upgrade platforms only")
	}
	binaries := t.TempDir()
	build := func(version string) string {
		if fixture := os.Getenv("AGENT_UPGRADE_TEST_" + strings.ToUpper(version)); fixture != "" {
			return fixture
		}
		file := filepath.Join(binaries, version)
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", file, "-ldflags=-X main.Version="+version, "../../cmd/agent-cli")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v %s", err, output)
		}
		return file
	}
	old := build("old")
	newBinary := build("new")
	binary, _ := os.ReadFile(newBinary)
	archive, release := createUpgradeTestPackage(t, binary, "new")
	packageBytes, _ := os.ReadFile(archive)
	for _, mode := range []string{"success", "lost_executor", "crash", "interrupted", "no_health", "explicit_stop", "clean_exit", "bad_package"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "clean_exit" && runtime.GOOS == "windows" {
				t.Skip("Windows does not support Process.Signal(os.Interrupt)")
			}
			failure := mode == "lost_executor"
			var mu sync.Mutex
			status := "queued"
			version := "old"
			prematureClaims := 0
			upgrade := model.ClientUpgrade{ID: "upgrade-test", Status: "queued", PreviousVersion: "old", Release: release}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/diagnosis/client/capabilities" {
					if r.Header.Get("Authorization") != "" {
						t.Error("public capability probe leaked credentials")
					}
					w.WriteHeader(404)
					return
				}
				if r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing auth")
					w.WriteHeader(401)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.HasSuffix(r.URL.Path, "register"):
					var payload struct {
						Version string                      `json:"client_version"`
						Agents  []model.DiagnosisCapability `json:"agents"`
						Report  *model.ClientUpgradeReport  `json:"upgrade_report"`
						Auto    bool                        `json:"auto_upgrade"`
					}
					json.NewDecoder(r.Body).Decode(&payload)
					if !payload.Auto {
						t.Error("supervised worker did not advertise upgrades")
					}
					version = payload.Version
					if payload.Report != nil {
						status = payload.Report.Status
					}
					u := upgrade
					u.Status = status
					agents := payload.Agents
					if failure && version == "new" {
						agents = nil
					}
					json.NewEncoder(w).Encode(model.DiagnosisRuntime{ID: "runtime", Approved: !(mode == "no_health" && version == "new"), ClientVersion: version, Agents: agents, Upgrade: &u})
				case strings.Contains(r.URL.Path, "upgrade-package"):
					if mode == "bad_package" {
						w.Write([]byte("damaged"))
					} else {
						w.Write(packageBytes)
					}
				case strings.HasSuffix(r.URL.Path, "claim"):
					if version == "new" && status == "verifying" {
						prematureClaims++
					}
					fmt.Fprint(w, "null")
				default:
					fmt.Fprint(w, "null")
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "config.json")
			cfg := Config{ManagerURL: server.URL, Token: "test", Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", Model: model.AIConfig{BaseURL: server.URL, Model: "unused"}}}}
			if err := SaveConfig(path, cfg); err != nil {
				t.Fatal(err)
			}
			if mode == "interrupted" {
				dir := cfg.StatePath(path)
				os.MkdirAll(dir, 0700)
				state := upgradeState{Active: filepath.Join(dir, "missing-candidate"), Previous: old, Trial: true, Request: &upgradeRequest{Upgrade: upgrade}}
				if err := writeUpgradeJSON(filepath.Join(dir, "upgrade-state.json"), state); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- runSupervised(ctx, path, "old", supervisorOptions{executable: old, interval: 50 * time.Millisecond, observation: 300 * time.Millisecond, deadline: 4 * time.Second})
			}()
			wanted := "succeeded"
			if failure || mode == "interrupted" || mode == "no_health" {
				wanted = "rolled_back"
			}
			if mode == "bad_package" {
				wanted = "failed"
			}
			deadline := time.Now().Add(20 * time.Second)
			reached := false
			for time.Now().Before(deadline) {
				mu.Lock()
				got := status
				claims := prematureClaims
				mu.Unlock()
				if claims != 0 {
					t.Error("probation worker claimed a task")
				}
				if got == wanted && (mode == "crash" || mode == "clean_exit") && wanted == "succeeded" {
					st, err := Control(path, "status")
					if err != nil {
						t.Fatal(err)
					}
					process, err := os.FindProcess(st.PID)
					if err != nil {
						t.Fatal(err)
					}
					if mode == "clean_exit" {
						err = process.Signal(os.Interrupt)
					} else {
						err = process.Kill()
					}
					if err != nil {
						t.Fatal(err)
					}
					wanted = "rolled_back"
					continue
				}
				if got == wanted {
					reached = true
					break
				}
				select {
				case err := <-done:
					t.Fatalf("supervisor exited: %v", err)
				default:
				}
				time.Sleep(50 * time.Millisecond)
			}
			if mode == "explicit_stop" {
				if _, err := Control(path, "stop"); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("supervisor shutdown timed out")
			}
			if !reached {
				mu.Lock()
				got := status
				mu.Unlock()
				t.Fatal("upgrade did not reach", wanted, "got", got)
			}
			var state upgradeState
			if err := readUpgradeJSON(filepath.Join(cfg.StatePath(path), "upgrade-state.json"), &state); err != nil {
				if mode == "bad_package" && os.IsNotExist(err) {
					state.Active = old
				} else {
					t.Fatal(err)
				}
			}
			if state.Trial {
				t.Fatal("trial not resolved")
			}
			if wanted == "rolled_back" && state.Active != old {
				t.Fatal("old binary not restored")
			}
			if wanted == "succeeded" && state.Active == old {
				t.Fatal("new binary not activated")
			}
			if _, err := os.Stat(old); err != nil {
				t.Fatal("launcher/rollback binary removed")
			}
		})
	}
}

func TestWriteUpgradeJSONOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "upgrade-state.json")
	if err := writeUpgradeJSON(path, upgradeState{Active: "v1", Trial: true}); err != nil {
		t.Fatalf("initial writeUpgradeJSON failed: %v", err)
	}
	if err := writeUpgradeJSON(path, upgradeState{Active: "v2", Trial: false}); err != nil {
		t.Fatalf("overwrite writeUpgradeJSON failed: %v", err)
	}
	var got upgradeState
	if err := readUpgradeJSON(path, &got); err != nil {
		t.Fatalf("readUpgradeJSON failed: %v", err)
	}
	if got.Active != "v2" || got.Trial {
		t.Fatalf("unexpected state after overwrite: %+v", got)
	}
}

func TestUpgradeDeadlineHeadroom(t *testing.T) {
	if upgradeDeadline < upgradeObservation+120*time.Second {
		t.Fatalf("expected upgradeDeadline (%v) to allow >=120s startup/AV/discover headroom beyond observation (%v)", upgradeDeadline, upgradeObservation)
	}
}

func TestAppendUpgradeAuditLog(t *testing.T) {
	dir := t.TempDir()
	appendUpgradeAuditLog(dir, "[UpgradeSupervisor] decision=rolled_back reason=\"test\"")
	data, err := os.ReadFile(filepath.Join(dir, "agent-cli.log"))
	if err != nil {
		t.Fatalf("read agent-cli.log failed: %v", err)
	}
	if !strings.Contains(string(data), "[UpgradeSupervisor] decision=rolled_back") {
		t.Fatalf("expected audit log line in agent-cli.log, got %q", string(data))
	}
}

func TestUpgradeLogIsolationAndRotation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "upgrade.log")
	oversized := strings.Repeat("A", maxUpgradeLogSize+128)
	if err := os.WriteFile(logPath, []byte(oversized), 0600); err != nil {
		t.Fatal(err)
	}

	appendUpgradeLog(dir, "[UpgradeSupervisor] stage=startup active=\"bin\"")
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated upgrade.log.1, got: %v", err)
	}
	fresh, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fresh), "stage=startup") {
		t.Fatalf("expected fresh line in upgrade.log, got %q", string(fresh))
	}

	appendUpgradeAuditLog(dir, "[UpgradeSupervisor] decision=succeeded upgrade_id=up-1")
	upData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	agentData, err := os.ReadFile(filepath.Join(dir, "agent-cli.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(upData), "decision=succeeded") || !strings.Contains(string(agentData), "decision=succeeded") {
		t.Fatalf("expected audit line in both upgrade.log and agent-cli.log")
	}
}

func TestUpgradeHealthFailureAndProbeDiagnostics(t *testing.T) {
	req := &upgradeRequest{
		Upgrade: model.ClientUpgrade{
			ID:              "up-diag-1",
			PreviousVersion: "v1.0.0",
			Release:         model.ClientRelease{Version: "v2.0.0"},
		},
		Agents: []model.DiagnosisCapability{
			{ID: "opencode", Kind: "opencode", Available: true, APIForward: true, APIStream: false},
		},
	}

	verMsg := upgradeHealthFailure(Status{Version: "v1.0.0"}, req)
	if !strings.Contains(verMsg, "expected=v2.0.0 actual=v1.0.0") {
		t.Fatalf("expected detailed version mismatch message, got %q", verMsg)
	}

	capMsg := upgradeHealthFailure(Status{
		Version: "v2.0.0",
		Agents: []model.DiagnosisCapability{
			{ID: "opencode", Kind: "opencode", Available: false, APIForward: true, APIStream: false},
		},
	}, req)
	if !strings.Contains(capMsg, "present=true") || !strings.Contains(capMsg, "available=true->false") {
		t.Fatalf("expected detailed capability regression message, got %q", capMsg)
	}

	if runtime.GOOS != "linux" {
		return
	}

	// Build a Linux tar.gz release containing a helper script that passes `version`
	// and fails `check --config` with explicit stderr diagnostics.
	dir := t.TempDir()
	binaryContent := "#!/bin/sh\nif [ \"$1\" = \"version\" ]; then\n  echo \"agent-cli v2.0.0\"\n  exit 0\nfi\necho \"check failed: invalid executor token_env\" >&2\nexit 1\n"
	pkgPath, release := createUpgradeTestPackage(t, []byte(binaryContent), "v2.0.0")
	pkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pkgBytes)
	}))
	defer srv.Close()

	cfgPath := filepath.Join(dir, "config.json")
	stateDir := filepath.Join(dir, "state")
	if err := SaveConfig(cfgPath, Config{ManagerURL: srv.URL, Token: "tok-1", StateDir: stateDir}); err != nil {
		t.Fatal(err)
	}

	upgrade := model.ClientUpgrade{
		ID:              "up-probe-err-1",
		PreviousVersion: "v1.0.0",
		Release:         release,
	}

	_, prepErr := prepareClientUpgrade(context.Background(), cfgPath, stateDir, upgrade)
	if prepErr == nil || !strings.Contains(prepErr.Error(), "candidate configuration self-check failed") || !strings.Contains(prepErr.Error(), "invalid executor token_env") {
		t.Fatalf("expected config probe failure with captured stderr output, got: %v", prepErr)
	}

	logBytes, err := os.ReadFile(filepath.Join(stateDir, "upgrade.log"))
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logBytes)
	for _, want := range []string{"stage=download_start", "stage=download_complete", "stage=probe_config_failed", "invalid executor token_env"} {
		if !strings.Contains(logStr, want) {
			t.Fatalf("expected %q in upgrade.log, got:\n%s", want, logStr)
		}
	}
}

func TestReadUpgradeLogTailBounds(t *testing.T) {
	dir := t.TempDir()
	if empty := readUpgradeLogTail(dir, 50, 4096); empty != "" {
		t.Fatalf("expected empty tail when upgrade.log missing, got %q", empty)
	}

	var lines []string
	for i := 1; i <= 120; i++ {
		lines = append(lines, fmt.Sprintf("[2026-12-01T00:00:00Z] line-%03d %s", i, strings.Repeat("x", 40)))
	}
	if err := os.WriteFile(filepath.Join(dir, "upgrade.log"), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	tailLines := readUpgradeLogTail(dir, 10, 64*1024)
	gotLines := strings.Split(tailLines, "\n")
	if len(gotLines) != 10 || !strings.Contains(gotLines[0], "line-111") || !strings.Contains(gotLines[9], "line-120") {
		t.Fatalf("unexpected 10-line tail: len=%d first=%q last=%q", len(gotLines), gotLines[0], gotLines[len(gotLines)-1])
	}

	tailBytes := readUpgradeLogTail(dir, 100, 300)
	if len(tailBytes) > 300 || !strings.Contains(tailBytes, "line-120") {
		t.Fatalf("expected bounded byte tail ending at line-120, len=%d tail=%q", len(tailBytes), tailBytes)
	}
}

func TestPruneUpgradeVersionDirsKeepsActiveAndOneHistorical(t *testing.T) {
	mkVersionDir := func(t *testing.T, root string, name string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(root, "versions", name)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		exePath := filepath.Join(p, "agent-cli")
		if err := os.WriteFile(exePath, []byte(name), 0700); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		_ = os.Chtimes(p, mt, mt)
		return exePath
	}

	t.Run("keeps active and previous historical version", func(t *testing.T) {
		dir := t.TempDir()
		_ = mkVersionDir(t, dir, "sha-v1", 4*time.Hour)
		_ = mkVersionDir(t, dir, "sha-v2", 3*time.Hour)
		v3 := mkVersionDir(t, dir, "sha-v3", 2*time.Hour)
		v4 := mkVersionDir(t, dir, "sha-v4", 1*time.Hour)

		pruneUpgradeVersionDirs(dir, v4, v3, "/usr/local/bin/agent-cli", 1)

		for _, kept := range []string{"sha-v3", "sha-v4"} {
			if _, err := os.Stat(filepath.Join(dir, "versions", kept)); err != nil {
				t.Fatalf("expected %s to be retained: %v", kept, err)
			}
		}
		for _, gone := range []string{"sha-v1", "sha-v2"} {
			if _, err := os.Stat(filepath.Join(dir, "versions", gone)); !os.IsNotExist(err) {
				t.Fatalf("expected %s to be pruned, stat err=%v", gone, err)
			}
		}
		logBytes, err := os.ReadFile(filepath.Join(dir, "upgrade.log"))
		if err != nil || !strings.Contains(string(logBytes), "stage=prune_versions") {
			t.Fatalf("expected prune_versions log in upgrade.log, got %q (%v)", string(logBytes), err)
		}
	})

	t.Run("prioritizes rollback previous over unrelated older candidates", func(t *testing.T) {
		dir := t.TempDir()
		_ = mkVersionDir(t, dir, "sha-v1", 4*time.Hour)
		v2 := mkVersionDir(t, dir, "sha-v2", 3*time.Hour)
		_ = mkVersionDir(t, dir, "sha-v3-orphan", 2*time.Hour)
		v4 := mkVersionDir(t, dir, "sha-v4", 1*time.Hour)

		pruneUpgradeVersionDirs(dir, v4, v2, "/usr/local/bin/agent-cli", 1)

		for _, kept := range []string{"sha-v2", "sha-v4"} {
			if _, err := os.Stat(filepath.Join(dir, "versions", kept)); err != nil {
				t.Fatalf("expected %s to be retained: %v", kept, err)
			}
		}
		for _, gone := range []string{"sha-v1", "sha-v3-orphan"} {
			if _, err := os.Stat(filepath.Join(dir, "versions", gone)); !os.IsNotExist(err) {
				t.Fatalf("expected %s to be pruned, stat err=%v", gone, err)
			}
		}
	})

	t.Run("falls back to newest modtime historical dir when previous is external launcher", func(t *testing.T) {
		dir := t.TempDir()
		_ = mkVersionDir(t, dir, "sha-v1", 3*time.Hour)
		_ = mkVersionDir(t, dir, "sha-v2", 2*time.Hour)
		v3 := mkVersionDir(t, dir, "sha-v3", 1*time.Hour)

		pruneUpgradeVersionDirs(dir, v3, "/usr/local/bin/agent-cli", "/usr/local/bin/agent-cli", 1)

		for _, kept := range []string{"sha-v2", "sha-v3"} {
			if _, err := os.Stat(filepath.Join(dir, "versions", kept)); err != nil {
				t.Fatalf("expected %s to be retained: %v", kept, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "versions", "sha-v1")); !os.IsNotExist(err) {
			t.Fatalf("expected sha-v1 to be pruned, stat err=%v", err)
		}
	})
}
