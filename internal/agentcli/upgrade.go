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
	"strings"
	"time"

	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var ErrUpgradeRequested = errors.New("client upgrade requested")
var ErrDaemonStopped = errors.New("client stopped by local control")

const upgradeObservation = 60 * time.Second
const upgradeDeadline = 240 * time.Second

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

// RunSupervised retains a stable launcher (including Windows SCM/systemd's PID).
// Workers run from immutable version directories, never replacing an in-use .exe.
type supervisorOptions struct {
	executable                      string
	interval, observation, deadline time.Duration
}

func RunSupervised(ctx context.Context, path, version string) error {
	return runSupervised(ctx, path, version, supervisorOptions{interval: time.Second, observation: upgradeObservation, deadline: upgradeDeadline})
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
	lock, err := bolt.Open(filepath.Join(dir, "supervisor.lock"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return fmt.Errorf("supervisor already running: %w", err)
	}
	defer lock.Close()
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
	statePath := filepath.Join(dir, "upgrade-state.json")
	state := upgradeState{Active: exe}
	if err = readUpgradeJSON(statePath, &state); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read upgrade state: %w", err)
	}
	if state.Active == "" {
		return errors.New("invalid active executable")
	}
	rollback := func(reason string) error {
		if state.Previous == "" {
			return errors.New("rollback executable unavailable")
		}
		appendUpgradeAuditLog(dir, fmt.Sprintf("[UpgradeSupervisor] decision=rolled_back reason=%q", reason))
		state.Active = state.Previous
		state.Previous = ""
		state.Trial = false
		// Persist the report first: after a power loss, startup retries the rollback.
		if err := writeUpgradeReport(dir, state.Request, "rolled_back", reason); err != nil {
			return err
		}
		return writeUpgradeJSON(statePath, state)
	}
	if state.Trial {
		if err = rollback("升级验证期间进程或主机中断，已恢复旧版本"); err != nil {
			return err
		}
	}
	// Complete an interrupted report write after a committed healthy version.
	if !state.Trial && state.Previous != "" && state.Request != nil {
		var report model.ClientUpgradeReport
		if readUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), &report) != nil || report.Status == "verifying" {
			if err = writeUpgradeReport(dir, state.Request, "succeeded", "新版健康检查已完成"); err != nil {
				return err
			}
		}
	}
	for ctx.Err() == nil {
		if _, err = os.Stat(state.Active); err != nil {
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
			if state.Previous != "" {
				if err = rollback("新版启动失败：" + err.Error()); err != nil {
					return err
				}
				continue
			}
			return err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		started := time.Now()
		healthySince := time.Time{}
		lastHealthyAt := time.Time{}
		var lastStatus Status
		var lastControlErr error
		ticker := time.NewTicker(options.interval)
		var exitErr error
		reason := ""
		finished := false
		for !finished {
			select {
			case <-ctx.Done():
				stopUpgradeWorker(path, cmd, done)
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
						stopUpgradeWorker(path, cmd, done)
						finished = true
						continue
					}
					if time.Since(st.HealthyAt) <= 90*time.Second {
						lastHealthyAt = st.HealthyAt
						if healthySince.IsZero() {
							healthySince = time.Now()
						}
						if time.Since(healthySince) >= options.observation {
							// Commit only after sustained healthy registrations and capability parity.
							state.Trial = false
							if e = writeUpgradeJSON(statePath, state); e != nil {
								stopUpgradeWorker(path, cmd, done)
								cleanup()
								ticker.Stop()
								return e
							}
							if e = writeUpgradeReport(dir, state.Request, "succeeded", "新版已通过启动、连接与执行器健康检查"); e != nil {
								stopUpgradeWorker(path, cmd, done)
								cleanup()
								ticker.Stop()
								return e
							}
							appendUpgradeAuditLog(dir, fmt.Sprintf("[UpgradeSupervisor] decision=succeeded elapsed=%s", time.Since(started).Round(time.Second)))
						}
					} else {
						healthySince = time.Time{}
					}
				} else if e == nil || (!lastHealthyAt.IsZero() && time.Since(lastHealthyAt) > 90*time.Second) {
					// Do not reset observation progress on a single transient Control() timeout/error
					// while the last observed HealthyAt is still within the freshness window.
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
					stopUpgradeWorker(path, cmd, done)
					finished = true
				}
			}
		}
		ticker.Stop()
		cleanup()
		if ctx.Err() != nil {
			return nil
		}
		var code *exec.ExitError
		requested := errors.As(exitErr, &code) && code.ExitCode() == 75
		if reason == "" && code != nil && code.ExitCode() == 76 {
			return nil
		}
		if reason == "" && exitErr == nil && state.Previous != "" {
			reason = "新版未经停止请求便退出"
		}
		if requested {
			var request upgradeRequest
			if err = readUpgradeJSON(filepath.Join(dir, "upgrade-request.json"), &request); err != nil {
				return err
			}
			os.Remove(filepath.Join(dir, "upgrade-request.json"))
			// A terminal report for the same ID is never reapplied after reconnect/restart.
			var last model.ClientUpgradeReport
			if readUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), &last) == nil && last.ID == request.Upgrade.ID && (last.Status == "failed" || last.Status == "rolled_back" || last.Status == "succeeded") {
				continue
			}
			if err = writeUpgradeReport(dir, &request, "installing", "正在下载并校验升级包"); err != nil {
				return err
			}
			postInstallingReport(ctx, path, request)
			candidate, e := prepareClientUpgrade(ctx, path, dir, request.Upgrade)
			if e != nil {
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
func stopUpgradeWorker(path string, cmd *exec.Cmd, done <-chan error) {
	_, _ = Control(path, "stop")
	select {
	case <-done:
		return
	case <-time.After(30 * time.Second):
	}
	_ = cmd.Process.Kill()
	<-done
}
func upgradeHealthFailure(st Status, request *upgradeRequest) string {
	if request == nil || strings.TrimPrefix(st.Version, "v") != strings.TrimPrefix(request.Upgrade.Release.Version, "v") {
		return "新版上报版本与升级目标不一致"
	}
	available := map[string]model.DiagnosisCapability{}
	for _, agent := range st.Agents {
		available[agent.ID] = agent
	}
	for _, agent := range request.Agents {
		candidate, ok := available[agent.ID]
		if (agent.Available || agent.APIForward) && (!ok || candidate.Kind != agent.Kind || (agent.Available && !candidate.Available) || (agent.APIForward && !candidate.APIForward) || (agent.APIStream && !candidate.APIStream)) {
			return "升级后执行器不可用：" + agent.ID
		}
	}
	return ""
}
func prepareClientUpgrade(ctx context.Context, configPath, dir string, upgrade model.ClientUpgrade) (string, error) {
	release := upgrade.Release
	target := runtime.GOOS + "-" + runtime.GOARCH
	if release.Platform != runtime.GOOS+"/"+runtime.GOARCH || len(release.SHA256) != 64 || strings.Trim(release.SHA256, "0123456789abcdef") != "" || release.Size <= 0 || release.Size > clientupdate.MaxPackageSize {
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(client.ManagerURL, "/")+"/api/diagnosis/client/upgrade-package/"+url.PathEscape(upgrade.ID), nil)
	if err != nil {
		archive.Close()
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+client.Token)
	transport := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := transport.Do(request)
	if err != nil {
		archive.Close()
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		archive.Close()
		return "", fmt.Errorf("upgrade download HTTP %d", response.StatusCode)
	}
	n, err := io.Copy(archive, io.LimitReader(response.Body, clientupdate.MaxPackageSize+1))
	closeErr := archive.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n != release.Size {
		return "", errors.New("upgrade package size mismatch")
	}
	digest, _, err := clientupdate.Digest(archive.Name())
	if err != nil || digest != release.SHA256 {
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
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if actual.Version != release.Version || actual.SHA256 != release.SHA256 {
		return "", errors.New("upgrade manifest differs from dispatched release")
	}
	candidate := filepath.Join(upgradeDir, clientupdate.BinaryName(target))
	if err = os.Rename(binary.Name(), candidate); err != nil {
		return "", err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := exec.CommandContext(probeCtx, candidate, "version")
	configureUpgradeProbe(probe)
	var output upgradeProbeOutput
	probe.Stdout = &output
	probe.Stderr = &output
	err = probe.Run()
	if err != nil || !strings.Contains(strings.ReplaceAll(output.String(), "\r\n", "\n"), "agent-cli "+release.Version+"\n") {
		return "", errors.New("candidate version probe failed")
	}
	probe = exec.CommandContext(probeCtx, candidate, "check", "--config", configPath)
	configureUpgradeProbe(probe)
	if err = probe.Run(); err != nil {
		return "", errors.New("candidate configuration self-check failed")
	}
	return candidate, nil
}

// Best effort progress; the durable report is retried by the next worker's registration.
func postInstallingReport(ctx context.Context, path string, request upgradeRequest) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return
	}
	client := cfg.Client(path, "")
	report := model.ClientUpgradeReport{ID: request.Upgrade.ID, FromVersion: request.Upgrade.PreviousVersion, Status: "installing", Message: "正在下载并校验升级包"}
	raw, _ := json.Marshal(report)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(client.ManagerURL, "/")+"/api/diagnosis/client/upgrade-report", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+client.Token)
	req.Header.Set("Content-Type", "application/json")
	httpClient := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := httpClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

type upgradeProbeOutput struct{ bytes.Buffer }

func (b *upgradeProbeOutput) Write(data []byte) (int, error) {
	if b.Len()+len(data) > 4096 {
		return 0, errors.New("upgrade version probe output too large")
	}
	return b.Buffer.Write(data)
}
