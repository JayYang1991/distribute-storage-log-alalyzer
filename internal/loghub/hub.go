// Package loghub provides a bounded, concurrency-safe in-memory system log
// ring buffer with pub/sub streaming, secret redaction, and filtering.
package loghub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	DefaultCapacity = 5000
	MaxMessageBytes = 4096
	MaxDetailBytes  = 8192
)

// Entry represents a single structured system or executor log line.
type Entry struct {
	Seq       uint64 `json:"seq"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Component string `json:"component"`
	Source    string `json:"source"`
	JobID     string `json:"job_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
	Message   string `json:"message"`
	Detail    string `json:"detail,omitempty"`
}

// Filter controls historical query and live SSE stream matching.
type Filter struct {
	Level     string
	Component string
	Source    string
	RuntimeID string
	JobID     string
	RunID     string
	Query     string
	Regex     bool
	AfterSeq  uint64
	Limit     int
}

type compiledFilter struct {
	level     string
	component string
	source    string
	runtimeID string
	jobID     string
	runID     string
	queryLow  string
	re        *regexp.Regexp
	afterSeq  uint64
}

func compileFilter(f Filter) (compiledFilter, error) {
	cf := compiledFilter{
		level:     strings.ToUpper(strings.TrimSpace(f.Level)),
		component: strings.ToLower(strings.TrimSpace(f.Component)),
		source:    strings.ToLower(strings.TrimSpace(f.Source)),
		runtimeID: strings.TrimSpace(f.RuntimeID),
		jobID:     strings.TrimSpace(f.JobID),
		runID:     strings.TrimSpace(f.RunID),
		afterSeq:  f.AfterSeq,
	}
	if cf.level == "ALL" {
		cf.level = ""
	}
	if cf.component == "all" {
		cf.component = ""
	}
	if cf.source == "all" {
		cf.source = ""
	}
	q := strings.TrimSpace(f.Query)
	if q != "" {
		if f.Regex {
			re, err := regexp.Compile("(?i)" + q)
			if err != nil {
				return cf, fmt.Errorf("无效的正则表达式: %w", err)
			}
			cf.re = re
		} else {
			cf.queryLow = strings.ToLower(q)
		}
	}
	return cf, nil
}

func (cf compiledFilter) match(e Entry) bool {
	if cf.afterSeq > 0 && e.Seq <= cf.afterSeq {
		return false
	}
	if cf.level != "" {
		if !levelMatches(cf.level, e.Level) {
			return false
		}
	}
	if cf.component != "" && strings.ToLower(e.Component) != cf.component {
		return false
	}
	if cf.source != "" && strings.ToLower(e.Source) != cf.source {
		return false
	}
	if cf.runtimeID != "" && e.RuntimeID != cf.runtimeID && e.Source != "runtime:"+cf.runtimeID {
		return false
	}
	if cf.jobID != "" && e.JobID != cf.jobID {
		return false
	}
	if cf.runID != "" && e.RunID != cf.runID {
		return false
	}
	if cf.re != nil {
		if !cf.re.MatchString(e.Message) && !cf.re.MatchString(e.Detail) && !cf.re.MatchString(e.Component) && !cf.re.MatchString(e.Source) && !cf.re.MatchString(e.JobID) && !cf.re.MatchString(e.RunID) {
			return false
		}
	} else if cf.queryLow != "" {
		if !strings.Contains(strings.ToLower(e.Message), cf.queryLow) &&
			!strings.Contains(strings.ToLower(e.Detail), cf.queryLow) &&
			!strings.Contains(strings.ToLower(e.Component), cf.queryLow) &&
			!strings.Contains(strings.ToLower(e.Source), cf.queryLow) &&
			!strings.Contains(strings.ToLower(e.JobID), cf.queryLow) &&
			!strings.Contains(strings.ToLower(e.RunID), cf.queryLow) {
			return false
		}
	}
	return true
}

func levelMatches(wanted, actual string) bool {
	actual = NormalizeLevel(actual)
	switch wanted {
	case "ERROR":
		return actual == "ERROR"
	case "WARN", "WARNING":
		return actual == "WARN"
	case "WARN+":
		return actual == "ERROR" || actual == "WARN"
	case "INFO":
		return actual == "INFO"
	case "DEBUG":
		return actual == "DEBUG"
	default:
		return actual == wanted
	}
}

// Stats summarizes the current ring buffer contents and live subscribers.
type Stats struct {
	Total             int            `json:"total"`
	Capacity          int            `json:"capacity"`
	LatestSeq         uint64         `json:"latest_seq"`
	ErrorCount        int            `json:"error_count"`
	WarnCount         int            `json:"warn_count"`
	InfoCount         int            `json:"info_count"`
	DebugCount        int            `json:"debug_count"`
	ActiveSubscribers int            `json:"active_subscribers"`
	ByComponent       map[string]int `json:"by_component"`
	BySource          map[string]int `json:"by_source"`
}

type subscriber struct {
	ch     chan Entry
	filter compiledFilter
}

// Hub stores recent log entries in a bounded ring buffer and broadcasts new entries.
type Hub struct {
	mu       sync.RWMutex
	capacity int
	entries  []Entry
	head     int
	count    int
	nextSeq  uint64
	subs     map[*subscriber]struct{}
}

// New creates a new bounded Hub. Non-positive capacity defaults to DefaultCapacity.
func New(capacity int) *Hub {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Hub{
		capacity: capacity,
		entries:  make([]Entry, capacity),
		subs:     make(map[*subscriber]struct{}),
	}
}

// NormalizeLevel canonicalizes a log level string.
func NormalizeLevel(level string) string {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "ERR", "ERROR", "FATAL", "PANIC", "CRITICAL", "CRIT":
		return "ERROR"
	case "WARN", "WARNING":
		return "WARN"
	case "DBG", "DEBUG", "TRACE":
		return "DEBUG"
	default:
		return "INFO"
	}
}

// Publish appends an entry (redacting secrets and truncating oversized text) and notifies matching subscribers.
func (h *Hub) Publish(e Entry) Entry {
	if h == nil {
		return e
	}
	if strings.TrimSpace(e.Timestamp) == "" {
		e.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	e.Level = NormalizeLevel(e.Level)
	e.Component = strings.ToLower(strings.TrimSpace(e.Component))
	if e.Component == "" {
		e.Component = "system"
	}
	e.Source = strings.TrimSpace(e.Source)
	if e.Source == "" {
		e.Source = "manager"
	}
	e.Message = truncateUTF8(RedactSecrets(strings.TrimRight(e.Message, "\r\n")), MaxMessageBytes)
	e.Detail = truncateUTF8(RedactSecrets(strings.TrimRight(e.Detail, "\r\n")), MaxDetailBytes)

	h.mu.Lock()
	h.nextSeq++
	e.Seq = h.nextSeq
	if h.count < h.capacity {
		idx := (h.head + h.count) % h.capacity
		h.entries[idx] = e
		h.count++
	} else {
		h.entries[h.head] = e
		h.head = (h.head + 1) % h.capacity
	}
	// Fan out while holding lock to preserve sequence ordering; non-blocking send guarantees zero backpressure.
	for sub := range h.subs {
		if !sub.filter.match(e) {
			continue
		}
		select {
		case sub.ch <- e:
		default:
		}
	}
	h.mu.Unlock()
	return e
}

// PublishRawLine parses a standard console log line and publishes it.
func (h *Hub) PublishRawLine(source, line string) (Entry, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return Entry{}, false
	}
	ts, body := stripLeadingTimestamp(trimmed)
	if body == "" {
		return Entry{}, false
	}
	level, comp := InferLevelAndComponent(body)
	return h.Publish(Entry{
		Timestamp: ts,
		Level:     level,
		Component: comp,
		Source:    source,
		Message:   body,
	}), true
}

// Query returns matching entries ordered oldest-to-newest (most recent Limit entries when capped).
func (h *Hub) Query(f Filter) ([]Entry, Stats, error) {
	cf, err := compileFilter(f)
	if err != nil {
		return nil, Stats{}, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > h.capacity {
		limit = h.capacity
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	stats := h.statsLocked()
	var matched []Entry
	if cf.afterSeq > 0 {
		matched = make([]Entry, 0, minInt(limit, h.count))
		for i := 0; i < h.count; i++ {
			e := h.entries[(h.head+i)%h.capacity]
			if cf.match(e) {
				matched = append(matched, e)
				if len(matched) >= limit {
					break
				}
			}
		}
		return matched, stats, nil
	}

	// Collect newest matching entries first, then reverse for chronological display.
	rev := make([]Entry, 0, minInt(limit, h.count))
	for i := h.count - 1; i >= 0; i-- {
		e := h.entries[(h.head+i)%h.capacity]
		if cf.match(e) {
			rev = append(rev, e)
			if len(rev) >= limit {
				break
			}
		}
	}
	out := make([]Entry, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out, stats, nil
}

// Stats returns current aggregate metrics for the buffer.
func (h *Hub) Stats() Stats {
	if h == nil {
		return Stats{}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.statsLocked()
}

func (h *Hub) statsLocked() Stats {
	st := Stats{
		Total:             h.count,
		Capacity:          h.capacity,
		LatestSeq:         h.nextSeq,
		ActiveSubscribers: len(h.subs),
		ByComponent:       make(map[string]int),
		BySource:          make(map[string]int),
	}
	for i := 0; i < h.count; i++ {
		e := h.entries[(h.head+i)%h.capacity]
		switch e.Level {
		case "ERROR":
			st.ErrorCount++
		case "WARN":
			st.WarnCount++
		case "DEBUG":
			st.DebugCount++
		default:
			st.InfoCount++
		}
		st.ByComponent[e.Component]++
		st.BySource[e.Source]++
	}
	return st
}

// Subscribe registers a live stream subscriber matching f and returns a channel plus unsubscribe function.
func (h *Hub) Subscribe(f Filter) (<-chan Entry, func(), error) {
	cf, err := compileFilter(f)
	if err != nil {
		return nil, nil, err
	}
	sub := &subscriber{
		ch:     make(chan Entry, 256),
		filter: cf,
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, sub)
			h.mu.Unlock()
		})
	}
	return sub.ch, unsub, nil
}

// Clear empties the ring buffer while preserving the monotonic sequence counter.
func (h *Hub) Clear() {
	if h == nil {
		return
	}
	h.mu.Lock()
	clear(h.entries)
	h.head = 0
	h.count = 0
	h.mu.Unlock()
}

// FormatText renders entries as human-readable plain text lines.
func FormatText(entries []Entry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(fmt.Sprintf("[%s] [%s] [%s] [%s]", e.Timestamp, e.Level, e.Component, e.Source))
		if e.JobID != "" {
			b.WriteString(" job=" + e.JobID)
		}
		if e.RunID != "" {
			b.WriteString(" run=" + e.RunID)
		}
		b.WriteByte(' ')
		b.WriteString(e.Message)
		if e.Detail != "" {
			b.WriteString("\n  | ")
			b.WriteString(strings.ReplaceAll(e.Detail, "\n", "\n  | "))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// FormatJSONL renders entries as newline-delimited JSON.
func FormatJSONL(entries []Entry) string {
	var b strings.Builder
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			continue
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.String()
}

// LogWriter adapts an io.Writer so lines written by standard loggers are published to Hub.
type LogWriter struct {
	mu     sync.Mutex
	hub    *Hub
	source string
	buf    bytes.Buffer
}

// NewLogWriter returns an io.Writer publishing each complete line into hub.
func NewLogWriter(hub *Hub, source string) io.Writer {
	return &LogWriter{hub: hub, source: source}
}

func (w *LogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			// Put partial line back for next write.
			w.buf.WriteString(line)
			break
		}
		w.hub.PublishRawLine(w.source, line)
	}
	return len(p), nil
}

var (
	leadingTSRe  = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}T[^\]]+)\]\s*(.*)$`)
	bracketTagRe = regexp.MustCompile(`^\[([A-Za-z0-9 _./-]+)\]`)
	bearerRe     = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	kvSecretRe   = regexp.MustCompile(`(?i)((?:password|passwd|secret|api[_-]?key|token|cluster[_-]?token|authorization)\s*[:=]\s*["']?)[^\s"',;}&]{4,}`)
	skTokenRe    = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}`)
	dlimTokenRe  = regexp.MustCompile(`\bdlim_[A-Za-z0-9_-]{8,}`)
)

func stripLeadingTimestamp(line string) (ts, body string) {
	if m := leadingTSRe.FindStringSubmatch(line); len(m) == 3 {
		return m[1], strings.TrimSpace(m[2])
	}
	return time.Now().UTC().Format(time.RFC3339Nano), line
}

// RedactSecrets masks common credential patterns in log messages and details.
func RedactSecrets(s string) string {
	if s == "" {
		return ""
	}
	out := bearerRe.ReplaceAllString(s, "${1}[REDACTED]")
	out = kvSecretRe.ReplaceAllString(out, "${1}[REDACTED]")
	out = skTokenRe.ReplaceAllString(out, "sk-[REDACTED]")
	out = dlimTokenRe.ReplaceAllString(out, "dlim_[REDACTED]")
	return out
}

// InferLevelAndComponent derives structured Level and Component labels from a free-form log line.
func InferLevelAndComponent(line string) (level, component string) {
	component = "system"
	rest := strings.TrimSpace(line)
	if m := bracketTagRe.FindStringSubmatch(rest); len(m) == 2 {
		tag := strings.ToLower(strings.TrimSpace(m[1]))
		switch {
		case strings.Contains(tag, "chatgateway") || strings.Contains(tag, "chat"):
			component = "chat"
		case strings.Contains(tag, "diagnosis"):
			component = "diagnosis"
		case strings.Contains(tag, "executor") || strings.Contains(tag, "clientupgrade") || strings.Contains(tag, "runtime"):
			component = "executor"
		case strings.Contains(tag, "singlefileai") || strings.HasPrefix(tag, "ai"):
			component = "ai"
		case strings.Contains(tag, "worker"):
			component = "worker"
		case strings.Contains(tag, "ha"):
			component = "ha"
		case strings.Contains(tag, "cluster") || strings.Contains(tag, "node") || strings.Contains(tag, "deploy"):
			component = "cluster"
		case strings.Contains(tag, "archive") || strings.Contains(tag, "upload"):
			component = "archive"
		case strings.Contains(tag, "auth") || strings.Contains(tag, "login"):
			component = "auth"
		case strings.Contains(tag, "http"):
			component = "http"
		case strings.Contains(tag, "store") || strings.Contains(tag, "bbolt"):
			component = "store"
		case strings.Contains(tag, "manager"):
			component = "manager"
		case strings.Contains(tag, "error") || strings.Contains(tag, "err"):
			component = "system"
			level = "ERROR"
		case strings.Contains(tag, "warn"):
			component = "system"
			level = "WARN"
		}
	}

	if level != "" {
		return level, component
	}
	low := strings.ToLower(rest)
	switch {
	case strings.Contains(rest, "失败") || strings.Contains(rest, "错误") || strings.Contains(rest, "异常") ||
		strings.Contains(rest, "崩溃") || strings.Contains(rest, "拒绝") || strings.Contains(rest, "超时") ||
		strings.Contains(low, "error") || strings.Contains(low, "failed") || strings.Contains(low, "panic") ||
		strings.Contains(low, "fatal") || strings.Contains(low, "rejected") || strings.Contains(low, "unhandled"):
		if strings.Contains(rest, "⚠️") || strings.Contains(low, "warn") || strings.Contains(rest, "告警") {
			return "WARN", component
		}
		return "ERROR", component
	case strings.Contains(rest, "⚠️") || strings.Contains(rest, "警告") || strings.Contains(rest, "告警") ||
		strings.Contains(rest, "驳回") || strings.Contains(rest, "回退") || strings.Contains(low, "warn") ||
		strings.Contains(low, "fallback") || strings.Contains(low, "retry") || strings.Contains(low, "timeout"):
		return "WARN", component
	case strings.Contains(low, "[debug]") || strings.HasPrefix(low, "debug"):
		return "DEBUG", component
	default:
		return "INFO", component
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	if cut == 0 {
		return s[:maxBytes]
	}
	return s[:cut] + "…[truncated]"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
