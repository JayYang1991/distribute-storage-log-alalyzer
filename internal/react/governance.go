package react

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

var evRegex = regexp.MustCompile(`\bev-[a-zA-Z0-9_\-\.]+\b`)

// ExtractEvidenceIDs extracts unique ev-* identifiers from text.
func ExtractEvidenceIDs(text string) []string {
	matches := evRegex.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var result []string
	for _, m := range matches {
		if !seen[m] {
			seen[m] = true
			result = append(result, m)
		}
	}
	return result
}

// LoopGuard provides thread-safe loop detection, preventing repetitive queries and zero-hit meltdowns.
type LoopGuard struct {
	mu              sync.Mutex
	maxDuplicates   int
	maxZeroHits     int
	callCounts      map[string]int
	consecutiveZero int
	isSearchTool    func(name string) bool
}

// NewLoopGuard creates a new LoopGuard with the given limits and search tool discriminator.
func NewLoopGuard(maxDup, maxZero int, isSearch func(name string) bool) *LoopGuard {
	if isSearch == nil {
		isSearch = DefaultIsSearchTool
	}
	return &LoopGuard{
		maxDuplicates: maxDup,
		maxZeroHits:   maxZero,
		callCounts:    make(map[string]int),
		isSearchTool:  isSearch,
	}
}

// DefaultIsSearchTool checks if a tool is a standard search/retrieval tool.
func DefaultIsSearchTool(name string) bool {
	switch strings.ToLower(name) {
	case "search_logs", "read_log_context", "find_files", "grep_files", "glob_files", "regex_search":
		return true
	default:
		return false
	}
}

// CheckCall checks if a tool call should be blocked due to duplicate loop or zero-hit meltdown.
func (g *LoopGuard) CheckCall(call ToolCall) (bool, string) {
	var key string
	if call.InputRaw != "" {
		key = call.Name + ":" + call.InputRaw
	} else if len(call.Args) > 0 {
		b, _ := json.Marshal(call.Args)
		key = call.Name + ":" + string(b)
	} else {
		key = call.Name + ":{}"
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.callCounts[key]++
	if g.callCounts[key] > g.maxDuplicates {
		return true, fmt.Sprintf("【死循环拦截 / LOOP GUARD BLOCKED】相同工具调用参数已重复发起 %d 次（允许上限 %d 次）。请更换查询关键词、缩小/扩大范围，或直接基于已有结果开展分析。", g.callCounts[key], g.maxDuplicates)
	}

	if g.isSearchTool(call.Name) && g.consecutiveZero >= g.maxZeroHits {
		return true, fmt.Sprintf("【连续零命中熔断 / ZERO HITS MELTDOWN】连续 %d 次查询命中均为 0。根据大日志分析协议，严禁循环重试不同关键词。请立即以 verdict='insufficient' 结束分析，保持 observations 与 hypotheses 为空，并在 unknowns 中说明缺失日志或排查项。", g.consecutiveZero)
	}

	return false, ""
}

// RecordResult records the outcome of a tool execution for zero-hit meltdown tracking.
func (g *LoopGuard) RecordResult(call ToolCall, res []byte, err error) {
	if err != nil {
		return
	}
	if g.isSearchTool(call.Name) {
		resStr := string(res)
		isZero := false
		if strings.Contains(resStr, `"match_count":0`) ||
			strings.Contains(resStr, `"match_count": 0`) ||
			strings.Contains(resStr, `"matches":[]`) ||
			strings.Contains(resStr, `"matches": []`) ||
			strings.Contains(resStr, `"files":[]`) ||
			strings.Contains(resStr, `"files": []`) ||
			strings.TrimSpace(resStr) == "[]" ||
			strings.TrimSpace(resStr) == "{}" {
			isZero = true
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if isZero {
			g.consecutiveZero++
		} else {
			g.consecutiveZero = 0
		}
	}
}

// MaskObservation folds old historical observation text exceeding thresholdBytes into head/tail excerpts.
func MaskObservation(text string, thresholdBytes int) string {
	if len(text) <= thresholdBytes {
		return text
	}
	headLen := thresholdBytes / 3
	tailLen := thresholdBytes / 4
	if headLen < 60 {
		headLen = 60
	}
	if tailLen < 40 {
		tailLen = 40
	}
	if headLen+tailLen >= len(text) {
		headLen = len(text) / 3
		tailLen = len(text) / 4
	}
	if headLen <= 0 || tailLen <= 0 || headLen+tailLen >= len(text) {
		return text
	}
	collapsed := len(text) - headLen - tailLen
	return fmt.Sprintf("%s\n... [已折叠 %d 字节历史观测数据；完整输出已持久化于工具回执] ...\n%s", text[:headLen], collapsed, text[len(text)-tailLen:])
}

// EvidenceLedger tracks unique evidence IDs collected throughout execution across turns.
type EvidenceLedger struct {
	mu    sync.Mutex
	seen  map[string]bool
	items []string
}

// NewEvidenceLedger initializes an empty evidence ledger.
func NewEvidenceLedger() *EvidenceLedger {
	return &EvidenceLedger{
		seen: make(map[string]bool),
	}
}

// Record extracts and appends any newly discovered evidence IDs from text.
func (l *EvidenceLedger) Record(text string) []string {
	ids := ExtractEvidenceIDs(text)
	if len(ids) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var newIDs []string
	for _, id := range ids {
		if !l.seen[id] {
			l.seen[id] = true
			l.items = append(l.items, id)
			newIDs = append(newIDs, id)
		}
	}
	return newIDs
}

// List returns a copy of all accumulated evidence IDs.
func (l *EvidenceLedger) List() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	res := make([]string, len(l.items))
	copy(res, l.items)
	return res
}
