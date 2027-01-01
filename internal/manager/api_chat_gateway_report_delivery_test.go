package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestBuildChatArtifactLinksPolicyAndSizeCap(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "dl-secret")

	job := &model.DiagnosisJob{
		ID:    "task-link-1",
		Owner: "alice",
		Config: model.DiagnosisConfig{
			ResolvedReportDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				IMDeliveryMode:  "file_attachment",
				MaxIMFileSizeMB: 1,
				ReporterAgentID: "ag-rep",
				Formats:         []string{"docx", "html", "md"},
			},
		},
		Artifacts: []model.AnalysisArtifact{
			{ID: "art-md", Filename: "report.md", FileType: "report", Status: "finalized", SizeBytes: 100, SHA256: "aaa"},
			{ID: "art-docx", Filename: "report.docx", FileType: "report", Status: "finalized", SizeBytes: 2048, SHA256: "bbb"},
			{ID: "art-script", Filename: "check.sh", FileType: "script", Status: "finalized", SizeBytes: 50, SHA256: "ccc"},
		},
	}

	links := srv.buildChatArtifactLinks(job)
	if len(links) != 3 {
		t.Fatalf("got %d links, want 3", len(links))
	}
	for _, l := range links {
		if l.ArtifactID == "art-docx" {
			if !l.DeliverToIM || l.MediaKind != "file" {
				t.Fatalf("expected art-docx DeliverToIM=true MediaKind=file, got %+v", l)
			}
			if l.GatewayPath != "/api/chat/v1/jobs/task-link-1/artifacts/art-docx" || l.SHA256 != "bbb" {
				t.Fatalf("unexpected gateway metadata: %+v", l)
			}
		} else if l.DeliverToIM {
			t.Fatalf("unexpected DeliverToIM=true on %+v", l)
		}
	}

	// Oversized docx falls back to md; link_only marks nothing.
	job.Artifacts[1].SizeBytes = 2 << 20
	links2 := srv.buildChatArtifactLinks(job)
	for _, l := range links2 {
		if l.ArtifactID == "art-docx" && l.DeliverToIM {
			t.Fatalf("oversized docx should not be marked DeliverToIM: %+v", l)
		}
		if l.ArtifactID == "art-md" && !l.DeliverToIM {
			t.Fatalf("expected md fallback when docx exceeds cap: %+v", l)
		}
	}

	job.Config.ResolvedReportDelivery.IMDeliveryMode = "link_only"
	links3 := srv.buildChatArtifactLinks(job)
	for _, l := range links3 {
		if l.DeliverToIM {
			t.Fatalf("link_only mode must not mark DeliverToIM: %+v", l)
		}
	}
}

func TestHandleChatJobSubrouteGroupIsolation(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "iso-secret")
	data := []byte("hello-docx-payload")
	sum := sha256.Sum256(data)
	artID := "art-iso-1"
	diskPath := srv.artifactDataPath(artID)
	if err := os.MkdirAll(filepath.Dir(diskPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	job := &model.DiagnosisJob{
		ID:              "task-iso-1",
		Owner:           "alice",
		ExternalChannel: "welink",
		ExternalGroupID: "grp-allow",
		Issues:          []model.DiagnosisIssue{{ID: "i1", Status: "done"}},
		Artifacts: []model.AnalysisArtifact{{
			ID:        artID,
			JobID:     "task-iso-1",
			Filename:  "report.docx",
			FileType:  "report",
			Status:    "finalized",
			SizeBytes: int64(len(data)),
			SHA256:    hex.EncodeToString(sum[:]),
		}},
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// Cross-group request must be rejected with 403.
	reqBad := httptest.NewRequest(http.MethodGet, "/api/chat/v1/jobs/task-iso-1/artifacts/art-iso-1", nil)
	reqBad.Header.Set("X-Chat-Gateway-Secret", "iso-secret")
	reqBad.Header.Set("X-Chat-Channel", "welink")
	reqBad.Header.Set("X-Chat-Group-ID", "grp-other")
	rrBad := httptest.NewRecorder()
	srv.handleChatJobSubroute(rrBad, reqBad)
	if rrBad.Code != http.StatusForbidden {
		t.Fatalf("cross-group expected 403, got %d (%s)", rrBad.Code, rrBad.Body.String())
	}

	// Matching channel + group succeeds with exact bytes.
	reqOK := httptest.NewRequest(http.MethodGet, "/api/chat/v1/jobs/task-iso-1/artifacts/art-iso-1", nil)
	reqOK.Header.Set("X-Chat-Gateway-Secret", "iso-secret")
	reqOK.Header.Set("X-Chat-Channel", "welink")
	reqOK.Header.Set("X-Chat-Group-ID", "grp-allow")
	rrOK := httptest.NewRecorder()
	srv.handleChatJobSubroute(rrOK, reqOK)
	if rrOK.Code != http.StatusOK {
		t.Fatalf("matching group expected 200, got %d (%s)", rrOK.Code, rrOK.Body.String())
	}
	body, _ := io.ReadAll(rrOK.Body)
	if string(body) != string(data) {
		t.Fatalf("got body %q, want %q", body, data)
	}
}

func TestParseAndHandleSendReportCommandAndNotifyReady(t *testing.T) {
	if fmtOut, ok := parseSendReportCommand("把docx报告发群里"); !ok || fmtOut != "docx" {
		t.Fatalf("expected (docx, true), got (%q, %v)", fmtOut, ok)
	}
	if fmtOut, ok := parseSendReportCommand("send report html"); !ok || fmtOut != "html" {
		t.Fatalf("expected (html, true), got (%q, %v)", fmtOut, ok)
	}
	if _, ok := parseSendReportCommand("状态"); ok {
		t.Fatal("status word must not match send_report")
	}

	srv, _, _ := newGroupArchiveTestServer(t, "sr-secret")
	if err := srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-sr-1",
		Username:      "alice",
		Filename:      "sr.tar.gz",
		StorageNodeID: "manager_primary",
		Status:        "ready",
	}); err != nil {
		t.Fatal(err)
	}
	job := &model.DiagnosisJob{
		ID:              "task-sr-1",
		Owner:           "alice",
		ArchiveID:       "arc-sr-1",
		Symptom:         "OSD hang",
		ExternalChannel: "welink",
		ExternalGroupID: "grp-sr",
		Config: model.DiagnosisConfig{
			ResolvedReportDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				IMDeliveryMode:  "file_attachment",
				MaxIMFileSizeMB: 20,
				Formats:         []string{"docx", "md"},
			},
		},
		Issues: []model.DiagnosisIssue{{
			ID:     "i1",
			Status: "done",
			Result: &model.DiagnosisFinding{
				Summary: "OSD hung due to disk stall.",
				Report:  "# Summary\n\nOSD hung due to disk stall.\n",
			},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	user := &model.User{Username: "alice", Role: "user", Status: "active"}
	binding := &model.ChatBindingRecord{ID: "bind-sr", Channel: "welink", GroupID: "grp-sr", JobID: job.ID, Owner: "alice"}
	req := model.ChatInboundRequest{Channel: "welink", GroupID: "grp-sr", MessageID: "m-1", SenderID: "alice", Text: "发报告 docx"}

	// First call hydrates docx on-the-fly and appends an outbound event with DeliverToIM=true.
	resp := srv.handleBoundJobReply(context.Background(), user, req, binding, req.Text, false)
	if resp.Action != "send_report" {
		t.Fatalf("expected action=send_report, got %+v", resp)
	}
	events, err := srv.store.ListChatOutboundEventsAfter(0, "welink", 20)
	if err != nil || len(events) == 0 {
		t.Fatalf("expected outbound event, err=%v len=%d", err, len(events))
	}
	last := events[len(events)-1]
	if last.Status != "report_ready" || len(last.Artifacts) != 1 || !last.Artifacts[0].DeliverToIM || last.Artifacts[0].MediaKind != "file" {
		t.Fatalf("unexpected outbound report_ready event: %+v", last)
	}

	// Verify notifyChatReportReady emits a follow-up event for newly hydrated artifacts.
	freshJob, _ := srv.store.GetDiagnosis(job.ID)
	srv.notifyChatReportReady(freshJob, freshJob.Artifacts, []string{"warn1"}, nil)
	events2, _ := srv.store.ListChatOutboundEventsAfter(last.Seq, "welink", 20)
	if len(events2) != 1 || events2[0].Status != "report_ready" {
		t.Fatalf("expected notifyChatReportReady follow-up event, got %+v", events2)
	}

	// Ungranted guest user must be denied by canViewDiagnosis.
	otherUser := &model.User{ID: "guest_bob", Username: "bob", Role: "guest", Status: "active"}
	deniedResp := srv.handleBoundJobReply(context.Background(), otherUser, req, binding, req.Text, false)
	if deniedResp.Action != "forbidden" {
		t.Fatalf("expected forbidden for ungranted guest user, got %+v", deniedResp)
	}
}
