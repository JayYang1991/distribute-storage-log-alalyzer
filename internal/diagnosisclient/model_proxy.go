package diagnosisclient

import (
	"context"
	"errors"
	"fmt"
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
	// Stop local work when the caller cancels, the Manager restarts, or access is revoked.
	go func() {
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
	c.logf("[ModelProxy] 开始执行模型代理任务 (id: %s, %s)", task.Run.ID, targetDesc)
	var relay *modelChunkRelay
	var onChunk ai.StreamCallback
	if task.ModelRequest != nil && task.ModelRequest.Stream {
		relay = newModelChunkRelay(ctx, c, task.Run.ID)
		onChunk = relay.Add
	}
	answer, usage, err := c.completeModelProxyStream(ctx, task, onChunk)
	if relay != nil {
		if streamErr := relay.Finish(); streamErr != nil && err == nil {
			err = streamErr
		}
	}
	body := map[string]interface{}{"request_id": task.Run.ID, "text": answer, "usage": usage}
	if relay != nil {
		body["final_sequence"] = relay.sequence
		body["text"] = ""
	}
	if err != nil {
		c.logf("[ModelProxy] 任务 %s 执行失败: %v", task.Run.ID, err)
		body["text"] = ""
		detail := err.Error()
		if len(detail) > 2000 {
			detail = detail[:2000]
		}
		body["error"] = detail
	} else {
		c.logf("[ModelProxy] 任务 %s 执行完成，正在回传结果", task.Run.ID)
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
		// Fresh isolated working directory; no diagnosis tools, files or session are granted.
		execCopy := executor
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
			execCopy.Env = clonedEnv
		}
		res, err := c.commandCompleteDetailedIn(context.WithValue(ctx, modelProxyContextKey{}, true), execCopy, request.System, request.Prompt, dir, nil, guardedOnChunk)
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
