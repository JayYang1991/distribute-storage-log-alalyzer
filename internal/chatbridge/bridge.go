package chatbridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type bridgeState struct {
	LastSeq uint64 `json:"last_seq"`
}

type uploadFileSpec struct {
	Name      string
	LocalPath string
	Open      func(ctx context.Context) (io.ReadCloser, string, error)
	RefID     string
	IMFileKey string
	SHA256    string
}

type cachedFileSource struct {
	LocalPath       string
	DownloadURL     string
	DownloadHeaders map[string]string
	StreamURL       string
	StreamHeaders   map[string]string
}

type uploadOptions struct {
	Channel         string
	GroupID         string
	GroupName       string
	ChatType        string
	TargetArchiveID string
	ArchiveName     string
	ThreadID        string
	ReplyToMsgID    string
	SenderID        string
	Tags            []string
	Remark          string
	SoftwareVersion string
	Files           []uploadFileSpec
}

func isDirectInbound(msg InboundMessage) bool {
	switch strings.ToLower(strings.TrimSpace(msg.ChatType)) {
	case "direct", "private", "dm", "p2p", "single":
		return true
	case "group", "channel", "room":
		return false
	}
	gid := strings.ToLower(strings.TrimSpace(msg.GroupID))
	return strings.HasPrefix(gid, "dm:") ||
		strings.HasPrefix(gid, "direct:") ||
		strings.HasPrefix(gid, "p2p:") ||
		strings.HasPrefix(gid, "private:")
}

// Bridge connects an IM Adapter to Manager /api/chat/v1/* endpoints with durable SSE cursor persistence.
type Bridge struct {
	ManagerURL    string
	GatewaySecret string
	Channel       string
	StateFile     string
	Adapter       Adapter

	httpClient     *http.Client
	inboundClient  *http.Client
	uploadClient   *http.Client
	sseClient      *http.Client
	reconnectDelay time.Duration
	uploadSem      chan struct{}

	localFilesMu sync.RWMutex
	localFiles   map[string]string           // ref_id -> local_path
	fileSources  map[string]cachedFileSource // ref_id / key:<im_file_key> -> cached source/auth metadata
	contextCache *GroupContextCache

	stateMu sync.Mutex
	lastSeq uint64
	delSeq  atomic.Int64
	actSeq  atomic.Int64
}

func (b *Bridge) getInboundClient() *http.Client {
	if b.inboundClient != nil {
		return b.inboundClient
	}
	if b.httpClient != nil {
		return b.httpClient
	}
	return &http.Client{Timeout: 660 * time.Second}
}

func (b *Bridge) sendInboundErrorReply(ctx context.Context, msg InboundMessage, text string) {
	if ctx.Err() != nil || b.Adapter == nil || strings.TrimSpace(text) == "" {
		return
	}
	replyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := b.Adapter.Send(replyCtx, OutboundMessage{
		DeliveryID:       fmt.Sprintf("del-%d", b.delSeq.Add(1)),
		Channel:          msg.Channel,
		GroupID:          msg.GroupID,
		ThreadID:         msg.ThreadID,
		ReplyToMessageID: msg.MessageID,
		MentionUserIDs:   []string{msg.SenderID},
		Text:             text,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] error reply send failed: %v\n", err)
	}
}

func cloneHeaderMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		tk := strings.TrimSpace(k)
		if tk == "" {
			continue
		}
		out[tk] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeHeaders(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		if tk := strings.TrimSpace(k); tk != "" {
			out[tk] = v
		}
	}
	for k, v := range override {
		if tk := strings.TrimSpace(k); tk != "" {
			out[tk] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func NewBridge(managerURL, gatewaySecret, channel, stateFile string, adapter Adapter) (*Bridge, error) {
	base := strings.TrimRight(strings.TrimSpace(managerURL), "/")
	if base == "" {
		return nil, errors.New("manager_url is required")
	}
	secret := strings.TrimSpace(gatewaySecret)
	if secret == "" {
		return nil, errors.New("gateway_secret is required (or CHAT_GATEWAY_SECRET env)")
	}
	if strings.TrimSpace(channel) == "" {
		channel = "internal"
	}
	if adapter == nil {
		return nil, errors.New("adapter is required")
	}
	b := &Bridge{
		ManagerURL:     base,
		GatewaySecret:  secret,
		Channel:        strings.TrimSpace(channel),
		StateFile:      strings.TrimSpace(stateFile),
		Adapter:        adapter,
		httpClient:     &http.Client{Timeout: 60 * time.Second},
		inboundClient:  &http.Client{Timeout: 660 * time.Second},
		uploadClient:   &http.Client{Timeout: 0},
		sseClient:      &http.Client{Timeout: 0},
		reconnectDelay: 3 * time.Second,
		uploadSem:      make(chan struct{}, 2),
		localFiles:     make(map[string]string),
		fileSources:    make(map[string]cachedFileSource),
		contextCache:   NewGroupContextCache(),
	}
	b.loadState()
	return b, nil
}

func (b *Bridge) rememberLocalFiles(refs []FileRef) {
	if len(refs) == 0 {
		return
	}
	b.localFilesMu.Lock()
	defer b.localFilesMu.Unlock()
	if b.fileSources == nil {
		b.fileSources = make(map[string]cachedFileSource)
	}
	for _, r := range refs {
		lp := strings.TrimSpace(r.LocalPath)
		dlURL := strings.TrimSpace(r.DownloadURL)
		stURL := strings.TrimSpace(r.StreamURL)
		dlHdr := cloneHeaderMap(r.DownloadHeaders)
		stHdr := cloneHeaderMap(r.StreamHeaders)
		if lp == "" && dlURL == "" && stURL == "" && len(dlHdr) == 0 && len(stHdr) == 0 {
			continue
		}
		src := cachedFileSource{
			LocalPath:       lp,
			DownloadURL:     dlURL,
			DownloadHeaders: dlHdr,
			StreamURL:       stURL,
			StreamHeaders:   stHdr,
		}
		if id := strings.TrimSpace(r.RefID); id != "" {
			if lp != "" {
				b.localFiles[id] = lp
			}
			b.fileSources[id] = src
		}
		if k := strings.TrimSpace(r.IMFileKey); k != "" {
			if lp != "" {
				b.localFiles["key:"+k] = lp
			}
			b.fileSources["key:"+k] = src
		}
	}
	if len(b.localFiles) > 500 {
		for k := range b.localFiles {
			delete(b.localFiles, k)
			if len(b.localFiles) <= 400 {
				break
			}
		}
	}
	if len(b.fileSources) > 500 {
		for k := range b.fileSources {
			delete(b.fileSources, k)
			if len(b.fileSources) <= 400 {
				break
			}
		}
	}
}

func (b *Bridge) lookupLocalFile(r FileRef) string {
	if lp := strings.TrimSpace(r.LocalPath); lp != "" {
		return lp
	}
	b.localFilesMu.RLock()
	defer b.localFilesMu.RUnlock()
	if id := strings.TrimSpace(r.RefID); id != "" {
		if lp, ok := b.localFiles[id]; ok {
			return lp
		}
	}
	if k := strings.TrimSpace(r.IMFileKey); k != "" {
		if lp, ok := b.localFiles["key:"+k]; ok {
			return lp
		}
	}
	return ""
}

func (b *Bridge) lookupFileSource(r FileRef) cachedFileSource {
	src := cachedFileSource{
		LocalPath:       strings.TrimSpace(r.LocalPath),
		DownloadURL:     strings.TrimSpace(r.DownloadURL),
		DownloadHeaders: cloneHeaderMap(r.DownloadHeaders),
		StreamURL:       strings.TrimSpace(r.StreamURL),
		StreamHeaders:   cloneHeaderMap(r.StreamHeaders),
	}
	b.localFilesMu.RLock()
	var cached cachedFileSource
	var found bool
	if id := strings.TrimSpace(r.RefID); id != "" {
		cached, found = b.fileSources[id]
	}
	if !found {
		if k := strings.TrimSpace(r.IMFileKey); k != "" {
			cached, found = b.fileSources["key:"+k]
		}
	}
	b.localFilesMu.RUnlock()
	if found {
		if src.LocalPath == "" {
			src.LocalPath = cached.LocalPath
		}
		if src.DownloadURL == "" {
			src.DownloadURL = cached.DownloadURL
		}
		src.DownloadHeaders = mergeHeaders(cached.DownloadHeaders, src.DownloadHeaders)
		if src.StreamURL == "" {
			src.StreamURL = cached.StreamURL
		}
		src.StreamHeaders = mergeHeaders(cached.StreamHeaders, src.StreamHeaders)
	}
	return src
}

func stripLocalPathFromRefs(refs []FileRef) []FileRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]FileRef, len(refs))
	for i, r := range refs {
		r.LocalPath = ""
		r.DownloadHeaders = nil
		r.StreamURL = ""
		r.StreamHeaders = nil
		out[i] = r
	}
	return out
}

func stripLocalPathFromQuote(q *QuotedMessage) *QuotedMessage {
	if q == nil {
		return nil
	}
	cp := *q
	cp.FileRefs = stripLocalPathFromRefs(q.FileRefs)
	if q.ParentQuote != nil {
		cp.ParentQuote = stripLocalPathFromQuote(q.ParentQuote)
	}
	return &cp
}

func (b *Bridge) loadState() {
	if b.StateFile == "" {
		return
	}
	raw, err := os.ReadFile(b.StateFile)
	if err != nil {
		return
	}
	var st bridgeState
	if json.Unmarshal(raw, &st) == nil {
		b.stateMu.Lock()
		b.lastSeq = st.LastSeq
		b.stateMu.Unlock()
	}
}

func (b *Bridge) getLastSeq() uint64 {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	return b.lastSeq
}

func (b *Bridge) saveLastSeq(seq uint64) {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	if seq <= b.lastSeq {
		return
	}
	b.lastSeq = seq
	path := b.StateFile
	if path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	data, _ := json.Marshal(bridgeState{LastSeq: seq})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// Run starts both the outbound SSE subscriber and the IM adapter loop until ctx is cancelled or adapter exits.
func (b *Bridge) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() { _ = b.Adapter.Close() }()

	go b.consumeOutboundLoop(runCtx)

	return b.Adapter.Start(runCtx, func(msg InboundMessage) {
		b.handleInbound(runCtx, msg)
	})
}

func (b *Bridge) handleInbound(ctx context.Context, msg InboundMessage) {
	if strings.TrimSpace(msg.Channel) == "" {
		msg.Channel = b.Channel
	}
	b.rememberLocalFiles(msg.FileRefs)
	if msg.QuotedMessage != nil {
		b.rememberLocalFiles(msg.QuotedMessage.FileRefs)
		if msg.QuotedMessage.ParentQuote != nil {
			b.rememberLocalFiles(msg.QuotedMessage.ParentQuote.FileRefs)
		}
	}
	if b.contextCache != nil {
		b.contextCache.Record(msg)
	}
	// Noise suppression: context-only or non-mentioned non-reply group messages stay local in ring buffer.
	// Direct (1:1) messages always pass through without requiring @mention.
	if msg.IsContextOnly || (!isDirectInbound(msg) && !msg.Mentioned && strings.TrimSpace(msg.ReplyToMessageID) == "") {
		return
	}

	// Resolve quoted message locally (2-hop chain) or backfill via optional MessageFetcher.
	if msg.QuotedMessage == nil && strings.TrimSpace(msg.ReplyToMessageID) != "" {
		if b.contextCache != nil {
			msg.QuotedMessage = b.contextCache.ResolveQuote(msg.Channel, msg.GroupID, msg.ReplyToMessageID, 2)
		}
		if msg.QuotedMessage == nil {
			if fetcher, ok := b.Adapter.(MessageFetcher); ok {
				fCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				q, err := fetcher.FetchMessage(fCtx, msg.GroupID, msg.ReplyToMessageID)
				cancel()
				if err == nil && q != nil {
					msg.QuotedMessage = q
					b.rememberLocalFiles(q.FileRefs)
					if q.ParentQuote != nil {
						b.rememberLocalFiles(q.ParentQuote.FileRefs)
					}
				}
			}
		}
	}

	// Upload any legacy pre-downloaded attachments using the sender's identity before forwarding.
	atts := make([]map[string]string, 0, len(msg.Attachments))
	for _, att := range msg.Attachments {
		archiveID := strings.TrimSpace(att.ArchiveID)
		if archiveID == "" && strings.TrimSpace(att.LocalPath) != "" {
			uploadedID, _, err := b.uploadFilesStreaming(ctx, uploadOptions{
				Channel:      msg.Channel,
				GroupID:      msg.GroupID,
				GroupName:    msg.GroupName,
				ChatType:     msg.ChatType,
				ThreadID:     msg.ThreadID,
				ReplyToMsgID: msg.MessageID,
				SenderID:     msg.SenderID,
				Files: []uploadFileSpec{{
					Name:      att.Name,
					LocalPath: att.LocalPath,
				}},
			})
			if err != nil {
				_, _ = b.Adapter.Send(ctx, OutboundMessage{
					DeliveryID:       fmt.Sprintf("del-%d", b.delSeq.Add(1)),
					Channel:          msg.Channel,
					GroupID:          msg.GroupID,
					ThreadID:         msg.ThreadID,
					ReplyToMessageID: msg.MessageID,
					MentionUserIDs:   []string{msg.SenderID},
					Text:             fmt.Sprintf("上传日志附件 %s 失败：%v", filepath.Base(att.LocalPath), err),
				})
				return
			}
			archiveID = uploadedID
		}
		if archiveID != "" {
			atts = append(atts, map[string]string{
				"name":       att.Name,
				"archive_id": archiveID,
			})
		}
	}

	reqBody := map[string]interface{}{
		"channel":             msg.Channel,
		"group_id":            msg.GroupID,
		"group_name":          msg.GroupName,
		"chat_type":           msg.ChatType,
		"thread_id":           msg.ThreadID,
		"message_id":          msg.MessageID,
		"reply_to_message_id": msg.ReplyToMessageID,
		"sender_id":           msg.SenderID,
		"sender_name":         msg.SenderName,
		"text":                msg.Text,
		"mentioned":           msg.Mentioned,
		"attachments":         atts,
	}
	if len(msg.FileRefs) > 0 {
		reqBody["file_refs"] = stripLocalPathFromRefs(msg.FileRefs)
	}
	if msg.QuotedMessage != nil {
		reqBody["quoted_message"] = stripLocalPathFromQuote(msg.QuotedMessage)
	}
	if b.contextCache != nil {
		recentMsgs, candFiles := b.contextCache.Snapshot(msg.Channel, msg.GroupID, msg.ThreadID, msg.MessageID, 180, 60, 20)
		if len(recentMsgs) > 0 {
			reqBody["recent_messages"] = recentMsgs
		}
		if len(candFiles) > 0 {
			reqBody["candidate_files"] = candFiles
		}
	}
	if imgs := b.prepareInboundImages(ctx, msg); len(imgs) > 0 {
		reqBody["images"] = imgs
	}

	raw, _ := json.Marshal(reqBody)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ManagerURL+"/api/chat/v1/inbound", bytes.NewReader(raw))
	if err != nil {
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)

	resp, err := b.getInboundClient().Do(httpReq)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] inbound forward failed: %v\n", err)
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) || (errors.As(err, &netErr) && netErr.Timeout()) {
			b.sendInboundErrorReply(ctx, msg, "⚠️ 处理请求超时（绑定执行器响应较慢），请稍后重试或联系管理员检查执行器状态。")
		} else {
			b.sendInboundErrorReply(ctx, msg, "⚠️ 无法连接到分析平台，请稍后重试或联系管理员检查桥接服务状态。")
		}
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "[chat-bridge] inbound HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
		b.sendInboundErrorReply(ctx, msg, fmt.Sprintf("⚠️ 平台返回异常（HTTP %d），请稍后重试或联系管理员检查网关配置。", resp.StatusCode))
		return
	}

	var inResp struct {
		OK             bool           `json:"ok"`
		Ignored        bool           `json:"ignored"`
		ReplyText      string         `json:"reply_text"`
		JobID          string         `json:"job_id"`
		DraftID        string         `json:"draft_id"`
		BindingID      string         `json:"binding_id"`
		WebURL         string         `json:"web_url"`
		MentionUserIDs []string       `json:"mention_user_ids"`
		BridgeActions  []BridgeAction `json:"bridge_actions"`
	}
	if err := json.Unmarshal(body, &inResp); err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] inbound response decode failed: %v\n", err)
		b.sendInboundErrorReply(ctx, msg, "⚠️ 平台返回内容解析失败，请稍后重试或联系管理员检查日志。")
		return
	}
	if inResp.Ignored {
		return
	}

	if strings.TrimSpace(inResp.ReplyText) != "" {
		botMsgID, err := b.Adapter.Send(ctx, OutboundMessage{
			DeliveryID:       fmt.Sprintf("del-%d", b.delSeq.Add(1)),
			Channel:          msg.Channel,
			GroupID:          msg.GroupID,
			ThreadID:         msg.ThreadID,
			ReplyToMessageID: msg.MessageID,
			MentionUserIDs:   inResp.MentionUserIDs,
			JobID:            inResp.JobID,
			BindingID:        inResp.BindingID,
			DraftID:          inResp.DraftID,
			Text:             inResp.ReplyText,
			WebURL:           inResp.WebURL,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] reply send failed: %v\n", err)
		} else if botMsgID != "" && (inResp.BindingID != "" || inResp.JobID != "" || inResp.DraftID != "") {
			b.sendAck(ctx, msg.Channel, msg.GroupID, msg.ThreadID, botMsgID, inResp.BindingID, inResp.JobID, inResp.DraftID, msg.SenderID)
		}
	}

	if len(inResp.BridgeActions) > 0 {
		go b.executeBridgeActions(ctx, msg, inResp.BridgeActions)
	}
}

func (b *Bridge) executeBridgeActions(ctx context.Context, msg InboundMessage, actions []BridgeAction) {
	for _, act := range actions {
		switch strings.ToLower(strings.TrimSpace(act.Type)) {
		case "upload_files":
			b.executeUploadFilesAction(ctx, msg, act)
		case "attach_media":
			b.executeAttachMediaAction(ctx, msg, act)
		}
	}
}

func (b *Bridge) acquireUploadSlot(ctx context.Context) (func(), error) {
	select {
	case b.uploadSem <- struct{}{}:
		return func() { <-b.uploadSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type cleanupReadCloser struct {
	io.ReadCloser
	path    string
	cleanup bool
	once    sync.Once
}

func (c *cleanupReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.cleanup && c.path != "" {
		c.once.Do(func() {
			_ = os.Remove(c.path)
		})
	}
	return err
}

type httpStatusError struct {
	StatusCode int
	Msg        string
}

func (e *httpStatusError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Msg)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

func (b *Bridge) openHTTPStream(ctx context.Context, rawURL string, headers map[string]string) (io.ReadCloser, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid stream URL %q: must be http or https", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		if tk := strings.TrimSpace(k); tk != "" {
			req.Header.Set(tk, v)
		}
	}
	resp, err := b.uploadClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		return nil, &httpStatusError{
			StatusCode: resp.StatusCode,
			Msg:        strings.TrimSpace(string(snippet)),
		}
	}
	return resp.Body, nil
}

// openFileStream opens an IM file directly as an io.ReadCloser without writing temporary files
// when download_url (+ download_headers) or stream_url (+ stream_headers) is provided.
// Priority: existing local_path -> stream_url -> download_url (with 401/403/410 refresh via FileFetcher) -> FileFetcher.
func (b *Bridge) openFileStream(ctx context.Context, groupID, messageID string, ref FileRef) (rc io.ReadCloser, resolvedName string, err error) {
	name := strings.TrimSpace(ref.Name)
	src := b.lookupFileSource(ref)

	// 1. Pre-existing local file (zero extra copy).
	if src.LocalPath != "" {
		if _, statErr := os.Stat(src.LocalPath); statErr == nil {
			f, openErr := os.Open(src.LocalPath)
			if openErr != nil {
				return nil, name, openErr
			}
			if name == "" {
				name = filepath.Base(src.LocalPath)
			}
			return f, name, nil
		}
	}

	// 2. Adapter-local one-time HTTP stream URL (zero temp file for private SDKs).
	if src.StreamURL != "" {
		body, serr := b.openHTTPStream(ctx, src.StreamURL, mergeHeaders(src.DownloadHeaders, src.StreamHeaders))
		if serr != nil {
			return nil, name, serr
		}
		return body, name, nil
	}

	// 3. Upfront remote download URL with optional auth headers (zero temp file).
	fetcher, hasFetcher := b.Adapter.(FileFetcher)
	if src.DownloadURL != "" {
		body, derr := b.openHTTPStream(ctx, src.DownloadURL, src.DownloadHeaders)
		if derr == nil {
			return body, name, nil
		}
		var httpErr *httpStatusError
		if !(hasFetcher && errors.As(derr, &httpErr) && (httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden || httpErr.StatusCode == http.StatusGone)) {
			return nil, name, derr
		}
	}

	// 4. Lazy resolution via Adapter FileFetcher (supports stream_url, download_url, or local_path).
	if hasFetcher {
		res, ferr := fetcher.FetchFile(ctx, FetchFileRequest{
			ReqID:     fmt.Sprintf("ff-%d", b.actSeq.Add(1)),
			GroupID:   groupID,
			MessageID: messageID,
			FileRef:   ref,
		})
		if ferr != nil {
			return nil, name, ferr
		}
		if strings.TrimSpace(res.Error) != "" {
			return nil, name, errors.New(res.Error)
		}
		if name == "" && strings.TrimSpace(res.Name) != "" {
			name = strings.TrimSpace(res.Name)
		}
		if stURL := strings.TrimSpace(res.StreamURL); stURL != "" {
			body, serr := b.openHTTPStream(ctx, stURL, mergeHeaders(res.DownloadHeaders, res.StreamHeaders))
			if serr != nil {
				return nil, name, serr
			}
			return body, name, nil
		}
		if dlURL := strings.TrimSpace(res.DownloadURL); dlURL != "" {
			body, derr := b.openHTTPStream(ctx, dlURL, res.DownloadHeaders)
			if derr != nil {
				return nil, name, derr
			}
			return body, name, nil
		}
		if lp := strings.TrimSpace(res.LocalPath); lp != "" {
			f, openErr := os.Open(lp)
			if openErr != nil {
				return nil, name, openErr
			}
			if name == "" {
				name = filepath.Base(lp)
			}
			return &cleanupReadCloser{
				ReadCloser: f,
				path:       lp,
				cleanup:    res.Cleanup,
			}, name, nil
		}
		return nil, name, fmt.Errorf("adapter returned empty download_url/stream_url/local_path for %s", ref.Name)
	}

	return nil, name, fmt.Errorf("未找到可下载的文件句柄 (%s)，请确认 Adapter 实现 fetch_file 或提供 download_url/stream_url", ref.Name)
}

func (b *Bridge) executeUploadFilesAction(ctx context.Context, msg InboundMessage, act BridgeAction) {
	uploadCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	release, err := b.acquireUploadSlot(uploadCtx)
	if err != nil {
		b.reportUploadComplete(ctx, map[string]interface{}{
			"action_id":           act.ActionID,
			"channel":             msg.Channel,
			"group_id":            msg.GroupID,
			"thread_id":           msg.ThreadID,
			"reply_to_message_id": msg.MessageID,
			"sender_id":           act.SenderID,
			"error":               "等待上传槽位超时：" + err.Error(),
			"incident_summary":    act.IncidentSummary,
			"follow_up":           act.FollowUp,
		})
		return
	}
	defer release()

	specs := make([]uploadFileSpec, 0, len(act.FileRefs))
	for _, ref := range act.FileRefs {
		r := ref
		specs = append(specs, uploadFileSpec{
			Name:      strings.TrimSpace(r.Name),
			RefID:     r.RefID,
			IMFileKey: r.IMFileKey,
			Open: func(openCtx context.Context) (io.ReadCloser, string, error) {
				return b.openFileStream(openCtx, msg.GroupID, r.MessageID, r)
			},
		})
	}

	var archiveIDs []string
	var uploadedFiles []map[string]string
	senderID := strings.TrimSpace(act.SenderID)
	if senderID == "" {
		senderID = msg.SenderID
	}

	isAppend := strings.EqualFold(strings.TrimSpace(act.Mode), "append") && strings.TrimSpace(act.TargetArchiveID) != ""
	reportMode := strings.TrimSpace(act.Mode)
	if isAppend {
		reportMode = "append"
	}
	if isAppend {
		arcID, hashes, uerr := b.uploadFilesStreaming(uploadCtx, uploadOptions{
			Channel:         msg.Channel,
			GroupID:         msg.GroupID,
			GroupName:       msg.GroupName,
			ChatType:        msg.ChatType,
			TargetArchiveID: strings.TrimSpace(act.TargetArchiveID),
			ArchiveName:     strings.TrimSpace(act.ArchiveName),
			ThreadID:        msg.ThreadID,
			ReplyToMsgID:    msg.MessageID,
			SenderID:        senderID,
			Tags:            act.Tags,
			Remark:          act.Remark,
			SoftwareVersion: act.SoftwareVersion,
			Files:           specs,
		})
		if uerr != nil {
			b.reportUploadComplete(ctx, map[string]interface{}{
				"action_id":           act.ActionID,
				"channel":             msg.Channel,
				"group_id":            msg.GroupID,
				"group_name":          msg.GroupName,
				"chat_type":           msg.ChatType,
				"mode":                reportMode,
				"thread_id":           msg.ThreadID,
				"reply_to_message_id": msg.MessageID,
				"sender_id":           senderID,
				"error":               fmt.Sprintf("追加上传失败：%v", uerr),
				"incident_summary":    act.IncidentSummary,
				"follow_up":           act.FollowUp,
			})
			return
		}
		archiveIDs = append(archiveIDs, arcID)
		for i, sp := range specs {
			sha := ""
			if i < len(hashes) {
				sha = hashes[i]
			}
			uploadedFiles = append(uploadedFiles, map[string]string{
				"ref_id":      sp.RefID,
				"im_file_key": sp.IMFileKey,
				"name":        sp.Name,
				"sha256":      sha,
				"archive_id":  arcID,
			})
		}
	} else if act.MergeArchives && len(specs) > 1 {
		arcID, hashes, uerr := b.uploadFilesStreaming(uploadCtx, uploadOptions{
			Channel:         msg.Channel,
			GroupID:         msg.GroupID,
			GroupName:       msg.GroupName,
			ChatType:        msg.ChatType,
			ArchiveName:     strings.TrimSpace(act.ArchiveName),
			ThreadID:        msg.ThreadID,
			ReplyToMsgID:    msg.MessageID,
			SenderID:        senderID,
			Tags:            act.Tags,
			Remark:          act.Remark,
			SoftwareVersion: act.SoftwareVersion,
			Files:           specs,
		})
		if uerr != nil {
			b.reportUploadComplete(ctx, map[string]interface{}{
				"action_id":           act.ActionID,
				"channel":             msg.Channel,
				"group_id":            msg.GroupID,
				"group_name":          msg.GroupName,
				"chat_type":           msg.ChatType,
				"mode":                reportMode,
				"thread_id":           msg.ThreadID,
				"reply_to_message_id": msg.MessageID,
				"sender_id":           senderID,
				"error":               fmt.Sprintf("合并上传失败：%v", uerr),
				"incident_summary":    act.IncidentSummary,
				"follow_up":           act.FollowUp,
			})
			return
		}
		archiveIDs = append(archiveIDs, arcID)
		for i, sp := range specs {
			sha := ""
			if i < len(hashes) {
				sha = hashes[i]
			}
			uploadedFiles = append(uploadedFiles, map[string]string{
				"ref_id":      sp.RefID,
				"im_file_key": sp.IMFileKey,
				"name":        sp.Name,
				"sha256":      sha,
				"archive_id":  arcID,
			})
		}
	} else {
		for i, sp := range specs {
			var tags []string
			if len(specs) == 1 {
				tags = act.Tags
			} else if i < len(act.Tags) {
				tags = []string{act.Tags[i]}
			} else if len(act.Tags) == 1 && len(specs) > 1 {
				tags = []string{fmt.Sprintf("%s-%d", act.Tags[0], i+1)}
			}
			arcName := ""
			if len(specs) == 1 {
				arcName = strings.TrimSpace(act.ArchiveName)
			}
			arcID, hashes, uerr := b.uploadFilesStreaming(uploadCtx, uploadOptions{
				Channel:         msg.Channel,
				GroupID:         msg.GroupID,
				GroupName:       msg.GroupName,
				ChatType:        msg.ChatType,
				ArchiveName:     arcName,
				ThreadID:        msg.ThreadID,
				ReplyToMsgID:    msg.MessageID,
				SenderID:        senderID,
				Tags:            tags,
				Remark:          act.Remark,
				SoftwareVersion: act.SoftwareVersion,
				Files:           []uploadFileSpec{sp},
			})
			if uerr != nil {
				b.reportUploadComplete(ctx, map[string]interface{}{
					"action_id":           act.ActionID,
					"channel":             msg.Channel,
					"group_id":            msg.GroupID,
					"group_name":          msg.GroupName,
					"chat_type":           msg.ChatType,
					"mode":                reportMode,
					"thread_id":           msg.ThreadID,
					"reply_to_message_id": msg.MessageID,
					"sender_id":           senderID,
					"error":               fmt.Sprintf("上传 %s 失败：%v", sp.Name, uerr),
					"incident_summary":    act.IncidentSummary,
					"follow_up":           act.FollowUp,
				})
				return
			}
			archiveIDs = append(archiveIDs, arcID)
			sha := ""
			if len(hashes) > 0 {
				sha = hashes[0]
			}
			uploadedFiles = append(uploadedFiles, map[string]string{
				"ref_id":      sp.RefID,
				"im_file_key": sp.IMFileKey,
				"name":        sp.Name,
				"sha256":      sha,
				"archive_id":  arcID,
			})
		}
	}

	if len(act.ImageRefs) > 0 && len(archiveIDs) > 0 {
		for _, aid := range archiveIDs {
			if merr := b.uploadChatMedia(uploadCtx, aid, msg, senderID, act.ImageRefs, act.ImageVisionSummaries); merr != nil {
				fmt.Fprintf(os.Stderr, "[chat-bridge] attach chat media archive=%s warning: %v\n", aid, merr)
			}
		}
	}

	b.reportUploadComplete(ctx, map[string]interface{}{
		"action_id":           act.ActionID,
		"channel":             msg.Channel,
		"group_id":            msg.GroupID,
		"group_name":          msg.GroupName,
		"chat_type":           msg.ChatType,
		"mode":                reportMode,
		"thread_id":           msg.ThreadID,
		"reply_to_message_id": msg.MessageID,
		"sender_id":           senderID,
		"archive_ids":         archiveIDs,
		"uploaded_files":      uploadedFiles,
		"incident_summary":    act.IncidentSummary,
		"follow_up":           act.FollowUp,
	})
}

func (b *Bridge) reportUploadComplete(ctx context.Context, payload map[string]interface{}) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	reportCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reportCtx, http.MethodPost, b.ManagerURL+"/api/chat/v1/uploads/complete", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	resp, err := b.httpClient.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] upload complete callback failed: %v\n", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		fmt.Fprintf(os.Stderr, "[chat-bridge] upload complete HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func (b *Bridge) uploadAttachment(ctx context.Context, senderID, name, localPath string) (string, error) {
	arcID, _, err := b.uploadFilesStreaming(ctx, uploadOptions{
		Channel:  b.Channel,
		SenderID: senderID,
		Files: []uploadFileSpec{{
			Name:      name,
			LocalPath: localPath,
		}},
	})
	return arcID, err
}

// uploadFilesStreaming streams single or multiple files through io.Pipe with constant memory usage
// and computes SHA256 digests on-the-fly.
func (b *Bridge) uploadFilesStreaming(ctx context.Context, opts uploadOptions) (string, []string, error) {
	if len(opts.Files) == 0 {
		return "", nil, errors.New("no files to upload")
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	hashes := make([]string, len(opts.Files))
	fieldName := "file"
	if len(opts.Files) > 1 {
		fieldName = "files"
	}

	writeErrCh := make(chan error, 1)
	go func() {
		defer func() {
			// Ensure pw is always closed even on panic.
			if r := recover(); r != nil {
				_ = pw.CloseWithError(fmt.Errorf("upload writer panic: %v", r))
			}
		}()
		if err := mw.WriteField("sender_id", opts.SenderID); err != nil {
			_ = pw.CloseWithError(err)
			writeErrCh <- err
			return
		}
		if len(opts.Tags) > 0 {
			_ = mw.WriteField("tags", strings.Join(opts.Tags, ","))
		}
		if strings.TrimSpace(opts.Remark) != "" {
			_ = mw.WriteField("remark", strings.TrimSpace(opts.Remark))
		}
		if strings.TrimSpace(opts.SoftwareVersion) != "" {
			_ = mw.WriteField("software_version", strings.TrimSpace(opts.SoftwareVersion))
		}
		if strings.TrimSpace(opts.ArchiveName) != "" {
			_ = mw.WriteField("archive_name", strings.TrimSpace(opts.ArchiveName))
		}
		if strings.TrimSpace(opts.GroupName) != "" {
			_ = mw.WriteField("group_name", strings.TrimSpace(opts.GroupName))
		}
		if strings.TrimSpace(opts.ChatType) != "" {
			_ = mw.WriteField("chat_type", strings.TrimSpace(opts.ChatType))
		}
		for i, sp := range opts.Files {
			var (
				rc         io.ReadCloser
				openedName string
				err        error
			)
			if sp.Open != nil {
				rc, openedName, err = sp.Open(ctx)
			} else {
				rc, err = os.Open(sp.LocalPath)
			}
			if err != nil {
				_ = pw.CloseWithError(err)
				writeErrCh <- err
				return
			}
			fname := strings.TrimSpace(sp.Name)
			if fname == "" {
				fname = strings.TrimSpace(openedName)
			}
			if fname == "" && strings.TrimSpace(sp.LocalPath) != "" {
				fname = filepath.Base(sp.LocalPath)
			}
			if fname == "" {
				fname = "chat_upload.tar.gz"
			}
			opts.Files[i].Name = fname
			part, err := mw.CreateFormFile(fieldName, fname)
			if err != nil {
				_ = rc.Close()
				_ = pw.CloseWithError(err)
				writeErrCh <- err
				return
			}
			h := sha256.New()
			_, copyErr := io.Copy(part, io.TeeReader(rc, h))
			closeErr := rc.Close()
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
				writeErrCh <- copyErr
				return
			}
			if closeErr != nil {
				_ = pw.CloseWithError(closeErr)
				writeErrCh <- closeErr
				return
			}
			hashes[i] = hex.EncodeToString(h.Sum(nil))
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			writeErrCh <- err
			return
		}
		_ = pw.Close()
		writeErrCh <- nil
	}()

	uploadURL := b.ManagerURL + "/api/chat/v1/archives/upload"
	if targetID := strings.TrimSpace(opts.TargetArchiveID); targetID != "" {
		uploadURL = b.ManagerURL + "/api/chat/v1/archives/" + url.PathEscape(targetID) + "/append"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, pr)
	if err != nil {
		_ = pr.CloseWithError(err)
		<-writeErrCh
		return "", nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("X-Chat-Sender-ID", opts.SenderID)
	if strings.TrimSpace(opts.Channel) != "" {
		req.Header.Set("X-Chat-Channel", opts.Channel)
	}
	if strings.TrimSpace(opts.GroupID) != "" {
		req.Header.Set("X-Chat-Group-ID", opts.GroupID)
	}
	if strings.TrimSpace(opts.GroupName) != "" {
		req.Header.Set("X-Chat-Group-Name", url.QueryEscape(strings.TrimSpace(opts.GroupName)))
	}
	if strings.TrimSpace(opts.ChatType) != "" {
		req.Header.Set("X-Chat-Type", strings.TrimSpace(opts.ChatType))
	}
	if strings.TrimSpace(opts.ThreadID) != "" {
		req.Header.Set("X-Chat-Thread-ID", opts.ThreadID)
	}
	if strings.TrimSpace(opts.ReplyToMsgID) != "" {
		req.Header.Set("X-Chat-Reply-To", opts.ReplyToMsgID)
	}
	if len(opts.Files) == 1 && strings.TrimSpace(opts.Files[0].IMFileKey) != "" {
		req.Header.Set("X-Chat-File-Key", opts.Files[0].IMFileKey)
	}

	resp, doErr := b.uploadClient.Do(req)
	wErr := <-writeErrCh
	if doErr != nil {
		return "", nil, doErr
	}
	defer resp.Body.Close()
	if wErr != nil {
		return "", nil, wErr
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var arc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &arc); err != nil || arc.ID == "" {
		return "", nil, fmt.Errorf("unexpected upload response: %s", strings.TrimSpace(string(body)))
	}
	return arc.ID, hashes, nil
}

func (b *Bridge) sendAck(ctx context.Context, channel, groupID, threadID, botMsgID, bindingID, jobID, draftID, owner string) {
	raw, _ := json.Marshal(map[string]string{
		"channel":        channel,
		"group_id":       groupID,
		"thread_id":      threadID,
		"bot_message_id": botMsgID,
		"binding_id":     bindingID,
		"job_id":         jobID,
		"draft_id":       draftID,
		"owner":          owner,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ManagerURL+"/api/chat/v1/ack", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func (b *Bridge) consumeOutboundLoop(ctx context.Context) {
	delay := b.reconnectDelay
	if delay <= 0 {
		delay = 3 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.consumeOutboundOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] outbound stream error: %v; reconnecting in %s\n", err, delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (b *Bridge) consumeOutboundOnce(ctx context.Context) error {
	after := b.getLastSeq()
	q := url.Values{}
	q.Set("after_seq", strconv.FormatUint(after, 10))
	if b.Channel != "" {
		q.Set("channel", b.Channel)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ManagerURL+"/api/chat/v1/outbound/stream?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("Last-Event-ID", strconv.FormatUint(after, 10))

	resp, err := b.sseClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 32*1024), 4<<20)
	var curID string
	var curEvent string
	var curData strings.Builder
	flushEvent := func() error {
		raw := strings.TrimSpace(curData.String())
		curData.Reset()
		idStr := strings.TrimSpace(curID)
		curID = ""
		evName := strings.TrimSpace(curEvent)
		curEvent = ""
		if raw == "" {
			return nil
		}
		if strings.EqualFold(evName, "bridge_rpc") {
			go b.handleBridgeRPC(ctx, raw)
			return nil
		}
		var ev struct {
			Seq              uint64             `json:"seq"`
			Channel          string             `json:"channel"`
			GroupID          string             `json:"group_id"`
			ThreadID         string             `json:"thread_id"`
			ReplyToMessageID string             `json:"reply_to_message_id"`
			MentionUserIDs   []string           `json:"mention_user_ids"`
			JobID            string             `json:"job_id"`
			BindingID        string             `json:"binding_id"`
			DraftID          string             `json:"draft_id"`
			Owner            string             `json:"owner"`
			Status           string             `json:"status"`
			Title            string             `json:"title"`
			Text             string             `json:"text"`
			WebURL           string             `json:"web_url"`
			Artifacts        []OutboundArtifact `json:"artifacts"`
			BridgeActions    []BridgeAction     `json:"bridge_actions"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return nil
		}
		seq := ev.Seq
		if seq == 0 && idStr != "" {
			seq, _ = strconv.ParseUint(idStr, 10, 64)
		}
		if strings.TrimSpace(ev.Text) != "" {
			outMsg := OutboundMessage{
				DeliveryID:       fmt.Sprintf("ev-%d-%d", seq, b.delSeq.Add(1)),
				Channel:          ev.Channel,
				GroupID:          ev.GroupID,
				ThreadID:         ev.ThreadID,
				ReplyToMessageID: ev.ReplyToMessageID,
				MentionUserIDs:   ev.MentionUserIDs,
				JobID:            ev.JobID,
				BindingID:        ev.BindingID,
				DraftID:          ev.DraftID,
				Status:           ev.Status,
				Title:            ev.Title,
				Text:             ev.Text,
				WebURL:           ev.WebURL,
			}
			var botMsgID string
			var sendErr error
			backoffs := []time.Duration{0, 150 * time.Millisecond, 300 * time.Millisecond}
			for attempt, wait := range backoffs {
				if wait > 0 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(wait):
					}
				}
				botMsgID, sendErr = b.Adapter.Send(ctx, outMsg)
				if sendErr == nil || errors.Is(sendErr, errAdapterClosed) {
					break
				}
				if attempt < len(backoffs)-1 {
					outMsg.DeliveryID = fmt.Sprintf("ev-%d-%d", seq, b.delSeq.Add(1))
				}
			}
			if sendErr != nil {
				fmt.Fprintf(os.Stderr, "[chat-bridge] outbound send seq=%d failed: %v\n", seq, sendErr)
				return sendErr
			}
			if botMsgID != "" && (ev.BindingID != "" || ev.JobID != "" || ev.DraftID != "") {
				b.sendAck(ctx, ev.Channel, ev.GroupID, ev.ThreadID, botMsgID, ev.BindingID, ev.JobID, ev.DraftID, ev.Owner)
			}
		}
		if len(ev.Artifacts) > 0 {
			b.deliverOutboundArtifacts(ctx, outboundDeliveryMeta{
				Seq:              seq,
				Channel:          ev.Channel,
				GroupID:          ev.GroupID,
				ThreadID:         ev.ThreadID,
				ReplyToMessageID: ev.ReplyToMessageID,
				MentionUserIDs:   ev.MentionUserIDs,
				JobID:            ev.JobID,
				BindingID:        ev.BindingID,
				DraftID:          ev.DraftID,
				Owner:            ev.Owner,
				Title:            ev.Title,
				Artifacts:        ev.Artifacts,
			})
		}
		if len(ev.BridgeActions) > 0 {
			sender := strings.TrimSpace(ev.Owner)
			if sender == "" && len(ev.MentionUserIDs) > 0 {
				sender = ev.MentionUserIDs[0]
			}
			go b.executeBridgeActions(ctx, InboundMessage{
				Channel:   ev.Channel,
				GroupID:   ev.GroupID,
				ThreadID:  ev.ThreadID,
				MessageID: ev.ReplyToMessageID,
				SenderID:  sender,
			}, ev.BridgeActions)
		}
		if seq > 0 {
			b.saveLastSeq(seq)
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			curID = strings.TrimPrefix(line, "id:")
		} else if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimPrefix(line, "event:")
		} else if strings.HasPrefix(line, "data:") {
			if curData.Len() > 0 {
				curData.WriteByte('\n')
			}
			curData.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := flushEvent(); err != nil {
		return err
	}
	return scanner.Err()
}

func (b *Bridge) handleBridgeRPC(ctx context.Context, rawJSON string) {
	var req struct {
		RPCID         string `json:"rpc_id"`
		Channel       string `json:"channel"`
		GroupID       string `json:"group_id"`
		Method        string `json:"method"`
		MessageID     string `json:"message_id"`
		WindowMinutes int    `json:"window_minutes"`
		Limit         int    `json:"limit"`
		Keyword       string `json:"keyword"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &req); err != nil || strings.TrimSpace(req.RPCID) == "" {
		return
	}
	ch := strings.TrimSpace(req.Channel)
	if ch == "" {
		ch = b.Channel
	}
	reply := map[string]interface{}{
		"rpc_id":   req.RPCID,
		"channel":  ch,
		"group_id": req.GroupID,
	}

	rpcCtx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()

	switch strings.ToLower(strings.TrimSpace(req.Method)) {
	case "fetch_message":
		var quoted *QuotedMessage
		if b.contextCache != nil {
			quoted = b.contextCache.ResolveQuote(ch, req.GroupID, req.MessageID, 2)
		}
		if quoted == nil {
			if fetcher, ok := b.Adapter.(MessageFetcher); ok {
				q, err := fetcher.FetchMessage(rpcCtx, req.GroupID, req.MessageID)
				if err != nil {
					reply["error"] = err.Error()
					b.postBridgeRPCReply(ctx, reply)
					return
				}
				if q != nil {
					b.rememberLocalFiles(q.FileRefs)
					quoted = stripLocalPathFromQuote(q)
				}
			}
		}
		reply["quoted_message"] = quoted

	case "fetch_history":
		var msgs []ContextMessage
		var files []FileRef
		if b.contextCache != nil {
			msgs, files = b.contextCache.Snapshot(ch, req.GroupID, "", "", req.WindowMinutes, req.Limit, 40)
		}
		if len(msgs) == 0 {
			if fetcher, ok := b.Adapter.(HistoryFetcher); ok {
				fMsgs, fFiles, err := fetcher.FetchHistory(rpcCtx, req.GroupID, req.WindowMinutes, req.Limit)
				if err != nil {
					reply["error"] = err.Error()
					b.postBridgeRPCReply(ctx, reply)
					return
				}
				for _, m := range fMsgs {
					b.rememberLocalFiles(m.FileRefs)
					if b.contextCache != nil {
						b.contextCache.Record(InboundMessage{
							Channel:          ch,
							GroupID:          req.GroupID,
							MessageID:        m.MessageID,
							ReplyToMessageID: m.ReplyToMessageID,
							SenderID:         m.SenderID,
							SenderName:       m.SenderName,
							Text:             m.Text,
							Timestamp:        m.Timestamp,
							FileRefs:         m.FileRefs,
							IsContextOnly:    true,
						})
					}
					m.FileRefs = stripLocalPathFromRefs(m.FileRefs)
					msgs = append(msgs, m)
				}
				b.rememberLocalFiles(fFiles)
				files = stripLocalPathFromRefs(fFiles)
			}
		}
		reply["messages"] = msgs
		reply["files"] = files

	case "list_files":
		var files []FileRef
		if b.contextCache != nil {
			_, files = b.contextCache.Snapshot(ch, req.GroupID, "", "", req.WindowMinutes, 60, 40)
		}
		if len(files) == 0 {
			if fetcher, ok := b.Adapter.(HistoryFetcher); ok {
				_, fFiles, err := fetcher.FetchHistory(rpcCtx, req.GroupID, req.WindowMinutes, 60)
				if err == nil {
					b.rememberLocalFiles(fFiles)
					files = stripLocalPathFromRefs(fFiles)
				}
			}
		}
		reply["files"] = files

	default:
		reply["error"] = "unsupported bridge rpc method: " + req.Method
	}

	b.postBridgeRPCReply(ctx, reply)
}

func (b *Bridge) postBridgeRPCReply(ctx context.Context, payload map[string]interface{}) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	postCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(postCtx, http.MethodPost, b.ManagerURL+"/api/chat/v1/rpc/reply", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	resp, err := b.httpClient.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] rpc reply failed: %v\n", err)
		return
	}
	_ = resp.Body.Close()
}

const (
	maxInlineImages     = 3
	maxInlineImageBytes = 2 << 20 // 2 MB
)

func isImageFileRef(r FileRef) bool {
	if strings.EqualFold(strings.TrimSpace(r.Kind), "image") {
		return true
	}
	lowMime := strings.ToLower(strings.TrimSpace(r.MimeType))
	if strings.HasPrefix(lowMime, "image/") {
		return true
	}
	lowName := strings.ToLower(strings.TrimSpace(r.Name))
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp"} {
		if strings.HasSuffix(lowName, ext) {
			return true
		}
	}
	return false
}

func inferImageMime(r FileRef) string {
	if m := strings.TrimSpace(r.MimeType); strings.HasPrefix(strings.ToLower(m), "image/") {
		return m
	}
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(r.Name))) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	default:
		return "image/png"
	}
}

func (b *Bridge) prepareInboundImages(ctx context.Context, msg InboundMessage) []ImageAttachment {
	out := make([]ImageAttachment, 0, len(msg.Images)+maxInlineImages)
	seen := make(map[string]struct{})
	for _, img := range msg.Images {
		out = append(out, img)
		if img.RefID != "" {
			seen[img.RefID] = struct{}{}
		}
	}

	var candidates []FileRef
	candidates = append(candidates, msg.FileRefs...)
	if msg.QuotedMessage != nil {
		candidates = append(candidates, msg.QuotedMessage.FileRefs...)
	}

	inlineCount := len(out)
	for _, r := range candidates {
		if inlineCount >= maxInlineImages {
			break
		}
		if !isImageFileRef(r) {
			continue
		}
		if r.RefID != "" {
			if _, dup := seen[r.RefID]; dup {
				continue
			}
		}
		if r.Size > maxInlineImageBytes {
			continue
		}
		fCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		rc, _, serr := b.openFileStream(fCtx, msg.GroupID, r.MessageID, r)
		if serr != nil {
			cancel()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxInlineImageBytes+1))
		_ = rc.Close()
		cancel()
		if err != nil || len(data) == 0 || len(data) > maxInlineImageBytes {
			continue
		}
		out = append(out, ImageAttachment{
			RefID:      r.RefID,
			MessageID:  r.MessageID,
			Name:       r.Name,
			MimeType:   inferImageMime(r),
			Base64Data: base64.StdEncoding.EncodeToString(data),
		})
		if r.RefID != "" {
			seen[r.RefID] = struct{}{}
		}
		inlineCount++
	}
	return out
}
