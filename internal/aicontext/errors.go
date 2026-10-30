// Package aicontext defines shared, transport-independent context contracts.
package aicontext

import (
	"errors"
	"strings"
)

var ErrExceeded = errors.New("model context window exceeded by input prompt and output budget")

func IsExceeded(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrExceeded) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, marker := range []string{"(429:", "http 429", "quota", "rate limit", "unauthorized", "authentication", "(401:", "http 401", "(403:", "http 403", "鉴权", "余额", "频次"} {
		if strings.Contains(s, marker) {
			return false
		}
	}
	return strings.Contains(s, "context_length") || strings.Contains(s, "context length") || strings.Contains(s, "maximum context") || strings.Contains(s, "上下文预算超限") || strings.Contains(s, "上下文 token 窗口超限") || (strings.Contains(s, "token") && strings.Contains(s, "exceed") && (strings.Contains(s, "context") || strings.Contains(s, "prompt") || strings.Contains(s, "input")))
}

// Persistence failure makes tool completion uncertain; it must never enter a
// model-directed correction loop that could replay an external operation.
var ErrPersistence = errors.New("context result persistence failed")

func IsPersistence(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrPersistence) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, ErrPersistence.Error()) || strings.Contains(s, "persist tool receipt:") || strings.Contains(s, "persist local tool result:")
}
