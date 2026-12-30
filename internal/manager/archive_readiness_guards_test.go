package manager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestChatPipelineWaitArchiveReportFailsOnArchiveFailure(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store

	// 1. Immediate failure via onChatPipelineArchiveReady when archive fails while waiting for report.
	p1, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		SourceMode:      "executor_mcp",
		Preset:          "upload_and_report",
		Channel:         "im",
		GroupID:         "grp-wait-fail-1",
		ArchiveIDs:      []string{"arc-wait-fail-1"},
		AlreadyUploaded: true,
	})
	if err != nil {
		t.Fatalf("create p1 failed: %v", err)
	}
	if p1.Status != "waiting_event" || p1.CurrentStepIndex != 1 {
		t.Fatalf("expected p1 waiting at wait_archive_report, got status=%s step=%d", p1.Status, p1.CurrentStepIndex)
	}
	arc1 := &model.LogArchive{ID: "arc-wait-fail-1", Filename: "bad.tar.gz", Status: "failed", ErrorMsg: "corrupt gzip"}
	_ = st.SaveArchive(arc1)
	srv.onChatPipelineArchiveReady(arc1)

	got1, _ := st.GetChatPipeline(p1.ID)
	if got1.Status != "failed" || !strings.Contains(got1.LastError, "corrupt gzip") {
		t.Fatalf("expected p1 failed immediately on archive failure, got status=%s err=%s", got1.Status, got1.LastError)
	}

	// 2. Self-heal failure via sweepChatPipelines.
	p2, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		SourceMode:      "executor_mcp",
		Preset:          "upload_and_report",
		Channel:         "im",
		GroupID:         "grp-wait-fail-2",
		ArchiveIDs:      []string{"arc-wait-fail-2"},
		AlreadyUploaded: true,
	})
	if err != nil {
		t.Fatalf("create p2 failed: %v", err)
	}
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-wait-fail-2", Filename: "bad2.tar.gz", Status: "error", ErrorMsg: "disk full"})
	srv.sweepChatPipelines()

	got2, _ := st.GetChatPipeline(p2.ID)
	if got2.Status != "failed" || !strings.Contains(got2.LastError, "disk full") {
		t.Fatalf("expected p2 failed by sweeper on archive error, got status=%s err=%s", got2.Status, got2.LastError)
	}
}

func TestChatEntryPointsDeferWhenArchiveExtracting(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store
	zero := 0
	if gwCfg, err := st.GetChatGatewayConfig(); err == nil && gwCfg != nil {
		gwCfg.MaxActiveTasksPerGroup = &zero
		_ = st.SaveChatGatewayConfig(gwCfg)
	} else {
		srv.cfg.ChatGateway.MaxActiveTasksPerGroup = &zero
	}
	arc := &model.LogArchive{ID: "arc-cmd-extract", Filename: "big.tar.gz", Status: "extracting"}
	_ = st.SaveArchive(arc)

	// 1. Explicit /squad command defers into a pipeline instead of failing with "归档尚未就绪".
	req := model.ChatInboundRequest{Channel: "im", GroupID: "grp-cmd", MessageID: "m-cmd-1", SenderID: admin.Username}
	resp := srv.handleExplicitCommandTask(admin, req, "squad", "sq-1 node-1 写入超时", arc.ID)
	if resp.Action != "pipeline_started" || resp.PipelineID == "" {
		t.Fatalf("expected /squad to defer into pipeline while extracting, got %+v", resp)
	}

	// 2. confirm_squad bound reply defers into a pipeline when archive is still extracting.
	draft := &model.ChatPendingDraft{
		ID:          "cdraft-confirm-ext",
		Kind:        "confirm_squad",
		Action:      "create_squad_task",
		SquadID:     "sq-1",
		ArchiveID:   arc.ID,
		Title:       "OSD 超时",
		Description: "OSD 心跳超时导致掉线",
		MessageID:   "m-draft-1",
		Owner:       admin.Username,
		Channel:     "im",
		GroupID:     "grp-cmd",
	}
	_ = st.SaveChatDraft(draft)
	binding := &model.ChatBindingRecord{
		ID:      "cbind-confirm-ext",
		Channel: "im",
		GroupID: "grp-cmd",
		DraftID: draft.ID,
		Owner:   admin.Username,
	}
	cResp := srv.handleBoundChatReply(context.Background(), admin, req, binding, "确认")
	if cResp.Action != "pipeline_started" || cResp.PipelineID == "" {
		t.Fatalf("expected confirm_squad reply to defer into pipeline while extracting, got %+v", cResp)
	}

	// Once archive finishes extracting, both pipelines create their jobs cleanly.
	arc.Status = "ready"
	arc.ExtractPath = t.TempDir()
	_ = st.SaveArchive(arc)
	srv.onChatPipelineArchiveReady(arc)

	p1, _ := st.GetChatPipeline(resp.PipelineID)
	p2, _ := st.GetChatPipeline(cResp.PipelineID)
	if p1 == nil || p1.JobID == "" || p2 == nil || p2.JobID == "" {
		t.Fatalf("expected deferred pipelines to create jobs once ready, got p1=%+v p2=%+v", p1, p2)
	}
}

func TestMCPArchiveReadinessAndConcurrencyGuards(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store

	// 1. reextract_archive rejects extracting / analyzing / merging.
	for _, status := range []string{"extracting", "analyzing", "merging"} {
		id := "arc-busy-" + status
		_ = st.SaveArchive(&model.LogArchive{ID: id, Username: admin.Username, Filename: id + ".tar.gz", Status: status})
		if _, _, err := srv.executePlatformMCPTool(context.Background(), admin, "reextract_archive", map[string]interface{}{"archive_id": id}); err == nil || !strings.Contains(err.Error(), status) {
			t.Fatalf("expected reextract_archive to reject status=%s, got err=%v", status, err)
		}
	}

	// 2. rediagnose_archive, ReDiagnoseArchive, and RedetectArchiveCategory reject non-ready archives.
	arcNotReady := &model.LogArchive{ID: "arc-nr-diag", Username: admin.Username, Filename: "nr.tar.gz", Status: "extracting", ExtractPath: t.TempDir()}
	_ = st.SaveArchive(arcNotReady)
	if _, _, err := srv.executePlatformMCPTool(context.Background(), admin, "rediagnose_archive", map[string]interface{}{"archive_id": arcNotReady.ID}); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
		t.Fatalf("expected rediagnose_archive to reject non-ready archive, got err=%v", err)
	}
	if _, err := srv.ReDiagnoseArchive(arcNotReady); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
		t.Fatalf("expected ReDiagnoseArchive to reject non-ready archive, got err=%v", err)
	}
	if _, err := srv.RedetectArchiveCategory(arcNotReady, nil); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
		t.Fatalf("expected RedetectArchiveCategory to reject non-ready archive, got err=%v", err)
	}
}

func TestArchiveHTTPAndDiffReadinessGuards(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store
	staleArc := &model.LogArchive{
		ID:          "arc-stale",
		Username:    admin.Username,
		Filename:    "stale.tar.gz",
		Status:      "extracting",
		ExtractPath: t.TempDir(),
	}
	readyArc := &model.LogArchive{
		ID:          "arc-ready",
		Username:    admin.Username,
		Filename:    "ready.tar.gz",
		Status:      "ready",
		ExtractPath: t.TempDir(),
	}
	_ = st.SaveArchive(staleArc)
	_ = st.SaveArchive(readyArc)

	// Sub-archives / file list / tree nodes / identify version reject non-ready archive even with stale ExtractPath.
	for name, fn := range map[string]func(http.ResponseWriter, *http.Request){
		"sub_archives": func(w http.ResponseWriter, r *http.Request) { srv.handleArchiveSubArchives(w, r, staleArc) },
		"files_list":   func(w http.ResponseWriter, _ *http.Request) { srv.handleArchiveFilesList(w, staleArc) },
		"tree_nodes":   func(w http.ResponseWriter, r *http.Request) { srv.handleArchiveTreeNodes(w, r, staleArc) },
		"identify_ver": func(w http.ResponseWriter, r *http.Request) {
			srv.handleArchiveReparseVersion(w, r, admin, staleArc, true, true)
		},
	} {
		w := httptest.NewRecorder()
		fn(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400 for non-ready archive, got %d (%s)", name, w.Code, w.Body.String())
		}
	}

	// Diff comparison rejects when either archive is not ready.
	if _, err := srv.CompareArchiveScopesWithOptionsContext(context.Background(), staleArc.ID, "", readyArc.ID, "", nil); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
		t.Fatalf("expected diff to reject non-ready baseline archive, got err=%v", err)
	}
	if _, err := srv.CompareArchiveScopesWithOptionsContext(context.Background(), readyArc.ID, "", staleArc.ID, "", nil); err == nil || !strings.Contains(err.Error(), "尚未就绪") {
		t.Fatalf("expected diff to reject non-ready target archive, got err=%v", err)
	}
}
