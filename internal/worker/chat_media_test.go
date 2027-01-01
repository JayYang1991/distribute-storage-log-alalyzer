package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestPersistChatMedia_ValidateDedupPermissionsAndConcurrent(t *testing.T) {
	extractDir := t.TempDir()
	pngA := makeTestPNG(t, 12, 8, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	pngB := makeTestPNG(t, 16, 10, color.RGBA{R: 0, G: 0, B: 255, A: 255})
	gifFake := append([]byte("GIF89a"), make([]byte, 20)...)
	textFake := []byte("this is not an image file content")

	res, err := PersistChatMediaToDir(extractDir, "arc-test-1", []IncomingChatMedia{
		{
			Data: pngA,
			Meta: model.ChatMediaMetaInput{
				RefID:        "ref-1",
				MessageID:    "msg-1",
				OriginalName: "../../evil/path/screen1.png",
				SenderID:     "u1",
				SenderName:   "Alice",
				SentAt:       time.Date(2026, 12, 31, 15, 4, 12, 0, time.UTC),
				ContextText:  "OSD down screenshot",
				Source:       "same_message",
			},
		},
		{Data: gifFake, Meta: model.ChatMediaMetaInput{OriginalName: "sticker.gif"}},
		{Data: textFake, Meta: model.ChatMediaMetaInput{OriginalName: "fake.png"}},
		{Data: make([]byte, model.MaxChatMediaBytes+1), Meta: model.ChatMediaMetaInput{OriginalName: "huge.png"}},
	})
	if err != nil {
		t.Fatalf("PersistChatMediaToDir failed: %v", err)
	}
	if res.Added != 1 || res.Deduplicated != 0 || len(res.Rejected) != 3 {
		t.Fatalf("unexpected result: added=%d dedup=%d rejected=%v", res.Added, res.Deduplicated, res.Rejected)
	}
	item := res.Items[0]
	if item.MimeType != "image/png" || item.Width != 12 || item.Height != 8 || item.OriginalName != "screen1.png" {
		t.Fatalf("unexpected item metadata: %+v", item)
	}
	if !model.IsChatContextMedia(item.RelPath) {
		t.Fatalf("expected rel_path under _chat_context/images/, got %q", item.RelPath)
	}

	// Verify sandbox nobody-readable permissions (0755 dir, 0644 file & manifest).
	ctxDir := filepath.Join(extractDir, model.ChatContextDir)
	imgDir := filepath.Join(ctxDir, model.ChatMediaImagesSubdir)
	imgPath := filepath.Join(extractDir, filepath.FromSlash(item.RelPath))
	manifestPath := filepath.Join(ctxDir, model.ChatMediaManifestName)
	for _, dir := range []string{ctxDir, imgDir} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat dir %s: %v", dir, err)
		}
		if fi.Mode().Perm()&0055 != 0055 {
			t.Fatalf("dir %s mode %o is not world traversable", dir, fi.Mode().Perm())
		}
	}
	for _, file := range []string{imgPath, manifestPath} {
		fi, err := os.Stat(file)
		if err != nil {
			t.Fatalf("stat file %s: %v", file, err)
		}
		if fi.Mode().Perm()&0044 != 0044 {
			t.Fatalf("file %s mode %o is not world readable", file, fi.Mode().Perm())
		}
	}

	// Re-upload same image with VisionSummary -> deduplicated & summary enriched.
	res2, err := PersistChatMediaToDir(extractDir, "arc-test-1", []IncomingChatMedia{
		{
			Data: pngA,
			Meta: model.ChatMediaMetaInput{
				OriginalName:  "dup.png",
				VisionSummary: "Screenshot shows osd.12 heartbeat timeout",
			},
		},
	})
	if err != nil {
		t.Fatalf("dedup call failed: %v", err)
	}
	if res2.Added != 0 || res2.Deduplicated != 1 {
		t.Fatalf("expected dedup=1, got added=%d dedup=%d", res2.Added, res2.Deduplicated)
	}
	if res2.Manifest.Items[0].VisionSummary != "Screenshot shows osd.12 heartbeat timeout" {
		t.Fatalf("expected VisionSummary backfilled, got %q", res2.Manifest.Items[0].VisionSummary)
	}

	// Concurrent writes with distinct images keep manifest intact.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			img := pngB
			if i > 0 {
				img = makeTestPNG(t, 10+i, 8, color.RGBA{R: uint8(i * 40), G: 100, B: 50, A: 255})
			}
			if _, err := PersistChatMediaToDir(extractDir, "arc-test-1", []IncomingChatMedia{{Data: img}}); err != nil {
				t.Errorf("concurrent persist %d failed: %v", i, err)
			}
		}()
	}
	wg.Wait()

	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m model.ChatMediaManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatalf("manifest json corrupted: %v", err)
	}
	if len(m.Items) != 5 {
		t.Fatalf("expected 5 unique images in manifest, got %d", len(m.Items))
	}
}

func TestHandleStorageChatMediaAndSearchExclusion(t *testing.T) {
	dataDir := t.TempDir()
	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Write a log file and an image containing a searchable ASCII marker.
	logPath := filepath.Join(extractDir, "storage.log")
	if err := os.WriteFile(logPath, []byte("2026-12-31 15:00:00 ERROR REAL_LOG_MARKER\n"), 0644); err != nil {
		t.Fatal(err)
	}

	pngBytes := makeTestPNG(t, 8, 8, color.RGBA{G: 200, A: 255})
	pngWithMarker := append(append([]byte{}, pngBytes...), []byte("REAL_LOG_MARKER")...)

	agent := &Agent{
		cfg: &config.Config{
			DataDir:      dataDir,
			ClusterToken: "secret-tok",
		},
		diskReady: true,
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("archive_id", "arc-1")
	_ = mw.WriteField("extract_path", extractDir)
	_ = mw.WriteField("meta", `[{"message_id":"m1","context_text":"SEARCH_MANIFEST_OK","source":"quoted"}]`)
	fw, err := mw.CreateFormFile("files", "capture.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(pngWithMarker)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/chat-media", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Cluster-Token", "secret-tok")
	rec := httptest.NewRecorder()
	agent.handleStorageChatMedia(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Search for REAL_LOG_MARKER: must match storage.log only, NOT _chat_context/images/*.png.
	searchRes, err := SearchLogsContext(context.Background(), extractDir, &model.SearchQuery{
		Keyword:  "REAL_LOG_MARKER",
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatalf("SearchLogsContext failed: %v", err)
	}
	for _, m := range searchRes.Hits {
		if model.IsChatContextMedia(m.FilePath) {
			t.Fatalf("search MUST skip _chat_context/images/, matched %q", m.FilePath)
		}
	}
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].FilePath != "storage.log" {
		t.Fatalf("expected 1 match in storage.log, got %+v", searchRes.Hits)
	}

	// Exact-file search explicitly targeting the image must also skip _chat_context/images/*.png.
	var saved model.ChatMediaUploadResult
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	exactRes, err := SearchLogsContext(context.Background(), extractDir, &model.SearchQuery{
		Keyword:        "REAL_LOG_MARKER",
		FilePaths:      []string{saved.Items[0].RelPath},
		ExactFilePaths: true,
		Page:           1,
		PageSize:       20,
	})
	if err != nil {
		t.Fatalf("SearchLogsContext exact failed: %v", err)
	}
	if len(exactRes.Hits) != 0 {
		t.Fatalf("exact search MUST skip _chat_context/images/, got %+v", exactRes.Hits)
	}

	// Search for SEARCH_MANIFEST_OK: _chat_context/media_manifest.json MUST remain searchable.
	manifestSearch, err := SearchLogsContext(context.Background(), extractDir, &model.SearchQuery{
		Keyword:  "SEARCH_MANIFEST_OK",
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatalf("SearchLogsContext manifest failed: %v", err)
	}
	if len(manifestSearch.Hits) == 0 || !model.IsChatContextManifest(manifestSearch.Hits[0].FilePath) {
		t.Fatalf("expected media_manifest.json to be searchable, got %+v", manifestSearch.Hits)
	}

	// scanExtractedFiles must skip image binary line counting.
	inv, _ := scanExtractedFiles(extractDir, map[string]int64{})
	for _, f := range inv {
		if model.IsChatContextMedia(f.RelativePath) {
			t.Fatalf("scanExtractedFiles MUST skip image binary %q", f.RelativePath)
		}
	}

	// handleStorageScanFile must reject _chat_context/images/*.png.
	scanBody, _ := json.Marshal(model.WorkerScanFileRequest{
		ExtractPath: extractDir,
		FilePath:    saved.Items[0].RelPath,
	})
	scanReq := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(scanBody))
	scanReq.Header.Set("X-Cluster-Token", "secret-tok")
	scanRec := httptest.NewRecorder()
	agent.handleStorageScanFile(scanRec, scanReq)
	if scanRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for scanning chat media image, got %d: %s", scanRec.Code, scanRec.Body.String())
	}
}
