package agentcli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
)

type daemonAddress struct {
	Address string `json:"address"`
	Token   string `json:"token"`
}
type Status struct {
	SupervisorPID int                         `json:"supervisor_pid,omitempty"`
	HealthyAt     time.Time                   `json:"healthy_at,omitempty"`
	Agents        []model.DiagnosisCapability `json:"agents,omitempty"`

	PID         int                          `json:"pid"`
	Started     time.Time                    `json:"started"`
	State       string                       `json:"state"`
	Version     string                       `json:"version"`
	LastError   string                       `json:"last_error,omitempty"`
	ActiveTasks []diagnosisclient.ActiveTask `json:"active_tasks,omitempty"`

	ForwardingActive bool                   `json:"forwarding_active,omitempty"`
	ForwardListen    string                 `json:"forward_listen,omitempty"`
	ForwardPort      int                    `json:"forward_port,omitempty"`
	ForwardedClients int                    `json:"forwarded_clients,omitempty"`
	ForwardRoutes    []ClientRoute          `json:"forward_routes,omitempty"`
	ManagedProcesses []ManagedProcessStatus `json:"managed_processes,omitempty"`
}

func stateDirectory(path string) (string, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return "", err
	}
	return cfg.StatePath(path), nil
}

func Control(path, op string) (Status, error) {
	var status Status
	dir, err := stateDirectory(path)
	if err != nil {
		return status, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "daemon.json"))
	if err != nil {
		return status, fmt.Errorf("daemon is not running")
	}
	var address daemonAddress
	if json.Unmarshal(data, &address) != nil {
		return status, fmt.Errorf("invalid daemon state")
	}
	host, _, err := net.SplitHostPort(address.Address)
	if err != nil || host != "127.0.0.1" {
		return status, fmt.Errorf("invalid local daemon address")
	}
	method := http.MethodGet
	if op == "stop" {
		method = http.MethodPost
	}
	req, err := http.NewRequest(method, "http://"+address.Address+"/"+op, bytes.NewReader(nil))
	if err != nil {
		return status, err
	}
	req.Header.Set("Authorization", "Bearer "+address.Token)
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return status, fmt.Errorf("daemon is not running")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return status, fmt.Errorf("local daemon rejected control request")
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64000)).Decode(&status)
	return status, err
}

// QueryTasks queries the running daemon for active diagnosis tasks and overall status.
func QueryTasks(path string) ([]diagnosisclient.ActiveTask, Status, error) {
	st, err := Control(path, "status")
	if err != nil {
		return nil, st, err
	}
	if st.ActiveTasks == nil {
		st.ActiveTasks = []diagnosisclient.ActiveTask{}
	}
	return st.ActiveTasks, st, nil
}

// QueryProcs queries the running daemon for supervised sidecar process statuses.
func QueryProcs(path string) ([]ManagedProcessStatus, error) {
	st, err := Control(path, "status")
	if err != nil {
		return nil, err
	}
	if st.ManagedProcesses == nil {
		return []ManagedProcessStatus{}, nil
	}
	return st.ManagedProcesses, nil
}

// ControlProc sends a start/stop/restart/reload command for managed sidecars to the local daemon.
func ControlProc(path, op, name string) ([]ManagedProcessStatus, error) {
	dir, err := stateDirectory(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "daemon.json"))
	if err != nil {
		return nil, fmt.Errorf("daemon is not running")
	}
	var address daemonAddress
	if json.Unmarshal(data, &address) != nil {
		return nil, fmt.Errorf("invalid daemon state")
	}
	host, _, err := net.SplitHostPort(address.Address)
	if err != nil || host != "127.0.0.1" {
		return nil, fmt.Errorf("invalid local daemon address")
	}
	endpoint := "http://" + address.Address + "/procs/" + op
	if name != "" {
		endpoint += "?name=" + strings.TrimSpace(name)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(nil))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+address.Token)
	httpClient := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("daemon control request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("daemon rejected %s: %s", op, strings.TrimSpace(string(body)))
	}
	var out []ManagedProcessStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256000)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// QueryRoutes queries the running daemon for current client forwarding routes and overall status.
func QueryRoutes(path string) ([]ClientRoute, Status, error) {
	st, err := Control(path, "status")
	if err != nil {
		return nil, st, err
	}
	if st.ForwardRoutes == nil {
		st.ForwardRoutes = []ClientRoute{}
	}
	return st.ForwardRoutes, st, nil
}

// QueryStorage returns disk capacity and task workspace consumption for the client.
func QueryStorage(path string) (*diagnosisclient.ClientStorageReport, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	stateDir := cfg.StatePath(path)
	var activeMap map[string]bool
	if tasks, _, err := QueryTasks(path); err == nil && len(tasks) > 0 {
		activeMap = make(map[string]bool)
		for _, t := range tasks {
			if t.SessionID != "" {
				activeMap[t.SessionID] = true
			}
			activeMap[t.RunID] = true
		}
	}
	return diagnosisclient.InspectStorage(stateDir, activeMap)
}

// CleanStorage cleans task workspaces subject to active task protection.
func CleanStorage(path string, opts diagnosisclient.CleanOptions) (*diagnosisclient.CleanResult, error) {
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	stateDir := cfg.StatePath(path)
	if opts.ActiveInstanceIDs == nil {
		opts.ActiveInstanceIDs = make(map[string]bool)
	}
	if tasks, _, err := QueryTasks(path); err == nil && len(tasks) > 0 {
		for _, t := range tasks {
			if t.SessionID != "" {
				opts.ActiveInstanceIDs[t.SessionID] = true
			}
			opts.ActiveInstanceIDs[t.RunID] = true
		}
	}
	return diagnosisclient.CleanTaskWorkspaces(stateDir, opts)
}

func Start(path string) error {
	if _, err := Control(path, "status"); err == nil {
		return fmt.Errorf("daemon already running")
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return err
	}
	c := cfg.Client(path, "")
	if err = c.Validate(); err != nil {
		return err
	}
	dir := cfg.StatePath(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "launcher.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "run", "--config", path)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Dir = filepath.Dir(path)
	detachDaemon(cmd)
	if err = cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	for n := 0; n < 50; n++ {
		if status, e := Control(path, "status"); e == nil && (status.PID == pid || status.SupervisorPID == pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become ready; inspect %s", filepath.Join(dir, "launcher.log"))
}

func Stop(path string) error {
	if _, err := Control(path, "stop"); err != nil {
		return err
	}
	for n := 0; n < 60; n++ {
		if _, err := Control(path, "status"); err != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon is still stopping")
}

func RunDaemon(parent context.Context, path, version string) error {
	return runDaemon(parent, path, version, false)
}
func RunUpgradeWorker(parent context.Context, path, version string) error {
	return runDaemon(parent, path, version, true)
}
func isUpgradeTrial(supervised bool) bool {
	return supervised && strings.TrimSpace(os.Getenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID")) != ""
}

func runDaemon(parent context.Context, path, version string, supervised bool) error {
	cfg, err := LoadConfig(path)
	if err != nil {
		return err
	}
	client := cfg.Client(path, version)
	if err = client.Validate(); err != nil {
		return err
	}
	dir := cfg.StatePath(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := bolt.Open(filepath.Join(dir, "daemon.lock"), 0600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return fmt.Errorf("daemon already running or state locked")
	}
	defer lock.Close()
	logs, err := openLog(dir)
	if err != nil {
		return err
	}
	defer logs.Close()
	client.Logger = log.New(console.NewWriter(logs), "", 0)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	var key [32]byte
	if _, err = rand.Read(key[:]); err != nil {
		listener.Close()
		return err
	}
	address := daemonAddress{Address: listener.Addr().String(), Token: hex.EncodeToString(key[:])}
	data, _ := json.Marshal(address)
	stateFile := filepath.Join(dir, "daemon.json")
	if err = os.WriteFile(stateFile, data, 0600); err != nil {
		listener.Close()
		return err
	}
	defer os.Remove(stateFile)
	var mu sync.Mutex
	stoppedByControl := false
	status := Status{PID: os.Getpid(), Started: time.Now().UTC(), State: "starting", Version: version}
	client.OnState = func(state string) { mu.Lock(); status.State = state; mu.Unlock() }
	client.OnRegistrationError = func(regErr error) {
		mu.Lock()
		if regErr != nil {
			status.LastError = regErr.Error()
		} else {
			status.LastError = ""
		}
		mu.Unlock()
	}
	var relaySrv *RelayServer
	if cfg.EnableForwarding {
		listenAddr := fmt.Sprintf("%s:%d", cfg.GetForwardListen(), cfg.GetForwardPort())
		if strings.Contains(cfg.ForwardListen, ":") {
			listenAddr = cfg.ForwardListen
		}
		relaySrv = NewRelayServer(cfg.ManagerURL, listenAddr, client.Logger)
		if err = relaySrv.Start(); err != nil {
			return fmt.Errorf("starting relay server: %w", err)
		}
		defer func() {
			rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer rCancel()
			_ = relaySrv.Shutdown(rCtx)
		}()
		actualListen := cfg.GetForwardListen()
		actualPort := cfg.GetForwardPort()
		if h, pStr, err := net.SplitHostPort(relaySrv.Addr()); err == nil {
			actualListen = h
			if p, err := strconv.Atoi(pStr); err == nil {
				actualPort = p
			}
		}
		mu.Lock()
		status.ForwardingActive = true
		status.ForwardListen = actualListen
		status.ForwardPort = actualPort
		mu.Unlock()
	}
	var supervisor *ProcessSupervisor
	if !isUpgradeTrial(supervised) {
		absCfgPath, _ := filepath.Abs(path)
		selfExe, _ := os.Executable()
		sup, supErr := NewProcessSupervisor(cfg.ManagedProcesses, SupervisorVars{
			SelfExe:    selfExe,
			ManagerURL: cfg.ManagerURL,
			ConfigDir:  filepath.Dir(absCfgPath),
			StateDir:   cfg.StatePath(path),
		}, client.Logger)
		if supErr != nil {
			return fmt.Errorf("invalid managed_processes config: %w", supErr)
		}
		supervisor = sup
		supervisor.Start(ctx)
		defer supervisor.Stop()
	}
	if supervised {
		status.SupervisorPID = os.Getppid()
		trialID := os.Getenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID")
		var lastTrialLogAt time.Time
		var lastTrialApproved *bool
		if trialID != "" {
			client.Logger.Printf("[UpgradeTrial] worker started (trial_id=%s, pid=%d, version=%s, listen=%s)", trialID, os.Getpid(), version, address.Address)
		}
		client.OnRegistered = func(rt model.DiagnosisRuntime) {
			if rt.Approved {
				mu.Lock()
				status.HealthyAt = time.Now().UTC()
				status.Agents = rt.Agents
				mu.Unlock()
			}
			if trialID != "" {
				now := time.Now()
				avail := 0
				for _, a := range rt.Agents {
					if a.Available || a.APIForward {
						avail++
					}
				}
				if lastTrialApproved == nil || *lastTrialApproved != rt.Approved || now.Sub(lastTrialLogAt) >= 15*time.Second {
					approved := rt.Approved
					lastTrialApproved = &approved
					lastTrialLogAt = now
					client.Logger.Printf("[UpgradeTrial] registration heartbeat (trial_id=%s, approved=%t, agents=%d/%d)", trialID, rt.Approved, avail, len(rt.Agents))
				}
			}
		}
		var cachedReport *model.ClientUpgradeReport
		if trialID != "" {
			cachedReport = &model.ClientUpgradeReport{ID: trialID, Status: "verifying"}
		}
		selfExe, _ := os.Executable()
		var reconcileMu sync.Mutex
		reconciled := false
		tryWorkerReconcile := func() {
			reconcileMu.Lock()
			if reconciled {
				reconcileMu.Unlock()
				return
			}
			reconcileMu.Unlock()
			if reconcileWorkerUpgradeState(dir, selfExe) {
				reconcileMu.Lock()
				reconciled = true
				reconcileMu.Unlock()
			}
		}
		go tryWorkerReconcile()
		client.UpgradeReport = func() *model.ClientUpgradeReport {
			var report model.ClientUpgradeReport
			if readUpgradeJSON(filepath.Join(dir, "upgrade-report.json"), &report) == nil && (trialID == "" || report.ID == trialID) {
				cachedReport = &report
			}
			if cachedReport != nil && cachedReport.Status == "succeeded" {
				go tryWorkerReconcile()
			}
			if cachedReport == nil {
				return nil
			}
			out := *cachedReport
			out.LogTail = readUpgradeLogTail(dir, 80, 16*1024)
			return &out
		}
		client.OnUpgrade = func(ctx context.Context, upgrade *model.ClientUpgrade) error {
			mu.Lock()
			baseline := append([]model.DiagnosisCapability(nil), status.Agents...)
			mu.Unlock()
			request := upgradeRequest{Upgrade: *upgrade, Agents: baseline}
			request.Upgrade.PreviousVersion = version
			if err := writeUpgradeJSON(filepath.Join(dir, "upgrade-request.json"), request); err != nil {
				client.Logger.Printf("[UpgradeWorker] stage=request_persist_failed upgrade_id=%s err=%v", upgrade.ID, err)
				return err
			}
			client.Logger.Printf("[UpgradeWorker] stage=request_persisted upgrade_id=%s from=%s to=%s baseline_agents=%d", upgrade.ID, request.Upgrade.PreviousVersion, upgrade.Release.Version, len(baseline))
			return ErrUpgradeRequested
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+address.Token)) != 1 {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/storage" && r.Method == "GET" {
			activeMap := make(map[string]bool)
			for _, t := range client.GetActiveTasks() {
				if t.SessionID != "" {
					activeMap[t.SessionID] = true
				}
				activeMap[t.RunID] = true
			}
			report, repErr := diagnosisclient.InspectStorage(cfg.StatePath(path), activeMap)
			if repErr != nil {
				http.Error(w, repErr.Error(), 500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(report)
			return
		}
		if (r.URL.Path == "/storage/clean" || r.URL.Path == "/clean") && r.Method == "POST" {
			var opts diagnosisclient.CleanOptions
			_ = json.NewDecoder(io.LimitReader(r.Body, 16000)).Decode(&opts)
			if opts.ActiveInstanceIDs == nil {
				opts.ActiveInstanceIDs = make(map[string]bool)
			}
			for _, t := range client.GetActiveTasks() {
				if t.SessionID != "" {
					opts.ActiveInstanceIDs[t.SessionID] = true
				}
				opts.ActiveInstanceIDs[t.RunID] = true
			}
			res, cleanErr := diagnosisclient.CleanTaskWorkspaces(cfg.StatePath(path), opts)
			if cleanErr != nil {
				http.Error(w, cleanErr.Error(), 500)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(res)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/procs/") && r.Method == http.MethodPost {
			if supervisor == nil {
				http.Error(w, "managed processes are disabled during supervised upgrade trials", http.StatusConflict)
				return
			}
			op := strings.TrimPrefix(r.URL.Path, "/procs/")
			name := strings.TrimSpace(r.URL.Query().Get("name"))
			var opErr error
			switch op {
			case "start":
				opErr = supervisor.StartOne(name)
			case "stop":
				opErr = supervisor.StopOne(name)
			case "restart":
				opErr = supervisor.RestartOne(name)
			case "reload":
				reloadedCfg, loadErr := LoadConfig(path)
				if loadErr != nil {
					opErr = loadErr
				} else {
					opErr = supervisor.Reload(reloadedCfg.ManagedProcesses)
				}
			default:
				http.Error(w, "unknown proc action", http.StatusNotFound)
				return
			}
			if opErr != nil {
				http.Error(w, opErr.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(supervisor.Statuses())
			return
		}
		if (r.URL.Path != "/status" && r.URL.Path != "/tasks" && r.URL.Path != "/task" && r.URL.Path != "/routes" && r.URL.Path != "/procs" || r.Method != "GET") && (r.URL.Path != "/stop" || r.Method != "POST") {
			w.WriteHeader(404)
			return
		}
		mu.Lock()
		status.ActiveTasks = client.GetActiveTasks()
		if supervisor != nil {
			status.ManagedProcesses = supervisor.Statuses()
		}
		if relaySrv != nil && relaySrv.Router != nil {
			status.ForwardingActive = true
			if h, pStr, err := net.SplitHostPort(relaySrv.Addr()); err == nil {
				status.ForwardListen = h
				if p, err := strconv.Atoi(pStr); err == nil {
					status.ForwardPort = p
				}
			}
			status.ForwardRoutes = relaySrv.Router.GetRoutes()
			status.ForwardedClients = len(status.ForwardRoutes)
		}
		snapshot := status
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/procs" {
			procs := snapshot.ManagedProcesses
			if procs == nil {
				procs = []ManagedProcessStatus{}
			}
			_ = json.NewEncoder(w).Encode(procs)
			return
		}
		if r.URL.Path == "/routes" {
			routes := snapshot.ForwardRoutes
			if routes == nil {
				routes = []ClientRoute{}
			}
			_ = json.NewEncoder(w).Encode(routes)
			return
		}
		if r.URL.Path == "/tasks" || r.URL.Path == "/task" {
			tasks := snapshot.ActiveTasks
			if tasks == nil {
				tasks = []diagnosisclient.ActiveTask{}
			}
			_ = json.NewEncoder(w).Encode(tasks)
			return
		}
		_ = json.NewEncoder(w).Encode(snapshot)
		if r.URL.Path == "/stop" {
			mu.Lock()
			stoppedByControl = true
			mu.Unlock()
			cancel()
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second}
	go func() {
		if e := server.Serve(listener); e != nil && e != http.ErrServerClosed {
			log.Print("[AgentCLI] control listener stopped")
			cancel()
		}
	}()
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				err = fmt.Errorf("daemon panic: %v", rec)
				if client.Logger != nil {
					client.Logger.Printf("[AgentCLI] daemon panic recovered (version=%s): %v", version, rec)
				}
			}
		}()
		err = client.Run(ctx)
	}()
	shutdown, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer closeCancel()
	_ = server.Shutdown(shutdown)
	mu.Lock()
	explicitStop := stoppedByControl
	mu.Unlock()
	if supervised && os.Getenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID") != "" {
		client.Logger.Printf("[UpgradeTrial] worker exiting (trial_id=%s, explicit_stop=%t, err=%v)", os.Getenv("DISTLOG_AGENT_UPGRADE_TRIAL_ID"), explicitStop, err)
	}
	if client.Logger != nil {
		client.Logger.Printf("[AgentCLI] daemon exiting (version=%s, supervised=%t, explicit_stop=%t, ctx_err=%v, err=%v)", version, supervised, explicitStop, ctx.Err(), err)
	}
	if supervised && explicitStop {
		return ErrDaemonStopped
	}
	return err
}
