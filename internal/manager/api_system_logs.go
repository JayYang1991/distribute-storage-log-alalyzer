package manager

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/loghub"
	"dist-log-analyzer/internal/model"
)

const (
	defaultExecutorTailBytes = 128 * 1024
	maxExecutorTailBytes     = 2 * 1024 * 1024
	maxClientLogBatch        = 100
)

func (s *Server) getLogHub() *loghub.Hub {
	s.logHubMu.Lock()
	defer s.logHubMu.Unlock()
	if s.logHub == nil {
		s.logHub = loghub.New(loghub.DefaultCapacity)
	}
	return s.logHub
}

func (s *Server) recordSystemLog(level, component, source, message, detail string) {
	if s == nil {
		return
	}
	s.getLogHub().Publish(loghub.Entry{
		Level:     level,
		Component: component,
		Source:    source,
		Message:   message,
		Detail:    detail,
	})
}

func (s *Server) recordJobLog(level, component, runtimeID, jobID, runID, message, detail string) {
	if s == nil {
		return
	}
	src := "manager"
	if strings.TrimSpace(runtimeID) != "" {
		if runtimeID == "builtin" {
			src = "executor:builtin"
		} else {
			src = "runtime:" + strings.TrimSpace(runtimeID)
		}
	}
	s.getLogHub().Publish(loghub.Entry{
		Level:     level,
		Component: component,
		Source:    src,
		RuntimeID: strings.TrimSpace(runtimeID),
		JobID:     strings.TrimSpace(jobID),
		RunID:     strings.TrimSpace(runID),
		Message:   message,
		Detail:    detail,
	})
}

func (s *Server) requireSystemLogView(w http.ResponseWriter, r *http.Request) (*model.User, bool) {
	u, err := s.authenticate(r)
	if err != nil || u == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return nil, false
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditView) {
		http.Error(w, "缺少查看系统日志权限 (audit:view)", http.StatusForbidden)
		return nil, false
	}
	return u, true
}

// statusLogWriter preserves http.Flusher and http.Hijacker for SSE and streaming handlers.
type statusLogWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusLogWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusLogWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusLogWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusLogWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, fmt.Errorf("hijacker unsupported")
}

func (w *statusLogWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) httpLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		sw := &statusLogWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if rec := recover(); rec != nil {
				stack := string(debug.Stack())
				s.recordSystemLog(
					"ERROR",
					"http",
					"manager",
					fmt.Sprintf("HTTP PANIC %s %s: %v", r.Method, r.URL.Path, rec),
					stack,
				)
				if !sw.wrote {
					sw.Header().Set("Content-Type", "application/json; charset=utf-8")
					sw.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(sw).Encode(map[string]string{
						"error": "内部服务异常，详情已记录至系统日志中心",
					})
				}
				return
			}
			status := sw.status
			durMs := time.Since(start).Milliseconds()
			path := r.URL.Path
			// Avoid noisy feedback loops from the log viewer polling itself on 401/403.
			if strings.HasPrefix(path, "/api/logs/") && status < 500 {
				return
			}
			if status >= 500 {
				s.recordSystemLog(
					"ERROR",
					"http",
					"manager",
					fmt.Sprintf("HTTP %d %s %s (%dms) ip=%s", status, r.Method, path, durMs, getClientIP(r)),
					"",
				)
			} else if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests {
				s.recordSystemLog(
					"WARN",
					"http",
					"manager",
					fmt.Sprintf("HTTP %d %s %s (%dms) ip=%s", status, r.Method, path, durMs, getClientIP(r)),
					"",
				)
			} else if status >= 400 && (strings.HasPrefix(path, "/api/cluster/") || strings.HasPrefix(path, "/api/ha/") || strings.HasPrefix(path, "/api/diagnosis/client/")) {
				s.recordSystemLog(
					"WARN",
					"http",
					"manager",
					fmt.Sprintf("HTTP %d %s %s (%dms) ip=%s", status, r.Method, path, durMs, getClientIP(r)),
					"",
				)
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

func parseLogFilterFromQuery(r *http.Request) loghub.Filter {
	q := r.URL.Query()
	afterSeq, _ := strconv.ParseUint(strings.TrimSpace(q.Get("after_seq")), 10, 64)
	if afterSeq == 0 {
		if h := strings.TrimSpace(r.Header.Get("Last-Event-ID")); h != "" {
			afterSeq, _ = strconv.ParseUint(h, 10, 64)
		}
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	if limit <= 0 {
		limit = 300
	}
	if limit > loghub.DefaultCapacity {
		limit = loghub.DefaultCapacity
	}
	regexVal := strings.TrimSpace(q.Get("regex"))
	return loghub.Filter{
		Level:     q.Get("level"),
		Component: q.Get("component"),
		Source:    q.Get("source"),
		RuntimeID: q.Get("runtime_id"),
		JobID:     q.Get("job_id"),
		RunID:     q.Get("run_id"),
		Query:     q.Get("q"),
		Regex:     regexVal == "1" || strings.EqualFold(regexVal, "true"),
		AfterSeq:  afterSeq,
		Limit:     limit,
	}
}

func (s *Server) handleSystemLogEntries(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}
	filter := parseLogFilterFromQuery(r)
	entries, stats, err := s.getLogHub().Query(filter)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"entries":    entries,
		"stats":      stats,
		"latest_seq": stats.LatestSeq,
	})
}

func (s *Server) handleSystemLogStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	filter := parseLogFilterFromQuery(r)
	// Subscribe before replaying backlog so no entry is missed between Query and Subscribe.
	subFilter := filter
	subFilter.AfterSeq = 0
	liveCh, unsub, err := s.getLogHub().Subscribe(subFilter)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Send initial backlog or delta since after_seq.
	backlog, stats, _ := s.getLogHub().Query(filter)
	var lastSeq uint64
	if initRaw, mErr := json.Marshal(map[string]interface{}{
		"stats":      stats,
		"latest_seq": stats.LatestSeq,
	}); mErr == nil {
		_, _ = fmt.Fprintf(w, "event: stats\ndata: %s\n\n", initRaw)
	}
	for _, entry := range backlog {
		raw, mErr := json.Marshal(entry)
		if mErr != nil {
			continue
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", entry.Seq, raw); err != nil {
			return
		}
		if entry.Seq > lastSeq {
			lastSeq = entry.Seq
		}
	}
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	statsTick := time.NewTicker(5 * time.Second)
	defer statsTick.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ServerContext().Done():
			return
		case entry := <-liveCh:
			if entry.Seq <= lastSeq || (filter.AfterSeq > 0 && entry.Seq <= filter.AfterSeq) {
				continue
			}
			raw, mErr := json.Marshal(entry)
			if mErr != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", entry.Seq, raw); err != nil {
				return
			}
			lastSeq = entry.Seq
			flusher.Flush()
		case <-statsTick.C:
			st := s.getLogHub().Stats()
			if raw, mErr := json.Marshal(map[string]interface{}{"stats": st, "latest_seq": st.LatestSeq}); mErr == nil {
				if _, err := fmt.Fprintf(w, "event: stats\ndata: %s\n\n", raw); err != nil {
					return
				}
				flusher.Flush()
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

type logRuntimeSource struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Online       bool     `json:"online"`
	Approved     bool     `json:"approved"`
	Groups       []string `json:"groups,omitempty"`
	Executors    []string `json:"executors,omitempty"`
	RunningRuns  int      `json:"running_runs"`
	TotalRuns    int      `json:"total_runs"`
	ErrorLogs    int      `json:"error_logs"`
	WarnLogs     int      `json:"warn_logs"`
	LastSeen     string   `json:"last_seen,omitempty"`
	BuiltinModel bool     `json:"builtin_model,omitempty"`
}

type logExecutorRunSummary struct {
	JobID       string `json:"job_id"`
	RunID       string `json:"run_id"`
	IssueID     string `json:"issue_id"`
	RuntimeID   string `json:"runtime_id"`
	RuntimeName string `json:"runtime_name"`
	AgentID     string `json:"agent_id"`
	Executor    string `json:"executor"`
	Status      string `json:"status"`
	Symptom     string `json:"symptom"`
	OutputBytes int    `json:"output_bytes"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

func (s *Server) handleSystemLogSources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}

	stats := s.getLogHub().Stats()
	rtMap := make(map[string]*logRuntimeSource)
	rtMap["builtin"] = &logRuntimeSource{
		ID:           "builtin",
		Name:         "Manager 内置模型执行器",
		Online:       true,
		Approved:     true,
		Executors:    []string{"builtin"},
		BuiltinModel: true,
	}

	now := time.Now().UTC()
	if s.store != nil {
		if rts, err := s.store.ListDiagnosisRuntimes(); err == nil {
			for _, rt := range rts {
				execIDs := make([]string, 0, len(rt.Agents))
				for _, ag := range rt.Agents {
					if ag.ID != "" {
						execIDs = append(execIDs, ag.ID)
					}
				}
				online := !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
				lastSeen := ""
				if !rt.LastSeen.IsZero() {
					lastSeen = rt.LastSeen.UTC().Format(time.RFC3339)
				}
				rtMap[rt.ID] = &logRuntimeSource{
					ID:        rt.ID,
					Name:      firstNonEmpty(rt.Name, rt.ID),
					Online:    online,
					Approved:  rt.Approved,
					Groups:    rt.Groups,
					Executors: execIDs,
					LastSeen:  lastSeen,
				}
			}
		}
	}

	// Count error/warn logs per runtime from the in-memory ring.
	if entries, _, err := s.getLogHub().Query(loghub.Filter{Level: "WARN+", Limit: loghub.DefaultCapacity}); err == nil {
		for _, e := range entries {
			rid := e.RuntimeID
			if rid == "" && strings.HasPrefix(e.Source, "runtime:") {
				rid = strings.TrimPrefix(e.Source, "runtime:")
			} else if rid == "" && e.Source == "executor:builtin" {
				rid = "builtin"
			}
			if rid == "" {
				continue
			}
			rs := rtMap[rid]
			if rs == nil {
				rs = &logRuntimeSource{ID: rid, Name: rid}
				rtMap[rid] = rs
			}
			if e.Level == "ERROR" {
				rs.ErrorLogs++
			} else if e.Level == "WARN" {
				rs.WarnLogs++
			}
		}
	}

	runs := make([]logExecutorRunSummary, 0)
	if s.store != nil {
		if jobs, err := s.store.ListDiagnoses(); err == nil {
			for _, job := range jobs {
				for _, run := range job.Runs {
					rid := strings.TrimSpace(run.RuntimeID)
					if rid == "" {
						rid = "builtin"
					}
					if _, exists := rtMap[rid]; !exists {
						rtMap[rid] = &logRuntimeSource{
							ID:           rid,
							Name:         rid,
							BuiltinModel: rid == "builtin",
						}
					}
					rs := rtMap[rid]
					rs.TotalRuns++
					if run.Status == "running" {
						rs.RunningRuns++
					}
					started := ""
					if !run.StartedAt.IsZero() {
						started = run.StartedAt.UTC().Format(time.RFC3339)
					}
					completed := ""
					if !run.CompletedAt.IsZero() {
						completed = run.CompletedAt.UTC().Format(time.RFC3339)
					}
					execName := strings.TrimSpace(run.ExecutorKind)
					if execName == "" {
						if rid == "builtin" {
							execName = "builtin"
						} else {
							execName = "agent-cli"
						}
					}
					agentID := ""
					runErr := ""
					for _, iss := range job.Issues {
						if iss.ID == run.IssueID {
							agentID = iss.AgentID
							runErr = iss.Error
							break
						}
					}
					runs = append(runs, logExecutorRunSummary{
						JobID:       job.ID,
						RunID:       run.ID,
						IssueID:     run.IssueID,
						RuntimeID:   rid,
						RuntimeName: rs.Name,
						AgentID:     agentID,
						Executor:    execName,
						Status:      run.Status,
						Symptom:     truncateChatText(strings.TrimSpace(job.Symptom), 80),
						OutputBytes: len(run.Output),
						Error:       truncateChatText(strings.TrimSpace(runErr), 240),
						StartedAt:   started,
						CompletedAt: completed,
					})
				}
			}
		}
	}
	// Running first, then newest started_at descending.
	sort.Slice(runs, func(i, j int) bool {
		ri := runs[i].Status == "running"
		rj := runs[j].Status == "running"
		if ri != rj {
			return ri
		}
		if runs[i].StartedAt != runs[j].StartedAt {
			return runs[i].StartedAt > runs[j].StartedAt
		}
		return runs[i].RunID > runs[j].RunID
	})
	if len(runs) > 120 {
		runs = runs[:120]
	}

	runtimes := make([]logRuntimeSource, 0, len(rtMap))
	for _, rs := range rtMap {
		runtimes = append(runtimes, *rs)
	}
	sort.Slice(runtimes, func(i, j int) bool {
		if runtimes[i].RunningRuns != runtimes[j].RunningRuns {
			return runtimes[i].RunningRuns > runtimes[j].RunningRuns
		}
		if runtimes[i].Online != runtimes[j].Online {
			return runtimes[i].Online
		}
		if runtimes[i].BuiltinModel != runtimes[j].BuiltinModel {
			return runtimes[i].BuiltinModel
		}
		return runtimes[i].ID < runtimes[j].ID
	})

	nodes := make([]map[string]interface{}, 0)
	if s.store != nil {
		if list, err := s.store.ListNodes(); err == nil {
			for _, n := range list {
				nodes = append(nodes, map[string]interface{}{
					"id":        n.ID,
					"name":      n.Name,
					"ip":        n.IP,
					"status":    n.Status,
					"last_seen": n.LastHeartbeat,
				})
			}
		}
	}

	components := make([]string, 0, len(stats.ByComponent))
	for k := range stats.ByComponent {
		components = append(components, k)
	}
	sort.Strings(components)

	sources := make([]string, 0, len(stats.BySource))
	for k := range stats.BySource {
		sources = append(sources, k)
	}
	sort.Strings(sources)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"stats":      stats,
		"runtimes":   runtimes,
		"runs":       runs,
		"nodes":      nodes,
		"components": components,
		"sources":    sources,
	})
}

func runIssueMeta(job *model.DiagnosisJob, issueID string) (agentID, errMsg string) {
	if job == nil {
		return "", ""
	}
	for _, iss := range job.Issues {
		if iss.ID == issueID {
			return iss.AgentID, iss.Error
		}
	}
	return "", ""
}

func (s *Server) handleExecutorLogTail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}
	jobID := strings.TrimSpace(r.URL.Query().Get("job_id"))
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	if jobID == "" || runID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "job_id and run_id are required"})
		return
	}
	tailBytes, _ := strconv.Atoi(r.URL.Query().Get("tail_bytes"))
	if tailBytes <= 0 {
		tailBytes = defaultExecutorTailBytes
	}
	if tailBytes > maxExecutorTailBytes {
		tailBytes = maxExecutorTailBytes
	}
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务不存在"})
		return
	}
	for _, run := range job.Runs {
		if run.ID != runID {
			continue
		}
		agentID, runErr := runIssueMeta(job, run.IssueID)
		out := run.Output
		truncated := false
		offset := 0
		if len(out) > tailBytes {
			offset = len(out) - tailBytes
			out = out[offset:]
			truncated = true
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"job_id":       job.ID,
			"run_id":       run.ID,
			"runtime_id":   firstNonEmpty(run.RuntimeID, "builtin"),
			"agent_id":     agentID,
			"executor":     run.ExecutorKind,
			"status":       run.Status,
			"error":        runErr,
			"output":       loghub.RedactSecrets(out),
			"offset":       offset,
			"total_bytes":  len(run.Output),
			"truncated":    truncated,
			"started_at":   run.StartedAt,
			"completed_at": run.CompletedAt,
		})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "执行器运行记录不存在"})
}

func (s *Server) handleExecutorLogStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	jobID := strings.TrimSpace(r.URL.Query().Get("job_id"))
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	runtimeID := strings.TrimSpace(r.URL.Query().Get("runtime_id"))
	if jobID == "" && runID == "" && runtimeID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "需要提供 runtime_id 或 job_id+run_id"})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sendSSE := func(ev string, payload interface{}) bool {
		raw, err := json.Marshal(payload)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// Mode 1: Stream a specific executor Run's incremental output.
	if jobID != "" && runID != "" {
		offset, hasOffset := 0, false
		if rawOff := strings.TrimSpace(r.URL.Query().Get("offset")); rawOff != "" {
			if v, err := strconv.Atoi(rawOff); err == nil && v >= 0 {
				offset = v
				hasOffset = true
			}
		}
		lastStatus := ""
		sentInitial := false
		poll := time.NewTicker(700 * time.Millisecond)
		defer poll.Stop()
		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()

		emitRunDelta := func() (done bool, okWrite bool) {
			job, err := s.store.GetDiagnosis(jobID)
			if err != nil || job == nil {
				okWrite = sendSSE("status", map[string]interface{}{
					"job_id": jobID, "run_id": runID, "status": "not_found", "error": "任务不存在或已删除",
				})
				return true, okWrite
			}
			var target *model.DiagnosisRun
			for i := range job.Runs {
				if job.Runs[i].ID == runID {
					target = &job.Runs[i]
					break
				}
			}
			if target == nil {
				okWrite = sendSSE("status", map[string]interface{}{
					"job_id": jobID, "run_id": runID, "status": "not_found", "error": "执行器运行记录不存在",
				})
				return true, okWrite
			}
			agentID, runErr := runIssueMeta(job, target.IssueID)
			if !sentInitial {
				sentInitial = true
				total := len(target.Output)
				if !hasOffset && total > defaultExecutorTailBytes {
					offset = total - defaultExecutorTailBytes
				}
				if offset > total {
					offset = total
				}
				lastStatus = target.Status
				if !sendSSE("status", map[string]interface{}{
					"job_id":      job.ID,
					"run_id":      target.ID,
					"runtime_id":  firstNonEmpty(target.RuntimeID, "builtin"),
					"agent_id":    agentID,
					"executor":    target.ExecutorKind,
					"status":      target.Status,
					"error":       runErr,
					"total_bytes": total,
					"offset":      offset,
					"truncated":   offset > 0 && !hasOffset,
				}) {
					return true, false
				}
				if total > offset {
					chunk := loghub.RedactSecrets(target.Output[offset:])
					offset = total
					if !sendSSE("chunk", map[string]interface{}{
						"job_id":      job.ID,
						"run_id":      target.ID,
						"data":        chunk,
						"offset":      offset,
						"total_bytes": total,
					}) {
						return true, false
					}
				}
			} else {
				total := len(target.Output)
				if total < offset {
					offset = 0
				}
				if total > offset {
					chunk := loghub.RedactSecrets(target.Output[offset:])
					offset = total
					if !sendSSE("chunk", map[string]interface{}{
						"job_id":      job.ID,
						"run_id":      target.ID,
						"data":        chunk,
						"offset":      offset,
						"total_bytes": total,
					}) {
						return true, false
					}
				}
				if target.Status != lastStatus {
					lastStatus = target.Status
					if !sendSSE("status", map[string]interface{}{
						"job_id":      job.ID,
						"run_id":      target.ID,
						"status":      target.Status,
						"error":       runErr,
						"total_bytes": total,
						"offset":      offset,
					}) {
						return true, false
					}
				}
			}
			terminal := target.Status != "running" && target.Status != "queued" && target.Status != ""
			return terminal, true
		}

		if done, okWrite := emitRunDelta(); done || !okWrite {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case <-s.ServerContext().Done():
				return
			case <-poll.C:
				if done, okWrite := emitRunDelta(); done || !okWrite {
					return
				}
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}

	// Mode 2: Stream runtime-level structured logs from loghub (and optional live running run indicator).
	filter := parseLogFilterFromQuery(r)
	if runtimeID == "builtin" {
		filter.RuntimeID = ""
		filter.Source = "executor:builtin"
	} else {
		filter.RuntimeID = runtimeID
	}
	subFilter := filter
	subFilter.AfterSeq = 0
	liveCh, unsub, err := s.getLogHub().Subscribe(subFilter)
	if err != nil {
		_ = sendSSE("status", map[string]interface{}{"status": "error", "error": err.Error()})
		return
	}
	defer unsub()

	backlog, _, _ := s.getLogHub().Query(filter)
	var lastSeq uint64
	if !sendSSE("status", map[string]interface{}{"runtime_id": runtimeID, "status": "streaming"}) {
		return
	}
	for _, entry := range backlog {
		if !sendSSE("log", entry) {
			return
		}
		if entry.Seq > lastSeq {
			lastSeq = entry.Seq
		}
	}
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ServerContext().Done():
			return
		case entry := <-liveCh:
			if entry.Seq <= lastSeq || (filter.AfterSeq > 0 && entry.Seq <= filter.AfterSeq) {
				continue
			}
			if !sendSSE("log", entry) {
				return
			}
			lastSeq = entry.Seq
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleSystemLogExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireSystemLogView(w, r); !ok {
		return
	}
	filter := parseLogFilterFromQuery(r)
	filter.Limit = loghub.DefaultCapacity
	entries, _, err := s.getLogHub().Query(filter)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	ts := time.Now().UTC().Format("20060102-150405")
	if format == "jsonl" || format == "json" {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="distlog-system-%s.jsonl"`, ts))
		_, _ = w.Write([]byte(loghub.FormatJSONL(entries)))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="distlog-system-%s.log"`, ts))
	_, _ = w.Write([]byte(loghub.FormatText(entries)))
}

func (s *Server) handleSystemLogClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	u, err := s.authenticate(r)
	if err != nil || u == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditClear) {
		http.Error(w, "缺少清空日志权限 (audit:clear)", http.StatusForbidden)
		return
	}
	s.getLogHub().Clear()
	s.RecordAuditLog(r, u, "系统日志", "清空运行日志缓冲", "loghub", "清空内存系统日志环形缓冲区", "", "success", "", 0)
	s.recordSystemLog("INFO", "manager", "manager", fmt.Sprintf("管理员 %s 清空了系统日志缓冲区", u.Username), "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type clientLogIngestItem struct {
	Timestamp string `json:"timestamp,omitempty"`
	Level     string `json:"level,omitempty"`
	Component string `json:"component,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Message   string `json:"message"`
	Detail    string `json:"detail,omitempty"`
}

func (s *Server) handleDiagnosisClientLogs(w http.ResponseWriter, r *http.Request, rt *model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Entries []clientLogIngestItem `json:"entries"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid log payload"})
		return
	}
	if len(body.Entries) > maxClientLogBatch {
		body.Entries = body.Entries[:maxClientLogBatch]
	}
	accepted := 0
	for _, item := range body.Entries {
		msg := strings.TrimSpace(item.Message)
		if msg == "" {
			continue
		}
		comp := strings.TrimSpace(item.Component)
		if comp == "" {
			comp = "executor"
		}
		s.getLogHub().Publish(loghub.Entry{
			Timestamp: item.Timestamp,
			Level:     item.Level,
			Component: comp,
			Source:    "runtime:" + rt.ID,
			RuntimeID: rt.ID,
			JobID:     strings.TrimSpace(item.JobID),
			RunID:     strings.TrimSpace(item.RunID),
			Message:   msg,
			Detail:    item.Detail,
		})
		accepted++
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "accepted": accepted})
}
