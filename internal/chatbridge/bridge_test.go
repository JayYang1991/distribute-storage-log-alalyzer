package chatbridge

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func acceptWSUpgrade(w http.ResponseWriter, r *http.Request) (io.ReadWriteCloser, *bufio.Reader, error) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack unsupported")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"
	_, _ = brw.WriteString(resp)
	_ = brw.Flush()
	return conn, brw.Reader, nil
}

func serverWriteWSFrame(w io.Writer, opcode byte, payload []byte) error {
	hdr := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n <= 125:
		hdr = append(hdr, byte(n))
	case n <= 65535:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, ext[:]...)
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	if n > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func serverReadWSFrame(r io.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	plen := uint64(hdr[1] & 0x7F)
	switch plen {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		plen = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		plen = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	data := make([]byte, plen)
	if plen > 0 {
		if _, err := io.ReadFull(r, data); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range data {
				data[i] ^= mask[i%4]
			}
		}
	}
	return op, data, nil
}

func TestDialWSHeadersLargeFrameAndPingPong(t *testing.T) {
	gotAuth := ""
	pongCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-Custom-Auth")
		conn, br, err := acceptWSUpgrade(w, r)
		if err != nil {
			return
		}
		defer conn.Close()

		// Send ping, expect automatic pong.
		_ = serverWriteWSFrame(conn, 0x9, []byte("hb"))
		op, data, err := serverReadWSFrame(br)
		if err == nil && op == 0xA {
			pongCh <- string(data)
		}

		// Send >64KB payload to test 64-bit length decoding.
		large := strings.Repeat("A", 70000)
		_ = serverWriteWSFrame(conn, 0x1, []byte(large))
		// Echo back client text frame.
		op, clientData, err := serverReadWSFrame(br)
		if err == nil && op == 0x1 {
			_ = serverWriteWSFrame(conn, 0x1, clientData)
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialWS(ctx, wsURL, map[string]string{"X-Custom-Auth": "secret-1"})
	if err != nil {
		t.Fatalf("DialWS failed: %v", err)
	}
	defer conn.Close()

	if gotAuth != "secret-1" {
		t.Fatalf("expected custom header secret-1, got %q", gotAuth)
	}
	op, payload, err := conn.ReadMessage(ctx)
	if err != nil || op != 0x1 || len(payload) != 70000 {
		t.Fatalf("expected 70000-byte text frame, got op=%d len=%d err=%v", op, len(payload), err)
	}
	select {
	case p := <-pongCh:
		if p != "hb" {
			t.Fatalf("unexpected pong payload: %q", p)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for auto pong")
	}
	if err := conn.WriteText("echo-me"); err != nil {
		t.Fatal(err)
	}
	op, echo, err := conn.ReadMessage(ctx)
	if err != nil || op != 0x1 || string(echo) != "echo-me" {
		t.Fatalf("unexpected echo: op=%d data=%q err=%v", op, string(echo), err)
	}
}

func TestWSJSONAdapterInboundAndOutbound(t *testing.T) {
	wsOutboundCh := make(chan string, 1)
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, br, err := acceptWSUpgrade(w, r)
		if err != nil {
			return
		}
		defer conn.Close()
		inJSON := `{"type":"msg","data":{"room":"g-ws","id":"m-1","reply":"r-0","sender":"alice","text":"@bot hello"}}`
		_ = serverWriteWSFrame(conn, 0x1, []byte(inJSON))
		// Wait for outbound WS frame.
		if op, data, err := serverReadWSFrame(br); err == nil && op == 0x1 {
			wsOutboundCh <- string(data)
		}
	}))
	defer wsSrv.Close()

	adapter := NewWSJSONAdapter(WSJSONConfig{
		WSURL:              "ws" + strings.TrimPrefix(wsSrv.URL, "http"),
		EventTypePath:      "type",
		EventTypeValue:     "msg",
		GroupIDPath:        "data.room",
		MessageIDPath:      "data.id",
		ReplyToPath:        "data.reply",
		SenderIDPath:       "data.sender",
		TextPath:           "data.text",
		MentionContains:    "@bot",
		OutboundWSTemplate: `{"room":"{{group_id}}","text":"{{text}}","reply":"{{reply_to_message_id}}"}`,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inCh := make(chan InboundMessage, 1)
	go func() { _ = adapter.Start(ctx, func(m InboundMessage) { inCh <- m }) }()
	defer adapter.Close()

	var got InboundMessage
	select {
	case got = <-inCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for inbound message")
	}
	if got.GroupID != "g-ws" || got.SenderID != "alice" || !got.Mentioned || got.ReplyToMessageID != "r-0" {
		t.Fatalf("unexpected inbound mapping: %+v", got)
	}
	if _, err := adapter.Send(ctx, OutboundMessage{GroupID: "g-ws", ReplyToMessageID: "m-1", Text: "line1\n\"line2\""}); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-wsOutboundCh:
		var m map[string]string
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("outbound template produced invalid JSON: %s err=%v", raw, err)
		}
		if m["room"] != "g-ws" || m["text"] != "line1\n\"line2\"" {
			t.Fatalf("unexpected outbound JSON: %+v", m)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for outbound WS frame")
	}
}

func TestStdioAdapterHelperProcess(t *testing.T) {
	if os.Getenv("GO_CHATBRIDGE_STDIO_HELPER") != "1" {
		return
	}
	// Emit one inbound message with an attachment.
	attPath := os.Getenv("GO_CHATBRIDGE_HELPER_ATT")
	in := map[string]interface{}{
		"type":       "inbound",
		"group_id":   "g-stdio",
		"message_id": "m-stdio-1",
		"sender_id":  "alice",
		"text":       "@bot analyze",
		"mentioned":  true,
		"attachments": []map[string]string{
			{"name": "log.tar.gz", "local_path": attPath},
		},
	}
	b, _ := json.Marshal(in)
	fmt.Println(string(b))

	// Acknowledge every outbound message from bridge.
	sc := bufio.NewScanner(os.Stdin)
	idx := 0
	for sc.Scan() {
		var msg map[string]interface{}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg["type"] == "outbound" {
			idx++
			ack, _ := json.Marshal(map[string]string{
				"type":           "sent_ack",
				"delivery_id":    fmt.Sprintf("%v", msg["delivery_id"]),
				"bot_message_id": fmt.Sprintf("bot-stdio-%d", idx),
			})
			fmt.Println(string(ack))
			if outFile := os.Getenv("GO_CHATBRIDGE_HELPER_OUT"); outFile != "" {
				f, _ := os.OpenFile(outFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
				if f != nil {
					_, _ = f.WriteString(sc.Text() + "\n")
					_ = f.Close()
				}
			}
		}
	}
	os.Exit(0)
}

func TestBridgeEndToEndStdioUploadAckAndCursor(t *testing.T) {
	tmp := t.TempDir()
	attPath := filepath.Join(tmp, "log.tar.gz")
	_ = os.WriteFile(attPath, []byte("dummy-archive-bytes"), 0644)
	outLog := filepath.Join(tmp, "outbound.jsonl")
	stateFile := filepath.Join(tmp, "state.json")

	var mu sync.Mutex
	var gotUploadSender, gotInboundArchiveID, gotAckBotMsg string

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Chat-Gateway-Secret") != "gw-sec" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/chat/v1/archives/upload":
			mu.Lock()
			gotUploadSender = r.Header.Get("X-Chat-Sender-ID")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"arc-up-1"}`))
		case "/api/chat/v1/inbound":
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if atts, ok := req["attachments"].([]interface{}); ok && len(atts) > 0 {
				if first, ok2 := atts[0].(map[string]interface{}); ok2 {
					mu.Lock()
					gotInboundArchiveID = fmt.Sprintf("%v", first["archive_id"])
					mu.Unlock()
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"action":"task_created","reply_text":"accepted","job_id":"job-1","binding_id":"cb-1"}`))
		case "/api/chat/v1/ack":
			var ack map[string]string
			_ = json.NewDecoder(r.Body).Decode(&ack)
			mu.Lock()
			gotAckBotMsg = ack["bot_message_id"]
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: 7\nevent: outbound\ndata: {\"seq\":7,\"channel\":\"im\",\"group_id\":\"g-stdio\",\"job_id\":\"job-1\",\"binding_id\":\"cb-2\",\"status\":\"done\",\"text\":\"all done\"}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mgr.Close()

	t.Setenv("GO_CHATBRIDGE_STDIO_HELPER", "1")
	t.Setenv("GO_CHATBRIDGE_HELPER_ATT", attPath)
	t.Setenv("GO_CHATBRIDGE_HELPER_OUT", outLog)

	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=^TestStdioAdapterHelperProcess$"})
	br, err := NewBridge(mgr.URL, "gw-sec", "im", stateFile, adapter)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	go func() { _ = br.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if br.getLastSeq() == 7 {
			mu.Lock()
			ok := gotUploadSender == "alice" && gotInboundArchiveID == "arc-up-1" && gotAckBotMsg != ""
			mu.Unlock()
			if ok {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if gotUploadSender != "alice" || gotInboundArchiveID != "arc-up-1" {
		t.Fatalf("attachment upload/forwarding failed: sender=%q arc=%q", gotUploadSender, gotInboundArchiveID)
	}
	if gotAckBotMsg == "" {
		t.Fatal("expected bot_message_id ack to reach Manager")
	}
	if br.getLastSeq() != 7 {
		t.Fatalf("expected persisted last_seq=7, got %d", br.getLastSeq())
	}
	rawState, err := os.ReadFile(stateFile)
	if err != nil || !strings.Contains(string(rawState), `"last_seq":7`) {
		t.Fatalf("expected state file with last_seq=7, got %q err=%v", string(rawState), err)
	}
}

func TestStdioAdapterSendWaitsForStartupReadiness(t *testing.T) {
	tmp := t.TempDir()
	attPath := filepath.Join(tmp, "dummy.tar.gz")
	_ = os.WriteFile(attPath, []byte("x"), 0644)
	t.Setenv("GO_CHATBRIDGE_STDIO_HELPER", "1")
	t.Setenv("GO_CHATBRIDGE_HELPER_ATT", attPath)

	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=^TestStdioAdapterHelperProcess$"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type sendResult struct {
		botID string
		err   error
	}
	resCh := make(chan sendResult, 1)
	go func() {
		id, err := adapter.Send(ctx, OutboundMessage{
			DeliveryID: "del-early-1",
			GroupID:    "g-stdio",
			Text:       "sent before Start spawned child",
		})
		resCh <- sendResult{botID: id, err: err}
	}()

	// Delay Start so Send definitely executes before stdin pipe exists.
	time.Sleep(80 * time.Millisecond)
	go func() { _ = adapter.Start(ctx, nil) }()
	defer adapter.Close()

	select {
	case res := <-resCh:
		if res.err != nil {
			t.Fatalf("expected Send to wait for startup readiness and succeed, got error: %v", res.err)
		}
		if res.botID == "" {
			t.Fatalf("expected non-empty bot_message_id ack, got empty string")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for early Send to complete")
	}
}

type flakyReplayAdapter struct {
	mu       sync.Mutex
	attempts int
	failUpTo int
	lastText string
}

func (a *flakyReplayAdapter) Start(ctx context.Context, _ func(InboundMessage)) error {
	<-ctx.Done()
	return nil
}

func (a *flakyReplayAdapter) Send(_ context.Context, msg OutboundMessage) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts++
	if a.attempts <= a.failUpTo {
		return "", fmt.Errorf("transient failure #%d", a.attempts)
	}
	a.lastText = msg.Text
	return "bot-ok-1", nil
}

func (a *flakyReplayAdapter) Close() error { return nil }

func TestBridgeOutboundSendFailureTriggersReconnectReplay(t *testing.T) {
	tmp := t.TempDir()
	stateFile := filepath.Join(tmp, "state.json")

	var mu sync.Mutex
	var afterSeqs []string
	sseHits := 0

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			mu.Lock()
			sseHits++
			afterSeqs = append(afterSeqs, r.URL.Query().Get("after_seq"))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: 42\nevent: outbound\ndata: {\"seq\":42,\"channel\":\"im\",\"group_id\":\"g1\",\"job_id\":\"job-42\",\"status\":\"done\",\"text\":\"replay ok\"}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/chat/v1/ack":
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mgr.Close()

	// Fail all 3 attempts on the first SSE connection, then succeed on the reconnected replay.
	adapter := &flakyReplayAdapter{failUpTo: 3}
	br, err := NewBridge(mgr.URL, "gw-sec", "im", stateFile, adapter)
	if err != nil {
		t.Fatal(err)
	}
	br.reconnectDelay = 30 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	go func() { _ = br.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if br.getLastSeq() == 42 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	adapter.mu.Lock()
	attempts, lastText := adapter.attempts, adapter.lastText
	adapter.mu.Unlock()
	mu.Lock()
	hits, seqs := sseHits, append([]string(nil), afterSeqs...)
	mu.Unlock()

	if hits < 2 {
		t.Fatalf("expected SSE reconnect after Send failures, got %d connections (after_seqs=%v)", hits, seqs)
	}
	if len(seqs) < 2 || seqs[0] != "0" || seqs[1] != "0" {
		t.Fatalf("expected replay from after_seq=0 on reconnect, got %v", seqs)
	}
	if attempts != 4 || lastText != "replay ok" {
		t.Fatalf("expected 4 attempts with final text 'replay ok', got attempts=%d text=%q", attempts, lastText)
	}
	if br.getLastSeq() != 42 {
		t.Fatalf("expected persisted last_seq=42 after replay success, got %d", br.getLastSeq())
	}
	rawState, err := os.ReadFile(stateFile)
	if err != nil || !strings.Contains(string(rawState), `"last_seq":42`) {
		t.Fatalf("expected state file with last_seq=42, got %q err=%v", string(rawState), err)
	}
}

func TestBridgeStreamingUploadAndMerge(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "node1.tar.gz")
	f2 := filepath.Join(dir, "node2.tar.gz")
	data1 := strings.Repeat("A", 512*1024)
	data2 := strings.Repeat("B", 256*1024)
	if err := os.WriteFile(f1, []byte(data1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte(data2), 0600); err != nil {
		t.Fatal(err)
	}

	var gotFields map[string]string
	var gotFileNames []string
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat/v1/archives/upload" {
			http.NotFound(w, r)
			return
		}
		gotHeaders = r.Header.Clone()
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotFields = map[string]string{
			"sender_id":        r.FormValue("sender_id"),
			"tags":             r.FormValue("tags"),
			"remark":           r.FormValue("remark"),
			"software_version": r.FormValue("software_version"),
		}
		for _, fh := range r.MultipartForm.File["files"] {
			gotFileNames = append(gotFileNames, fh.Filename)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "arc-merged-1"})
	}))
	defer srv.Close()

	adapter := NewConsoleAdapter(strings.NewReader(""), io.Discard, "g1")
	br, err := NewBridge(srv.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}
	arcID, hashes, err := br.uploadFilesStreaming(context.Background(), uploadOptions{
		Channel:         "im",
		GroupID:         "g1",
		SenderID:        "alice",
		Tags:            []string{"im-osd-1226"},
		Remark:          "OSD timeout",
		SoftwareVersion: "v4.2.1",
		Files: []uploadFileSpec{
			{Name: "node1.tar.gz", LocalPath: f1, IMFileKey: "k1"},
			{Name: "node2.tar.gz", LocalPath: f2, IMFileKey: "k2"},
		},
	})
	if err != nil {
		t.Fatalf("uploadFilesStreaming failed: %v", err)
	}
	if arcID != "arc-merged-1" {
		t.Fatalf("unexpected archive id: %s", arcID)
	}
	if len(hashes) != 2 || len(hashes[0]) != 64 || len(hashes[1]) != 64 {
		t.Fatalf("expected two 64-char sha256 digests, got %v", hashes)
	}
	if gotFields["tags"] != "im-osd-1226" || gotFields["remark"] != "OSD timeout" || gotFields["software_version"] != "v4.2.1" {
		t.Fatalf("unexpected form fields: %+v", gotFields)
	}
	if len(gotFileNames) != 2 || gotFileNames[0] != "node1.tar.gz" || gotFileNames[1] != "node2.tar.gz" {
		t.Fatalf("unexpected merged file names: %v", gotFileNames)
	}
	if gotHeaders.Get("X-Chat-Group-ID") != "g1" || gotHeaders.Get("X-Chat-Channel") != "im" {
		t.Fatalf("missing chat metadata headers: %+v", gotHeaders)
	}
}

func TestStdioLazyFetchHelper(t *testing.T) {
	if os.Getenv("GO_CHATBRIDGE_LAZY_HELPER") != "1" {
		return
	}
	tmpPath := os.Getenv("GO_CHATBRIDGE_LAZY_FILE")
	in := map[string]interface{}{
		"type":                "inbound",
		"group_id":            "g-lazy",
		"message_id":          "m-q-upload",
		"reply_to_message_id": "m-orig-file",
		"sender_id":           "alice",
		"text":                "@bot 上传一下",
		"mentioned":           true,
		"quoted_message": map[string]interface{}{
			"message_id": "m-orig-file",
			"sender_id":  "bob",
			"text":       "node3日志在这",
			"file_refs": []map[string]interface{}{
				{"ref_id": "f-1", "im_file_key": "imk-1", "name": "node3.tar.gz", "size": 128, "kind": "archive"},
			},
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
		switch cmd["type"] {
		case "outbound":
			ack, _ := json.Marshal(map[string]interface{}{
				"type":           "sent_ack",
				"delivery_id":    cmd["delivery_id"],
				"bot_message_id": "bot-lazy-1",
			})
			fmt.Println(string(ack))
		case "fetch_file":
			res, _ := json.Marshal(map[string]interface{}{
				"type":       "fetch_file_result",
				"req_id":     cmd["req_id"],
				"local_path": tmpPath,
				"name":       "node3.tar.gz",
				"size":       128,
				"cleanup":    true,
			})
			fmt.Println(string(res))
		}
	}
}

func TestBridgeStdioLazyFetchAndComplete(t *testing.T) {
	dir := t.TempDir()
	tmpFile := filepath.Join(dir, "node3.tar.gz")
	if err := os.WriteFile(tmpFile, []byte("lazy-log-bytes"), 0600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotInbound map[string]interface{}
	var gotUploadComplete map[string]interface{}
	completeCh := make(chan struct{}, 1)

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
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotInbound = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":         true,
				"action":     "upload_pending",
				"reply_text": "正在拉取上传 node3.tar.gz",
				"bridge_actions": []map[string]interface{}{
					{
						"type":      "upload_files",
						"action_id": "act-1",
						"sender_id": "alice",
						"tags":      []string{"im-node3"},
						"file_refs": []map[string]interface{}{
							{"ref_id": "f-1", "im_file_key": "imk-1", "name": "node3.tar.gz", "size": 14, "kind": "archive"},
						},
					},
				},
			})
		case "/api/chat/v1/archives/upload":
			_ = r.ParseMultipartForm(1 << 20)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "arc-lazy-99"})
		case "/api/chat/v1/uploads/complete":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotUploadComplete = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
			select {
			case completeCh <- struct{}{}:
			default:
			}
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		}
	}))
	defer mgr.Close()

	t.Setenv("GO_CHATBRIDGE_LAZY_HELPER", "1")
	t.Setenv("GO_CHATBRIDGE_LAZY_FILE", tmpFile)
	adapter := NewStdioAdapter(os.Args[0], []string{"-test.run=TestStdioLazyFetchHelper"})
	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = br.Run(ctx) }()

	select {
	case <-completeCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for async upload complete callback")
	}
	cancel()

	mu.Lock()
	in := gotInbound
	comp := gotUploadComplete
	mu.Unlock()
	if in["quoted_message"] == nil {
		t.Fatalf("expected quoted_message forwarded to Manager, got %+v", in)
	}
	if comp["action_id"] != "act-1" {
		t.Fatalf("expected action_id=act-1 in upload complete, got %+v", comp)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	var statErr error
	for {
		_, statErr = os.Stat(tmpFile)
		if os.IsNotExist(statErr) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !os.IsNotExist(statErr) {
		t.Fatalf("expected fetched temp file with cleanup=true to be removed, stat err=%v", statErr)
	}
}

func TestBridgePrepareInboundImages(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "err.png")
	big := filepath.Join(dir, "huge.png")
	if err := os.WriteFile(small, []byte("fake-png-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(big, make([]byte, maxInlineImageBytes+10), 0600); err != nil {
		t.Fatal(err)
	}

	adapter := NewConsoleAdapter(strings.NewReader(""), io.Discard, "g1")
	br, err := NewBridge("http://127.0.0.1:18080", "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}
	imgs := br.prepareInboundImages(context.Background(), InboundMessage{
		GroupID: "g1",
		FileRefs: []FileRef{
			{RefID: "i1", Name: "err.png", LocalPath: small, Size: 14, Kind: "image"},
			{RefID: "i2", Name: "huge.png", LocalPath: big, Size: maxInlineImageBytes + 10, Kind: "image"},
			{RefID: "doc", Name: "note.txt", LocalPath: small, Size: 14, Kind: "log"},
		},
	})
	if len(imgs) != 1 || imgs[0].RefID != "i1" || imgs[0].MimeType != "image/png" || imgs[0].Base64Data == "" {
		t.Fatalf("expected exactly 1 inline png image (skipping oversize & non-image), got %+v", imgs)
	}
}

type inboundErrTestAdapter struct {
	mu   sync.Mutex
	sent []OutboundMessage
}

func (a *inboundErrTestAdapter) Start(context.Context, func(InboundMessage)) error { return nil }
func (a *inboundErrTestAdapter) Send(_ context.Context, msg OutboundMessage) (string, error) {
	a.mu.Lock()
	a.sent = append(a.sent, msg)
	a.mu.Unlock()
	return "bot-err-1", nil
}
func (a *inboundErrTestAdapter) Close() error { return nil }

func TestBridgeInboundTimeoutAndErrorReplies(t *testing.T) {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			time.Sleep(300 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "reply_text": "late"})
		case 2:
			http.Error(w, "boom", http.StatusInternalServerError)
		case 3:
			_, _ = w.Write([]byte("not-json"))
		}
	}))
	defer srv.Close()

	ad := &inboundErrTestAdapter{}
	br, err := NewBridge(srv.URL, "gw-sec", "im", "", ad)
	if err != nil {
		t.Fatal(err)
	}
	if br.inboundClient == nil || br.inboundClient.Timeout < 10*time.Minute {
		t.Fatalf("expected inboundClient timeout >= 10m, got %v", br.inboundClient)
	}

	// Simulate shorter timeout for unit test speed.
	br.inboundClient = &http.Client{Timeout: 80 * time.Millisecond}
	msg := InboundMessage{Channel: "im", GroupID: "g1", MessageID: "m1", SenderID: "alice", Text: "当前有哪些归档日志", Mentioned: true}

	mode.Store(1)
	br.handleInbound(context.Background(), msg)

	mode.Store(2)
	msg.MessageID = "m2"
	br.handleInbound(context.Background(), msg)

	mode.Store(3)
	msg.MessageID = "m3"
	br.handleInbound(context.Background(), msg)

	ad.mu.Lock()
	defer ad.mu.Unlock()
	if len(ad.sent) != 3 {
		t.Fatalf("expected 3 user-facing error replies, got %d: %+v", len(ad.sent), ad.sent)
	}
	if !strings.Contains(ad.sent[0].Text, "超时") {
		t.Fatalf("expected timeout reply, got %q", ad.sent[0].Text)
	}
	if !strings.Contains(ad.sent[1].Text, "HTTP 500") {
		t.Fatalf("expected HTTP 500 reply, got %q", ad.sent[1].Text)
	}
	if !strings.Contains(ad.sent[2].Text, "解析失败") {
		t.Fatalf("expected JSON parse error reply, got %q", ad.sent[2].Text)
	}
}

func TestBridgeOutboundSSESupportsDraftAndBridgeActions(t *testing.T) {
	var ackBody map[string]interface{}
	var ackMu sync.Mutex
	ackCh := make(chan struct{}, 1)
	uploadCompleteCh := make(chan struct{}, 1)

	tmpFile := filepath.Join(t.TempDir(), "async-log.tar.gz")
	if err := os.WriteFile(tmpFile, []byte("async-payload"), 0600); err != nil {
		t.Fatal(err)
	}

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			ev := map[string]interface{}{
				"seq":                 7,
				"channel":             "im",
				"group_id":            "g1",
				"reply_to_message_id": "orig-m-1",
				"draft_id":            "cdraft-async-1",
				"binding_id":          "cbind-async-1",
				"owner":               "alice",
				"mention_user_ids":    []string{"alice"},
				"text":                "异步结果已送达",
				"bridge_actions": []map[string]interface{}{
					{
						"type":      "upload_files",
						"action_id": "act-async-1",
						"sender_id": "alice",
						"file_refs": []map[string]interface{}{
							{"ref_id": "f1", "name": "async-log.tar.gz", "kind": "archive"},
						},
					},
				},
			}
			raw, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "id: 7\nevent: outbound\ndata: %s\n\n", string(raw))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case "/api/chat/v1/ack":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			ackMu.Lock()
			ackBody = body
			ackMu.Unlock()
			select {
			case ackCh <- struct{}{}:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case "/api/chat/v1/archives/upload":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "arc-async-1"})
		case "/api/chat/v1/uploads/complete":
			select {
			case uploadCompleteCh <- struct{}{}:
			default:
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		}
	}))
	defer mgr.Close()

	ad := &inboundErrTestAdapter{}
	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", ad)
	if err != nil {
		t.Fatal(err)
	}
	br.rememberLocalFiles([]FileRef{{RefID: "f1", Name: "async-log.tar.gz", LocalPath: tmpFile}})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = br.consumeOutboundOnce(ctx) }()

	select {
	case <-ackCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for async outbound SSE ack")
	}
	select {
	case <-uploadCompleteCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for async outbound BridgeActions upload complete")
	}
	cancel()

	ackMu.Lock()
	defer ackMu.Unlock()
	if ackBody["draft_id"] != "cdraft-async-1" || ackBody["owner"] != "alice" || ackBody["binding_id"] != "cbind-async-1" {
		t.Fatalf("expected DraftID/Owner/BindingID forwarded in ack, got %+v", ackBody)
	}
}

type seqBotIDAdapter struct {
	inboundErrTestAdapter
	seq atomic.Int32
}

func (a *seqBotIDAdapter) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	_, err := a.inboundErrTestAdapter.Send(ctx, msg)
	return fmt.Sprintf("bot-seq-%d", a.seq.Add(1)), err
}

func TestBridgeRecordsSyncAndAsyncBotReplies(t *testing.T) {
	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/inbound":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":         true,
				"reply_text": "同步回复：已发现 2 个关键错误",
			})
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 1\nevent: chat_event\ndata: {\"seq\":1,\"channel\":\"im\",\"group_id\":\"grp-mem\",\"reply_to_message_id\":\"m1\",\"text\":\"异步完成：根因是 OSD 心跳超时\"}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		}
	}))
	defer mgr.Close()

	ad := &seqBotIDAdapter{}
	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", ad)
	if err != nil {
		t.Fatal(err)
	}

	br.handleInbound(context.Background(), InboundMessage{
		Channel:   "im",
		GroupID:   "grp-mem",
		MessageID: "m1",
		SenderID:  "alice",
		Text:      "@bot 帮我看下",
		Mentioned: true,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	go func() { _ = br.consumeOutboundOnce(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		msgs, _ := br.contextCache.Snapshot("im", "grp-mem", "", "", 60, 20, 10)
		if len(msgs) >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	msgs, _ := br.contextCache.Snapshot("im", "grp-mem", "", "", 60, 20, 10)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages (user + sync bot + async bot), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" || msgs[2].Role != "assistant" {
		t.Fatalf("expected roles [user, assistant, assistant], got [%q, %q, %q]", msgs[0].Role, msgs[1].Role, msgs[2].Role)
	}
	if !strings.Contains(msgs[1].Text, "同步回复") || !strings.Contains(msgs[2].Text, "异步完成") {
		t.Fatalf("unexpected cached bot replies: %+v", msgs)
	}
}
