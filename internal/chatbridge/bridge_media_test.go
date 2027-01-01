package chatbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type mediaNopAdapter struct{}

func (n *mediaNopAdapter) Start(context.Context, func(InboundMessage)) error { return nil }
func (n *mediaNopAdapter) Send(context.Context, OutboundMessage) (string, error) {
	return "bot-1", nil
}
func (n *mediaNopAdapter) Close() error { return nil }

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBridgeUploadFilesAttachesChatMediaGracefully(t *testing.T) {
	pngData := testPNGBytes(t)
	var (
		mu             sync.Mutex
		gotLogName     string
		gotMediaPath   string
		gotMediaFiles  int
		gotMetaJSON    string
		gotCompleteIDs []string
		mediaShould500 bool
	)

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/log.tar.gz":
			_, _ = w.Write([]byte("raw-archive-bytes"))
		case "/shot.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer imgSrv.Close()

	mgrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(4 << 20)
			if hs := r.MultipartForm.File["file"]; len(hs) > 0 {
				gotLogName = hs[0].Filename
			}
			_, _ = w.Write([]byte(`{"id":"arc-100"}`))
		case strings.HasSuffix(r.URL.Path, "/media"):
			gotMediaPath = r.URL.Path
			if mediaShould500 {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_ = r.ParseMultipartForm(4 << 20)
			gotMediaFiles = len(r.MultipartForm.File["files"])
			gotMetaJSON = r.FormValue("meta")
			_, _ = w.Write([]byte(`{"ok":true,"added":1}`))
		case r.URL.Path == "/api/chat/v1/uploads/complete":
			var payload struct {
				ArchiveIDs []string `json:"archive_ids"`
				Error      string   `json:"error"`
			}
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &payload)
			if payload.Error != "" {
				t.Errorf("unexpected upload error reported: %s", payload.Error)
			}
			gotCompleteIDs = payload.ArchiveIDs
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer mgrSrv.Close()

	br, err := NewBridge(mgrSrv.URL, "sec", "welink", "", &mediaNopAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	br.uploadClient = mgrSrv.Client()

	msg := InboundMessage{Channel: "welink", GroupID: "grp-1", MessageID: "m1", SenderID: "alice"}
	act := BridgeAction{
		Type:     "upload_files",
		ActionID: "act-1",
		SenderID: "alice",
		FileRefs: []FileRef{{RefID: "f1", Name: "logs.tar.gz", DownloadURL: imgSrv.URL + "/log.tar.gz"}},
		ImageRefs: []FileRef{
			{RefID: "i1", MessageID: "m1", Name: "shot.png", Kind: "image", DownloadURL: imgSrv.URL + "/shot.png", Snippet: "disk timeout", Source: "same_message"},
			{RefID: "i-huge", MessageID: "m1", Name: "huge.png", Kind: "image", Size: maxAttachMediaBytes + 10, DownloadURL: imgSrv.URL + "/shot.png"},
		},
		ImageVisionSummaries: map[string]string{"i1": "OSD heartbeat lost"},
	}
	br.executeUploadFilesAction(context.Background(), msg, act)

	mu.Lock()
	if gotLogName != "logs.tar.gz" {
		mu.Unlock()
		t.Fatalf("expected original log archive uploaded untouched, got %q", gotLogName)
	}
	if gotMediaPath != "/api/chat/v1/archives/arc-100/media" || gotMediaFiles != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 media file posted to /arc-100/media, got path=%q count=%d", gotMediaPath, gotMediaFiles)
	}
	if !strings.Contains(gotMetaJSON, "OSD heartbeat lost") || !strings.Contains(gotMetaJSON, "disk timeout") {
		mu.Unlock()
		t.Fatalf("expected meta to carry context & vision summary, got %s", gotMetaJSON)
	}
	if len(gotCompleteIDs) != 1 || gotCompleteIDs[0] != "arc-100" {
		mu.Unlock()
		t.Fatalf("expected upload complete for arc-100, got %v", gotCompleteIDs)
	}
	// Now verify image upload failure degrades gracefully and never fails the main archive upload.
	mediaShould500 = true
	gotCompleteIDs = nil
	mu.Unlock()

	br.executeUploadFilesAction(context.Background(), msg, act)
	mu.Lock()
	defer mu.Unlock()
	if len(gotCompleteIDs) != 1 || gotCompleteIDs[0] != "arc-100" {
		t.Fatalf("expected main archive upload to still complete when media upload returns 500, got %v", gotCompleteIDs)
	}
}
