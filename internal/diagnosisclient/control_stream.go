package diagnosisclient

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type controlStreamEvent struct {
	Type       string `json:"type"`
	RuntimeID  string `json:"runtime_id,omitempty"`
	JobID      string `json:"job_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	ExecutorID string `json:"executor_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func (c *Client) registerRunCancel(runID string, cancel context.CancelFunc) {
	if runID == "" || cancel == nil {
		return
	}
	c.tasksMu.Lock()
	if c.runCancels == nil {
		c.runCancels = make(map[string]context.CancelFunc)
	}
	c.runCancels[runID] = cancel
	c.tasksMu.Unlock()
}

func (c *Client) unregisterRunCancel(runID string) {
	if runID == "" {
		return
	}
	c.tasksMu.Lock()
	if c.runCancels != nil {
		delete(c.runCancels, runID)
	}
	c.tasksMu.Unlock()
}

func (c *Client) cancelActiveRun(runID, reason string) bool {
	if runID == "" {
		return false
	}
	c.tasksMu.Lock()
	cancel, ok := c.runCancels[runID]
	c.tasksMu.Unlock()
	if ok && cancel != nil {
		c.logf("[AgentClient] received remote cancel for run %s (%s)", runID, reason)
		cancel()
		return true
	}
	return false
}

// startControlStream listens on Manager's directed SSE control channel for instant
// task.available wakeups and real-time run.cancel signals.
func (c *Client) startControlStream(ctx context.Context, wakeCh chan<- struct{}) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := c.runControlStreamOnce(ctx, wakeCh)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func (c *Client) runControlStreamOnce(ctx context.Context, wakeCh chan<- struct{}) error {
	if c.Token == "" || strings.TrimSpace(c.ManagerURL) == "" {
		return nil
	}
	url := strings.TrimRight(c.ManagerURL, "/") + "/api/diagnosis/client/control-stream"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "text/event-stream")
	if c.TargetManagerURL != "" {
		req.Header.Set("X-Target-Manager", c.TargetManagerURL)
	}
	if c.RelayIP != "" {
		req.Header.Set("X-Relay-Client", c.RelayIP)
	}
	if c.clientID != "" {
		req.Header.Set("X-Client-ID", c.clientID)
	}
	hc := *c.httpClient()
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return nil
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 4096), 64*1024)
	var curEvent string
	var curData strings.Builder
	dispatch := func() {
		if curData.Len() == 0 {
			curEvent = ""
			return
		}
		var ev controlStreamEvent
		if err := json.Unmarshal([]byte(curData.String()), &ev); err == nil {
			if ev.Type == "" {
				ev.Type = curEvent
			}
			switch ev.Type {
			case "task.available":
				if wakeCh != nil {
					select {
					case wakeCh <- struct{}{}:
					default:
					}
				}
			case "run.cancel":
				c.cancelActiveRun(ev.RunID, ev.Reason)
			case "executor.test":
				c.triggerExecutorTestPoll(ctx)
			case "executor.test.cancel":
				c.cancelExecutorTest(ev.RequestID)
			case "skill.build":
				c.triggerSkillBuildPoll(ctx)
			case "skill.build.cancel":
				c.cancelSkillBuild(ev.RequestID)
			}
		}
		curEvent = ""
		curData.Reset()
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			dispatch()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			if curData.Len() > 0 {
				curData.WriteByte('\n')
			}
			curData.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	dispatch()
	return scanner.Err()
}
