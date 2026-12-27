package chatbridge

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestStdioStreamDownloadURLHelper(t *testing.T) {
	if os.Getenv("GO_CHATBRIDGE_DLURL_HELPER") != "1" {
		return
	}
	baseURL := os.Getenv("GO_CHATBRIDGE_DLURL_BASE")
	authVal := os.Getenv("GO_CHATBRIDGE_DLURL_AUTH")

	in := map[string]interface{}{
		"type":       "inbound",
		"group_id":   "g-dlurl",
		"message_id": "m-dlurl-1",
		"sender_id":  "alice",
		"text":       "@bot 合并上传",
		"mentioned":  true,
		"file_refs": []map[string]interface{}{
			{"ref_id": "dl-1", "im_file_key": "k-dl-1", "name": "node1.tar.gz", "size": 64, "kind": "archive"},
			{"ref_id": "dl-2", "im_file_key": "k-dl-2", "name": "node2.tar.gz", "size": 64, "kind": "archive"},
		},
	}
	b, _ := json.Marshal(in)
	fmt.Println(string(b))

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var cmd map[string]interface{}
		if json.Unmarshal(sc.Bytes(), &cmd) != nil {
			continue
		}
		if cmd["type"] == "fetch_file" {
			fref, _ := cmd["file_ref"].(map[string]interface{})
			name, _ := fref["name"].(string)
			res, _ := json.Marshal(map[string]interface{}{
				"type":         "fetch_file_result",
				"req_id":       cmd["req_id"],
				"download_url": baseURL + "/" + name,
				"download_headers": map[string]string{
					"Authorization": authVal,
					"X-IM-Source":   "private-im",
				},
				"name": name,
			})
			fmt.Println(string(res))
		}
	}
}

func TestBridgeStreamUploadDownloadURLWithAuthHeadersAndMerge(t *testing.T) {
	payload1 := []byte("node1-streaming-archive-payload-bytes")
	payload2 := []byte("node2-streaming-archive-payload-bytes")
	secretAuth := "Bearer im-secret-download-token-xyz"

	var imMu sync.Mutex
	imAuthSeen := make(map[string]string)
	imSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		imMu.Lock()
		imAuthSeen[r.URL.Path] = r.Header.Get("Authorization")
		imMu.Unlock()
		if r.Header.Get("Authorization") != secretAuth || r.Header.Get("X-IM-Source") != "private-im" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/node1.tar.gz":
			_, _ = w.Write(payload1)
		case "/node2.tar.gz":
			_, _ = w.Write(payload2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer imSrv.Close()

	var mgrMu sync.Mutex
	var gotInboundRaw string
	var gotUploadHeaderLeak bool
	uploadedContents := make(map[string][]byte)
	completeCh := make(chan map[string]interface{}, 1)

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": connected\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/chat/v1/inbound":
			raw, _ := io.ReadAll(r.Body)
			mgrMu.Lock()
			gotInboundRaw = string(raw)
			mgrMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true,
				"bridge_actions": []map[string]interface{}{
					{
						"type":           "upload_files",
						"action_id":      "act-dlurl-1",
						"sender_id":      "alice",
						"merge_archives": true,
						"file_refs": []map[string]interface{}{
							{"ref_id": "dl-1", "im_file_key": "k-dl-1", "name": "node1.tar.gz", "kind": "archive"},
							{"ref_id": "dl-2", "im_file_key": "k-dl-2", "name": "node2.tar.gz", "kind": "archive"},
						},
					},
				},
			})
		case "/api/chat/v1/archives/upload":
			if r.Header.Get("X-IM-Source") != "" || strings.Contains(r.Header.Get("Authorization"), "im-secret") {
				mgrMu.Lock()
				gotUploadHeaderLeak = true
				mgrMu.Unlock()
			}
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for _, fh := range r.MultipartForm.File["files"] {
				f, _ := fh.Open()
				data, _ := io.ReadAll(f)
				_ = f.Close()
				mgrMu.Lock()
				uploadedContents[fh.Filename] = data
				mgrMu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "arc-stream-merge-1"})
		case "/api/chat/v1/uploads/complete":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			completeCh <- body
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mgr.Close()

	t.Setenv("GO_CHATBRIDGE_DLURL_HELPER", "1")
	t.Setenv("GO_CHATBRIDGE_DLURL_BASE", imSrv.URL)
	t.Setenv("GO_CHATBRIDGE_DLURL_AUTH", secretAuth)

	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=TestStdioStreamDownloadURLHelper"})
	defer adapter.Close()

	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = br.Run(ctx) }()

	var comp map[string]interface{}
	select {
	case comp = <-completeCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for streaming merge upload complete")
	}
	if errStr, _ := comp["error"].(string); errStr != "" {
		t.Fatalf("unexpected upload error: %s", errStr)
	}
	mgrMu.Lock()
	defer mgrMu.Unlock()
	if strings.Contains(gotInboundRaw, "im-secret") || gotUploadHeaderLeak {
		t.Fatalf("auth headers leaked to Manager: inbound=%s leak=%v", gotInboundRaw, gotUploadHeaderLeak)
	}
	if string(uploadedContents["node1.tar.gz"]) != string(payload1) || string(uploadedContents["node2.tar.gz"]) != string(payload2) {
		t.Fatalf("unexpected streamed payloads: %+v", uploadedContents)
	}
	files, _ := comp["uploaded_files"].([]interface{})
	if len(files) != 2 {
		t.Fatalf("expected 2 uploaded_files, got %+v", comp)
	}
	f0, _ := files[0].(map[string]interface{})
	f1, _ := files[1].(map[string]interface{})
	if f0["sha256"] != sha256Hex(payload1) || f1["sha256"] != sha256Hex(payload2) {
		t.Fatalf("unexpected streamed SHA256 digests: %+v %+v", f0, f1)
	}
}

func TestStdioLocalStreamURLHelper(t *testing.T) {
	if os.Getenv("GO_CHATBRIDGE_STREAMURL_HELPER") != "1" {
		return
	}
	streamToken := "once-local-stream-tok-777"
	payload := []byte("private-sdk-direct-stream-bytes")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
		os.Exit(2)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Stream-Token") != streamToken {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			_, _ = w.Write(payload)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	in := map[string]interface{}{
		"type":       "inbound",
		"group_id":   "g-sturl",
		"message_id": "m-sturl-1",
		"sender_id":  "alice",
		"text":       "@bot 上传",
		"mentioned":  true,
		"file_refs": []map[string]interface{}{
			{"ref_id": "st-1", "im_file_key": "k-st-1", "name": "sdk.tar.gz", "size": len(payload), "kind": "archive"},
		},
	}
	b, _ := json.Marshal(in)
	fmt.Println(string(b))

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var cmd map[string]interface{}
		if json.Unmarshal(sc.Bytes(), &cmd) != nil {
			continue
		}
		if cmd["type"] == "fetch_file" {
			res, _ := json.Marshal(map[string]interface{}{
				"type":       "fetch_file_result",
				"req_id":     cmd["req_id"],
				"stream_url": "http://" + ln.Addr().String() + "/sdk.tar.gz",
				"stream_headers": map[string]string{
					"X-Stream-Token": streamToken,
				},
				"name": "sdk.tar.gz",
			})
			fmt.Println(string(res))
		}
	}
}

func TestBridgeStreamUploadLocalStreamURL(t *testing.T) {
	expected := []byte("private-sdk-direct-stream-bytes")
	var gotBytes []byte
	completeCh := make(chan map[string]interface{}, 1)

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": connected\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/chat/v1/inbound":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok": true,
				"bridge_actions": []map[string]interface{}{
					{
						"type":      "upload_files",
						"action_id": "act-sturl-1",
						"sender_id": "alice",
						"file_refs": []map[string]interface{}{
							{"ref_id": "st-1", "im_file_key": "k-st-1", "name": "sdk.tar.gz", "kind": "archive"},
						},
					},
				},
			})
		case "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(4 << 20)
			if fhs := r.MultipartForm.File["file"]; len(fhs) == 1 {
				f, _ := fhs[0].Open()
				gotBytes, _ = io.ReadAll(f)
				_ = f.Close()
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "arc-stream-sdk-1"})
		case "/api/chat/v1/uploads/complete":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			completeCh <- body
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mgr.Close()

	t.Setenv("GO_CHATBRIDGE_STREAMURL_HELPER", "1")
	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=TestStdioLocalStreamURLHelper"})
	defer adapter.Close()

	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = br.Run(ctx) }()

	var comp map[string]interface{}
	select {
	case comp = <-completeCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for local stream_url upload complete")
	}
	if errStr, _ := comp["error"].(string); errStr != "" {
		t.Fatalf("unexpected upload error: %s", errStr)
	}
	if string(gotBytes) != string(expected) {
		t.Fatalf("expected %q, got %q", string(expected), string(gotBytes))
	}
	files, _ := comp["uploaded_files"].([]interface{})
	f0, _ := files[0].(map[string]interface{})
	if f0["sha256"] != sha256Hex(expected) {
		t.Fatalf("unexpected sha256: %+v", f0)
	}
}

type fakeRefreshFetcher struct {
	mu      sync.Mutex
	calls   int
	results map[string]FetchFileResult
}

func (f *fakeRefreshFetcher) Start(context.Context, func(InboundMessage)) error { return nil }
func (f *fakeRefreshFetcher) Send(context.Context, OutboundMessage) (string, error) {
	return "", nil
}
func (f *fakeRefreshFetcher) Close() error { return nil }
func (f *fakeRefreshFetcher) FetchFile(_ context.Context, req FetchFileRequest) (FetchFileResult, error) {
	f.mu.Lock()
	f.calls++
	res := f.results[req.FileRef.RefID]
	f.mu.Unlock()
	return res, nil
}

func TestBridgeStreamUpfrontDownloadURLRefreshOn401AndMixedModes(t *testing.T) {
	dir := t.TempDir()
	localTmp := filepath.Join(dir, "local.tar.gz")
	localBytes := []byte("local-temp-bytes")
	if err := os.WriteFile(localTmp, localBytes, 0600); err != nil {
		t.Fatal(err)
	}
	refreshedBytes := []byte("refreshed-dlurl-bytes")
	streamBytes := []byte("mixed-streamurl-bytes")
	imgBytes := []byte("fake-png-bytes")

	imSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/expired.tar.gz":
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				http.Error(w, "token expired", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write(refreshedBytes)
		case "/stream.tar.gz":
			if r.Header.Get("X-Stream-Auth") != "s-ok" {
				http.Error(w, "bad stream auth", http.StatusForbidden)
				return
			}
			_, _ = w.Write(streamBytes)
		case "/shot.png":
			if r.Header.Get("Authorization") != "Bearer img-token" {
				http.Error(w, "unauthorized image", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write(imgBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer imSrv.Close()

	adapter := &fakeRefreshFetcher{
		results: map[string]FetchFileResult{
			"r-dl": {
				DownloadURL:     imSrv.URL + "/expired.tar.gz",
				DownloadHeaders: map[string]string{"Authorization": "Bearer fresh-token"},
				Name:            "expired.tar.gz",
			},
			"r-st": {
				StreamURL:     imSrv.URL + "/stream.tar.gz",
				StreamHeaders: map[string]string{"X-Stream-Auth": "s-ok"},
				Name:          "stream.tar.gz",
			},
			"r-lp": {
				LocalPath: localTmp,
				Cleanup:   true,
				Name:      "local.tar.gz",
			},
		},
	}

	uploaded := make(map[string][]byte)
	var upMu sync.Mutex
	completeCh := make(chan map[string]interface{}, 1)
	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(4 << 20)
			for _, fh := range r.MultipartForm.File["files"] {
				f, _ := fh.Open()
				data, _ := io.ReadAll(f)
				_ = f.Close()
				upMu.Lock()
				uploaded[fh.Filename] = data
				upMu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "arc-mixed-1"})
		case "/api/chat/v1/uploads/complete":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			completeCh <- body
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mgr.Close()

	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify upfront download_headers/stream_url/stream_headers/local_path are stripped before Manager,
	//    while still cached inside Bridge.fileSources.
	upfrontRefs := []FileRef{
		{
			RefID:           "r-dl",
			IMFileKey:       "k-dl",
			Name:            "expired.tar.gz",
			DownloadURL:     imSrv.URL + "/expired.tar.gz",
			DownloadHeaders: map[string]string{"Authorization": "Bearer stale-token"},
		},
		{
			RefID:         "r-st",
			IMFileKey:     "k-st",
			Name:          "stream.tar.gz",
			StreamURL:     imSrv.URL + "/stream.tar.gz",
			StreamHeaders: map[string]string{"X-Stream-Auth": "s-ok"},
		},
		{
			RefID:     "r-lp",
			IMFileKey: "k-lp",
			Name:      "local.tar.gz",
			LocalPath: localTmp,
		},
	}
	br.rememberLocalFiles(upfrontRefs)
	stripped := stripLocalPathFromRefs(upfrontRefs)
	for _, sr := range stripped {
		if sr.LocalPath != "" || sr.StreamURL != "" || len(sr.DownloadHeaders) != 0 || len(sr.StreamHeaders) != 0 {
			t.Fatalf("sensitive source metadata leaked after stripLocalPathFromRefs: %+v", sr)
		}
	}

	// 2. Test prepareInboundImages zero-temp-file download_url + download_headers.
	imgs := br.prepareInboundImages(context.Background(), InboundMessage{
		GroupID: "g-mix",
		FileRefs: []FileRef{
			{
				RefID:           "img-1",
				Name:            "shot.png",
				Kind:            "image",
				Size:            int64(len(imgBytes)),
				DownloadURL:     imSrv.URL + "/shot.png",
				DownloadHeaders: map[string]string{"Authorization": "Bearer img-token"},
			},
		},
	})
	if len(imgs) != 1 || imgs[0].Base64Data != base64.StdEncoding.EncodeToString(imgBytes) {
		t.Fatalf("expected inline image streamed via download_url+headers, got %+v", imgs)
	}

	// 3. Test mixed batch (download_url refreshed on 401 + stream_url + local_path with cleanup).
	// Clear pre-existing local_path cache for r-lp so it resolves via FetchFile with Cleanup=true.
	br.localFilesMu.Lock()
	delete(br.localFiles, "r-lp")
	delete(br.localFiles, "key:k-lp")
	delete(br.fileSources, "r-lp")
	delete(br.fileSources, "key:k-lp")
	br.localFilesMu.Unlock()

	br.executeUploadFilesAction(context.Background(), InboundMessage{
		Channel: "im", GroupID: "g-mix", MessageID: "m-mix", SenderID: "alice",
	}, BridgeAction{
		Type:          "upload_files",
		ActionID:      "act-mix-1",
		SenderID:      "alice",
		MergeArchives: true,
		FileRefs:      stripped,
	})

	var comp map[string]interface{}
	select {
	case comp = <-completeCh:
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for mixed merge upload complete")
	}
	if errStr, _ := comp["error"].(string); errStr != "" {
		t.Fatalf("unexpected mixed upload error: %s", errStr)
	}
	upMu.Lock()
	defer upMu.Unlock()
	if string(uploaded["expired.tar.gz"]) != string(refreshedBytes) ||
		string(uploaded["stream.tar.gz"]) != string(streamBytes) ||
		string(uploaded["local.tar.gz"]) != string(localBytes) {
		t.Fatalf("unexpected mixed uploaded contents: %+v", uploaded)
	}
	if _, err := os.Stat(localTmp); !os.IsNotExist(err) {
		t.Fatalf("expected local_path temp file with cleanup=true to be removed, err=%v", err)
	}
}
