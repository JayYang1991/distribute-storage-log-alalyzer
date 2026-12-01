package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/model"
)

var ErrUpgradeRequested = errors.New("client upgrade requested")
var ErrDaemonStopped = errors.New("client stopped by local control")

const upgradeObservation = 60 * time.Second
const upgradeDeadline = 240 * time.Second
const maxRetainedHistoryVersions = 1

type upgradeRequest struct {
	Upgrade model.ClientUpgrade         `json:"upgrade"`
	Agents  []model.DiagnosisCapability `json:"agents"`
}
type upgradeState struct {
	Active   string          `json:"active"`
	Previous string          `json:"previous,omitempty"`
	Trial    bool            `json:"trial"`
	Request  *upgradeRequest `json:"request,omitempty"`
}

func readUpgradeJSON(path string, v interface{}) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(v)
}
func writeUpgradeJSON(path string, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".upgrade-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	var renameErr error
	for i := 0; i < 10; i++ {
		renameErr = os.Rename(f.Name(), path)
		if renameErr == nil {
			return nil
		}
		// Windows may return transient sharing violation while worker or AV reads upgrade-report.json.
		time.Sleep(50 * time.Millisecond)
	}
	return renameErr
}
func writeUpgradeReport(dir string, request *upgradeRequest, status, message string) error {
	if request == nil {
		return nil
	}
	return writeUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), model.ClientUpgradeReport{ID: request.Upgrade.ID, FromVersion: request.Upgrade.PreviousVersion, Status: status, Message: message})
}

func upgradeLogMeta(request *upgradeRequest) string {
	if request == nil {
		return "upgrade_id=none"
	}
	return fmt.Sprintf("upgrade_id=%s from=%s to=%s", request.Upgrade.ID, request.Upgrade.PreviousVersion, request.Upgrade.Release.Version)
}

func upgradeProbeSnippet(raw string) string {
	cleaned := strings.Join(strings.Fields(raw), " ")
	if len(cleaned) > 512 {
		return cleaned[:509] + "..."
	}
	return cleaned
}

// RunSupervised retains a stable launcher (including Windows SCM/systemd's PID).
// After an upgrade passes trial health checks, Stage → Verify → Promote replaces
// the install directory executable when writable and hands off to the new binary.
type supervisorOptions struct {
	executable                      string
	interval, observation, deadline time.Duration
	enablePromote                   bool
}

func RunSupervised(ctx context.Context, path, version string) error {
	return runSupervised(ctx, path, version, supervisorOptions{
		interval:      time.Second,
		observation:   upgradeObservation,
		deadline:      upgradeDeadline,
		enablePromote: true,
	})
}
func runSupervised(ctx context.Context, path, version string, options supervisorOptions) error {
	// Linux parent-death signals follow the creating OS thread's lifetime.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if absPath, absErr := filepath.Abs(path); absErr == nil {
		path = absPath
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return err
	}
	if err = cfg.Client(path, version).Validate(); err != nil {
		return err
	}
	dir := cfg.StatePath(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	waitLock := os.Getenv("DISTLOG_AGENT_WAIT_LOCK") == "1"
	lock, err := acquireSupervisorLock(filepath.Join(dir, "supervisor.lock"), waitLock)
	if err != nil {
		return err
	}
	var lockOnce sync.Once
	releaseLock := func() {
		lockOnce.Do(func() { _ = lock.Close() })
	}
	defer releaseLock()
	exe, err := os.Executable()
	if options.executable != "" {
		exe = options.executable
		err = nil
	}
	if err != nil {
		return err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return err
	}
	cleanupStalePromotedFiles(exe)
	if err != nil {
		return err
	}
	statePath := filepath.Join(dir, "upgrade-state.json")
	state := upgradeState{Active: exe}
	if err = readUpgradeJSON(statePath, &state); err != nil && !os.IsNotExist(err) {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=startup_state_error state_path=%q err=%v", statePath, err))
		return fmt.Errorf("read upgrade state: %w", err)
	}
	if state.Active == "" {
		return errors.New("invalid active executable")
	}
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=startup active=%q previous=%q trial=%t %s", state.Active, state.Previous, state.Trial, upgradeLogMeta(state.Request)))
	rollback := func(reason string) error {
		if state.Previous == "" {
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=rollback_unavailable %s reason=%q", upgradeLogMeta(state.Request), reason))
			return errors.New("rollback executable unavailable")
		}
		appendUpgradeAuditLog(dir, fmt.Sprintf("[UpgradeSupervisor] decision=rolled_back %s from_exe=%q to_exe=%q reason=%q", upgradeLogMeta(state.Request), state.Active, state.Previous, reason))
		state.Active = state.Previous
		state.Previous = ""
		state.Trial = false
		// Persist the report first: after a power loss, startup retries the rollback.
		if err := writeUpgradeReport(dir, state.Request, "rolled_back", reason); err != nil {
			return err
		}
		if err := writeUpgradeJSON(statePath, state); err != nil {
			return err
		}
		pruneUpgradeVersionDirs(dir, state.Active, state.Previous, exe, maxRetainedHistoryVersions)
		return nil
	}
	if state.Trial {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=recovery_interrupted_trial %s", upgradeLogMeta(state.Request)))
		if err = rollback("升级验证期间进程或主机中断，已恢复旧版本"); err != nil {
			return err
		}
	}
	// Complete an interrupted report write after a committed healthy version.
	if !state.Trial && state.Previous != "" && state.Request != nil {
		var report model.ClientUpgradeReport
		if readUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), &report) != nil || report.Status == "verifying" {
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=recovery_complete_report %s", upgradeLogMeta(state.Request)))
			if err = writeUpgradeReport(dir, state.Request, "succeeded", "新版健康检查已完成"); err != nil {
				return err
			}
			pruneUpgradeVersionDirs(dir, state.Active, state.Previous, exe, maxRetainedHistoryVersions)
		}
	}
supervisorLoop:
	for ctx.Err() == nil {
		if _, err = os.Stat(state.Active); err != nil {
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=active_missing exe=%q err=%v %s", state.Active, err, upgradeLogMeta(state.Request)))
			if state.Previous != "" {
				if err = rollback("新版可执行文件不可用"); err != nil {
					return err
				}
				continue
			}
			return err
		}
		cmd := exec.Command(state.Active, "run-worker", "--config", path)
		cmd.Dir = filepath.Dir(path)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(), "DISTLOG_AGENT_SUPERVISED=1", "DISTLOG_AGENT_UPGRADE_TRIAL_ID=")
		if state.Trial && state.Request != nil {
			cmd.Env = append(cmd.Env, "DISTLOG_AGENT_UPGRADE_TRIAL_ID="+state.Request.Upgrade.ID)
		}
		cleanup, startErr := startUpgradeWorker(cmd)
		if err = startErr; err != nil {
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_start_failed exe=%q trial=%t err=%v %s", state.Active, state.Trial, err, upgradeLogMeta(state.Request)))
			if state.Previous != "" {
				if err = rollback("新版启动失败：" + err.Error()); err != nil {
					return err
				}
				continue
			}
			return err
		}
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_start pid=%d exe=%q trial=%t %s", cmd.Process.Pid, state.Active, state.Trial, upgradeLogMeta(state.Request)))
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		started := time.Now()
		healthySince := time.Time{}
		lastHealthyAt := time.Time{}
		loggedHealthyStart := false
		var lastStatus Status
		var lastControlErr error
		ticker := time.NewTicker(options.interval)
		var exitErr error
		reason := ""
		finished := false
		for !finished {
			select {
			case <-ctx.Done():
				stopUpgradeWorker(dir, path, cmd, done)
				cleanup()
				ticker.Stop()
				return nil
			case exitErr = <-done:
				finished = true
			case <-ticker.C:
				if !state.Trial {
					continue
				}
				st, e := Control(path, "status")
				lastControlErr = e
				if e == nil {
					lastStatus = st
				}
				if e == nil && st.PID == cmd.Process.Pid && st.HealthyAt.After(started) {
					if reason = upgradeHealthFailure(st, state.Request); reason != "" {
						appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=trial_health_failed pid=%d %s reason=%q", cmd.Process.Pid, upgradeLogMeta(state.Request), reason))
						stopUpgradeWorker(dir, path, cmd, done)
						finished = true
						continue
					}
					if time.Since(st.HealthyAt) <= 90*time.Second {
						lastHealthyAt = st.HealthyAt
						if healthySince.IsZero() {
							healthySince = time.Now()
							if !loggedHealthyStart {
								loggedHealthyStart = true
								appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=trial_healthy_started pid=%d %s version=%s agents=%d", cmd.Process.Pid, upgradeLogMeta(state.Request), st.Version, len(st.Agents)))
							}
						}
						if time.Since(healthySince) >= options.observation {
							// Commit only after sustained healthy registrations and capability parity.
							state.Trial = false
							if e = writeUpgradeJSON(statePath, state); e != nil {
								stopUpgradeWorker(dir, path, cmd, done)
								cleanup()
								ticker.Stop()
								return e
							}
							if e = writeUpgradeReport(dir, state.Request, "succeeded", "新版已通过启动、连接与执行器健康检查"); e != nil {
								stopUpgradeWorker(dir, path, cmd, done)
								cleanup()
								ticker.Stop()
								return e
							}
							appendUpgradeAuditLog(dir, fmt.Sprintf("[UpgradeSupervisor] decision=succeeded %s pid=%d elapsed=%s", upgradeLogMeta(state.Request), cmd.Process.Pid, time.Since(started).Round(time.Second)))
							pruneUpgradeVersionDirs(dir, state.Active, state.Previous, exe, maxRetainedHistoryVersions)
							if options.enablePromote {
								candidateExe := state.Active
								promoted, backupPath, pErr := promoteActiveBinary(dir, candidateExe, exe)
								if pErr != nil {
									appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_binary_failed target=%q err=%v", exe, pErr))
								} else if promoted {
									promoteManagedScripts(dir, filepath.Dir(candidateExe), filepath.Dir(exe))
									if backupPath != "" && state.Previous == exe {
										state.Previous = backupPath
									}
									state.Active = exe
									if wErr := writeUpgradeJSON(statePath, state); wErr != nil {
										appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=promote_state_save_failed err=%v", wErr))
									} else {
										pruneUpgradeVersionDirs(dir, state.Active, state.Previous, exe, maxRetainedHistoryVersions)
										stopUpgradeWorker(dir, path, cmd, done)
										cleanup()
										ticker.Stop()
										if hErr := handoffPromotedSupervisor(dir, exe, os.Args, releaseLock); errors.Is(hErr, errSupervisorHandoffDone) {
											return nil
										} else if hErr != nil {
											appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=supervisor_handoff_error exe=%q err=%v", exe, hErr))
										}
										continue supervisorLoop
									}
								}
							}
						}
					} else {
						if !healthySince.IsZero() {
							appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=trial_health_reset pid=%d %s reason=stale_healthy_at age=%s", cmd.Process.Pid, upgradeLogMeta(state.Request), time.Since(st.HealthyAt).Round(time.Second)))
						}
						healthySince = time.Time{}
					}
				} else if e == nil || (!lastHealthyAt.IsZero() && time.Since(lastHealthyAt) > 90*time.Second) {
					// Do not reset observation progress on a single transient Control() timeout/error
					// while the last observed HealthyAt is still within the freshness window.
					if !healthySince.IsZero() {
						appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=trial_health_reset pid=%d %s control_err=%v state=%q last_error=%q", cmd.Process.Pid, upgradeLogMeta(state.Request), e, st.State, st.LastError))
					}
					healthySince = time.Time{}
				}
				if state.Trial && time.Since(started) > options.deadline {
					detail := ""
					if lastControlErr != nil {
						detail = fmt.Sprintf(" (control_err=%v)", lastControlErr)
					} else if lastStatus.LastError != "" {
						detail = fmt.Sprintf(" (state=%s, last_error=%s)", lastStatus.State, lastStatus.LastError)
					} else if lastStatus.State != "" {
						detail = fmt.Sprintf(" (state=%s, healthy_at=%v)", lastStatus.State, !lastStatus.HealthyAt.IsZero())
					}
					reason = "新版未在健康检查期限内保持可用" + detail
					appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=trial_deadline_exceeded pid=%d elapsed=%s %s reason=%q", cmd.Process.Pid, time.Since(started).Round(time.Second), upgradeLogMeta(state.Request), reason))
					stopUpgradeWorker(dir, path, cmd, done)
					finished = true
				}
			}
		}
		ticker.Stop()
		cleanup()
		var code *exec.ExitError
		requested := errors.As(exitErr, &code) && code.ExitCode() == 75
		exitCode := 0
		if code != nil {
			exitCode = code.ExitCode()
		}
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_exit pid=%d elapsed=%s exit_code=%d exit_err=%v requested=%t ctx_err=%v reason=%q", cmd.Process.Pid, time.Since(started).Round(time.Second), exitCode, exitErr, requested, ctx.Err(), reason))
		if ctx.Err() != nil {
			return nil
		}
		if reason == "" && code != nil && code.ExitCode() == 76 {
			return nil
		}
		if reason == "" && exitErr == nil && state.Previous != "" {
			reason = "新版未经停止请求便退出"
		}
		if requested {
			var request upgradeRequest
			if err = readUpgradeJSON(filepath.Join(dir, "upgrade-request.json"), &request); err != nil {
				appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=request_read_failed err=%v", err))
				return err
			}
			os.Remove(filepath.Join(dir, "upgrade-request.json"))
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=request_received %s sha256=%s size=%d baseline_agents=%d", upgradeLogMeta(&request), request.Upgrade.Release.SHA256, request.Upgrade.Release.Size, len(request.Agents)))
			// A terminal report for the same ID is never reapplied after reconnect/restart.
			var last model.ClientUpgradeReport
			if readUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), &last) == nil && last.ID == request.Upgrade.ID && (last.Status == "failed" || last.Status == "rolled_back" || last.Status == "succeeded") {
				appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=request_skipped_terminal %s existing_status=%s", upgradeLogMeta(&request), last.Status))
				continue
			}
			if err = writeUpgradeReport(dir, &request, "installing", "正在下载并校验升级包"); err != nil {
				return err
			}
			postInstallingReport(ctx, dir, path, request)
			candidate, e := prepareClientUpgrade(ctx, path, dir, request.Upgrade)
			if e != nil {
				appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=prepare_failed %s err=%v", upgradeLogMeta(&request), e))
				if err = writeUpgradeReport(dir, &request, "failed", e.Error()); err != nil {
					return err
				}
				continue
			}
			state.Previous = state.Active
			state.Active = candidate
			state.Trial = true
			state.Request = &request
			if err = writeUpgradeJSON(statePath, state); err != nil {
				return err
			}
			appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=candidate_activated %s active=%q previous=%q", upgradeLogMeta(&request), state.Active, state.Previous))
			if err = writeUpgradeReport(dir, &request, "verifying", "新版健康检查中，暂不领取任务"); err != nil {
				return err
			}
			continue
		}
		if reason != "" || exitErr != nil {
			if state.Previous != "" {
				if reason == "" {
					reason = "新版运行异常退出：" + exitErr.Error()
				}
				if err = rollback(reason); err != nil {
					return err
				}
				continue
			}
			return exitErr
		}
		// A normal exit is an explicit local stop; don't restart behind the user's back.
		return nil
	}
	return nil
}
func stageManagedScripts(stateDir, upgradeDir, archivePath, target, upgradeID string) {
	scripts, err := clientupdate.ExtractManagedScripts(archivePath, target)
	if err != nil {
		appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=stage_scripts_failed upgrade_id=%s err=%v", upgradeID, err))
		return
	}
	if len(scripts) == 0 {
		return
	}
	scriptsDir := filepath.Join(upgradeDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0700); err != nil {
		return
	}
	staged := make([]string, 0, len(scripts))
	for name, data := range scripts {
		perm := os.FileMode(0644)
		if strings.HasSuffix(strings.ToLower(name), ".sh") {
			perm = 0755
		}
		if err := writeReaderAtomic(bytes.NewReader(data), filepath.Join(scriptsDir, name), perm); err == nil {
			staged = append(staged, name)
		}
	}
	sort.Strings(staged)
	appendUpgradeLog(stateDir, fmt.Sprintf("[UpgradeSupervisor] stage=stage_scripts_ok upgrade_id=%s scripts=%v", upgradeID, staged))
}

func stopUpgradeWorker(dir, path string, cmd *exec.Cmd, done <-chan error) {
	pid := 0
	if cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_stop pid=%d", pid))
	if err := func() error {
		_, e := Control(path, "stop")
		return e
	}(); err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_stop_control_err pid=%d err=%v", pid, err))
	}
	select {
	case <-done:
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_stopped_graceful pid=%d", pid))
		return
	case <-time.After(30 * time.Second):
	}
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=worker_kill_timeout pid=%d timeout=30s", pid))
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	<-done
}
func upgradeHealthFailure(st Status, request *upgradeRequest) string {
	if request == nil {
		return fmt.Sprintf("新版上报版本与升级目标不一致 (expected=unknown actual=%s)", st.Version)
	}
	if strings.TrimPrefix(st.Version, "v") != strings.TrimPrefix(request.Upgrade.Release.Version, "v") {
		return fmt.Sprintf("新版上报版本与升级目标不一致 (expected=%s actual=%s)", request.Upgrade.Release.Version, st.Version)
	}
	available := map[string]model.DiagnosisCapability{}
	for _, agent := range st.Agents {
		available[agent.ID] = agent
	}
	for _, agent := range request.Agents {
		candidate, ok := available[agent.ID]
		if (agent.Available || agent.APIForward) && (!ok || candidate.Kind != agent.Kind || (agent.Available && !candidate.Available) || (agent.APIForward && !candidate.APIForward) || (agent.APIStream && !candidate.APIStream)) {
			return fmt.Sprintf("升级后执行器不可用：%s (present=%t kind=%s->%s available=%t->%t api_forward=%t->%t api_stream=%t->%t)",
				agent.ID, ok, agent.Kind, candidate.Kind, agent.Available, candidate.Available, agent.APIForward, candidate.APIForward, agent.APIStream, candidate.APIStream)
		}
	}
	return ""
}
func prepareClientUpgrade(ctx context.Context, configPath, dir string, upgrade model.ClientUpgrade) (string, error) {
	release := upgrade.Release
	target := runtime.GOOS + "-" + runtime.GOARCH
	if release.Platform != runtime.GOOS+"/"+runtime.GOARCH || len(release.SHA256) != 64 || strings.Trim(release.SHA256, "0123456789abcdef") != "" || release.Size <= 0 || release.Size > clientupdate.MaxPackageSize {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=release_invalid upgrade_id=%s target=%s release_platform=%s size=%d", upgrade.ID, target, release.Platform, release.Size))
		return "", errors.New("invalid upgrade release")
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return "", err
	}
	client := cfg.Client(configPath, "")
	upgradeDir := filepath.Join(dir, "versions", release.SHA256)
	if err = os.MkdirAll(upgradeDir, 0700); err != nil {
		return "", err
	}
	archive, err := os.CreateTemp(upgradeDir, ".package-")
	if err != nil {
		return "", err
	}
	defer os.Remove(archive.Name())
	pkgURL := strings.TrimRight(client.ManagerURL, "/") + "/api/diagnosis/client/upgrade-package/" + url.PathEscape(upgrade.ID)
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=download_start upgrade_id=%s url=%s expected_size=%d expected_sha256=%s", upgrade.ID, pkgURL, release.Size, release.SHA256))
	dlStart := time.Now()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pkgURL, nil)
	if err != nil {
		archive.Close()
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+client.Token)
	transport := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := transport.Do(request)
	if err != nil {
		archive.Close()
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=download_failed upgrade_id=%s elapsed=%s err=%v", upgrade.ID, time.Since(dlStart).Round(time.Millisecond), err))
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		archive.Close()
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=download_http_error upgrade_id=%s status=%d elapsed=%s", upgrade.ID, response.StatusCode, time.Since(dlStart).Round(time.Millisecond)))
		return "", fmt.Errorf("upgrade download HTTP %d", response.StatusCode)
	}
	n, err := io.Copy(archive, io.LimitReader(response.Body, clientupdate.MaxPackageSize+1))
	closeErr := archive.Close()
	if err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=download_copy_failed upgrade_id=%s bytes=%d err=%v", upgrade.ID, n, err))
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=download_complete upgrade_id=%s bytes=%d elapsed=%s", upgrade.ID, n, time.Since(dlStart).Round(time.Millisecond)))
	if n != release.Size {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=verify_size_mismatch upgrade_id=%s expected=%d actual=%d", upgrade.ID, release.Size, n))
		return "", errors.New("upgrade package size mismatch")
	}
	digest, _, err := clientupdate.Digest(archive.Name())
	if err != nil || digest != release.SHA256 {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=verify_checksum_mismatch upgrade_id=%s expected=%s actual=%s err=%v", upgrade.ID, release.SHA256, digest, err))
		return "", errors.New("upgrade package checksum mismatch")
	}
	binary, err := os.CreateTemp(upgradeDir, ".binary-")
	if err != nil {
		return "", err
	}
	defer os.Remove(binary.Name())
	actual, err := clientupdate.Inspect(archive.Name(), target, binary)
	if err == nil {
		err = binary.Chmod(0700)
	}
	if err == nil {
		err = binary.Sync()
	}
	closeErr = binary.Close()
	if err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=extract_failed upgrade_id=%s err=%v", upgrade.ID, err))
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if actual.Version != release.Version || actual.SHA256 != release.SHA256 {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=verify_manifest_mismatch upgrade_id=%s expected_ver=%s actual_ver=%s", upgrade.ID, release.Version, actual.Version))
		return "", errors.New("upgrade manifest differs from dispatched release")
	}
	candidate := filepath.Join(upgradeDir, clientupdate.BinaryName(target))
	if err = os.Rename(binary.Name(), candidate); err != nil {
		return "", err
	}
	stageManagedScripts(dir, upgradeDir, archive.Name(), target, upgrade.ID)
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := exec.CommandContext(probeCtx, candidate, "version")
	configureUpgradeProbe(probe)
	var output upgradeProbeOutput
	probe.Stdout = &output
	probe.Stderr = &output
	err = probe.Run()
	if err != nil || !strings.Contains(strings.ReplaceAll(output.String(), "\r\n", "\n"), "agent-cli "+release.Version+"\n") {
		snippet := upgradeProbeSnippet(output.String())
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=probe_version_failed upgrade_id=%s err=%v output=%q", upgrade.ID, err, snippet))
		if snippet != "" {
			return "", fmt.Errorf("candidate version probe failed: %s", snippet)
		}
		return "", errors.New("candidate version probe failed")
	}
	probe = exec.CommandContext(probeCtx, candidate, "check", "--config", configPath)
	configureUpgradeProbe(probe)
	var checkOut upgradeProbeOutput
	probe.Stdout = &checkOut
	probe.Stderr = &checkOut
	if err = probe.Run(); err != nil {
		snippet := upgradeProbeSnippet(checkOut.String())
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=probe_config_failed upgrade_id=%s err=%v output=%q", upgrade.ID, err, snippet))
		if snippet != "" {
			return "", fmt.Errorf("candidate configuration self-check failed: %s", snippet)
		}
		return "", errors.New("candidate configuration self-check failed")
	}
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=verify_probes_ok upgrade_id=%s version=%s candidate=%q", upgrade.ID, release.Version, candidate))
	return candidate, nil
}

// Best effort progress; the durable report is retried by the next worker's registration.
func postInstallingReport(ctx context.Context, dir, path string, request upgradeRequest) {
	cfg, err := LoadConfig(path)
	if err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=post_installing_config_err upgrade_id=%s err=%v", request.Upgrade.ID, err))
		return
	}
	client := cfg.Client(path, "")
	report := model.ClientUpgradeReport{
		ID:          request.Upgrade.ID,
		FromVersion: request.Upgrade.PreviousVersion,
		Status:      "installing",
		Message:     "正在下载并校验升级包",
		LogTail:     readUpgradeLogTail(dir, 80, 16*1024),
	}
	raw, _ := json.Marshal(report)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(client.ManagerURL, "/")+"/api/diagnosis/client/upgrade-report", bytes.NewReader(raw))
	if err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=post_installing_req_err upgrade_id=%s err=%v", request.Upgrade.ID, err))
		return
	}
	req.Header.Set("Authorization", "Bearer "+client.Token)
	req.Header.Set("Content-Type", "application/json")
	httpClient := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := httpClient.Do(req)
	if err != nil {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=post_installing_failed upgrade_id=%s err=%v", request.Upgrade.ID, err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=post_installing_http_err upgrade_id=%s status=%d", request.Upgrade.ID, resp.StatusCode))
	}
}

type upgradeProbeOutput struct{ bytes.Buffer }

func (b *upgradeProbeOutput) Write(data []byte) (int, error) {
	if b.Len()+len(data) > 4096 {
		return 0, errors.New("upgrade version probe output too large")
	}
	return b.Buffer.Write(data)
}

func versionDirEntryName(versionsRoot, exePath string) string {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return ""
	}
	absRoot, err := filepath.Abs(versionsRoot)
	if err != nil {
		return ""
	}
	absExeDir, err := filepath.Abs(filepath.Dir(trimmed))
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(absRoot, absExeDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 0 || parts[0] == "" || parts[0] == "." || parts[0] == ".." {
		return ""
	}
	return parts[0]
}

// pruneUpgradeVersionDirs removes obsolete version directories under state/versions,
// always retaining the active/launcher version directories plus at most keepHistory
// most recent historical version directories (prioritizing the immediate rollback target).
func pruneUpgradeVersionDirs(dir, activeExe, previousExe, launcherExe string, keepHistory int) {
	if keepHistory < 0 {
		keepHistory = 0
	}
	versionsRoot := filepath.Join(dir, "versions")
	entries, err := os.ReadDir(versionsRoot)
	if err != nil {
		return
	}

	pinned := map[string]bool{}
	if activeName := versionDirEntryName(versionsRoot, activeExe); activeName != "" {
		pinned[activeName] = true
	}
	if launcherName := versionDirEntryName(versionsRoot, launcherExe); launcherName != "" {
		pinned[launcherName] = true
	}

	type versionDirInfo struct {
		name    string
		modTime time.Time
	}
	dirExists := make(map[string]bool, len(entries))
	var candidates []versionDirInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		dirExists[name] = true
		if pinned[name] {
			continue
		}
		var modTime time.Time
		if info, infoErr := entry.Info(); infoErr == nil {
			modTime = info.ModTime()
		}
		candidates = append(candidates, versionDirInfo{name: name, modTime: modTime})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].name > candidates[j].name
	})

	historyKept := map[string]bool{}
	if keepHistory > 0 {
		if prevName := versionDirEntryName(versionsRoot, previousExe); prevName != "" && !pinned[prevName] && dirExists[prevName] {
			historyKept[prevName] = true
		}
		for _, cand := range candidates {
			if len(historyKept) >= keepHistory {
				break
			}
			historyKept[cand.name] = true
		}
	}

	var kept, removed []string
	failed := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if pinned[name] || historyKept[name] {
			kept = append(kept, name)
			continue
		}
		if rmErr := os.RemoveAll(filepath.Join(versionsRoot, name)); rmErr != nil {
			failed++
			continue
		}
		removed = append(removed, name)
	}
	sort.Strings(kept)
	sort.Strings(removed)
	appendUpgradeLog(dir, fmt.Sprintf("[UpgradeSupervisor] stage=prune_versions keep_history=%d kept=%v removed=%v failed=%d", keepHistory, kept, removed, failed))
}
