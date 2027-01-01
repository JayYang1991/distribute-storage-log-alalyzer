package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func makeManagerTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 10, 6))
	img.Set(2, 2, color.RGBA{B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelectChatImageRefsFilteringAndWindow(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 30, 0, 0, time.UTC)
	req := model.ChatInboundRequest{
		MessageID:  "m-cur",
		SenderID:   "u1",
		SenderName: "Alice",
		Text:       "here are the logs and screenshot",
		FileRefs: []model.ChatFileRef{
			{RefID: "img-ok", Name: "err.png", Kind: "image", Size: 20 << 10},
			{RefID: "img-gif", Name: "lol.gif", Kind: "image", MimeType: "image/gif", Size: 30 << 10},
			{RefID: "img-tiny", Name: "icon.png", Kind: "image", Size: 2 << 10},
			{RefID: "img-huge", Name: "raw.png", Kind: "image", Size: model.MaxChatMediaBytes + 1},
			{RefID: "not-img", Name: "logs.tar.gz", Kind: "archive", Size: 50 << 10},
		},
		QuotedMessage: &model.ChatQuotedMessage{
			MessageID: "m-q",
			SenderID:  "u2",
			Text:      "quoted alarm",
			Timestamp: now.Add(-2 * time.Hour), // quoted always included
			FileRefs: []model.ChatFileRef{
				{RefID: "img-q", Name: "alarm.jpg", MimeType: "image/jpeg", Size: 40 << 10},
				{RefID: "img-ok", Name: "dup.png", Kind: "image", Size: 20 << 10}, // dup RefID
			},
		},
		RecentMessages: []model.ChatContextMessage{
			{
				MessageID: "m-recent-ok",
				Timestamp: now.Add(-15 * time.Minute),
				Text:      "recent chart",
				FileRefs:  []model.ChatFileRef{{RefID: "img-recent", Name: "chart.webp", MimeType: "image/webp", Size: 25 << 10}},
			},
			{
				MessageID: "m-recent-old",
				Timestamp: now.Add(-45 * time.Minute),
				Text:      "too old",
				FileRefs:  []model.ChatFileRef{{RefID: "img-old", Name: "old.png", Kind: "image", Size: 25 << 10}},
			},
		},
	}

	got := selectChatImageRefs(req, now)
	if len(got) != 3 {
		t.Fatalf("expected 3 selected images (same/quoted/recent), got %d: %+v", len(got), got)
	}
	if got[0].RefID != "img-ok" || got[0].Source != "same_message" || got[0].Snippet != "here are the logs and screenshot" {
		t.Fatalf("unexpected first image: %+v", got[0])
	}
	if got[1].RefID != "img-q" || got[1].Source != "quoted" {
		t.Fatalf("unexpected second image: %+v", got[1])
	}
	if got[2].RefID != "img-recent" || got[2].Source != "recent_window" {
		t.Fatalf("unexpected third image: %+v", got[2])
	}

	// Cap at MaxChatMediaPerRequest (10).
	var many []model.ChatFileRef
	for i := 0; i < 15; i++ {
		many = append(many, model.ChatFileRef{RefID: fmt.Sprintf("r-%d", i), Name: fmt.Sprintf("s%d.png", i), Kind: "image", Size: 20 << 10})
	}
	capped := selectChatImageRefs(model.ChatInboundRequest{FileRefs: many}, now)
	if len(capped) != model.MaxChatMediaPerRequest {
		t.Fatalf("expected cap %d, got %d", model.MaxChatMediaPerRequest, len(capped))
	}
}

func TestHandleChatArchiveMedia_LocalPersistDedupAndAuth(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "test-secret")
	if existing, _ := srv.store.GetUserByUsername("bob"); existing == nil {
		if err := srv.store.SaveUser(&model.User{
			Username:    "bob",
			Role:        model.RoleUser,
			Status:      "active",
			Permissions: []string{model.PermArchiveUpload},
		}); err != nil {
			t.Fatal(err)
		}
	}
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-media-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	arc := &model.LogArchive{
		ID:            "arc-media-1",
		Username:      "alice",
		Filename:      "test.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	}
	if err := srv.store.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}
	if srv.cfg == nil {
		srv.cfg = &config.Config{}
	}

	pngBytes := makeManagerTestPNG(t)
	postMedia := func(sender, groupID string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("meta", `[{"ref_id":"i1","message_id":"m1","context_text":"alert shot","source":"same_message"}]`)
		fw, err := mw.CreateFormFile("files", "alert.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(pngBytes)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/archives/arc-media-1/media", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Chat-Gateway-Secret", "test-secret")
		req.Header.Set("X-Chat-Sender-ID", sender)
		req.Header.Set("X-Chat-Channel", "welink")
		req.Header.Set("X-Chat-Group-ID", groupID)
		rec := httptest.NewRecorder()
		srv.handleChatArchiveSubroute(rec, req)
		return rec
	}

	// Owner upload succeeds.
	rec1 := postMedia("alice", "grp-1")
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var out1 model.ChatMediaUploadResult
	if err := json.Unmarshal(rec1.Body.Bytes(), &out1); err != nil {
		t.Fatal(err)
	}
	if out1.Added != 1 || len(out1.Manifest.Items) != 1 {
		t.Fatalf("unexpected upload result: %+v", out1)
	}

	// Unrelated user without access or group binding is rejected.
	recDeny := postMedia("bob", "grp-other")
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unrelated user, got %d: %s", recDeny.Code, recDeny.Body.String())
	}

	// Binding the archive to grp-1 allows group member bob to append screenshots incrementally (and dedups).
	if err := srv.store.SaveChatGroupArchive(&model.ChatGroupArchiveRecord{
		Channel:   "welink",
		GroupID:   "grp-1",
		ArchiveID: "arc-media-1",
		Owner:     "alice",
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	rec2 := postMedia("bob", "grp-1")
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for group-bound member, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var out2 model.ChatMediaUploadResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatal(err)
	}
	if out2.Added != 0 || out2.Deduplicated != 1 {
		t.Fatalf("expected dedup=1 on duplicate image, got %+v", out2)
	}
}
