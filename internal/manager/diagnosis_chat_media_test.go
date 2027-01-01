package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func TestDiagnosisChatMediaToolsAndFileAccessWhitelist(t *testing.T) {
	extractDir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	img.Set(1, 1, color.RGBA{R: 255, G: 128, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	res, err := worker.PersistChatMediaToDir(extractDir, "arc-cm-1", []worker.IncomingChatMedia{
		{
			Data: buf.Bytes(),
			Meta: model.ChatMediaMetaInput{
				MessageID:     "m-10",
				SenderName:    "Alice",
				OriginalName:  "panel.png",
				ContextText:   "Cluster latency spike",
				VisionSummary: "IOPS dropped to 0 at 15:04",
				Source:        "same_message",
			},
		},
	})
	if err != nil || res.Added != 1 {
		t.Fatalf("persist chat media failed: res=%+v err=%v", res, err)
	}
	item := res.Items[0]

	// Component-scoped custom FileAccess MUST still allow _chat_context/* paths.
	strictFA := &model.ComponentFileAccess{
		Mode:    "custom",
		Include: []string{"**/osd*.log"},
	}
	if ok, reason := diagnosis.MatchComponentFileAccess("OSD", strictFA, model.ChatMediaManifestRelPath); !ok {
		t.Fatalf("expected manifest allowed under strict FileAccess, got ok=%v reason=%s", ok, reason)
	}
	if ok, reason := diagnosis.MatchComponentFileAccess("OSD", strictFA, item.RelPath); !ok {
		t.Fatalf("expected chat image allowed under strict FileAccess, got ok=%v reason=%s", ok, reason)
	}
	if ok, _ := diagnosis.MatchComponentFileAccess("OSD", strictFA, "mdc/other.log"); ok {
		t.Fatalf("unrelated component log must remain denied")
	}

	// Verify list_chat_media and read_chat_image tool handlers.
	srv := &Server{}
	archive := &model.LogArchive{
		ID:            "arc-cm-1",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
	}
	listRaw, err := srv.diagnosisToolListChatMedia(context.Background(), archive, "")
	if err != nil {
		t.Fatalf("list_chat_media failed: %v", err)
	}
	var listResp struct {
		Count int                   `json:"count"`
		Items []model.ChatMediaItem `json:"items"`
	}
	if err := json.Unmarshal(listRaw, &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Count != 1 || listResp.Items[0].ImageID != item.ImageID {
		t.Fatalf("unexpected list_chat_media response: %+v", listResp)
	}

	readRaw, err := srv.diagnosisToolReadChatImage(context.Background(), archive, item.ImageID, "")
	if err != nil {
		t.Fatalf("read_chat_image failed: %v", err)
	}
	var readResp struct {
		ImageID    string `json:"image_id"`
		MimeType   string `json:"mime_type"`
		Base64Data string `json:"base64_data"`
	}
	if err := json.Unmarshal(readRaw, &readResp); err != nil {
		t.Fatal(err)
	}
	if readResp.ImageID != item.ImageID || readResp.MimeType != "image/png" || readResp.Base64Data == "" {
		t.Fatalf("unexpected read_chat_image response: %+v", readResp)
	}

	if _, err := srv.diagnosisToolReadChatImage(context.Background(), archive, "img_missing", ""); err == nil {
		t.Fatalf("expected error for unknown image_id")
	}

	// Ensure empty archive without _chat_context/ returns count=0 cleanly.
	emptyDir := filepath.Join(t.TempDir(), "empty")
	_ = os.MkdirAll(emptyDir, 0755)
	emptyRaw, err := srv.diagnosisToolListChatMedia(context.Background(), &model.LogArchive{ID: "arc-empty", ExtractPath: emptyDir, StorageNodeID: "manager_primary"}, "")
	if err != nil {
		t.Fatalf("expected empty manifest without error, got %v", err)
	}
	var emptyResp struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(emptyRaw, &emptyResp); err != nil || emptyResp.Count != 0 {
		t.Fatalf("expected count=0, got %s err=%v", string(emptyRaw), err)
	}
}
