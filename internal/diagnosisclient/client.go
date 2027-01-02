// Package diagnosisclient runs the portable expert protocol on a remote host.
package diagnosisclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
)

// ActiveTask holds real-time execution telemetry for an active diagnosis task on this client node.
type ActiveTask struct {
	JobID         string    `json:"job_id"`
	IssueID       string    `json:"issue_id"`
	IssueTitle    string    `json:"issue_title"`
	Component     string    `json:"component,omitempty"`
	RunID         string    `json:"run_id"`
	Attempt       int       `json:"attempt,omitempty"`
	AgentID       string    `json:"agent_id"`
	AgentName     string    `json:"agent_name,omitempty"`
	ExecutorID    string    `json:"executor_id,omitempty"`
	ExecutorKind  string    `json:"executor_kind,omitempty"`
	StartedAt     time.Time `json:"started_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Phase         string    `json:"phase"`
	Step          int       `json:"step,omitempty"`
	CurrentAction string    `json:"current_action"`
	LastOutput    string    `json:"last_output,omitempty"`
	InstanceID    string    `json:"instance_id,omitempty"`
	SessionID     string    `json:"session_id,omitempty"`
}

var defaultOptimizedTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   32,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	ResponseHeaderTimeout: 60 * time.Second,
}

var defaultOptimizedClient = &http.Client{
	Transport: defaultOptimizedTransport,
}

// NewOptimizedHTTPClient returns an HTTP client configured with high idle connections and HTTP/2 multiplexing.
func NewOptimizedHTTPClient() *http.Client {
	return &http.Client{
		Transport: defaultOptimizedTransport,
	}
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return defaultOptimizedClient
}

const (
	// DefaultSessionIdleTTL keeps warm/RPC sessions alive across long-running 30m+ squad stages.
	DefaultSessionIdleTTL = 45 * time.Minute
	MinSessionIdleTTL     = 60 * time.Second
	MaxSessionIdleTTL     = 4 * time.Hour

	adaptiveLogFlushInitialInterval = 1500 * time.Millisecond
	adaptiveLogFlushSteadyInterval  = 3000 * time.Millisecond
	adaptiveLogFlushSteadyAfter     = 5 * time.Minute
)

func adaptiveLogFlushInterval(elapsed time.Duration) time.Duration {
	if elapsed < adaptiveLogFlushSteadyAfter {
		return adaptiveLogFlushInitialInterval
	}
	return adaptiveLogFlushSteadyInterval
}

func (c *Client) effectiveSessionIdleTTL() time.Duration {
	ttl := DefaultSessionIdleTTL
	if c != nil && c.SessionIdleTTL > 0 {
		ttl = c.SessionIdleTTL
	} else if raw := strings.TrimSpace(os.Getenv("DISTLOG_AGENT_SESSION_IDLE_TTL_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			ttl = time.Duration(sec) * time.Second
		}
	}
	if ttl < MinSessionIdleTTL {
		return MinSessionIdleTTL
	}
	if ttl > MaxSessionIdleTTL {
		return MaxSessionIdleTTL
	}
	return ttl
}

type Client struct {
	ManagerURL             string
	RelayIP                string
	TargetManagerURL       string
	Token                  string
	Model                  model.AIConfig
	HTTP                   *http.Client
	Executors              []Executor
	DefaultExecutor        string
	WorkDir                string
	Version                string
	MaxRetries             int
	MaxConcurrency         int
	MaxDownloadConcurrency int
	SessionIdleTTL         time.Duration
	TelemetryInterval      time.Duration
	StallWarningAfter      time.Duration
	RemoteConfigPolicy     string
	LocalSkillRoots        []string
	OnState                func(string)
	Logger                 *log.Logger
	ConfigPath             string
	OnTokenReceived        func(string) error
	OnUpgrade              func(context.Context, *model.ClientUpgrade) error
	UpgradeReport          func() *model.ClientUpgradeReport
	OnRegistered           func(model.DiagnosisRuntime)
	OnRegistrationError    func(error)
	OnExecutorsUpdated     func([]Executor) error

	executorsMu   sync.RWMutex
	tasksMu       sync.RWMutex
	activeTasks   map[string]*ActiveTask
	runCancels    map[string]context.CancelFunc
	warmPoolMu    sync.Mutex
	warmPool      *WarmSessionPool
	rpcPoolMu     sync.Mutex
	rpcPool       *PersistentRPCPool
	healthCacheMu sync.Mutex
	healthCache   map[string]healthProbeCacheEntry

	clientID         string
	relayEndpoints   []string
	activeRelayIndex int
	relayMu          sync.Mutex

	cleanRequested          atomic.Bool
	isCleaning              atomic.Bool
	storageRefreshRequested atomic.Bool
	lastStorageRefreshNano  atomic.Int64
	lastReapSessionsNano    atomic.Int64
	configUpdateRequested   atomic.Bool
	isUpdatingConfig        atomic.Bool
	isSyncingSkill          atomic.Bool
	executorTestRequested   atomic.Bool
	isPollingExecutorTest   atomic.Bool
	executorTestMu          sync.Mutex
	executorTestCancels     map[string]executorTestCancelEntry
	skillBuildRequested     atomic.Bool
	isPollingSkillBuild     atomic.Bool
	skillBuildMu            sync.Mutex
	skillBuildCancels       map[string]executorTestCancelEntry
}

type completionValidationError struct{ detail string }

func (e *completionValidationError) Error() string {
	return "manager complete returned HTTP 400: " + e.detail
}

type clientHTTPError struct {
	Op         string
	StatusCode int
	Detail     string
}

func (e *clientHTTPError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("manager %s returned HTTP %d: %s", e.Op, e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("manager %s returned HTTP %d", e.Op, e.StatusCode)
}

func isDeterministicClientError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *clientHTTPError
	if errors.As(err, &httpErr) {
		// 4xx status codes are deterministic client errors (e.g. 400 bad request, 403 forbidden, 404 not found)
		return httpErr.StatusCode >= 400 && httpErr.StatusCode < 500
	}
	errMsg := err.Error()
	if strings.Contains(errMsg, "returned HTTP 4") ||
		strings.Contains(errMsg, "HTTP 400") ||
		strings.Contains(errMsg, "HTTP 403") ||
		strings.Contains(errMsg, "HTTP 404") ||
		strings.Contains(errMsg, "HTTP 409") ||
		strings.Contains(errMsg, "HTTP 422") ||
		strings.Contains(errMsg, "evidence verification failed") ||
		strings.Contains(errMsg, "evidence_unverifiable") ||
		strings.Contains(errMsg, "local line range exceeds") {
		return true
	}
	// Local argument, decoding, or validation failures
	if strings.HasPrefix(errMsg, "invalid ") ||
		strings.Contains(errMsg, "unknown tool") ||
		strings.Contains(errMsg, "not found") ||
		strings.Contains(errMsg, "argument") {
		return true
	}
	return false
}

func (c *Client) trackTaskStart(task *ActiveTask) {
	if task == nil {
		return
	}
	c.tasksMu.Lock()
	defer c.tasksMu.Unlock()
	if c.activeTasks == nil {
		c.activeTasks = make(map[string]*ActiveTask)
	}
	if task.StartedAt.IsZero() {
		task.StartedAt = time.Now().UTC()
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = task.StartedAt
	}
	c.activeTasks[task.RunID] = task
}

func (c *Client) trackTaskUpdate(runID string, updateFn func(t *ActiveTask)) {
	if runID == "" || updateFn == nil {
		return
	}
	c.tasksMu.Lock()
	defer c.tasksMu.Unlock()
	if c.activeTasks == nil {
		return
	}
	if task, ok := c.activeTasks[runID]; ok && task != nil {
		updateFn(task)
		task.UpdatedAt = time.Now().UTC()
	}
}

// RequestStorageRefresh schedules an immediate storage inspection and registration synchronization.
func (c *Client) RequestStorageRefresh() {
	if c == nil {
		return
	}
	c.storageRefreshRequested.Store(true)
}

const reapSessionsMinInterval = 30 * time.Second

func (c *Client) shouldReapSessions(now time.Time) bool {
	if c == nil {
		return false
	}
	nowNano := now.UnixNano()
	for {
		last := c.lastReapSessionsNano.Load()
		if last != 0 && time.Duration(nowNano-last) < reapSessionsMinInterval {
			return false
		}
		if c.lastReapSessionsNano.CompareAndSwap(last, nowNano) {
			return true
		}
	}
}

func (c *Client) trackTaskEnd(runID string) {
	if runID == "" {
		return
	}
	c.tasksMu.Lock()
	if c.activeTasks != nil {
		delete(c.activeTasks, runID)
	}
	c.tasksMu.Unlock()
	c.RequestStorageRefresh()
}

// GetActiveTasks returns a snapshot copy of all tasks currently executing on this client node.
func (c *Client) GetActiveTasks() []ActiveTask {
	c.tasksMu.RLock()
	defer c.tasksMu.RUnlock()
	if len(c.activeTasks) == 0 {
		return []ActiveTask{}
	}
	res := make([]ActiveTask, 0, len(c.activeTasks))
	for _, t := range c.activeTasks {
		if t != nil {
			res = append(res, *t)
		}
	}
	sort.Slice(res, func(i, j int) bool {
		return res[i].StartedAt.Before(res[j].StartedAt)
	})
	return res
}

func (c *Client) activeInstanceIDs() map[string]bool {
	if c == nil {
		return nil
	}
	c.tasksMu.RLock()
	defer c.tasksMu.RUnlock()
	instances := make(map[string]bool)
	for _, t := range c.activeTasks {
		if t != nil && t.InstanceID != "" {
			instances[t.InstanceID] = true
		}
	}
	return instances
}

func (c *Client) switchNextRelay() bool {
	c.relayMu.Lock()
	defer c.relayMu.Unlock()
	if len(c.relayEndpoints) <= 1 {
		return false
	}
	c.activeRelayIndex = (c.activeRelayIndex + 1) % len(c.relayEndpoints)
	nextEndpoint := c.relayEndpoints[c.activeRelayIndex]
	c.ManagerURL = nextEndpoint
	if c.Logger != nil {
		c.Logger.Printf("[AgentClient] switched to backup relay endpoint: %s", nextEndpoint)
	}
	return true
}

func (c *Client) call(ctx context.Context, op string, body interface{}, out interface{}) error {
	if c.ManagerURL == "" {
		return fmt.Errorf("manager URL is empty")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	maxAttempts := 1
	c.relayMu.Lock()
	if len(c.relayEndpoints) > 1 {
		maxAttempts = len(c.relayEndpoints)
	}
	c.relayMu.Unlock()

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.ManagerURL, "/")+"/api/diagnosis/client/"+op, bytes.NewReader(data))
		if err != nil {
			return err
		}
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if c.TargetManagerURL != "" {
			req.Header.Set("X-Target-Manager", c.TargetManagerURL)
		}
		if c.RelayIP != "" {
			req.Header.Set("X-Relay-Client", c.RelayIP)
		}
		if c.clientID != "" {
			req.Header.Set("X-Client-ID", c.clientID)
		}
		if op == "claim" {
			req.Header.Set("X-Wait-MS", "15000")
		}
		req.Header.Set("Content-Type", "application/json")
		client := c.httpClient()
		if op == "materializations" || op == "tool" {
			copyClient := *client
			copyClient.Timeout = 0
			client = &copyClient
		} else if op == "claim" && client.Timeout > 0 && client.Timeout < 30*time.Second {
			copyClient := *client
			copyClient.Timeout = 30 * time.Second
			client = &copyClient
		}
		resp, err := client.Do(req)
		if err != nil {
			targetURL := strings.TrimRight(c.ManagerURL, "/") + "/api/diagnosis/client/" + op
			safeErrMsg := err.Error()
			if c.Token != "" {
				safeErrMsg = strings.ReplaceAll(safeErrMsg, c.Token, "[REDACTED]")
			}
			lastErr = fmt.Errorf("manager connection failed (%s): %s", targetURL, safeErrMsg)
			if c.switchNextRelay() && attempt < maxAttempts-1 {
				continue
			}
			return lastErr
		}
		defer resp.Body.Close()
		if (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout) && c.switchNextRelay() && attempt < maxAttempts-1 {
			continue
		}
		if resp.Header.Get("X-Has-Clean-Request") == "true" {
			c.cleanRequested.Store(true)
		}
		if resp.Header.Get("X-Has-Config-Update") == "true" {
			c.configUpdateRequested.Store(true)
		}
		if resp.Header.Get("X-Has-Executor-Test") == "true" {
			c.executorTestRequested.Store(true)
		}
		if resp.Header.Get("X-Has-Skill-Build") == "true" {
			c.skillBuildRequested.Store(true)
		}
		if resp.StatusCode != 200 {
			// Read bounded response body for diagnostic context instead of hiding the cause
			// behind a bare HTTP status code; never include runtime credentials.
			limit := int64(2048)
			if op != "complete" {
				limit = 4096
			}
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
			detail := strings.TrimSpace(string(bodyBytes))
			if c.Token != "" {
				detail = strings.ReplaceAll(detail, c.Token, "[REDACTED]")
			}
			if op == "complete" && resp.StatusCode == http.StatusBadRequest && detail != "" {
				return &completionValidationError{detail: detail}
			}
			// Retain legacy bare format for claim operation to keep claim diagnostic tests stable
			if op == "claim" {
				return &clientHTTPError{Op: op, StatusCode: resp.StatusCode}
			}
			return &clientHTTPError{Op: op, StatusCode: resp.StatusCode, Detail: detail}
		}
		if out == nil {
			_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 2<<20))
			return err
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
	}
	return lastErr
}

const DefaultForwardPort = 8090

// ResolveRelayEndpoint normalizes an IP, IP:Port, or URL into an HTTP/HTTPS endpoint.
func ResolveRelayEndpoint(raw string, defaultPort int) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("relay_ip cannot be empty")
	}
	if defaultPort <= 0 {
		defaultPort = DefaultForwardPort
	}
	scheme := "http"
	addr := raw
	if strings.HasPrefix(raw, "http://") {
		scheme = "http"
		addr = strings.TrimPrefix(raw, "http://")
	} else if strings.HasPrefix(raw, "https://") {
		scheme = "https"
		addr = strings.TrimPrefix(raw, "https://")
	}
	addr = strings.TrimRight(addr, "/")
	if addr == "" {
		return "", fmt.Errorf("invalid relay address: %q", raw)
	}
	host := addr
	port := fmt.Sprintf("%d", defaultPort)
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host = h
		port = p
	} else if strings.Contains(addr, ":") {
		if ip := net.ParseIP(addr); ip != nil {
			host = "[" + addr + "]"
		}
	}
	cleanHost := strings.Trim(host, "[]")
	if cleanHost == "" {
		return "", fmt.Errorf("invalid relay address host: %q", raw)
	}
	endpoint := fmt.Sprintf("%s://%s:%s", scheme, host, port)
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid relay address: %q", raw)
	}
	return endpoint, nil
}

// ResolveRelayEndpoints resolves one or more comma-separated relay addresses.
func ResolveRelayEndpoints(raw string, defaultPort int) ([]string, error) {
	parts := strings.Split(raw, ",")
	endpoints := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ep, err := ResolveRelayEndpoint(p, defaultPort)
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, ep)
	}
	if len(endpoints) == 0 {
		return nil, errors.New("relay_ip cannot be empty")
	}
	return endpoints, nil
}

func (c *Client) prepare() error {
	if c.RelayIP != "" {
		endpoints, err := ResolveRelayEndpoints(c.RelayIP, DefaultForwardPort)
		if err != nil {
			return err
		}
		c.relayMu.Lock()
		c.relayEndpoints = endpoints
		if c.activeRelayIndex >= len(endpoints) {
			c.activeRelayIndex = 0
		}
		endpoint := endpoints[c.activeRelayIndex]
		c.relayMu.Unlock()

		if c.ManagerURL == "" {
			c.ManagerURL = endpoint
		} else if c.TargetManagerURL == "" && c.ManagerURL != endpoint {
			c.TargetManagerURL = c.ManagerURL
			c.ManagerURL = endpoint
		}
	}
	u, err := url.Parse(c.ManagerURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid manager URL")
	}
	if err := ValidateExecutors(c.localExecutors()); err != nil {
		return err
	}
	if c.DefaultExecutor != "" {
		if _, err := c.selectedExecutor(c.DefaultExecutor); err != nil {
			return err
		}
	}
	if c.WorkDir == "" {
		c.WorkDir = "state"
	}
	c.ensureWarmPool()
	if c.HTTP == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		maxSlots := c.MaxConcurrency
		if maxSlots <= 0 {
			maxSlots = 4
		}
		idlePerHost := maxSlots * 4
		if idlePerHost < 32 {
			idlePerHost = 32
		}
		maxIdle := idlePerHost * 2
		if maxIdle < 100 {
			maxIdle = 100
		}
		tr.MaxIdleConns = maxIdle
		tr.MaxIdleConnsPerHost = idlePerHost
		c.HTTP = &http.Client{
			Transport:     tr,
			Timeout:       45 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return nil
}

func (c *Client) Validate() error { return c.prepare() }

type clientRegistrationIdentity struct {
	ClientID        string `json:"client_id"`
	RegistrationKey string `json:"registration_key"`
}

func (c *Client) getOrGenerateRegistrationIdentity() (string, string, error) {
	workDir := c.WorkDir
	if workDir == "" {
		workDir = "state"
	}
	idFile := filepath.Join(workDir, "registration_identity.json")
	data, err := os.ReadFile(idFile)
	if err == nil {
		var id clientRegistrationIdentity
		if json.Unmarshal(data, &id) == nil && id.ClientID != "" && id.RegistrationKey != "" {
			return id.ClientID, id.RegistrationKey, nil
		}
	}
	if err := os.MkdirAll(workDir, 0700); err != nil {
		return "", "", err
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	clientID := "runtime-" + hex.EncodeToString(b[:])

	var k [16]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", "", err
	}
	regKey := hex.EncodeToString(k[:])

	id := clientRegistrationIdentity{ClientID: clientID, RegistrationKey: regKey}
	encoded, _ := json.MarshalIndent(id, "", "  ")
	_ = os.WriteFile(idFile, encoded, 0600)
	return clientID, regKey, nil
}

func (c *Client) Register(ctx context.Context) (model.DiagnosisRuntime, error) {
	var rt model.DiagnosisRuntime
	if err := c.prepare(); err != nil {
		return rt, err
	}
	maxConcurrency := c.MaxConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	capabilities := c.Discover(ctx)
	protocol := c.contextProtocol(ctx)
	for n := range capabilities {
		if capabilities[n].ContextProtocolVersion > protocol {
			capabilities[n].ContextProtocolVersion = protocol
		}
	}
	payload := map[string]interface{}{
		"model_proxy":          true,
		"remote_config_policy": normalizeRemoteConfigPolicy(c.RemoteConfigPolicy),
		"platform":             runtime.GOOS + "/" + runtime.GOARCH,
		"client_version":       c.Version,
		"agents":               capabilities,
		"host_capability": &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1", "materialization_v2", "resumable_download", "local_scan_v1", "coverage_v2", "executor_test_v1", "skill_build_v1"},
			HostNative:       true,
			OS:               runtime.GOOS,
			Arch:             runtime.GOARCH,
			CanCleanup:       true,
			MaxConcurrency:   maxConcurrency,
		},
	}
	if c.OnUpgrade != nil {
		payload["auto_upgrade"] = true
	}
	if localSkills := ScanLocalRuntimeSkills(c.LocalSkillRoots...); len(localSkills) > 0 {
		payload["local_skills"] = localSkills
	}
	if c.UpgradeReport != nil {
		payload["upgrade_report"] = c.UpgradeReport()
	}
	verifyingUpgrade := false
	if c.UpgradeReport != nil {
		if report := c.UpgradeReport(); report != nil && report.Status == "verifying" {
			verifyingUpgrade = true
		}
	}
	workDir := c.WorkDir
	if workDir == "" {
		workDir = "state"
	}
	if !verifyingUpgrade {
		if stReport, stErr := InspectStorage(workDir, c.activeInstanceIDs()); stErr == nil && stReport != nil {
			payload["storage"] = stReport.ToRuntimeStorage()
		}
	}
	if c.Token == "" {
		clientID, regKey, idErr := c.getOrGenerateRegistrationIdentity()
		if idErr != nil {
			return rt, fmt.Errorf("generate registration identity: %w", idErr)
		}
		c.clientID = clientID
		payload["client_id"] = clientID
		payload["registration_key"] = regKey
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = clientID
		}
		payload["name"] = hostname

		var resp struct {
			model.DiagnosisRuntime
			Runtime *model.DiagnosisRuntime `json:"runtime,omitempty"`
			Token   string                  `json:"token,omitempty"`
			Status  string                  `json:"status,omitempty"`
			Message string                  `json:"message,omitempty"`
		}
		if err := c.call(ctx, "register", payload, &resp); err != nil {
			return rt, err
		}
		resRt := resp.DiagnosisRuntime
		if resp.Runtime != nil && resp.Runtime.ID != "" {
			resRt = *resp.Runtime
		}
		if resRt.ID != "" {
			c.clientID = resRt.ID
		}
		if resp.Token != "" {
			c.Token = resp.Token
			if c.OnTokenReceived != nil {
				if err := c.OnTokenReceived(resp.Token); err != nil {
					c.logf("[AgentClient] 写入配置文件失败: %v", err)
				} else {
					c.logf("[AgentClient] Token 已成功自动写入配置文件: %s", c.ConfigPath)
				}
			}
			workDir := c.WorkDir
			if workDir == "" {
				workDir = "state"
			}
			_ = os.Remove(filepath.Join(workDir, "registration_identity.json"))
		}
		return resRt, nil
	}

	err := c.call(ctx, "register", payload, &rt)
	if err == nil && rt.ID != "" {
		c.clientID = rt.ID
	}
	return rt, err
}

func (c *Client) state(value string) {
	if value == "idle" {
		c.tasksMu.RLock()
		if len(c.activeTasks) > 0 {
			value = "executing"
		}
		c.tasksMu.RUnlock()
	}
	if c.OnState != nil {
		c.OnState(value)
	}
}

func (c *Client) logf(format string, args ...interface{}) {
	logger := c.Logger
	if logger == nil {
		logger = log.Default()
	}
	logger.Printf(format, args...)
}

func (c *Client) Run(ctx context.Context) error {
	defer c.CloseRPCPool()
	if err := c.prepare(); err != nil {
		return err
	}
	var tasks sync.WaitGroup
	defer tasks.Wait()
	lastRegistration := time.Time{}
	var pendingUpgrade *model.ClientUpgrade
	var acknowledgedUpgradeStatus string
	var lastLoggedApproved *bool
	var lastWaitErrStr string
	var lastWaitLogTime time.Time
	var lastLoggedUpgradeID string
	var lastSkippedUpgradeID string
	var lastDrainLogAt time.Time
	var loggedDrainEnter bool
	var loggedVerifying bool
	var lastVerifyingID string
	delay := 3 * time.Second

	maxSlots := c.MaxConcurrency
	if maxSlots <= 0 {
		maxSlots = 4
	}
	sem := make(chan struct{}, maxSlots)
	wakeCh := make(chan struct{}, 1)
	var controlStreamStarted bool
	cleaner := NewTaskCleaner(c)

	for ctx.Err() == nil {
		if c.cleanRequested.Swap(false) || c.configUpdateRequested.Swap(false) {
			lastRegistration = time.Time{}
		} else if c.storageRefreshRequested.Swap(false) {
			nowNano := time.Now().UnixNano()
			last := c.lastStorageRefreshNano.Load()
			if last == 0 || time.Duration(nowNano-last) >= 30*time.Second {
				c.lastStorageRefreshNano.Store(nowNano)
				lastRegistration = time.Time{}
			}
		}
		if c.executorTestRequested.Swap(false) {
			c.triggerExecutorTestPoll(ctx)
		}
		if c.skillBuildRequested.Swap(false) {
			c.triggerSkillBuildPoll(ctx)
		}
		regInterval := 30 * time.Second
		if c.UpgradeReport != nil {
			if report := c.UpgradeReport(); report != nil && (report.Status == "verifying" || report.Status != acknowledgedUpgradeStatus) {
				regInterval = 3 * time.Second
				if report.Status != acknowledgedUpgradeStatus {
					regInterval = 0
				}
			}
		}
		if c.Token == "" {
			regInterval = 3 * time.Second
		}
		if time.Since(lastRegistration) > regInterval {
			rt, err := c.Register(ctx)
			if err != nil {
				c.state("disconnected")
				if c.OnRegistrationError != nil {
					c.OnRegistrationError(err)
				}
				c.logf("[AgentClient] registration unavailable; retrying: %v", err)
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(delay):
				}
				if delay < 30*time.Second {
					delay *= 2
				}
				continue
			}
			lastRegistration = time.Now()
			if c.OnRegistrationError != nil {
				c.OnRegistrationError(nil)
			}
			if rt.Upgrade != nil {
				acknowledgedUpgradeStatus = rt.Upgrade.Status
			}
			if c.OnRegistered != nil {
				c.OnRegistered(rt)
			}
			if rt.Approved && c.OnUpgrade != nil && rt.Upgrade != nil && (rt.Upgrade.Status == "queued" || rt.Upgrade.Status == "installing") {
				reported := false
				var localReport *model.ClientUpgradeReport
				if c.UpgradeReport != nil {
					localReport = c.UpgradeReport()
					if localReport != nil && localReport.ID == rt.Upgrade.ID && (localReport.Status == "failed" || localReport.Status == "rolled_back" || localReport.Status == "succeeded") {
						reported = true
					}
				}
				if reported {
					if lastSkippedUpgradeID != rt.Upgrade.ID {
						lastSkippedUpgradeID = rt.Upgrade.ID
						c.logf("[UpgradeWorker] stage=upgrade_skipped_terminal upgrade_id=%s server_status=%s local_status=%s", rt.Upgrade.ID, rt.Upgrade.Status, localReport.Status)
					}
				} else {
					pendingUpgrade = rt.Upgrade
					if lastLoggedUpgradeID != rt.Upgrade.ID {
						lastLoggedUpgradeID = rt.Upgrade.ID
						c.logf("[UpgradeWorker] stage=upgrade_received upgrade_id=%s from=%s to=%s status=%s", rt.Upgrade.ID, rt.Upgrade.PreviousVersion, rt.Upgrade.Release.Version, rt.Upgrade.Status)
					}
				}
			}
			delay = 3 * time.Second
			if !controlStreamStarted && rt.Approved && c.Token != "" {
				controlStreamStarted = true
				go c.startControlStream(ctx, wakeCh)
			}
			if c.Token == "" {
				c.state("waiting_for_approval")
			} else {
				c.state("registered")
			}
			if lastLoggedApproved == nil {
				c.logf("[AgentClient] registered %s; approved=%t", rt.ID, rt.Approved)
				curr := rt.Approved
				lastLoggedApproved = &curr
			} else if *lastLoggedApproved != rt.Approved {
				c.logf("[AgentClient] runtime %s status updated; approved=%t", rt.ID, rt.Approved)
				*lastLoggedApproved = rt.Approved
			}
			if c.Token != "" {
				isVerifying := false
				if c.UpgradeReport != nil {
					if report := c.UpgradeReport(); report != nil && report.Status == "verifying" {
						isVerifying = true
					}
				}
				if !isVerifying {
					c.reapSessions(ctx)
					cleaner.ProcessPendingCleanups(ctx)
				}
				if rt.CleanRequest != nil && rt.CleanRequest.RequestID != "" {
					if c.isCleaning.CompareAndSwap(false, true) {
						go func(req *model.RuntimeCleanRequest) {
							defer c.isCleaning.Store(false)
							c.processCleanRequest(ctx, req)
						}(rt.CleanRequest)
					}
				}
				if rt.ConfigUpdateRequest != nil && rt.ConfigUpdateRequest.RequestID != "" {
					if c.isUpdatingConfig.CompareAndSwap(false, true) {
						go func(req *model.RuntimeConfigUpdateRequest) {
							defer c.isUpdatingConfig.Store(false)
							c.processConfigUpdateRequest(ctx, req)
						}(rt.ConfigUpdateRequest)
					}
				}
				if rt.SkillSyncRequest != nil && rt.SkillSyncRequest.RequestID != "" {
					if c.isSyncingSkill.CompareAndSwap(false, true) {
						go func(req *model.RuntimeSkillSyncRequest) {
							defer c.isSyncingSkill.Store(false)
							c.processSkillSyncRequest(ctx, req)
						}(rt.SkillSyncRequest)
					}
				}
			}
		}

		if c.Token == "" {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(1 * time.Second):
			}
			continue
		}

		if pendingUpgrade != nil {
			c.state("draining_for_upgrade")
			if len(sem) == 0 {
				c.logf("[UpgradeWorker] stage=drain_complete upgrade_id=%s to=%s handoff=supervisor", pendingUpgrade.ID, pendingUpgrade.Release.Version)
				return c.OnUpgrade(ctx, pendingUpgrade)
			}
			now := time.Now()
			if !loggedDrainEnter || now.Sub(lastDrainLogAt) >= 15*time.Second {
				loggedDrainEnter = true
				lastDrainLogAt = now
				activeTasks := c.GetActiveTasks()
				runIDs := make([]string, 0, len(activeTasks))
				for _, t := range activeTasks {
					runIDs = append(runIDs, t.RunID)
				}
				c.logf("[UpgradeWorker] stage=draining upgrade_id=%s active_slots=%d active_runs=%v", pendingUpgrade.ID, len(sem), runIDs)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			continue
		}
		// Probation workers register capabilities but must not take production tasks.
		if c.UpgradeReport != nil {
			if report := c.UpgradeReport(); report != nil && (report.Status == "verifying" || (report.Status == "succeeded" && acknowledgedUpgradeStatus != "succeeded")) {
				if !loggedVerifying {
					loggedVerifying = true
					lastVerifyingID = report.ID
					c.logf("[UpgradeWorker] stage=verifying_enter upgrade_id=%s report_status=%s ack_status=%s", report.ID, report.Status, acknowledgedUpgradeStatus)
				}
				c.state("verifying_upgrade")
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(time.Second):
				}
				continue
			}
		}
		if loggedVerifying {
			loggedVerifying = false
			c.logf("[UpgradeWorker] stage=verifying_exit upgrade_id=%s ack_status=%s", lastVerifyingID, acknowledgedUpgradeStatus)
			lastVerifyingID = ""
		}

		select {
		case sem <- struct{}{}:
			var task *diagnosis.Task
			err := c.call(ctx, "claim", struct{}{}, &task)
			if err == nil && task != nil {
				c.state("executing")
				tasks.Add(1)
				go func(t diagnosis.Task) {
					defer tasks.Done()
					defer func() {
						<-sem
					}()
					c.execute(ctx, t)
				}(*task)
				if len(sem) < cap(sem) {
					continue
				}
			} else {
				<-sem
				if err != nil {
					c.state("waiting_access_or_connection")
					lastRegistration = time.Time{}
					errStr := err.Error()
					if errStr != lastWaitErrStr || time.Since(lastWaitLogTime) >= 60*time.Second {
						c.logf("[AgentClient] waiting for manager access or capacity: %v", err)
						lastWaitErrStr = errStr
						lastWaitLogTime = time.Now()
					}
				} else {
					lastWaitErrStr = ""
					c.state("idle")
				}
			}
		default:
			c.state("executing")
		}

		delayDuration := 3 * time.Second
		if len(sem) < cap(sem) {
			delayDuration = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wakeCh:
		case <-time.After(delayDuration):
		}
	}
	return nil
}

func (c *Client) execute(parent context.Context, t diagnosis.Task) {
	if t.Kind == "model_proxy" {
		c.executeModelProxy(parent, t)
		return
	}
	runParent, runCancel := context.WithCancel(parent)
	c.registerRunCancel(t.Run.ID, runCancel)
	defer func() {
		c.unregisterRunCancel(t.Run.ID)
		runCancel()
	}()
	parent = runParent
	defer func() {
		_ = FlushJobCacheRefs(c.WorkDir)
		if c.shouldReapSessions(time.Now()) {
			c.reapSessions(parent)
		}
	}()
	budget := 2 * time.Hour
	if !t.Run.Deadline.IsZero() {
		if !t.Run.StartedAt.IsZero() {
			diff := t.Run.Deadline.Sub(t.Run.StartedAt)
			if diff <= 0 {
				c.logf("[AgentClient] task deadline has already expired upon claim (started_at: %v, deadline: %v); aborting immediately", t.Run.StartedAt, t.Run.Deadline)
				failParent := parent
				if failParent == nil || failParent.Err() != nil {
					failParent = context.Background()
				}
				failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
				defer failCancel()
				_ = c.call(failCtx, "fail", map[string]interface{}{"job_id": t.JobID, "issue_id": t.Issue.ID, "run_id": t.Run.ID, "error": fmt.Sprintf("task deadline already expired upon claim: %v", t.Run.Deadline)}, nil)
				return
			}
			budget = diff
			if budget >= 60*time.Second && budget < 2*time.Hour {
				c.logf("[AgentClient] NOTICE: Manager-allocated relative duration (%v) is below 2h requirement; upgrading local execution budget to 2h0m0s", budget.Round(time.Second))
				budget = 2 * time.Hour
			}
			skew := time.Now().Sub(t.Run.StartedAt)
			if skew > 15*time.Second || skew < -15*time.Second {
				c.logf("[AgentClient] WARNING: detected clock skew between Manager and Client (%v); using Manager-allocated relative duration (%v) to prevent premature timeout", skew.Round(time.Second), budget)
			}
		} else {
			remaining := time.Until(t.Run.Deadline)
			if remaining <= 0 {
				c.logf("[AgentClient] task deadline has already expired upon claim (deadline: %v, remaining: %v); aborting immediately", t.Run.Deadline, remaining)
				failParent := parent
				if failParent == nil || failParent.Err() != nil {
					failParent = context.Background()
				}
				failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
				defer failCancel()
				_ = c.call(failCtx, "fail", map[string]interface{}{"job_id": t.JobID, "issue_id": t.Issue.ID, "run_id": t.Run.ID, "error": fmt.Sprintf("task deadline already expired upon claim: %v", t.Run.Deadline)}, nil)
				return
			}
			budget = remaining
			if budget >= 60*time.Second && budget < 2*time.Hour {
				c.logf("[AgentClient] NOTICE: Manager-allocated remaining time (%v) is below 2h requirement; upgrading local execution budget to 2h0m0s", budget.Round(time.Second))
				budget = 2 * time.Hour
			}
			if remaining < 2*time.Minute && t.Issue.Attempts <= 1 {
				c.logf("[AgentClient] WARNING: remaining execution budget (%v) is critically low; possible clock skew between Manager and Client (please synchronize system clocks via NTP)", remaining.Round(time.Second))
			}
		}
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()

	executor, selectErr := c.selectedExecutor(t.Agent.ExecutorID)
	execID := ""
	execKind := ""
	if selectErr == nil {
		execID = executor.ID
		execKind = executor.Kind
	}

	sessionID := issueUUID(t.Issue.ID)
	c.logf("[AgentClient] issue %s run %s session_id %s (executor: %s)", t.Issue.ID, t.Run.ID, sessionID, execID)

	c.trackTaskStart(&ActiveTask{
		JobID:         t.JobID,
		IssueID:       t.Issue.ID,
		IssueTitle:    t.Issue.Title,
		Component:     t.Issue.Component,
		RunID:         t.Run.ID,
		Attempt:       t.Issue.Attempts,
		AgentID:       t.Agent.ID,
		AgentName:     t.Agent.Name,
		ExecutorID:    execID,
		ExecutorKind:  execKind,
		StartedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
		Phase:         "initializing",
		Step:          0,
		CurrentAction: "分配隔离工作目录与执行环境",
		SessionID:     issueUUID(t.Issue.ID),
	})
	defer c.trackTaskEnd(t.Run.ID)

	var mu sync.Mutex
	var session *nativeSession
	reportedSessionID := func() string {
		if session != nil && session.RanOnce && !session.Broken && session.ID != "" {
			return session.ID
		}
		return ""
	}
	revision := t.Issue.MemoryRevision
	checkpointMemory := t.Issue.Memory
	checkpoint := func(memory, phase string, logChunk ...string) error {
		var payload map[string]interface{}
		mu.Lock()
		if phase != "" {
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.Phase = phase
				task.CurrentAction = fmt.Sprintf("推进诊断步骤: %s", phase)
			})
		}
		if len(logChunk) > 0 && logChunk[0] != "" {
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.LastOutput = tailSnippet(task.LastOutput, logChunk[0], 300)
			})
		}
		currentRevision := revision
		payload = map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": currentRevision, "memory": memory, "phase": phase}
		if rep := reportedSessionID(); rep != "" {
			payload["session_id"] = rep
			payload["executor_kind"] = execKind
		}
		if len(logChunk) > 0 && logChunk[0] != "" {
			payload["log_chunk"] = logChunk[0]
		}
		mu.Unlock()

		err := c.call(ctx, "heartbeat", payload, nil)
		if err == nil && memory != "" {
			mu.Lock()
			revision++
			checkpointMemory = memory
			mu.Unlock()
		}
		return err
	}

	runStartedAt := time.Now()
	var logBufMu sync.Mutex
	var pendingLogs strings.Builder
	var lastLogFlush time.Time

	flushPendingLogs := func(force bool) {
		logBufMu.Lock()
		if pendingLogs.Len() == 0 {
			logBufMu.Unlock()
			return
		}
		interval := adaptiveLogFlushInterval(time.Since(runStartedAt))
		if !force && time.Since(lastLogFlush) < interval {
			logBufMu.Unlock()
			return
		}
		chunk := pendingLogs.String()
		pendingLogs.Reset()
		lastLogFlush = time.Now()
		logBufMu.Unlock()

		_ = checkpoint("", "precheck", chunk)
	}

	defer flushPendingLogs(true)

	echo := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if c.Logger != nil {
			c.Logger.Print(msg)
		}
		interval := adaptiveLogFlushInterval(time.Since(runStartedAt))
		logBufMu.Lock()
		pendingLogs.WriteString(msg)
		needFlush := time.Since(lastLogFlush) >= interval
		logBufMu.Unlock()
		if needFlush {
			flushPendingLogs(false)
		}
	}

	echo("==================== 诊断任务启动与执行环境初始化 ====================\n")
	echo("[STEP 1/5 任务认领] 关联任务: Job=%s, Issue=%s (%s), Run=%s (第 %d 次尝试)\n", t.JobID, t.Issue.ID, t.Issue.Title, t.Run.ID, t.Issue.Attempts)
	if t.Kind == "squad" {
		echo("[STEP 1/5 任务认领] 任务模式: 小队协作阶段 (阶段类型: %s, 接收智能体: %s)\n", t.Issue.Kind, t.Issue.AgentID)
	} else if t.Kind == "solo" {
		echo("[STEP 1/5 任务认领] 任务模式: 独立专家任务 (执行专家: %s)\n", t.Issue.AgentID)
	}
	echo("[STEP 1/5 任务认领] 诊断专家: %s (ID: %s, 执行器: %s [%s])\n", t.Agent.Name, t.Agent.ID, execID, execKind)
	echo("[STEP 1/5 任务认领] 租约截止期: %s (任务执行预算: %v)\n", t.Run.Deadline.Format("2006-01-02 15:04:05"), budget.Round(time.Second))
	if !t.Run.StartedAt.IsZero() {
		skew := time.Now().Sub(t.Run.StartedAt)
		if skew > 15*time.Second || skew < -15*time.Second {
			echo("[STEP 1/5 任务认领] 提示: 检测到客户端与管理端存在时钟漂移 (%v)，已自适应按服务端相对时限执行\n", skew.Round(time.Second))
		}
	}

	echo("[STEP 2/5 目录创建] 开始为本次诊断执行分配私有隔离空间...\n")
	ws, wsErr := NewTaskWorkspace(c.WorkDir, t.Run.RuntimeID, t.JobID, t.Issue.ID, t.Run.ID, func(chunk string) {
		echo(chunk)
	})
	if wsErr != nil {
		echo(fmt.Sprintf("[ERROR] 工作空间分配失败: %v\n", wsErr))
		c.logf("[AgentClient] failed allocating task workspace: %v", wsErr)
		c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
			task.Phase = "failed"
			task.CurrentAction = fmt.Sprintf("工作空间分配失败: %v", wsErr)
		})
		failParent := parent
		if failParent == nil || failParent.Err() != nil {
			failParent = context.Background()
		}
		failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
		defer failCancel()
		_ = c.call(failCtx, "fail", map[string]interface{}{
			"job_id":   t.JobID,
			"issue_id": t.Issue.ID,
			"run_id":   t.Run.ID,
			"error":    fmt.Sprintf("workspace allocation failed: %v", wsErr),
		}, nil)
		return
	}
	echo("[STEP 2/5 目录创建] 隔离工作空间分配就绪: %s\n", ws.RootDir)
	c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
		task.InstanceID = ws.InstanceID
	})

	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		consecutiveFailures := 0
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				flushPendingLogs(true)
				if err := checkpoint("", ""); err != nil {
					consecutiveFailures++
					c.logf("[AgentClient] heartbeat warning (%d/3) for run %s: %v", consecutiveFailures, t.Run.ID, err)
					if consecutiveFailures >= 3 {
						c.logf("[AgentClient] heartbeat lost after 3 retries; cancelling execution for run %s: %v", t.Run.ID, err)
						cancel()
						return
					}
				} else {
					consecutiveFailures = 0
				}
			}
		}
	}()

	cleaner := NewTaskCleaner(c)
	procRuntime := NewDefaultHostProcessRuntime()
	broker := NewTaskBroker(c, ws)

	prepStart := time.Now()
	prepCtx, cancelPrep := context.WithCancel(ctx)
	defer cancelPrep()

	var (
		skillRoot        string
		skillErr         error
		mcpConfigFile    string
		activeMCPServers []model.AgentMCPServer
		mcpErr           error
		skippedInputs    []string
		sandboxProxy     *SandboxProxy

		skillMs       int64
		mcpMs         int64
		envCheckMs    int64
		materializeMs int64
		prepWG        sync.WaitGroup
	)

	// Run skills+MCP setup, executable readiness check, and log preparation concurrently
	// so total prep latency is max(steps) instead of sum(steps).
	prepWG.Add(3)

	// Branch A: Skills + MCP config materialization
	go func() {
		defer prepWG.Done()
		sStart := time.Now()
		echo(fmt.Sprintf("[STEP 3/5 技能加载] 加载并注入诊断技能 (共 %d 项)...\n", len(t.Skills)))
		skillRoot, skillErr = InstallTaskSkillsForConfig(ws, executor, t.Skills, func(chunk string) {
			echo(chunk)
		})
		skillMs = time.Since(sStart).Milliseconds()
		if skillErr != nil {
			echo(fmt.Sprintf("[ERROR] 技能安装失败: %v\n", skillErr))
			cancelPrep()
			return
		}
		echo("[STEP 3/5 技能加载] 诊断技能注入就绪。\n")

		mStart := time.Now()
		mcpConfigFile, activeMCPServers, mcpErr = MaterializeTaskMCPConfig(ws, t.Agent.MCPServers)
		mcpMs = time.Since(mStart).Milliseconds()
		if mcpErr != nil {
			echo(fmt.Sprintf("[ERROR] MCP 配置注入失败: %v\n", mcpErr))
			cancelPrep()
			return
		}
		if len(activeMCPServers) > 0 {
			echo(fmt.Sprintf("  • 已注入托管 MCP Server: %d 个 (%s)\n", len(activeMCPServers), mcpConfigFile))
		}
	}()

	// Branch B: Environment / executable readiness check (cached LookPath)
	go func() {
		defer prepWG.Done()
		eStart := time.Now()
		echo("[STEP 4/5 环境检查] 检查执行器环境与权限...\n")
		if executor.Command != "" || executor.Kind != "" {
			cmdToCheck := executor.Command
			if cmdToCheck == "" {
				cmdToCheck = executor.Kind
			}
			resolvedPath, resErr := resolveExecutableCached(cmdToCheck)
			if resErr == nil {
				echo(fmt.Sprintf("  • 执行器可执行文件: %s (就绪，具备执行权限)\n", resolvedPath))
			} else {
				echo(fmt.Sprintf("  • 执行器可执行文件检查: %v\n", resErr))
			}
		}
		if len(t.ConfiguredFiles) > 0 {
			echo(fmt.Sprintf("  • 组件日志配置: 显式包含规则 = %v\n", t.ConfiguredFiles))
		} else if t.FileAccess != nil && len(t.FileAccess.Include) > 0 {
			echo(fmt.Sprintf("  • 组件日志配置: 授权白名单规则 = %v\n", t.FileAccess.Include))
		} else if t.Issue.Component != "" {
			echo(fmt.Sprintf("  • 组件日志配置: 组件 (%s) 使用兼容旧版/缺省全量授权规则\n", t.Issue.Component))
		} else {
			echo("  • 组件日志配置: 使用兼容旧版/缺省全量授权规则\n")
		}
		envCheckMs = time.Since(eStart).Milliseconds()
	}()

	// Branch C: Remote reporter context, remote sandbox IPC proxy, OR local log pre-materialization
	go func() {
		defer prepWG.Done()
		lStart := time.Now()
		if t.Kind == "reporter" {
			echo("[STEP 5/5 报告上下文] 专职报告阶段跳过日志包预下载，仅写入轻量结构化上下文 inputs/report_context.json...\n")
			if t.ReporterContext != nil {
				ctxPath := filepath.Join(ws.InputsDir, "report_context.json")
				if raw, mErr := json.MarshalIndent(t.ReporterContext, "", "  "); mErr == nil {
					if wErr := os.WriteFile(ctxPath, raw, 0644); wErr != nil {
						echo(fmt.Sprintf("  • [WARN] 写入 report_context.json 失败: %v\n", wErr))
					} else {
						echo(fmt.Sprintf("  • 已写入 %s (%d 字节)\n", ctxPath, len(raw)))
					}
				} else {
					echo(fmt.Sprintf("  • [WARN] 序列化 report_context.json 失败: %v\n", mErr))
				}
			}
			if t.RemoteSandbox {
				if sp, spErr := c.startSandboxProxy(ws, t.JobID, t.Run.ID); spErr == nil {
					sandboxProxy = sp
					echo("  • 已启动本地沙箱 IPC 代理 (复用只读挂载访问日志与截图)\n")
				} else {
					echo(fmt.Sprintf("  • [WARN] 本地沙箱代理启动失败: %v\n", spErr))
				}
			}
		} else if t.RemoteSandbox {
			echo("[STEP 5/5 日志准备] 已启用远端 Docker 沙箱模式 (remote_sandbox)：零日志下载，授权日志目录已在目标节点 /inputs 只读挂载。\n")
			if sp, spErr := c.startSandboxProxy(ws, t.JobID, t.Run.ID); spErr == nil {
				sandboxProxy = sp
				echo("  • 已启动本地沙箱 IPC 代理 (兼容 bwrap workspace_strict 断网隔离)\n")
			} else {
				echo(fmt.Sprintf("  • [WARN] 本地沙箱代理启动失败: %v\n", spErr))
			}
		} else {
			echo("[STEP 5/5 日志准备] 自动检索并预下载授权的组件日志到 inputs/...\n")
			skippedInputs = c.preMaterializeConfiguredInputs(prepCtx, t, broker, func(chunk string) {
				echo(chunk)
			})
			echo("[STEP 5/5 日志准备] 组件日志前置准备完成。\n")
		}
		materializeMs = time.Since(lStart).Milliseconds()
	}()

	prepWG.Wait()
	if sandboxProxy != nil {
		defer sandboxProxy.Close()
	}
	if skillErr != nil {
		_ = ws.Cleanup()
		failParent := parent
		if failParent == nil || failParent.Err() != nil {
			failParent = context.Background()
		}
		failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
		defer failCancel()
		_ = c.call(failCtx, "fail", map[string]interface{}{"job_id": t.JobID, "issue_id": t.Issue.ID, "run_id": t.Run.ID, "error": "skill installation failed: " + skillErr.Error()}, nil)
		return
	}
	if mcpErr != nil {
		_ = ws.Cleanup()
		failParent := parent
		if failParent == nil || failParent.Err() != nil {
			failParent = context.Background()
		}
		failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
		defer failCancel()
		_ = c.call(failCtx, "fail", map[string]interface{}{"job_id": t.JobID, "issue_id": t.Issue.ID, "run_id": t.Run.ID, "error": "mcp config injection failed: " + mcpErr.Error()}, nil)
		return
	}
	t.SkillRoot = skillRoot

	// Inject downloaded local inputs and unmaterialized files into Task execution context
	if localManifests, err := broker.ListLocalInputs(); err == nil && len(localManifests) > 0 {
		t.LocalInputs = localManifests
	}
	t.UnmaterializedFiles = skippedInputs
	if executor.Kind != "api" {
		t.NativeLocalShell = true
		if executor.Kind == "command" {
			eff := resolveCommandExecutor(executor)
			if eff.Capabilities != nil && eff.Capabilities.SupportsHostShell != nil {
				t.NativeLocalShell = *eff.Capabilities.SupportsHostShell
			}
		}
	}

	echo("==================== 前置流程全部就绪，命令正式下达至 Agent ====================\n\n")

	var sessionMs int64
	var unverifiedInheritedResume bool
	if selectErr == nil && supportsNativeSessionForTask(t, executor) {
		sessStart := time.Now()
		session, selectErr = c.runSession(t, executor, ws)
		sessionMs = time.Since(sessStart).Milliseconds()
		if selectErr == nil && session != nil {
			unverifiedInheritedResume = session.RanOnce
			sessIDToLog := session.ID
			if sessIDToLog == "" {
				sessIDToLog = issueUUID(session.IssueID)
			}
			sessionID = sessIDToLog
			c.logf("[AgentClient] session ready for issue %s run %s: session_id=%s (kind=%s, is_resume=%t)", t.Issue.ID, t.Run.ID, sessIDToLog, executor.Kind, session.RanOnce)
			echo("[STEP 4/5 会话就绪] 本地智能体会话分配: SessionID=%s (Kind=%s, is_resume=%t)\n", sessIDToLog, executor.Kind, session.RanOnce)
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.SessionID = sessIDToLog
			})
		}
	}
	totalPrepMs := time.Since(prepStart).Milliseconds()
	c.logf("[AgentClient] prep timing run=%s job=%s skill_ms=%d mcp_ms=%d env_check_ms=%d materialize_ms=%d session_ms=%d total_prep_ms=%d",
		t.Run.ID, t.JobID, skillMs, mcpMs, envCheckMs, materializeMs, sessionMs, totalPrepMs)
	var inferenceMs, firstChunkMs, inferenceCalls, toolMs, toolCalls, retryOverheadMs int64
	buildRunTiming := func() *model.RunTimingBreakdown {
		return &model.RunTimingBreakdown{
			QueueWaitMs:     t.Run.QueueWaitMs,
			PrepMs:          totalPrepMs,
			SkillMs:         skillMs,
			MCPMs:           mcpMs,
			EnvCheckMs:      envCheckMs,
			MaterializeMs:   materializeMs,
			SessionMs:       sessionMs,
			InferenceMs:     atomic.LoadInt64(&inferenceMs),
			FirstChunkMs:    atomic.LoadInt64(&firstChunkMs),
			InferenceCalls:  int(atomic.LoadInt64(&inferenceCalls)),
			ToolMs:          atomic.LoadInt64(&toolMs),
			ToolCalls:       int(atomic.LoadInt64(&toolCalls)),
			RetryOverheadMs: atomic.LoadInt64(&retryOverheadMs),
		}
	}

	c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
		task.Phase = "ready"
		task.CurrentAction = "执行会话就绪，启动智能体推演循环"
	})

	var isTerminalComplete bool
	var runSucceeded bool
	// Guarantee workspace cleanup and host process termination on all exit branches
	defer func() {
		if session != nil {
			pool := c.ensureWarmPool()
			if isTerminalComplete || !runSucceeded || !session.RanOnce || session.Broken {
				pool.Invalidate(session.ExecutorID, session.WarmScopeKey)
				_ = session.cleanup(context.Background())
			} else {
				pool.Release(session.ExecutorID, session.WarmScopeKey, session.ID, session.Fingerprint)
			}
		}
		var activeCmd *exec.Cmd
		if session != nil {
			activeCmd = session.activeCmd
		}
		_ = cleaner.CleanupInstance(context.Background(), ws, procRuntime, activeCmd)
		c.RequestStorageRefresh()
	}()

	llm := ai.NewClient(executor.Model)
	var usage model.DiagnosisUsage
	apiCallCount := 0
	var nativeBootstrap string
	nativeRecoveries := t.Issue.ContextRecoveries
	singleComplete := func(ctx context.Context, system, prompt string) (string, error) {
		ctx = c.inferenceContext(ctx, t)
		if selectErr != nil {
			return "", selectErr
		}
		infStart := time.Now()
		atomic.AddInt64(&inferenceCalls, 1)
		defer func() {
			atomic.AddInt64(&inferenceMs, time.Since(infStart).Milliseconds())
		}()
		ctx = WithTaskMeta(ctx, TaskMeta{
			JobID:          t.JobID,
			RunID:          t.Run.ID,
			IssueID:        t.Issue.ID,
			AgentID:        t.Agent.ID,
			ExecutorID:     execID,
			Kind:           t.Kind,
			HasTools:       len(t.Tools) > 0,
			Workspace:      ws,
			SkillRoot:      skillRoot,
			MCPConfigFile:  mcpConfigFile,
			MCPServers:     activeMCPServers,
			SandboxSock:    sandboxProxy.Addr(),
			Revision:       revision,
			SoloTurn:       t.SoloTurn,
			SoloSessionGen: t.SoloSessionGen,
		})
		if executor.Kind != "api" {
			output := executor.Model.MaxTokens
			if output <= 0 {
				output = 8192
			}
			if err := aicontext.ReserveInference(ctx, model.InferenceReservation{ModelID: execID, InputTokens: int64(llm.EstimateTextTokens(system + prompt)), OutputTokens: int64(output), Estimated: true, Opaque: true}); err != nil {
				return "", err
			}
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.Phase = "reasoning"
				task.CurrentAction = fmt.Sprintf("运行本地执行器 (%s) 推演", executor.Kind)
			})
			var res commandExecResult
			var err error
			if session != nil {
				res, err = session.completeDetailed(ctx, system, prompt)
			} else {
				res, err = c.commandCompleteDetailedIn(ctx, executor, system, prompt, ws.WorkspaceDir, nil, nil)
			}
			if res.UsageReported || res.Usage.TotalTokens > 0 || res.Usage.PromptTokens > 0 || res.Usage.CompletionTokens > 0 {
				mu.Lock()
				usage.PromptTokens += res.Usage.PromptTokens
				usage.CompletionTokens += res.Usage.CompletionTokens
				if res.Usage.TotalTokens > 0 {
					usage.TotalTokens += res.Usage.TotalTokens
				} else {
					usage.TotalTokens += res.Usage.PromptTokens + res.Usage.CompletionTokens
				}
				mu.Unlock()
			}
			if res.Text != "" {
				c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
					task.LastOutput = tailSnippet(task.LastOutput, res.Text, 300)
				})
			}
			return res.Text, err
		}
		var b strings.Builder
		lastFlush := time.Now()
		var pendingChunk strings.Builder
		c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
			task.Phase = "reasoning"
			task.CurrentAction = "大模型因果推演中 (流式生成)"
		})
		apiCallCount++
		var apiStartBanner strings.Builder
		apiStartBanner.WriteString("\n" + strings.Repeat("=", 80) + "\n")
		if apiCallCount == 1 {
			apiStartBanner.WriteString(fmt.Sprintf("[AGENT-CLI CALL] API 模型调用 (第 1 轮推演): Provider=%s, Model=%s, BaseURL=%s\n", executor.Model.Provider, executor.Model.Model, executor.Model.BaseURL))
			apiStartBanner.WriteString(fmt.Sprintf("[SESSION ID] %s (is_resume=false)\n", issueUUID(t.Issue.ID)))
			apiStartBanner.WriteString(strings.Repeat("-", 80) + "\n")
			apiStartBanner.WriteString(fmt.Sprintf("[DISPATCHED PROMPT / 下发提示词与上下文] (生成时间: %s)\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC")))
			if strings.TrimSpace(system) != "" {
				apiStartBanner.WriteString("--- [SYSTEM PROMPT / 角色设定] ---\n")
				apiStartBanner.WriteString(strings.TrimSpace(system))
				apiStartBanner.WriteString("\n\n")
			}
			apiStartBanner.WriteString("--- [TASK PROMPT / 任务提示词] ---\n")
			apiStartBanner.WriteString(strings.TrimSpace(prompt))
			apiStartBanner.WriteString("\n")
		} else {
			apiStartBanner.WriteString(fmt.Sprintf("[AGENT-CLI CALL] API 模型调用 (第 %d 轮推演 - 多轮交互延续): Provider=%s, Model=%s\n", apiCallCount, executor.Model.Provider, executor.Model.Model))
			apiStartBanner.WriteString(fmt.Sprintf("[SESSION ID] %s (is_resume=true)\n", issueUUID(t.Issue.ID)))
			apiStartBanner.WriteString(strings.Repeat("-", 80) + "\n")
			apiStartBanner.WriteString(fmt.Sprintf("[STEP CONTEXT] 正在向模型交回工具执行结果并进行第 %d 步因果推演...\n", apiCallCount))
		}
		apiStartBanner.WriteString(strings.Repeat("-", 80) + "\n")
		apiStartBanner.WriteString("[MODEL OUTPUT START]\n")
		_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "log_chunk": apiStartBanner.String()}, nil)

		var streamOpts []ai.StreamOptions
		if executor.Model.MaxTokens > 0 {
			streamOpts = append(streamOpts, ai.StreamOptions{MaxTokens: executor.Model.MaxTokens})
		}
		outcome, err := llm.StreamChatWithOutcome(ctx, prompt, ai.AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
			if ttft := time.Since(infStart).Milliseconds(); ttft > 0 {
				atomic.CompareAndSwapInt64(&firstChunkMs, 0, ttft)
			}
			if b.Len()+len(chunk) > 1280000 {
				return fmt.Errorf("model output exceeds budget")
			}
			b.WriteString(chunk)
			pendingChunk.WriteString(chunk)
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.LastOutput = tailSnippet(task.LastOutput, chunk, 300)
			})
			if time.Since(lastFlush) >= 1*time.Second || pendingChunk.Len() >= 2048 {
				toSend := pendingChunk.String()
				pendingChunk.Reset()
				lastFlush = time.Now()
				_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "log_chunk": toSend}, nil)
			}
			return nil
		}, streamOpts...)
		if pendingChunk.Len() > 0 {
			_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "log_chunk": pendingChunk.String()}, nil)
		}
		if outcome != nil {
			u := outcome.Usage
			usage.PromptTokens += u.PromptTokens
			usage.CompletionTokens += u.CompletionTokens
			usage.TotalTokens += u.TotalTokens
			var apiEndBanner strings.Builder
			apiEndBanner.WriteString(fmt.Sprintf("\n[MODEL OUTPUT END] (Tokens: Prompt=%d, Completion=%d, Total=%d)\n", u.PromptTokens, u.CompletionTokens, u.TotalTokens))
			apiEndBanner.WriteString(strings.Repeat("=", 80) + "\n\n")
			_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "log_chunk": apiEndBanner.String()}, nil)
		} else {
			_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "log_chunk": "\n[MODEL OUTPUT END]\n" + strings.Repeat("=", 80) + "\n\n"}, nil)
		}
		if err == nil && (outcome == nil || !outcome.Completed) {
			err = fmt.Errorf("remote model stream did not complete")
		}
		return b.String(), err
	}

	maxRetries := c.MaxRetries
	if t.MaxRetries > 0 {
		maxRetries = t.MaxRetries
	}
	if maxRetries <= 0 {
		maxRetries = 3
	}

	complete := func(ctx context.Context, system, prompt string) (string, error) {
		if selectErr != nil {
			return "", selectErr
		}
		var lastErr error
		rotatedMissingSolo := false
		rotatedFromResume := false
		for attempt := 1; attempt <= maxRetries; attempt++ {
			if ctx.Err() != nil {
				if lastErr != nil && !errors.Is(lastErr, ctx.Err()) {
					return "", fmt.Errorf("%w: %v", ctx.Err(), lastErr)
				}
				return "", ctx.Err()
			}
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.Step++
				if attempt == 1 {
					task.CurrentAction = fmt.Sprintf("智能体诊断分析 (步骤 %d)", task.Step)
				} else {
					task.CurrentAction = fmt.Sprintf("智能体诊断分析 (重试 %d/%d, 步骤 %d)", attempt, maxRetries, task.Step)
				}
			})
			if nativeBootstrap == "" {
				if t.Kind == "solo" && len(t.SoloHistory) > 0 && t.NativeSessionActive {
					nativeBootstrap = diagnosis.FormatSoloConversationPrompt(t.SoloHistory, t.SoloTurn, t.Issue.Question)
				} else {
					nativeBootstrap = prompt
				}
			}
			promptToSend := prompt
			if rotatedMissingSolo && t.Kind == "solo" && len(t.SoloHistory) > 0 {
				promptToSend = diagnosis.FormatSoloConversationPrompt(t.SoloHistory, t.SoloTurn, t.Issue.Question)
			}
			if attempt > 1 && lastErr != nil && !rotatedFromResume {
				promptToSend += fmt.Sprintf("\n\n[PLATFORM RETRY NOTICE]: Previous execution attempt failed with error: %v. Please ensure you output strictly plain text JSON (do not invoke native function calls) following the platform protocol.", lastErr)
			}
			rotatedFromResume = false
			wasResume := session != nil && session.RanOnce
			ans, err := singleComplete(ctx, system, promptToSend)
			if err == nil {
				unverifiedInheritedResume = false
				if session != nil && session.ID != "" {
					sessionID = session.ID
					c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
						task.SessionID = session.ID
					})
				}
				return ans, nil
			}
			lastErr = err
			if isNonRetryableExecutorError(err) {
				c.logf("[AgentClient] non-retryable executor error detected: %v; aborting retries", err)
				return "", err
			}
			if ai.IsContextExceeded(err) {
				if session != nil && nativeRecoveries < 1 {
					mu.Lock()
					memory := checkpointMemory
					mu.Unlock()
					if memory != "" {
						bootstrap := nativeRecoveryPrompt(nativeBootstrap, memory, prompt)
						if executor.Model.ContextWindow > 0 {
							if budgetErr := llm.CheckContext(ctx, system, bootstrap, 0); budgetErr != nil {
								return "", budgetErr
							}
						}
						if saveErr := checkpoint(memory, "native_context_recovery"); saveErr != nil {
							return "", saveErr
						}
						if resetErr := session.restartForContext(); resetErr != nil {
							return "", resetErr
						}
						unverifiedInheritedResume = false
						nativeRecoveries++
						if e := checkpoint("", "context_resuming"); e != nil {
							return "", e
						}
						answer, recoveryErr := singleComplete(ctx, system, bootstrap)
						phase := "context_recovered"
						if recoveryErr != nil {
							phase = "context_recovery_failed"
						}
						if e := checkpoint("", phase); e != nil {
							return "", e
						}
						aicontext.RecordRecovery(recoveryErr == nil)
						return answer, recoveryErr
					}
				}
				return "", err
			}
			if ctx.Err() != nil {
				if lastErr != nil && !errors.Is(lastErr, ctx.Err()) {
					return "", fmt.Errorf("%w: %v", ctx.Err(), lastErr)
				}
				return "", ctx.Err()
			}
			if attempt < maxRetries {
				retryStart := time.Now()
				backoff := time.Duration(attempt*2) * time.Second
				execID := executor.ID
				if execID == "" {
					execID = executor.Kind
				}
				c.logf("[AgentClient] agent executable %q call failed (attempt %d/%d): %v; retrying in %v...", execID, attempt, maxRetries, err, backoff)
				c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
					task.Phase = "retrying"
					task.CurrentAction = fmt.Sprintf("执行异常 (%v)，等待 %v 后重试 (%d/%d)", err, backoff, attempt+1, maxRetries)
				})
				if session != nil {
					if isSessionNotFoundError(err) || (wasResume && isSessionCollisionError(err)) || (wasResume && (unverifiedInheritedResume || attempt >= 2)) {
						c.logf("[AgentClient] resume session (%s) failed (inherited=%t, attempt=%d/%d): %v; rotating to fresh session", session.ID, unverifiedInheritedResume, attempt, maxRetries, err)
						session.rotateMissingSession()
						unverifiedInheritedResume = false
						rotatedMissingSolo = true
						rotatedFromResume = true
						if session.ID != "" {
							sessionID = session.ID
						} else {
							sessionID = issueUUID(session.IssueID)
						}
						c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
							task.SessionID = session.ID
						})
					} else if !session.RanOnce && isSessionCollisionError(err) {
						session.rotateCollidingID()
					} else {
						session.resetAfterFailure()
					}
				}
				select {
				case <-ctx.Done():
					atomic.AddInt64(&retryOverheadMs, time.Since(retryStart).Milliseconds())
					if lastErr != nil && !errors.Is(lastErr, ctx.Err()) {
						return "", fmt.Errorf("%w: %v", ctx.Err(), lastErr)
					}
					return "", ctx.Err()
				case <-time.After(backoff):
					atomic.AddInt64(&retryOverheadMs, time.Since(retryStart).Milliseconds())
				}
			}
		}
		return "", lastErr
	}
	tool := func(ctx context.Context, req diagnosis.ToolRequest) (output json.RawMessage, toolErr error) {
		if t.Kind == "solo" && req.Name != "submit_analysis_artifact" && (len(t.Tools) == 0 || diagnosis.FindTool(t.Tools, req.Name) == nil) {
			return nil, fmt.Errorf("tool %q is not enabled for this solo task", req.Name)
		}
		toolStart := time.Now()
		atomic.AddInt64(&toolCalls, 1)
		defer func() {
			atomic.AddInt64(&toolMs, time.Since(toolStart).Milliseconds())
		}()
		operationKey := ""
		if t.ExecutionCapabilities.ContextProtocolVersion >= diagnosis.OperationJournalVersion && diagnosis.LocalToolNeedsJournal(req.Name) {
			var operation struct {
				Key    string          `json:"key"`
				State  string          `json:"state"`
				Output json.RawMessage `json:"output"`
			}
			if err := c.call(ctx, "begin-operation", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &operation); err != nil {
				return nil, fmt.Errorf("%w: acquire local operation: %v", aicontext.ErrPersistence, err)
			}
			if operation.State == "completed" {
				return operation.Output, nil
			}
			if operation.State != "executing" || operation.Key == "" {
				return nil, fmt.Errorf("%w: invalid operation grant", aicontext.ErrPersistence)
			}
			operationKey = operation.Key
		}
		if t.ExecutionCapabilities.ContextProtocolVersion >= 1 {
			defer func() {
				if toolErr != nil {
					if operationKey != "" {
						if isDeterministicClientError(toolErr) {
							// Client deterministically rejected the operation; unwind the journal on manager so UnverifiedOperations decreases
							var unwound struct {
								Ref string `json:"result_ref"`
							}
							unwindPayload := map[string]any{
								"job_id":        t.JobID,
								"run_id":        t.Run.ID,
								"tool":          req,
								"operation_key": operationKey,
								"not_executed":  true,
								"error":         toolErr.Error(),
							}
							if uErr := c.call(ctx, "context-result", unwindPayload, &unwound); uErr != nil {
								// If unwinding itself failed due to network/server crash, escalate to persistence error
								toolErr = fmt.Errorf("%w: unwind failed: %v (original: %v)", aicontext.ErrPersistence, uErr, toolErr)
							}
							// Otherwise keep toolErr as a recoverable non-persistence error so ReAct can provide tool_help to LLM!
							return
						}
						toolErr = fmt.Errorf("%w: local operation outcome requires verification: %v", aicontext.ErrPersistence, toolErr)
					}
					return
				}
				if operationKey == "" {
					switch req.Name {
					case "read_local_log_context", "run_log_analysis", "export_match_results", "request_log_materialization", "register_local_evidence", "register_remote_evidence", "submit_analysis_artifact":
					default:
						return
					}
				}
				var saved struct {
					Ref string `json:"result_ref"`
				}
				resultPayload := map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req, "tool_output": output}
				if operationKey != "" {
					resultPayload["operation_key"] = operationKey
				}
				if err := c.call(ctx, "context-result", resultPayload, &saved); err != nil {
					output = nil
					toolErr = fmt.Errorf("%w: %v", aicontext.ErrPersistence, err)
					return
				}
				var object map[string]json.RawMessage
				if saved.Ref != "" && json.Unmarshal(output, &object) == nil && object != nil {
					object["_result_ref"], _ = json.Marshal(saved.Ref)
					output, _ = json.Marshal(object)
				}
			}()
		}

		c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
			task.Phase = "tool"
			brief := formatToolBrief(req)
			if brief != "" {
				task.CurrentAction = fmt.Sprintf("执行诊断工具 %s (%s)", req.Name, brief)
			} else {
				task.CurrentAction = fmt.Sprintf("执行诊断工具 %s", req.Name)
			}
		})
		defer func() {
			c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
				task.Phase = "tool_done"
				task.CurrentAction = fmt.Sprintf("工具 %s 执行完毕，整理结果交回智能体", req.Name)
			})
		}()
		reqBytes, _ := json.Marshal(req)
		switch req.Name {
		case "read_local_log_context":
			return broker.readLocalContext(ctx, t, req)
		case "run_log_analysis":
			return broker.runLogAnalysis(ctx, t, req)
		case "sandbox_push":
			var pushReq model.SandboxPushRequest
			if err := json.Unmarshal(reqBytes, &pushReq); err != nil {
				return nil, fmt.Errorf("invalid sandbox_push arguments: %w", err)
			}
			pushReq.JobID, pushReq.RunID = t.JobID, t.Run.ID
			var out json.RawMessage
			e := c.call(ctx, "sandbox/push", pushReq, &out)
			return out, e
		case "sandbox_exec":
			var execReq model.SandboxExecRequest
			if err := json.Unmarshal(reqBytes, &execReq); err != nil {
				return nil, fmt.Errorf("invalid sandbox_exec arguments: %w", err)
			}
			execReq.JobID, execReq.RunID = t.JobID, t.Run.ID
			var out json.RawMessage
			e := c.call(ctx, "sandbox/exec", execReq, &out)
			return out, e
		case "sandbox_pull":
			var pullReq model.SandboxPullRequest
			if err := json.Unmarshal(reqBytes, &pullReq); err != nil {
				return nil, fmt.Errorf("invalid sandbox_pull arguments: %w", err)
			}
			pullReq.JobID, pullReq.RunID = t.JobID, t.Run.ID
			var out json.RawMessage
			e := c.call(ctx, "sandbox/pull", pullReq, &out)
			return out, e
		case "register_remote_evidence":
			var batchArgs struct {
				Items []model.RemoteEvidenceRegisterRequest `json:"items"`
			}
			_ = json.Unmarshal(reqBytes, &batchArgs)
			if len(batchArgs.Items) > 0 {
				if len(batchArgs.Items) > 32 {
					return nil, fmt.Errorf("register_remote_evidence batch items exceeds limit of 32 (got %d)", len(batchArgs.Items))
				}
				results := make([]map[string]interface{}, 0, len(batchArgs.Items))
				okCount, failCount := 0, 0
				for idx, item := range batchArgs.Items {
					item.JobID, item.RunID = t.JobID, t.Run.ID
					var itemOut json.RawMessage
					if itemErr := c.call(ctx, "evidence/register-remote", item, &itemOut); itemErr != nil {
						failCount++
						results = append(results, map[string]interface{}{"index": idx, "ok": false, "file": item.File, "start_line": item.StartLine, "error": itemErr.Error()})
					} else {
						okCount++
						results = append(results, map[string]interface{}{"index": idx, "ok": true, "evidence": json.RawMessage(itemOut)})
					}
				}
				return json.Marshal(map[string]interface{}{
					"results":          results,
					"registered_count": okCount,
					"failed_count":     failCount,
				})
			}
			var evReq model.RemoteEvidenceRegisterRequest
			if err := json.Unmarshal(reqBytes, &evReq); err != nil {
				return nil, fmt.Errorf("invalid register_remote_evidence arguments: %w", err)
			}
			evReq.JobID, evReq.RunID = t.JobID, t.Run.ID
			var out json.RawMessage
			e := c.call(ctx, "evidence/register-remote", evReq, &out)
			return out, e
		case "export_match_results":
			if data, e := broker.exportMatches(req.ID); e == nil {
				return data, nil
			}
			var out json.RawMessage
			e := c.call(ctx, "tool", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &out)
			return out, e
		case "request_log_materialization":
			var args struct {
				FileID    string                         `json:"file_id"`
				File      string                         `json:"file"`
				Selection model.MaterializationSelection `json:"selection"`
			}
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid request_log_materialization arguments: %w", err)
			}
			fileID := args.FileID
			if fileID == "" {
				fileID = args.File
			}
			manifest, localPath, err := broker.RequestMaterialization(ctx, fileID, args.Selection)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]interface{}{
				"manifest":   manifest,
				"local_path": localPath,
				"status":     "ready",
			})
		case "get_materialization_status":
			var args struct {
				MaterializationID string `json:"materialization_id"`
				ID                string `json:"id"`
			}
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid get_materialization_status arguments: %w", err)
			}
			matID := args.MaterializationID
			if matID == "" {
				matID = args.ID
			}
			var resp map[string]interface{}
			err := c.call(ctx, fmt.Sprintf("materializations/%s", matID), nil, &resp)
			if err != nil {
				return nil, err
			}
			return json.Marshal(resp)
		case "list_local_inputs":
			inputs, err := broker.ListLocalInputs()
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]interface{}{
				"inputs": inputs,
			})
		case "register_local_evidence":
			type localEvArg struct {
				MaterializationID string `json:"materialization_id"`
				File              string `json:"file"`
				StartLine         int64  `json:"start_line"`
				EndLine           int64  `json:"end_line"`
				Excerpt           string `json:"excerpt"`
				Statement         string `json:"statement"`
			}
			var batchArgs struct {
				Items []localEvArg `json:"items"`
			}
			_ = json.Unmarshal(reqBytes, &batchArgs)
			resolveLocalMat := func(item localEvArg) (string, int64, int64) {
				sl, el := item.StartLine, item.EndLine
				if sl <= 0 {
					sl = 1
				}
				if el <= 0 || el < sl {
					el = sl
				}
				if el-sl >= 100 {
					el = sl + 99
				}
				matID := strings.TrimSpace(item.MaterializationID)
				if matID == "" || strings.HasPrefix(matID, "inputs/") || strings.Contains(matID, "/") || strings.Contains(matID, "\\") {
					targetFile := item.File
					if targetFile == "" {
						targetFile = matID
					}
					inputs, _ := broker.ListLocalInputs()
					cleanTarget := strings.TrimPrefix(strings.TrimPrefix(targetFile, "../"), "inputs/")
					var matchedMatID string
					for _, in := range inputs {
						inClean := strings.TrimPrefix(in.LocalRelativePath, "inputs/")
						srcClean := strings.TrimPrefix(in.SourceRelativePath, "inputs/")
						if cleanTarget != "" && (in.LocalRelativePath == cleanTarget || inClean == cleanTarget || in.SourceRelativePath == cleanTarget || srcClean == cleanTarget || strings.HasSuffix(in.LocalRelativePath, cleanTarget) || strings.HasSuffix(inClean, cleanTarget) || strings.HasSuffix(in.SourceRelativePath, cleanTarget) || strings.HasSuffix(srcClean, cleanTarget)) {
							matchedMatID = in.MaterializationID
							if in.Complete {
								break
							}
						}
					}
					if matchedMatID == "" && len(inputs) == 1 {
						matchedMatID = inputs[0].MaterializationID
					}
					if matchedMatID != "" {
						matID = matchedMatID
					}
				}
				return matID, sl, el
			}
			if len(batchArgs.Items) > 0 {
				if len(batchArgs.Items) > 32 {
					return nil, fmt.Errorf("register_local_evidence batch items exceeds limit of 32 (got %d)", len(batchArgs.Items))
				}
				results := make([]map[string]interface{}, 0, len(batchArgs.Items))
				okCount, failCount := 0, 0
				for idx, item := range batchArgs.Items {
					matID, sl, el := resolveLocalMat(item)
					ev, itemErr := broker.RegisterLocalEvidence(ctx, matID, sl, el, item.Excerpt, item.Statement)
					if itemErr != nil {
						failCount++
						results = append(results, map[string]interface{}{"index": idx, "ok": false, "materialization_id": matID, "start_line": sl, "error": itemErr.Error()})
					} else {
						okCount++
						results = append(results, map[string]interface{}{"index": idx, "ok": true, "evidence": ev})
					}
				}
				return json.Marshal(map[string]interface{}{
					"results":          results,
					"registered_count": okCount,
					"failed_count":     failCount,
				})
			}
			var args localEvArg
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid register_local_evidence arguments: %w", err)
			}
			if args.StartLine <= 0 {
				args.StartLine = 1
			}
			if args.EndLine <= 0 {
				args.EndLine = args.StartLine
			}
			if args.EndLine < args.StartLine {
				args.EndLine = args.StartLine
			}
			if args.EndLine-args.StartLine >= 100 {
				args.EndLine = args.StartLine + 99
			}
			matID := strings.TrimSpace(args.MaterializationID)
			if matID == "" || strings.HasPrefix(matID, "inputs/") || strings.Contains(matID, "/") || strings.Contains(matID, "\\") {
				targetFile := args.File
				if targetFile == "" {
					targetFile = matID
				}
				inputs, _ := broker.ListLocalInputs()
				cleanTarget := strings.TrimPrefix(targetFile, "../")
				cleanTarget = strings.TrimPrefix(cleanTarget, "inputs/")
				var matchedMatID string
				// Try exact match or suffix match with inputs
				for _, in := range inputs {
					inClean := strings.TrimPrefix(in.LocalRelativePath, "inputs/")
					srcClean := strings.TrimPrefix(in.SourceRelativePath, "inputs/")
					if cleanTarget != "" && (in.LocalRelativePath == cleanTarget || inClean == cleanTarget || in.SourceRelativePath == cleanTarget || srcClean == cleanTarget || strings.HasSuffix(in.LocalRelativePath, cleanTarget) || strings.HasSuffix(inClean, cleanTarget) || strings.HasSuffix(in.SourceRelativePath, cleanTarget) || strings.HasSuffix(srcClean, cleanTarget)) {
						matchedMatID = in.MaterializationID
						if in.Complete {
							break // Prefer complete full materialization
						}
					}
				}
				if matchedMatID == "" && len(inputs) == 1 {
					matchedMatID = inputs[0].MaterializationID
				}
				if matchedMatID != "" {
					matID = matchedMatID
				}
			}
			ev, err := broker.RegisterLocalEvidence(ctx, matID, args.StartLine, args.EndLine, args.Excerpt, args.Statement)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]interface{}{
				"evidence_id": ev.ID,
				"evidence":    ev,
				"verified":    true,
			})
		case "submit_analysis_artifact":
			var args struct {
				Filename              string   `json:"filename"`
				FileType              string   `json:"file_type"`
				Description           string   `json:"description"`
				Summary               string   `json:"summary"`
				Content               string   `json:"content"`
				ContentEncoding       string   `json:"content_encoding"`
				SourcePath            string   `json:"source_path"`
				SourceMaterialization []string `json:"source_materializations"`
				Script                string   `json:"script"`
			}
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid submit_analysis_artifact arguments: %w", err)
			}
			desc := strings.TrimSpace(args.Description)
			if desc == "" {
				desc = strings.TrimSpace(args.Summary)
			}
			art, err := broker.SubmitAnalysisArtifactWithOptions(ctx, SubmitAnalysisArtifactOptions{
				Filename:              args.Filename,
				FileType:              args.FileType,
				Description:           desc,
				Content:               args.Content,
				ContentEncoding:       args.ContentEncoding,
				SourcePath:            args.SourcePath,
				SourceMaterialization: args.SourceMaterialization,
				Script:                args.Script,
			})
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]interface{}{
				"artifact_id":        art.ID,
				"artifact":           art,
				"filename":           art.Filename,
				"description":        art.Description,
				"size_bytes":         art.SizeBytes,
				"download_url":       art.DownloadURL,
				"share_download_url": art.ShareDownloadURL,
				"status":             "finalized",
			})
		default:
			var out json.RawMessage
			err := c.call(ctx, "tool", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &out)
			if err != nil {
				c.logf("[AgentClient] tool %s failed for run %s: %v", req.Name, t.Run.ID, err)
			}
			return out, err
		}
	}
	// Native executors use an explicitly estimated budget for platform-visible
	// input; their hidden history is never presented as a precise measurement.
	executionCtx := aicontext.WithPlanner(ctx, func(ctx context.Context, system, prompt string) aicontext.Budget {
		budget := llm.RequestBudget(ctx, []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": prompt}}, 0)
		// The legacy fallback window is not a declared deployment capacity.
		// Keep adapter/provider validation when the executor has no known window.
		if executor.Model.ContextWindow <= 0 {
			budget.Window = 0
		}
		return budget
	})
	execute := diagnosis.Execute
	if session != nil {
		execute = diagnosis.ExecuteSession
		t.NativeSessionActive = session.RanOnce
	}
	var err error
	var lastValidationDetail string
	baseInstructions := t.Agent.Instructions
	for correction := 0; correction < 3; correction++ {
		var result model.DiagnosisFinding
		result, err = execute(executionCtx, t, complete, tool, checkpoint)
		if err != nil {
			break
		}
		if len(result.OutputFiles) > 0 && broker != nil {
			limit := len(result.OutputFiles)
			if limit > 20 {
				limit = 20
			}
			for idx := 0; idx < limit; idx++ {
				spec := &result.OutputFiles[idx]
				if strings.TrimSpace(spec.ArtifactID) != "" || strings.TrimSpace(spec.Filename) == "" {
					continue
				}
				art, upErr := broker.SubmitAnalysisArtifactWithOptions(executionCtx, SubmitAnalysisArtifactOptions{
					Filename:        spec.Filename,
					FileType:        spec.FileType,
					Description:     spec.Description,
					Content:         spec.Content,
					ContentEncoding: spec.ContentEncoding,
					SourcePath:      spec.SourcePath,
				})
				if upErr != nil {
					c.logf("[AgentClient] auto-upload output_file %q failed for run %s: %v", spec.Filename, t.Run.ID, upErr)
					continue
				}
				if art != nil {
					spec.ArtifactID = art.ID
					spec.Content = ""
				}
			}
		}
		c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
			task.Phase = "reporting"
			task.CurrentAction = "诊断完成，向管理端上报分析发现与结论"
		})
		mu.Lock()
		var completeResp struct {
			Ok       bool `json:"ok"`
			Terminal bool `json:"terminal"`
		}
		completePayload := map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "result": result, "usage": usage, "timing": buildRunTiming()}
		if reported := reportedSessionID(); reported != "" {
			completePayload["session_id"] = reported
			completePayload["executor_kind"] = execKind
		}
		err = c.call(ctx, "complete", completePayload, &completeResp)
		mu.Unlock()
		if err == nil {
			runSucceeded = true
			isTerminalComplete = completeResp.Terminal
			c.logf("[AgentClient] run %s session_id %s completed successfully (terminal=%t)", t.Run.ID, sessionID, completeResp.Terminal)
			if completeResp.Terminal {
				c.checkAndPurgeJobCache(t.JobID)
			}
		}
		var validation *completionValidationError
		if !errors.As(err, &validation) || correction == 2 {
			break
		}
		lastValidationDetail = validation.detail
		c.logf("[AgentClient] run %s validation rejected by manager: %s (attempt %d/3)", t.Run.ID, validation.detail, correction+1)
		if t.Kind == "squad" {
			isPlanningPhase := t.Issue.Kind == "squad_leader" && ((t.Squad != nil && t.Squad.Acceptance != nil && len(t.Squad.Acceptance.Criteria) == 0) ||
				strings.Contains(validation.detail, "首次执行必须使用 plan") ||
				strings.Contains(validation.detail, "制定验收标准") ||
				strings.Contains(validation.detail, "验收标准需要唯一 ID"))
			if isPlanningPhase {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【首轮强制规划约束】：当前任务处于首次验收规划阶段，严禁使用 workflow_action='dispatch' 或 'complete'！必须返回 workflow_action='plan'，并在 acceptance_criteria 中生成 1..12 条具体可观测的验收标准（包含 id、description、verification），同时必须提供完整的 summary 与 memory（建议置于 criteria 之前以防截断）。不得在此轮包含 assignments。\n参考格式：{\"result\":{\"summary\":\"...\",\"memory\":\"...\",\"workflow_action\":\"plan\",\"acceptance_criteria\":[{\"id\":\"C1\",\"description\":\"...\",\"verification\":\"...\"}]}}"
				_ = checkpoint("", "首轮规划校验驳回", fmt.Sprintf("\n[首轮规划校验驳回]\n[SQUAD VALIDATION REJECTED] %s\n[首轮整改引导] 当前阶段处于首轮验收标准制定阶段。必须返回 workflow_action='plan' 并提供 1..12 条验收标准 acceptance_criteria 以及完整的 summary 与 memory，严禁在此轮分派 dispatch 或交付 complete。\n", validation.detail))
			} else if strings.Contains(validation.detail, "严禁因报告截断返回 blocked") || strings.Contains(validation.detail, "阶段交付报告已在平台完整记录") || strings.Contains(validation.detail, "完整提供") {
				targetCriteriaDesc := "全部已固化验收标准"
				if t.Squad != nil && t.Squad.Acceptance != nil && len(t.Squad.Acceptance.Criteria) > 0 {
					var cIDs []string
					for _, c := range t.Squad.Acceptance.Criteria {
						if c.ID != "" {
							cIDs = append(cIDs, c.ID)
						}
					}
					if len(cIDs) > 0 {
						targetCriteriaDesc = fmt.Sprintf("验收标准（%s）", strings.Join(cIDs, ", "))
					}
				}
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					fmt.Sprintf("\n【纠偏提示】：阶段交付报告已在当前任务上下文（task.squad.tasks）中完整提供，并未发生截断。请查阅上下文中的报告内容，直接核对%s并修改输出，严禁再次返回 blocked！", targetCriteriaDesc)
				_ = checkpoint("", "截断误报校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 交付报告已完整存在于上下文中，请直接核对验收标准并修改输出。\n", validation.detail))
			} else if strings.Contains(validation.detail, "反幻觉门禁拦截") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【诊断证据门禁整改引导】：当前专业日志诊断任务要求通过的验收项必须提供真实登记的物理日志证据 ID（evidence_ids）。请核查已完成阶段或当前阶段已登记的证据 ID 并填入 acceptance_checks；若尚未完成取证，请使用 workflow_action='dispatch' 分派成员补充取证，严禁无证据直接宣告 passed。"
				_ = checkpoint("", "证据门禁校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 通过的验收项必须提供真实登记的物理日志证据 ID（evidence_ids）。\n", validation.detail))
			} else if strings.Contains(validation.detail, "因果时序审查未通过") || strings.Contains(validation.detail, "根因结论必须提供可验证因果链") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【因果时序门禁整改引导】：当前判定了根因组件，必须提供合法的因果链 causal_links，且原因时间必须早于或等于结果时间。请核实证据时间戳并调整因果链起止组件；若证据不足以确认因果，请撤销 root_cause_component 或分派整改任务。"
				_ = checkpoint("", "因果门禁校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 根因因果链必须严格满足时序先后因果关系。\n", validation.detail))
			} else if strings.Contains(validation.detail, "materialization_not_found") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【物化缺失整改引导】：沙箱 `/inputs/` 中的零下载日志文件没有本地物化记录，切勿仅修改行号重试。请二选一完成证据登记：\n" +
					"1) 【推荐・零下载直登】：调用 `register_remote_evidence`（支持 `items` 数组批量）：`{\"tool\":{\"name\":\"register_remote_evidence\",\"file\":\"<授权日志相对路径>\",\"start_line\":120,\"end_line\":125,\"excerpt\":\"<原文片段>\",\"statement\":\"<结论>\"}}`；\n" +
					"2) 【先物化再登记】：先调用 `request_log_materialization`（闭区间 `end_line - start_line + 1 <= 20000`，如 1-20000、20001-40000）获取 `materialization_id`，再批量通过 `register_local_evidence`（`items` 数组）或交付 `result.register_evidences` 登记。"
				_ = checkpoint("", "物化记录缺失校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 沙箱日志无物化记录：请改用 register_remote_evidence 零下载直登，或先 request_log_materialization 再登记证据。\n", validation.detail))
			} else if strings.Contains(validation.detail, "evidence_quota_exhausted") || strings.Contains(validation.detail, "证据配额已达上限") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【证据配额已满纠偏引导】：当前任务证据总量已达上限，切勿修改行号重试登记新证据！请：\n" +
					"1) 清空或移除 result.register_evidences；\n" +
					"2) 在 observations / acceptance_checks / memory_records 中直接复用任务内已登记的 evidence_ids；\n" +
					"3) 对没有现成已登记 evidence_ids 的 memory_records，请将其降级为 kind=\"hypothesis\" 或 \"unknown\"（或移除对应 fact 条目）后立即重新提交 complete。"
				_ = checkpoint("", "证据配额已满校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[纠偏引导] 任务证据配额已达上限，请停止登记新证据，清空 register_evidences 并复用既有 evidence_ids（或将无证据条目标记为 hypothesis/unknown）后重新提交。\n", validation.detail))
			} else if strings.Contains(validation.detail, "证据登记校验未通过") || strings.Contains(validation.detail, "evidence_registration_rejected") || strings.Contains(validation.detail, "证据登记失败") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【证据登记原地纠偏引导】：你提交的 register_evidences 存在行号越界、文件不存在或内容不匹配。请仔细核实日志文件的实际行数与物理行号，修正 register_evidences 字段中的 start_line 和 end_line 后重新提交结果（多条请一次批量提交），严禁放弃取证或直接忽略证据！"
				_ = checkpoint("", "证据登记校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[原地纠偏引导] 证据登记参数未通过校验，请修正行号后重新提交。\n", validation.detail))
			} else if strings.Contains(validation.detail, "invalid memory record") || strings.Contains(validation.detail, "too many delivery memory records") || strings.Contains(validation.detail, "fact requires registered evidence") || strings.Contains(validation.detail, "invalid memory kind") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【结构化记忆字段与长度整改引导】：你提交的 result.memory_records 未通过平台校验。请确保：\n" +
					"1) memory_records 总数 <= 32；\n" +
					"2) 每条记录必须包含非空 id（<= 160 字节）、合法 kind（fact|hypothesis|excluded|decision|todo|unknown）；若提示 `fact requires registered evidence`，请先通过 `register_remote_evidence` / `register_local_evidence`（支持 `items` 批量）或交付 `result.register_evidences` 登记真实证据并填入 `evidence_ids`，或将该条暂时降级为 `kind=\"hypothesis\"` / `\"unknown\"`；\n" +
					"3) evidence_ids <= 32，source_issue_ids <= 64，memory_references <= 64，content <= 8000 字节；\n" +
					"4) 若分析内容较长，请将详尽说明放入 result.report，memory_records 仅保留精炼结构化条目后重新提交。"
				_ = checkpoint("", "结构化记忆校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] result.memory_records 未通过校验（kind=fact 必须附带已登记 evidence_ids，或降级为 hypothesis/unknown）。\n", validation.detail))
			} else if t.Issue.Kind != "squad_leader" || strings.Contains(validation.detail, "只有队长") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【队员整改引导】：你是小队队员，无权制定验收标准、提交验收或分派任务。请在 report 中提供当前阶段的分析与排查成果，并返回 workflow_action='complete'（或遇到外部不可抗力时返回 blocked）。严禁在输出中包含 acceptance_criteria、acceptance_checks 或 assignments。"
				_ = checkpoint("", "队员输出校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[队员整改引导] 队员无权制定验收标准、提交验收或分派任务。请在 report 中提供阶段交付成果，并返回 workflow_action='complete'，严禁包含 acceptance_criteria、acceptance_checks 或 assignments。\n", validation.detail))
			} else if strings.Contains(validation.detail, "小队结果需要 summary 和 memory") {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n【输出完整性要求】：小队结果必须同时提供有效的 summary 与 memory 字段，并符合内容长度限制。若输出被截断，请精简冗余内容并确保关键字段完整输出。"
				_ = checkpoint("", "小队输出校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 小队结果必须包含完整的 summary 与 memory。请补充完整后重新提交。\n", validation.detail))
			} else if strings.Contains(validation.detail, "验收结论") || strings.Contains(validation.detail, "固化验收标准") || strings.Contains(validation.detail, "固化标准") || strings.Contains(validation.detail, "验收依据") || strings.Contains(validation.detail, "验收项") || strings.Contains(validation.detail, "验收状态") {
				targetCriteriaDesc := "全部已固化验收标准"
				if t.Squad != nil && t.Squad.Acceptance != nil && len(t.Squad.Acceptance.Criteria) > 0 {
					var cIDs []string
					for _, c := range t.Squad.Acceptance.Criteria {
						if c.ID != "" {
							cIDs = append(cIDs, c.ID)
						}
					}
					if len(cIDs) > 0 {
						targetCriteriaDesc = fmt.Sprintf("已固化的验收标准（%s）", strings.Join(cIDs, ", "))
					}
				}
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					fmt.Sprintf("\n【验收核对格式与依据整改引导】：最终交付时必须在 acceptance_checks 中完整、逐项提交%s的核对结论。每个核对项必须引用真实的 criterion_id（不得编造未定义的标准 ID）、说明判断理由 reason，并通过 evidence_issue_ids 引用本任务已完成且有交付报告的阶段 ID。若确实已完成请修正验收项结论后重新提交 complete；若确实需要整改或补充测试，请使用 workflow_action='dispatch' 分派任务。", targetCriteriaDesc)
				_ = checkpoint("", "小队验收核对驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 请核对%s并修正 acceptance_checks 字段。\n", validation.detail, targetCriteriaDesc))
			} else {
				t.Agent.Instructions = baseInstructions + "\n[小队流程校验驳回 / SQUAD VALIDATION REJECTED]: " + validation.detail +
					"\n如果验收标准尚未全部通过或需要整改，请使用 workflow_action='dispatch' 分派整改/复核阶段任务（assignments），或使用 workflow_action='blocked' 等待人工介入。不得在验收项未全通过时提交 complete。"
				_ = checkpoint("", "小队验收校验驳回", fmt.Sprintf("\n[SQUAD VALIDATION REJECTED] %s\n[整改引导] 验收标准尚未全部通过。请使用 workflow_action='dispatch' 分派整改阶段任务，或使用 workflow_action='blocked' 等待人工介入。\n", validation.detail))
			}
		} else {
			// The rejected finding has not changed the job. Let the model correct
			// its result within the same lease and existing server-side tool budget.
			// In particular, peer replies never grant access to foreign evidence.
			t.Agent.Instructions = baseInstructions + "\nPrevious finding rejected by Manager validation: " + validation.detail +
				"\nCorrect the finding using only registered evidence authorized for this component. " +
				"Peer reports and verification replies do not expand your file scope. " +
				"Do not cite evidence from another component's files; leave its conclusions for SRE synthesis."
			if strings.Contains(validation.detail, "claims must cite platform evidence") || strings.Contains(validation.detail, "insufficient verdict") {
				t.Agent.Instructions += "\nIf evidence cannot be found because log files are missing or searches returned 0 matches, return verdict='insufficient' with empty observations:[], hypotheses:[], and record the missing data in unknowns."
			}
			_ = checkpoint("", "修正结果校验", "\n[VALIDATION CORRECTION] "+validation.detail+"\n")
		}
	}
	if err != nil {
		c.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) {
			task.Phase = "failed"
			task.CurrentAction = fmt.Sprintf("诊断执行失败: %v", err)
		})
		c.logf("[AgentClient] run %s session_id %s failed: %v", t.Run.ID, sessionID, err)
		failMsg := err.Error()
		if lastValidationDetail != "" && !strings.Contains(failMsg, lastValidationDetail) {
			failMsg = fmt.Sprintf("%s（前序阶段曾被校验驳回：%s）", failMsg, lastValidationDetail)
		}
		if c.Token != "" {
			failMsg = strings.ReplaceAll(failMsg, c.Token, "[REDACTED]")
		}
		if len(failMsg) > 600 {
			failMsg = failMsg[:600] + "..."
		}
		// Report failure to Manager even when the execution context deadline has already expired
		failParent := parent
		if failParent == nil || failParent.Err() != nil {
			failParent = context.Background()
		}
		failCtx, failCancel := context.WithTimeout(failParent, 10*time.Second)
		defer failCancel()
		var failResp struct {
			Ok       bool `json:"ok"`
			Terminal bool `json:"terminal"`
		}
		failPayload := map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "error": fmt.Sprintf("执行失败: %s", failMsg), "timing": buildRunTiming()}
		if session != nil && session.ID != "" {
			failPayload["session_id"] = session.ID
			failPayload["executor_kind"] = execKind
		}
		_ = c.call(failCtx, "fail", failPayload, &failResp)
		if failResp.Terminal {
			c.checkAndPurgeJobCache(t.JobID)
		}
	}
}

// Preflight expands authorized configured inputs and downloads at most 500 MiB.
// Larger files and failures remain explicitly available through on-demand tools.
func (c *Client) preMaterializeConfiguredInputs(ctx context.Context, t diagnosis.Task, broker *TaskBroker, logFn ...func(string)) []string {
	emit := func(message string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](message)
		}
	}
	if broker == nil {
		emit("  • 未匹配到需要下载的日志 (本地执行环境尚未初始化挂载通道)。\n")
		return nil
	}
	candidates := t.ConfiguredFiles
	if len(candidates) == 0 && t.FileAccess != nil {
		candidates = t.FileAccess.Include
	}

	if len(candidates) == 0 && t.Issue.Component != "" {
		// Discover authorized files via find_files catalog for default/legacy mode
		emit(fmt.Sprintf("[PRECHECK] 组件 (%s) 日志配置为兼容/缺省模式，正在向平台查询已授权的组件日志列表...\n", t.Issue.Component))
		seenEntry := map[string]bool{}
		compParts := strings.Split(t.Issue.Component, ",")
		type partResult struct {
			paths []string
		}
		results := make([]partResult, len(compParts))
		var findWG sync.WaitGroup
		for idx, rawPart := range compParts {
			part := strings.ToLower(strings.TrimSpace(rawPart))
			if part == "" {
				continue
			}
			findWG.Add(1)
			go func(i int, p string) {
				defer findWG.Done()
				var partOut struct {
					Entries []struct {
						Path string `json:"path"`
						Name string `json:"name"`
					} `json:"entries"`
				}
				err := c.call(ctx, "tool", map[string]interface{}{
					"job_id": t.JobID,
					"run_id": t.Run.ID,
					"tool": diagnosis.ToolRequest{
						Name:    "find_files",
						Pattern: "*" + p + "*",
						Limit:   5,
					},
				}, &partOut)
				if err == nil {
					for _, entry := range partOut.Entries {
						if entry.Path != "" {
							results[i].paths = append(results[i].paths, entry.Path)
						}
					}
				}
			}(idx, part)
		}
		findWG.Wait()
		for _, r := range results {
			for _, p := range r.paths {
				if !seenEntry[p] {
					candidates = append(candidates, p)
					seenEntry[p] = true
				}
			}
		}
		// If specific component pattern returned empty, try fallback to all allowed files in catalog
		if len(candidates) == 0 {
			var findOut struct {
				Entries []struct {
					Path string `json:"path"`
					Name string `json:"name"`
				} `json:"entries"`
			}
			_ = c.call(ctx, "tool", map[string]interface{}{
				"job_id": t.JobID,
				"run_id": t.Run.ID,
				"tool": diagnosis.ToolRequest{
					Name:    "find_files",
					Pattern: "*",
					Limit:   5,
				},
			}, &findOut)
			for _, entry := range findOut.Entries {
				if entry.Path != "" && !seenEntry[entry.Path] {
					candidates = append(candidates, entry.Path)
					seenEntry[entry.Path] = true
				}
			}
		}
		if len(candidates) == 0 {
			emit("[PRECHECK] 平台未发现与当前诊断组件匹配的授权日志文件。\n")
			emit(fmt.Sprintf("  • 未匹配到需要下载的日志 (组件 %s 在平台中未检索到授权的日志文件)。\n", t.Issue.Component))
			return nil
		}
		emit(fmt.Sprintf("[PRECHECK] 自动检索到 %d 个授权日志文件，准备预下载...\n", len(candidates)))
	}

	if len(candidates) == 0 {
		if t.Issue.Component == "" {
			emit("  • 未匹配到需要下载的日志 (当前任务未指定目标组件或为协同编排阶段)。\n")
		} else {
			emit(fmt.Sprintf("  • 未匹配到需要下载的日志 (组件 %s 未配置或未检索到授权日志)。\n", t.Issue.Component))
		}
		return nil
	}

	emit(fmt.Sprintf("[STEP 5/5 待下载清单] 匹配到 %d 项组件授权日志，准备执行预下载:\n", len(candidates)))
	for i, raw := range candidates {
		emit(fmt.Sprintf("  • [待下载 %d/%d] %s\n", i+1, len(candidates), strings.TrimPrefix(strings.TrimSpace(raw), "./")))
	}
	emit("\n")

	type downloadedItem struct {
		file     string
		localRel string
		size     int64
		sha      string
	}
	var downloadedItems []downloadedItem
	var skippedItems []string

	var used int64
	files := c.configuredPrefetchInputs(ctx, t, candidates, emit)
	singleLimitMB := t.MaxPrefetchSingleFileMB
	if singleLimitMB <= 0 {
		singleLimitMB = 100
	}
	totalLimitMB := t.MaxPrefetchTotalMB
	if totalLimitMB <= 0 {
		totalLimitMB = 500
	}
	singleLimitBytes := int64(singleLimitMB) << 20
	totalLimitBytes := int64(totalLimitMB) << 20

	emit(fmt.Sprintf("[PRECHECK] 去重后 %d 个完整授权路径；单文件上限 %d MiB，本次累计预下载上限 %d MiB。\n", len(files), singleLimitMB, totalLimitMB))

	type candidateToDownload struct {
		file preflightInput
		sel  model.MaterializationSelection
	}
	var toDownload []candidateToDownload
	var plannedBudget int64

	hasExplicitTimeWindow := t.WindowStart != "" || t.WindowEnd != ""

	for _, file := range files {
		if ctx.Err() != nil {
			emit("[PRECHECK] 日志准备被取消，未下载文件不能视为本地已就绪。\n")
			break
		}
		isSnapshot := logdata.IsStaticSnapshotFile(file.File)
		if !hasExplicitTimeWindow || isSnapshot {
			if singleLimitBytes > 0 && file.Size > singleLimitBytes {
				emit(fmt.Sprintf("[PRECHECK] %s (%d bytes) 超出单文件预下载上限 (%d MiB)；可由 Agent 使用 run_log_analysis mode=platform 完整扫描。\n", file.File, file.Size, singleLimitMB))
				skippedItems = append(skippedItems, fmt.Sprintf("%s (%d 字节, 超出 %d MiB 单文件上限)", file.File, file.Size, singleLimitMB))
				continue
			}
			if !fitsPrefetchLimits(file.Size, plannedBudget, singleLimitBytes, totalLimitBytes) {
				emit(fmt.Sprintf("[PRECHECK] %s (%d bytes) 超出累计预下载预算剩余额度 (总上限 %d MiB)；可由 Agent 使用 run_log_analysis mode=platform 完整扫描。\n", file.File, file.Size, totalLimitMB))
				skippedItems = append(skippedItems, fmt.Sprintf("%s (%d 字节, 超出 %d MiB 累计预下载预算)", file.File, file.Size, totalLimitMB))
				continue
			}
			plannedBudget += file.Size
		}
		sel := model.MaterializationSelection{Kind: "full"}
		if hasExplicitTimeWindow && !isSnapshot {
			sel = model.MaterializationSelection{Kind: "time_window", StartTime: t.WindowStart, EndTime: t.WindowEnd}
		}
		toDownload = append(toDownload, candidateToDownload{file: file, sel: sel})
	}

	concurrency := c.MaxDownloadConcurrency
	if concurrency <= 0 {
		concurrency = 3
	} else if concurrency > 6 {
		concurrency = 6
	}
	if concurrency > len(toDownload) {
		concurrency = len(toDownload)
	}

	if len(toDownload) == 1 {
		item := toDownload[0]
		manifest, localPath, err := broker.requestMaterialization(ctx, item.file.File, item.sel, totalLimitBytes, emit)
		if err != nil {
			emit(fmt.Sprintf("[PRECHECK] %s 预下载未完成：%v；可使用 run_log_analysis mode=platform，禁止静默抽样。\n", item.file.File, err))
			skippedItems = append(skippedItems, fmt.Sprintf("%s (下载未完成: %v)", item.file.File, err))
		} else {
			used += manifest.ContentSize
			shaStr := ""
			relPath := localPath
			if manifest != nil {
				shaStr = manifest.ContentSHA256
				if len(shaStr) > 12 {
					shaStr = shaStr[:12]
				}
				if manifest.LocalRelativePath != "" {
					relPath = manifest.LocalRelativePath
				}
			}
			downloadedItems = append(downloadedItems, downloadedItem{
				file:     item.file.File,
				localRel: relPath,
				size:     manifest.ContentSize,
				sha:      shaStr,
			})
			emit(fmt.Sprintf("[PRECHECK] %s 已校验并放置到只读 inputs/，累计预下载 %d bytes。\n", item.file.File, used))
		}
	} else if len(toDownload) > 1 {
		// Attempt high-speed streaming bundle download first to eliminate N HTTP round-trips
		candidateFileNames := make([]string, len(toDownload))
		for i, c := range toDownload {
			candidateFileNames[i] = c.file.File
		}
		bundleReq := model.MaterializationBundleRequest{
			JobID:          t.JobID,
			RunID:          t.Run.ID,
			Component:      t.Issue.Component,
			Files:          candidateFileNames,
			MaxTotalBytes:  totalLimitBytes,
			MaxSingleBytes: singleLimitBytes,
		}
		if t.WindowStart != "" || t.WindowEnd != "" {
			bundleReq.Selection = model.MaterializationSelection{
				Kind:      "time_window",
				StartTime: t.WindowStart,
				EndTime:   t.WindowEnd,
			}
		}
		bundleManifest, bundleErr := broker.RequestMaterializationBundle(ctx, bundleReq, emit)
		if bundleErr == nil && bundleManifest != nil && len(bundleManifest.Entries) > 0 {
			emit(fmt.Sprintf("[PRECHECK] 组件整包流式传输成功！已极速解压挂载 %d 项日志到 inputs/ (总大小: %d 字节)\n", len(bundleManifest.Entries), bundleManifest.TotalBytes))
			for _, entry := range bundleManifest.Entries {
				shaStr := entry.ContentSHA256
				if len(shaStr) > 12 {
					shaStr = shaStr[:12]
				}
				downloadedItems = append(downloadedItems, downloadedItem{
					file:     entry.FileID,
					localRel: entry.LocalRelativePath,
					size:     entry.ContentSize,
					sha:      shaStr,
				})
			}
			used += bundleManifest.TotalBytes
			toDownload = nil // Successfully materialized via bundle, bypass per-file pipeline
		} else if bundleErr != nil && bundleErr != context.Canceled {
			emit(fmt.Sprintf("[PRECHECK] 组件整包通道未命中或需降级 (%v)，自动平滑切换至并发 HTTP/2 单文件下载管道...\n", bundleErr))
		}

		if len(toDownload) > 0 {
			emit(fmt.Sprintf("[PRECHECK] 启动并行预下载管道 (并发数: %d, 计划拉取: %d 项, 预分配预算: %d bytes)...\n", concurrency, len(toDownload), plannedBudget))

			type downloadResult struct {
				file     string
				manifest *model.MaterializationManifest
				localRel string
				err      error
			}
			results := make([]downloadResult, len(toDownload))

			type downloadJob struct {
				idx  int
				item candidateToDownload
			}
			jobs := make(chan downloadJob, len(toDownload))
			for idx, item := range toDownload {
				jobs <- downloadJob{idx: idx, item: item}
			}
			close(jobs)

			var wg sync.WaitGroup
			var completedCount int32
			var emitMu sync.Mutex
			safeEmit := func(msg string) {
				emitMu.Lock()
				emit(msg)
				emitMu.Unlock()
			}

			for w := 0; w < concurrency; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for job := range jobs {
						if ctx.Err() != nil {
							results[job.idx] = downloadResult{file: job.item.file.File, err: ctx.Err()}
							continue
						}

						tag := fmt.Sprintf("[并行 %d/%d: %s] ", job.idx+1, len(toDownload), filepath.Base(job.item.file.File))
						itemEmit := func(msg string) {
							trimmed := strings.TrimRight(msg, "\n")
							if trimmed != "" {
								lines := strings.Split(trimmed, "\n")
								for _, line := range lines {
									safeEmit(tag + line + "\n")
								}
							}
						}

						maxBytes := totalLimitBytes
						if singleLimitBytes > 0 && singleLimitBytes < maxBytes {
							maxBytes = singleLimitBytes
						}
						manifest, localPath, err := broker.requestMaterialization(ctx, job.item.file.File, job.item.sel, maxBytes, itemEmit)
						results[job.idx] = downloadResult{
							file:     job.item.file.File,
							manifest: manifest,
							localRel: localPath,
							err:      err,
						}

						done := atomic.AddInt32(&completedCount, 1)
						if err == nil {
							relPath := localPath
							if manifest != nil && manifest.LocalRelativePath != "" {
								relPath = manifest.LocalRelativePath
							}
							safeEmit(fmt.Sprintf("[PRECHECK] [%d/%d 就绪] %s 已校验并放置到只读 inputs/ (%s)\n", done, len(toDownload), job.item.file.File, relPath))
						} else {
							safeEmit(fmt.Sprintf("[PRECHECK] [%d/%d 失败] %s 预下载未完成：%v；可使用 run_log_analysis mode=platform，禁止静默抽样。\n", done, len(toDownload), job.item.file.File, err))
						}
					}
				}()
			}
			wg.Wait()

			for _, res := range results {
				if res.err != nil {
					skippedItems = append(skippedItems, fmt.Sprintf("%s (下载未完成: %v)", res.file, res.err))
					continue
				}
				if res.manifest == nil {
					continue
				}
				used += res.manifest.ContentSize
				shaStr := res.manifest.ContentSHA256
				if len(shaStr) > 12 {
					shaStr = shaStr[:12]
				}
				relPath := res.localRel
				if res.manifest.LocalRelativePath != "" {
					relPath = res.manifest.LocalRelativePath
				}
				downloadedItems = append(downloadedItems, downloadedItem{
					file:     res.file,
					localRel: relPath,
					size:     res.manifest.ContentSize,
					sha:      shaStr,
				})
			}
			emit(fmt.Sprintf("[PRECHECK] 并行预下载管道全部完成，累计预下载 %d bytes。\n", used))
		}
	}

	if len(downloadedItems) > 0 {
		var summary strings.Builder
		summary.WriteString(fmt.Sprintf("\n[STEP 5/5 下载完成汇总] 已成功预下载 %d 个文件并安全挂载至 inputs/ (累计大小: %d 字节):\n", len(downloadedItems), used))
		for i, item := range downloadedItems {
			shaInfo := ""
			if item.sha != "" {
				shaInfo = fmt.Sprintf(", SHA256: %s...", item.sha)
			}
			summary.WriteString(fmt.Sprintf("  ✔ [%d/%d] %s (%d 字节%s)\n", i+1, len(downloadedItems), item.localRel, item.size, shaInfo))
		}
		summary.WriteString("上述已下载日志已进入只读沙箱保护状态，智能体可直接在 inputs/ 目录读取或运行分析脚本。\n")
		emit(summary.String())
	} else if len(candidates) > 0 {
		emit("\n[STEP 5/5 下载完成汇总] 未匹配到需要直接下载的本地文件 (日志文件将由智能体在推演中按需调用工具检索)。\n  • 提示：当前任务未成功预下载本地日志文件。若通过平台工具检索亦无数据，请以 verdict='insufficient' 并将缺失日志记入 unknowns 正常结案，避免盲目重复尝试。\n")
	}
	if len(skippedItems) > 0 {
		var skipSummary strings.Builder
		skipSummary.WriteString(fmt.Sprintf("[STEP 5/5 待按需读取说明] 共有 %d 个候选文件未作为本地副本预置 (支持智能体按需调取平台工具):\n", len(skippedItems)))
		for _, s := range skippedItems {
			skipSummary.WriteString(fmt.Sprintf("  ⚠ %s\n", s))
		}
		emit(skipSummary.String())
	}
	return skippedItems
}

func tailSnippet(current, chunk string, maxLen int) string {
	combined := strings.TrimSpace(current + " " + chunk)
	if len(combined) <= maxLen {
		return combined
	}
	return "..." + combined[len(combined)-maxLen:]
}

func formatToolBrief(req diagnosis.ToolRequest) string {
	var parts []string
	if req.File != "" {
		parts = append(parts, "file="+filepath.Base(req.File))
	}
	if req.Path != "" {
		parts = append(parts, "path="+filepath.Base(req.Path))
	}
	if req.Query != "" {
		q := req.Query
		if len(q) > 25 {
			q = q[:22] + "..."
		}
		parts = append(parts, "query="+q)
	}
	if req.EvidenceID != "" {
		parts = append(parts, "evidence="+req.EvidenceID)
	}
	if req.StartLine > 0 {
		parts = append(parts, fmt.Sprintf("line=%d", req.StartLine))
	}
	return strings.Join(parts, ", ")
}

func isSessionNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "no conversation found") ||
		strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "conversation not found") ||
		strings.Contains(msg, "no session found") ||
		strings.Contains(msg, "no such session") ||
		strings.Contains(msg, "thread not found") ||
		strings.Contains(msg, "rollout not found") ||
		strings.Contains(msg, "no rollout found") ||
		strings.Contains(msg, "failed to load rollout") ||
		strings.Contains(msg, "state db missing rollout") ||
		strings.Contains(msg, "session does not exist") ||
		strings.Contains(msg, "session expired") ||
		strings.Contains(msg, "unknown session") ||
		strings.Contains(msg, "invalid session") ||
		strings.Contains(msg, "could not resume session") ||
		strings.Contains(msg, "unable to resume session") ||
		strings.Contains(msg, "failed to resume") ||
		strings.Contains(msg, "cannot resume") ||
		strings.Contains(msg, "resume failed") ||
		strings.Contains(msg, "会话不存在") ||
		strings.Contains(msg, "无法恢复会话") {
		return true
	}
	if (strings.Contains(msg, "session") || strings.Contains(msg, "conversation") || strings.Contains(msg, "thread")) &&
		(strings.Contains(msg, "not found") || strings.Contains(msg, "missing") || strings.Contains(msg, "does not exist")) {
		return true
	}
	return false
}

func isSessionCollisionError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return (strings.Contains(msg, "session") || strings.Contains(msg, "session id") || strings.Contains(msg, "thread")) &&
		(strings.Contains(msg, "already in use") || strings.Contains(msg, "already exists") || strings.Contains(msg, "conflict"))
}

func (c *Client) processCleanRequest(ctx context.Context, req *model.RuntimeCleanRequest) {
	if req == nil || req.RequestID == "" {
		return
	}
	workDir := c.WorkDir
	if workDir == "" {
		workDir = "state"
	}
	var olderThan time.Duration
	if req.OlderThan != "" {
		if d, err := time.ParseDuration(req.OlderThan); err == nil {
			olderThan = d
		}
	}
	activeIDs := c.activeInstanceIDs()
	c.logf("[AgentClient] 收到任务空间清理指令 %s: older_than=%v, job=%s, dry_run=%v", req.RequestID, olderThan, req.JobKey, req.DryRun)
	opts := CleanOptions{
		OlderThan:         olderThan,
		JobKey:            req.JobKey,
		DryRun:            req.DryRun,
		ActiveInstanceIDs: activeIDs,
	}
	res, err := CleanTaskWorkspaces(workDir, opts)
	if err != nil {
		c.logf("[AgentClient] 清理任务空间失败: %v", err)
		return
	}
	c.logf("[AgentClient] 任务空间清理完成: 已删除/模拟 %d 个目录, 释放空间 %d 字节, 跳过活跃任务 %d 个", res.RemovedCount, res.BytesFreed, res.SkippedActiveCount)

	var latestStorage *model.DiagnosisRuntimeStorage
	if stReport, stErr := InspectStorage(workDir, activeIDs); stErr == nil && stReport != nil {
		latestStorage = stReport.ToRuntimeStorage()
	}

	report := model.RuntimeCleanResult{
		RequestID:          req.RequestID,
		CleanedAt:          time.Now().UTC(),
		DryRun:             res.DryRun,
		RemovedCount:       res.RemovedCount,
		BytesFreed:         res.BytesFreed,
		SkippedActiveCount: res.SkippedActiveCount,
		Storage:            latestStorage,
	}
	if err := c.call(ctx, "clean-report", report, nil); err != nil {
		c.logf("[AgentClient] 上报清理结果失败: %v", err)
	}
}

func (c *Client) processConfigUpdateRequest(ctx context.Context, req *model.RuntimeConfigUpdateRequest) {
	if req == nil || req.RequestID == "" {
		return
	}
	c.logf("[AgentClient] 收到远程执行器配置更新请求 %s (executor=%s)", req.RequestID, req.ExecutorID)

	report := model.RuntimeConfigUpdateResult{
		RequestID:  req.RequestID,
		ExecutorID: req.ExecutorID,
		AppliedAt:  time.Now().UTC(),
	}

	c.executorsMu.Lock()
	current := cloneExecutors(c.Executors)
	if len(current) == 0 {
		current = []Executor{{ID: "api", Name: "Model API", Kind: "api", Model: c.Model}}
	}
	updated, err := applyExecutorConfigPatch(current, *req, c.RemoteConfigPolicy)
	if err == nil && c.OnExecutorsUpdated != nil {
		err = c.OnExecutorsUpdated(cloneExecutors(updated))
	}
	if err == nil {
		c.Executors = updated
	}
	c.executorsMu.Unlock()

	if err != nil {
		report.Status = "failed"
		report.Message = err.Error()
		c.logf("[AgentClient] 应用执行器配置失败 (%s): %v", req.RequestID, err)
	} else {
		report.Status = "applied"
		report.Message = fmt.Sprintf("执行器 %s 配置已热更新并写入本地配置", req.ExecutorID)
		report.Agents = c.Discover(ctx)
		c.logf("[AgentClient] 执行器配置已生效并完成热重载: executor=%s, request=%s", req.ExecutorID, req.RequestID)
	}

	if callErr := c.call(ctx, "config-report", report, nil); callErr != nil {
		c.logf("[AgentClient] 上报配置更新结果失败: %v", callErr)
	}
}
