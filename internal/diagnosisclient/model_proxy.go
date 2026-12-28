package diagnosisclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type modelProxyContextKey struct{}

func (c *Client) executeModelProxy(parent context.Context, task diagnosis.Task) {
	budget := 10 * time.Minute
	if !task.Run.Deadline.IsZero() {
		if !task.Run.StartedAt.IsZero() {
			diff := task.Run.Deadline.Sub(task.Run.StartedAt)
			if diff > 0 {
				budget = diff
			}
		} else {
			rem := time.Until(task.Run.Deadline)
			if rem > 0 {
				budget = rem
			}
		}
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	c.registerRunCancel(task.Run.ID, cancel)
	defer c.unregisterRunCancel(task.Run.ID)
	// Defer fallback model-status polling for 5s; short API calls rely on instant
	// control-stream run.cancel signals instead of hammering Manager every 2s.
	go func() {
		deferTimer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			deferTimer.Stop()
			return
		case <-deferTimer.C:
		}
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		failures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var state struct {
					Active bool `json:"active"`
				}
				probe, stop := context.WithTimeout(ctx, 5*time.Second)
				err := c.call(probe, "model-status", map[string]string{"request_id": task.Run.ID}, &state)
				stop()
				if err != nil {
					failures++
				} else {
					failures = 0
				}
				if (err == nil && !state.Active) || failures >= 3 {
					cancel()
					return
				}
			}
		}
	}()
	c.trackTaskStart(&ActiveTask{RunID: task.Run.ID, JobID: task.JobID, IssueTitle: "AI 模型代理请求", ExecutorID: task.Agent.ExecutorID, StartedAt: time.Now().UTC(), Phase: "reasoning", CurrentAction: "执行模型代理请求"})
	defer c.trackTaskEnd(task.Run.ID)
	targetDesc := "local executor: " + task.Agent.ExecutorID
	if task.ModelRequest != nil && task.ModelRequest.Target != nil {
		targetDesc = fmt.Sprintf("target=%s, model=%s", task.ModelRequest.Target.BaseURL, task.ModelRequest.Target.Model)
	}
	startedAt := time.Now()
	var firstChunkAt time.Time
	c.logf("[ModelProxy] 开始执行模型代理任务 (id: %s, %s)", task.Run.ID, targetDesc)

	var streamSender *modelStreamSender
	var onChunk ai.StreamCallback
	if task.ModelRequest != nil && task.ModelRequest.Stream {
		streamSender = newModelStreamSender(ctx, c, task.Run.ID)
		onChunk = func(chunk string) error {
			if firstChunkAt.IsZero() && chunk != "" {
				firstChunkAt = time.Now()
			}
			return streamSender.Add(chunk)
		}
	}
	answer, usage, err := c.completeModelProxyStream(ctx, task, onChunk)
	errDetail := ""
	if err != nil {
		errDetail = err.Error()
		if len(errDetail) > 2000 {
			errDetail = errDetail[:2000]
		}
	}
	firstChunkMs := int64(-1)
	if !firstChunkAt.IsZero() {
		firstChunkMs = firstChunkAt.Sub(startedAt).Milliseconds()
	}

	if streamSender != nil {
		unsupported, streamErr := streamSender.Finish(usage, errDetail)
		if !unsupported {
			if streamErr != nil && err == nil {
				err = streamErr
			}
			if err != nil {
				c.logf("[ModelProxy] 任务 %s 执行失败 (via=stream, first_chunk_ms=%d, total_ms=%d): %v", task.Run.ID, firstChunkMs, time.Since(startedAt).Milliseconds(), err)
			} else {
				c.logf("[ModelProxy] 任务 %s 执行完成 (via=stream, first_chunk_ms=%d, total_ms=%d)", task.Run.ID, firstChunkMs, time.Since(startedAt).Milliseconds())
			}
			if streamErr == nil {
				return
			}
			// If the single-stream request failed with a transport/server error,
			// do not retry silently on a possibly partially-accepted stream.
			return
		}
		// Older Manager without model-stream endpoint: replay via model-chunk + model-complete.
		c.logf("[ModelProxy] Manager 不支持 model-stream，回退到 model-chunk 协议 (id: %s)", task.Run.ID)
		relay := newModelChunkRelay(ctx, c, task.Run.ID)
		if answer != "" {
			if addErr := relay.Add(answer); addErr != nil && err == nil {
				err = addErr
			}
		}
		if relayErr := relay.Finish(); relayErr != nil && err == nil {
			err = relayErr
		}
		body := map[string]interface{}{"request_id": task.Run.ID, "text": "", "usage": usage, "final_sequence": relay.sequence}
		if err != nil {
			detail := err.Error()
			if len(detail) > 2000 {
				detail = detail[:2000]
			}
			body["error"] = detail
			c.logf("[ModelProxy] 任务 %s 执行失败 (via=chunk, first_chunk_ms=%d, total_ms=%d): %v", task.Run.ID, firstChunkMs, time.Since(startedAt).Milliseconds(), err)
		} else {
			c.logf("[ModelProxy] 任务 %s 执行完成 (via=chunk, first_chunk_ms=%d, total_ms=%d)", task.Run.ID, firstChunkMs, time.Since(startedAt).Milliseconds())
		}
		submit, stop := context.WithTimeout(parent, 10*time.Second)
		defer stop()
		if callErr := c.retryModelProxyCall(submit, "model-complete", body); callErr != nil {
			c.logf("[ModelProxy] result submission failed: %v", callErr)
		}
		return
	}

	body := map[string]interface{}{"request_id": task.Run.ID, "text": answer, "usage": usage}
	if err != nil {
		c.logf("[ModelProxy] 任务 %s 执行失败 (via=complete, total_ms=%d): %v", task.Run.ID, time.Since(startedAt).Milliseconds(), err)
		body["text"] = ""
		body["error"] = errDetail
	} else {
		c.logf("[ModelProxy] 任务 %s 执行完成，正在回传结果 (via=complete, total_ms=%d)", task.Run.ID, time.Since(startedAt).Milliseconds())
	}
	// Submit failures even when the execution deadline has just expired.
	submit, stop := context.WithTimeout(parent, 10*time.Second)
	defer stop()
	if err := c.retryModelProxyCall(submit, "model-complete", body); err != nil {
		c.logf("[ModelProxy] result submission failed: %v", err)
	}
}

func (c *Client) completeModelProxy(ctx context.Context, task diagnosis.Task) (string, ai.TokenUsage, error) {
	return c.completeModelProxyStream(ctx, task, nil)
}

func (c *Client) completeModelProxyStream(ctx context.Context, task diagnosis.Task, onChunk ai.StreamCallback) (string, ai.TokenUsage, error) {
	request := task.ModelRequest
	if request == nil || len(request.System)+len(request.Prompt) > 2<<20 {
		return "", ai.TokenUsage{}, errors.New("invalid model proxy request")
	}
	executor, err := c.selectedExecutor(task.Agent.ExecutorID)
	if err != nil {
		return "", ai.TokenUsage{}, err
	}
	if request.Target != nil && executor.Kind != "api" {
		return "", ai.TokenUsage{}, errors.New("API forwarding targets cannot be sent to command executors")
	}
	if executor.Kind != "api" {
		if executor.Model.ContextWindow > 0 || ai.NewClient(executor.Model).CheckContext(ctx, request.System, request.Prompt, request.MaxTokens) != nil {
			if err := ai.NewClient(executor.Model).CheckContext(ctx, request.System, request.Prompt, request.MaxTokens); err != nil {
				return "", ai.TokenUsage{}, err
			}
		}
		workDir := c.WorkDir
		if workDir != "" {
			_ = os.MkdirAll(workDir, 0700)
		}
		dir, mkErr := os.MkdirTemp(workDir, "diagnosis-exec-")
		if mkErr != nil {
			return "", ai.TokenUsage{}, mkErr
		}
		defer os.RemoveAll(dir)
		var streamedBytes int
		var streamed bool
		var guardedOnChunk ai.StreamCallback
		if onChunk != nil {
			guardedOnChunk = func(chunk string) error {
				if streamedBytes+len(chunk) > model.MaxExecutionModelOutputBytes {
					return errors.New("model proxy output exceeds limit")
				}
				streamedBytes += len(chunk)
				streamed = true
				return onChunk(chunk)
			}
		}
		// Fresh isolated working directory; for IM MCP sessions attach only the ephemeral platform MCP server.
		execCopy := executor
		proxyCtx := context.WithValue(ctx, modelProxyContextKey{}, true)
		if len(request.ExtraEnv) > 0 {
			clonedEnv := make(map[string]string, len(executor.Env)+len(request.ExtraEnv))
			for k, v := range executor.Env {
				clonedEnv[k] = v
			}
			for k, v := range request.ExtraEnv {
				if strings.TrimSpace(k) != "" {
					clonedEnv[k] = v
				}
			}
			if mcpToken := strings.TrimSpace(clonedEnv["DLA_MCP_TOKEN"]); mcpToken != "" {
				mcpURL := resolveModelProxyMCPURL(clonedEnv["DLA_MCP_URL"], c.ManagerURL)
				if mcpURL != "" {
					clonedEnv["DLA_MCP_URL"] = mcpURL
					imMCPServers := []model.AgentMCPServer{{
						Name:      "dist-log-analyzer",
						Transport: "http",
						URL:       mcpURL,
						Headers: map[string]string{
							"Authorization": "Bearer " + mcpToken,
						},
					}}
					mcpFile, activeMCP, mcpErr := MaterializeTaskMCPConfig(&TaskWorkspace{RootDir: dir, WorkspaceDir: dir}, imMCPServers)
					if mcpErr != nil {
						return "", ai.TokenUsage{}, fmt.Errorf("failed to materialize IM MCP config: %w", mcpErr)
					}
					proxyCtx = WithTaskMeta(proxyCtx, TaskMeta{
						MCPConfigFile: mcpFile,
						MCPServers:    activeMCP,
					})
				}
			}
			execCopy.Env = clonedEnv
		}
		res, err := c.commandCompleteDetailedIn(proxyCtx, execCopy, request.System, request.Prompt, dir, nil, guardedOnChunk)
		if len(res.Text) > model.MaxExecutionModelOutputBytes {
			return "", res.Usage, errors.New("model proxy output exceeds limit")
		}
		if err == nil && onChunk != nil && !streamed && res.Text != "" {
			if chunkErr := guardedOnChunk(res.Text); chunkErr != nil {
				return "", res.Usage, chunkErr
			}
		}
		return res.Text, res.Usage, err
	}
	if request.Target == nil && executor.ForwardOnly {
		return "", ai.TokenUsage{}, errors.New("forward-only executor requires an API forwarding target")
	}
	if request.Target == nil && executor.Model.UsesExecutionProxy() {
		return "", ai.TokenUsage{}, errors.New("recursive execution client proxy is not supported")
	}
	cfg := executor.Model
	if request.Target != nil {
		if err := request.Target.Validate(); err != nil {
			return "", ai.TokenUsage{}, err
		}
		cfg = request.Target.Config()
	}
	client := ai.NewClient(cfg)
	if request.Target != nil {
		client = ai.NewAPIForwardClient(cfg)
	}
	var answer strings.Builder
	out, err := client.StreamChatWithOutcome(ctx, request.Prompt, ai.AssemblyResult{SystemPrompt: request.System}, func(chunk string) error {
		if answer.Len()+len(chunk) > model.MaxExecutionModelOutputBytes {
			return errors.New("model proxy output exceeds limit")
		}
		answer.WriteString(chunk)
		if onChunk != nil {
			return onChunk(chunk)
		}
		return nil
	}, ai.StreamOptions{MaxTokens: request.MaxTokens, Temperature: cfg.GetEffectiveTemperature()})
	usage := ai.TokenUsage{}
	if out != nil {
		usage = out.Usage
	}
	if err == nil && strings.TrimSpace(answer.String()) == "" {
		err = errors.New("client model returned an empty response")
	}
	if err == nil && (out == nil || !out.Completed) {
		err = errors.New("client model response did not complete")
	}
	if request.Target != nil && err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if ai.IsContextExceeded(err) {
			err = ai.ErrModelContextExceeded
		} else {
			safeErr := err.Error()
			if cfg.APIKey != "" {
				safeErr = strings.ReplaceAll(safeErr, cfg.APIKey, "[REDACTED]")
			}
			if c.Token != "" {
				safeErr = strings.ReplaceAll(safeErr, c.Token, "[REDACTED]")
			}
			err = fmt.Errorf("目标 API 请求失败 (%s)；请检查客户端网络、目标地址、凭据和模型配置", safeErr)
		}
	}
	return answer.String(), usage, err
}

func isLoopbackOrWildcardHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if h == "" {
		return true
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func resolveModelProxyMCPURL(rawURL, managerURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	mgrBase := strings.TrimRight(strings.TrimSpace(managerURL), "/")
	mgrMCP := ""
	mgrHost := ""
	if mgrBase != "" {
		if mu, err := url.Parse(mgrBase); err == nil && mu.Host != "" && (mu.Scheme == "http" || mu.Scheme == "https") {
			mgrHost = mu.Hostname()
			mgrMCP = mgrBase + "/api/mcp"
		}
	}
	if rawURL == "" {
		return mgrMCP
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		if mgrMCP != "" {
			return mgrMCP
		}
		return rawURL
	}
	host := u.Hostname()
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsUnspecified() {
		if mgrMCP != "" {
			return mgrMCP
		}
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort("127.0.0.1", port)
		} else {
			u.Host = "127.0.0.1"
		}
		return u.String()
	}
	if isLoopbackOrWildcardHost(host) && mgrMCP != "" && !isLoopbackOrWildcardHost(mgrHost) {
		return mgrMCP
	}
	return u.String()
}
