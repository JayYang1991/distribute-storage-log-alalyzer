package manager

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func writeTaskSearchError(w http.ResponseWriter, err error) {
	var permErr permissionDeniedError
	if errors.As(err, &permErr) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	diagnosisError(w, err)
}

func (s *Server) handleDiagnosisTasksAPI(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	// GET /api/diagnosis/tasks/search
	if len(parts) == 2 && parts[1] == "search" {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		compact := strings.EqualFold(q.Get("compact"), "true") || q.Get("compact") == "1"
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		} else if limit > 200 {
			limit = 200
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		if offset < 0 {
			offset = 0
		}
		var fields []string
		if rawFields := strings.TrimSpace(q.Get("fields")); rawFields != "" {
			for _, f := range strings.Split(rawFields, ",") {
				if tf := strings.TrimSpace(f); tf != "" {
					fields = append(fields, tf)
				}
			}
		}
		res, err := s.searchDiagnosisTasks(u, taskSearchOptions{
			Query:     q.Get("q"),
			Status:    q.Get("status"),
			Kind:      q.Get("kind"),
			SquadID:   q.Get("squad_id"),
			AgentID:   q.Get("agent_id"),
			ArchiveID: q.Get("archive_id"),
			Compact:   compact,
			Fields:    fields,
			Limit:     limit,
			Offset:    offset,
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, res)
		return
	}

	// GET /api/diagnosis/tasks/{job_id}/runs
	if len(parts) == 3 && parts[2] == "runs" {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		runs, err := s.listDiagnosisTaskRuns(u, parts[1])
		if err != nil {
			writeTaskSearchError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"job_id": parts[1],
			"runs":   runs,
			"total":  len(runs),
		})
		return
	}

	// GET /api/diagnosis/tasks/{job_id}/run-messages
	if len(parts) == 3 && parts[2] == "run-messages" {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 50
		} else if limit > 200 {
			limit = 200
		}
		msgs, err := s.getDiagnosisRunMessages(u, parts[1], q.Get("issue_id"), q.Get("run_id"), limit)
		if err != nil {
			writeTaskSearchError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"job_id":   parts[1],
			"messages": msgs,
			"total":    len(msgs),
		})
		return
	}

	http.NotFound(w, r)
}

type taskSearchOptions struct {
	Query     string
	Status    string
	Kind      string
	SquadID   string
	AgentID   string
	ArchiveID string
	Compact   bool
	Fields    []string
	Limit     int
	Offset    int
}

func jobWaitingHumanInfo(j *model.DiagnosisJob) (bool, int) {
	bqCount := 0
	waiting := false
	for _, iss := range j.Issues {
		if iss.Status == "blocked" {
			waiting = true
		}
		if iss.Result != nil && len(iss.Result.BlockingQuestions) > 0 {
			if iss.Status == "blocked" || iss.Status == "in_progress" || iss.Status == "todo" {
				waiting = true
				bqCount += len(iss.Result.BlockingQuestions)
			}
		}
	}
	return waiting, bqCount
}

func jobRootStatusPhase(j *model.DiagnosisJob) (string, string) {
	if len(j.Issues) == 0 {
		return "unknown", ""
	}
	return j.Issues[0].Status, j.Issues[0].Phase
}

func jobTimestamp(j *model.DiagnosisJob) time.Time {
	if !j.UpdatedAt.IsZero() {
		return j.UpdatedAt
	}
	if len(j.Issues) > 0 {
		if !j.Issues[0].StartedAt.IsZero() {
			return j.Issues[0].StartedAt
		}
		if !j.Issues[0].QueuedAt.IsZero() {
			return j.Issues[0].QueuedAt
		}
	}
	return j.CreatedAt
}

func (s *Server) searchDiagnosisTasks(u *model.User, opts taskSearchOptions) (map[string]interface{}, error) {
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	needle := strings.ToLower(strings.TrimSpace(opts.Query))
	statusFilter := strings.ToLower(strings.TrimSpace(opts.Status))
	kindFilter := strings.ToLower(strings.TrimSpace(opts.Kind))
	if kindFilter == "all" {
		kindFilter = ""
	}
	squadFilter := strings.TrimSpace(opts.SquadID)
	agentFilter := strings.TrimSpace(opts.AgentID)
	archiveFilter := strings.TrimSpace(opts.ArchiveID)

	matched := make([]model.DiagnosisJob, 0)
	for i := range jobs {
		j := jobs[i]
		if !s.canViewDiagnosis(u, &j) {
			continue
		}
		jobKind := strings.ToLower(strings.TrimSpace(j.Kind))
		if jobKind == "" {
			jobKind = "diagnosis"
		}
		if kindFilter != "" && jobKind != kindFilter {
			continue
		}
		st, _ := jobRootStatusPhase(&j)
		if statusFilter != "" && statusFilter != "all" {
			if statusFilter == "attention" {
				waiting, _ := jobWaitingHumanInfo(&j)
				if !waiting && st != "failed" && st != "blocked" {
					continue
				}
			} else if strings.ToLower(st) != statusFilter {
				continue
			}
		}
		if squadFilter != "" && (j.Squad == nil || j.Squad.ID != squadFilter) {
			continue
		}
		if archiveFilter != "" && j.ArchiveID != archiveFilter {
			continue
		}
		if agentFilter != "" {
			foundAgent := false
			for _, iss := range j.Issues {
				if iss.AgentID == agentFilter {
					foundAgent = true
					break
				}
			}
			if !foundAgent && j.DirectAgentID != agentFilter {
				continue
			}
		}
		if needle != "" {
			hay := strings.ToLower(j.ID + "\n" + j.Symptom + "\n" + j.ArchiveName + "\n" + j.ArchiveTag)
			if j.Squad != nil {
				hay += "\n" + strings.ToLower(j.Squad.Name)
			}
			hit := strings.Contains(hay, needle)
			if !hit {
				for _, iss := range j.Issues {
					if strings.Contains(strings.ToLower(iss.Title), needle) {
						hit = true
						break
					}
				}
			}
			if !hit {
				continue
			}
		}
		matched = append(matched, j)
	}

	sort.Slice(matched, func(i, j int) bool {
		return jobTimestamp(&matched[i]).After(jobTimestamp(&matched[j]))
	})

	total := len(matched)
	end := offset + limit
	if offset > total {
		offset = total
	}
	if end > total {
		end = total
	}
	page := matched[offset:end]

	items := make([]map[string]interface{}, 0, len(page))
	for i := range page {
		j := &page[i]
		st, phase := jobRootStatusPhase(j)
		waiting, bqCount := jobWaitingHumanInfo(j)
		jobKind := j.Kind
		if jobKind == "" {
			jobKind = "diagnosis"
		}
		item := map[string]interface{}{
			"id":                       j.ID,
			"kind":                     jobKind,
			"title":                    j.Symptom,
			"status":                   st,
			"phase":                    phase,
			"owner":                    j.Owner,
			"created_at":               j.CreatedAt,
			"updated_at":               jobTimestamp(j),
			"waiting_human":            waiting,
			"blocking_questions_count": bqCount,
			"duration_ms":              j.ComputeDurationMs(),
		}
		if !opts.Compact {
			if j.ArchiveID != "" {
				item["archive_id"] = j.ArchiveID
			}
			if j.ArchiveName != "" {
				item["archive_name"] = j.ArchiveName
			}
			if j.ArchiveRemark != "" {
				item["archive_remark"] = j.ArchiveRemark
			}
			if j.ArchiveTag != "" {
				item["archive_tag"] = j.ArchiveTag
			}
			if j.Squad != nil {
				item["squad_id"] = j.Squad.ID
				item["squad_name"] = j.Squad.Name
			}
			if j.DirectAgentID != "" {
				item["direct_agent_id"] = j.DirectAgentID
			}
			if j.Priority != 0 {
				item["priority"] = j.Priority
			}
			doneStages, failedStages, totalStages := 0, 0, 0
			for _, iss := range j.Issues {
				if iss.Kind == "root" {
					continue
				}
				totalStages++
				if iss.Status == "done" {
					doneStages++
				} else if iss.Status == "failed" {
					failedStages++
				}
			}
			item["stages_total"] = totalStages
			item["stages_done"] = doneStages
			item["stages_failed"] = failedStages
			if len(j.Issues) > 0 && j.Issues[0].Result != nil && j.Issues[0].Result.Summary != "" {
				item["summary"] = j.Issues[0].Result.Summary
			}
		}
		if len(opts.Fields) > 0 {
			projected := map[string]interface{}{"id": item["id"]}
			for _, f := range opts.Fields {
				if v, ok := item[f]; ok {
					projected[f] = v
				}
			}
			item = projected
		}
		items = append(items, item)
	}

	return map[string]interface{}{
		"items":   items,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
		"compact": opts.Compact,
	}, nil
}

func (s *Server) listDiagnosisTaskRuns(u *model.User, jobID string) ([]map[string]interface{}, error) {
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return nil, err
	}
	if !s.canViewDiagnosis(u, job) {
		return nil, storePermissionError("无任务访问权限")
	}
	issueByID := make(map[string]model.DiagnosisIssue, len(job.Issues))
	for _, iss := range job.Issues {
		issueByID[iss.ID] = iss
	}
	out := make([]map[string]interface{}, 0, len(job.Runs))
	for _, r := range job.Runs {
		iss := issueByID[r.IssueID]
		var durMs int64
		if !r.StartedAt.IsZero() {
			end := r.CompletedAt
			if end.IsZero() {
				end = time.Now().UTC()
			}
			durMs = end.Sub(r.StartedAt).Milliseconds()
		}
		out = append(out, map[string]interface{}{
			"run_id":       r.ID,
			"issue_id":     r.IssueID,
			"issue_kind":   iss.Kind,
			"issue_title":  iss.Title,
			"agent_id":     iss.AgentID,
			"runtime_id":   r.RuntimeID,
			"model_id":     r.ResolvedModelID,
			"model_name":   r.ResolvedModelName,
			"status":       r.Status,
			"started_at":   r.StartedAt,
			"completed_at": r.CompletedAt,
			"duration_ms":  durMs,
			"usage":        r.Usage,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		ti, _ := out[i]["started_at"].(time.Time)
		tj, _ := out[j]["started_at"].(time.Time)
		return ti.After(tj)
	})
	return out, nil
}

func (s *Server) getDiagnosisRunMessages(u *model.User, jobID, issueFilter, runFilter string, limit int) ([]map[string]interface{}, error) {
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return nil, err
	}
	if !s.canViewDiagnosis(u, job) {
		return nil, storePermissionError("无任务访问权限")
	}
	issueFilter = strings.TrimSpace(issueFilter)
	runFilter = strings.TrimSpace(runFilter)

	type entry struct {
		at   time.Time
		data map[string]interface{}
	}
	var all []entry

	for _, ev := range job.Events {
		if issueFilter != "" && ev.IssueID != issueFilter {
			continue
		}
		if runFilter != "" {
			continue
		}
		all = append(all, entry{
			at: ev.At,
			data: map[string]interface{}{
				"source":   "event",
				"type":     ev.Type,
				"issue_id": ev.IssueID,
				"at":       ev.At,
				"content":  ev.Message,
			},
		})
	}
	for _, msg := range job.Messages {
		if issueFilter != "" && msg.ThreadID != issueFilter && msg.FromIssueID != issueFilter && msg.ToIssueID != issueFilter {
			continue
		}
		if runFilter != "" {
			continue
		}
		all = append(all, entry{
			at: msg.At,
			data: map[string]interface{}{
				"source":        "message",
				"kind":          msg.Kind,
				"sequence":      msg.Sequence,
				"from_issue_id": msg.FromIssueID,
				"to_issue_id":   msg.ToIssueID,
				"agent_id":      msg.AgentID,
				"author":        msg.Author,
				"at":            msg.At,
				"content":       msg.Body,
			},
		})
	}
	for _, r := range job.Runs {
		if issueFilter != "" && r.IssueID != issueFilter {
			continue
		}
		if runFilter != "" && r.ID != runFilter {
			continue
		}
		content := strings.TrimSpace(r.Output)
		if len(content) > 4000 {
			content = content[len(content)-4000:]
		}
		if content == "" {
			continue
		}
		ts := r.CompletedAt
		if ts.IsZero() {
			ts = r.StartedAt
		}
		all = append(all, entry{
			at: ts,
			data: map[string]interface{}{
				"source":   "run_output",
				"run_id":   r.ID,
				"issue_id": r.IssueID,
				"status":   r.Status,
				"at":       ts,
				"content":  content,
			},
		})
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].at.Before(all[j].at)
	})
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	out := make([]map[string]interface{}, 0, len(all))
	for _, e := range all {
		out = append(out, e.data)
	}
	return out, nil
}

type permissionDeniedError string

func (e permissionDeniedError) Error() string { return string(e) }

func storePermissionError(msg string) error {
	return permissionDeniedError(msg)
}
