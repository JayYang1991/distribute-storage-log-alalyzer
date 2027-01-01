package chatbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeFileSenderAdapter struct {
	mu           sync.Mutex
	sentMsgs     []OutboundMessage
	sentFiles    []OutboundFile
	seenPaths    []string
	sendFileFunc func(ctx context.Context, f OutboundFile) (string, error)
}

func (f *fakeFileSenderAdapter) Start(context.Context, func(InboundMessage)) error { return nil }
func (f *fakeFileSenderAdapter) Send(_ context.Context, m OutboundMessage) (string, error) {
	f.mu.Lock()
	f.sentMsgs = append(f.sentMsgs, m)
	f.mu.Unlock()
	return fmt.Sprintf("msg-%d", len(f.sentMsgs)), nil
}
func (f *fakeFileSenderAdapter) SendFile(ctx context.Context, file OutboundFile) (string, error) {
	f.mu.Lock()
	f.sentFiles = append(f.sentFiles, file)
	f.seenPaths = append(f.seenPaths, file.LocalPath)
	fn := f.sendFileFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, file)
	}
	return "file-msg-1", nil
}
func (f *fakeFileSenderAdapter) Close() error { return nil }

func TestBridgeConsumeOutboundDeliversFileWithAckAndCleanup(t *testing.T) {
	payload := []byte("PK-fake-docx-content")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	var (
		mu         sync.Mutex
		gotHeaders http.Header
		gotAcks    []map[string]string
	)
	evJSON, _ := json.Marshal(map[string]interface{}{
		"seq":        7,
		"channel":    "welink",
		"group_id":   "grp-1",
		"job_id":     "task-1",
		"binding_id": "bind-1",
		"owner":      "alice",
		"status":     "report_ready",
		"text":       "report ready",
		"artifacts": []OutboundArtifact{{
			ArtifactID:  "art-1",
			Filename:    "report.docx",
			FileType:    "report",
			SizeBytes:   int64(len(payload)),
			DownloadURL: "https://example.com/dl/art-1",
			DeliverToIM: true,
			MediaKind:   "file",
			GatewayPath: "/api/chat/v1/jobs/task-1/artifacts/art-1",
			SHA256:      hexSum,
		}},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: 7\ndata: %s\n\n", evJSON)
		case "/api/chat/v1/jobs/task-1/artifacts/art-1":
			mu.Lock()
			gotHeaders = r.Header.Clone()
			mu.Unlock()
			_, _ = w.Write(payload)
		case "/api/chat/v1/ack":
			var m map[string]string
			_ = json.NewDecoder(r.Body).Decode(&m)
			mu.Lock()
			gotAcks = append(gotAcks, m)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var readBack []byte
	adapter := &fakeFileSenderAdapter{
		sendFileFunc: func(_ context.Context, f OutboundFile) (string, error) {
			var err error
			readBack, err = os.ReadFile(f.LocalPath)
			if err != nil {
				return "", err
			}
			return "im-file-msg-77", nil
		},
	}
	stateFile := filepath.Join(t.TempDir(), "state.json")
	b, err := NewBridge(srv.URL, "secret-1", "welink", stateFile, adapter)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.consumeOutboundOnce(context.Background()); err != nil {
		t.Fatalf("consumeOutboundOnce error: %v", err)
	}
	if string(readBack) != string(payload) {
		t.Fatalf("adapter received %q, want %q", readBack, payload)
	}
	if gotHeaders.Get("X-Chat-Gateway-Secret") != "secret-1" ||
		gotHeaders.Get("X-Chat-Channel") != "welink" ||
		gotHeaders.Get("X-Chat-Group-ID") != "grp-1" {
		t.Fatalf("unexpected gateway headers: %v", gotHeaders)
	}
	for _, p := range adapter.seenPaths {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("temp file %s was not cleaned up", p)
		}
	}
	if b.getLastSeq() != 7 {
		t.Fatalf("lastSeq=%d, want 7", b.getLastSeq())
	}
	mu.Lock()
	defer mu.Unlock()
	foundFileAck := false
	for _, a := range gotAcks {
		if a["bot_message_id"] == "im-file-msg-77" {
			foundFileAck = true
		}
	}
	if !foundFileAck {
		t.Fatalf("expected ack with im-file-msg-77, got %v", gotAcks)
	}
}

func TestBridgeSendFileUnsupportedAndFailureFallbackNeverBlockSeq(t *testing.T) {
	payload := []byte("report-bytes")
	evJSON, _ := json.Marshal(map[string]interface{}{
		"seq":      9,
		"channel":  "welink",
		"group_id": "grp-2",
		"text":     "done",
		"artifacts": []OutboundArtifact{{
			ArtifactID:  "art-9",
			Filename:    "report.docx",
			SizeBytes:   int64(len(payload)),
			DownloadURL: "https://example.com/dl/art-9",
			DeliverToIM: true,
			MediaKind:   "file",
			GatewayPath: "/api/chat/v1/jobs/task-9/artifacts/art-9",
		}},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: 9\ndata: %s\n\n", evJSON)
		case "/api/chat/v1/jobs/task-9/artifacts/art-9":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Case 1: ErrFileSendUnsupported -> no retry, sends fallback link, advances seq.
	calls := 0
	ad1 := &fakeFileSenderAdapter{
		sendFileFunc: func(context.Context, OutboundFile) (string, error) {
			calls++
			return "", ErrFileSendUnsupported
		},
	}
	b1, _ := NewBridge(srv.URL, "sec", "welink", filepath.Join(t.TempDir(), "s1.json"), ad1)
	if err := b1.consumeOutboundOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Fatalf("unsupported should not retry, calls=%d", calls)
	}
	if b1.getLastSeq() != 9 {
		t.Fatalf("seq did not advance on unsupported: %d", b1.getLastSeq())
	}
	if len(ad1.sentMsgs) < 2 || !strings.Contains(ad1.sentMsgs[1].Text, "https://example.com/dl/art-9") {
		t.Fatalf("expected fallback link message, got %+v", ad1.sentMsgs)
	}

	// Case 2: Transient error -> retries once, degrades to fallback link, cleans temp file, advances seq.
	calls2 := 0
	ad2 := &fakeFileSenderAdapter{
		sendFileFunc: func(context.Context, OutboundFile) (string, error) {
			calls2++
			return "", errors.New("network timeout")
		},
	}
	b2, _ := NewBridge(srv.URL, "sec", "welink", filepath.Join(t.TempDir(), "s2.json"), ad2)
	if err := b2.consumeOutboundOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls2 != 2 {
		t.Fatalf("transient error should retry once, calls=%d", calls2)
	}
	if b2.getLastSeq() != 9 {
		t.Fatalf("seq did not advance on send failure: %d", b2.getLastSeq())
	}
	for _, p := range ad2.seenPaths {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("temp file %s leaked on error", p)
		}
	}
	if len(ad2.sentMsgs) < 2 || !strings.Contains(ad2.sentMsgs[1].Text, "https://example.com/dl/art-9") {
		t.Fatalf("expected fallback link message on failure, got %+v", ad2.sentMsgs)
	}
}

func TestStdioAdapterCachesUnsupportedSendFile(t *testing.T) {
	script := filepath.Join(t.TempDir(), "adapter.py")
	py := `import sys, json
for line in sys.stdin:
    msg = json.loads(line)
    if msg.get("type") == "send_file":
        sys.stdout.write(json.dumps({"type":"send_file_result","req_id":msg["req_id"],"error":"unsupported"})+"\n")
        sys.stdout.flush()
`
	if err := os.WriteFile(script, []byte(py), 0700); err != nil {
		t.Fatal(err)
	}
	ad := NewStdioAdapter("python3", []string{script})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = ad.Start(ctx, nil) }()
	defer ad.Close()

	// Wait briefly for subprocess start.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ad.mu.Lock()
		ready := ad.stdin != nil
		ad.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	_, err := ad.SendFile(ctx, OutboundFile{GroupID: "g1", Filename: "r.docx", LocalPath: "/tmp/x"})
	if !errors.Is(err, ErrFileSendUnsupported) {
		t.Fatalf("expected ErrFileSendUnsupported, got %v", err)
	}
	if !ad.fileSendUnsupported.Load() {
		t.Fatal("expected fileSendUnsupported to be cached true")
	}
	// Second call short-circuits immediately without hitting adapter.
	_, err2 := ad.SendFile(ctx, OutboundFile{GroupID: "g1", Filename: "r2.docx", LocalPath: "/tmp/y"})
	if !errors.Is(err2, ErrFileSendUnsupported) {
		t.Fatalf("expected cached ErrFileSendUnsupported, got %v", err2)
	}
}
