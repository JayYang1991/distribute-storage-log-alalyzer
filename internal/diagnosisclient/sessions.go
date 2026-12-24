package diagnosisclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
)

type nativeSession struct {
	JobID        string   `json:"job_id"`
	IssueID      string   `json:"issue_id"`
	RunID        string   `json:"run_id,omitempty"`
	Revision     int      `json:"revision,omitempty"`
	InstanceID   string   `json:"instance_id,omitempty"`
	ExecutorID   string   `json:"executor_id"`
	Kind         string   `json:"kind"`
	ID           string   `json:"session_id"`
	RanOnce      bool     `json:"ran_once,omitempty"`
	Retired      []string `json:"retired,omitempty"`
	Broken       bool     `json:"broken,omitempty"`
	Fingerprint  string   `json:"fingerprint,omitempty"`
	Home         string   `json:"home"`
	Project      string   `json:"project"`
	dir          string
	ws           *TaskWorkspace
	activeCmd    *exec.Cmd
	WarmScopeKey string `json:"warm_scope_key,omitempty"`
	c            *Client
	e            Executor
}

var uuidSession = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
var openCodeSession = regexp.MustCompile(`^ses_[A-Za-z0-9]+$`)

var cliVersion = regexp.MustCompile(`\b([0-9]+)\.([0-9]+)\.([0-9]+)\b`)

func supportsClaudeIssueProjects(version string) bool {
	parts := cliVersion.FindStringSubmatch(version)
	if len(parts) != 4 {
		return false
	}
	major, _ := strconv.Atoi(parts[1])
	minor, _ := strconv.Atoi(parts[2])
	patch, _ := strconv.Atoi(parts[3])
	return major > 2 || (major == 2 && (minor > 1 || (minor == 1 && patch >= 234)))
}

func (s *nativeSession) checkClaudeVersion(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := executorCommand(ctx, path, "--version")
	cmd.Env = executorEnvironment(s.c.Token)
	hideExecutor(cmd)
	var output limitedBuffer
	output.limit = 512
	cmd.Stdout, cmd.Stderr = &output, &output
	if runExecutor(cmd) != nil || !supportsClaudeIssueProjects(output.String()) {
		return fmt.Errorf("Claude Code v2.1.234 or newer is required for isolated issue sessions")
	}
	return nil
}

func nativeKind(kind string) bool {
	return kind == "codex" || kind == "claude" || kind == "opencode" || kind == "command"
}

// isStatefulCommandExecutor reports whether a "command" executor participates in
// multi-turn session continuity via resume arguments or session placeholders.
func isStatefulCommandExecutor(e Executor) bool {
	if e.Kind != "command" {
		return false
	}
	eff := resolveCommandExecutor(e)
	switch strings.ToLower(strings.TrimSpace(eff.SessionMode)) {
	case "disabled":
		return false
	case "always", "capture":
		return true
	}
	if len(eff.ResumeArgs) > 0 {
		return true
	}
	for _, arg := range eff.Args {
		if strings.Contains(arg, "{session_id}") || strings.Contains(arg, "{is_resume}") {
			return true
		}
	}
	for _, val := range eff.Env {
		if strings.Contains(val, "{session_id}") || strings.Contains(val, "{is_resume}") {
			return true
		}
	}
	return false
}

func supportsNativeSessionForTask(t diagnosis.Task, e Executor) bool {
	if !nativeKind(e.Kind) {
		return false
	}
	if e.Kind == "command" {
		eff := resolveCommandExecutor(e)
		if strings.EqualFold(strings.TrimSpace(eff.SessionMode), "disabled") {
			return false
		}
		if t.Kind == "solo" {
			return isStatefulCommandExecutor(e)
		}
	}
	return true
}

func sessionHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:16])
}

func (c *Client) sessionRoot() string {
	return filepath.Join(c.WorkDir, "sessions", sessionHash(c.ManagerURL+"\x00"+c.Token))
}

func nativeHome(kind string) (string, error) {
	key, name := "CODEX_HOME", ".codex"
	if kind == "claude" {
		key, name = "CLAUDE_CONFIG_DIR", ".claude"
	}
	home := os.Getenv(key)
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(userHome, name)
	}
	return filepath.Abs(home)
}

func nativeSessionHomeKind(e Executor) string {
	if e.Kind == "claude" || e.Kind == "codex" {
		return e.Kind
	}
	if e.Kind == "command" && strings.EqualFold(strings.TrimSpace(resolveCommandExecutor(e).Preset), "claude") {
		return "claude"
	}
	return ""
}

func containsSessionID(ids []string, target string) bool {
	if target == "" {
		return false
	}
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}

func hasEnvKey(env map[string]string, target string) bool {
	for k := range env {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
}

func (s *nativeSession) workDir() string {
	if s.ws != nil && s.ws.WorkspaceDir != "" {
		return s.ws.WorkspaceDir
	}
	return filepath.Join(s.dir, "work")
}

func (c *Client) runSession(t diagnosis.Task, e Executor, ws *TaskWorkspace) (*nativeSession, error) {
	config, _ := json.Marshal(e)
	scopeKey := t.Issue.ID
	if t.Kind == "solo" {
		scopeKey = "solo-" + t.Agent.ID
		if t.SoloSessionGen > 0 {
			scopeKey = fmt.Sprintf("solo-%s-g%d", t.Agent.ID, t.SoloSessionGen)
		}
	} else if t.Kind == "squad" && t.Issue.Kind == "squad_leader" {
		scopeKey = "squad-" + t.Issue.Kind
	}
	key := sessionHash(c.ManagerURL + "\x00" + c.Token + "\x00" + t.JobID + "\x00" + scopeKey + "\x00" + t.Agent.ID + "\x00" + string(config))
	dir, err := filepath.Abs(filepath.Join(c.sessionRoot(), key))
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
		return nil, err
	}
	s := &nativeSession{
		JobID:        t.JobID,
		IssueID:      t.Issue.ID,
		RunID:        t.Run.ID,
		Revision:     t.Issue.MemoryRevision,
		InstanceID:   ws.InstanceID,
		ExecutorID:   e.ID,
		Kind:         e.Kind,
		Project:      "diagnosis-" + key,
		dir:          dir,
		ws:           ws,
		WarmScopeKey: taskWarmScopeKey(t),
		c:            c,
		e:            e,
	}
	if homeKind := nativeSessionHomeKind(e); homeKind != "" {
		s.Home, err = nativeHome(homeKind)
		if err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err == nil {
		var saved nativeSession
		legacyCommandHome := false
		if len(data) > 64000 || json.Unmarshal(data, &saved) != nil || saved.JobID != s.JobID || saved.ExecutorID != s.ExecutorID || saved.Kind != s.Kind || saved.Project != s.Project {
			return nil, fmt.Errorf("invalid local task session state")
		}
		if saved.Home != s.Home {
			if s.Kind == "command" && saved.Home == "" && s.Home != "" {
				legacyCommandHome = true
			} else {
				return nil, fmt.Errorf("invalid local task session state")
			}
		}
		s.ID, s.Retired, s.Broken, s.RanOnce = saved.ID, saved.Retired, saved.Broken, saved.RanOnce
		if legacyCommandHome {
			s.ID, s.RanOnce, s.Broken = "", false, false
		}
		s.Fingerprint = saved.Fingerprint
		s.RunID = t.Run.ID
		s.Revision = t.Issue.MemoryRevision
		for _, id := range append(append([]string{}, s.Retired...), s.ID) {
			if id != "" && !validSessionID(s.Kind, id) {
				return nil, fmt.Errorf("invalid native session ID")
			}
		}
		if t.SessionFingerprint != "" && saved.Fingerprint != "" && saved.Fingerprint != t.SessionFingerprint {
			if s.ID != "" {
				s.Retired = append(s.Retired, s.ID)
			}
			s.ID, s.RanOnce, s.Broken = "", false, false
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	freshnessInvalidated := t.SessionFingerprint != "" && s.Fingerprint != "" && s.Fingerprint != t.SessionFingerprint
	if !freshnessInvalidated && s.ID == "" && c.warmPool != nil {
		if pooled, ok := c.warmPool.Acquire(e.ID, s.WarmScopeKey, t.SessionFingerprint); ok && validSessionID(s.Kind, pooled.SessionID) && !containsSessionID(s.Retired, pooled.SessionID) {
			s.ID = pooled.SessionID
			s.RanOnce = true
			if pooled.Fingerprint != "" {
				s.Fingerprint = pooled.Fingerprint
			}
		}
	}
	if t.SessionFingerprint != "" {
		s.Fingerprint = t.SessionFingerprint
	}
	eff := resolveCommandExecutor(e)
	isCaptureMode := e.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
	if e.Kind == "command" && !isCaptureMode && s.ID == "" {
		s.ID = issueSessionID(t.Issue.ID, s.Retired)
	}
	sameHostResume := t.ResumeRuntimeID == "" || (c.clientID != "" && t.ResumeRuntimeID == c.clientID)
	if !freshnessInvalidated && sameHostResume && s.ID == "" && t.ResumeSessionID != "" && validSessionID(s.Kind, t.ResumeSessionID) && !containsSessionID(s.Retired, t.ResumeSessionID) {
		s.ID = t.ResumeSessionID
		s.RanOnce = true
	}
	if s.Broken {
		if c.warmPool != nil {
			c.warmPool.Invalidate(e.ID, s.WarmScopeKey)
		}
		if s.ID != "" {
			s.Retired = append(s.Retired, s.ID)
		}
		s.ID, s.Broken, s.RanOnce = "", false, false
		if e.Kind == "command" && !isCaptureMode {
			s.ID = issueSessionID(t.Issue.ID, s.Retired)
		}
	}
	return s, s.save()
}

func (c *Client) issueSession(t diagnosis.Task, e Executor) (*nativeSession, error) {
	config, _ := json.Marshal(e)
	key := sessionHash(c.ManagerURL + "\x00" + c.Token + "\x00" + t.JobID + "\x00" + t.Issue.ID + "\x00" + t.Agent.ID + "\x00" + string(config))
	dir, err := filepath.Abs(filepath.Join(c.sessionRoot(), key))
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
		return nil, err
	}
	s := &nativeSession{JobID: t.JobID, IssueID: t.Issue.ID, RunID: t.Run.ID, ExecutorID: e.ID, Kind: e.Kind, Project: "diagnosis-" + key, dir: dir, WarmScopeKey: taskWarmScopeKey(t), c: c, e: e}
	if homeKind := nativeSessionHomeKind(e); homeKind != "" {
		s.Home, err = nativeHome(homeKind)
		if err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err == nil {
		var saved nativeSession
		legacyCommandHome := false
		if len(data) > 64000 || json.Unmarshal(data, &saved) != nil || saved.JobID != s.JobID || saved.IssueID != s.IssueID || saved.ExecutorID != s.ExecutorID || saved.Kind != s.Kind || saved.Project != s.Project {
			return nil, fmt.Errorf("invalid local issue session state")
		}
		if saved.Home != s.Home {
			if s.Kind == "command" && saved.Home == "" && s.Home != "" {
				legacyCommandHome = true
			} else {
				return nil, fmt.Errorf("invalid local issue session state")
			}
		}
		s.ID, s.Retired, s.Broken, s.RanOnce = saved.ID, saved.Retired, saved.Broken, saved.RanOnce
		if legacyCommandHome {
			s.ID, s.RanOnce, s.Broken = "", false, false
		}
		s.Fingerprint = saved.Fingerprint
		s.RunID = t.Run.ID
		for _, id := range append(append([]string{}, s.Retired...), s.ID) {
			if id != "" && !validSessionID(s.Kind, id) {
				return nil, fmt.Errorf("invalid native session ID")
			}
		}
		if t.SessionFingerprint != "" && saved.Fingerprint != "" && saved.Fingerprint != t.SessionFingerprint {
			if s.ID != "" {
				s.Retired = append(s.Retired, s.ID)
			}
			s.ID, s.RanOnce, s.Broken = "", false, false
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	freshnessInvalidated := t.SessionFingerprint != "" && s.Fingerprint != "" && s.Fingerprint != t.SessionFingerprint
	if !freshnessInvalidated && s.ID == "" && c.warmPool != nil {
		if pooled, ok := c.warmPool.Acquire(e.ID, s.WarmScopeKey, t.SessionFingerprint); ok && validSessionID(s.Kind, pooled.SessionID) && !containsSessionID(s.Retired, pooled.SessionID) {
			s.ID = pooled.SessionID
			s.RanOnce = true
			if pooled.Fingerprint != "" {
				s.Fingerprint = pooled.Fingerprint
			}
		}
	}
	if t.SessionFingerprint != "" {
		s.Fingerprint = t.SessionFingerprint
	}
	eff := resolveCommandExecutor(e)
	isCaptureMode := e.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
	if e.Kind == "command" && !isCaptureMode && s.ID == "" {
		s.ID = issueSessionID(t.Issue.ID, s.Retired)
	}
	sameHostResume := t.ResumeRuntimeID == "" || (c.clientID != "" && t.ResumeRuntimeID == c.clientID)
	if !freshnessInvalidated && sameHostResume && s.ID == "" && t.ResumeSessionID != "" && validSessionID(s.Kind, t.ResumeSessionID) && !containsSessionID(s.Retired, t.ResumeSessionID) {
		s.ID = t.ResumeSessionID
		s.RanOnce = true
	}
	if s.Broken {
		if c.warmPool != nil {
			c.warmPool.Invalidate(e.ID, s.WarmScopeKey)
		}
		if s.ID != "" {
			s.Retired = append(s.Retired, s.ID)
		}
		s.ID, s.Broken, s.RanOnce = "", false, false
		if e.Kind == "command" && !isCaptureMode {
			s.ID = issueSessionID(t.Issue.ID, s.Retired)
		}
	}
	return s, s.save()
}

func issueSessionID(issueID string, retired []string) string {
	if len(retired) == 0 {
		return issueUUID(issueID)
	}
	return issueUUID(fmt.Sprintf("%s-retired-%d", issueID, len(retired)))
}

var safeCommandSession = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{3,127}$`)

func validSessionID(kind, id string) bool {
	if kind == "opencode" {
		return openCodeSession.MatchString(id)
	}
	if kind == "command" {
		return uuidSession.MatchString(id) || (safeCommandSession.MatchString(id) && !strings.Contains(id, ".."))
	}
	return uuidSession.MatchString(id)
}

func (s *nativeSession) save() error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".session-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, filepath.Join(s.dir, "session.json"))
}

func (s *nativeSession) capture(output []byte) error {
	return s.captureWithHint(output, "")
}

func (s *nativeSession) captureWithHint(output []byte, hintedID string) error {
	if s.Kind == "command" {
		eff := resolveCommandExecutor(s.e)
		isCaptureMode := strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
		captured := ""
		if h := strings.TrimSpace(hintedID); h != "" && validSessionID(s.Kind, h) {
			captured = h
		} else if field := strings.TrimSpace(eff.SessionIDField); field != "" {
			if val, ok := extractJSONFieldPath(output, field); ok && validSessionID(s.Kind, val) {
				captured = val
			}
		} else {
			for _, line := range bytes.Split(output, []byte{'\n'}) {
				var event struct {
					SessionID  string `json:"session_id"`
					ThreadID   string `json:"thread_id"`
					OpenCodeID string `json:"sessionID"`
				}
				if json.Unmarshal(bytes.TrimSpace(line), &event) != nil {
					continue
				}
				cand := event.SessionID
				if cand == "" {
					cand = event.ThreadID
				}
				if cand == "" {
					cand = event.OpenCodeID
				}
				if cand != "" && validSessionID(s.Kind, cand) {
					captured = cand
				}
			}
			if captured == "" {
				if start := bytes.IndexByte(output, '{'); start >= 0 {
					if end := bytes.LastIndexByte(output, '}'); end > start {
						var event struct {
							SessionID  string `json:"session_id"`
							ThreadID   string `json:"thread_id"`
							OpenCodeID string `json:"sessionID"`
						}
						if json.Unmarshal(output[start:end+1], &event) == nil {
							cand := event.SessionID
							if cand == "" {
								cand = event.ThreadID
							}
							if cand == "" {
								cand = event.OpenCodeID
							}
							if cand != "" && validSessionID(s.Kind, cand) {
								captured = cand
							}
						}
					}
				}
			}
		}
		if captured != "" {
			s.ID = captured
		} else if isCaptureMode && s.ID == "" {
			return fmt.Errorf("executor did not return a reusable session ID")
		} else if s.ID == "" {
			s.ID = issueUUID(s.IssueID)
		}
		s.RanOnce = true
		return s.save()
	}
	if h := strings.TrimSpace(hintedID); h != "" && validSessionID(s.Kind, h) {
		if s.ID != "" && s.ID != h {
			return fmt.Errorf("executor returned an unexpected session ID")
		}
		s.ID = h
		s.RanOnce = true
		return s.save()
	}
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		var event struct {
			Type       string `json:"type"`
			ThreadID   string `json:"thread_id"`
			SessionID  string `json:"session_id"`
			OpenCodeID string `json:"sessionID"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		id := ""
		switch s.Kind {
		case "codex":
			if event.Type == "thread.started" {
				id = event.ThreadID
			}
		case "claude":
			id = event.SessionID
		case "opencode":
			id = event.OpenCodeID
		}
		if id == "" {
			continue
		}
		if !validSessionID(s.Kind, id) || (s.ID != "" && s.ID != id) {
			return fmt.Errorf("executor returned an unexpected session ID")
		}
		s.ID = id
	}
	if s.ID == "" {
		return fmt.Errorf("executor did not return a reusable session ID")
	}
	s.RanOnce = true
	return s.save()
}

func (s *nativeSession) complete(ctx context.Context, system, prompt string) (string, error) {
	res, err := s.completeDetailed(ctx, system, prompt)
	return res.Text, err
}

func (s *nativeSession) completeDetailed(ctx context.Context, system, prompt string) (commandExecResult, error) {
	res, err := s.c.commandCompleteDetailedIn(ctx, s.e, system, prompt, s.workDir(), s, nil)
	if err != nil {
		s.Broken = true
		_ = s.save()
	} else if s.Broken {
		s.Broken = false
		_ = s.save()
	}
	return res, err
}

func (s *nativeSession) resetAfterFailure() {
	if s == nil {
		return
	}
	s.Broken = false
	_ = s.save()
}

func (s *nativeSession) rotateMissingSession() {
	if s == nil {
		return
	}
	oldID := s.ID
	eff := resolveCommandExecutor(s.e)
	if s.c != nil {
		if s.c.warmPool != nil {
			if s.WarmScopeKey != "" {
				s.c.warmPool.Invalidate(s.ExecutorID, s.WarmScopeKey)
			}
			if oldID != "" {
				s.c.warmPool.InvalidateBySessionID(s.ExecutorID, oldID)
			}
		}
		if s.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.Protocol), "stdio_rpc_v1") {
			s.c.ensureRPCPool().CloseSession(s.ExecutorID, s.WarmScopeKey, oldID)
		}
	}
	if s.ID != "" {
		s.Retired = append(s.Retired, s.ID)
	}
	isCaptureMode := s.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
	if s.Kind == "command" && !isCaptureMode {
		s.ID = issueSessionID(s.IssueID, s.Retired)
	} else {
		s.ID = ""
	}
	s.RanOnce = false
	s.Broken = false
	_ = s.save()
}

func (s *nativeSession) rotateCollidingID() {
	if s == nil || s.RanOnce {
		return
	}
	if s.ID != "" {
		s.Retired = append(s.Retired, s.ID)
	}
	eff := resolveCommandExecutor(s.e)
	isCaptureMode := s.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
	if s.Kind == "command" && !isCaptureMode {
		s.ID = issueSessionID(s.IssueID, s.Retired)
	} else {
		s.ID = ""
	}
	s.Broken = false
	_ = s.save()
}

func replaceEnvironment(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		k, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(k, key) {
			out = append(out, entry)
		}
	}
	return append(out, key+"="+value)
}

// Cleanup only transcripts owned by this issue. Authentication and unrelated
// native sessions remain in the CLI's original home.
func (s *nativeSession) cleanup(ctx context.Context) error {
	allIDs := append(append([]string{}, s.Retired...), s.ID)
	if s.c != nil && s.c.warmPool != nil {
		if s.WarmScopeKey != "" {
			s.c.warmPool.Invalidate(s.ExecutorID, s.WarmScopeKey)
		}
		for _, id := range allIDs {
			if id != "" {
				s.c.warmPool.InvalidateBySessionID(s.ExecutorID, id)
			}
		}
	}
	for _, id := range allIDs {
		if id == "" {
			continue
		}
		if !validSessionID(s.Kind, id) {
			return fmt.Errorf("invalid cleanup session ID")
		}
		switch s.Kind {
		case "command":
			eff := resolveCommandExecutor(s.e)
			if strings.EqualFold(strings.TrimSpace(eff.Protocol), "stdio_rpc_v1") && s.c != nil {
				s.c.ensureRPCPool().CloseSession(s.ExecutorID, s.WarmScopeKey, id)
			}
			if len(eff.CleanupArgs) > 0 {
				command := eff.Command
				if command == "" {
					command = s.Kind
				}
				path, err := resolveExecutable(command)
				if err != nil {
					return fmt.Errorf("command session cleanup pending: %w", err)
				}
				cleanupReplacer := strings.NewReplacer(
					"{session_id}", id,
					"{workspace_dir}", s.workDir(),
					"{issue_id}", s.IssueID,
					"{job_id}", s.JobID,
					"{run_id}", s.RunID,
				)
				cleanupArgs := make([]string, len(eff.CleanupArgs))
				for i, a := range eff.CleanupArgs {
					cleanupArgs[i] = cleanupReplacer.Replace(a)
				}
				cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				cmd := executorCommand(cleanupCtx, path, cleanupArgs...)
				cmd.Dir = s.workDir()
				env := executorEnvironment(s.c.Token)
				if strings.EqualFold(strings.TrimSpace(eff.Preset), "opencode") {
					env = openCodeEnvironment(env)
				}
				for k, v := range s.e.Env {
					env = replaceEnvironment(env, k, cleanupReplacer.Replace(v))
				}
				cmd.Env = env
				var output limitedBuffer
				output.limit = 4096
				cmd.Stdout, cmd.Stderr = &output, &output
				hideExecutor(cmd)
				err = runExecutor(cmd)
				cancel()
				if err != nil {
					if _, ignored := matchesAnyPattern(output.String(), eff.CleanupIgnorePatterns); !ignored {
						return fmt.Errorf("command session cleanup pending: %w", err)
					}
				}
			}
		case "opencode":
			command := s.e.Command
			if command == "" {
				command = "opencode"
			}
			path, err := resolveExecutable(command)
			if err != nil {
				return err
			}
			cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			cmd := executorCommand(cleanupCtx, path, "session", "delete", id)
			cmd.Dir = s.workDir()
			cmd.Env = openCodeEnvironment(executorEnvironment(s.c.Token))
			var output limitedBuffer
			output.limit = 4096
			cmd.Stdout, cmd.Stderr = &output, &output
			hideExecutor(cmd)
			err = runExecutor(cmd)
			cancel()
			// Native deletion reports a missing session with exit 1. Treat that
			// exact ID as already cleaned, including after a partial GC attempt.
			missing := strings.Contains(output.String(), "Session not found: "+id)
			if err != nil && !missing {
				return fmt.Errorf("opencode session cleanup pending")
			}
		case "codex":
			if err := s.removeCodexRollout(id); err != nil {
				return err
			}
		}
		if s.ID == id {
			s.ID = ""
		}
		remaining := []string{}
		for _, retired := range s.Retired {
			if retired != id {
				remaining = append(remaining, retired)
			}
		}
		s.Retired = remaining
		if err := s.save(); err != nil {
			return err
		}
	}
	if (s.Kind == "claude" || (s.Kind == "command" && strings.EqualFold(strings.TrimSpace(resolveCommandExecutor(s.e).Preset), "claude"))) && s.Home != "" && s.Project != "" {
		if err := os.RemoveAll(filepath.Join(s.Home, "projects", s.Project)); err != nil {
			return err
		}
	}
	if s.ws != nil {
		_ = s.ws.Cleanup()
	}
	return os.RemoveAll(s.dir)
}

func (s *nativeSession) removeCodexRollout(id string) error {
	for _, name := range []string{"sessions", "archived_sessions"} {
		root := filepath.Join(s.Home, name)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if os.IsNotExist(walkErr) {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			if !d.Type().IsRegular() || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(d.Name(), "-"+id+".jsonl") {
				return nil
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			line, readErr := bufio.NewReader(io.LimitReader(f, 256<<10)).ReadBytes('\n')
			f.Close()
			if readErr != nil && readErr != io.EOF {
				return readErr
			}
			var meta struct {
				Type    string `json:"type"`
				Payload struct {
					ID  string `json:"id"`
					CWD string `json:"cwd"`
				} `json:"payload"`
			}
			expectedCWD := s.workDir()
			if json.Unmarshal(line, &meta) != nil || meta.Type != "session_meta" || meta.Payload.ID != id || (filepath.Clean(meta.Payload.CWD) != filepath.Clean(expectedCWD) && filepath.Clean(meta.Payload.CWD) != filepath.Join(s.dir, "work")) {
				return fmt.Errorf("refusing to remove an unowned Codex transcript")
			}
			return os.Remove(path)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Called between issues and after execution, including after daemon restart.
func (c *Client) reapSessions(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	cleaner := NewTaskCleaner(c)
	cleaner.ProcessPendingCleanups(ctx)
	_, _ = ReapOrphanedWorkspaces(c.WorkDir, c.activeInstanceIDs(), 24*time.Hour)
	c.reapJobCaches(ctx)
	c.ensureWarmPool().ReapIdle()
	c.ensureRPCPool().ReapIdle()

	entries, err := os.ReadDir(c.sessionRoot())
	if err != nil {
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if !entry.IsDir() || !sessionDirectory.MatchString(entry.Name()) {
			continue
		}
		dir := filepath.Join(c.sessionRoot(), entry.Name())
		data, err := os.ReadFile(filepath.Join(dir, "session.json"))
		var saved nativeSession
		if err != nil || len(data) > 64000 || json.Unmarshal(data, &saved) != nil || !nativeKind(saved.Kind) {
			continue
		}
		var status struct {
			Terminal bool `json:"terminal"`
		}
		if c.call(ctx, "session-status", map[string]string{"job_id": saved.JobID, "issue_id": saved.IssueID}, &status) != nil || !status.Terminal {
			continue
		}
		e, err := c.selectedExecutor(saved.ExecutorID)
		if err != nil || e.Kind != saved.Kind {
			continue
		}
		// Validate home and directory ownership again before any native cleanup.
		home := ""
		if homeKind := nativeSessionHomeKind(e); homeKind != "" {
			home, err = nativeHome(homeKind)
		}
		if err != nil || saved.Home != home || saved.Project != "diagnosis-"+entry.Name() {
			continue
		}
		saved.dir, _ = filepath.Abs(dir)
		saved.c, saved.e = c, e
		if saved.cleanup(ctx) != nil {
			c.logf("[AgentClient] native session cleanup pending for issue %s", saved.IssueID)
		}
	}
}

var sessionDirectory = regexp.MustCompile(`^[a-f0-9]{32}$`)
