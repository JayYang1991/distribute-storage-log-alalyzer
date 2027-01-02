package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func TestParseRegenerateReportCommand(t *testing.T) {
	cases := []struct {
		text    string
		wantFmt string
		wantOK  bool
	}{
		{"重新生成报告", "", true},
		{"重新生成 docx 报告", "docx", true},
		{"帮我重写 html 报告", "html", true},
		{"调用报告专家重写 md 报告", "md", true},
		{"重跑报告员", "", true},
		{"基于最近的历史任务生成报告发送给我", "", true},
		{"帮我基于最近任务生成一份 docx 报告", "docx", true},
		{"generate a formal report", "", true},
		{"请重新生成 task-add0f6d74952e99c01c89a6ee8bd7867 的 html 报告", "html", true},
		{"regenerate task-add0f6d74952e99c01c89a6ee8bd7867 report word", "docx", true},
		{"regenerate report word", "docx", true},
		{"rerun reporter", "", true},
		{"查看最近报告", "", false},
		{"帮我分析日志并排查根因", "", false},
		{"把docx报告发群里", "", false},
		{"状态", "", false},
	}
	for _, tc := range cases {
		gotFmt, gotOK := parseRegenerateReportCommand(tc.text)
		if gotOK != tc.wantOK || gotFmt != tc.wantFmt {
			t.Errorf("parseRegenerateReportCommand(%q) = (%q, %v), want (%q, %v)", tc.text, gotFmt, gotOK, tc.wantFmt, tc.wantOK)
		}
	}
	if isUnboundHistoricalTaskReportRequest("基于 arc_123 分析并生成报告") {
		t.Fatal("archive analysis request must not be treated as historical report shortcut")
	}
	if !isUnboundHistoricalTaskReportRequest("基于最近的历史任务生成报告发送给我") {
		t.Fatal("expected historical task report request guard to return true")
	}
}

func TestIMRegenerateReport_BoundSlashAndExplicitTask(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "im-regen-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-im-regen")
	_ = os.MkdirAll(extractDir, 0755)
	_ = srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-im-regen",
		Username:      "alice",
		Filename:      "im-regen.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	})
	existingCfg, err := srv.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		Revision: existingCfg.Revision,
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "ReportBot", Executor: "builtin"},
		},
		ReportPolicy: &model.ReportOutputPolicy{
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep",
				Formats:         []string{"docx", "md", "html"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Historical Web-created done job (empty ExternalChannel/ExternalGroupID and nil ResolvedReportDelivery).
	job := &model.DiagnosisJob{
		ID:        "task-im-regen-1",
		Owner:     "alice",
		Kind:      "solo",
		ArchiveID: "arc-im-regen",
		Symptom:   "Historical Web task",
		Issues: []model.DiagnosisIssue{{
			ID:     "i-solo",
			Status: "done",
			Result: &model.DiagnosisFinding{Summary: "ok", Report: "## 原Web结论"},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "# IM 重写报告\n\n基于既有结论生成。", model.DiagnosisUsage{TotalTokens: 15}, nil
	}

	user := &model.User{Username: "alice", Role: "user", Status: "active"}
	binding := &model.ChatBindingRecord{ID: "bind-im-r", Channel: "welink", GroupID: "grp-im-r", JobID: job.ID, Owner: "alice"}
	req := model.ChatInboundRequest{Channel: "welink", GroupID: "grp-im-r", MessageID: "m-regen-1", SenderID: "alice", Text: "重新生成 docx 报告"}

	// 1. Unauthorized user denied.
	otherUser := &model.User{Username: "bob", Role: "user", Status: "active"}
	if denyResp := srv.handleBoundJobReply(context.Background(), otherUser, req, binding, req.Text, false); denyResp.Action != "forbidden" {
		t.Fatalf("expected forbidden for non-owner, got %+v", denyResp)
	}

	// 2. Bound reply triggers async reporter rerun and delivers report_ready to requesting group.
	resp := srv.handleBoundJobReply(context.Background(), user, req, binding, req.Text, false)
	if resp.Action != "report_regenerating" || resp.JobID != job.ID {
		t.Fatalf("expected report_regenerating for %s, got %+v", job.ID, resp)
	}
	var readyEv *model.ChatOutboundEvent
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		evs, _ := srv.store.ListChatOutboundEventsAfter(0, "welink", 20)
		for i := range evs {
			if evs[i].JobID == job.ID && evs[i].Status == "report_ready" {
				readyEv = &evs[i]
				break
			}
		}
		if readyEv != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if readyEv == nil {
		t.Fatalf("timed out waiting for async report_ready outbound event")
	}
	if readyEv.GroupID != "grp-im-r" || len(readyEv.Artifacts) != 1 || !readyEv.Artifacts[0].DeliverToIM || readyEv.Artifacts[0].MediaKind != "file" {
		t.Fatalf("unexpected report_ready outbound event: %+v", readyEv)
	}
	// Artifact download with requesting group headers must succeed (200).
	artID := readyEv.Artifacts[0].ArtifactID
	dlReq := httptest.NewRequest(http.MethodGet, "/api/chat/v1/jobs/"+job.ID+"/artifacts/"+artID, nil)
	dlReq.Header.Set("X-Chat-Gateway-Secret", "im-regen-secret")
	dlReq.Header.Set("X-Chat-Channel", "welink")
	dlReq.Header.Set("X-Chat-Group-ID", "grp-im-r")
	dlRec := httptest.NewRecorder()
	srv.handleChatJobSubroute(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 downloading regenerated artifact, got %d: %s", dlRec.Code, dlRec.Body.String())
	}

	// Verify root diagnosis status and report were NOT mutated.
	fresh, _ := srv.store.GetDiagnosis(job.ID)
	if fresh.Issues[0].Status != "done" || fresh.Issues[0].Result.Report != "## 原Web结论" {
		t.Fatalf("root diagnosis mutated by IM report rerun: %+v", fresh.Issues[0])
	}

	// 3. Slash command /report task-xxx md triggers report_regenerating (wait for previous run done first).
	waitIdle := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitIdle) {
		f, _ := srv.store.GetDiagnosis(job.ID)
		if len(f.Issues) > 1 && f.Issues[1].Status != "in_progress" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	slashReq := model.ChatInboundRequest{Channel: "welink", GroupID: "grp-im-r", MessageID: "m-regen-2", SenderID: "alice", Text: "/report " + job.ID + " md"}
	slashResp := srv.handleNewChatRequest(context.Background(), user, slashReq, slashReq.Text)
	if slashResp.Action != "report_regenerating" {
		t.Fatalf("expected slash /report to return report_regenerating, got %+v", slashResp)
	}

	// 4. Unbound explicit task-xxx natural language message hits deterministic shortcut.
	waitIdle2 := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitIdle2) {
		f, _ := srv.store.GetDiagnosis(job.ID)
		if len(f.Issues) > 1 && f.Issues[1].Status == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	nlReq := model.ChatInboundRequest{Channel: "welink", GroupID: "grp-im-other", MessageID: "m-regen-3", SenderID: "alice", Text: "请重新生成 " + job.ID + " 的 html 报告"}
	nlResp := srv.handleNewChatRequest(context.Background(), user, nlReq, nlReq.Text)
	if nlResp.Action != "report_regenerating" {
		t.Fatalf("expected unbound explicit task-xxx message to return report_regenerating, got %+v", nlResp)
	}
	waitDone := time.Now().Add(5 * time.Second)
	foundOther := false
	for time.Now().Before(waitDone) {
		evs, _ := srv.store.ListChatOutboundEventsAfter(0, "welink", 50)
		for i := range evs {
			if evs[i].JobID == job.ID && evs[i].GroupID == "grp-im-other" && evs[i].Status == "report_ready" {
				foundOther = true
				break
			}
		}
		if foundOther {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !foundOther {
		t.Fatalf("timed out waiting for cross-group report_ready outbound event")
	}
}

func TestMCPSendTaskReportAndListArchiveChatMedia(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "mcp-sr-media-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-mcp-media-1")
	manifestPath := filepath.Join(extractDir, filepath.FromSlash(model.ChatMediaManifestRelPath))
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		t.Fatal(err)
	}
	manifest := model.ChatMediaManifest{
		Version:   model.ChatMediaSchemaVersion,
		ArchiveID: "arc-mcp-media-1",
		UpdatedAt: time.Now().UTC(),
		Items: []model.ChatMediaItem{
			{
				ImageID:       "img-001",
				RelPath:       "_chat_context/images/shot1.png",
				OriginalName:  "shot1.png",
				MimeType:      "image/png",
				SizeBytes:     2048,
				SenderName:    "Alice",
				SentAt:        time.Now().UTC(),
				ContextText:   "OSD latency spike",
				VisionSummary: "Graph shows 900ms tail latency",
			},
		},
	}
	rawManifest, _ := json.Marshal(manifest)
	if err := os.WriteFile(manifestPath, rawManifest, 0644); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-mcp-media-1",
		Username:      "alice",
		Filename:      "media.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	}); err != nil {
		t.Fatal(err)
	}

	job := &model.DiagnosisJob{
		ID:        "task-mcp-sr-1",
		Owner:     "alice",
		Kind:      "solo",
		ArchiveID: "arc-mcp-media-1",
		Symptom:   "MCP send report test",
		Config: model.DiagnosisConfig{
			ResolvedReportDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				IMDeliveryMode:  "file_attachment",
				MaxIMFileSizeMB: 20,
				Formats:         []string{"docx", "md"},
			},
		},
		Issues: []model.DiagnosisIssue{{
			ID:     "i-solo",
			Status: "done",
			Result: &model.DiagnosisFinding{
				Summary: "Disk stall confirmed",
				Report:  "# Formal Report\n\nDisk stall confirmed.\n",
			},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	alice, _ := srv.store.GetUserByUsername("alice")
	bob := &model.User{ID: "guest_bob", Username: "bob", Role: "guest", Status: "active"}

	// 1. list_archive_chat_media denies unauthorized user and returns manifest items for owner.
	if _, err := srv.executeMCPTool(context.Background(), bob, "list_archive_chat_media", map[string]interface{}{"archive_id": "arc-mcp-media-1"}); err == nil {
		t.Fatal("expected unauthorized user denied list_archive_chat_media")
	}
	mediaRes, err := srv.executeMCPTool(context.Background(), alice, "list_archive_chat_media", map[string]interface{}{"archive_id": "arc-mcp-media-1"})
	if err != nil {
		t.Fatalf("list_archive_chat_media failed: %v", err)
	}
	mediaMap := mediaRes.(map[string]interface{})
	if mediaMap["total"] != 1 {
		t.Fatalf("expected 1 chat media item, got %+v", mediaMap)
	}
	rawMediaJSON, _ := json.Marshal(mediaMap)
	if !bytesContains(rawMediaJSON, "img-001") || !bytesContains(rawMediaJSON, "900ms tail latency") {
		t.Fatalf("unexpected chat media payload: %s", rawMediaJSON)
	}

	// 2. send_task_report outside IM session deterministically hydrates and returns artifact links.
	directRes, err := srv.executeMCPTool(context.Background(), alice, "send_task_report", map[string]interface{}{
		"job_id": job.ID,
		"format": "docx",
	})
	if err != nil {
		t.Fatalf("direct send_task_report failed: %v", err)
	}
	directMap := directRes.(map[string]interface{})
	if directMap["ok"] != true || directMap["artifact"] == nil {
		t.Fatalf("unexpected direct send_task_report result: %+v", directMap)
	}

	// 3. send_task_report inside IM MCP session emits report_ready outbound event with DeliverToIM=true
	//    and keeps root diagnosis untouched.
	sess := &chatEphemeralMCPSession{
		InboundReq: model.ChatInboundRequest{
			Channel:   "welink",
			GroupID:   "grp-mcp-sr",
			MessageID: "m-mcp-sr-1",
			SenderID:  "alice",
			Text:      "发 docx 报告",
		},
	}
	imCtx := withChatMCPSession(context.Background(), sess)
	imRes, err := srv.executeMCPTool(imCtx, alice, "send_task_report", map[string]interface{}{
		"job_id": job.ID,
		"format": "docx",
	})
	if err != nil {
		t.Fatalf("IM session send_task_report failed: %v", err)
	}
	imMap := imRes.(map[string]interface{})
	if imMap["ok"] != true || imMap["action"] != "send_report" {
		t.Fatalf("unexpected IM send_task_report result: %+v", imMap)
	}
	evs, _ := srv.store.ListChatOutboundEventsAfter(0, "welink", 20)
	if len(evs) == 0 {
		t.Fatal("expected outbound report_ready event from IM send_task_report")
	}
	last := evs[len(evs)-1]
	if last.Status != "report_ready" || last.GroupID != "grp-mcp-sr" || len(last.Artifacts) != 1 || !last.Artifacts[0].DeliverToIM {
		t.Fatalf("unexpected outbound event: %+v", last)
	}
	dlReq := httptest.NewRequest(http.MethodGet, "/api/chat/v1/jobs/"+job.ID+"/artifacts/"+last.Artifacts[0].ArtifactID, nil)
	dlReq.Header.Set("X-Chat-Gateway-Secret", "mcp-sr-media-secret")
	dlReq.Header.Set("X-Chat-Channel", "welink")
	dlReq.Header.Set("X-Chat-Group-ID", "grp-mcp-sr")
	dlRec := httptest.NewRecorder()
	srv.handleChatJobSubroute(dlRec, dlReq)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 downloading artifact sent via MCP, got %d: %s", dlRec.Code, dlRec.Body.String())
	}
	fresh, _ := srv.store.GetDiagnosis(job.ID)
	if fresh.Issues[0].Status != "done" || fresh.Issues[0].Result.Summary != "Disk stall confirmed" {
		t.Fatalf("root diagnosis mutated by send_task_report: %+v", fresh.Issues[0])
	}
}

func bytesContains(b []byte, sub string) bool {
	return len(sub) == 0 || (len(b) >= len(sub) && stringContains(string(b), sub))
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestIMNaturalLanguageGenerateAndSendLatestReport(t *testing.T) {
	// Prompt guard: immutableIMCoreSystemPrompt must instruct IM LLM/executor modes to call report tools.
	sysPrompt := immutableIMCoreSystemPrompt()
	if !stringContains(sysPrompt, "regenerate_task_report") || !stringContains(sysPrompt, "send_task_report") {
		t.Fatalf("immutableIMCoreSystemPrompt must instruct calling regenerate_task_report and send_task_report: %s", sysPrompt)
	}

	srv, _, _ := newGroupArchiveTestServer(t, "im-nl-report-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-im-nl-1")
	_ = os.MkdirAll(extractDir, 0755)
	_ = srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-im-nl-1",
		Username:      "alice",
		Filename:      "nl.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	})
	existingCfg, err := srv.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		Revision: existingCfg.Revision,
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "ReportBot", Executor: "builtin"},
		},
		ReportPolicy: &model.ReportOutputPolicy{
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep",
				IMDeliveryMode:  "link_only",
				Formats:         []string{"docx", "md"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	job := &model.DiagnosisJob{
		ID:        "task-im-nl-1",
		Owner:     "alice",
		Kind:      "solo",
		ArchiveID: "arc-im-nl-1",
		Symptom:   "Latest historical OSD stall",
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "ag-lead", Name: "Lead", Executor: "builtin"},
			},
			ResolvedReportDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep",
				IMDeliveryMode:  "link_only",
				Formats:         []string{"docx", "md"},
			},
		},
		Issues: []model.DiagnosisIssue{{
			ID:     "i-solo",
			Status: "done",
			Result: &model.DiagnosisFinding{Summary: "orig summary", Report: "## 原诊断报告\n根因已确认"},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "# 正式诊断报告\n\n基于历史任务生成。", model.DiagnosisUsage{TotalTokens: 12}, nil
	}

	user := &model.User{Username: "alice", Role: "user", Status: "active"}
	nlReq := model.ChatInboundRequest{
		Channel:   "welink",
		GroupID:   "grp-nl-1",
		MessageID: "m-nl-1",
		SenderID:  "alice",
		Text:      "基于最近的历史任务生成报告发送给我",
	}
	resp := srv.handleNewChatRequest(context.Background(), user, nlReq, nlReq.Text)
	if resp.Action != "report_regenerating" || resp.JobID != job.ID {
		t.Fatalf("expected report_regenerating for %s, got %+v", job.ID, resp)
	}

	var readyEv *model.ChatOutboundEvent
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		evs, _ := srv.store.ListChatOutboundEventsAfter(0, "welink", 20)
		for i := range evs {
			if evs[i].JobID == job.ID && evs[i].Status == "report_ready" {
				readyEv = &evs[i]
				break
			}
		}
		if readyEv != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if readyEv == nil {
		t.Fatal("timed out waiting for report_ready event after natural-language generate report request")
	}
	hasFile := false
	for _, art := range readyEv.Artifacts {
		if art.DeliverToIM && art.MediaKind == "file" {
			hasFile = true
			break
		}
	}
	if !hasFile {
		t.Fatalf("expected explicit IM request to upgrade link_only and deliver file attachment, got %+v", readyEv.Artifacts)
	}

	// Verify root diagnosis status & report remain untouched.
	fresh, _ := srv.store.GetDiagnosis(job.ID)
	if fresh.Issues[0].Status != "done" || fresh.Issues[0].Result.Report != "## 原诊断报告\n根因已确认" {
		t.Fatalf("root diagnosis mutated: %+v", fresh.Issues[0])
	}

	// Also verify unbound natural-language send-report request hits send_report deterministically.
	sendReq := model.ChatInboundRequest{
		Channel:   "welink",
		GroupID:   "grp-nl-1",
		MessageID: "m-nl-2",
		SenderID:  "alice",
		Text:      "把最近任务的 md 报告发给我",
	}
	sendResp := srv.handleNewChatRequest(context.Background(), user, sendReq, sendReq.Text)
	if sendResp.Action != "send_report" || sendResp.JobID != job.ID {
		t.Fatalf("expected send_report for %s, got %+v", job.ID, sendResp)
	}

	// Verify fallbackChatRoute routes natural-language generate report before task_result summary.
	fbResp := srv.fallbackChatRoute(context.Background(), user, model.ChatInboundRequest{
		Channel:   "welink",
		GroupID:   "grp-nl-fb",
		MessageID: "m-nl-3",
		SenderID:  "alice",
		Text:      "基于最近的历史任务生成报告发送给我",
	}, "基于最近的历史任务生成报告发送给我", "", nil, nil, "ai_unavailable", nil)
	if fbResp.Action != "report_regenerating" {
		t.Fatalf("expected fallbackChatRoute to route to report_regenerating, got %+v", fbResp)
	}
	waitDone := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDone) {
		evs, _ := srv.store.ListChatOutboundEventsAfter(0, "welink", 50)
		found := false
		for i := range evs {
			if evs[i].JobID == job.ID && evs[i].GroupID == "grp-nl-fb" && evs[i].Status == "report_ready" {
				found = true
				break
			}
		}
		if found {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
}
