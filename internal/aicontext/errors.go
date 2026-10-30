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
	return strings.Contains(s, "context_length") || strings.Contains(s, "context length") || strings.Contains(s, "maximum context") || strings.Contains(s, "上下文预算超限") || strings.Contains(s, "上下文 token 窗口超限") || (strings.Contains(s, "token") && strings.Contains(s, "exceed"))
}
