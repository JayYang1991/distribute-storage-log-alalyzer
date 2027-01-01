package manager

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
		if filter == "" {
			filter = "all"
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, err := s.store.ListInboxItems(u.Username, filter, limit)
		if err != nil {
			diagnosisError(w, err)
			return
		}
		unread, attention, _ := s.store.GetInboxSummary(u.Username)
		prefs, _ := s.store.GetInboxPreferences(u.Username)
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"items":       items,
			"unread":      unread,
			"attention":   attention,
			"preferences": prefs,
		})
		return
	}

	switch parts[1] {
	case "summary":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		unread, attention, err := s.store.GetInboxSummary(u.Username)
		if err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]int{"unread": unread, "attention": attention})
		return
	case "mark-all-read":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if err := s.store.MarkAllInboxRead(u.Username); err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	case "preferences":
		switch r.Method {
		case http.MethodGet:
			prefs, err := s.store.GetInboxPreferences(u.Username)
			if err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, prefs)
		case http.MethodPut:
			var body struct {
				IncludeStageHandoffs bool `json:"include_stage_handoffs"`
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			prefs := model.InboxPreferences{
				Username:             u.Username,
				IncludeStageHandoffs: body.IncludeStageHandoffs,
			}
			if err := s.store.SaveInboxPreferences(prefs); err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, prefs)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	itemID := parts[1]
	if len(parts) == 2 && r.Method == http.MethodDelete {
		if err := s.store.DeleteInboxItem(u.Username, itemID); err != nil {
			if errors.Is(err, store.ErrInboxNotFound) {
				http.Error(w, "通知不存在", http.StatusNotFound)
				return
			}
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 3 {
		switch parts[2] {
		case "read":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			read := true
			if r.ContentLength > 0 {
				var body struct {
					Read *bool `json:"read"`
				}
				if err := diagnosisDecode(w, r, &body); err != nil {
					diagnosisError(w, err)
					return
				}
				if body.Read != nil {
					read = *body.Read
				}
			}
			if err := s.store.MarkInboxRead(u.Username, itemID, read); err != nil {
				if errors.Is(err, store.ErrInboxNotFound) {
					http.Error(w, "通知不存在", http.StatusNotFound)
					return
				}
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case "archive":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			archived := true
			if r.ContentLength > 0 {
				var body struct {
					Archived *bool `json:"archived"`
				}
				if err := diagnosisDecode(w, r, &body); err != nil {
					diagnosisError(w, err)
					return
				}
				if body.Archived != nil {
					archived = *body.Archived
				}
			}
			if err := s.store.ArchiveInboxItem(u.Username, itemID, archived); err != nil {
				if errors.Is(err, store.ErrInboxNotFound) {
					http.Error(w, "通知不存在", http.StatusNotFound)
					return
				}
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
		return
	}
	http.NotFound(w, r)
}

func truncateInboxSummary(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "…"
}

// onDiagnosisJobStateUpdated emits inbox notifications and syncs autopilot runs
// when a job transitions into a notable state or completes a stage handoff.
func (s *Server) onDiagnosisJobStateUpdated(prevRootStatus string, job *model.DiagnosisJob, completedIssue *model.DiagnosisIssue) {
	if job == nil || len(job.Issues) == 0 || job.Owner == "" {
		return
	}
	s.syncAutopilotRunForJob(job)

	root := job.Issues[0]
	now := time.Now().UTC()
	title := strings.TrimSpace(job.Symptom)
	if title == "" {
		title = job.ID
	}

	if root.Status != prevRootStatus {
		switch root.Status {
		case "done", "blocked", "failed", "cancelled":
			s.dispatchJobCallbackAsync(job, root.Status)
			s.publishChatJobEvent(job, root.Status, completedIssue)
		}
		switch root.Status {
		case "done":
			s.maybeStartReporterAsync(job)
			if job.Kind == "squad" && job.Squad != nil && job.Squad.SchedulingPolicy != nil && job.Squad.SchedulingPolicy.EnableTemplateReuse && job.Acceptance != nil && job.Acceptance.Status == "passed" && len(job.Acceptance.Criteria) > 0 {
				tplKey := diagnosis.SquadTemplateKey(job.Squad.ID, job.EffectiveWorkflowType(), job.ArchiveTag)
				tpl := model.SquadPlanTemplate{
					Key:          tplKey,
					SquadID:      job.Squad.ID,
					WorkflowType: job.EffectiveWorkflowType(),
					Criteria:     append([]model.SquadAcceptanceCriterion(nil), job.Acceptance.Criteria...),
					SourceJobID:  job.ID,
					UpdatedAt:    now.Format(time.RFC3339),
				}
				if old, e := s.store.GetSquadTemplate(tplKey); e == nil && old != nil {
					tpl.UseCount = old.UseCount
				}
				_ = s.store.SaveSquadTemplate(tpl)
			}
			kind, severity, label := "task_done", "success", "任务已交付"
			if job.AutopilotID != "" {
				kind = "autopilot_done"
				label = "巡检任务已交付"
			}
			summary := ""
			if root.Result != nil {
				summary = root.Result.Summary
			}
			_ = s.store.AddInboxItem(model.InboxItem{
				ID:          diagnosis.ID("inb-"),
				Recipient:   job.Owner,
				Kind:        kind,
				Severity:    severity,
				Title:       fmt.Sprintf("%s：%s", label, title),
				Summary:     truncateInboxSummary(summary, 400),
				JobID:       job.ID,
				JobKind:     job.Kind,
				IssueID:     root.ID,
				AutopilotID: job.AutopilotID,
				CreatedAt:   now,
			})
			return
		case "blocked":
			var qs []model.DiagnosisBlockingQuestion
			summary := root.Error
			issueID := root.ID
			if root.Result != nil {
				if len(root.Result.BlockingQuestions) > 0 {
					qs = root.Result.BlockingQuestions
				}
				if summary == "" {
					summary = root.Result.Summary
				}
			}
			if completedIssue != nil && completedIssue.Result != nil {
				if len(qs) == 0 && len(completedIssue.Result.BlockingQuestions) > 0 {
					qs = completedIssue.Result.BlockingQuestions
					issueID = completedIssue.ID
				}
				if summary == "" {
					summary = completedIssue.Result.Summary
				}
			}
			_ = s.store.AddInboxItem(model.InboxItem{
				ID:                diagnosis.ID("inb-"),
				Recipient:         job.Owner,
				Kind:              "task_blocked",
				Severity:          "warning",
				Title:             fmt.Sprintf("需要人工确认：%s", title),
				Summary:           truncateInboxSummary(summary, 400),
				JobID:             job.ID,
				JobKind:           job.Kind,
				IssueID:           issueID,
				AutopilotID:       job.AutopilotID,
				BlockingQuestions: qs,
				CreatedAt:         now,
			})
			return
		case "failed":
			kind, label := "task_failed", "任务执行失败"
			if job.AutopilotID != "" {
				kind = "autopilot_failed"
				label = "巡检任务失败"
			}
			_ = s.store.AddInboxItem(model.InboxItem{
				ID:          diagnosis.ID("inb-"),
				Recipient:   job.Owner,
				Kind:        kind,
				Severity:    "danger",
				Title:       fmt.Sprintf("%s：%s", label, title),
				Summary:     truncateInboxSummary(root.Error, 400),
				JobID:       job.ID,
				JobKind:     job.Kind,
				IssueID:     root.ID,
				AutopilotID: job.AutopilotID,
				CreatedAt:   now,
			})
			return
		}
	}

	// Optional stage handoff notification (opt-in per user preference).
	if root.Status == "in_progress" && completedIssue != nil && completedIssue.Kind != "root" && completedIssue.Status == "done" {
		prefs, err := s.store.GetInboxPreferences(job.Owner)
		if err == nil && prefs.IncludeStageHandoffs {
			summary := ""
			if completedIssue.Result != nil {
				summary = completedIssue.Result.Summary
			}
			_ = s.store.AddInboxItem(model.InboxItem{
				ID:          diagnosis.ID("inb-"),
				Recipient:   job.Owner,
				Kind:        "stage_handoff",
				Severity:    "info",
				Title:       fmt.Sprintf("阶段交接：%s · %s", title, completedIssue.Title),
				Summary:     truncateInboxSummary(summary, 300),
				JobID:       job.ID,
				JobKind:     job.Kind,
				IssueID:     completedIssue.ID,
				AutopilotID: job.AutopilotID,
				Actor:       completedIssue.AgentID,
				CreatedAt:   now,
			})
		}
	}
}

// notifyMentionsInDiscussion sends inbox notifications to authorized users @mentioned in a squad comment.
func (s *Server) notifyMentionsInDiscussion(job *model.DiagnosisJob, author, issueID, content string) {
	if job == nil {
		return
	}
	mentions := diagnosis.ExtractMentions(content)
	if len(mentions) == 0 {
		return
	}
	now := time.Now().UTC()
	title := strings.TrimSpace(job.Symptom)
	if title == "" {
		title = job.ID
	}
	for _, username := range mentions {
		if username == author {
			continue
		}
		targetUser, err := s.store.GetUserByUsername(username)
		if err != nil || targetUser == nil || targetUser.Status != "active" || targetUser.Role == "guest" {
			continue
		}
		if !s.canViewDiagnosis(targetUser, job) {
			continue
		}
		_ = s.store.AddInboxItem(model.InboxItem{
			ID:        diagnosis.ID("inb-"),
			Recipient: targetUser.Username,
			Kind:      "mention",
			Severity:  "info",
			Title:     fmt.Sprintf("@%s 提及了你：%s", author, title),
			Summary:   truncateInboxSummary(content, 400),
			JobID:     job.ID,
			JobKind:   job.Kind,
			IssueID:   issueID,
			Actor:     author,
			CreatedAt: now,
		})
	}
}
