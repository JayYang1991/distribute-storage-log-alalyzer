package diagnosisclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// Executor configuration is local and never accepted from a Manager task.
// command protocol: JSON {system,prompt} on stdin, one expert envelope on stdout.
type Executor struct {
	ForwardOnly             bool                                `json:"forward_only,omitempty"`
	DisableLiveTrace        bool                                `json:"disable_live_trace,omitempty"`
	ID                      string                              `json:"id"`
	Name                    string                              `json:"name"`
	Kind                    string                              `json:"kind"` // api, command, codex, claude, opencode, agy
	Preset                  string                              `json:"preset,omitempty"`
	Protocol                string                              `json:"protocol,omitempty"`     // "", "oneshot", "stdio_rpc_v1"
	SandboxMode             string                              `json:"sandbox_mode,omitempty"` // "", "none", "workspace_ro_inputs", "workspace_strict"
	Command                 string                              `json:"command,omitempty"`
	InputMode               string                              `json:"input_mode,omitempty"`    // stdin (default JSON), prompt_stdin, stdin_prompt_only/raw_prompt, arg, agy_stream
	OutputFormat            string                              `json:"output_format,omitempty"` // auto, text, json, claude_stream, codex_jsonl, opencode_json, agy_stream
	ResultField             string                              `json:"result_field,omitempty"`  // optional dot-path JSON field for final output
	DeltaField              string                              `json:"delta_field,omitempty"`   // optional dot-path JSON field for streaming deltas
	UsageInputField         string                              `json:"usage_input_field,omitempty"`
	UsageOutputField        string                              `json:"usage_output_field,omitempty"`
	UsageCacheReadField     string                              `json:"usage_cache_read_field,omitempty"`
	CostField               string                              `json:"cost_field,omitempty"`
	TraceFormat             string                              `json:"trace_format,omitempty"` // auto, raw, claude, codex, opencode, agy, json_lines
	TraceTypeField          string                              `json:"trace_type_field,omitempty"`
	TraceToolField          string                              `json:"trace_tool_field,omitempty"`
	TraceTextField          string                              `json:"trace_text_field,omitempty"`
	SessionMode             string                              `json:"session_mode,omitempty"`     // auto, always, capture, disabled
	SessionIDField          string                              `json:"session_id_field,omitempty"` // optional dot-path JSON field for session ID capture
	MCPMode                 string                              `json:"mcp_mode,omitempty"`         // none, file_json, codex_toml_flags, opencode_env
	Args                    []string                            `json:"args,omitempty"`
	ResumeArgs              []string                            `json:"resume_args,omitempty"`    // separate args when resuming an existing session
	StatelessArgs           []string                            `json:"stateless_args,omitempty"` // separate args when running statelessly (session == nil)
	ModelArgs               []string                            `json:"model_args,omitempty"`     // appended when model name is non-empty
	MCPArgs                 []string                            `json:"mcp_args,omitempty"`       // appended when MCP config file is materialized
	SystemArgs              []string                            `json:"system_args,omitempty"`    // appended on non-resume turn when system prompt is non-empty
	LiveTraceArgs           []string                            `json:"live_trace_args,omitempty"`
	QuietArgs               []string                            `json:"quiet_args,omitempty"`
	CleanupArgs             []string                            `json:"cleanup_args,omitempty"`            // optional args executed on session cleanup ({session_id}, {workspace_dir}, etc.)
	CleanupIgnorePatterns   []string                            `json:"cleanup_ignore_patterns,omitempty"` // case-insensitive substrings ignored when cleanup exits non-zero
	VersionArgs             []string                            `json:"version_args,omitempty"`            // optional version probe args for command executors
	MinVersion              string                              `json:"min_version,omitempty"`             // optional minimum semver requirement checked via VersionArgs
	HealthArgs              []string                            `json:"health_args,omitempty"`             // optional health probe args (cached 30s in Discover/Doctor)
	Capabilities            *model.ExecutorDeclaredCapabilities `json:"capabilities,omitempty"`
	SkillDirs               []string                            `json:"skill_dirs,omitempty"` // custom skill discovery dirs, or ["none"] for prompt-only
	FatalErrorPatterns      []string                            `json:"fatal_error_patterns,omitempty"`
	ContextExceededPatterns []string                            `json:"context_exceeded_patterns,omitempty"`
	Env                     map[string]string                   `json:"env,omitempty"`
	Model                   model.AIConfig                      `json:"model,omitempty"`
	APIKeyEnv               string                              `json:"api_key_env,omitempty"`
}

// issueUUID converts an issue or arbitrary ID into a deterministic, RFC 4122 compliant standard UUID (8-4-4-4-12).
func issueUUID(id string) string {
	clean := strings.TrimPrefix(id, "issue-")
	clean = strings.TrimPrefix(clean, "run-")
	clean = strings.TrimPrefix(clean, "job-")
	clean = strings.ReplaceAll(clean, "-", "")
	if len(clean) == 32 {
		if _, err := hex.DecodeString(clean); err == nil {
			return strings.ToLower(fmt.Sprintf("%s-%s-%s-%s-%s", clean[0:8], clean[8:12], clean[12:16], clean[16:20], clean[20:32]))
		}
	}
	h := sha256.Sum256([]byte(id))
	hexStr := hex.EncodeToString(h[:16])
	return strings.ToLower(fmt.Sprintf("%s-%s-%s-%s-%s", hexStr[0:8], hexStr[8:12], hexStr[12:16], hexStr[16:20], hexStr[20:32]))
}

func (c *Client) localExecutors() []Executor {
	c.executorsMu.RLock()
	items := cloneExecutors(c.Executors)
	c.executorsMu.RUnlock()
	if len(items) > 0 {
		return items
	}
	return []Executor{{ID: "api", Name: "Model API", Kind: "api", Model: c.Model}}
}

const healthProbeCacheTTL = 30 * time.Second

type healthProbeCacheEntry struct {
	hash      string
	expiresAt time.Time
	errMsg    string
}

func (c *Client) probeCommandHealth(ctx context.Context, path string, e Executor) string {
	eff := resolveCommandExecutor(e)
	if len(eff.HealthArgs) == 0 {
		return ""
	}
	hash := executorConfigHash(e)
	now := time.Now()
	c.healthCacheMu.Lock()
	if entry, ok := c.healthCache[e.ID]; ok && entry.hash == hash && now.Before(entry.expiresAt) {
		c.healthCacheMu.Unlock()
		return entry.errMsg
	}
	c.healthCacheMu.Unlock()

	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := executorCommand(probe, path, eff.HealthArgs...)
	env := executorEnvironment(c.Token)
	if strings.EqualFold(strings.TrimSpace(eff.Preset), "opencode") {
		env = openCodeEnvironment(env)
	}
	for k, v := range e.Env {
		env = replaceEnvironment(env, k, v)
	}
	cmd.Env = env
	hideExecutor(cmd)
	var output limitedBuffer
	output.limit = 1024
	cmd.Stdout = &output
	cmd.Stderr = &output
	errMsg := ""
	if err := runExecutor(cmd); err != nil {
		detail := strings.TrimSpace(sanitizeTerminalText(output.Bytes()))
		if detail != "" {
			errMsg = fmt.Sprintf("health probe failed (%v): %s", err, truncateUTF8(detail, 240))
		} else {
			errMsg = fmt.Sprintf("health probe failed: %v", err)
		}
	}

	c.healthCacheMu.Lock()
	if c.healthCache == nil {
		c.healthCache = make(map[string]healthProbeCacheEntry)
	}
	c.healthCache[e.ID] = healthProbeCacheEntry{
		hash:      hash,
		expiresAt: time.Now().Add(healthProbeCacheTTL),
		errMsg:    errMsg,
	}
	c.healthCacheMu.Unlock()
	return errMsg
}

func (c *Client) Discover(ctx context.Context) []model.DiagnosisCapability {
	items := []model.DiagnosisCapability{}
	policy := normalizeRemoteConfigPolicy(c.RemoteConfigPolicy)
	for _, e := range c.localExecutors() {
		cap := model.DiagnosisCapability{
			ContextProtocolVersion: diagnosis.ContextProtocolVersion,
			ID:                     e.ID,
			Name:                   e.Name,
			Kind:                   e.Kind,
			ContextSupport:         executorContextSupport(e),
			Config:                 buildExecutorConfigSnapshot(e, policy),
		}
		if e.Kind == "command" {
			eff := resolveCommandExecutor(e)
			if eff.Capabilities != nil {
				cap.DeclaredCapabilities = cloneDeclaredCapabilities(eff.Capabilities)
			}
		}
		if e.Kind == "api" {
			cap.APIForward = true
			cap.APIStream = true
			cap.Available = !e.ForwardOnly && e.Model.BaseURL != "" && e.Model.Model != ""
		} else {
			command := e.Command
			if command == "" {
				command = e.Kind
			}
			path, err := resolveExecutable(command)
			cap.Available = err == nil
			if err == nil {
				var probeArgs []string
				var eff Executor
				if e.Kind == "codex" || e.Kind == "claude" || e.Kind == "opencode" || e.Kind == "gemini" || e.Kind == "cursor" {
					probeArgs = []string{"--version"}
				} else if e.Kind == "command" {
					eff = resolveCommandExecutor(e)
					if len(eff.VersionArgs) > 0 {
						probeArgs = eff.VersionArgs
					}
				}
				if len(probeArgs) > 0 {
					probe, cancel := context.WithTimeout(ctx, 2*time.Second)
					cmd := executorCommand(probe, path, probeArgs...)
					cmd.Env = executorEnvironment(c.Token)
					hideExecutor(cmd)
					var output limitedBuffer
					output.limit = 512
					cmd.Stdout = &output
					cmd.Stderr = &output
					if runExecutor(cmd) == nil {
						cap.Version = strings.TrimSpace(output.String())
					}
					cancel()
				}
				if e.Kind == "command" {
					if sb := strings.ToLower(strings.TrimSpace(eff.SandboxMode)); sb != "" && sb != "none" && !hasSandboxBinary() {
						cap.Available = false
						cap.HealthError = fmt.Sprintf("sandbox_mode %q requires bubblewrap (bwrap), which is unavailable on this host", sb)
					} else if mv := strings.TrimSpace(eff.MinVersion); mv != "" && !meetsMinVersion(cap.Version, mv) {
						cap.Available = false
						if cap.Version == "" {
							cap.HealthError = fmt.Sprintf("version unavailable; requires >= %s", mv)
						} else {
							cap.HealthError = fmt.Sprintf("version %q is below minimum required %s", cap.Version, mv)
						}
					} else if len(eff.HealthArgs) > 0 {
						if hErr := c.probeCommandHealth(ctx, path, e); hErr != "" {
							cap.Available = false
							cap.HealthError = hErr
						}
					}
				}
			}
		}
		items = append(items, cap)
	}
	return items
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("executor output budget exceeded")
	}
	return b.Buffer.Write(p)
}

type streamingReporter struct {
	mu      sync.Mutex
	pending strings.Builder
	send    func(string)
}

func (r *streamingReporter) Append(text string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Buffer in memory without blocking stdout/stderr pipe reads (capped at 128KB)
	if r.pending.Len() < 128*1024 {
		r.pending.WriteString(text)
	}
}

func (r *streamingReporter) Flush() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.pending.Len() == 0 {
		r.mu.Unlock()
		return
	}
	toSend := r.pending.String()
	r.pending.Reset()
	r.mu.Unlock()
	if toSend != "" && r.send != nil {
		r.send(toSend)
	}
}

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b`)

// trimUTF8BoundaryBytes strips up to 3 leading continuation bytes and up to 3
// trailing incomplete UTF-8 sequence bytes that commonly occur at pipe chunk
// or ring-buffer cut boundaries.
func trimUTF8BoundaryBytes(raw []byte) []byte {
	start := 0
	for start < len(raw) && start < 3 && raw[start]&0xC0 == 0x80 {
		start++
	}
	end := len(raw)
	if end > start {
		limit := end - 3
		if limit < start {
			limit = start
		}
		for i := end - 1; i >= limit; i-- {
			b := raw[i]
			if b&0xC0 == 0x80 {
				continue
			}
			if b >= 0xC0 && !utf8.FullRune(raw[i:end]) {
				end = i
			}
			break
		}
	}
	return raw[start:end]
}

func containsMultiByteUTF8(b []byte) bool {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError && size > 1 {
			return true
		}
		i += size
	}
	return false
}

// sanitizeTerminalText normalizes non-UTF-8 (e.g. Windows GBK/CP936) bytes to UTF-8
// and strips ANSI terminal escape sequences so Web consoles render clean text.
func sanitizeTerminalText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if utf8.Valid(raw) {
		text = string(raw)
	} else if trimmed := trimUTF8BoundaryBytes(raw); len(trimmed) > 0 && utf8.Valid(trimmed) && containsMultiByteUTF8(trimmed) {
		// Split UTF-8 chunk or ring-buffer truncation: keep UTF-8 rather than misdecoding as GBK.
		text = string(bytes.ToValidUTF8(raw, []byte("\uFFFD")))
	} else {
		utf8InvalidBytes := 0
		utf8MultiByteRunes := 0
		for i := 0; i < len(raw); {
			r, size := utf8.DecodeRune(raw[i:])
			if r == utf8.RuneError && size == 1 {
				utf8InvalidBytes++
			} else if size > 1 {
				utf8MultiByteRunes++
			}
			i += size
		}
		if decoded, err := simplifiedchinese.GBK.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decoded) {
			gbkReplacementRunes := strings.Count(string(decoded), "\uFFFD")
			if gbkReplacementRunes < utf8InvalidBytes && (utf8MultiByteRunes == 0 || utf8InvalidBytes > utf8MultiByteRunes) {
				text = string(decoded)
			} else {
				text = string(bytes.ToValidUTF8(raw, []byte("\uFFFD")))
			}
		} else {
			text = string(bytes.ToValidUTF8(raw, []byte("\uFFFD")))
		}
	}
	return ansiEscapeRe.ReplaceAllString(text, "")
}

// truncateUTF8 truncates s to at most maxBytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}

type streamWriter struct {
	mu           sync.Mutex
	buf          bytes.Buffer
	pendingUTF8  []byte
	limit        int
	reporter     *streamingReporter
	tap          *executorEventTap
	lastActivity *atomic.Int64
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n := len(p)
	if w.buf.Len() < w.limit {
		space := w.limit - w.buf.Len()
		if len(p) > space {
			w.buf.Write(p[:space])
		} else {
			w.buf.Write(p)
		}
	}
	w.mu.Unlock()
	if w.lastActivity != nil {
		w.lastActivity.Store(time.Now().UnixNano())
	}
	if w.tap != nil {
		w.tap.Write(p)
	} else if w.reporter != nil {
		w.mu.Lock()
		var data []byte
		if len(w.pendingUTF8) > 0 {
			data = make([]byte, len(w.pendingUTF8)+len(p))
			copy(data, w.pendingUTF8)
			copy(data[len(w.pendingUTF8):], p)
			w.pendingUTF8 = nil
		} else {
			data = p
		}
		split := len(data)
		limit := split - 3
		if limit < 0 {
			limit = 0
		}
		for i := split - 1; i >= limit; i-- {
			b := data[i]
			if b&0xC0 == 0x80 {
				continue
			}
			if b >= 0xC0 && !utf8.FullRune(data[i:split]) {
				w.pendingUTF8 = append([]byte(nil), data[i:split]...)
				split = i
			}
			break
		}
		w.mu.Unlock()
		if split > 0 {
			w.reporter.Append(sanitizeTerminalText(data[:split]))
		}
	}
	return n, nil
}

// Flush emits any trailing incomplete UTF-8 bytes held across Write chunk boundaries.
func (w *streamWriter) Flush() {
	if w.tap != nil || w.reporter == nil {
		return
	}
	w.mu.Lock()
	rem := w.pendingUTF8
	w.pendingUTF8 = nil
	w.mu.Unlock()
	if len(rem) > 0 {
		w.reporter.Append(sanitizeTerminalText(rem))
	}
}

func (w *streamWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Bytes()
}

func (w *streamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// ringBufferWriter is a thread-safe fixed-capacity tail ring buffer so crash
// diagnostics always retain the most recent stderr output even after noisy logs.
type ringBufferWriter struct {
	mu   sync.Mutex
	buf  []byte
	cap  int
	pos  int
	full bool
}

func newRingBufferWriter(capacity int) *ringBufferWriter {
	if capacity <= 0 {
		capacity = 64 << 10
	}
	return &ringBufferWriter{cap: capacity}
}

func (r *ringBufferWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if r.buf == nil {
		r.buf = make([]byte, r.cap)
	}
	if n >= r.cap {
		copy(r.buf, p[n-r.cap:])
		r.pos = 0
		r.full = true
		return n, nil
	}
	end := r.pos + n
	if end <= r.cap {
		copy(r.buf[r.pos:], p)
		r.pos = end % r.cap
		if end == r.cap {
			r.full = true
		}
	} else {
		first := r.cap - r.pos
		copy(r.buf[r.pos:], p[:first])
		copy(r.buf[0:], p[first:])
		r.pos = n - first
		r.full = true
	}
	return n, nil
}

func (r *ringBufferWriter) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) == 0 || (!r.full && r.pos == 0) {
		return nil
	}
	if !r.full {
		out := make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
		return out
	}
	out := make([]byte, r.cap)
	copy(out, r.buf[r.pos:])
	copy(out[r.cap-r.pos:], r.buf[:r.pos])
	return out
}

func buildCodexArgs(e Executor, session *nativeSession) []string {
	args := []string{"exec", "--skip-git-repo-check", "--json"}
	hasMemoriesFlag := false
	for _, a := range e.Args {
		if strings.Contains(a, "features.memories") {
			hasMemoriesFlag = true
			break
		}
	}
	// Disable workstation-level Codex persistent memory by default so unrelated
	// tasks never bleed state across isolated execution runs.
	if !hasMemoriesFlag {
		args = append(args, "-c", "features.memories=false")
	}
	if session == nil {
		args = append(args, "--ephemeral")
	}
	if e.Model.Model != "" {
		args = append(args, "--model", e.Model.Model)
	}
	if session != nil && session.ID != "" {
		args = append(args, "resume", session.ID)
	}
	if len(e.Args) > 0 {
		args = append(args, e.Args...)
	}
	args = append(args, "-")
	return args
}

func hasClaudeToolPermissionFlag(args []string) bool {
	for _, a := range args {
		t := strings.TrimSpace(a)
		if t == "--allowedTools" || strings.HasPrefix(t, "--allowedTools=") ||
			t == "--allowed-tools" || strings.HasPrefix(t, "--allowed-tools=") ||
			t == "--dangerously-skip-permissions" || t == "--permission-mode" || strings.HasPrefix(t, "--permission-mode=") {
			return true
		}
	}
	return false
}

func executorEnvironment(secrets ...string) []string {
	env := []string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "DIAGNOSIS_") || strings.HasPrefix(upper, "AGENT_CLI_") {
			continue
		}
		secret := false
		for _, token := range secrets {
			if token != "" && value == token {
				secret = true
			}
		}
		if secret {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "NO_COLOR=1", "FORCE_COLOR=0")
	return env
}

func (c *Client) commandComplete(ctx context.Context, e Executor, system, prompt string) (string, error) {
	workDir := c.WorkDir
	if workDir != "" {
		_ = os.MkdirAll(workDir, 0700)
	}
	dir, err := os.MkdirTemp(workDir, "diagnosis-exec-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	return c.commandCompleteIn(ctx, e, system, prompt, dir, nil)
}

type testReporterKey struct{}
type taskMetaContextKey struct{}

// TaskMeta carries task telemetry through context for executor execution.
type TaskMeta struct {
	Workspace      *TaskWorkspace
	SkillRoot      string
	MCPConfigFile  string
	MCPServers     []model.AgentMCPServer
	SandboxSock    string
	JobID          string
	RunID          string
	IssueID        string
	AgentID        string
	ExecutorID     string
	Kind           string
	HasTools       bool
	Revision       int
	SoloTurn       int
	SoloSessionGen int
}

func WithTaskMeta(ctx context.Context, meta TaskMeta) context.Context {
	return context.WithValue(ctx, taskMetaContextKey{}, meta)
}

func getTaskMeta(ctx context.Context) *TaskMeta {
	if v, ok := ctx.Value(taskMetaContextKey{}).(TaskMeta); ok {
		return &v
	}
	return nil
}

func (c *Client) commandCompleteIn(ctx context.Context, e Executor, system, prompt, dir string, session *nativeSession) (string, error) {
	res, err := c.commandCompleteDetailedIn(ctx, e, system, prompt, dir, session, nil)
	return res.Text, err
}

func (c *Client) commandCompleteDetailedIn(ctx context.Context, e Executor, system, prompt, dir string, session *nativeSession, onChunk ai.StreamCallback) (commandExecResult, error) {
	turnTimeout := 2 * time.Hour
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining > 0 {
			turnTimeout = remaining
		}
	}
	ctx, cancel := context.WithTimeout(ctx, turnTimeout)
	defer cancel()
	command := e.Command
	if command == "" {
		command = e.Kind
	}
	path, err := resolveExecutable(command)
	if err != nil {
		return commandExecResult{}, fmt.Errorf("configured executor is unavailable")
	}
	if session != nil && e.Kind == "claude" {
		if err = session.checkClaudeVersion(ctx, path); err != nil {
			return commandExecResult{}, err
		}
	}
	args := append([]string{}, e.Args...)
	input := ""
	sessID := ""
	issueID := ""
	runID := ""
	jobID := ""
	isResume := session != nil && session.RanOnce
	if session != nil {
		sessID = session.ID
		if sessID == "" {
			sessID = issueUUID(session.IssueID)
		}
		issueID = session.IssueID
		jobID = session.JobID
		runID = session.RunID
	} else if meta := getTaskMeta(ctx); meta != nil {
		jobID = meta.JobID
		runID = meta.RunID
		issueID = meta.IssueID
	}
	if sessID == "" {
		if proxy, _ := ctx.Value(modelProxyContextKey{}).(bool); proxy {
			sessID = issueUUID(dir) // Repeated identical model prompts still require fresh native sessions.
		} else {
			sessID = issueUUID(prompt)
		}
	}
	isResumeStr := "false"
	if isResume {
		isResumeStr = "true"
	}
	soloTurnStr := "0"
	soloSessionGenStr := "0"
	if meta := getTaskMeta(ctx); meta != nil {
		if meta.SoloTurn > 0 {
			soloTurnStr = strconv.Itoa(meta.SoloTurn)
		}
		if meta.SoloSessionGen > 0 {
			soloSessionGenStr = strconv.Itoa(meta.SoloSessionGen)
		}
	}

	execIdentifier := e.ID
	if execIdentifier == "" {
		execIdentifier = e.Command
	}
	if runID != "" {
		c.logf("[AgentClient] executing agent %q for run %s with session_id %s (is_resume=%s)", execIdentifier, runID, sessID, isResumeStr)
	} else {
		c.logf("[AgentClient] executing agent %q with session_id %s (is_resume=%s)", execIdentifier, sessID, isResumeStr)
	}

	eff := resolveCommandExecutor(e)
	promptFile := filepath.Join(dir, "prompt.txt")
	systemFile := filepath.Join(dir, "system.txt")
	combinedPrompt := system + "\n\nTask:\n" + prompt
	if isResume {
		combinedPrompt = prompt
	}
	combinedPromptFile := filepath.Join(dir, "combined_prompt.txt")
	readmeFile := filepath.Join(dir, "README.txt")
	_ = os.WriteFile(promptFile, []byte(prompt), 0600)
	_ = os.WriteFile(systemFile, []byte(system), 0600)
	_ = os.WriteFile(combinedPromptFile, []byte(combinedPrompt), 0600)

	workspaceDir := dir
	inputsDir := ""
	outputsDir := ""
	skillsDir := ""
	mcpConfigFile := ""
	var mcpServers []model.AgentMCPServer
	if meta := getTaskMeta(ctx); meta != nil {
		mcpConfigFile = meta.MCPConfigFile
		mcpServers = meta.MCPServers
		if meta.Workspace != nil {
			workspaceDir = meta.Workspace.WorkspaceDir
			if meta.Kind != "solo" || meta.HasTools {
				inputsDir = meta.Workspace.InputsDir
			}
			outputsDir = meta.Workspace.OutputsDir
			if meta.SkillRoot != "" {
				skillsDir = filepath.Join(meta.Workspace.WorkspaceDir, filepath.FromSlash(meta.SkillRoot))
			}
		}
	}
	timeoutSec := int(turnTimeout.Round(time.Second).Seconds())
	if timeoutSec < 1 {
		timeoutSec = 1
	}
	printTimeoutSec := timeoutSec
	if printTimeoutSec < 600 {
		printTimeoutSec = 600
	}
	placeholderReplacer := strings.NewReplacer(
		"{prompt}", prompt,
		"{prompt_file}", promptFile,
		"{system}", system,
		"{system_file}", systemFile,
		"{combined_prompt}", combinedPrompt,
		"{combined_prompt_file}", combinedPromptFile,
		"{workspace_dir}", workspaceDir,
		"{inputs_dir}", inputsDir,
		"{outputs_dir}", outputsDir,
		"{skills_dir}", skillsDir,
		"{mcp_config_file}", mcpConfigFile,
		"{model}", e.Model.Model,
		"{session_id}", sessID,
		"{issue_id}", issueID,
		"{run_id}", runID,
		"{job_id}", jobID,
		"{is_resume}", isResumeStr,
		"{solo_turn}", soloTurnStr,
		"{solo_session_gen}", soloSessionGenStr,
		"{timeout_sec}", strconv.Itoa(timeoutSec),
		"{print_timeout_sec}", strconv.Itoa(printTimeoutSec),
	)
	readmeContent := "NOTICE: This is an isolated agent workspace for execution instance.\n" +
		"Host native capabilities (Shell, Python, scripts, local file analysis) are available.\n" +
		"Authorized inputs reside in ../inputs (e.g. ../inputs/<file> or ../inputs/<materialization_id>/<file>) and outputs should be written to ../outputs.\n" +
		"\n" +
		"[LOCAL LOGS HIGH PRIORITY & DUAL-ENGINE ANALYSIS GUIDELINES]:\n" +
		"1. If logs are already pre-materialized in ../inputs, ALWAYS prioritize analyzing them directly using host commands/scripts.\n" +
		"   Do NOT emit remote search_logs or duplicate request_log_materialization calls for files already in ../inputs.\n" +
		"2. Engine A (Fast Triage & Line Indexing): Use $TASK_LOG_ANALYZER analyze-log or rg/grep to rapidly find error patterns and get 1-based line numbers.\n" +
		"3. Engine B (Deep Custom Reasoning): Write and run custom Python or Shell scripts in ../outputs for complex cross-file time correlation (joins), latency distribution percentiles (P95/P99), or state-machine validation.\n" +
		"4. Fast Evidence Registration: Once relevant error lines are identified, directly invoke register_local_evidence using the MaterializationID (or file path) and 1-based line numbers to mint platform evidence IDs.\n" +
		"\n" +
		"Diagnostic platform tools (list_directory, search_logs, read_log_context, request_log_materialization, register_local_evidence, submit_analysis_artifact, etc.) are available.\n" +
		"To publish generated files for download & chat delivery, write them to ../outputs/<filename> and call submit_analysis_artifact (with description explaining file purpose) or declare them in result.output_files.\n" +
		"To invoke platform tools, your process can emit JSON to stdout:\n" +
		"{\"tool\": {\"name\": \"<tool_name>\", ...}, \"memory\": \"<thoughts>\"}\n" +
		"NOTE: Platform tools (register_local_evidence, read_log_context, etc.) are handled by the platform runner protocol, NOT as local binaries or MCP tools. Do NOT search for them via local ToolSearch or ExecuteTool; emit the JSON envelope to invoke them.\n"
	isProxy, _ := ctx.Value(modelProxyContextKey{}).(bool)
	isIMMCPSession := isProxy && len(mcpServers) > 0 && strings.TrimSpace(e.Env["DLA_MCP_TOKEN"]) != ""
	if isIMMCPSession {
		readmeContent = "This is an isolated IM assistant workspace. Platform MCP server \"dist-log-analyzer\" is pre-configured (and also available via DLA_MCP_URL with Authorization: Bearer $DLA_MCP_TOKEN). Use the authorized MCP tools to answer the user's request. Do not modify host files.\n"
	} else if isProxy {
		readmeContent = "This is an isolated text-completion workspace. Follow system.txt and prompt.txt and return the requested model response. No diagnostic platform tools, archive inputs, or diagnosis session are available.\n"
	} else if meta := getTaskMeta(ctx); meta != nil && meta.Kind == "solo" && !meta.HasTools {
		readmeContent = "NOTICE: This is an isolated workspace for a standalone expert task.\n" +
			"Host native capabilities (Shell, Python, scripts, local file analysis) are available; outputs may be written to ../outputs.\n" +
			"To deliver downloadable files, write them to ../outputs/<filename> and either emit submit_analysis_artifact with description or declare result.output_files.\n" +
			"Follow system.txt and prompt.txt and return your final report directly.\n"
		if meta.SkillRoot != "" {
			readmeContent += fmt.Sprintf("\n[INSTALLED SKILLS]:\n"+
				"Assigned domain skills are materialized under %s/<skill_id>/ (also exported as $TASK_SKILLS/<skill_id>/).\n"+
				"Relative paths inside a skill's SKILL.md (such as references/... or scripts/...) resolve relative to that skill's directory (%s/<skill_id>/), not this workspace root.\n",
				meta.SkillRoot, meta.SkillRoot)
		}
	} else if meta != nil && meta.SkillRoot != "" {
		readmeContent += fmt.Sprintf("\n[INSTALLED SKILLS]:\n"+
			"Assigned domain skills are materialized under %s/<skill_id>/ (also exported as $TASK_SKILLS/<skill_id>/).\n"+
			"Relative paths inside a skill's SKILL.md (such as references/... or scripts/...) resolve relative to that skill's directory (%s/<skill_id>/), not this workspace root.\n",
			meta.SkillRoot, meta.SkillRoot)
	}
	_ = os.WriteFile(readmeFile, []byte(readmeContent), 0600)

	switch e.Kind {
	case "command":
		inputMode := strings.ToLower(strings.TrimSpace(eff.InputMode))
		chosenArgs := eff.Args
		if session == nil && len(eff.StatelessArgs) > 0 {
			chosenArgs = eff.StatelessArgs
		} else if isResume && len(eff.ResumeArgs) > 0 {
			chosenArgs = eff.ResumeArgs
		}
		var hasPromptArg bool
		args, hasPromptArg = assembleCommandArgs(eff, chosenArgs, commandArgOptions{
			Model:         e.Model.Model,
			System:        system,
			IsResume:      isResume,
			DisableTrace:  e.DisableLiveTrace,
			MCPConfigFile: mcpConfigFile,
			MCPServers:    mcpServers,
			Replacer:      placeholderReplacer,
		})
		if inputMode == "prompt_stdin" {
			input = combinedPrompt
		} else if inputMode == "stdin_prompt_only" || inputMode == "raw_prompt" {
			input = prompt
		} else if inputMode == "agy_stream" {
			content := "PLATFORM TRANSPORT CONTRACT: Return your answer strictly as plain text containing exactly one platform JSON tool or result envelope. You must NOT invoke any AGY native tools, functions, or subagents (including finish, shell, web, view_file, grep_search, write_to_file, etc.). NEVER make native function calls. Use the platform JSON tool protocol for diagnostic tools; the platform will execute it and provide the result in the next turn. Do not end with an empty response.\n\n" + system + "\n\nTask:\n" + prompt
			if isIMMCPSession {
				content = "PLATFORM IM MCP SESSION: Use the authorized read/write platform MCP tools from `dist-log-analyzer` (or via `$DLA_MCP_URL` with `Authorization: Bearer $DLA_MCP_TOKEN`) to fulfill the user's request. Do not modify host files.\n\n" + system + "\n\nTask:\n" + prompt
			} else if isProxy {
				content = "PLATFORM TEXT-ONLY MODEL PROXY: Return the requested answer directly. Do not invoke AGY native tools, shell, browser, web, files, finish, or subagents. No native tool permissions or archive files are granted in this call. All evidence available to this response is in the supplied context. If context requests a platform tool, return its prescribed JSON action for the platform to execute instead of invoking AGY tools.\n\n" + content
			}
			payload, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": content}})
			input = string(payload) + "\n"
		} else if inputMode == "arg" || hasPromptArg {
			input = ""
		} else {
			if isResume {
				data, _ := json.Marshal(map[string]string{"prompt": prompt})
				input = string(data)
			} else {
				data, _ := json.Marshal(map[string]string{"system": system, "prompt": prompt})
				input = string(data)
			}
		}
		if isIMMCPSession && mcpConfigFile != "" && strings.EqualFold(strings.TrimSpace(eff.Preset), "claude") && !hasClaudeToolPermissionFlag(args) {
			args = append(args, "--allowedTools", "mcp__dist-log-analyzer__*")
		}
	case "codex":
		args = buildCodexArgs(e, session)
		if overrides := codexMCPConfigOverrides(mcpServers); len(overrides) > 0 {
			if len(args) > 0 && args[len(args)-1] == "-" {
				args = append(append(append([]string{}, args[:len(args)-1]...), overrides...), "-")
			} else {
				args = append(args, overrides...)
			}
		}
		input = system + "\n\nTask:\n" + prompt
	case "claude":
		if e.DisableLiveTrace {
			args = []string{"-p", "--output-format", "json"}
		} else {
			args = []string{"-p", "--output-format", "stream-json", "--verbose"}
		}
		if session == nil {
			args = append(args, "--no-session-persistence")
		} else if session.ID != "" {
			args = append(args, "--resume", session.ID)
		}
		if mcpConfigFile != "" {
			args = append(args, "--mcp-config", mcpConfigFile)
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		if isIMMCPSession && mcpConfigFile != "" && !hasClaudeToolPermissionFlag(args) {
			args = append(args, "--allowedTools", "mcp__dist-log-analyzer__*")
		}
		input = system + "\n\nTask:\n" + prompt
	case "agy":
		printTimeoutSec := int(turnTimeout.Round(time.Second).Seconds())
		if printTimeoutSec < 600 {
			printTimeoutSec = 600
		}
		args = []string{"--input-format", "stream-json", "--output-format", "stream-json", "--print=", "--print-timeout", fmt.Sprintf("%ds", printTimeoutSec), "--disable-slash-commands"}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		content := "PLATFORM TRANSPORT CONTRACT: Return your answer strictly as plain text containing exactly one platform JSON tool or result envelope. You must NOT invoke any AGY native tools, functions, or subagents (including finish, shell, web, view_file, grep_search, write_to_file, etc.). NEVER make native function calls. Use the platform JSON tool protocol for diagnostic tools; the platform will execute it and provide the result in the next turn. Do not end with an empty response.\n\n" + system + "\n\nTask:\n" + prompt
		if isIMMCPSession {
			content = "PLATFORM IM MCP SESSION: Use the authorized read/write platform MCP tools from `dist-log-analyzer` (or via `$DLA_MCP_URL` with `Authorization: Bearer $DLA_MCP_TOKEN`) to fulfill the user's request. Do not modify host files.\n\n" + system + "\n\nTask:\n" + prompt
		} else if isProxy {
			content = "PLATFORM TEXT-ONLY MODEL PROXY: Return the requested answer directly. Do not invoke AGY native tools, shell, browser, web, files, finish, or subagents. No native tool permissions or archive files are granted in this call. All evidence available to this response is in the supplied context. If context requests a platform tool, return its prescribed JSON action for the platform to execute instead of invoking AGY tools.\n\n" + content
		}
		payload, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": content}})
		input = string(payload) + "\n"
	case "opencode":
		logLevel := "INFO"
		if e.DisableLiveTrace {
			logLevel = "ERROR"
		}
		args = []string{"run", "--format", "json", "--print-logs", "--log-level", logLevel}
		if session != nil && session.ID != "" {
			args = append(args, "--session", session.ID)
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if len(e.Args) > 0 {
			args = append(args, e.Args...)
		}
		input = system + "\n\nTask:\n" + prompt
	default:
		return commandExecResult{}, fmt.Errorf("unsupported command adapter")
	}
	if session != nil && session.ID != "" && e.Kind != "command" {
		input = prompt
	}
	execCtx, stopExecutable := context.WithCancelCause(ctx)
	defer stopExecutable(nil)

	var wsForSandbox *TaskWorkspace
	if meta := getTaskMeta(ctx); meta != nil {
		wsForSandbox = meta.Workspace
	}
	execEnv := executorEnvironment(c.Token)
	if e.Kind == "command" {
		execEnv = replaceEnvironment(execEnv, "TASK_SESSION_ID", sessID)
		execEnv = replaceEnvironment(execEnv, "TASK_IS_RESUME", isResumeStr)
		if mcpConfigFile != "" {
			execEnv = replaceEnvironment(execEnv, "TASK_MCP_CONFIG_FILE", mcpConfigFile)
		}
		if soloTurnStr != "0" {
			execEnv = replaceEnvironment(execEnv, "TASK_SOLO_TURN", soloTurnStr)
		}
		if meta := getTaskMeta(ctx); meta != nil && meta.Kind == "solo" {
			execEnv = replaceEnvironment(execEnv, "TASK_SOLO_SESSION_GEN", soloSessionGenStr)
		}
		if strings.EqualFold(strings.TrimSpace(eff.Preset), "opencode") {
			execEnv = openCodeEnvironment(execEnv)
		}
		if strings.EqualFold(strings.TrimSpace(eff.MCPMode), "opencode_env") {
			if ocMCP := openCodeMCPConfigJSON(mcpServers); ocMCP != "" {
				execEnv = replaceEnvironment(execEnv, "OPENCODE_CONFIG_CONTENT", ocMCP)
			}
		}
	} else if e.Kind == "opencode" {
		if ocMCP := openCodeMCPConfigJSON(mcpServers); ocMCP != "" {
			execEnv = replaceEnvironment(execEnv, "OPENCODE_CONFIG_CONTENT", ocMCP)
		}
	}
	for k, v := range e.Env {
		execEnv = replaceEnvironment(execEnv, k, placeholderReplacer.Replace(v))
	}
	// In Linux container or when explicitly authorized under root, auto-inject IS_SANDBOX=1 if not already configured
	if runtime.GOOS == "linux" && os.Geteuid() == 0 && (isContainerizedEnvironment() || os.Getenv("AGENT_CLI_ALLOW_ROOT_BYPASS") == "1") {
		hasSandboxEnv := false
		for _, kv := range execEnv {
			if strings.HasPrefix(kv, "IS_SANDBOX=") {
				hasSandboxEnv = true
				break
			}
		}
		if !hasSandboxEnv {
			execEnv = append(execEnv, "IS_SANDBOX=1")
		}
	}
	if e.Kind == "opencode" {
		execEnv = openCodeEnvironment(execEnv)
	}
	if e.Kind == "command" && !e.DisableLiveTrace {
		hasPythonUnbuffered := false
		for _, kv := range execEnv {
			if strings.HasPrefix(kv, "PYTHONUNBUFFERED=") {
				hasPythonUnbuffered = true
				break
			}
		}
		if !hasPythonUnbuffered {
			execEnv = append(execEnv, "PYTHONUNBUFFERED=1")
		}
	}
	if session != nil && e.Kind == "claude" {
		execEnv = replaceEnvironment(execEnv, "CLAUDE_CONFIG_DIR", session.Home)
		execEnv = replaceEnvironment(execEnv, "CLAUDE_CODE_PROJECT_DIR_NAME", session.Project)
	}
	if session != nil && e.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.Preset), "claude") {
		if !hasEnvKey(e.Env, "CLAUDE_CONFIG_DIR") && session.Home != "" {
			execEnv = replaceEnvironment(execEnv, "CLAUDE_CONFIG_DIR", session.Home)
		}
		if !hasEnvKey(e.Env, "CLAUDE_CODE_PROJECT_DIR_NAME") && session.Project != "" {
			execEnv = replaceEnvironment(execEnv, "CLAUDE_CODE_PROJECT_DIR_NAME", session.Project)
		}
	}
	if session != nil && e.Kind == "codex" {
		execEnv = replaceEnvironment(execEnv, "CODEX_HOME", session.Home)
	}
	if meta := getTaskMeta(ctx); meta != nil && meta.Workspace != nil {
		ws := meta.Workspace
		envVars := map[string]string{"TASK_WORKSPACE": ws.WorkspaceDir, "TASK_OUTPUTS": ws.OutputsDir, "TASK_INSTANCE_ID": ws.InstanceID, "TMPDIR": ws.TmpDir, "TEMP": ws.TmpDir, "TMP": ws.TmpDir}
		if meta.Kind != "solo" || meta.HasTools {
			envVars["TASK_INPUTS"] = ws.InputsDir
		}
		for key, value := range envVars {
			execEnv = replaceEnvironment(execEnv, key, value)
		}
		if meta.SkillRoot != "" {
			execEnv = replaceEnvironment(execEnv, "TASK_SKILLS", filepath.Join(ws.WorkspaceDir, filepath.FromSlash(meta.SkillRoot)))
		}
		if meta.SandboxSock != "" {
			execEnv = replaceEnvironment(execEnv, "TASK_SANDBOX_SOCK", meta.SandboxSock)
			execEnv = replaceEnvironment(execEnv, "TASK_REMOTE_SCRIPTS", filepath.Join(ws.OutputsDir, "remote"))
		}
		if meta.Kind != "solo" || meta.HasTools {
			if executable, er := os.Executable(); er == nil && (filepath.Base(executable) == "agent-cli" || filepath.Base(executable) == "agent-cli.exe") {
				execEnv = replaceEnvironment(execEnv, "TASK_LOG_ANALYZER", executable)
			}
		}
	}

	var taskRev int
	if meta := getTaskMeta(ctx); meta != nil {
		taskRev = meta.Revision
	} else if session != nil {
		taskRev = session.Revision
	}

	var reporter *streamingReporter
	if customReporter, ok := ctx.Value(testReporterKey{}).(*streamingReporter); ok && customReporter != nil {
		reporter = customReporter
	} else if session != nil && session.c != nil && session.c.ManagerURL != "" && session.JobID != "" && session.RunID != "" {
		reporter = &streamingReporter{
			send: func(chunk string) {
				_ = session.c.call(ctx, "heartbeat", map[string]interface{}{
					"job_id":    session.JobID,
					"run_id":    session.RunID,
					"revision":  taskRev,
					"log_chunk": chunk,
				}, nil)
			},
		}
	} else if c != nil && c.ManagerURL != "" && jobID != "" && runID != "" {
		reporter = &streamingReporter{
			send: func(chunk string) {
				_ = c.call(ctx, "heartbeat", map[string]interface{}{
					"job_id":    jobID,
					"run_id":    runID,
					"revision":  taskRev,
					"log_chunk": chunk,
				}, nil)
			},
		}
	}

	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	tracker := c
	if tracker == nil && session != nil {
		tracker = session.c
	}
	var onAction func(string)
	if tracker != nil && runID != "" {
		onAction = func(action string) {
			tracker.trackTaskUpdate(runID, func(t *ActiveTask) {
				t.CurrentAction = action
			})
		}
	}

	if e.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.Protocol), "stdio_rpc_v1") {
		if reporter != nil {
			reporter.Append(fmt.Sprintf("\n%s\n[AGENT-CLI RPC] stdio_rpc_v1 执行器调用: %s (session_id=%s, is_resume=%s)\n", strings.Repeat("=", 80), e.ID, sessID, isResumeStr))
			reporter.Flush()
		}
		rpcRes, rpcErr := c.executeRPCTurn(ctx, eff, path, args, execEnv, dir, session, rpcRequestFrame{
			SessionID:  sessID,
			System:     system,
			Prompt:     prompt,
			IsResume:   isResume,
			Model:      e.Model.Model,
			Workspace:  workspaceDir,
			InputsDir:  inputsDir,
			OutputsDir: outputsDir,
			SkillsDir:  skillsDir,
			MCPConfig:  mcpConfigFile,
			TimeoutSec: timeoutSec,
		}, reporter, onAction, onChunk)
		if reporter != nil {
			if rpcRes.UsageReported {
				reporter.Append(fmt.Sprintf("\n[EXECUTOR OUTPUT END] (Tokens: Prompt=%d, Completion=%d, Total=%d)\n%s\n\n", rpcRes.Usage.PromptTokens, rpcRes.Usage.CompletionTokens, rpcRes.Usage.TotalTokens, strings.Repeat("=", 80)))
			} else {
				reporter.Append("\n[EXECUTOR OUTPUT END]\n" + strings.Repeat("=", 80) + "\n\n")
			}
			reporter.Flush()
		}
		return rpcRes, rpcErr
	}

	execPath := path
	execArgs := args
	if e.Kind == "command" && strings.TrimSpace(eff.SandboxMode) != "" && !strings.EqualFold(strings.TrimSpace(eff.SandboxMode), "none") {
		var sbErr error
		execPath, execArgs, sbErr = wrapCommandWithSandbox(eff.SandboxMode, wsForSandbox, dir, path, args)
		if sbErr != nil {
			return commandExecResult{}, sbErr
		}
	}
	cmd := executorCommand(execCtx, execPath, execArgs...)
	cmd.Dir = dir
	cmd.Env = execEnv
	cmd.Stdin = strings.NewReader(input)
	hideExecutor(cmd)

	if meta := getTaskMeta(ctx); meta != nil && meta.Workspace != nil {
		outputsDir = meta.Workspace.OutputsDir
	}

	decoder := newStreamingOutputDecoder(eff, reporter, onAction, onChunk, &lastActivity)
	rawStdoutReporter := reporter
	if decoder.traceKind != "" {
		rawStdoutReporter = nil
	}

	stdoutWriter := &streamWriter{limit: 2 << 20, reporter: rawStdoutReporter, lastActivity: &lastActivity}
	stdoutTail := newRingBufferWriter(64 << 10)
	stderrWriter := &streamWriter{limit: 2 << 20, reporter: reporter, lastActivity: &lastActivity}
	stderrTail := newRingBufferWriter(64 << 10)
	stdoutTarget := io.MultiWriter(stdoutWriter, stdoutTail, decoder)
	stderrTarget := io.MultiWriter(stderrWriter, stderrTail)
	var fatalGuard *patternCancelGuard
	if e.Kind == "command" && len(eff.FatalErrorPatterns) > 0 {
		fatalGuard = newPatternCancelGuard(stopExecutable, eff.FatalErrorPatterns)
	}
	if fatalGuard != nil {
		cmd.Stdout = newSharedPatternCancelWriter(stdoutTarget, fatalGuard)
	} else {
		cmd.Stdout = stdoutTarget
	}
	if e.Kind == "opencode" {
		cmd.Stderr = &providerErrorWriter{target: stderrTarget, cancel: stopExecutable}
	} else if fatalGuard != nil {
		cmd.Stderr = newSharedPatternCancelWriter(stderrTarget, fatalGuard)
	} else {
		cmd.Stderr = stderrTarget
	}

	cmdLine := path
	if len(args) > 0 {
		cmdLine += " " + strings.Join(args, " ")
	}
	if c != nil && c.Token != "" {
		cmdLine = strings.ReplaceAll(cmdLine, c.Token, "[REDACTED]")
	}
	if imTok := strings.TrimSpace(e.Env["DLA_MCP_TOKEN"]); imTok != "" {
		cmdLine = strings.ReplaceAll(cmdLine, imTok, "[REDACTED]")
	}

	var banner strings.Builder
	banner.WriteString("\n" + strings.Repeat("=", 80) + "\n")
	banner.WriteString(fmt.Sprintf("[AGENT-CLI CALL] 执行器命令启动: %s [%s]\n", e.ID, e.Kind))
	if sessID != "" {
		banner.WriteString(fmt.Sprintf("[SESSION ID] %s (is_resume=%s)\n", sessID, isResumeStr))
	}
	banner.WriteString(fmt.Sprintf("[COMMAND] %s\n", cmdLine))
	banner.WriteString(fmt.Sprintf("[WORKING DIR] %s\n", dir))
	banner.WriteString(strings.Repeat("-", 80) + "\n")
	banner.WriteString(fmt.Sprintf("[DISPATCHED PROMPT / 下发提示词与上下文] (生成时间: %s)\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC")))
	if isResume {
		banner.WriteString(fmt.Sprintf("--- [SESSION RESUME / 会话记忆续接模式] ---\n(已复用执行器会话记忆: SessionID=%s, 本次调用已省略系统提示词与专家角色设定，直接输入增量任务上下文)\n\n", sessID))
	} else if strings.TrimSpace(system) != "" {
		banner.WriteString("--- [SYSTEM PROMPT / 角色设定] ---\n")
		banner.WriteString(strings.TrimSpace(system))
		banner.WriteString("\n\n")
	}
	if isResume {
		banner.WriteString("--- [INCREMENTAL TASK PROMPT / 增量任务提示词] ---\n")
	} else {
		banner.WriteString("--- [TASK PROMPT / 任务提示词] ---\n")
	}
	banner.WriteString(strings.TrimSpace(prompt))
	banner.WriteString("\n")
	banner.WriteString(strings.Repeat("-", 80) + "\n")
	banner.WriteString("[EXECUTOR OUTPUT START]\n")

	if reporter != nil {
		reporter.Append(banner.String())
		reporter.Flush()
	}

	if err = startExecutor(cmd); err != nil {
		if reporter != nil {
			reporter.Append(fmt.Sprintf("[ERROR] 命令启动失败: %v\n[EXECUTOR OUTPUT END]\n%s\n\n", err, strings.Repeat("=", 80)))
			reporter.Flush()
		}
		return commandExecResult{}, err
	}
	if session != nil {
		session.activeCmd = cmd
	}

	stopSidecar := func() {}
	if reporter != nil && !e.DisableLiveTrace && !isProxy && cmd.Process != nil {
		var telemetryInterval, stallAfter time.Duration
		var token string
		var logf func(string, ...any)
		if tracker != nil {
			telemetryInterval = tracker.TelemetryInterval
			stallAfter = tracker.StallWarningAfter
			token = tracker.Token
			logf = tracker.logf
		} else if c != nil {
			token = c.Token
		}
		stopSidecar = startSidecarTelemetry(ctx, sidecarTelemetryConfig{
			RootPID:      cmd.Process.Pid,
			Token:        token,
			OutputsDir:   outputsDir,
			ExecutorID:   execIdentifier,
			Reporter:     reporter,
			LastActivity: &lastActivity,
			Interval:     telemetryInterval,
			StallAfter:   stallAfter,
			OnAction:     onAction,
			Logf:         logf,
		})
	}
	defer stopSidecar()

	if reporter != nil {
		flushDone := make(chan struct{})
		defer close(flushDone)
		go func() {
			ticker := time.NewTicker(1500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-flushDone:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					reporter.Flush()
				}
			}
		}()
	}

	err = waitExecutor(cmd)
	stopSidecar()
	if session != nil {
		session.activeCmd = nil
	}
	decoder.Flush()
	if reporter != nil {
		reporter.Flush()
		if err != nil && ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reporter.Append(fmt.Sprintf("\n[TIMEOUT] 执行器运行超时 (context deadline exceeded): 执行器 %q 运行达到时限被终止 (input_len=%d)。\n排查建议: 1. 运行 'agent-cli test --id %s' 测试执行器连通性与免密状态; 2. 检查大模型响应耗时; 3. 在 Web 控制台调大单次执行超时。\n", command, len(input), e.ID))
		}
	}

	if errors.Is(context.Cause(execCtx), errProviderQuota) {
		if reporter != nil {
			reporter.Append("\n[EXECUTOR OUTPUT END]\n" + strings.Repeat("=", 80) + "\n\n")
			reporter.Flush()
		}
		return commandExecResult{}, errProviderQuota
	}
	var fatalPatErr errFatalPatternMatched
	if errors.As(context.Cause(execCtx), &fatalPatErr) {
		if reporter != nil {
			reporter.Append("\n[EXECUTOR OUTPUT END]\n" + strings.Repeat("=", 80) + "\n\n")
			reporter.Flush()
		}
		return commandExecResult{}, fatalPatErr
	}

	decoder.mu.Lock()
	hintedSessionID := decoder.sessionID
	usageReported := decoder.usageReported
	usageSnap := decoder.usage
	decoder.mu.Unlock()

	if reporter != nil {
		stdoutWriter.Flush()
		stderrWriter.Flush()
		if usageReported {
			reporter.Append(fmt.Sprintf("\n[EXECUTOR OUTPUT END] (Tokens: Prompt=%d, Completion=%d, Total=%d)\n%s\n\n", usageSnap.PromptTokens, usageSnap.CompletionTokens, usageSnap.TotalTokens, strings.Repeat("=", 80)))
		} else {
			reporter.Append("\n[EXECUTOR OUTPUT END]\n" + strings.Repeat("=", 80) + "\n\n")
		}
		reporter.Flush()
	}

	if session != nil && err == nil {
		if captureErr := session.captureWithHint(stdoutWriter.Bytes(), hintedSessionID); captureErr != nil {
			return commandExecResult{}, captureErr
		}
		if reporter != nil && session.ID != "" && session.ID != sessID {
			reporter.Append(fmt.Sprintf("\n[SESSION ID UPDATED] 执行器持久化会话已确认: %s\n", session.ID))
			reporter.Flush()
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return commandExecResult{}, fmt.Errorf("agent executable %q timed out (deadline exceeded, input_len=%d)", command, len(input))
			}
			return commandExecResult{}, fmt.Errorf("agent executable %q was interrupted/cancelled (%v)", command, ctx.Err())
		}
		errOutput := strings.TrimSpace(sanitizeTerminalText(stderrTail.Bytes()))
		if errOutput == "" {
			errOutput = strings.TrimSpace(sanitizeTerminalText(stderrWriter.Bytes()))
		}
		if errOutput == "" {
			errOutput = strings.TrimSpace(sanitizeTerminalText(stdoutTail.Bytes()))
		}
		if errOutput == "" {
			errOutput = strings.TrimSpace(sanitizeTerminalText(stdoutWriter.Bytes()))
		}
		errOutput = truncateUTF8(errOutput, 500)
		var finalErr error
		if errOutput != "" {
			finalErr = fmt.Errorf("agent executable %q failed (%v): %s", command, err, errOutput)
		} else {
			finalErr = fmt.Errorf("agent executable %q failed (%v); 无标准输出或错误输出 (no stdout/stderr, input_mode=%q, input_len=%d, args=%d). 请在终端运行 'agent-cli test --id %s' 测试或检查是否需要登录/环境配置", command, err, e.InputMode, len(input), len(args), e.ID)
		}
		if e.Kind == "command" && len(eff.ContextExceededPatterns) > 0 {
			combined := finalErr.Error() + "\n" + string(stderrTail.Bytes()) + "\n" + string(stdoutTail.Bytes())
			if _, matched := matchesAnyPattern(combined, eff.ContextExceededPatterns); matched {
				return commandExecResult{}, fmt.Errorf("%w: %v", ai.ErrModelContextExceeded, finalErr)
			}
		}
		return commandExecResult{}, finalErr
	}
	res, parseErr := decoder.Finalize(ctx, stdoutWriter.Bytes())
	if parseErr != nil && e.Kind == "command" && len(eff.ContextExceededPatterns) > 0 {
		combined := parseErr.Error() + "\n" + string(stderrTail.Bytes()) + "\n" + string(stdoutTail.Bytes())
		if _, matched := matchesAnyPattern(combined, eff.ContextExceededPatterns); matched {
			return res, fmt.Errorf("%w: %v", ai.ErrModelContextExceeded, parseErr)
		}
	}
	return res, parseErr
}

func unwrapCommandStreamResult(out string) (string, bool, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return "", false, nil
	}

	type streamResultEnvelope struct {
		Type     string          `json:"type"`
		Subtype  string          `json:"subtype"`
		Result   json.RawMessage `json:"result"`
		IsError  bool            `json:"is_error"`
		NumTurns int             `json:"num_turns"`
		Errors   json.RawMessage `json:"errors"`
		Error    json.RawMessage `json:"error"`
		Message  struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}

	var (
		tracker           streamResultTracker
		lastAssistantText string
	)

	checkCandidate := func(raw string) {
		var evt streamResultEnvelope
		if json.Unmarshal([]byte(raw), &evt) != nil {
			return
		}
		if evt.Type == "system" {
			tracker.observeSystemEvent(evt.Subtype)
			return
		}
		if evt.Type == "assistant" {
			var parts []string
			for _, item := range evt.Message.Content {
				if item.Type == "text" && strings.TrimSpace(item.Text) != "" {
					parts = append(parts, item.Text)
				}
			}
			if len(parts) > 0 {
				lastAssistantText = strings.Join(parts, "\n")
			}
			return
		}
		if evt.Type != "result" {
			return
		}
		if evt.IsError {
			errText := extractStreamErrorText(evt.Result, evt.Errors, evt.Error)
			tracker.observeResult(errText, true, errText, evt.NumTurns)
			return
		}
		if len(evt.Result) == 0 {
			tracker.observeResult("", false, "", evt.NumTurns)
			return
		}
		var resultStr string
		if json.Unmarshal(evt.Result, &resultStr) == nil {
			tracker.observeResult(resultStr, false, "", evt.NumTurns)
			return
		}
		rawResult := strings.TrimSpace(string(evt.Result))
		if rawResult != "" && rawResult != "null" {
			tracker.observeResult(rawResult, false, "", evt.NumTurns)
		}
	}

	for _, rawLine := range strings.Split(trimmed, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		checkCandidate(line)
	}
	if !tracker.hasResult && strings.HasPrefix(trimmed, "{") {
		checkCandidate(trimmed)
	}
	if !tracker.hasResult {
		return "", false, nil
	}
	if tracker.isError {
		if tracker.result == "" {
			return "", true, fmt.Errorf("command stream returned error result")
		}
		return "", true, fmt.Errorf("command stream returned error result: %s", truncateUTF8(tracker.result, 500))
	}
	if strings.TrimSpace(tracker.result) == "" && strings.TrimSpace(lastAssistantText) != "" {
		return lastAssistantText, true, nil
	}
	return tracker.result, true, nil
}

// extractStreamErrorText extracts a human-readable error message from a stream
// result envelope, falling back to "errors" or "error" when "result" is empty.
func extractStreamErrorText(result, errs, singleErr json.RawMessage) string {
	if msg := decodeStreamJSONText(result); msg != "" {
		return msg
	}
	if len(errs) > 0 {
		var list []string
		if json.Unmarshal(errs, &list) == nil {
			var parts []string
			for _, item := range list {
				if trimmed := strings.TrimSpace(item); trimmed != "" {
					parts = append(parts, trimmed)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "; ")
			}
		}
		if raw := strings.TrimSpace(string(errs)); raw != "" && raw != "null" && raw != "[]" {
			return raw
		}
	}
	return decodeStreamJSONText(singleErr)
}

func decodeStreamJSONText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	return trimmed
}

func isSupportedWindowsExecutable(ext string) bool {
	ext = strings.ToLower(ext)
	return ext == ".exe" || ext == ".com" || ext == ".bat" || ext == ".cmd"
}

func isWindowsBatch(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".bat" || ext == ".cmd"
}

func resolveExecutable(command string) (string, error) {
	path, err := exec.LookPath(command)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if !isSupportedWindowsExecutable(filepath.Ext(path)) {
			return "", fmt.Errorf("native executable (.exe/.com) or batch script (.bat/.cmd) required on Windows")
		}
	}
	return path, nil
}

type execCacheEntry struct {
	path      string
	err       error
	expiresAt time.Time
}

var (
	execCacheMu sync.RWMutex
	execCache   = make(map[string]execCacheEntry)
)

const resolveExecutableCacheTTL = 60 * time.Second

func resolveExecutableCached(command string) (string, error) {
	now := time.Now()
	execCacheMu.RLock()
	entry, ok := execCache[command]
	execCacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		if entry.err != nil {
			return "", entry.err
		}
		if _, statErr := os.Stat(entry.path); statErr == nil {
			return entry.path, nil
		}
	}
	path, err := resolveExecutable(command)
	execCacheMu.Lock()
	execCache[command] = execCacheEntry{
		path:      path,
		err:       err,
		expiresAt: now.Add(resolveExecutableCacheTTL),
	}
	execCacheMu.Unlock()
	return path, err
}

func windowsEscapeArg(s string) string {
	if s == "" {
		return `""`
	}
	needsQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '"', '&', '|', '<', '>', '(', ')', '^':
			needsQuote = true
		}
		if needsQuote {
			break
		}
	}
	if !needsQuote {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			slashes++
		case '"':
			for j := 0; j < slashes*2+1; j++ {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte('"')
		default:
			for j := 0; j < slashes; j++ {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte(s[i])
		}
	}
	for j := 0; j < slashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}

func windowsBatchCommandLine(comspec, path string, args ...string) string {
	inner := make([]string, 0, 1+len(args))
	inner = append(inner, windowsEscapeArg(path))
	for _, arg := range args {
		inner = append(inner, windowsEscapeArg(arg))
	}
	// Wrap the entire batch invocation in outer quotes with /s so cmd.exe always
	// strips only the outermost quotes, even when args also contain quotes.
	return windowsEscapeArg(comspec) + ` /s /c "` + strings.Join(inner, " ") + `"`
}

func executorCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" && isWindowsBatch(path) {
		comspec := os.Getenv("COMSPEC")
		if comspec == "" {
			comspec = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		}
		cmdArgs := append([]string{"/c", path}, args...)
		cmd := exec.CommandContext(ctx, comspec, cmdArgs...)
		applyWindowsBatchCmdLine(cmd)
		return cmd
	}
	return exec.CommandContext(ctx, path, args...)
}

func (c *Client) selectedExecutor(id string) (Executor, error) {
	if id == "" {
		id = c.DefaultExecutor
	}
	items := c.localExecutors()
	if id == "" && len(items) > 0 {
		id = items[0].ID
	}
	for _, e := range items {
		if e.ID == id {
			return e, nil
		}
	}
	return Executor{}, fmt.Errorf("requested executor is not registered locally")
}

func ValidateExecutors(items []Executor) error {
	ids := map[string]bool{}
	for _, e := range items {
		if e.ID == "" || len(e.ID) > 80 || ids[e.ID] {
			return fmt.Errorf("executor IDs must be unique and 1..80 bytes")
		}
		if e.ForwardOnly && e.Kind != "api" {
			return fmt.Errorf("forward_only requires an API executor")
		}
		ids[e.ID] = true
		switch e.Kind {
		case "api":
			if !e.ForwardOnly && (e.Model.BaseURL == "" || e.Model.Model == "") {
				return fmt.Errorf("API executor requires base_url and model (or set \"forward_only\": true for proxy forwarding)")
			}
		case "command":
			if e.Command == "" {
				return fmt.Errorf("command executor requires a command")
			}
			if err := validateCommandExtensions(e); err != nil {
				return err
			}
		case "codex", "claude", "opencode", "agy":
			if len(e.Args) > 0 || len(e.ResumeArgs) > 0 || hasCommandOnlyExtensions(e) {
				return fmt.Errorf("built-in CLI adapters do not accept custom command extension fields")
			}
		default:
			return fmt.Errorf("unknown executor kind %q", e.Kind)
		}
		if e.Command != "" && filepath.Ext(e.Command) == ".ps1" {
			return fmt.Errorf("use a native executable or an explicitly configured JSON wrapper")
		}
	}
	return nil
}

// DoctorExecutorStatus tracks health of an individual local executor.
type DoctorExecutorStatus struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DoctorReport aggregates preflight inspection results of the host environment.
type DoctorReport struct {
	HostOS            string                 `json:"host_os"`
	HostArch          string                 `json:"host_arch"`
	CanWriteWorkspace bool                   `json:"can_write_workspace"`
	HasPython         bool                   `json:"has_python"`
	HasNode           bool                   `json:"has_node"`
	HasShell          bool                   `json:"has_shell"`
	HasBwrap          bool                   `json:"has_bwrap"`
	Executors         []DoctorExecutorStatus `json:"executors"`
	Ready             bool                   `json:"ready"`
}

// Doctor runs non-invasive preflight checks against host tools and write permissions.
func (c *Client) Doctor(ctx context.Context) DoctorReport {
	report := DoctorReport{
		HostOS:   runtime.GOOS,
		HostArch: runtime.GOARCH,
	}

	// 1. Check workspace write permission
	base := c.WorkDir
	if base == "" {
		base = "client-state"
	}
	testDir := filepath.Join(base, "tmp_doctor_test")
	if err := os.MkdirAll(testDir, 0700); err == nil {
		report.CanWriteWorkspace = true
		_ = os.Remove(testDir)
	}

	// 2. Check local script interpreters
	_, pyErr := resolveExecutable("python3")
	if pyErr != nil {
		_, pyErr = resolveExecutable("python")
	}
	report.HasPython = pyErr == nil

	_, nodeErr := resolveExecutable("node")
	report.HasNode = nodeErr == nil

	shCmd := "sh"
	if runtime.GOOS == "windows" {
		shCmd = "cmd.exe"
	}
	_, shErr := resolveExecutable(shCmd)
	report.HasShell = shErr == nil
	report.HasBwrap = hasSandboxBinary()

	// 3. Check configured executors
	availCount := 0
	for _, e := range c.localExecutors() {
		status := DoctorExecutorStatus{
			ID:   e.ID,
			Kind: e.Kind,
		}
		if e.Kind == "api" {
			status.Available = e.Model.BaseURL != "" && e.Model.Model != ""
			if !status.Available {
				status.Error = "missing base_url or model"
			}
		} else {
			cmd := e.Command
			if cmd == "" {
				cmd = e.Kind
			}
			p, err := resolveExecutable(cmd)
			status.Available = err == nil
			if err != nil {
				status.Error = err.Error()
			} else {
				status.Version = p
				if e.Kind == "command" {
					eff := resolveCommandExecutor(e)
					verOut := ""
					if len(eff.VersionArgs) > 0 {
						probe, cancel := context.WithTimeout(ctx, 2*time.Second)
						vcmd := executorCommand(probe, p, eff.VersionArgs...)
						vcmd.Env = executorEnvironment(c.Token)
						hideExecutor(vcmd)
						var vout limitedBuffer
						vout.limit = 512
						vcmd.Stdout, vcmd.Stderr = &vout, &vout
						if runExecutor(vcmd) == nil && strings.TrimSpace(vout.String()) != "" {
							verOut = strings.TrimSpace(vout.String())
							status.Version = verOut
						}
						cancel()
					}
					if sb := strings.ToLower(strings.TrimSpace(eff.SandboxMode)); sb != "" && sb != "none" && !report.HasBwrap {
						status.Available = false
						status.Error = fmt.Sprintf("sandbox_mode %q requires bubblewrap (bwrap), which is unavailable on this host", sb)
					} else if mv := strings.TrimSpace(eff.MinVersion); mv != "" && !meetsMinVersion(verOut, mv) {
						status.Available = false
						if verOut == "" {
							status.Error = fmt.Sprintf("version unavailable; requires >= %s", mv)
						} else {
							status.Error = fmt.Sprintf("version %q is below minimum required %s", verOut, mv)
						}
					} else if len(eff.HealthArgs) > 0 {
						if hErr := c.probeCommandHealth(ctx, p, e); hErr != "" {
							status.Available = false
							status.Error = hErr
						}
					}
				}
			}
		}
		if status.Available {
			availCount++
		}
		report.Executors = append(report.Executors, status)
	}

	// Ready if workspace is writable and at least one executor is available (no container required)
	report.Ready = report.CanWriteWorkspace && availCount > 0
	return report
}

var errProviderQuota = errors.New("OpenCode provider: Free usage limit reached; restore model quota or configure an available provider/model")

// Some OpenCode versions retry quota errors indefinitely without a terminal JSON
// event. Observe error-level diagnostics and stop the owned process tree promptly.
type providerErrorWriter struct {
	target io.Writer
	cancel context.CancelCauseFunc
	tail   string
}

func (w *providerErrorWriter) Write(p []byte) (int, error) {
	n, e := w.target.Write(p)
	w.tail += string(p)
	if strings.Contains(strings.ToLower(w.tail), "free usage limit reached") {
		w.cancel(errProviderQuota)
	}
	if len(w.tail) > 4096 {
		w.tail = w.tail[len(w.tail)-4096:]
	}
	return n, e
}

func executorContextSupport(e Executor) *model.DiagnosisContextSupport {
	c := &model.DiagnosisContextSupport{Version: 1, Window: e.Model.ContextWindow, Visibility: "platform_input_only", Recovery: "unknown", TokenAccounting: "estimated_platform_input", NativeCompaction: "unknown"}
	switch e.Kind {
	case "api":
		c.Visibility = "platform_request"
		c.Recovery = "request_reassembly"
		c.NativeCompaction = "not_applicable"
	case "codex", "claude", "opencode":
		c.Recovery = "checkpoint_restart"
	case "command":
		eff := resolveCommandExecutor(e)
		if strings.EqualFold(strings.TrimSpace(eff.SessionMode), "disabled") {
			c.Recovery = "stateless"
		} else {
			c.Recovery = "checkpoint_restart"
		}
		if c.Window == 0 && eff.Capabilities != nil && eff.Capabilities.ContextWindow > 0 {
			c.Window = eff.Capabilities.ContextWindow
		}
		if strings.TrimSpace(eff.UsageInputField) != "" || strings.TrimSpace(eff.UsageOutputField) != "" {
			c.TokenAccounting = "reported_by_executor"
		}
	}
	return c
}

// isContainerizedEnvironment checks whether the current process is running inside a Linux container.
func isContainerizedEnvironment() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/systemd/container"); err == nil {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		content := string(data)
		if strings.Contains(content, "docker") || strings.Contains(content, "containerd") || strings.Contains(content, "kubepods") || strings.Contains(content, "lxc") || strings.Contains(content, "podman") {
			return true
		}
	}
	return false
}
