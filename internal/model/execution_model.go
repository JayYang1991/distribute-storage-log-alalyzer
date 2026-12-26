package model

import (
	"errors"
	"net/url"
	"strings"
)

// Standard limits for execution model requests and responses across Manager, Agent-CLI and diagnosis.
const (
	MaxExecutionModelInputBytes  = 2 << 20 // 2 MiB
	MaxExecutionModelOutputBytes = 1280000 // 1.28 MB, matches diagnosis and squad report limits
)

// ExecutionModelRequest cannot configure executable commands. Target is only for API forwarding.
type ExecutionModelRequest struct {
	Stream    bool                `json:"stream,omitempty"`
	Target    *ExecutionAPITarget `json:"target,omitempty"`
	System    string              `json:"system"`
	Prompt    string              `json:"prompt"`
	MaxTokens int                 `json:"max_tokens,omitempty"`
	ExtraEnv  map[string]string   `json:"extra_env,omitempty"`
}

// ExecutionAPITarget is an ephemeral API request destination, never a CLI prompt.
type ExecutionAPITarget struct {
	Provider      string   `json:"provider"`
	BaseURL       string   `json:"base_url"`
	APIKey        string   `json:"api_key,omitempty"`
	Model         string   `json:"model"`
	Temperature   *float64 `json:"temperature,omitempty"`
	ContextWindow int      `json:"context_window,omitempty"`
	TimeoutSec    int      `json:"timeout_sec,omitempty"`
}

func (t ExecutionAPITarget) Validate() error {
	if t.Provider != "openai" && t.Provider != "vllm" && t.Provider != "ollama" {
		return errors.New("API forwarding requires openai, vllm or ollama provider")
	}
	if len(t.BaseURL) > 4096 || len(t.APIKey) > 16384 || len(t.Model) > 4096 {
		return errors.New("API forwarding target exceeds size limit")
	}
	u, err := url.Parse(t.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(t.Model) == "" {
		return errors.New("invalid API forwarding target; require HTTP(S) URL without credentials/query/fragment and a model")
	}
	return nil
}
func (c AIConfig) APITarget() ExecutionAPITarget {
	return ExecutionAPITarget{c.Provider, c.BaseURL, c.APIKey, c.Model, c.Temperature, c.ContextWindow, c.TimeoutSec}
}
func (t ExecutionAPITarget) Config() AIConfig {
	return AIConfig{Provider: t.Provider, BaseURL: t.BaseURL, APIKey: t.APIKey, Model: t.Model, Temperature: t.Temperature, ContextWindow: t.ContextWindow, TimeoutSec: t.TimeoutSec}
}

// ExecutionModelChunk is an ordered, retryable batch of model text deltas.
type ExecutionModelChunk struct {
	RequestID string `json:"request_id"`
	Sequence  int    `json:"sequence"`
	Delta     string `json:"delta"`
}
