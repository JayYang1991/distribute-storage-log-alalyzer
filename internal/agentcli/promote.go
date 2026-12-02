package agentcli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var errSupervisorHandoffDone = errors.New("supervisor handoff complete")

func cleanupStalePromotedFiles(installExe string) {
	if installExe == "" {
		return
	}
	_ = os.Remove(installExe + ".old")
}

func acquireSupervisorLock(lockPath string, waitLock bool) (*bolt.DB, error) {
	attempts := 1
	if waitLock {
		attempts = 60 // Up to 15s (60 * 250ms) during cross-process handoff.
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		db, err := bolt.Open(lockPath, 0600, &bolt.Options{Timeout: 250 * time.Millisecond})
		if err == nil {
			return db, nil
		}
		lastErr = err
		if i+1 < attempts {
			time.Sleep(250 * time.Millisecond)
		}
	}
	return nil, fmt.Errorf("supervisor already running: %w", lastErr)
}

func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".agent-cli-write-probe-")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	_ = os.Remove(name)
	return closeErr
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	return writeReaderAtomic(in, dst, perm)
}

func writeReaderAtomic(r io.Reader, dst string, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".agent-cli-promote-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err = io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}

	var renameErr error
	for i := 0; i < 10; i++ {
		renameErr = os.Rename(tmpName, dst)
		if renameErr == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return renameErr
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// promoteActiveBinary promotes a verified candidate binary from state/versions/<sha256>
// back to the installation directory executable once trial health checks succeed.
// If the installation directory is not writable, it logs and degrades gracefully.
func promoteActiveBinary(stateDir, candidateExe, installExe string) (promoted bool, backupPath string, err error) {
	if candidateExe == "" || installExe == "" {
		return false, "", nil
	}
	absCand, err := filepath.Abs(candidateExe)
	if err != nil {
		return false, "", err
	}
	absInstall, err := filepath.Abs(installExe)
	if err != nil {
		return false, "", err
	}
	if absCand == absInstall {
		return false, "", nil
	}

	installDir := filepath.Dir(absInstall)
	if wErr := checkDirWritable(installDir); wErr != nil {
		appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_skipped reason=install_dir_not_writable dir=%q err=%v", installDir, wErr))
		return false, "", nil
	}

	backupPath, err = swapInstallBinary(absCand, absInstall)
	if err != nil {
		return false, "", err
	}
	appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_binary_ok target=%q backup=%q source=%q", absInstall, backupPath, absCand))
	return true, backupPath, nil
}

// promoteManagedScripts updates allowlisted wrapper/service scripts in installDir
// only when missing or matching the previously installed managed SHA256 digest.
// User-modified scripts are never overwritten; instead, a .new sidecar file is written.
func promoteManagedScripts(stateDir, versionDir, installDir string) {
	if versionDir == "" || installDir == "" {
		return
	}
	scriptsDir := filepath.Join(versionDir, "scripts")
	entries, err := os.ReadDir(scriptsDir)
	if err != nil || len(entries) == 0 {
		return
	}
	if wErr := checkDirWritable(installDir); wErr != nil {
		appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_scripts_skipped reason=install_dir_not_writable dir=%q err=%v", installDir, wErr))
		return
	}

	fpPath := filepath.Join(stateDir, "managed-scripts.json")
	fingerprints := map[string]string{}
	_ = readUpgradeJSON(fpPath, &fingerprints)

	var updated, sidecarNew, unchanged []string
	failed := 0

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		stagedPath := filepath.Join(scriptsDir, name)
		data, readErr := os.ReadFile(stagedPath)
		if readErr != nil {
			failed++
			continue
		}
		sum := sha256.Sum256(data)
		newHash := hex.EncodeToString(sum[:])

		perm := os.FileMode(0644)
		if strings.HasSuffix(strings.ToLower(name), ".sh") {
			perm = 0755
		}

		targetPath := filepath.Join(installDir, name)
		sidecarPath := targetPath + ".new"
		curHash, curErr := fileSHA256(targetPath)

		switch {
		case os.IsNotExist(curErr):
			if writeErr := writeReaderAtomic(bytes.NewReader(data), targetPath, perm); writeErr != nil {
				failed++
				continue
			}
			_ = os.Remove(sidecarPath)
			fingerprints[name] = newHash
			updated = append(updated, name)
		case curErr == nil && curHash == newHash:
			_ = os.Remove(sidecarPath)
			fingerprints[name] = newHash
			unchanged = append(unchanged, name)
		case curErr == nil && fingerprints[name] != "" && curHash == fingerprints[name]:
			if writeErr := writeReaderAtomic(bytes.NewReader(data), targetPath, perm); writeErr != nil {
				failed++
				continue
			}
			_ = os.Remove(sidecarPath)
			fingerprints[name] = newHash
			updated = append(updated, name)
		default:
			// Target was modified locally or baseline is unknown: preserve user's copy cleanly.
			if writeErr := writeReaderAtomic(bytes.NewReader(data), sidecarPath, perm); writeErr != nil {
				failed++
				continue
			}
			sidecarNew = append(sidecarNew, name+".new")
		}
	}

	_ = writeUpgradeJSON(fpPath, fingerprints)
	sort.Strings(updated)
	sort.Strings(sidecarNew)
	sort.Strings(unchanged)
	appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_scripts updated=%v sidecar_new=%v unchanged=%v failed=%d", updated, sidecarNew, unchanged, failed))
}

func resolveWorkerInstallExe(stateDir string) string {
	if filepath.Base(stateDir) != "state" {
		return ""
	}
	exeName := "agent-cli"
	if runtime.GOOS == "windows" {
		exeName = "agent-cli.exe"
	}
	cand := filepath.Join(filepath.Dir(stateDir), exeName)
	if info, err := os.Stat(cand); err == nil && !info.IsDir() {
		return cand
	}
	return ""
}

// reconcileWorkerUpgradeState runs inside the verified worker process to:
//  1. silently promote the verified binary and managed scripts back to the install directory
//     when an older outer supervisor did not perform self-promotion (Option 1), and
//  2. prune obsolete directories under state/versions (Option 2).
//
// It never mutates anything while upgrade-state.json or upgrade-report.json is still in trial/verifying.
func reconcileWorkerUpgradeState(stateDir, selfExe string) bool {
	if stateDir == "" || selfExe == "" {
		return false
	}
	statePath := filepath.Join(stateDir, "upgrade-state.json")
	var state upgradeState
	if readUpgradeJSON(statePath, &state) != nil {
		return false
	}
	if state.Trial {
		return false
	}
	var report model.ClientUpgradeReport
	if readUpgradeJSON(filepath.Join(stateDir, "upgrade-report.json"), &report) == nil && report.Status == "verifying" {
		return false
	}

	versionsRoot := filepath.Join(stateDir, "versions")
	if versionDirEntryName(versionsRoot, selfExe) != "" {
		if installExe := resolveWorkerInstallExe(stateDir); installExe != "" {
			selfHash, selfErr := fileSHA256(selfExe)
			installHash, installErr := fileSHA256(installExe)
			if selfErr == nil && (installErr != nil || selfHash != installHash) {
				promoted, backupPath, pErr := promoteActiveBinary(stateDir, selfExe, installExe)
				if pErr != nil {
					appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeWorker] stage=worker_promote_failed target=%q err=%v", installExe, pErr))
				} else if promoted {
					promoteManagedScripts(stateDir, filepath.Dir(selfExe), filepath.Dir(installExe))
					absSelf, _ := filepath.Abs(selfExe)
					absActive, _ := filepath.Abs(state.Active)
					if absSelf != "" && absActive == absSelf {
						if backupPath != "" && state.Previous == installExe {
							state.Previous = backupPath
						}
						state.Active = installExe
						if wErr := writeUpgradeJSON(statePath, state); wErr != nil {
							appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeWorker] stage=worker_promote_state_save_failed err=%v", wErr))
						}
					}
					appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeWorker] stage=worker_promote_ok target=%q source=%q", installExe, selfExe))
				}
			}
		}
	}

	pruneUpgradeVersionDirs(stateDir, state.Active, state.Previous, selfExe, maxRetainedHistoryVersions)
	return true
}
