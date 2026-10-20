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
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type Client struct {
	ManagerURL string
	Token      string
	Model      model.AIConfig
	HTTP       *http.Client
}

func (c *Client) call(ctx context.Context, op string, body interface{}, out interface{}) error {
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
	resp, err := c.HTTP.Do(req)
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

func (c *Client) Run(ctx context.Context) error {
	u, err := url.Parse(c.ManagerURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid manager URL")
	}
	if u.Scheme != "https" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return fmt.Errorf("remote manager connections require HTTPS")
	}
	if c.Token == "" || c.Model.BaseURL == "" || c.Model.Model == "" {
		return fmt.Errorf("runtime token, AI base URL and model required")
	}
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	}
	var rt model.DiagnosisRuntime
	if err = c.call(ctx, "register", struct{}{}, &rt); err != nil {
		return err
	}
	log.Printf("[AgentClient] registered %s; approved=%t", rt.ID, rt.Approved)
	for ctx.Err() == nil {
		var task *diagnosis.Task
		err = c.call(ctx, "claim", struct{}{}, &task)
		if err == nil && task != nil {
			c.execute(ctx, *task)
		} else if err != nil {
			log.Print("[AgentClient] waiting for manager access or capacity")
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
	ctx, cancel := context.WithDeadline(parent, t.Run.Deadline)
	defer cancel()
	log.Printf("[AgentClient] issue %s run %s", t.Issue.ID, t.Run.ID)
	var mu sync.Mutex
	revision := t.Issue.MemoryRevision
	checkpoint := func(memory, phase string) error {
		mu.Lock()
		defer mu.Unlock()
		err := c.call(ctx, "heartbeat", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "memory": memory, "phase": phase}, nil)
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
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if checkpoint("", "") != nil {
					cancel()
					return
				}
			}
		}
	}()
	llm := ai.NewClient(c.Model)
	var usage model.DiagnosisUsage
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		var b strings.Builder
		outcome, err := llm.StreamChatWithOutcome(ctx, prompt, ai.AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
			if b.Len()+len(chunk) > 64000 {
				return fmt.Errorf("model output exceeds budget")
			}
			b.WriteString(chunk)
			return nil
		})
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
	tool := func(ctx context.Context, req diagnosis.ToolRequest) (json.RawMessage, error) {
		var out json.RawMessage
		err := c.call(ctx, "tool", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &out)
		return out, err
	}
	result, err := diagnosis.Execute(ctx, t, complete, tool, checkpoint)
	mu.Lock()
	if err == nil {
		err = c.call(ctx, "complete", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "revision": revision, "result": result, "usage": usage}, nil)
	}
	mu.Unlock()
	if err != nil {
		// Keep provider errors and local credentials out of platform diagnostics.
		_ = c.call(ctx, "fail", map[string]interface{}{"job_id": t.JobID, "run_id": t.Run.ID, "error": "远程专家执行或结果校验失败；请检查客户端连接与模型输出协议"}, nil)
		log.Printf("[AgentClient] run %s failed", t.Run.ID)
	}
}
