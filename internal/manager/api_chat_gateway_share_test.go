package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestChatWebURLArchiveReturnsReusableShareLink(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "share-gw-secret",
		PublicWebURL: "https://dla.example.com",
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID:       "arc-share-1",
		Filename: "osd-logs.tar.gz",
		Status:   "ready",
	})

	u1 := srv.chatWebURL("archive", "arc-share-1")
	u2 := srv.chatWebURL("archive", "arc-share-1")
	if u1 == "" || u1 != u2 {
		t.Fatalf("expected stable reusable share URL, got u1=%q u2=%q", u1, u2)
	}
	parsed, err := url.Parse(u1)
	if err != nil {
		t.Fatalf("invalid URL %q: %v", u1, err)
	}
	q := parsed.Query()
	if q.Get("archive_id") != "arc-share-1" || !strings.HasPrefix(q.Get("share"), "sh_") {
		t.Fatalf("expected ?archive_id=arc-share-1&share=sh_..., got %q", u1)
	}
	shareID := q.Get("share")

	// Verify upload completion callback replies with the exact share link in WebURL and Text.
	payload, _ := json.Marshal(model.ChatUploadCompleteRequest{
		ActionID:   "cact-share-1",
		Channel:    "im",
		GroupID:    "grp-share",
		SenderID:   "admin",
		ArchiveIDs: []string{"arc-share-1"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/uploads/complete", bytes.NewReader(payload))
	req.Header.Set("X-Chat-Gateway-Secret", "share-gw-secret")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChatUploadComplete(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("handleChatUploadComplete failed: %d %s", w.Code, w.Body.String())
	}

	evs, err := st.ListChatOutboundEventsAfter(0, "im", 20)
	if err != nil {
		t.Fatalf("list outbound failed: %v", err)
	}
	found := false
	for _, ev := range evs {
		if ev.Status == "upload_done" && ev.GroupID == "grp-share" {
			if ev.WebURL != u1 || !strings.Contains(ev.Text, shareID) {
				t.Fatalf("expected upload_done outbound event with share URL %q, got web_url=%q text=%q", u1, ev.WebURL, ev.Text)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("expected upload_done event for grp-share, got %+v", evs)
	}

	// Verify anonymous share lookup works without login token.
	sh, err := st.GetShareLink(shareID)
	if err != nil || sh == nil || sh.ArchiveID != "arc-share-1" {
		t.Fatalf("expected persisted share link for arc-share-1, got sh=%+v err=%v", sh, err)
	}
}

func TestChatWebURLJobAndMCPGettersReturnShareLinks(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "share-gw-secret",
		PublicWebURL: "https://dla.example.com",
	})
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}

	_ = st.SaveArchive(&model.LogArchive{
		ID:       "arc-rep-1",
		Filename: "osd-report.tar.gz",
		Status:   "ready",
	})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID:   "arc-rep-1",
		ArchiveName: "osd-report.tar.gz",
		Status:      "done",
		SummaryText: "ok",
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID:        "task-share-1",
		Kind:      "squad",
		ArchiveID: "arc-rep-1",
		Owner:     "admin",
		Symptom:   "OSD latency spike",
		Issues: []model.DiagnosisIssue{
			{
				ID:     "iss-1",
				Kind:   "root",
				Title:  "root",
				Status: "done",
				Result: &model.DiagnosisFinding{Summary: "latency caused by slow disk"},
			},
		},
	})

	jobURL1 := srv.chatWebURL("job", "task-share-1")
	jobURL2 := srv.chatWebURL("job", "task-share-1")
	if jobURL1 == "" || jobURL1 != jobURL2 {
		t.Fatalf("expected stable reusable job share URL, got %q vs %q", jobURL1, jobURL2)
	}
	if strings.Contains(jobURL1, "#diagnosis/") {
		t.Fatalf("expected share URL instead of legacy #diagnosis/ hash, got %q", jobURL1)
	}
	parsedJob, err := url.Parse(jobURL1)
	if err != nil {
		t.Fatalf("invalid job URL %q: %v", jobURL1, err)
	}
	jq := parsedJob.Query()
	if jq.Get("archive_id") != "arc-rep-1" || jq.Get("job_id") != "task-share-1" || !strings.HasPrefix(jq.Get("share"), "sh_") {
		t.Fatalf("unexpected job share query params: %q", jobURL1)
	}

	taskRes, err := srv.agentGetTaskResult(admin, "task-share-1", 4000)
	if err != nil {
		t.Fatalf("agentGetTaskResult failed: %v", err)
	}
	if taskRes["web_url"] != jobURL1 || taskRes["report_url"] != jobURL1 {
		t.Fatalf("expected task result web_url/report_url=%q, got web_url=%v report_url=%v", jobURL1, taskRes["web_url"], taskRes["report_url"])
	}

	arcRes, err := srv.agentGetArchive(admin, "arc-rep-1")
	if err != nil {
		t.Fatalf("agentGetArchive failed: %v", err)
	}
	arcURL, _ := arcRes["web_url"].(string)
	if !strings.Contains(arcURL, "archive_id=arc-rep-1") || !strings.Contains(arcURL, "share=sh_") {
		t.Fatalf("expected archive share web_url, got %q", arcURL)
	}

	repRes, err := srv.agentGetArchiveReport(admin, "arc-rep-1", "", 10)
	if err != nil {
		t.Fatalf("agentGetArchiveReport failed: %v", err)
	}
	if repRes["web_url"] != arcURL || repRes["report_url"] != arcURL {
		t.Fatalf("expected archive report web_url/report_url=%q, got web_url=%v report_url=%v", arcURL, repRes["web_url"], repRes["report_url"])
	}

	// Verify job-only share link (empty ArchiveID) succeeds via GET /api/shares/{id}.
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID:      "task-noarc-1",
		Kind:    "solo",
		Owner:   "admin",
		Symptom: "no archive job",
		Issues: []model.DiagnosisIssue{
			{ID: "iss-noarc-1", Kind: "root", Title: "root", Status: "done"},
		},
	})
	noArcURL := srv.chatWebURL("job", "task-noarc-1")
	parsedNoArc, err := url.Parse(noArcURL)
	if err != nil {
		t.Fatalf("invalid no-archive job URL %q: %v", noArcURL, err)
	}
	noArcShareID := parsedNoArc.Query().Get("share")
	if parsedNoArc.Query().Get("job_id") != "task-noarc-1" || parsedNoArc.Query().Get("archive_id") != "" || !strings.HasPrefix(noArcShareID, "sh_") {
		t.Fatalf("unexpected no-archive job share URL: %q", noArcURL)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/shares/"+noArcShareID, nil)
	req.SetPathValue("id", noArcShareID)
	w := httptest.NewRecorder()
	srv.handleShareItem(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for job-only share link, got %d %s", w.Code, w.Body.String())
	}

	// Verify MCP get_task returns web_url and report_url in both compact and full modes.
	fullTask, err := srv.executeMCPTool(context.Background(), admin, "get_task", map[string]interface{}{"job_id": "task-share-1"})
	if err != nil {
		t.Fatalf("mcp get_task (full) failed: %v", err)
	}
	rawFull, _ := json.Marshal(fullTask)
	var fullMap map[string]interface{}
	_ = json.Unmarshal(rawFull, &fullMap)
	if fullMap["web_url"] != jobURL1 || fullMap["report_url"] != jobURL1 {
		t.Fatalf("expected full get_task web_url/report_url=%q, got web_url=%v report_url=%v", jobURL1, fullMap["web_url"], fullMap["report_url"])
	}

	compactTask, err := srv.executeMCPTool(context.Background(), admin, "get_task", map[string]interface{}{"job_id": "task-share-1", "compact": true})
	if err != nil {
		t.Fatalf("mcp get_task (compact) failed: %v", err)
	}
	rawCompact, _ := json.Marshal(compactTask)
	var compactMap map[string]interface{}
	_ = json.Unmarshal(rawCompact, &compactMap)
	if compactMap["web_url"] != jobURL1 || compactMap["report_url"] != jobURL1 {
		t.Fatalf("expected compact get_task web_url/report_url=%q, got web_url=%v report_url=%v", jobURL1, compactMap["web_url"], compactMap["report_url"])
	}
}

func TestShareLinkCoverageAcrossArchiveAndCreateShareTools(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "share-gw-secret",
		PublicWebURL: "https://dla.example.com",
	})
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}

	_ = st.SaveArchive(&model.LogArchive{
		ID:          "arc-cov-1",
		Filename:    "cluster-logs.tar.gz",
		Status:      "ready",
		ExtractPath: t.TempDir(),
		HasReport:   true,
	})
	_ = st.CreateDiagnosis(&model.DiagnosisJob{
		ID:      "task-cov-noarc",
		Kind:    "squad",
		Owner:   "admin",
		Symptom: "no archive squad task",
		Issues:  []model.DiagnosisIssue{{ID: "iss-1", Kind: "root", Title: "root", Status: "done"}},
	})

	// 1. list_archives items include web_url and share_url.
	listRes, err := srv.agentListArchives(admin, "", "", "", 10, 0)
	if err != nil {
		t.Fatalf("agentListArchives failed: %v", err)
	}
	items, _ := listRes["items"].([]map[string]interface{})
	if len(items) == 0 {
		t.Fatalf("expected archive items, got %+v", listRes)
	}
	var arcURL string
	for _, it := range items {
		if it["id"] == "arc-cov-1" {
			arcURL, _ = it["web_url"].(string)
			if arcURL == "" || it["share_url"] != arcURL || !strings.Contains(arcURL, "archive_id=arc-cov-1") || !strings.Contains(arcURL, "share=sh_") {
				t.Fatalf("unexpected list_archives item URLs: %+v", it)
			}
		}
	}
	if arcURL == "" {
		t.Fatalf("arc-cov-1 not found in list_archives: %+v", items)
	}

	// 2. get_archive includes web_url, share_url, and report_url when has_report is true.
	getRes, err := srv.agentGetArchive(admin, "arc-cov-1")
	if err != nil {
		t.Fatalf("agentGetArchive failed: %v", err)
	}
	if getRes["web_url"] != arcURL || getRes["share_url"] != arcURL || getRes["report_url"] != arcURL {
		t.Fatalf("expected get_archive web_url/share_url/report_url=%q, got %+v", arcURL, getRes)
	}

	// 3. list_archive_files includes web_url and share_url.
	filesRes, err := srv.agentListArchiveFiles(context.Background(), admin, "arc-cov-1", "", 10)
	if err != nil {
		t.Fatalf("agentListArchiveFiles failed: %v", err)
	}
	if filesRes["web_url"] != arcURL || filesRes["share_url"] != arcURL {
		t.Fatalf("expected list_archive_files web_url/share_url=%q, got %+v", arcURL, filesRes)
	}

	// 4. create_share_link includes file= query param and web_url/share_url.
	fileShareRes, err := srv.executeMCPTool(context.Background(), admin, "create_share_link", map[string]interface{}{
		"archive_id": "arc-cov-1",
		"file_path":  "var/log/osd.log",
	})
	if err != nil {
		t.Fatalf("create_share_link (file) failed: %v", err)
	}
	fileMap, _ := fileShareRes.(map[string]interface{})
	fileURL, _ := fileMap["share_url"].(string)
	parsedFile, err := url.Parse(fileURL)
	if err != nil {
		t.Fatalf("invalid file share URL %q: %v", fileURL, err)
	}
	fq := parsedFile.Query()
	if fq.Get("archive_id") != "arc-cov-1" || fq.Get("file") != "var/log/osd.log" || !strings.HasPrefix(fq.Get("share"), "sh_") {
		t.Fatalf("expected file share query params, got %q", fileURL)
	}
	if fileMap["web_url"] != fileURL {
		t.Fatalf("expected web_url=%q, got %v", fileURL, fileMap["web_url"])
	}

	// 5. create_share_link supports job-only share links without archive_id.
	jobShareRes, err := srv.executeMCPTool(context.Background(), admin, "create_share_link", map[string]interface{}{
		"job_id": "task-cov-noarc",
	})
	if err != nil {
		t.Fatalf("create_share_link (job-only) failed: %v", err)
	}
	jobMap, _ := jobShareRes.(map[string]interface{})
	jobURL, _ := jobMap["share_url"].(string)
	parsedJob, err := url.Parse(jobURL)
	if err != nil {
		t.Fatalf("invalid job share URL %q: %v", jobURL, err)
	}
	jq := parsedJob.Query()
	if jq.Get("job_id") != "task-cov-noarc" || jq.Get("archive_id") != "" || !strings.HasPrefix(jq.Get("share"), "sh_") {
		t.Fatalf("expected job-only share query params, got %q", jobURL)
	}
	if jobMap["web_url"] != jobURL || jobMap["report_url"] != jobURL {
		t.Fatalf("expected web_url/report_url=%q, got web_url=%v report_url=%v", jobURL, jobMap["web_url"], jobMap["report_url"])
	}
}
