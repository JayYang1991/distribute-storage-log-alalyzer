package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultStopGraceSec        = 10
	defaultSidecarMaxLogBytes  = 10 << 20 // 10 MiB
	sidecarBackoffMin          = 1 * time.Second
	sidecarBackoffMax          = 60 * time.Second
	sidecarStableResetDuration = 60 * time.Second
)

var validSidecarNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ManagedProcessStatus reports the live runtime state of a supervised sidecar process.
type ManagedProcessStatus struct {
	Name         string    `json:"name"`
	Enabled      bool      `json:"enabled"`
	Command      string    `json:"command"`
	PID          int       `json:"pid,omitempty"`
	State        string    `json:"state"` // stopped | starting | running | backoff | failed | exited
	Restarts     int       `json:"restarts,omitempty"`
	StartedAt    time.Time `json:"started_at,omitempty"`
	LastExitCode *int      `json:"last_exit_code,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	LogFile      string    `json:"log_file,omitempty"`
}

// ValidateManagedProcesses checks names, commands, and restart policies strictly.
func ValidateManagedProcesses(items []ManagedProcessConfig) error {
	seen := make(map[string]struct{}, len(items))
	for i, it := range items {
		name := strings.TrimSpace(it.Name)
		if !validSidecarNameRe.MatchString(name) {
			return fmt.Errorf("managed_processes[%d].name %q is invalid (must match %s)", i, it.Name, validSidecarNameRe.String())
		}
		if _, dup := seen[name]; dup {
			return fmt.Errorf("duplicate managed_processes name %q", name)
		}
		seen[name] = struct{}{}
		if strings.TrimSpace(it.Command) == "" {
			return fmt.Errorf("managed_processes[%d] (%s): command is required", i, name)
		}
		switch strings.ToLower(strings.TrimSpace(it.RestartPolicy)) {
		case "", "on_failure", "always", "never":
		default:
			return fmt.Errorf("managed_processes[%d] (%s): invalid restart_policy %q (allowed: always | on_failure | never)", i, name, it.RestartPolicy)
		}
		if it.MaxRestarts < 0 {
			return fmt.Errorf("managed_processes[%d] (%s): max_restarts must be >= 0", i, name)
		}
		if it.StopGraceSec < 0 {
			return fmt.Errorf("managed_processes[%d] (%s): stop_grace_sec must be >= 0", i, name)
		}
	}
	return nil
}

type SupervisorVars struct {
	SelfExe    string
	ManagerURL string
	ConfigDir  string
	StateDir   string
}

func (v SupervisorVars) Expand(s string) string {
	r := strings.NewReplacer(
		"${SELF_EXE}", v.SelfExe,
		"${MANAGER_URL}", v.ManagerURL,
		"${CONFIG_DIR}", v.ConfigDir,
		"${STATE_DIR}", v.StateDir,
	)
	return r.Replace(s)
}

type rotatingLogFile struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	f        *os.File
	size     int64
}

func newRotatingLogFile(path string, maxBytes int64) (*rotatingLogFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	var sz int64
	if err == nil {
		sz = info.Size()
	}
	if maxBytes <= 0 {
		maxBytes = defaultSidecarMaxLogBytes
	}
	return &rotatingLogFile{path: path, maxBytes: maxBytes, f: f, size: sz}, nil
}

func (r *rotatingLogFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, errors.New("log file closed")
	}
	if r.size+int64(len(p)) > r.maxBytes && r.size > 0 {
		_ = r.f.Close()
		_ = os.Rename(r.path, r.path+".1")
		nf, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			r.f = nil
			return 0, err
		}
		r.f = nf
		r.size = 0
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingLogFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

type supervisedProc struct {
	cfg      ManagedProcessConfig
	vars     SupervisorVars
	logger   *log.Logger
	logPath  string
	stopOnce sync.Once

	mu           sync.Mutex
	cmd          *exec.Cmd
	cancel       context.CancelFunc
	done         chan struct{}
	wantRunning  bool
	state        string
	pid          int
	restarts     int
	startedAt    time.Time
	lastExitCode *int
	lastError    string

	// Test hooks for deterministic fast backoff tests.
	backoffMin  time.Duration
	backoffMax  time.Duration
	stableReset time.Duration
}

func (p *supervisedProc) status() ManagedProcessStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	var code *int
	if p.lastExitCode != nil {
		v := *p.lastExitCode
		code = &v
	}
	return ManagedProcessStatus{
		Name:         p.cfg.Name,
		Enabled:      p.cfg.IsEnabled(),
		Command:      p.vars.Expand(p.cfg.Command),
		PID:          p.pid,
		State:        p.state,
		Restarts:     p.restarts,
		StartedAt:    p.startedAt,
		LastExitCode: code,
		LastError:    p.lastError,
		LogFile:      p.logPath,
	}
}

func (p *supervisedProc) start(parent context.Context) {
	p.mu.Lock()
	if p.wantRunning && p.done != nil {
		select {
		case <-p.done:
		default:
			p.mu.Unlock()
			return
		}
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	p.cancel = cancel
	p.done = done
	p.wantRunning = true
	p.state = "starting"
	p.lastError = ""
	p.mu.Unlock()

	go p.loop(ctx, done)
}

func (p *supervisedProc) stop() {
	p.mu.Lock()
	cancel := p.cancel
	done := p.done
	cmd := p.cmd
	p.wantRunning = false
	grace := time.Duration(p.cfg.StopGraceSec) * time.Second
	if grace <= 0 {
		grace = defaultStopGraceSec * time.Second
	}
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		signalSidecarGraceful(cmd)
		timer := time.NewTimer(grace)
		defer timer.Stop()
		if done != nil {
			select {
			case <-done:
				return
			case <-timer.C:
				killSidecarTree(cmd)
				<-done
				return
			}
		}
	}
	if done != nil {
		<-done
	}
}

func (p *supervisedProc) buildEnv() []string {
	env := os.Environ()
	for _, key := range p.cfg.EnvFrom {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	keys := make([]string, 0, len(p.cfg.Env))
	for k := range p.cfg.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+p.vars.Expand(p.cfg.Env[k]))
	}
	return env
}

func (p *supervisedProc) loop(ctx context.Context, done chan struct{}) {
	defer func() {
		p.mu.Lock()
		p.cmd = nil
		p.pid = 0
		if p.state == "running" || p.state == "starting" || p.state == "backoff" {
			p.state = "stopped"
		}
		p.mu.Unlock()
		close(done)
	}()

	policy := strings.ToLower(strings.TrimSpace(p.cfg.RestartPolicy))
	if policy == "" {
		policy = "on_failure"
	}
	bMin := p.backoffMin
	if bMin <= 0 {
		bMin = sidecarBackoffMin
	}
	bMax := p.backoffMax
	if bMax <= 0 {
		bMax = sidecarBackoffMax
	}
	stableReset := p.stableReset
	if stableReset <= 0 {
		stableReset = sidecarStableResetDuration
	}
	backoff := bMin
	consecutiveRestarts := 0

	logWriter, logErr := newRotatingLogFile(p.logPath, defaultSidecarMaxLogBytes)
	if logErr != nil {
		p.mu.Lock()
		p.state = "failed"
		p.lastError = "open log file: " + logErr.Error()
		p.mu.Unlock()
		if p.logger != nil {
			p.logger.Printf("[Sidecar:%s] failed to open log file %s: %v", p.cfg.Name, p.logPath, logErr)
		}
		return
	}
	defer logWriter.Close()

	for {
		if ctx.Err() != nil {
			return
		}
		cmdPath := p.vars.Expand(strings.TrimSpace(p.cfg.Command))
		args := make([]string, len(p.cfg.Args))
		for i, a := range p.cfg.Args {
			args[i] = p.vars.Expand(a)
		}
		cmd := exec.Command(cmdPath, args...)
		prepareSidecarCmd(cmd)
		if wd := strings.TrimSpace(p.cfg.WorkDir); wd != "" {
			cmd.Dir = p.vars.Expand(wd)
		}
		cmd.Env = p.buildEnv()
		cmd.Stdout = io.Writer(logWriter)
		cmd.Stderr = io.Writer(logWriter)

		startedAt := time.Now().UTC()
		if err := cmd.Start(); err != nil {
			p.mu.Lock()
			p.lastError = err.Error()
			p.state = "backoff"
			p.mu.Unlock()
			if p.logger != nil {
				p.logger.Printf("[Sidecar:%s] start failed: %v", p.cfg.Name, err)
			}
			if policy == "never" {
				p.mu.Lock()
				p.state = "failed"
				p.mu.Unlock()
				return
			}
		} else {
			p.mu.Lock()
			p.cmd = cmd
			p.pid = cmd.Process.Pid
			p.startedAt = startedAt
			p.state = "running"
			p.lastError = ""
			p.mu.Unlock()
			if p.logger != nil {
				p.logger.Printf("[Sidecar:%s] started (pid=%d, cmd=%s)", p.cfg.Name, cmd.Process.Pid, cmdPath)
			}

			waitErr := cmd.Wait()
			uptime := time.Since(startedAt)
			exitCode := 0
			if cmd.ProcessState != nil {
				exitCode = cmd.ProcessState.ExitCode()
			}
			p.mu.Lock()
			p.cmd = nil
			p.pid = 0
			p.lastExitCode = &exitCode
			if waitErr != nil {
				p.lastError = waitErr.Error()
			}
			p.mu.Unlock()

			if ctx.Err() != nil {
				return
			}
			if p.logger != nil {
				p.logger.Printf("[Sidecar:%s] exited (code=%d, uptime=%s, err=%v)", p.cfg.Name, exitCode, uptime.Round(time.Millisecond), waitErr)
			}
			if policy == "never" || (policy == "on_failure" && exitCode == 0 && waitErr == nil) {
				p.mu.Lock()
				p.state = "exited"
				p.mu.Unlock()
				return
			}
			if uptime >= stableReset {
				consecutiveRestarts = 0
				backoff = bMin
			}
		}

		if p.cfg.MaxRestarts > 0 && consecutiveRestarts >= p.cfg.MaxRestarts {
			p.mu.Lock()
			p.state = "failed"
			p.lastError = fmt.Sprintf("exceeded max_restarts (%d)", p.cfg.MaxRestarts)
			p.mu.Unlock()
			if p.logger != nil {
				p.logger.Printf("[Sidecar:%s] exceeded max_restarts=%d, stopping", p.cfg.Name, p.cfg.MaxRestarts)
			}
			return
		}

		consecutiveRestarts++
		p.mu.Lock()
		p.restarts++
		p.state = "backoff"
		p.mu.Unlock()

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > bMax {
			backoff = bMax
		}
	}
}

// ProcessSupervisor manages a collection of local sidecar processes alongside agent-cli daemon.
type ProcessSupervisor struct {
	mu     sync.Mutex
	ctx    context.Context
	vars   SupervisorVars
	logger *log.Logger
	procs  map[string]*supervisedProc

	backoffMin  time.Duration
	backoffMax  time.Duration
	stableReset time.Duration
}

// NewProcessSupervisor validates items and initializes a supervisor ready for Start.
func NewProcessSupervisor(items []ManagedProcessConfig, vars SupervisorVars, logger *log.Logger) (*ProcessSupervisor, error) {
	if err := ValidateManagedProcesses(items); err != nil {
		return nil, err
	}
	if vars.SelfExe == "" {
		vars.SelfExe, _ = os.Executable()
	}
	sup := &ProcessSupervisor{
		vars:   vars,
		logger: logger,
		procs:  make(map[string]*supervisedProc, len(items)),
	}
	for _, it := range items {
		sup.procs[strings.TrimSpace(it.Name)] = sup.newProc(it)
	}
	return sup, nil
}

func (s *ProcessSupervisor) newProc(it ManagedProcessConfig) *supervisedProc {
	name := strings.TrimSpace(it.Name)
	logPath := strings.TrimSpace(it.LogFile)
	if logPath == "" {
		logPath = filepath.Join(s.vars.StateDir, "logs", name+".log")
	} else {
		logPath = s.vars.Expand(logPath)
		if !filepath.IsAbs(logPath) && s.vars.ConfigDir != "" {
			logPath = filepath.Join(s.vars.ConfigDir, logPath)
		}
	}
	return &supervisedProc{
		cfg:         it,
		vars:        s.vars,
		logger:      s.logger,
		logPath:     logPath,
		state:       "stopped",
		backoffMin:  s.backoffMin,
		backoffMax:  s.backoffMax,
		stableReset: s.stableReset,
	}
}

// Start begins all enabled managed processes bound to ctx.
func (s *ProcessSupervisor) Start(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	list := make([]*supervisedProc, 0, len(s.procs))
	for _, p := range s.procs {
		if p.cfg.IsEnabled() {
			list = append(list, p)
		}
	}
	s.mu.Unlock()
	for _, p := range list {
		p.start(ctx)
	}
}

// Stop gracefully stops all managed processes in parallel.
func (s *ProcessSupervisor) Stop() {
	s.mu.Lock()
	list := make([]*supervisedProc, 0, len(s.procs))
	for _, p := range s.procs {
		list = append(list, p)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range list {
		wg.Add(1)
		go func(proc *supervisedProc) {
			defer wg.Done()
			proc.stop()
		}(p)
	}
	wg.Wait()
}

// Statuses returns a name-sorted snapshot of all managed processes.
func (s *ProcessSupervisor) Statuses() []ManagedProcessStatus {
	s.mu.Lock()
	list := make([]*supervisedProc, 0, len(s.procs))
	for _, p := range s.procs {
		list = append(list, p)
	}
	s.mu.Unlock()
	out := make([]ManagedProcessStatus, 0, len(list))
	for _, p := range list {
		out = append(out, p.status())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// StartOne starts a single managed process by name.
func (s *ProcessSupervisor) StartOne(name string) error {
	s.mu.Lock()
	p, ok := s.procs[strings.TrimSpace(name)]
	ctx := s.ctx
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("managed process %q not found", name)
	}
	if ctx == nil {
		return errors.New("supervisor is not started")
	}
	p.start(ctx)
	return nil
}

// StopOne stops a single managed process by name.
func (s *ProcessSupervisor) StopOne(name string) error {
	s.mu.Lock()
	p, ok := s.procs[strings.TrimSpace(name)]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("managed process %q not found", name)
	}
	p.stop()
	return nil
}

// RestartOne restarts a single managed process by name.
func (s *ProcessSupervisor) RestartOne(name string) error {
	s.mu.Lock()
	p, ok := s.procs[strings.TrimSpace(name)]
	ctx := s.ctx
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("managed process %q not found", name)
	}
	if ctx == nil {
		return errors.New("supervisor is not started")
	}
	p.stop()
	p.start(ctx)
	return nil
}

func managedProcessEqual(a, b ManagedProcessConfig) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return string(aj) == string(bj)
}

// Reload incrementally reconciles running sidecars against the new config list:
// removes deleted processes, starts added enabled processes, restarts changed ones,
// and leaves unchanged processes running untouched.
func (s *ProcessSupervisor) Reload(items []ManagedProcessConfig) error {
	if err := ValidateManagedProcesses(items); err != nil {
		return err
	}
	next := make(map[string]ManagedProcessConfig, len(items))
	for _, it := range items {
		next[strings.TrimSpace(it.Name)] = it
	}

	var toStop []*supervisedProc
	var toStart []*supervisedProc

	s.mu.Lock()
	ctx := s.ctx
	for name, oldProc := range s.procs {
		newCfg, exists := next[name]
		if !exists {
			toStop = append(toStop, oldProc)
			delete(s.procs, name)
			continue
		}
		if !managedProcessEqual(oldProc.cfg, newCfg) {
			toStop = append(toStop, oldProc)
			np := s.newProc(newCfg)
			s.procs[name] = np
			if newCfg.IsEnabled() && ctx != nil {
				toStart = append(toStart, np)
			}
		}
	}
	for name, newCfg := range next {
		if _, exists := s.procs[name]; !exists {
			np := s.newProc(newCfg)
			s.procs[name] = np
			if newCfg.IsEnabled() && ctx != nil {
				toStart = append(toStart, np)
			}
		}
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, p := range toStop {
		wg.Add(1)
		go func(proc *supervisedProc) {
			defer wg.Done()
			proc.stop()
		}(p)
	}
	wg.Wait()
	for _, p := range toStart {
		p.start(ctx)
	}
	return nil
}
