// Package logdata provides bounded-memory, reproducible log data operations.
package logdata

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

const ScannerVersion = "logscan/1"
const MaxLineBytes = 1 << 20

type ScanOptions struct {
	Query                string   `json:"query,omitempty"`
	Terms                []string `json:"terms,omitempty"`
	Operator             string   `json:"operator,omitempty"`
	Regex                bool     `json:"is_regex,omitempty"`
	CaseSensitive        bool     `json:"case_sensitive,omitempty"`
	WholeWord            bool     `json:"whole_word,omitempty"`
	Level                string   `json:"level,omitempty"`
	StartTime            string   `json:"start_time,omitempty"`
	EndTime              string   `json:"end_time,omitempty"`
	Timezone             string   `json:"timezone,omitempty"`
	ExpectedSourceSHA256 string   `json:"expected_source_sha256,omitempty"`
	SourceFile           string   `json:"source_file,omitempty"`
}
type LogMatch struct {
	ContentTruncated bool   `json:"content_truncated,omitempty"`
	Line             int64  `json:"line"`
	Offset           int64  `json:"offset"`
	Time             string `json:"time,omitempty"`
	Level            string `json:"level"`
	Content          string `json:"content"`
	EvidenceID       string `json:"evidence_id,omitempty"`
}
type LogCluster struct {
	Template string   `json:"template"`
	Count    int64    `json:"count"`
	First    LogMatch `json:"first"`
	Last     LogMatch `json:"last"`
}
type ScanResult struct {
	Version                 string           `json:"version"`
	Status                  string           `json:"status"`
	ScanComplete            bool             `json:"scan_complete"`
	MatchCountExact         bool             `json:"match_count_exact"`
	ResultSetComplete       bool             `json:"result_set_complete"`
	PreviewTruncated        bool             `json:"preview_truncated"`
	SourceSHA256            string           `json:"source_sha256"`
	BytesScanned            int64            `json:"bytes_scanned"`
	TotalBytes              int64            `json:"total_bytes"`
	LinesScanned            int64            `json:"lines_scanned"`
	MatchCount              int64            `json:"match_count"`
	ExcludedNoTimestamp     int64            `json:"excluded_no_timestamp"`
	UnparsedRecords         int64            `json:"unparsed_records"`
	InheritedTimestampLines int64            `json:"inherited_timestamp_lines"`
	Options                 ScanOptions      `json:"options"`
	Levels                  map[string]int64 `json:"levels"`
	Histogram               map[string]int64 `json:"histogram"`
	Traces                  map[string]int64 `json:"traces"`
	Clusters                []LogCluster     `json:"clusters"`
	Preview                 []LogMatch       `json:"preview"`
	AggregationTruncated    bool             `json:"aggregation_truncated"`
	Errors                  []string         `json:"errors"`
	DurationMS              int64            `json:"duration_ms"`
	ResultSHA256            string           `json:"result_sha256"`
	ResultBytes             int64            `json:"result_bytes"`
	CacheHit                bool             `json:"cache_hit"`
}

var timestampPattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
var tracePattern = regexp.MustCompile(`(?i)(?:trace_?id|request_?id)[=: ]+["']?([a-zA-Z0-9_-]+)`)
var numberPattern = regexp.MustCompile(`\b(?:0x[0-9a-fA-F]+|[0-9]+)\b`)

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func matchFastTimestamp(s string) (string, bool) {
	if len(s) < 19 {
		return "", false
	}
	offset := 0
	if s[0] == '[' && len(s) >= 20 {
		offset = 1
	}
	b := s[offset:]
	if len(b) < 19 {
		return "", false
	}
	if isDigit(b[0]) && isDigit(b[1]) && isDigit(b[2]) && isDigit(b[3]) &&
		(b[4] == '-' || b[4] == '/') &&
		isDigit(b[5]) && isDigit(b[6]) &&
		(b[7] == '-' || b[7] == '/') &&
		isDigit(b[8]) && isDigit(b[9]) &&
		(b[10] == ' ' || b[10] == 'T') &&
		isDigit(b[11]) && isDigit(b[12]) &&
		b[13] == ':' &&
		isDigit(b[14]) && isDigit(b[15]) &&
		b[16] == ':' &&
		isDigit(b[17]) && isDigit(b[18]) {
		end := offset + 19
		if end < len(s) && (s[end] == '.' || s[end] == ',') {
			end++
			for end < len(s) && isDigit(s[end]) {
				end++
			}
		}
		if end < len(s) && (s[end] == 'Z' || s[end] == '+' || s[end] == '-') {
			if s[end] == 'Z' {
				end++
			} else {
				tzStart := end
				end++
				for end < len(s) && (isDigit(s[end]) || s[end] == ':') {
					end++
				}
				if end-tzStart < 3 || end-tzStart > 6 {
					end = tzStart
				}
			}
		}
		return s[offset:end], true
	}
	return "", false
}

func ParseTimestamp(line string, loc *time.Location) (time.Time, bool) {
	if fastText, ok := matchFastTimestamp(line); ok {
		clean := strings.ReplaceAll(fastText, ",", ".")
		for _, layout := range []string{
			"2006-01-02 15:04:05",
			"2006-01-02 15:04:05.999999999",
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05.999999999",
			"2006/01/02 15:04:05",
			"2006/01/02 15:04:05.999999999",
			"2006-01-02 15:04:05.999999999-0700",
			"2006-01-02 15:04:05.999999999Z07:00",
		} {
			if t, e := time.ParseInLocation(layout, clean, loc); e == nil {
				return t, true
			}
		}
	}
	text := timestampPattern.FindString(line)
	if text == "" {
		return time.Time{}, false
	}
	text = strings.ReplaceAll(text, ",", ".")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999-0700", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999"} {
		if t, e := time.ParseInLocation(layout, text, loc); e == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

var levelPattern = regexp.MustCompile(`(?i)(?:^|[\s\[\(])(TRACE|DEBUG|INFO|WARNING|WARN|ERROR|CRITICAL|FATAL)(?:[\]\)\s:]|$)`)

func Level(line string) string {
	if strings.Contains(line, "[INFO]") || strings.Contains(line, " INFO ") {
		return "INFO"
	}
	if strings.Contains(line, "[ERROR]") || strings.Contains(line, " ERROR ") {
		return "ERROR"
	}
	if strings.Contains(line, "[WARN]") || strings.Contains(line, "[WARNING]") || strings.Contains(line, " WARN ") || strings.Contains(line, " WARNING ") {
		return "WARN"
	}
	if strings.Contains(line, "[DEBUG]") || strings.Contains(line, " DEBUG ") {
		return "DEBUG"
	}
	if strings.Contains(line, "[FATAL]") || strings.Contains(line, " FATAL ") {
		return "FATAL"
	}
	if strings.Contains(line, "[TRACE]") || strings.Contains(line, " TRACE ") {
		return "TRACE"
	}
	if strings.Contains(line, "[CRITICAL]") || strings.Contains(line, " CRITICAL ") {
		return "CRITICAL"
	}
	m := levelPattern.FindStringSubmatch(line)
	if len(m) < 2 {
		return "UNKNOWN"
	}
	level := strings.ToUpper(m[1])
	if level == "WARNING" {
		return "WARN"
	}
	return level
}

func boundedLine(ctx context.Context, r *bufio.Reader) ([]byte, int64, bool, error) {
	var line []byte
	var n int64
	large := false
	for {
		if e := ctx.Err(); e != nil {
			return nil, n, large, e
		}
		b, e := r.ReadSlice('\n')
		n += int64(len(b))
		if len(line)+len(b) <= MaxLineBytes && !large {
			line = append(line, b...)
		} else {
			large = true
			line = nil
		}
		if e == bufio.ErrBufferFull {
			continue
		}
		return line, n, large, e
	}
}
func RunScan(ctx context.Context, input, output string, opts ScanOptions) (res ScanResult, err error) {
	started := time.Now()
	res = ScanResult{Version: ScannerVersion, Status: "running", Options: opts, Levels: map[string]int64{}, Histogram: map[string]int64{}, Traces: map[string]int64{}, Errors: []string{}, Clusters: []LogCluster{}, Preview: []LogMatch{}}
	defer func() {
		res.DurationMS = time.Since(started).Milliseconds()
		if err != nil {
			res.Status = "failed"
			res.Errors = append(res.Errors, err.Error())
		}
	}()
	loc := time.UTC
	if opts.Timezone != "" {
		loc, err = time.LoadLocation(opts.Timezone)
		if err != nil {
			return res, err
		}
	}
	var lower, upper time.Time
	if opts.StartTime != "" {
		var ok bool
		lower, ok = ParseTimestamp(opts.StartTime, loc)
		if !ok {
			return res, errors.New("invalid start_time")
		}
	}
	if opts.EndTime != "" {
		var ok bool
		upper, ok = ParseTimestamp(opts.EndTime, loc)
		if !ok {
			return res, errors.New("invalid end_time")
		}
	}
	if !lower.IsZero() && !upper.IsZero() && lower.After(upper) {
		return res, errors.New("reversed time window")
	}
	switch strings.ToUpper(opts.Level) {
	case "", "ALL", "DEBUG", "TRACE", "INFO", "WARN", "ERROR", "CRITICAL", "FATAL":
	default:
		return res, errors.New("unsupported log level")
	}
	terms := opts.Terms
	if len(terms) == 0 && opts.Query != "" {
		terms = []string{opts.Query}
	}
	if len(terms) > 8 {
		return res, errors.New("at most 8 terms")
	}
	var expressions []*regexp.Regexp
	var literalTerms []string
	fastLiteral := !opts.Regex && !opts.WholeWord
	for _, term := range terms {
		if term == "" || len(term) > 256 {
			return res, errors.New("query terms require 1..256 bytes")
		}
		pattern := term
		if !opts.Regex {
			pattern = regexp.QuoteMeta(term)
		}
		if opts.WholeWord {
			pattern = `\b(?:` + pattern + `)\b`
		}
		if !opts.CaseSensitive {
			pattern = "(?i)" + pattern
		}
		var re *regexp.Regexp
		re, err = regexp.Compile(pattern)
		if err != nil {
			return res, err
		}
		expressions = append(expressions, re)
		if !opts.CaseSensitive {
			for _, char := range term {
				if char > 127 {
					fastLiteral = false
				}
			}
			term = strings.ToLower(term)
		}
		literalTerms = append(literalTerms, term)
	}
	if opts.Operator != "" && opts.Operator != "AND" && opts.Operator != "OR" {
		return res, errors.New("operator must be AND or OR")
	}
	f, e := os.Open(input)
	if e != nil {
		return res, e
	}
	defer f.Close()
	before, e := f.Stat()
	if e != nil {
		return res, e
	}
	res.TotalBytes = before.Size()
	out, e := os.OpenFile(output+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return res, e
	}
	defer func() {
		out.Close()
		if err != nil {
			_ = os.Remove(output + ".part")
		}
	}()
	sourceHash := sha256.New()
	resultHash := sha256.New()
	reader := bufio.NewReaderSize(io.TeeReader(f, sourceHash), 64<<10)
	writer := &quotaWriter{Writer: io.MultiWriter(out, resultHash), Limit: ResultBudget(filepath.Dir(output)), Dir: filepath.Dir(output)}
	enc := json.NewEncoder(writer)
	clusters := map[string]*LogCluster{}
	var lastTime time.Time
	var lastPreview []LogMatch
	for {
		offset := res.BytesScanned
		line, n, large, readErr := boundedLine(ctx, reader)
		res.BytesScanned += n
		if n == 0 && readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.EOF {
			return res, readErr
		}
		res.LinesScanned++
		if large || !utf8.Valid(line) {
			res.UnparsedRecords++
			if readErr == io.EOF {
				break
			}
			continue
		}
		text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		level := Level(text)
		res.Levels[level]++
		timestamp, ok := ParseTimestamp(text, loc)
		if ok {
			lastTime = timestamp
		} else if len(text) > 0 && (text[0] == ' ' || text[0] == '\t') && !lastTime.IsZero() {
			timestamp = lastTime
			res.InheritedTimestampLines++
		}
		selected := true
		if !lower.IsZero() || !upper.IsZero() {
			if timestamp.IsZero() {
				res.ExcludedNoTimestamp++
				selected = false
			} else if !lower.IsZero() && timestamp.Before(lower) || !upper.IsZero() && timestamp.After(upper) {
				selected = false
			}
		}
		if opts.Level != "" && opts.Level != "ALL" && level != strings.ToUpper(opts.Level) {
			selected = false
		}
		if selected && len(expressions) > 0 {
			match := opts.Operator != "OR"
			literalText := text
			if fastLiteral && !opts.CaseSensitive {
				literalText = strings.ToLower(text)
			}
			nonASCII := false
			if fastLiteral && !opts.CaseSensitive {
				for _, c := range text {
					if c > 127 {
						nonASCII = true
						break
					}
				}
			}
			for index, re := range expressions {
				found := false
				if fastLiteral {
					found = strings.Contains(literalText, literalTerms[index])
					if !found && nonASCII && !opts.CaseSensitive {
						found = re.MatchString(text)
					}
				} else {
					found = re.MatchString(text)
				}
				if opts.Operator == "OR" {
					match = match || found
				} else {
					match = match && found
				}
			}
			selected = match
		}
		if selected {
			res.MatchCount++
			m := LogMatch{Line: res.LinesScanned, Offset: offset, Level: level, Content: text}
			if !timestamp.IsZero() {
				m.Time = timestamp.Format(time.RFC3339Nano)
			}
			if e = enc.Encode(m); e != nil {
				return res, e
			}
			if len(m.Content) > 4096 {
				m.Content = m.Content[:4096]
				m.ContentTruncated = true
			}
			if len(res.Preview) < 10 {
				res.Preview = append(res.Preview, m)
			}
			lastPreview = append(lastPreview, m)
			if len(lastPreview) > 10 {
				lastPreview = lastPreview[1:]
			}
			templateInput := text
			if len(templateInput) > 512 {
				templateInput = templateInput[:512]
				res.AggregationTruncated = true
			}
			template := numberPattern.ReplaceAllString(timestampPattern.ReplaceAllString(templateInput, "<time>"), "<n>")
			if len(template) > 512 {
				template = template[:512]
			}
			if c := clusters[template]; c != nil {
				c.Count++
				c.Last = m
			} else if len(clusters) < 100 {
				clusters[template] = &LogCluster{Template: template, Count: 1, First: m, Last: m}
			} else {
				res.AggregationTruncated = true
			}
			if !timestamp.IsZero() {
				bucket := timestamp.Format("2006-01-02T15:04Z07:00")
				if _, yes := res.Histogram[bucket]; yes || len(res.Histogram) < 2048 {
					res.Histogram[bucket]++
				} else {
					res.AggregationTruncated = true
				}
			}
			for _, match := range tracePattern.FindAllStringSubmatch(text, -1) {
				if _, yes := res.Traces[match[1]]; yes || len(res.Traces) < 4096 {
					res.Traces[match[1]]++
				} else {
					res.AggregationTruncated = true
				}
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	after, e := f.Stat()
	if e != nil {
		return res, e
	}
	current, e := os.Stat(input)
	if e != nil || current.Size() != before.Size() || !current.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return res, errors.New("source_changed during scan")
	}
	if e = out.Close(); e != nil {
		return res, e
	}
	if e = os.Rename(output+".part", output); e != nil {
		return res, e
	}
	for _, m := range lastPreview {
		if len(res.Preview) == 0 || m.Line > res.Preview[len(res.Preview)-1].Line {
			res.Preview = append(res.Preview, m)
		}
	}
	for _, c := range clusters {
		res.Clusters = append(res.Clusters, *c)
	}
	sort.Slice(res.Clusters, func(i, j int) bool {
		if res.Clusters[i].Count == res.Clusters[j].Count {
			return res.Clusters[i].First.Line < res.Clusters[j].First.Line
		}
		return res.Clusters[i].Count > res.Clusters[j].Count
	})
	res.SourceSHA256 = hex.EncodeToString(sourceHash.Sum(nil))
	if opts.ExpectedSourceSHA256 != "" {
		res.SourceSHA256 = opts.ExpectedSourceSHA256
	}
	res.ResultSHA256 = hex.EncodeToString(resultHash.Sum(nil))
	res.ResultBytes = writer.N
	res.Status = "completed"
	res.ScanComplete = res.BytesScanned == res.TotalBytes
	res.MatchCountExact = res.ScanComplete && res.UnparsedRecords == 0
	res.ResultSetComplete = res.MatchCountExact
	res.PreviewTruncated = res.MatchCount > int64(len(res.Preview))
	return res, nil
}

type quotaWriter struct {
	Writer   io.Writer
	Limit, N int64
	Dir      string
	checked  int64
}

func (w *quotaWriter) Write(b []byte) (int, error) {
	if w.Dir != "" && (w.N == 0 || w.N-w.checked >= 1<<20) {
		w.checked = w.N
		if ResultBudget(w.Dir) < int64(len(b)) {
			return 0, errors.New("cache/disk budget exhausted during streaming operation")
		}
	}

	if w.N+int64(len(b)) > w.Limit {
		return 0, fmt.Errorf("result set exceeds disk quota %d", w.Limit)
	}
	n, e := w.Writer.Write(b)
	w.N += int64(n)
	return n, e
}

// BoundOptions normalizes explicit bounds to UTC instants while the timezone
// still controls timestamp-less-zone records. Job bounds are UTC by contract.
func BoundOptions(opts ScanOptions, jobStart, jobEnd string) (ScanOptions, error) {
	loc := time.UTC
	var e error
	if opts.Timezone != "" {
		loc, e = time.LoadLocation(opts.Timezone)
		if e != nil {
			return opts, e
		}
	}
	values := []*string{&opts.StartTime, &opts.EndTime}
	jobs := []string{jobStart, jobEnd}
	for i, v := range values {
		explicit := *v != ""
		if !explicit {
			*v = jobs[i]
		}
		if *v == "" {
			continue
		}
		zone := loc
		if !explicit {
			zone = time.UTC
		}
		t, ok := ParseTimestamp(*v, zone)
		if !ok {
			return opts, errors.New("invalid analysis time bound")
		}
		if jobs[i] != "" {
			bound, ok := ParseTimestamp(jobs[i], time.UTC)
			if !ok {
				return opts, errors.New("invalid job bound")
			}
			if i == 0 && t.Before(bound) || i == 1 && t.After(bound) {
				return opts, errors.New("analysis extends outside job time window")
			}
		}
		*v = t.UTC().Format(time.RFC3339Nano)
	}
	if opts.StartTime != "" && opts.EndTime != "" {
		a, _ := ParseTimestamp(opts.StartTime, time.UTC)
		b, _ := ParseTimestamp(opts.EndTime, time.UTC)
		if a.After(b) {
			return opts, errors.New("reversed analysis time window")
		}
	}
	return opts, nil
}

// BudgetWriter rechecks disk/cache headroom during concurrent streaming writes.
func BudgetWriter(writer io.Writer, dir string, limit int64) io.Writer {
	return &quotaWriter{Writer: writer, Dir: dir, Limit: limit}
}
