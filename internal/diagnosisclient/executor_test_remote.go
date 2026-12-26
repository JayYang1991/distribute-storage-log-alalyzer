package diagnosisclient

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/model"
)

const (
	executorTestDefaultTimeoutSec = 60
	executorTestMinTimeoutSec     = 5
	executorTestMaxTimeoutSec     = 180
	executorTestMaxLiveBytes      = 64 * 1024
	executorTestMaxResponseBytes  = 8 * 1024
	executorTestMaxErrorBytes     = 2 * 1024
	executorTestChunkFlushBytes   = 1024
	executorTestChunkFlushEvery   = 150 * time.Millisecond
)

type executorTestCancelEntry struct {
	cancel   context.CancelFunc
	canceled *atomic.Bool
}

func (c *Client) registerExecutorTestCancel(requestID string, cancel context.CancelFunc, canceled *atomic.Bool) {
	if requestID == "" || cancel == nil {
		return
	}
	c.executorTestMu.Lock()
	if c.executorTestCancels == nil {
		c.executorTestCancels = make(map[string]executorTestCancelEntry)
	}
	c.executorTestCancels[requestID] = executorTestCancelEntry{cancel: cancel, canceled: canceled}
	c.executorTestMu.Unlock()
}

func (c *Client) unregisterExecutorTestCancel(requestID string) {
	if requestID == "" {
		return
	}
	c.executorTestMu.Lock()
	if c.executorTestCancels != nil {
		delete(c.executorTestCancels, requestID)
	}
	c.executorTestMu.Unlock()
}

func (c *Client) cancelExecutorTest(requestID string) bool {
	if requestID == "" {
		return false
	}
	c.executorTestMu.Lock()
	entry, ok := c.executorTestCancels[requestID]
	c.executorTestMu.Unlock()
	if !ok || entry.cancel == nil {
		return false
	}
	if entry.canceled != nil {
		entry.canceled.Store(true)
	}
	c.logf("[AgentClient] received remote cancel for executor test %s", requestID)
	entry.cancel()
	return true
}

func (c *Client) invalidateHealthCache(executorID string) {
	if c == nil || executorID == "" {
		return
	}
	c.healthCacheMu.Lock()
	if c.healthCache != nil {
		delete(c.healthCache, executorID)
	}
	c.healthCacheMu.Unlock()
}

func (c *Client) lookupLocalExecutor(executorID string) *Executor {
	for _, e := range c.localExecutors() {
		if e.ID == executorID {
			cp := e
			return &cp
		}
	}
	return nil
}

func (c *Client) redactExecutorTestText(text string, e *Executor) string {
	if text == "" {
		return ""
	}
	out := text
	replaceSecret := func(secret string) {
		if len(secret) >= 4 {
			out = strings.ReplaceAll(out, secret, "[REDACTED]")
		}
	}
	replaceSecret(c.Token)
	if e != nil {
		replaceSecret(e.Model.APIKey)
		if envName := strings.TrimSpace(e.APIKeyEnv); envName != "" {
			replaceSecret(os.Getenv(envName))
		}
		for k, v := range e.Env {
			if isSensitiveEnvKey(k) {
				replaceSecret(v)
			}
		}
	}
	return out
}

func truncateExecutorTestUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (c *Client) triggerExecutorTestPoll(ctx context.Context) {
	if c == nil || c.Token == "" {
		return
	}
	c.executorTestRequested.Store(true)
	if !c.isPollingExecutorTest.CompareAndSwap(false, true) {
		return
	}
	go func() {
		holding := true
		defer func() {
			if holding {
				c.isPollingExecutorTest.Store(false)
			}
		}()
		for ctx.Err() == nil {
			c.executorTestRequested.Store(false)
			for ctx.Err() == nil {
				var req *model.RuntimeExecutorTestRequest
				if err := c.call(ctx, "executor-test-claim", struct{}{}, &req); err != nil {
					c.logf("[AgentClient] claim executor test failed: %v", err)
					break
				}
				if req == nil || req.RequestID == "" {
					break
				}
				go c.runRemoteExecutorTest(ctx, *req)
			}
			if c.executorTestRequested.Load() {
				continue
			}
			holding = false
			c.isPollingExecutorTest.Store(false)
			if ctx.Err() == nil && c.executorTestRequested.Load() && c.isPollingExecutorTest.CompareAndSwap(false, true) {
				holding = true
				continue
			}
			return
		}
	}()
}

type executorTestChunkUploader struct {
	client    *Client
	requestID string
	executor  *Executor
	onCancel  func()

	mu         sync.Mutex
	buf        strings.Builder
	liveAll    strings.Builder
	totalSent  int
	closed     bool
	stopCh     chan struct{}
	doneCh     chan struct{}
	uploadCtx  context.Context
	cancelSend context.CancelFunc
}

func newExecutorTestChunkUploader(parent context.Context, c *Client, requestID string, e *Executor, onCancel func()) *executorTestChunkUploader {
	uploadCtx, cancelSend := context.WithCancel(parent)
	u := &executorTestChunkUploader{
		client:     c,
		requestID:  requestID,
		executor:   e,
		onCancel:   onCancel,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
		uploadCtx:  uploadCtx,
		cancelSend: cancelSend,
	}
	go u.loop()
	return u
}

func (u *executorTestChunkUploader) loop() {
	defer close(u.doneCh)
	ticker := time.NewTicker(executorTestChunkFlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-u.stopCh:
			u.flushOnce()
			return
		case <-ticker.C:
			u.flushOnce()
		}
	}
}

func (u *executorTestChunkUploader) Append(chunk string) {
	if chunk == "" {
		return
	}
	safe := u.client.redactExecutorTestText(chunk, u.executor)
	var shouldFlush bool
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	remaining := executorTestMaxLiveBytes - u.liveAll.Len()
	if remaining > 0 {
		clipped := truncateExecutorTestUTF8(safe, remaining)
		u.liveAll.WriteString(clipped)
		u.buf.WriteString(clipped)
		shouldFlush = u.buf.Len() >= executorTestChunkFlushBytes
	}
	u.mu.Unlock()
	if shouldFlush {
		u.flushOnce()
	}
}

func (u *executorTestChunkUploader) flushOnce() {
	u.mu.Lock()
	if u.buf.Len() == 0 {
		u.mu.Unlock()
		return
	}
	payload := u.buf.String()
	u.buf.Reset()
	u.totalSent += len(payload)
	u.mu.Unlock()

	sendCtx, cancel := context.WithTimeout(u.uploadCtx, 5*time.Second)
	defer cancel()
	err := u.client.call(sendCtx, "executor-test-chunk", map[string]string{
		"request_id": u.requestID,
		"chunk":      payload,
	}, nil)
	if err != nil {
		var httpErr *clientHTTPError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusConflict || httpErr.StatusCode == http.StatusGone) {
			if u.onCancel != nil {
				u.onCancel()
			}
		}
	}
}

func (u *executorTestChunkUploader) CloseAndSnapshot() string {
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		close(u.stopCh)
	}
	u.mu.Unlock()
	<-u.doneCh
	u.cancelSend()
	u.mu.Lock()
	out := u.liveAll.String()
	u.mu.Unlock()
	return out
}

func (c *Client) runRemoteExecutorTest(parent context.Context, req model.RuntimeExecutorTestRequest) {
	startedAt := time.Now().UTC()
	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = executorTestDefaultTimeoutSec
	}
	if timeoutSec < executorTestMinTimeoutSec {
		timeoutSec = executorTestMinTimeoutSec
	}
	if timeoutSec > executorTestMaxTimeoutSec {
		timeoutSec = executorTestMaxTimeoutSec
	}
	timeout := time.Duration(timeoutSec) * time.Second

	var canceled atomic.Bool
	testCtx, cancel := context.WithTimeout(parent, timeout)
	c.registerExecutorTestCancel(req.RequestID, cancel, &canceled)
	defer func() {
		c.unregisterExecutorTestCancel(req.RequestID)
		cancel()
	}()

	targetExec := c.lookupLocalExecutor(req.ExecutorID)
	c.logf("[AgentClient] starting remote executor test %s (executor=%s, timeout=%ds)", req.RequestID, req.ExecutorID, timeoutSec)

	uploader := newExecutorTestChunkUploader(context.Background(), c, req.RequestID, targetExec, func() {
		canceled.Store(true)
		cancel()
	})

	res, err := c.TestExecutor(testCtx, TestOptions{
		ExecutorID: req.ExecutorID,
		Timeout:    timeout,
		Prompt:     req.Prompt,
		LiveOutput: true,
		AsJSON:     true,
		OnChunk:    uploader.Append,
	})
	liveOutput := uploader.CloseAndSnapshot()
	completedAt := time.Now().UTC()

	report := model.RuntimeExecutorTestResult{
		RequestID:   req.RequestID,
		ExecutorID:  req.ExecutorID,
		Prompt:      c.redactExecutorTestText(strings.TrimSpace(req.Prompt), targetExec),
		LiveOutput:  liveOutput,
		RequestedBy: req.RequestedBy,
		CreatedAt:   req.CreatedAt,
		StartedAt:   startedAt,
		CompletedAt: completedAt,
		DurationMs:  completedAt.Sub(startedAt).Milliseconds(),
	}

	if res != nil {
		report.Kind = res.Kind
		report.Executable = res.Executable
		report.InputMode = res.InputMode
		if len(res.Args) > 0 {
			report.Args = append([]string(nil), res.Args...)
		}
		if res.DurationMs > 0 {
			report.DurationMs = res.DurationMs
		}
		report.Response = truncateExecutorTestUTF8(c.redactExecutorTestText(strings.TrimSpace(res.Response), targetExec), executorTestMaxResponseBytes)
		if len(res.Hints) > 0 {
			hints := make([]string, 0, len(res.Hints))
			for _, h := range res.Hints {
				hints = append(hints, c.redactExecutorTestText(h, targetExec))
			}
			report.Hints = hints
		}
	}

	switch {
	case canceled.Load():
		report.Status = "canceled"
		report.Success = false
		report.Error = "测试已被取消"
	case errors.Is(testCtx.Err(), context.DeadlineExceeded):
		report.Status = "timeout"
		report.Success = false
		if res != nil && res.Error != "" {
			report.Error = truncateExecutorTestUTF8(c.redactExecutorTestText(res.Error, targetExec), executorTestMaxErrorBytes)
		} else {
			report.Error = "执行器测试超时"
		}
	case res != nil && res.Success && err == nil:
		report.Status = "passed"
		report.Success = true
	default:
		report.Status = "failed"
		report.Success = false
		if res != nil && res.Error != "" {
			report.Error = truncateExecutorTestUTF8(c.redactExecutorTestText(res.Error, targetExec), executorTestMaxErrorBytes)
		} else if err != nil {
			report.Error = truncateExecutorTestUTF8(c.redactExecutorTestText(err.Error(), targetExec), executorTestMaxErrorBytes)
		} else {
			report.Error = "执行器测试失败"
		}
	}

	// Refresh health snapshot after probe completes using an independent report context.
	reportCtx, reportCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer reportCancel()
	c.invalidateHealthCache(req.ExecutorID)
	report.Agents = c.Discover(reportCtx)

	if callErr := c.call(reportCtx, "executor-test-report", report, nil); callErr != nil {
		c.logf("[AgentClient] failed to report executor test %s: %v", req.RequestID, callErr)
	}
	c.logf("[AgentClient] finished remote executor test %s: status=%s duration_ms=%d", req.RequestID, report.Status, report.DurationMs)
}
