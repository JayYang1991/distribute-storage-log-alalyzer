package diagnosisclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
)

const (
	defaultRPCPoolIdleTTL  = 45 * time.Minute
	defaultRPCCancelGrace  = 1500 * time.Millisecond
	defaultRPCMaxLineBytes = 4 << 20
	defaultRPCPoolMaxSize  = 32
)

type rpcProcess struct {
	key              string
	executorID       string
	configHash       string
	cmd              *exec.Cmd
	stdin            io.WriteCloser
	stdout           *bufio.Reader
	stderrTail       *ringBufferWriter
	cancelProc       context.CancelCauseFunc
	lastUsedUnixNano atomic.Int64
	inFlight         atomic.Int32
	ioMu             sync.Mutex // guards stdin writes/close and closed state
	mu               sync.Mutex // serializes turns on a single persistent process
	dead             atomic.Bool
	closed           bool
	waitOnce         sync.Once
	waitDone         chan struct{}
}

func (p *rpcProcess) touch(t time.Time) {
	if p != nil {
		p.lastUsedUnixNano.Store(t.UnixNano())
	}
}

func (p *rpcProcess) waitCmd() {
	if p == nil || p.cmd == nil {
		return
	}
	p.waitOnce.Do(func() {
		defer close(p.waitDone)
		_ = waitExecutor(p.cmd)
	})
	<-p.waitDone
}

func (p *rpcProcess) writeFrame(frame rpcRequestFrame) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	if p.closed || p.stdin == nil {
		return errors.New("rpc stdin closed")
	}
	_, err = p.stdin.Write(raw)
	return err
}

func (p *rpcProcess) closeStdin() {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	if !p.closed {
		p.closed = true
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
	}
}

func (p *rpcProcess) kill() {
	if p == nil {
		return
	}
	p.dead.Store(true)
	p.closeStdin()
	if p.cancelProc != nil {
		p.cancelProc(errors.New("rpc process terminated"))
	}
	p.waitCmd()
}

func (p *rpcProcess) closeGraceful(sessionID string) {
	if p == nil {
		return
	}
	if !p.dead.Load() {
		_ = p.writeFrame(rpcRequestFrame{Type: "session.close", SessionID: sessionID})
		p.closeStdin()
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.waitCmd()
		}()
		select {
		case <-done:
			p.dead.Store(true)
			if p.cancelProc != nil {
				p.cancelProc(nil)
			}
			return
		case <-time.After(1 * time.Second):
		}
	}
	p.kill()
}

// PersistentRPCPool manages long-lived stdio_rpc_v1 subprocesses keyed by
// (executorID, scopeKey, configHash) to eliminate per-turn cold starts.
type PersistentRPCPool struct {
	mu      sync.Mutex
	procs   map[string]*rpcProcess
	idleTTL time.Duration
	maxSize int
	seq     atomic.Int64
	now     func() time.Time
}

func NewPersistentRPCPool(idleTTL time.Duration) *PersistentRPCPool {
	return NewPersistentRPCPoolWithLimit(idleTTL, defaultRPCPoolMaxSize)
}

func NewPersistentRPCPoolWithLimit(idleTTL time.Duration, maxSize int) *PersistentRPCPool {
	if idleTTL <= 0 {
		idleTTL = defaultRPCPoolIdleTTL
	}
	if maxSize <= 0 {
		maxSize = defaultRPCPoolMaxSize
	}
	return &PersistentRPCPool{
		procs:   make(map[string]*rpcProcess),
		idleTTL: idleTTL,
		maxSize: maxSize,
		now:     time.Now,
	}
}

func (p *PersistentRPCPool) nowTime() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

func rpcPoolKey(executorID, scopeKey, configHash string) string {
	return executorID + "\x00" + scopeKey + "\x00" + configHash
}

func (c *Client) ensureRPCPool() *PersistentRPCPool {
	c.rpcPoolMu.Lock()
	defer c.rpcPoolMu.Unlock()
	if c.rpcPool == nil {
		maxSize := c.MaxConcurrency * 2
		if maxSize < 16 {
			maxSize = 16
		}
		if maxSize > 128 {
			maxSize = 128
		}
		c.rpcPool = NewPersistentRPCPoolWithLimit(c.effectiveSessionIdleTTL(), maxSize)
	}
	return c.rpcPool
}

// CloseRPCPool terminates all live persistent stdio_rpc_v1 subprocesses owned by Client.
func (c *Client) CloseRPCPool() {
	c.rpcPoolMu.Lock()
	pool := c.rpcPool
	c.rpcPoolMu.Unlock()
	if pool != nil {
		pool.CloseAll()
	}
}

func (p *PersistentRPCPool) CloseAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	list := make([]*rpcProcess, 0, len(p.procs))
	for k, proc := range p.procs {
		list = append(list, proc)
		delete(p.procs, k)
	}
	p.mu.Unlock()
	for _, proc := range list {
		proc.kill()
	}
}

func (p *PersistentRPCPool) ReapIdle() int {
	if p == nil {
		return 0
	}
	now := p.nowTime()
	var stale []*rpcProcess
	p.mu.Lock()
	for k, proc := range p.procs {
		if proc.inFlight.Load() > 0 {
			continue
		}
		lastUsed := time.Unix(0, proc.lastUsedUnixNano.Load())
		if proc.dead.Load() || (p.idleTTL > 0 && now.Sub(lastUsed) >= p.idleTTL) {
			stale = append(stale, proc)
			delete(p.procs, k)
		}
	}
	p.mu.Unlock()
	for _, proc := range stale {
		proc.kill()
	}
	return len(stale)
}

func (p *PersistentRPCPool) CloseSession(executorID, scopeKey, sessionID string) {
	if p == nil || executorID == "" || scopeKey == "" {
		return
	}
	prefix := executorID + "\x00" + scopeKey + "\x00"
	var matched []*rpcProcess
	p.mu.Lock()
	for k, proc := range p.procs {
		if strings.HasPrefix(k, prefix) {
			matched = append(matched, proc)
			delete(p.procs, k)
		}
	}
	p.mu.Unlock()
	for _, proc := range matched {
		proc.closeGraceful(sessionID)
	}
}

func (p *PersistentRPCPool) remove(key string, target *rpcProcess) {
	p.mu.Lock()
	if cur, ok := p.procs[key]; ok && cur == target {
		delete(p.procs, key)
	}
	p.mu.Unlock()
}

func (p *PersistentRPCPool) getOrSpawn(key, executorID, configHash string, spawn func() (*rpcProcess, error)) (*rpcProcess, error) {
	p.mu.Lock()
	if existing, ok := p.procs[key]; ok && !existing.dead.Load() {
		existing.touch(p.nowTime())
		p.mu.Unlock()
		return existing, nil
	}
	delete(p.procs, key)
	p.mu.Unlock()

	proc, err := spawn()
	if err != nil {
		return nil, err
	}
	proc.key = key
	proc.executorID = executorID
	proc.configHash = configHash
	proc.touch(p.nowTime())

	var evicted []*rpcProcess
	p.mu.Lock()
	if existing, ok := p.procs[key]; ok && !existing.dead.Load() {
		p.mu.Unlock()
		proc.kill()
		return existing, nil
	}
	if p.maxSize > 0 {
		for len(p.procs) >= p.maxSize {
			var oldestKey string
			var oldestProc *rpcProcess
			var oldestNano int64
			for k, candidate := range p.procs {
				if candidate.inFlight.Load() > 0 {
					continue
				}
				ts := candidate.lastUsedUnixNano.Load()
				if oldestProc == nil || ts < oldestNano {
					oldestKey = k
					oldestProc = candidate
					oldestNano = ts
				}
			}
			if oldestProc == nil {
				break
			}
			delete(p.procs, oldestKey)
			evicted = append(evicted, oldestProc)
		}
	}
	p.procs[key] = proc
	p.mu.Unlock()
	for _, old := range evicted {
		old.closeGraceful("")
	}
	return proc, nil
}

func (c *Client) executeRPCTurn(
	ctx context.Context,
	eff Executor,
	rawPath string,
	args []string,
	env []string,
	dir string,
	session *nativeSession,
	req rpcRequestFrame,
	reporter *streamingReporter,
	onAction func(string),
	onChunk ai.StreamCallback,
) (commandExecResult, error) {
	scopeKey := dir
	if session != nil {
		if session.WarmScopeKey != "" {
			scopeKey = session.WarmScopeKey
		} else if session.IssueID != "" {
			scopeKey = session.IssueID
		}
	}
	cfgHash := executorConfigHash(eff)
	pool := c.ensureRPCPool()
	key := rpcPoolKey(eff.ID, scopeKey, cfgHash)

	spawn := func() (*rpcProcess, error) {
		procCtx, cancelProc := context.WithCancelCause(context.Background())
		var ws *TaskWorkspace
		if meta := getTaskMeta(ctx); meta != nil {
			ws = meta.Workspace
		}
		execPath, execArgs, sbErr := wrapCommandWithSandbox(eff.SandboxMode, ws, dir, rawPath, args)
		if sbErr != nil {
			cancelProc(sbErr)
			return nil, sbErr
		}
		cmd := executorCommand(procCtx, execPath, execArgs...)
		cmd.Dir = dir
		cmd.Env = env
		hideExecutor(cmd)
		stdinPipe, err := cmd.StdinPipe()
		if err != nil {
			cancelProc(err)
			return nil, err
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdinPipe.Close()
			cancelProc(err)
			return nil, err
		}
		stderrTail := newRingBufferWriter(64 << 10)
		cmd.Stderr = stderrTail
		if err := startExecutor(cmd); err != nil {
			_ = stdinPipe.Close()
			cancelProc(err)
			return nil, err
		}
		return &rpcProcess{
			cmd:        cmd,
			stdin:      stdinPipe,
			stdout:     bufio.NewReaderSize(stdoutPipe, 64<<10),
			stderrTail: stderrTail,
			cancelProc: cancelProc,
			waitDone:   make(chan struct{}),
		}, nil
	}

	proc, err := pool.getOrSpawn(key, eff.ID, cfgHash, spawn)
	if err != nil {
		return commandExecResult{}, err
	}

	proc.inFlight.Add(1)
	defer proc.inFlight.Add(-1)
	proc.mu.Lock()
	defer proc.mu.Unlock()
	if proc.dead.Load() {
		pool.remove(key, proc)
		return commandExecResult{}, fmt.Errorf("rpc executor process already terminated")
	}

	turnID := fmt.Sprintf("turn-%d", pool.seq.Add(1))
	req.Type = "turn.run"
	req.ID = turnID
	if err := proc.writeFrame(req); err != nil {
		pool.remove(key, proc)
		proc.kill()
		return commandExecResult{}, fmt.Errorf("rpc write turn.run failed: %w", err)
	}

	// Cancel goroutine: sends turn.cancel on ctx.Done() and force-kills after grace period.
	doneReading := make(chan struct{})
	cancelDone := make(chan struct{})
	var cancelOnce sync.Once
	go func() {
		defer close(cancelDone)
		select {
		case <-doneReading:
			return
		case <-ctx.Done():
			cancelOnce.Do(func() {
				_ = proc.writeFrame(rpcRequestFrame{Type: "turn.cancel", ID: turnID, SessionID: req.SessionID})
			})
			timer := time.NewTimer(defaultRPCCancelGrace)
			defer timer.Stop()
			select {
			case <-doneReading:
				return
			case <-timer.C:
				pool.remove(key, proc)
				proc.kill()
			}
		}
	}()
	finishReading := func() {
		close(doneReading)
		<-cancelDone
	}

	var res commandExecResult
	var streamErr error
	for {
		line, readErr := readBoundedLine(proc.stdout, defaultRPCMaxLineBytes)
		if readErr != nil {
			finishReading()
			pool.remove(key, proc)
			errTail := strings.TrimSpace(sanitizeTerminalText(proc.stderrTail.Bytes()))
			proc.kill()
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if errTail != "" {
				return res, fmt.Errorf("rpc executor stream closed unexpectedly (%v): %s", readErr, truncateUTF8(errTail, 400))
			}
			return res, fmt.Errorf("rpc executor stream closed unexpectedly: %w", readErr)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var frame rpcResponseFrame
		if json.Unmarshal([]byte(trimmed), &frame) != nil {
			continue
		}
		if frame.ID != "" && frame.ID != turnID {
			continue
		}
		if frame.SessionID != "" {
			res.SessionID = strings.TrimSpace(frame.SessionID)
		}
		switch frame.Type {
		case "trace":
			summary := frame.Summary
			if summary == "" {
				summary = frame.Text
			}
			if summary != "" && reporter != nil {
				reporter.Append(fmt.Sprintf("[TRACE][rpc] %s\n", truncateTraceText(summary, maxTraceLineLen)))
			}
			if frame.Action != "" && onAction != nil {
				onAction(frame.Action)
			}
		case "delta":
			if frame.Text != "" {
				res.Streamed = true
				if onChunk != nil && streamErr == nil {
					if cErr := onChunk(frame.Text); cErr != nil {
						streamErr = cErr
					}
				}
			}
		case "usage":
			if frame.Usage != nil {
				res.UsageReported = true
				res.Usage.PromptTokens = frame.Usage.InputTokens
				res.Usage.CompletionTokens = frame.Usage.OutputTokens
				res.Usage.PromptCacheHitTokens = frame.Usage.CacheReadInputTokens
				if frame.Usage.TotalTokens > 0 {
					res.Usage.TotalTokens = frame.Usage.TotalTokens
				} else {
					res.Usage.TotalTokens = frame.Usage.InputTokens + frame.Usage.OutputTokens
				}
				if frame.Usage.HasCost || frame.Usage.CostUSD > 0 {
					res.CostReported = true
					res.CostUSD = frame.Usage.CostUSD
				}
			}
		case "result":
			finishReading()
			proc.touch(pool.nowTime())
			res.Text = frame.Text
			if frame.Usage != nil {
				res.UsageReported = true
				res.Usage.PromptTokens = frame.Usage.InputTokens
				res.Usage.CompletionTokens = frame.Usage.OutputTokens
				res.Usage.PromptCacheHitTokens = frame.Usage.CacheReadInputTokens
				if frame.Usage.TotalTokens > 0 {
					res.Usage.TotalTokens = frame.Usage.TotalTokens
				} else {
					res.Usage.TotalTokens = frame.Usage.InputTokens + frame.Usage.OutputTokens
				}
				if frame.Usage.HasCost || frame.Usage.CostUSD > 0 {
					res.CostReported = true
					res.CostUSD = frame.Usage.CostUSD
				}
			}
			if streamErr != nil {
				return res, streamErr
			}
			if session != nil && res.SessionID != "" {
				if captureErr := session.captureWithHint(nil, res.SessionID); captureErr != nil {
					return res, captureErr
				}
			}
			return res, nil
		case "error":
			finishReading()
			proc.touch(pool.nowTime())
			code, msg, retryable := formatRPCError(frame.Error)
			if code == "context_exceeded" {
				return res, fmt.Errorf("%w: %s", ai.ErrModelContextExceeded, msg)
			}
			if !retryable {
				return res, errRPCNonRetryable{code: code, message: msg}
			}
			if code != "" {
				return res, fmt.Errorf("rpc executor error (%s): %s", code, msg)
			}
			return res, fmt.Errorf("rpc executor error: %s", msg)
		}
	}
}

func readBoundedLine(r *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if err == nil {
			if len(buf)+len(chunk) > limit {
				return "", errors.New("rpc frame exceeded line limit")
			}
			buf = append(buf, chunk...)
			return string(buf), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(chunk) > limit {
				return "", errors.New("rpc frame exceeded line limit")
			}
			buf = append(buf, chunk...)
			continue
		}
		if len(buf) > 0 || len(chunk) > 0 {
			buf = append(buf, chunk...)
			if len(buf) > limit {
				return "", errors.New("rpc frame exceeded line limit")
			}
			if errors.Is(err, io.EOF) {
				return string(buf), nil
			}
		}
		return "", err
	}
}
