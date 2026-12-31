package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func newGroupArchiveTestServer(t *testing.T, gwSecret string) (*Server, string, string) {
	t.Helper()
	srv, st, adminTok, _, _ := newAgentGatewayTestServer(t)
	srv.cfg.ChatGateway.Secret = gwSecret
	if existing, _ := st.GetUserByUsername("alice"); existing == nil {
		if err := st.SaveUser(&model.User{
			Username:    "alice",
			Role:        model.RoleUser,
			Status:      "active",
			Permissions: []string{model.PermArchiveUpload, model.PermArchiveView, model.PermDiagnosisManage},
		}); err != nil {
			t.Fatalf("save test user alice: %v", err)
		}
	}
	return srv, gwSecret, adminTok
}

func buildTestTarGzBytes(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	hdr := &tar.Header{
		Name: name,
		Mode: 0644,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestChatGateway_GroupSingleAppendDefaultAndRenameAndRotate(t *testing.T) {
	srv, gwSecret, _ := newGroupArchiveTestServer(t, "gw-grp-append-sec")

	// Default config: single_append enabled for all groups, direct_require_tag=true.
	cfg := srv.effectiveChatGatewayConfig()
	if cfg.EffectiveGroupArchiveMode() != "single_append" {
		t.Fatalf("expected default group_archive_mode=single_append, got %q", cfg.EffectiveGroupArchiveMode())
	}
	if !cfg.ShouldAppendGroupArchive("grp-any-999") {
		t.Fatalf("expected default single_append to apply to all groups")
	}
	if !cfg.IsDirectRequireTag() {
		t.Fatalf("expected default direct_require_tag=true")
	}

	// 1. First upload in group with Chinese name creates <group_name>_<group_id>.tar.gz.
	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群",
		ChatType:  "group",
		MessageID: "m-g1",
		SenderID:  "alice",
		Text:      "@bot 上传日志",
		Mentioned: true,
		FileRefs: []model.ChatFileRef{
			{RefID: "f-1", IMFileKey: "k-1", Name: "node1.tar.gz", Size: 2048, Kind: "archive"},
		},
	})
	if w1.Code != http.StatusOK {
		t.Fatalf("step 1 HTTP %d: %s", w1.Code, w1.Body.String())
	}
	var resp1 model.ChatInboundResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Action != "upload_pending" || len(resp1.BridgeActions) != 1 {
		t.Fatalf("expected upload_pending with 1 bridge action, got %+v", resp1)
	}
	act1 := resp1.BridgeActions[0]
	if act1.Mode != "create" || act1.TargetArchiveID != "" {
		t.Fatalf("expected create mode on first group upload, got %+v", act1)
	}
	wantTagPrefix := time.Now().Format("20060102") + "_存储SRE排障群_grp1001"
	wantArchiveName := wantTagPrefix + ".tar.gz"
	if act1.ArchiveName != wantArchiveName {
		t.Fatalf("expected dated Chinese UTF-8 archive name %q, got %q", wantArchiveName, act1.ArchiveName)
	}
	if len(act1.Tags) == 0 || act1.Tags[0] != wantTagPrefix {
		t.Fatalf("expected Chinese UTF-8 tag %q, got %v", wantTagPrefix, act1.Tags)
	}

	// Simulate created archive saved on platform and reported via /uploads/complete.
	arc := &model.LogArchive{
		ID:            "arc-grp-1001",
		Filename:      act1.ArchiveName,
		Tags:          act1.Tags,
		Username:      "alice",
		Status:        "ready",
		StorageNodeID: "worker-1",
		Revision:      1,
		UploadTime:    time.Now().UTC(),
	}
	if err := srv.store.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}
	wc := doChatReq(srv, http.MethodPost, "/api/chat/v1/uploads/complete", gwSecret, nil, model.ChatUploadCompleteRequest{
		ActionID:         act1.ActionID,
		Channel:          "internal",
		GroupID:          "grp1001",
		GroupName:        "存储SRE排障群",
		ChatType:         "group",
		Mode:             "create",
		ReplyToMessageID: "m-g1",
		SenderID:         "alice",
		ArchiveIDs:       []string{arc.ID},
		UploadedFiles: []model.ChatUploadedFileRecord{
			{RefID: "f-1", IMFileKey: "k-1", Name: "node1.tar.gz", ArchiveID: arc.ID},
		},
	})
	if wc.Code != http.StatusOK {
		t.Fatalf("upload complete HTTP %d: %s", wc.Code, wc.Body.String())
	}

	// 2. Group renamed! Second upload MUST still append to the same archive_id.
	w2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群_新名称",
		ChatType:  "group",
		MessageID: "m-g2",
		SenderID:  "alice",
		Text:      "@bot 上传",
		Mentioned: true,
		FileRefs: []model.ChatFileRef{
			{RefID: "f-2", IMFileKey: "k-2", Name: "node2.log", Size: 1024, Kind: "log"},
		},
	})
	var resp2 model.ChatInboundResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Action != "upload_pending" || len(resp2.BridgeActions) != 1 {
		t.Fatalf("expected upload_pending for append, got %+v", resp2)
	}
	act2 := resp2.BridgeActions[0]
	if act2.Mode != "append" || act2.TargetArchiveID != arc.ID {
		t.Fatalf("expected append to %s after group rename, got %+v", arc.ID, act2)
	}

	// Verify upload complete in append mode enriches message with revision & rotate hint.
	arc.Revision = 2
	_ = srv.store.SaveArchive(arc)
	wc2 := doChatReq(srv, http.MethodPost, "/api/chat/v1/uploads/complete", gwSecret, nil, model.ChatUploadCompleteRequest{
		ActionID:         act2.ActionID,
		Channel:          "internal",
		GroupID:          "grp1001",
		GroupName:        "存储SRE排障群_新名称",
		ChatType:         "group",
		Mode:             "append",
		ReplyToMessageID: "m-g2",
		SenderID:         "alice",
		ArchiveIDs:       []string{arc.ID},
		UploadedFiles: []model.ChatUploadedFileRecord{
			{RefID: "f-2", IMFileKey: "k-2", Name: "node2.log", ArchiveID: arc.ID},
		},
	})
	if wc2.Code != http.StatusOK {
		t.Fatalf("append complete HTTP %d: %s", wc2.Code, wc2.Body.String())
	}
	events, err := srv.store.ListChatOutboundEventsAfter(0, "internal", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || !strings.Contains(events[len(events)-1].Text, "v2") || !strings.Contains(events[len(events)-1].Text, "/archive rotate") {
		t.Fatalf("expected append completion outbound event with version and rotate hint, got %+v", events)
	}

	// 3. Deleted archive auto-recreates fresh group archive.
	_ = srv.store.DeleteArchive(arc.ID, "alice", true)
	w3 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群_新名称",
		ChatType:  "group",
		MessageID: "m-g3",
		SenderID:  "alice",
		Text:      "@bot 上传",
		Mentioned: true,
		FileRefs: []model.ChatFileRef{
			{RefID: "f-3", IMFileKey: "k-3", Name: "node3.tar.gz", Size: 1024, Kind: "archive"},
		},
	})
	var resp3 model.ChatInboundResponse
	_ = json.Unmarshal(w3.Body.Bytes(), &resp3)
	wantRecreatedArchiveName := time.Now().Format("20060102") + "_存储SRE排障群_新名称_grp1001.tar.gz"
	if len(resp3.BridgeActions) != 1 || resp3.BridgeActions[0].Mode != "create" || resp3.BridgeActions[0].ArchiveName != wantRecreatedArchiveName {
		t.Fatalf("expected auto-recreate after delete with %q, got %+v", wantRecreatedArchiveName, resp3)
	}

	// 4. Re-bind archive and test /archive rotate clears active binding.
	arc2 := &model.LogArchive{ID: "arc-grp-1002", Filename: "存储SRE排障群_新名称_grp1001.tar.gz", Username: "alice", Status: "ready"}
	_ = srv.store.SaveArchive(arc2)
	srv.recordGroupArchiveBinding("internal", "grp1001", "存储SRE排障群_新名称", arc2, false)

	wRot := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "grp1001",
		GroupName: "存储SRE排障群_新名称",
		ChatType:  "group",
		MessageID: "m-rot",
		SenderID:  "alice",
		Text:      "@bot /archive rotate",
		Mentioned: true,
	})
	var rotResp model.ChatInboundResponse
	_ = json.Unmarshal(wRot.Body.Bytes(), &rotResp)
	if rotResp.Action != "archive_rotated" {
		t.Fatalf("expected archive_rotated, got %+v", rotResp)
	}
	if rec, _ := srv.store.GetChatGroupArchive("internal", "grp1001"); rec != nil {
		t.Fatalf("expected group archive binding cleared after rotate, got %+v", rec)
	}

	// Fallback naming when group_name is omitted.
	if got := formatGroupArchiveBaseName("", "grp-xyz"); got != "group_grp-xyz" {
		t.Fatalf("expected fallback group_grp-xyz, got %q", got)
	}
}

func TestChatGateway_AppendEndpointSerialAnti409AndPlainLogWrap(t *testing.T) {
	srv, gwSecret, _ := newGroupArchiveTestServer(t, "gw-append-serial-sec")

	var (
		mu             sync.Mutex
		workerCalls    int
		receivedIsGzip []bool
	)
	var activeInWorker atomic.Int32
	var maxConcurrent atomic.Int32
	firstStarted := make(chan struct{}, 1)

	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/storage/append" {
			http.NotFound(w, r)
			return
		}
		cur := activeInWorker.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer activeInWorker.Add(-1)

		if err := r.ParseMultipartForm(16 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fhs := r.MultipartForm.File["files"]
		if len(fhs) == 0 {
			http.Error(w, "missing files", http.StatusBadRequest)
			return
		}
		f, err := fhs[0].Open()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data, _ := io.ReadAll(f)
		_ = f.Close()
		isGz := strings.HasSuffix(strings.ToLower(fhs[0].Filename), ".tar.gz") && len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b
		if isGz {
			gzr, err := gzip.NewReader(bytes.NewReader(data))
			if err == nil {
				tr := tar.NewReader(gzr)
				_, _ = tr.Next()
				_ = gzr.Close()
			}
		}

		mu.Lock()
		workerCalls++
		receivedIsGzip = append(receivedIsGzip, isGz)
		callNum := workerCalls
		mu.Unlock()
		if callNum == 1 {
			select {
			case firstStarted <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer mockWorker.Close()

	u, _ := url.Parse(mockWorker.URL)
	port, _ := strconv.Atoi(u.Port())
	node := &model.Node{
		ID:     "worker-serial-1",
		Name:   "worker-serial-1",
		IP:     u.Hostname(),
		Port:   port,
		Status: "online",
	}
	if err := srv.store.SaveNode(node); err != nil {
		t.Fatal(err)
	}
	arc := &model.LogArchive{
		ID:              "arc-serial-1",
		Filename:        "测试群_grp1.tar.gz",
		Tags:            []string{"测试群_grp1"},
		Username:        "alice",
		Status:          "ready",
		StorageNodeID:   node.ID,
		StorageNodeName: node.Name,
		StorageNodeIP:   node.IP,
		StorageNodePort: node.Port,
	}
	if err := srv.store.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}
	srv.recordGroupArchiveBinding("internal", "grp1", "测试群", arc, false)

	postAppend := func(filename string, content []byte) *httptest.ResponseRecorder {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("sender_id", "alice")
		_ = mw.WriteField("group_name", "测试群")
		_ = mw.WriteField("chat_type", "group")
		part, _ := mw.CreateFormFile("files", filename)
		_, _ = part.Write(content)
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/archives/arc-serial-1/append", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-Chat-Gateway-Secret", gwSecret)
		req.Header.Set("X-Chat-Sender-ID", "alice")
		req.Header.Set("X-Chat-Channel", "internal")
		req.Header.Set("X-Chat-Group-ID", "grp1")
		req.Header.Set("X-Chat-Group-Name", url.QueryEscape("测试群"))
		req.Header.Set("X-Chat-Type", "group")
		rec := httptest.NewRecorder()
		srv.handleChatArchiveSubroute(rec, req)
		return rec
	}

	var wg sync.WaitGroup
	var rec1, rec2 *httptest.ResponseRecorder
	wg.Add(2)
	go func() {
		defer wg.Done()
		rec1 = postAppend("plain.log", []byte("2026-12-29 ERROR disk timeout\n"))
	}()
	// Wait until request 1 hits mock worker (archive is now status="merging"), then fire request 2.
	<-firstStarted
	go func() {
		defer wg.Done()
		rec2 = postAppend("part2.tar.gz", buildTestTarGzBytes(t, "a.log", "ok\n"))
	}()

	// Simulate worker callback completing merge #1 after a short delay to wake request #2 without 409!
	time.Sleep(80 * time.Millisecond)
	updatedArc, _ := srv.store.GetArchive("arc-serial-1")
	if updatedArc != nil && updatedArc.Status == "merging" {
		updatedArc.Status = "ready"
		updatedArc.Revision++
		_ = srv.store.SaveArchive(updatedArc)
		srv.notifyArchiveReady("arc-serial-1")
	}
	wg.Wait()

	if rec1.Code != http.StatusOK {
		t.Fatalf("append #1 expected 200, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("append #2 expected 200 (anti-409 wait), got %d: %s", rec2.Code, rec2.Body.String())
	}
	if maxConcurrent.Load() > 1 {
		t.Fatalf("expected strictly serial appends, maxConcurrent=%d", maxConcurrent.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if workerCalls != 2 {
		t.Fatalf("expected 2 worker append calls, got %d", workerCalls)
	}
	if !receivedIsGzip[0] {
		t.Fatalf("expected plain.log to be wrapped into a valid .tar.gz before forwarding to worker")
	}
}

func TestChatGateway_DirectChatMandatoryTagAndNoiseBypassAndMCP(t *testing.T) {
	srv, gwSecret, _ := newGroupArchiveTestServer(t, "gw-dm-tag-sec")

	// Restrict allowed_groups to grp-only; direct chat must still pass through without @mention.
	enabled := true
	if err := srv.store.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:          true,
		Secret:           gwSecret,
		AllowedGroups:    []string{"grp-only"},
		DirectRequireTag: &enabled,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. DM without @mention and with file, no tag -> require_upload_tag draft (NEVER auto-generates tag).
	w1 := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "dm:alice",
		ChatType:  "direct",
		MessageID: "dm-1",
		SenderID:  "alice",
		Text:      "上传这个日志包",
		Mentioned: false,
		FileRefs: []model.ChatFileRef{
			{RefID: "f-dm-1", IMFileKey: "k-dm-1", Name: "crash.tar.gz", Size: 2048, Kind: "archive"},
		},
	})
	var resp1 model.ChatInboundResponse
	_ = json.Unmarshal(w1.Body.Bytes(), &resp1)
	if resp1.Action != "require_upload_tag" || resp1.DraftID == "" || len(resp1.BridgeActions) != 0 {
		t.Fatalf("expected require_upload_tag draft without bridge action, got %+v", resp1)
	}

	// Pre-create an archive with tag "dup-tag" to test duplicate prompt & append choice.
	dupArc := &model.LogArchive{
		ID:       "arc-dup-1",
		Filename: "existing.tar.gz",
		Tags:     []string{"dup-tag"},
		Username: "alice",
		Status:   "ready",
	}
	_ = srv.store.SaveArchive(dupArc)

	// 2. Bind explicit bot message ID to draft and reply with duplicate tag -> asks rename or "追加".
	_, _ = srv.store.BindChatBotMessage(resp1.BindingID, "internal", "dm:alice", "bot-dm-1")
	wDup := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:          "internal",
		GroupID:          "dm:alice",
		ChatType:         "direct",
		MessageID:        "dm-2-q",
		ReplyToMessageID: "bot-dm-1",
		SenderID:         "alice",
		Text:             "dup-tag",
		Mentioned:        false,
	})
	var dupResp model.ChatInboundResponse
	_ = json.Unmarshal(wDup.Body.Bytes(), &dupResp)
	if dupResp.Action != "require_upload_tag" || !strings.Contains(dupResp.ReplyText, "追加") {
		t.Fatalf("expected duplicate tag prompt offering 追加, got %+v", dupResp)
	}

	// 3. Reply with "追加" -> appends to arc-dup-1.
	wApp := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:          "internal",
		GroupID:          "dm:alice",
		ChatType:         "direct",
		MessageID:        "dm-3",
		ReplyToMessageID: "bot-dm-1",
		SenderID:         "alice",
		Text:             "追加",
		Mentioned:        false,
	})
	var appResp model.ChatInboundResponse
	_ = json.Unmarshal(wApp.Body.Bytes(), &appResp)
	if appResp.Action != "upload_pending" || len(appResp.BridgeActions) != 1 || appResp.BridgeActions[0].Mode != "append" || appResp.BridgeActions[0].TargetArchiveID != "arc-dup-1" {
		t.Fatalf("expected append bridge action to arc-dup-1, got %+v", appResp)
	}

	// 4. Inline explicit tag `标签:客户A-1229` uploads in one step.
	wInline := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel:   "internal",
		GroupID:   "dm:alice",
		ChatType:  "direct",
		MessageID: "dm-4",
		SenderID:  "alice",
		Text:      "上传 标签:客户A-1229",
		Mentioned: false,
		FileRefs: []model.ChatFileRef{
			{RefID: "f-dm-4", IMFileKey: "k-dm-4", Name: "a.tar.gz", Size: 1024, Kind: "archive"},
		},
	})
	var inlineResp model.ChatInboundResponse
	_ = json.Unmarshal(wInline.Body.Bytes(), &inlineResp)
	if inlineResp.Action != "upload_pending" || len(inlineResp.BridgeActions) != 1 || len(inlineResp.BridgeActions[0].Tags) != 1 || inlineResp.BridgeActions[0].Tags[0] != "客户A-1229" {
		t.Fatalf("expected single-step DM upload with tag 客户A-1229, got %+v", inlineResp)
	}

	// 5. Direct HTTP upload without tags returns 400 missing_tag when X-Chat-Type=direct.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("sender_id", "alice")
	_ = mw.WriteField("chat_type", "direct")
	part, _ := mw.CreateFormFile("file", "no_tag.tar.gz")
	_, _ = part.Write(buildTestTarGzBytes(t, "x.log", "hello"))
	_ = mw.Close()
	httpReq := httptest.NewRequest(http.MethodPost, "/api/chat/v1/archives/upload", &body)
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	httpReq.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	httpReq.Header.Set("X-Chat-Sender-ID", "alice")
	httpReq.Header.Set("X-Chat-Type", "direct")
	httpRec := httptest.NewRecorder()
	srv.handleChatArchiveUpload(httpRec, httpReq)
	if httpRec.Code != http.StatusBadRequest || !strings.Contains(httpRec.Body.String(), "missing_tag") {
		t.Fatalf("expected 400 missing_tag for direct HTTP upload without tag, got %d: %s", httpRec.Code, httpRec.Body.String())
	}

	// 6. MCP im_trigger_upload returns require_upload_tag in DM when no tag provided and persists DraftID/BindingID on session.
	aliceUser, _ := srv.store.GetUserByUsername("alice")
	sess := &chatEphemeralMCPSession{
		InboundReq: model.ChatInboundRequest{
			Channel:   "internal",
			GroupID:   "dm:alice",
			ChatType:  "direct",
			MessageID: "dm-mcp-1",
			SenderID:  "alice",
			Text:      "帮我上传",
		},
		FilePool: []model.ChatFileRef{
			{RefID: "f-mcp-1", IMFileKey: "k-mcp-1", Name: "mcp.tar.gz", Size: 512, Kind: "archive"},
		},
	}
	ctx := context.WithValue(context.Background(), chatMCPSessionCtxKey{}, sess)
	res, err := srv.mcpIMTriggerUpload(ctx, aliceUser, map[string]interface{}{
		"target_ref_ids": []interface{}{"f-mcp-1"},
	})
	if err != nil {
		t.Fatalf("mcpIMTriggerUpload error: %v", err)
	}
	resMap, ok := res.(map[string]interface{})
	if !ok || resMap["status"] != "require_upload_tag" || resMap["draft_id"] == "" {
		t.Fatalf("expected require_upload_tag from MCP im_trigger_upload, got %+v", res)
	}
	if sess.getDraftID() != resMap["draft_id"] || sess.BindingID != resMap["binding_id"] {
		t.Fatalf("expected MCP session to retain draft_id=%v binding_id=%v, got draft_id=%q binding_id=%q",
			resMap["draft_id"], resMap["binding_id"], sess.getDraftID(), sess.BindingID)
	}
}

func TestChatGateway_ConfigRoundTripGroupArchivePolicy(t *testing.T) {
	srv, _, adminTok := newGroupArchiveTestServer(t, "gw-cfg-roundtrip")

	// GET defaults
	getReq := httptest.NewRequest(http.MethodGet, "/api/chat/config", nil)
	getReq.Header.Set("Authorization", "Bearer "+adminTok)
	getRec := httptest.NewRecorder()
	srv.handleChatGatewayConfig(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/chat/config HTTP %d: %s", getRec.Code, getRec.Body.String())
	}
	var gotDefault map[string]interface{}
	_ = json.Unmarshal(getRec.Body.Bytes(), &gotDefault)
	if gotDefault["group_archive_mode"] != "single_append" {
		t.Fatalf("expected default group_archive_mode=single_append, got %v", gotDefault["group_archive_mode"])
	}
	if gotDefault["direct_require_tag"] != true {
		t.Fatalf("expected default direct_require_tag=true, got %v", gotDefault["direct_require_tag"])
	}

	// PUT allowlist_append + limits + direct_require_tag=false
	putReq := httptest.NewRequest(http.MethodPut, "/api/chat/config", strings.NewReader(`{
		"enabled": true,
		"secret": "gw-cfg-roundtrip",
		"group_archive_mode": "allowlist_append",
		"group_append_groups": ["grp-a", "grp-b", "grp-a"],
		"direct_require_tag": false,
		"group_archive_max_size_gb": 10,
		"group_archive_max_appends": 25
	}`))
	putReq.Header.Set("Authorization", "Bearer "+adminTok)
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	srv.handleChatGatewayConfig(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/chat/config HTTP %d: %s", putRec.Code, putRec.Body.String())
	}
	var saved map[string]interface{}
	_ = json.Unmarshal(putRec.Body.Bytes(), &saved)
	if saved["group_archive_mode"] != "allowlist_append" || saved["direct_require_tag"] != false {
		t.Fatalf("unexpected saved config: %+v", saved)
	}
	if int(saved["group_archive_max_size_gb"].(float64)) != 10 || int(saved["group_archive_max_appends"].(float64)) != 25 {
		t.Fatalf("unexpected limits: %+v", saved)
	}
	grps := saved["group_append_groups"].([]interface{})
	if len(grps) != 2 {
		t.Fatalf("expected deduped group_append_groups len=2, got %v", grps)
	}

	// Invalid mode rejected with 400
	badReq := httptest.NewRequest(http.MethodPut, "/api/chat/config", strings.NewReader(`{
		"enabled": true,
		"secret": "gw-cfg-roundtrip",
		"group_archive_mode": "invalid_mode"
	}`))
	badReq.Header.Set("Authorization", "Bearer "+adminTok)
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	srv.handleChatGatewayConfig(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid group_archive_mode, got %d", badRec.Code)
	}
}
