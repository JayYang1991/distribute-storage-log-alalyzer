package diagnosisclient

import (
	"errors"
	"fmt"
	"strings"
)

// RPC protocol frame types for persistent stdio_rpc_v1 command executors.
type rpcRequestFrame struct {
	Type       string `json:"type"` // turn.run, turn.cancel, session.close
	ID         string `json:"id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	System     string `json:"system,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	IsResume   bool   `json:"is_resume,omitempty"`
	Model      string `json:"model,omitempty"`
	Workspace  string `json:"workspace_dir,omitempty"`
	InputsDir  string `json:"inputs_dir,omitempty"`
	OutputsDir string `json:"outputs_dir,omitempty"`
	SkillsDir  string `json:"skills_dir,omitempty"`
	MCPConfig  string `json:"mcp_config_file,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

type rpcErrorPayload struct {
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	Retryable *bool  `json:"retryable,omitempty"`
}

type rpcUsagePayload struct {
	InputTokens          int     `json:"input_tokens,omitempty"`
	OutputTokens         int     `json:"output_tokens,omitempty"`
	CacheReadInputTokens int     `json:"cache_read_input_tokens,omitempty"`
	TotalTokens          int     `json:"total_tokens,omitempty"`
	CostUSD              float64 `json:"cost_usd,omitempty"`
	HasCost              bool    `json:"has_cost,omitempty"`
}

type rpcResponseFrame struct {
	Type      string           `json:"type"` // trace, delta, usage, result, error, session.closed
	ID        string           `json:"id,omitempty"`
	SessionID string           `json:"session_id,omitempty"`
	Text      string           `json:"text,omitempty"`
	Action    string           `json:"action,omitempty"`
	Summary   string           `json:"summary,omitempty"`
	Usage     *rpcUsagePayload `json:"usage,omitempty"`
	Error     *rpcErrorPayload `json:"error,omitempty"`
}

// errRPCNonRetryable wraps an RPC error marked retryable=false so the client
// retry loop aborts immediately instead of burning retry budget.
type errRPCNonRetryable struct {
	code    string
	message string
}

func (e errRPCNonRetryable) Error() string {
	if e.code != "" {
		return fmt.Sprintf("rpc executor non-retryable error (%s): %s", e.code, e.message)
	}
	return fmt.Sprintf("rpc executor non-retryable error: %s", e.message)
}

func isRPCNonRetryable(err error) bool {
	var target errRPCNonRetryable
	return errors.As(err, &target)
}

func formatRPCError(errPayload *rpcErrorPayload) (code, msg string, retryable bool) {
	retryable = true
	if errPayload == nil {
		return "", "unknown rpc error", true
	}
	code = strings.ToLower(strings.TrimSpace(errPayload.Code))
	msg = strings.TrimSpace(errPayload.Message)
	if msg == "" {
		msg = "rpc executor reported an error"
	}
	if errPayload.Retryable != nil {
		retryable = *errPayload.Retryable
	}
	return code, msg, retryable
}
