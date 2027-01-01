package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func diagnosisToolsForOwner(u *model.User) []diagnosis.ToolDefinition {
	out := []diagnosis.ToolDefinition{}
	for _, tool := range diagnosis.ToolCatalog() {
		if strings.HasPrefix(tool.Name, "compare_") && !u.HasPermission(model.PermDiffView) {
			continue
		}
		out = append(out, tool)
	}
	return out
}

func diagnosisRelativeDir(value string) (string, error) {
	if strings.Contains(value, "\\") || strings.Contains(value, ":") || strings.HasPrefix(value, "/") {
		return "", errors.New("use an archive-relative directory")
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".." {
			return "", errors.New("parent traversal is not allowed")
		}
	}
	value = path.Clean(value)
	if value == "." {
		return "", nil
	}
	return value, nil
}

func underDiagnosisDir(file, dir string) bool { return dir == "" || strings.HasPrefix(file, dir+"/") }

func diagnosisFileCatalog(req diagnosis.ToolRequest, allowed []string, files []*model.LogFileItem) (json.RawMessage, error) {
	dir, err := diagnosisRelativeDir(req.Path)
	if err != nil {
		return nil, err
	}
	if req.Offset < 0 || req.Limit < 0 || req.Limit > 200 || len(req.Query) > 256 || len(req.Pattern) > 256 {
		return nil, errors.New("invalid catalog pagination or filter; limit 1..200, offset >=0, filters <=256 bytes")
	}
	limit := req.Limit
	if limit == 0 {
		limit = 100
	}
	pattern, query := req.Pattern, req.Query
	if !req.CaseSensitive {
		pattern, query = strings.ToLower(pattern), strings.ToLower(query)
	}
	if pattern != "" {
		if _, err := diagnosis.CompileFilePattern(pattern); err != nil {
			if _, pErr := path.Match(pattern, ""); pErr != nil {
				return nil, fmt.Errorf("invalid file glob: %w", err)
			}
		}
	}
	metadata := map[string]*model.LogFileItem{}
	for _, f := range files {
		metadata[f.RelativePath] = f
	}
	entries := map[string]map[string]any{}
	for _, file := range allowed {
		if !underDiagnosisDir(file, dir) {
			continue
		}
		rel := file
		if dir != "" {
			rel = strings.TrimPrefix(file, dir+"/")
		}
		if req.Name == "list_directory" && !req.Recursive && strings.Contains(rel, "/") {
			name := strings.SplitN(rel, "/", 2)[0]
			p := name
			if dir != "" {
				p = dir + "/" + name
			}
			entries[p] = map[string]any{"path": p, "name": name, "is_directory": true}
			continue
		}
		candidate := file
		if !req.CaseSensitive {
			candidate = strings.ToLower(candidate)
		}
		if query != "" && !strings.Contains(candidate, query) {
			continue
		}
		if pattern != "" {
			a := diagnosis.MatchFilePattern(pattern, candidate)
			b := diagnosis.MatchFilePattern(pattern, path.Base(candidate))
			if !a && !b {
				pa, _ := path.Match(pattern, candidate)
				pb, _ := path.Match(pattern, path.Base(candidate))
				if !pa && !pb {
					continue
				}
			}
		}
		entry := map[string]any{"path": file, "name": path.Base(file), "is_directory": false}
		if f := metadata[file]; f != nil {
			entry["size"], entry["modified_at"] = f.Size, f.ModTime
		}
		entries[file] = entry
	}
	keys := []string{}
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	start := req.Offset
	if start > len(keys) {
		start = len(keys)
	}
	end := start + limit
	if end > len(keys) {
		end = len(keys)
	}
	page := []map[string]any{}
	bytes := 0
	for n, key := range keys[start:end] {
		data, _ := json.Marshal(entries[key])
		if bytes+len(data) > 48000 {
			end = start + n
			break
		}
		bytes += len(data)
		page = append(page, entries[key])
	}
	return json.Marshal(map[string]any{"entries": page, "total": len(keys), "has_more": end < len(keys), "next_offset": end, "scope": "assigned component files; synthesis uses workflow union; catalog only, no content scanned"})
}

func diagnosisSearchQuery(j *model.DiagnosisJob, req diagnosis.ToolRequest, files []string) (model.SearchQuery, map[string]any, error) {
	q := model.SearchQuery{ArchiveID: j.ArchiveID, Keyword: req.Query, Terms: req.Terms, Operator: strings.ToUpper(req.Operator), IsRegex: req.IsRegex, CaseSensitive: req.CaseSensitive, WholeWord: req.WholeWord, Level: strings.ToUpper(req.Level), Page: req.Page, PageSize: req.Limit}
	for _, term := range req.Terms {
		if strings.TrimSpace(term) == "" {
			return q, nil, errors.New("terms must contain nonempty keywords")
		}
	}
	// Preserve query as one literal/regex instead of invoking the browser's
	// legacy implicit "a | b" keyword splitting convention.
	if len(q.Terms) == 0 && strings.TrimSpace(req.Query) != "" {
		q.Terms = []string{req.Query}
	}
	if len(req.Query) > 256 || len(req.Terms) > 8 || req.FileOffset < 0 || req.FileOffset >= len(files) || q.Page < 0 || q.Page > 1000 || q.PageSize < 0 || q.PageSize > 20 {
		return q, nil, errors.New("invalid search parameters; query <=256 bytes, terms <=8, page 1..1000, limit 1..20; file_offset must address this scope")
	}
	if q.Operator != "" && q.Operator != "AND" && q.Operator != "OR" {
		return q, nil, errors.New("operator must be AND or OR")
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 20
	}
	q.Limit = q.PageSize
	if q.Level == "" {
		q.Level = "ALL"
	}
	switch q.Level {
	case "ALL", "DEBUG", "INFO", "WARN", "ERROR", "CRITICAL", "FATAL":
	default:
		return q, nil, errors.New("unsupported level")
	}
	for _, term := range q.NormalizedTerms() {
		if len(term) > 256 {
			return q, nil, errors.New("term exceeds 256 bytes")
		}
		if q.IsRegex {
			if _, err := regexp.Compile(term); err != nil {
				return q, nil, fmt.Errorf("invalid regular expression: %w", err)
			}
		}
	}
	var err error
	q.StartTime, q.EndTime, err = diagnosisTimeBounds(j, req.StartTime, req.EndTime)
	if err != nil {
		return q, nil, err
	}
	end := req.FileOffset + 512
	if end > len(files) {
		end = len(files)
	}
	q.FilePaths = files[req.FileOffset:end]
	q.ExactFilePaths = true
	meta := map[string]any{"scope": "authorized component files; synthesis uses workflow union", "scope_file_count": len(files), "file_offset": req.FileOffset, "batch_file_count": len(q.FilePaths), "has_more_files": end < len(files)}
	if end < len(files) {
		meta["next_file_offset"] = end
	}
	return q, meta, nil
}

func diagnosisTimeBounds(j *model.DiagnosisJob, start, end string) (string, string, error) {
	if start == "" {
		start = j.WindowStart
	}
	if end == "" {
		end = j.WindowEnd
	}
	lo, err := parseUserTimeString(start, false)
	if err != nil {
		return "", "", err
	}
	hi, err := parseUserTimeString(end, true)
	if err != nil {
		return "", "", err
	}
	jobLo, err := parseUserTimeString(j.WindowStart, false)
	if err != nil {
		return "", "", err
	}
	jobHi, err := parseUserTimeString(j.WindowEnd, true)
	if err != nil {
		return "", "", err
	}
	if !jobLo.IsZero() && (lo.IsZero() || lo.Before(jobLo)) || !jobHi.IsZero() && (hi.IsZero() || hi.After(jobHi)) {
		return "", "", errors.New("requested time range exceeds job window")
	}
	if !lo.IsZero() && !hi.IsZero() && lo.After(hi) {
		return "", "", errors.New("start_time exceeds end_time")
	}
	return start, end, nil
}

// Diff operations reference physical line numbers in separately registered
// evidence. LCS is bounded to two 100-line windows, not a whole-file equality test.
type diagnosisDiffLine struct {
	Op string `json:"op"`
	A  int    `json:"a,omitempty"`
	B  int    `json:"b,omitempty"`
}

func diagnosisLineDiff(a, b []string, startA, startB int) []diagnosisDiffLine {
	dp := make([][]int, len(a)+1)
	for n := range dp {
		dp[n] = make([]int, len(b)+1)
	}
	for x := len(a) - 1; x >= 0; x-- {
		for y := len(b) - 1; y >= 0; y-- {
			if a[x] == b[y] {
				dp[x][y] = 1 + dp[x+1][y+1]
			} else {
				dp[x][y] = max(dp[x+1][y], dp[x][y+1])
			}
		}
	}
	out := []diagnosisDiffLine{}
	x, y := 0, 0
	for x < len(a) || y < len(b) {
		if x < len(a) && y < len(b) && a[x] == b[y] {
			out = append(out, diagnosisDiffLine{"equal", startA + x, startB + y})
			x++
			y++
		} else if x < len(a) && (y == len(b) || dp[x+1][y] >= dp[x][y+1]) {
			out = append(out, diagnosisDiffLine{Op: "remove", A: startA + x})
			x++
		} else {
			out = append(out, diagnosisDiffLine{Op: "add", B: startB + y})
			y++
		}
	}
	return out
}

func (s *Server) diagnosisDiff(ctx context.Context, j *model.DiagnosisJob, i model.DiagnosisIssue, archive *model.LogArchive, req diagnosis.ToolRequest, allowed []string, files []*model.LogFileItem) ([]model.DiagnosisEvidence, map[string]any, string, error) {
	permitted := map[string]bool{}
	for _, f := range allowed {
		permitted[f] = true
	}
	if req.Name == "compare_files" {
		if !permitted[req.File] || !permitted[req.FileB] {
			return nil, nil, "", errors.New("both files must be inside assigned component scope")
		}
		if req.StartLine == 0 {
			req.StartLine = 1
		}
		if req.StartLineB == 0 {
			req.StartLineB = 1
		}
		if req.LineCount == 0 {
			req.LineCount = 100
		}
		if req.StartLine < 1 || req.StartLine > 10000000 || req.StartLineB < 1 || req.StartLineB > 10000000 || req.LineCount < 1 || req.LineCount > 100 {
			return nil, nil, "", errors.New("invalid diff line window")
		}
		a, moreA, err := s.readDiagnosisLines(ctx, archive, req.File, req.StartLine)
		if err != nil {
			return nil, nil, "", err
		}
		b, moreB, err := s.readDiagnosisLines(ctx, archive, req.FileB, req.StartLineB)
		if err != nil {
			return nil, nil, "", err
		}
		if len(a) > req.LineCount {
			a, moreA = a[:req.LineCount], true
		}
		if len(b) > req.LineCount {
			b, moreB = b[:req.LineCount], true
		}
		left, right := strings.Join(a, "\n"), strings.Join(b, "\n")
		if len(left)+len(right) > 48000 {
			return nil, nil, "", errors.New("diff windows exceed 48 KiB; reduce line_count")
		}
		samples := []model.DiagnosisEvidence{}
		if len(a) > 0 {
			samples = append(samples, newDiagnosisEvidence(i.ID, req.File, int64(req.StartLine), int64(req.StartLine+len(a)-1), left))
		}
		if len(b) > 0 {
			samples = append(samples, newDiagnosisEvidence(i.ID, req.FileB, int64(req.StartLineB), int64(req.StartLineB+len(b)-1), right))
		}
		return samples, map[string]any{"operations": diagnosisLineDiff(a, b, req.StartLine, req.StartLineB), "left_file": req.File, "right_file": req.FileB, "left_has_more": moreA, "right_has_more": moreB, "next_start_line": req.StartLine + len(a), "next_start_line_b": req.StartLineB + len(b)}, "exact diff of bounded physical line windows only; empty windows or equal samples do not establish whole-file equality", nil
	}
	var report *model.DiffReport
	var err error
	if req.Name == "compare_time_ranges" {
		if !permitted[req.File] {
			return nil, nil, "", errors.New("file outside assigned component scope")
		}
		if req.StartTime == "" && req.EndTime == "" || req.StartTimeB == "" && req.EndTimeB == "" {
			return nil, nil, "", errors.New("both comparison windows require an explicit time bound")
		}
		a, b, e := diagnosisTimeBounds(j, req.StartTime, req.EndTime)
		if e != nil {
			return nil, nil, "", e
		}
		c, d, e := diagnosisTimeBounds(j, req.StartTimeB, req.EndTimeB)
		if e != nil {
			return nil, nil, "", e
		}
		report, err = s.CompareFileTimeRangesWithOptionsContext(ctx, j.ArchiveID, req.File, a, b, c, d, nil)
	} else {
		left, e := diagnosisRelativeDir(req.Path)
		if e != nil {
			return nil, nil, "", e
		}
		right, e := diagnosisRelativeDir(req.PathB)
		if e != nil {
			return nil, nil, "", e
		}
		for _, dir := range []string{left, right} {
			found := false
			for _, f := range files {
				if f.IsDirectory || model.IsInternalIndexFile(f.RelativePath) || model.IsChatContextMedia(f.RelativePath) || !underDiagnosisDir(f.RelativePath, dir) {
					continue
				}
				if !permitted[f.RelativePath] {
					return nil, nil, "", errors.New("directory contains files outside assigned component scope; compare authorized files individually")
				}
				found = true
			}
			if !found {
				return nil, nil, "", errors.New("comparison directory has no authorized files")
			}
		}
		root, cleanup, e := s.diagnosisConfigRoot(ctx, archive, files, left, right)
		if e != nil {
			return nil, nil, "", e
		}
		defer cleanup()
		report, err = s.compareArchiveScopesWithConfigRoots(ctx, j.ArchiveID, left, j.ArchiveID, right, nil, root, root, permitted)
	}
	if err != nil {
		return nil, nil, "", err
	}
	if err = ctx.Err(); err != nil {
		return nil, nil, "", err
	}
	// Reports are derived analysis, not new raw evidence. Verify samples using
	// read_log_context before citing a claim; do not fabricate line locations.
	locationsOmitted := false
	cleanLocation := func(value string) string {
		if filepath.IsAbs(value) {
			if rel, e := filepath.Rel(archive.ExtractPath, value); e == nil {
				value = filepath.ToSlash(rel)
			}
		}
		if permitted[value] {
			return value
		}
		if value != "" {
			locationsOmitted = true
		}
		return ""
	}
	cleanTemplate := func(t *model.LogTemplate) {
		t.SampleFile = cleanLocation(t.SampleFile)
		if t.SampleFile == "" {
			t.SampleLine = 0
		}
		clean := []string{}
		for _, file := range t.Files {
			if value := cleanLocation(file); value != "" {
				clean = append(clean, value)
			}
		}
		t.Files = clean
	}
	for n := range report.NewTemplates {
		cleanTemplate(&report.NewTemplates[n])
	}
	for n := range report.SurgingTemplates {
		cleanTemplate(&report.SurgingTemplates[n].LogTemplate)
	}
	data, err := json.Marshal(report)
	if err != nil {
		return nil, nil, "", err
	}
	details := map[string]any{"report": report, "report_truncated": false, "sample_locations_omitted": locationsOmitted, "analyzed_at": time.Now().UTC()}
	if len(data) > 48000 {
		details["report"] = map[string]any{"summary_text": report.SummaryText, "total_files_a": report.TotalFilesA, "total_files_b": report.TotalFilesB, "total_lines_a": report.TotalLinesA, "total_lines_b": report.TotalLinesB, "severity_a": report.SeverityA, "severity_b": report.SeverityB}
		details["report_truncated"] = true
	}
	return nil, details, "existing pattern/configuration diff analysis; derived report is not raw evidence; verify samples by read_log_context; template mining may sample files", nil
}

// The shared directory diff engine reads configs locally. For Worker-owned
// archives, stage only the authorized small files selected by both scopes;
// never interpret the Worker's absolute extract path on the Manager.
func (s *Server) diagnosisConfigRoot(ctx context.Context, a *model.LogArchive, files []*model.LogFileItem, left, right string) (string, func(), error) {
	noop := func() {}
	if a.StorageNodeIP == "" || a.StorageNodePort <= 0 || a.StorageNodeID == "manager_primary" {
		return a.ExtractPath, noop, nil
	}
	selected := []string{}
	var total int64
	for _, f := range files {
		if f.IsDirectory || model.IsInternalIndexFile(f.RelativePath) || model.IsChatContextMedia(f.RelativePath) || (!underDiagnosisDir(f.RelativePath, left) && !underDiagnosisDir(f.RelativePath, right)) {
			continue
		}
		if f.Size > 4<<20 {
			continue
		} // Existing config parser also skips files >4 MiB.
		if f.Size < 0 {
			return "", noop, errors.New("invalid remote file size")
		}
		if _, err := diagnosisRelativeDir(f.RelativePath); err != nil {
			return "", noop, err
		}
		total += f.Size
		selected = append(selected, f.RelativePath)
	}
	if total > 32<<20 || len(selected) > 256 {
		return "", noop, errors.New("remote configuration diff exceeds 32 MiB/256 files; narrow directory scopes")
	}
	root, err := os.MkdirTemp("", "diagnosis-config-diff-")
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.RemoveAll(root) }
	var stagedBytes int64
	for _, file := range selected {
		if err = ctx.Err(); err != nil {
			cleanup()
			return "", noop, err
		}
		source, _, release, e := s.resolveSingleLogFile(ctx, a, file)
		if e != nil {
			cleanup()
			return "", noop, e
		}
		target := filepath.Join(root, filepath.FromSlash(file))
		err = os.MkdirAll(filepath.Dir(target), 0700)
		if err == nil {
			var in *os.File
			in, err = os.Open(source)
			if err == nil {
				var out *os.File
				out, err = os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
				if err == nil {
					var size int64
					size, err = io.Copy(out, io.LimitReader(in, (4<<20)+1))
					stagedBytes += size
					closeErr := out.Close()
					if err == nil {
						err = closeErr
					}
					if size > 4<<20 {
						err = errors.New("remote configuration file changed or exceeds 4 MiB")
					}
					if stagedBytes > 32<<20 {
						err = errors.New("remote configuration files changed or exceed 32 MiB staging budget")
					}
				}
				_ = in.Close()
			}
		}
		if release != nil {
			release()
		}
		if err != nil {
			cleanup()
			return "", noop, err
		}
	}
	return root, cleanup, nil
}
