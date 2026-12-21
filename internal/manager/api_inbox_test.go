package manager

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestInboxLifecycleMentionsAndStageHandoffPref(t *testing.T) {
	s, _ := diagnosisServer(t)

	// Add a regular active user "alice" to test @mentions.
	if err := s.store.SaveUser(&model.User{
		ID:       "u-alice",
		Username: "alice",
		Role:     model.RoleUser,
		Status:   "active",
	}); err != nil {
		t.Fatalf("SaveUser alice: %v", err)
	}

	job := &model.DiagnosisJob{
		ID:      "job-inb-1",
		Kind:    "squad",
		Owner:   "admin",
		Symptom: "OSD 延迟抖动",
		Issues: []model.DiagnosisIssue{
			{ID: "root-1", Kind: "root", Title: "Root", Status: "in_progress"},
			{ID: "st-1", Kind: "squad_member", Title: "Network Check", AgentID: "net", Status: "done", Result: &model.DiagnosisFinding{Summary: "Packet loss normal"}},
		},
		CreatedAt: time.Now().UTC(),
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("CreateDiagnosis: %v", err)
	}

	// By default, stage handoff must NOT emit a notification.
	s.onDiagnosisJobStateUpdated("in_progress", job, &job.Issues[1])
	unread, _, _ := s.store.GetInboxSummary("admin")
	if unread != 0 {
		t.Fatalf("expected 0 notifications when include_stage_handoffs=false, got %d", unread)
	}

	// Enable stage handoffs via API.
	wPref := skillAPIRequest(s, "PUT", "inbox/preferences", "admin-token", map[string]bool{"include_stage_handoffs": true})
	if wPref.Code != http.StatusOK {
		t.Fatalf("PUT preferences: %d %s", wPref.Code, wPref.Body)
	}
	s.onDiagnosisJobStateUpdated("in_progress", job, &job.Issues[1])
	unread, _, _ = s.store.GetInboxSummary("admin")
	if unread != 1 {
		t.Fatalf("expected 1 stage_handoff notification, got %d", unread)
	}

	// Transition root to blocked with interactive blocking questions.
	job.Issues[0].Status = "blocked"
	job.Issues[0].Error = "需要确认故障时间窗"
	job.Issues[0].Result = &model.DiagnosisFinding{
		Summary: "需要确认故障时间窗",
		BlockingQuestions: []model.DiagnosisBlockingQuestion{
			{ID: "Q1", Prompt: "请选择目标集群", Options: []string{"prod-a", "prod-b"}, AllowCustom: true},
		},
	}
	s.onDiagnosisJobStateUpdated("in_progress", job, &job.Issues[0])
	unread, attention, _ := s.store.GetInboxSummary("admin")
	if unread != 2 || attention != 1 {
		t.Fatalf("expected unread=2 attention=1, got unread=%d attention=%d", unread, attention)
	}

	// List inbox items via API and confirm blocking question is attached.
	wList := skillAPIRequest(s, "GET", "inbox?status=attention", "admin-token", nil)
	if wList.Code != http.StatusOK {
		t.Fatalf("GET inbox: %d %s", wList.Code, wList.Body)
	}
	var resp struct {
		Items     []model.InboxItem `json:"items"`
		Unread    int               `json:"unread"`
		Attention int               `json:"attention"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode inbox: %v", err)
	}
	if len(resp.Items) != 1 || len(resp.Items[0].BlockingQuestions) != 1 {
		t.Fatalf("expected 1 attention item with blocking question, got %+v", resp.Items)
	}

	// Test @mention notification to alice (admin self-mention ignored).
	s.notifyMentionsInDiscussion(job, "admin", "root-1", "请 @alice 和 @admin 一起看下这个阻塞点")
	aliceUnread, aliceAtt, _ := s.store.GetInboxSummary("alice")
	if aliceUnread != 1 || aliceAtt != 1 {
		t.Fatalf("expected alice to receive 1 mention, got unread=%d att=%d", aliceUnread, aliceAtt)
	}
	adminUnreadAfter, _, _ := s.store.GetInboxSummary("admin")
	if adminUnreadAfter != 2 {
		t.Fatalf("expected admin self-mention ignored, got %d", adminUnreadAfter)
	}

	// Mark all read via API.
	if w := skillAPIRequest(s, "POST", "inbox/mark-all-read", "admin-token", nil); w.Code != http.StatusOK {
		t.Fatalf("mark-all-read: %d %s", w.Code, w.Body)
	}
	unread, _, _ = s.store.GetInboxSummary("admin")
	if unread != 0 {
		t.Fatalf("expected 0 unread after mark-all-read, got %d", unread)
	}
}
