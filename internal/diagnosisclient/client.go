// Package diagnosisclient runs the portable expert protocol on a remote host.
package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type Client struct {
	ManagerURL      string
	Token           string
	Model           model.AIConfig
	HTTP            *http.Client
	Executors       []Executor
	DefaultExecutor string
	WorkDir         string
	Version         string
	MaxRetries      int
	MaxConcurrency  int
	OnState         func(string)
	Logger          *log.Logger
}

func (c *Client) call(ctx context.Context, op string, body interface{}, out interface{}) error {
	if c.ManagerURL == "" {
		return fmt.Errorf("manager URL is empty")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.ManagerURL, "/")+"/api/diagnosis/client/"+op, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("manager connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("manager %s returned HTTP %d", op, resp.StatusCode)
	}
	if out == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 2<<20))
		return err
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
}

func (c *Client) prepare() error {
	u, err := url.Parse(c.ManagerURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid manager URL")
	}
	if c.Token == "" {
		return fmt.Errorf("runtime token required")
	}
	if err := ValidateExecutors(c.localExecutors()); err != nil {
		return err
	}
	if c.DefaultExecutor != "" {
		if _, err := c.selectedExecutor(c.DefaultExecutor); err != nil {
			return err
		}
	}
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return nil
}

func (c *Client) Validate() error { return c.prepare() }

func (c *Client) Register(ctx context.Context) (model.DiagnosisRuntime, error) {
	var rt model.DiagnosisRuntime
	if err := c.prepare(); err != nil {
		return rt, err
	}
	maxConcurrency := c.MaxConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	payload := map[string]interface{}{
		"platform":       runtime.GOOS + "/" + runtime.GOARCH,
		"client_version": c.Version,
		"agents":         c.Discover(ctx),
		"host_capability": &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
			HostNative:       true,
			OS:               runtime.GOOS,
			Arch:             runtime.GOARCH,
			CanCleanup:       true,
			MaxConcurrency:   maxConcurrency,
		},
	}
	err := c.call(ctx, "register", payload, &rt)
	return rt, err
}

func (c *Client) state(value string) {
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
	if err := c.prepare(); err != nil {
		return err
	}
	lastRegistration := time.Time{}
	var lastLoggedApproved *bool
	var lastWaitErrStr string
	var lastWaitLogTime time.Time
	delay := 3 * time.Second

	maxSlots := c.MaxConcurrency
	if maxSlots <= 0 {
		maxSlots = 4
	}
	sem := make(chan struct{}, maxSlots)
	cleaner := NewTaskCleaner(c)

	for ctx.Err() == nil {
		if time.Since(lastRegistration) > 30*time.Second {
			rt, err := c.Register(ctx)
			if err != nil {
				c.state("disconnected")
				c.logf("[AgentClient] registration unavailable; retrying")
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
			delay = 3 * time.Second
			c.state("registered")
			if lastLoggedApproved == nil {
				c.logf("[AgentClient] registered %s; approved=%t", rt.ID, rt.Approved)
				curr := rt.Approved
				lastLoggedApproved = &curr
			} else if *lastLoggedApproved != rt.Approved {
				c.logf("[AgentClient] runtime %s status updated; approved=%t", rt.ID, rt.Approved)
				*lastLoggedApproved = rt.Approved
			}
			c.reapSessions(ctx)
			cleaner.ProcessPendingCleanups(ctx)
		}

		select {
		case sem <- struct{}{}:
			var task *diagnosis.Task
			err := c.call(ctx, "claim", struct{}{}, &task)
			if err == nil && task != nil {
				c.state("executing")
				go func(t diagnosis.Task) {
					defer func() {
						<-sem
					}()
					c.execute(ctx, t)
				}(*task)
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

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

func (c *Client) execute(parent context.Context, t diagnosis.Task) {
	defer c.reapSessions(parent)
	ctx, cancel := context.WithDeadline(parent, t.Run.Deadline)
	defer cancel()
	c.logf("[AgentClient] issue %s run %s", t.Issue.ID, t.Run.ID)

	// Allocate isolated task workspace for this execution instance
	ws, wsErr := NewTaskWorkspace(c.WorkDir, t.Run.RuntimeID, t.JobID, t.Issue.ID, t.Run.ID)
	if wsErr != nil {
		c.logf("[AgentClient] failed allocating task workspace: %v", wsErr)
		_ = c.call(ctx, "fail", map[string]interface{}{
			"job_id":   t.JobID,
			"issue_id": t.Issue.ID,
			"run_id":   t.Run.ID,
			"error":    fmt.Sprintf("workspace allocation failed: %v", wsErr),
		}, nil)
		return
	}

	cleaner := NewTaskCleaner(c)
	procRuntime := NewDefaultHostProcessRuntime()
	broker := NewTaskBroker(c, ws)

	executor, selectErr := c.selectedExecutor(t.Agent.ExecutorID)
	var session *nativeSession
	if selectErr == nil && nativeKind(executor.Kind) {
		session, selectErr = c.runSession(t, executor, ws)
	}

	// Guarantee workspace cleanup and host process termination on all exit branches
	defer func() {
		if session != nil {
			_ = session.cleanup(context.Background())
		}
		var activeCmd *exec.Cmd
		if session != nil {
			activeCmd = session.activeCmd
		}
		_ = cleaner.CleanupInstance(context.Background(), ws, procRuntime, activeCmd)
	}()

	var mu sync.Mutex
	revision := t.Issue.MemoryRevision
	checkpoint := func(memory, phase string, logChunk ...string) error {
		mu.Lock()
		defer mu.Unlock()
		payload := map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "memory": memory, "phase": phase}
		if len(logChunk) > 0 && logChunk[0] != "" {
			payload["log_chunk"] = logChunk[0]
		}
		err := c.call(ctx, "heartbeat", payload, nil)
		if err == nil && memory != "" {
			revision++
		}
		return err
	}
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
	llm := ai.NewClient(executor.Model)
	var usage model.DiagnosisUsage
	singleComplete := func(ctx context.Context, system, prompt string) (string, error) {
		if selectErr != nil {
			return "", selectErr
		}
		if executor.Kind != "api" {
			if session != nil {
				return session.complete(ctx, system, prompt)
			}
			return c.commandComplete(ctx, executor, system, prompt)
		}
		var b strings.Builder
		lastFlush := time.Now()
		var pendingChunk strings.Builder
		outcome, err := llm.StreamChatWithOutcome(ctx, prompt, ai.AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
			if b.Len()+len(chunk) > 64000 {
				return fmt.Errorf("model output exceeds budget")
			}
			b.WriteString(chunk)
			pendingChunk.WriteString(chunk)
			if time.Since(lastFlush) >= 1*time.Second || pendingChunk.Len() >= 2048 {
				toSend := pendingChunk.String()
				pendingChunk.Reset()
				lastFlush = time.Now()
				_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "log_chunk": toSend}, nil)
			}
			return nil
		}, ai.StreamOptions{MaxTokens: 2048})
		if pendingChunk.Len() > 0 {
			_ = c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "log_chunk": pendingChunk.String()}, nil)
		}
		if outcome != nil {
			u := outcome.Usage
			usage.PromptTokens += u.PromptTokens
			usage.CompletionTokens += u.CompletionTokens
			usage.TotalTokens += u.TotalTokens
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
		for attempt := 1; attempt <= maxRetries; attempt++ {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			ans, err := singleComplete(ctx, system, prompt)
			if err == nil {
				return ans, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if attempt < maxRetries {
				backoff := time.Duration(attempt*2) * time.Second
				execID := executor.ID
				if execID == "" {
					execID = executor.Kind
				}
				c.logf("[AgentClient] agent executable %q call failed (attempt %d/%d): %v; retrying in %v...", execID, attempt, maxRetries, err, backoff)
				if session != nil {
					if !session.RanOnce && isSessionCollisionError(err) {
						session.rotateCollidingID()
					} else {
						session.resetAfterFailure()
					}
				}
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(backoff):
				}
			}
		}
		return "", lastErr
	}
	tool := func(ctx context.Context, req diagnosis.ToolRequest) (json.RawMessage, error) {
		reqBytes, _ := json.Marshal(req)
		switch req.Name {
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
			var args struct {
				MaterializationID string `json:"materialization_id"`
				StartLine         int64  `json:"start_line"`
				EndLine           int64  `json:"end_line"`
				Excerpt           string `json:"excerpt"`
				Statement         string `json:"statement"`
			}
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid register_local_evidence arguments: %w", err)
			}
			ev, err := broker.RegisterLocalEvidence(ctx, args.MaterializationID, args.StartLine, args.EndLine, args.Excerpt, args.Statement)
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
				SourceMaterialization []string `json:"source_materializations"`
				Script                string   `json:"script"`
			}
			if err := json.Unmarshal(reqBytes, &args); err != nil {
				return nil, fmt.Errorf("invalid submit_analysis_artifact arguments: %w", err)
			}
			art, err := broker.SubmitAnalysisArtifact(ctx, args.Filename, args.FileType, args.SourceMaterialization, args.Script)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]interface{}{
				"artifact_id": art.ID,
				"artifact":    art,
				"status":      "finalized",
			})
		default:
			var out json.RawMessage
			err := c.call(ctx, "tool", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &out)
			return out, err
		}
	}
	execute := diagnosis.Execute
	if session != nil {
		execute = diagnosis.ExecuteSession
	}
	result, err := execute(ctx, t, complete, tool, checkpoint)
	mu.Lock()
	if err == nil {
		err = c.call(ctx, "complete", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "result": result, "usage": usage}, nil)
	}
	mu.Unlock()
	if err != nil {
		c.logf("[AgentClient] run %s failed: %v", t.Run.ID, err)
		failMsg := err.Error()
		if c.Token != "" {
			failMsg = strings.ReplaceAll(failMsg, c.Token, "[REDACTED]")
		}
		if len(failMsg) > 300 {
			failMsg = failMsg[:300] + "..."
		}
		_ = c.call(ctx, "fail", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "error": fmt.Sprintf("执行失败: %s", failMsg)}, nil)
	}
}

func isSessionCollisionError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return (strings.Contains(msg, "session") || strings.Contains(msg, "session id") || strings.Contains(msg, "thread")) &&
		(strings.Contains(msg, "already in use") || strings.Contains(msg, "already exists") || strings.Contains(msg, "conflict"))
}
