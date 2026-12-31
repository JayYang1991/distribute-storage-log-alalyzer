package chatbridge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubGroupAppendAdapter struct {
	mu   sync.Mutex
	sent []OutboundMessage
}

func (a *stubGroupAppendAdapter) Start(_ context.Context, _ func(InboundMessage)) error { return nil }
func (a *stubGroupAppendAdapter) Send(_ context.Context, msg OutboundMessage) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, msg)
	return "bot-1", nil
}
func (a *stubGroupAppendAdapter) Close() error { return nil }

func TestBridge_DirectChatNoiseBypassAndAppendRouting(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node2.log")
	if err := os.WriteFile(logPath, []byte("ERROR timeout\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		gotInbound     map[string]interface{}
		gotAppendPath  string
		gotGroupName   string
		gotChatType    string
		gotUploadName  string
		gotArchiveName string
		gotComplete    map[string]interface{}
	)
	doneCh := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/chat/v1/inbound":
			raw, _ := io.ReadAll(r.Body)
			var payload map[string]interface{}
			_ = json.Unmarshal(raw, &payload)
			mu.Lock()
			gotInbound = payload
			mu.Unlock()
			doneCh <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"action":"require_upload_tag","reply_text":"请输入标签"}`))
		case strings.HasSuffix(r.URL.Path, "/append"):
			_ = r.ParseMultipartForm(16 << 20)
			hdrName, _ := url.QueryUnescape(r.Header.Get("X-Chat-Group-Name"))
			mu.Lock()
			gotAppendPath = r.URL.Path
			gotGroupName = firstStr(r.FormValue("group_name"), hdrName)
			gotChatType = firstStr(r.FormValue("chat_type"), r.Header.Get("X-Chat-Type"))
			gotArchiveName = r.FormValue("archive_name")
			if fhs := r.MultipartForm.File["file"]; len(fhs) > 0 {
				gotUploadName = fhs[0].Filename
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"arc-grp-1"}`))
		case r.URL.Path == "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(16 << 20)
			mu.Lock()
			gotArchiveName = r.FormValue("archive_name")
			gotGroupName = r.FormValue("group_name")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"arc-new-1"}`))
		case r.URL.Path == "/api/chat/v1/uploads/complete":
			raw, _ := io.ReadAll(r.Body)
			var payload map[string]interface{}
			_ = json.Unmarshal(raw, &payload)
			mu.Lock()
			gotComplete = payload
			mu.Unlock()
			doneCh <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &stubGroupAppendAdapter{}
	b, err := NewBridge(srv.URL, "sec", "internal", filepath.Join(tmpDir, "state.json"), adapter)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}

	// 1. Direct message WITHOUT Mentioned or ReplyToMessageID must bypass noise gate and forward chat_type/group_name.
	b.handleInbound(context.Background(), InboundMessage{
		Channel:   "internal",
		GroupID:   "dm:alice",
		GroupName: "Alice DM",
		ChatType:  "direct",
		MessageID: "dm-1",
		SenderID:  "alice",
		Text:      "上传",
		Mentioned: false,
	})

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for direct inbound forward")
	}

	mu.Lock()
	if gotInbound == nil || gotInbound["chat_type"] != "direct" || gotInbound["group_name"] != "Alice DM" {
		t.Fatalf("expected direct inbound forwarding with chat_type/group_name, got %+v", gotInbound)
	}
	mu.Unlock()

	// 2. Append BridgeAction streams to /api/chat/v1/archives/{id}/append with UTF-8 group_name.
	b.rememberLocalFiles([]FileRef{{RefID: "f-2", LocalPath: logPath, Name: "node2.log"}})
	b.executeUploadFilesAction(context.Background(), InboundMessage{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群",
		ChatType:  "group",
		MessageID: "m-g2",
		SenderID:  "alice",
	}, BridgeAction{
		Type:            "upload_files",
		ActionID:        "cact-append-1",
		SenderID:        "alice",
		Mode:            "append",
		TargetArchiveID: "arc-grp-1",
		ArchiveName:     "存储SRE排障群_grp1001.tar.gz",
		FileRefs:        []FileRef{{RefID: "f-2", Name: "node2.log", LocalPath: logPath}},
	})

	mu.Lock()
	if gotAppendPath != "/api/chat/v1/archives/arc-grp-1/append" {
		mu.Unlock()
		t.Fatalf("expected append endpoint, got %q", gotAppendPath)
	}
	if gotGroupName != "存储SRE排障群" || gotChatType != "group" {
		mu.Unlock()
		t.Fatalf("expected UTF-8 group_name and chat_type=group, got %q / %q", gotGroupName, gotChatType)
	}
	if gotArchiveName != "存储SRE排障群_grp1001.tar.gz" || gotUploadName != "node2.log" {
		mu.Unlock()
		t.Fatalf("unexpected archive_name=%q uploadName=%q", gotArchiveName, gotUploadName)
	}
	if gotComplete == nil || gotComplete["mode"] != "append" || gotComplete["group_name"] != "存储SRE排障群" {
		mu.Unlock()
		t.Fatalf("expected complete callback with mode=append & group_name, got %+v", gotComplete)
	}
	// 3. Create action passes archive_name field to /api/chat/v1/archives/upload.
	gotArchiveName = ""
	gotGroupName = ""
	mu.Unlock()

	b.executeUploadFilesAction(context.Background(), InboundMessage{
		Channel:   "internal",
		GroupID:   "grp2002",
		GroupName: "云存储群",
		ChatType:  "group",
		MessageID: "m-c1",
		SenderID:  "alice",
	}, BridgeAction{
		Type:        "upload_files",
		ActionID:    "cact-create-1",
		SenderID:    "alice",
		Mode:        "create",
		ArchiveName: "云存储群_grp2002.tar.gz",
		FileRefs:    []FileRef{{RefID: "f-2", Name: "node2.log", LocalPath: logPath}},
	})
	mu.Lock()
	defer mu.Unlock()
	if gotArchiveName != "云存储群_grp2002.tar.gz" || gotGroupName != "云存储群" {
		t.Fatalf("expected archive_name & group_name forwarded on create, got %q / %q", gotArchiveName, gotGroupName)
	}
}

func firstStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func TestBridge_SingleFileCreatePreservesAllTagsAndMultiFileSplits(t *testing.T) {
	tmpDir := t.TempDir()
	log1 := filepath.Join(tmpDir, "a.log")
	log2 := filepath.Join(tmpDir, "b.log")
	if err := os.WriteFile(log1, []byte("log a\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log2, []byte("log b\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		gotTags  []string
		gotNames []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(16 << 20)
			mu.Lock()
			gotTags = append(gotTags, r.FormValue("tags"))
			if fhs := r.MultipartForm.File["file"]; len(fhs) > 0 {
				gotNames = append(gotNames, fhs[0].Filename)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"arc-tag-1"}`))
		case "/api/chat/v1/uploads/complete":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &stubGroupAppendAdapter{}
	b, err := NewBridge(srv.URL, "sec", "internal", filepath.Join(tmpDir, "state.json"), adapter)
	if err != nil {
		t.Fatalf("NewBridge failed: %v", err)
	}
	b.rememberLocalFiles([]FileRef{
		{RefID: "f-a", LocalPath: log1, Name: "a.log"},
		{RefID: "f-b", LocalPath: log2, Name: "b.log"},
	})

	// 1. Single-file create with semantic tag + dated group tag MUST forward both tags.
	b.executeUploadFilesAction(context.Background(), InboundMessage{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群",
		ChatType:  "group",
		MessageID: "m-single",
		SenderID:  "alice",
	}, BridgeAction{
		Type:        "upload_files",
		ActionID:    "cact-single-tags",
		SenderID:    "alice",
		Mode:        "create",
		ArchiveName: "20261231_存储SRE排障群_grp1001.tar.gz",
		Tags:        []string{"客户A-1229", "20261231_存储SRE排障群_grp1001"},
		FileRefs:    []FileRef{{RefID: "f-a", Name: "a.log", LocalPath: log1}},
	})

	mu.Lock()
	if len(gotTags) != 1 || gotTags[0] != "客户A-1229,20261231_存储SRE排障群_grp1001" {
		mu.Unlock()
		t.Fatalf("expected single-file create to preserve all tags, got %v", gotTags)
	}
	gotTags = nil
	gotNames = nil
	mu.Unlock()

	// 2. Multi-file non-merge MUST keep per-file tag mapping without mixing tags.
	b.executeUploadFilesAction(context.Background(), InboundMessage{
		Channel:   "internal",
		GroupID:   "dm:alice",
		ChatType:  "direct",
		MessageID: "m-multi",
		SenderID:  "alice",
	}, BridgeAction{
		Type:          "upload_files",
		ActionID:      "cact-multi-tags",
		SenderID:      "alice",
		MergeArchives: false,
		Tags:          []string{"tag-1", "tag-2"},
		FileRefs: []FileRef{
			{RefID: "f-a", Name: "a.log", LocalPath: log1},
			{RefID: "f-b", Name: "b.log", LocalPath: log2},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if len(gotTags) != 2 || gotTags[0] != "tag-1" || gotTags[1] != "tag-2" {
		t.Fatalf("expected multi-file non-merge to split tags per file, got tags=%v names=%v", gotTags, gotNames)
	}
}
