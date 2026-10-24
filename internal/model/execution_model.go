package model

// ExecutionModelRequest carries text only; it cannot configure commands or credentials.
type ExecutionModelRequest struct {
	System    string `json:"system"`
	Prompt    string `json:"prompt"`
	MaxTokens int    `json:"max_tokens,omitempty"`
}
