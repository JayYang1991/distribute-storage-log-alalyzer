package ai

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// Capabilities belong to a deployment and credential, not just a model name.
// Two customers can serve the same model with different runtime limits.
type capabilityEntry struct {
	tokenizerUnsupportedUntil time.Time
	tokenScale                float64
	mu                        sync.Mutex
	spec                      ModelSpec
	expires                   time.Time
	loading                   chan struct{}
}

var modelCapabilities sync.Map

func (c *Client) capabilityEntry() *capabilityEntry {
	key := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%t\x00%s\x00%s", strings.TrimRight(c.cfg.BaseURL, "/"), c.cfg.APIKey, c.cfg.Provider, c.cfg.Model, c.cfg.ContextWindow, c.cfg.APIProxy, c.cfg.RuntimeID, c.cfg.ExecutorID)))
	entry, _ := modelCapabilities.LoadOrStore(key, &capabilityEntry{})
	return entry.(*capabilityEntry)
}

func (c *Client) modelSpec() ModelSpec {
	entry := c.capabilityEntry()
	entry.mu.Lock()
	spec := entry.spec
	entry.mu.Unlock()
	if spec.ContextWindow <= 0 {
		spec = GetDefaultTokenSpecManager().GetModelSpec(c.cfg.Model)
	}
	// An explicit deployment limit is also useful for APIs without metadata.
	if c.cfg.ContextWindow > 0 && (spec.Source == "" || spec.Source == "builtin" || spec.Source == "fallback" || c.cfg.ContextWindow < spec.ContextWindow) {
		spec.ContextWindow = c.cfg.ContextWindow
		spec.Source = "configured"
	}
	return spec
}

// resolveModelSpec runs before prompt assembly and before the client guard.
// Unsupported metadata is cached briefly; it never prevents inference.
func (c *Client) resolveModelSpec(ctx context.Context) ModelSpec {
	if c.cfg.APIProxy || strings.TrimSpace(c.cfg.BaseURL) == "" || c.cfg.Provider == "mock" || ctx.Err() != nil {
		return c.modelSpec()
	}
	entry := c.capabilityEntry()
	for {
		entry.mu.Lock()
		if time.Now().Before(entry.expires) {
			entry.mu.Unlock()
			return c.modelSpec()
		}
		if loading := entry.loading; loading != nil {
			entry.mu.Unlock()
			select {
			case <-loading:
				continue
			case <-ctx.Done():
				return c.modelSpec()
			}
		}
		entry.loading = make(chan struct{})
		entry.mu.Unlock()
		break
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	spec, ok := c.discoverModelSpec(probeCtx)
	cancel()
	entry.mu.Lock()
	if ctx.Err() == nil {
		if ok {
			entry.spec = spec
			entry.expires = time.Now().Add(5 * time.Minute)
		} else {
			entry.expires = time.Now().Add(30 * time.Second)
		}
	}
	close(entry.loading)
	entry.loading = nil
	entry.mu.Unlock()
	return c.modelSpec()
}

func (c *Client) metadata(ctx context.Context, method, endpoint string, payload interface{}, out interface{}) bool {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		body = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	client := &http.Client{Transport: c.httpClient.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out) == nil
}

func contextFromMetadata(data map[string]interface{}) int {
	// Never interpret max_tokens (an output limit) as a context window.
	for _, key := range []string{"max_model_len", "context_window", "context_length", "max_context_length"} {
		if n, ok := data[key].(float64); ok && n > 0 && n <= model.MaxContextWindow && n == float64(int(n)) {
			return int(n)
		}
	}
	return 0
}

func (c *Client) discoverModelSpec(ctx context.Context) (ModelSpec, bool) {
	base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	name := strings.TrimSpace(c.cfg.Model)
	if name == "" {
		name = "deepseek-r1:70b"
	}
	spec := GetDefaultTokenSpecManager().GetModelSpec(name)
	spec.ModelName = name
	spec.Source = "api"
	// Ollama's loaded context is authoritative; model_info describes a model's
	// theoretical capacity and must not override a smaller serving num_ctx.
	if strings.EqualFold(c.cfg.Provider, "ollama") {
		root := strings.TrimSuffix(base, "/v1")
		var running struct {
			Models []struct {
				Name    string `json:"name"`
				Model   string `json:"model"`
				Context int    `json:"context_length"`
			} `json:"models"`
		}
		if c.metadata(ctx, http.MethodGet, root+"/api/ps", nil, &running) {
			for _, m := range running.Models {
				if (strings.TrimSuffix(m.Name, ":latest") == strings.TrimSuffix(name, ":latest") || strings.TrimSuffix(m.Model, ":latest") == strings.TrimSuffix(name, ":latest")) && m.Context > 0 && m.Context <= model.MaxContextWindow {
					spec.ContextWindow = m.Context
					return spec, true
				}
			}
		}
		var show struct {
			Parameters string `json:"parameters"`
		}
		if c.metadata(ctx, http.MethodPost, root+"/api/show", map[string]string{"model": name}, &show) {
			if m := ollamaNumCtxRegex.FindStringSubmatch(show.Parameters); len(m) == 2 {
				var n int
				if _, err := fmt.Sscanf(m[1], "%d", &n); err == nil && n > 0 && n <= model.MaxContextWindow {
					spec.ContextWindow = n
					return spec, true
				}
			}
		}
	}
	// OpenAI-compatible servers such as vLLM extend /models with runtime
	// max_model_len. Match the exact served ID; never use another model's limit.
	var models struct {
		Data []map[string]interface{} `json:"data"`
	}
	if c.metadata(ctx, http.MethodGet, base+"/models", nil, &models) {
		for _, m := range models.Data {
			if m["id"] == name {
				if n := contextFromMetadata(m); n > 0 {
					spec.ContextWindow = n
					return spec, true
				}
			}
		}
	}
	var detail map[string]interface{}
	if c.metadata(ctx, http.MethodGet, base+"/models/"+url.PathEscape(name), nil, &detail) && (detail["id"] == nil || detail["id"] == name) {
		if n := contextFromMetadata(detail); n > 0 {
			spec.ContextWindow = n
			return spec, true
		}
	}
	return ModelSpec{}, false
}

func (c *Client) learnModelContext(errMsg string) (int, bool) {
	if !strings.Contains(strings.ToLower(errMsg), "context") {
		return 0, false
	}
	// Never learn from local pre-check ModelContextExceededError formatted messages
	if strings.Contains(errMsg, "smaller than estimated request") {
		return 0, false
	}
	// Reuse the parser without polluting the process-wide model-name dictionary.
	tm := NewTokenSpecManager()
	tm.RegisterOrUpdateSpec(c.modelSpec())
	limit, ok := tm.LearnFromError(c.cfg.Model, errMsg)
	if ok {
		spec := tm.GetModelSpec(c.cfg.Model)
		spec.Source = "upstream_error"
		entry := c.capabilityEntry()
		entry.mu.Lock()
		entry.spec, entry.expires = spec, time.Now().Add(5*time.Minute)
		entry.mu.Unlock()
	}
	return limit, ok
}

func (c *Client) effectiveOutput() int { return effectiveOutputForSpec(c.cfg, c.modelSpec()) }

func contextSourceLabel(source string) string {
	switch source {
	case "api":
		return "API 自动获取"
	case "configured":
		return "手动配置"
	case "builtin":
		return "内置模型规格"
	case "upstream_error":
		return "服务端错误响应"
	case "fallback":
		return "保守默认；服务未返回上限，请在 AI 设置中填写实际上下文总上限"
	default:
		return source
	}
}
