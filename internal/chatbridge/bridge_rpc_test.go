package chatbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStdioFetchHistoryHelper(t *testing.T) {
	if os.Getenv("GO_CHATBRIDGE_HIST_HELPER") != "1" {
		return
	}
	localPath := os.Getenv("GO_CHATBRIDGE_HIST_FILE")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var cmd map[string]interface{}
		if json.Unmarshal(sc.Bytes(), &cmd) != nil {
			continue
		}
		switch cmd["type"] {
		case "fetch_history":
			res, _ := json.Marshal(map[string]interface{}{
				"type":   "fetch_history_result",
				"req_id": cmd["req_id"],
				"messages": []map[string]interface{}{
					{
						"message_id": "hm-1",
						"sender_id":  "bob",
						"text":       "OSD.12 down 报错",
						"timestamp":  time.Now().UTC().Format(time.RFC3339),
					},
				},
				"files": []map[string]interface{}{
					{
						"ref_id":      "hf-1",
						"im_file_key": "imk-hist-1",
						"name":        "osd12.tar.gz",
						"size":        256,
						"kind":        "archive",
						"local_path":  localPath,
					},
				},
			})
			fmt.Println(string(res))
		case "outbound":
			ack, _ := json.Marshal(map[string]interface{}{
				"type":           "sent_ack",
				"delivery_id":    cmd["delivery_id"],
				"bot_message_id": "bot-rpc-7",
			})
			fmt.Println(string(ack))
		}
	}
}

func TestBridgeSSERPCMultiplexAndStdioFetchHistory(t *testing.T) {
	dir := t.TempDir()
	histFile := filepath.Join(dir, "osd12.tar.gz")
	if err := os.WriteFile(histFile, []byte("osd12-hist-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(dir, "bridge_state.json")

	var mu sync.Mutex
	var replies []map[string]interface{}
	replyCh := make(chan map[string]interface{}, 8)
	sentCh := make(chan OutboundMessage, 2)

	sseStarted := make(chan struct{})
	var sseOnce sync.Once
	sendSSE := make(chan string, 8)

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, ": connected\n\n")
			flusher.Flush()
			sseOnce.Do(func() { close(sseStarted) })
			for {
				select {
				case <-r.Context().Done():
					return
				case frame := <-sendSSE:
					_, _ = io.WriteString(w, frame)
					flusher.Flush()
				}
			}
		case "/api/chat/v1/rpc/reply":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			replies = append(replies, body)
			mu.Unlock()
			replyCh <- body
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "delivered": true})
		case "/api/chat/v1/ack":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mgr.Close()

	t.Setenv("GO_CHATBRIDGE_HIST_HELPER", "1")
	t.Setenv("GO_CHATBRIDGE_HIST_FILE", histFile)
	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=TestStdioFetchHistoryHelper"})
	defer adapter.Close()

	br, err := NewBridge(mgr.URL, "gw-sec", "im", stateFile, adapter)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = br.Run(ctx)
	}()

	select {
	case <-sseStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SSE connection")
	}

	// 1. Emit bridge_rpc fetch_history (cache miss -> delegates to StdioAdapter.FetchHistory).
	sendSSE <- "event: bridge_rpc\ndata: {\"rpc_id\":\"crpc-h1\",\"channel\":\"im\",\"group_id\":\"grp-rpc\",\"method\":\"fetch_history\",\"window_minutes\":60,\"limit\":20}\n\n"

	var rep1 map[string]interface{}
	select {
	case rep1 = <-replyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fetch_history rpc reply")
	}
	if rep1["rpc_id"] != "crpc-h1" {
		t.Fatalf("unexpected rpc_id: %+v", rep1)
	}
	if errStr, _ := rep1["error"].(string); errStr != "" {
		t.Fatalf("unexpected rpc error: %s", errStr)
	}
	msgs, _ := rep1["messages"].([]interface{})
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message in fetch_history reply, got %+v", rep1)
	}
	files, _ := rep1["files"].([]interface{})
	if len(files) != 1 {
		t.Fatalf("expected 1 file in fetch_history reply, got %+v", rep1)
	}
	f0, _ := files[0].(map[string]interface{})
	if _, leaked := f0["local_path"]; leaked {
		t.Fatalf("local_path must be stripped before posting rpc reply: %+v", f0)
	}
	// Verify bridge remembered local_path internally for lazy upload later.
	if got := br.lookupLocalFile(FileRef{IMFileKey: "imk-hist-1", RefID: "hf-1"}); got != histFile {
		t.Fatalf("expected bridge to remember local_path %q, got %q", histFile, got)
	}
	// bridge_rpc must NOT advance last_seq.
	if br.getLastSeq() != 0 {
		t.Fatalf("bridge_rpc must not advance last_seq, got %d", br.getLastSeq())
	}

	// 2. Emit bridge_rpc list_files (served from context cache filled by step 1).
	sendSSE <- "event: bridge_rpc\ndata: {\"rpc_id\":\"crpc-f1\",\"channel\":\"im\",\"group_id\":\"grp-rpc\",\"method\":\"list_files\"}\n\n"
	var rep2 map[string]interface{}
	select {
	case rep2 = <-replyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for list_files rpc reply")
	}
	if rep2["rpc_id"] != "crpc-f1" {
		t.Fatalf("unexpected list_files rpc_id: %+v", rep2)
	}
	if files2, _ := rep2["files"].([]interface{}); len(files2) != 1 {
		t.Fatalf("expected 1 cached file in list_files reply, got %+v", rep2)
	}
	if br.getLastSeq() != 0 {
		t.Fatalf("list_files bridge_rpc must not advance last_seq, got %d", br.getLastSeq())
	}

	// 3. Emit regular outbound event (id: 7, seq: 7) and verify last_seq advances to 7.
	sendSSE <- "id: 7\nevent: outbound\ndata: {\"seq\":7,\"channel\":\"im\",\"group_id\":\"grp-rpc\",\"text\":\"done\"}\n\n"
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if br.getLastSeq() == 7 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if br.getLastSeq() != 7 {
		t.Fatalf("expected regular outbound event to advance last_seq to 7, got %d", br.getLastSeq())
	}
	_ = sentCh

	// 4. Emit bridge_rpc fetch_message (cache hit from step 1) and verify last_seq remains 7.
	sendSSE <- "event: bridge_rpc\ndata: {\"rpc_id\":\"crpc-m1\",\"channel\":\"im\",\"group_id\":\"grp-rpc\",\"method\":\"fetch_message\",\"message_id\":\"hm-1\"}\n\n"
	var rep3 map[string]interface{}
	select {
	case rep3 = <-replyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fetch_message rpc reply")
	}
	qm, _ := rep3["quoted_message"].(map[string]interface{})
	if qm == nil || qm["message_id"] != "hm-1" {
		t.Fatalf("expected quoted_message hm-1 from cache, got %+v", rep3)
	}
	if br.getLastSeq() != 7 {
		t.Fatalf("fetch_message bridge_rpc must keep last_seq at 7, got %d", br.getLastSeq())
	}
}
