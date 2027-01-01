package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

const (
	chatMediaMinAutoBytes = 10 << 10 // 10 KiB: skip tiny icons/emojis
	chatMediaContextWin   = 30 * time.Minute
)

func isSelectableChatImageRef(r model.ChatFileRef) bool {
	name := strings.ToLower(strings.TrimSpace(r.Name))
	mime := strings.ToLower(strings.TrimSpace(r.MimeType))
	// Reject GIF explicitly (animated stickers/noise).
	if mime == "image/gif" || strings.HasSuffix(name, ".gif") {
		return false
	}
	isImg := strings.EqualFold(strings.TrimSpace(r.Kind), "image") ||
		strings.HasPrefix(mime, "image/") ||
		classifyChatFileKind(r.Name, r.MimeType) == "image"
	if !isImg {
		return false
	}
	if r.Size > 0 && r.Size < chatMediaMinAutoBytes {
		return false
	}
	if r.Size > model.MaxChatMediaBytes {
		return false
	}
	return true
}

func chatImageDedupKey(r model.ChatFileRef) string {
	if id := strings.TrimSpace(r.RefID); id != "" {
		return "ref:" + id
	}
	if k := strings.TrimSpace(r.IMFileKey); k != "" {
		return "key:" + k
	}
	if m := strings.TrimSpace(r.MessageID); m != "" {
		return "msg:" + m + ":" + strings.ToLower(strings.TrimSpace(r.Name))
	}
	return ""
}

// selectChatImageRefs gathers eligible group chat screenshots from the current
// message, quoted message(s), and recent context window (<= 30 min) to persist
// into the archive's _chat_context/images/ directory.
func selectChatImageRefs(req model.ChatInboundRequest, now time.Time) []model.ChatFileRef {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-chatMediaContextWin)
	seen := make(map[string]struct{})
	out := make([]model.ChatFileRef, 0, model.MaxChatMediaPerRequest)

	add := func(r model.ChatFileRef, source, msgID, senderID, senderName, ctxText string, msgTS time.Time) {
		if len(out) >= model.MaxChatMediaPerRequest {
			return
		}
		if !isSelectableChatImageRef(r) {
			return
		}
		if source == "recent_window" {
			ts := r.Timestamp
			if ts.IsZero() {
				ts = msgTS
			}
			if !ts.IsZero() && ts.Before(cutoff) {
				return
			}
		}
		if r.MessageID == "" {
			r.MessageID = msgID
		}
		if r.SenderID == "" {
			r.SenderID = senderID
		}
		if r.SenderName == "" {
			r.SenderName = senderName
		}
		if r.Timestamp.IsZero() && !msgTS.IsZero() {
			r.Timestamp = msgTS
		}
		if strings.TrimSpace(r.Snippet) == "" && strings.TrimSpace(ctxText) != "" {
			r.Snippet = truncateChatText(strings.TrimSpace(ctxText), 500)
		}
		r.Source = source
		r.Kind = "image"
		if key := chatImageDedupKey(r); key != "" {
			if _, dup := seen[key]; dup {
				return
			}
			seen[key] = struct{}{}
		}
		out = append(out, r)
	}

	// 1. Current message images.
	for _, r := range req.FileRefs {
		add(r, "same_message", req.MessageID, req.SenderID, req.SenderName, req.Text, now)
	}
	// 2. Quoted message (and nested parent quote) images.
	for q := req.QuotedMessage; q != nil; q = q.ParentQuote {
		for _, r := range q.FileRefs {
			add(r, "quoted", q.MessageID, q.SenderID, q.SenderName, q.Text, q.Timestamp)
		}
	}
	// 3. Recent context window messages & candidate files.
	for _, m := range req.RecentMessages {
		for _, r := range m.FileRefs {
			add(r, "recent_window", m.MessageID, m.SenderID, m.SenderName, m.Text, m.Timestamp)
		}
	}
	for _, r := range req.CandidateFiles {
		add(r, "recent_window", r.MessageID, r.SenderID, r.SenderName, r.Snippet, r.Timestamp)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Server) handleChatArchiveMedia(w http.ResponseWriter, r *http.Request, archiveID string) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	maxMem := int64(model.MaxChatMediaBytes*model.MaxChatMediaPerRequest + (2 << 20))
	if err := r.ParseMultipartForm(maxMem); err != nil {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_multipart", "error": fmt.Sprintf("群聊图片解析失败: %v", err)})
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	senderID := strings.TrimSpace(r.Header.Get("X-Chat-Sender-ID"))
	if senderID == "" {
		senderID = strings.TrimSpace(r.FormValue("sender_id"))
	}
	u, err := s.resolveChatUser(senderID)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	if u.Role == "guest" {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "访客模式无权上传群聊图片"})
		return
	}
	if !u.HasPermission(model.PermArchiveUpload) {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "缺少上传日志权限 (archive:upload)"})
		return
	}

	ch := firstNonEmpty(strings.TrimSpace(r.Header.Get("X-Chat-Channel")), "internal")
	groupID := strings.TrimSpace(r.Header.Get("X-Chat-Group-ID"))
	chatType := decodeChatType(r)
	isDirect := model.IsDirectChatTarget(chatType, groupID)

	isGroupBound := false
	if !isDirect && groupID != "" && s.store != nil {
		if rec, _ := s.store.GetChatGroupArchive(ch, groupID); rec != nil && rec.ArchiveID == archiveID {
			isGroupBound = true
		}
	}
	if !isGroupBound && !s.canUserAccessArchive(u, archiveID) {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": fmt.Sprintf("无权向归档 %s 上传群聊图片", archiveID)})
		return
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": fmt.Sprintf("归档 %s 不存在", archiveID)})
		return
	}

	var headers []*multipart.FileHeader
	if r.MultipartForm != nil {
		if hs, ok := r.MultipartForm.File["files"]; ok && len(hs) > 0 {
			headers = hs
		} else if hs, ok := r.MultipartForm.File["file"]; ok && len(hs) > 0 {
			headers = hs
		}
	}
	if len(headers) == 0 {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "missing_file", "error": "未提供群聊图片文件"})
		return
	}
	if len(headers) > model.MaxChatMediaPerRequest {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "too_many_files", "error": fmt.Sprintf("单次最多上传 %d 张图片", model.MaxChatMediaPerRequest)})
		return
	}

	var metas []model.ChatMediaMetaInput
	metaRaw := strings.TrimSpace(r.FormValue("meta"))
	if metaRaw != "" {
		if err := json.Unmarshal([]byte(metaRaw), &metas); err != nil {
			writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_meta", "error": fmt.Sprintf("meta JSON 无效: %v", err)})
			return
		}
	}

	incoming := make([]worker.IncomingChatMedia, 0, len(headers))
	for i, fh := range headers {
		f, oErr := fh.Open()
		if oErr != nil {
			writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "read_failed", "error": oErr.Error()})
			return
		}
		data, rErr := io.ReadAll(io.LimitReader(f, model.MaxChatMediaBytes+1))
		_ = f.Close()
		if rErr != nil {
			writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "read_failed", "error": rErr.Error()})
			return
		}
		var meta model.ChatMediaMetaInput
		if i < len(metas) {
			meta = metas[i]
		}
		if strings.TrimSpace(meta.OriginalName) == "" {
			meta.OriginalName = fh.Filename
		}
		incoming = append(incoming, worker.IncomingChatMedia{Data: data, Meta: meta})
	}

	var result *model.ChatMediaUploadResult
	if archive.StorageNodeID != "" && archive.StorageNodeID != "manager_primary" && (archive.StorageNodeIP != "" || archive.StorageNodePort > 0) {
		var targetNode *model.Node
		if n, nErr := s.store.GetNode(archive.StorageNodeID); nErr == nil && n != nil {
			targetNode = n
		} else if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 {
			targetNode = &model.Node{
				ID:   archive.StorageNodeID,
				Name: archive.StorageNodeName,
				IP:   archive.StorageNodeIP,
				Port: archive.StorageNodePort,
			}
		}
		if targetNode == nil {
			writeAgentJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "worker_unavailable", "error": "原归档所在节点不可达"})
			return
		}
		result, err = s.forwardChatMediaToWorker(targetNode, archive, incoming)
		if err != nil {
			log.Printf("[ChatGateway] forward chat media failed archive=%s node=%s err=%v", archive.ID, targetNode.ID, err)
			writeAgentJSON(w, http.StatusBadGateway, map[string]string{"code": "worker_media_failed", "error": err.Error()})
			return
		}
	} else {
		extractDir := strings.TrimSpace(archive.ExtractPath)
		if extractDir == "" && s.cfg != nil && archive.Username != "" {
			extractDir = filepath.Join(s.cfg.DataDir, "users", archive.Username, "extracted", archive.ID)
		}
		result, err = worker.PersistChatMediaToDir(extractDir, archive.ID, incoming)
		if err != nil {
			writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "persist_media_failed", "error": err.Error()})
			return
		}
	}

	s.RecordAuditLog(r, u, "archive", "chat_media", archive.ID, archive.Filename,
		fmt.Sprintf("通过 IM 网关向归档 %s 写入群聊图片 added=%d dedup=%d rejected=%d", archive.ID, result.Added, result.Deduplicated, len(result.Rejected)),
		"success", "", 0)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Server) forwardChatMediaToWorker(node *model.Node, archive *model.LogArchive, incoming []worker.IncomingChatMedia) (*model.ChatMediaUploadResult, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("archive_id", archive.ID)
	_ = mw.WriteField("username", archive.Username)
	if strings.TrimSpace(archive.ExtractPath) != "" {
		_ = mw.WriteField("extract_path", archive.ExtractPath)
	}
	metas := make([]model.ChatMediaMetaInput, len(incoming))
	for i, it := range incoming {
		metas[i] = it.Meta
	}
	metaJSON, _ := json.Marshal(metas)
	_ = mw.WriteField("meta", string(metaJSON))

	for i, it := range incoming {
		fname := strings.TrimSpace(it.Meta.OriginalName)
		if fname == "" {
			fname = fmt.Sprintf("image_%d.png", i+1)
		}
		part, err := mw.CreateFormFile("files", fname)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(it.Data); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	targetURL := fmt.Sprintf("http://%s:%d/api/worker/storage/chat-media", node.IP, node.Port)
	if _, err := url.Parse(targetURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, targetURL, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if s.cfg != nil && s.cfg.ClusterToken != "" {
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("worker chat-media returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var out model.ChatMediaUploadResult
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return nil, fmt.Errorf("decode worker chat-media response: %w", err)
	}
	return &out, nil
}
