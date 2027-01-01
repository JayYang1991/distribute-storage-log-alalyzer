package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

const (
	defaultArchiveAppendWait = 90 * time.Second
	maxGroupArchiveNameRunes = 80
	maxUserUploadTagRunes    = 64
)

var (
	explicitTagLabelRe = regexp.MustCompile(`(?i)(?:^|[\s,，;；])(?:标签|tag)\s*[:：=]\s*([^\s,，;；#]+)`)
	explicitHashTagRe  = regexp.MustCompile(`(?:^|[\s,，;；])#([^\s,，;；#]+)`)
)

// formatGroupArchiveBaseName builds a UTF-8 safe `<group_name>_<group_id>` identifier
// preserving Chinese/Unicode letters and digits. Falls back to `group_<group_id>`.
func formatGroupArchiveBaseName(groupName, groupID string) string {
	gid := sanitizeUnicodeToken(groupID, 32)
	if gid == "" {
		gid = fmt.Sprintf("%d", time.Now().Unix()%1000000)
	}
	gname := sanitizeUnicodeToken(groupName, 44)
	if gname == "" {
		return "group_" + gid
	}
	// Avoid duplicating group_id suffix if group_name already ends with it.
	if strings.HasSuffix(gname, "_"+gid) || gname == gid {
		return truncateRunesPlain(gname, maxGroupArchiveNameRunes)
	}
	return truncateRunesPlain(gname+"_"+gid, maxGroupArchiveNameRunes)
}

func sanitizeUnicodeToken(raw string, maxRunes int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	lastUnderscore := false
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(r)
			lastUnderscore = (r == '_')
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteRune('_')
			lastUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_-")
	if maxRunes > 0 {
		out = truncateRunesPlain(out, maxRunes)
		out = strings.Trim(out, "_-")
	}
	return out
}

func truncateRunesPlain(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	rs := []rune(s)
	return string(rs[:maxRunes])
}

func (s *Server) ensureUniqueUnicodeTag(base string) string {
	clean := sanitizeUnicodeToken(base, maxUserUploadTagRunes)
	if clean == "" {
		return s.ensureUniqueChatTag(base)
	}
	if dup, _ := s.findDuplicateTag([]string{clean}, ""); dup == "" {
		return clean
	}
	for i := 0; i < 5; i++ {
		candidate := fmt.Sprintf("%s-%04d", truncateRunesPlain(clean, maxUserUploadTagRunes-5), (time.Now().UnixNano()+int64(i*97))%10000)
		if dup, _ := s.findDuplicateTag([]string{candidate}, ""); dup == "" {
			return candidate
		}
	}
	return fmt.Sprintf("grp-%d", time.Now().UnixNano()%1000000000)
}

func formatGroupArchiveFilename(baseName, sampleFile string, merge bool) string {
	base := strings.TrimSpace(baseName)
	if base == "" {
		base = "group_archive"
	}
	if merge {
		return base + ".tar.gz"
	}
	lower := strings.ToLower(strings.TrimSpace(sampleFile))
	for _, ext := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst", ".tgz", ".tbz2", ".txz", ".zip", ".tar", ".gz", ".bz2", ".xz", ".7z", ".rar"} {
		if strings.HasSuffix(lower, ext) {
			return base + ext
		}
	}
	return base + ".tar.gz"
}

// extractExplicitUploadTag parses explicit inline tag syntax like `标签:xxx`, `tag:xxx`, or `#xxx`.
func extractExplicitUploadTag(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if m := explicitTagLabelRe.FindStringSubmatch(text); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	if m := explicitHashTagRe.FindStringSubmatch(text); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// validateUserUploadTag validates a user-supplied direct-chat upload tag.
func validateUserUploadTag(raw string) (string, string) {
	tag := strings.TrimSpace(raw)
	tag = strings.TrimPrefix(tag, "#")
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "", "标签不能为空，请直接回复一个简短标签名（例如 `prod-node03-1229` 或 `客户A故障`）。"
	}
	if strings.ContainsAny(tag, ",，;；\r\n\t") {
		return "", "标签不能包含逗号、分号或换行符，请重新输入单个标签。"
	}
	if utf8.RuneCountInString(tag) > maxUserUploadTagRunes {
		return "", fmt.Sprintf("标签长度不能超过 %d 个字符，请缩短后重试。", maxUserUploadTagRunes)
	}
	return tag, ""
}

func decodeChatGroupName(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v := strings.TrimSpace(r.FormValue("group_name")); v != "" {
		return v
	}
	if raw := strings.TrimSpace(r.Header.Get("X-Chat-Group-Name")); raw != "" {
		if decoded, err := url.QueryUnescape(raw); err == nil && strings.TrimSpace(decoded) != "" {
			return strings.TrimSpace(decoded)
		}
		return raw
	}
	return ""
}

func decodeChatType(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v := strings.TrimSpace(r.FormValue("chat_type")); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get("X-Chat-Type"))
}

func isGroupArchiveOverLimit(arc *model.LogArchive, rec *model.ChatGroupArchiveRecord, cfg model.ChatGatewayConfig) bool {
	if arc == nil {
		return true
	}
	if cfg.GroupArchiveMaxSizeGB > 0 {
		maxBytes := int64(cfg.GroupArchiveMaxSizeGB) << 30
		if arc.Size >= maxBytes {
			return true
		}
	}
	if cfg.GroupArchiveMaxAppends > 0 && rec != nil && rec.AppendCount >= cfg.GroupArchiveMaxAppends {
		return true
	}
	return false
}

// resolveActiveGroupArchive looks up the active single-append archive for (channel, groupID).
// If the archive was deleted, is missing, or exceeds configured rotation thresholds, it clears
// the stale binding so the next upload creates a fresh archive cleanly.
func (s *Server) resolveActiveGroupArchive(channel, groupID string, cfg model.ChatGatewayConfig) (*model.ChatGroupArchiveRecord, *model.LogArchive) {
	if s.store == nil || strings.TrimSpace(groupID) == "" {
		return nil, nil
	}
	ch := firstNonEmpty(strings.TrimSpace(channel), "internal")
	rec, err := s.store.GetChatGroupArchive(ch, groupID)
	if err != nil || rec == nil || strings.TrimSpace(rec.ArchiveID) == "" {
		return nil, nil
	}
	arc, aErr := s.store.GetArchive(rec.ArchiveID)
	if aErr != nil || arc == nil || arc.Status == "error" || arc.Status == "deleted" {
		_ = s.store.DeleteChatGroupArchive(ch, groupID)
		return nil, nil
	}
	if isGroupArchiveOverLimit(arc, rec, cfg) {
		_ = s.store.DeleteChatGroupArchive(ch, groupID)
		return nil, nil
	}
	return rec, arc
}

func (s *Server) recordGroupArchiveBinding(channel, groupID, groupName string, arc *model.LogArchive, appended bool) {
	if s.store == nil || arc == nil || strings.TrimSpace(groupID) == "" || strings.TrimSpace(arc.ID) == "" {
		return
	}
	ch := firstNonEmpty(strings.TrimSpace(channel), "internal")
	existing, _ := s.store.GetChatGroupArchive(ch, groupID)
	rec := &model.ChatGroupArchiveRecord{
		Channel:         ch,
		GroupID:         strings.TrimSpace(groupID),
		GroupName:       strings.TrimSpace(groupName),
		ArchiveID:       arc.ID,
		ArchiveFilename: arc.Filename,
		Owner:           arc.Username,
		CreatedAt:       time.Now().UTC(),
	}
	if len(arc.Tags) > 0 {
		rec.ArchiveTag = arc.Tags[0]
	}
	if existing != nil && existing.ArchiveID == arc.ID {
		rec.CreatedAt = existing.CreatedAt
		rec.AppendCount = existing.AppendCount
		if rec.GroupName == "" {
			rec.GroupName = existing.GroupName
		}
		if rec.ArchiveTag == "" {
			rec.ArchiveTag = existing.ArchiveTag
		}
		if appended {
			rec.AppendCount++
		}
	} else if appended {
		rec.AppendCount = 1
	}
	_ = s.store.SaveChatGroupArchive(rec)
}

func (s *Server) acquireArchiveAppendLock(archiveID string) func() {
	s.archiveAppendMu.Lock()
	if s.archiveSerialLocks == nil {
		s.archiveSerialLocks = make(map[string]*sync.Mutex)
	}
	mu := s.archiveSerialLocks[archiveID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.archiveSerialLocks[archiveID] = mu
	}
	s.archiveAppendMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func (s *Server) notifyArchiveReady(archiveID string) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return
	}
	s.archiveAppendMu.Lock()
	ch := s.archiveAppendWaiters[archiveID]
	if ch != nil {
		delete(s.archiveAppendWaiters, archiveID)
		close(ch)
	}
	s.archiveAppendMu.Unlock()
}

func (s *Server) registerArchiveWaiter(archiveID string) <-chan struct{} {
	s.archiveAppendMu.Lock()
	defer s.archiveAppendMu.Unlock()
	if s.archiveAppendWaiters == nil {
		s.archiveAppendWaiters = make(map[string]chan struct{})
	}
	ch := s.archiveAppendWaiters[archiveID]
	if ch == nil {
		ch = make(chan struct{})
		s.archiveAppendWaiters[archiveID] = ch
	}
	return ch
}

func isArchiveBusy(arc *model.LogArchive) bool {
	if arc == nil {
		return false
	}
	return arc.Status == "extracting" || arc.Status == "merging" || arc.RepackStatus == "running"
}

func (s *Server) waitForArchiveAppendable(ctx context.Context, archiveID string, maxWait time.Duration) (*model.LogArchive, error) {
	if maxWait <= 0 {
		maxWait = defaultArchiveAppendWait
	}
	deadline := time.Now().Add(maxWait)
	for {
		arc, err := s.store.GetArchive(archiveID)
		if err != nil || arc == nil {
			return nil, fmt.Errorf("归档 %s 不存在或已被删除", archiveID)
		}
		if !isArchiveBusy(arc) {
			return arc, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("等待归档 %s 空闲超时（当前状态：%s）", archiveID, arc.Status)
		}
		ch := s.registerArchiveWaiter(archiveID)
		// Re-check after registering waiter to avoid missing a concurrent notifyArchiveReady.
		arc, err = s.store.GetArchive(archiveID)
		if err != nil || arc == nil {
			return nil, fmt.Errorf("归档 %s 不存在或已被删除", archiveID)
		}
		if !isArchiveBusy(arc) {
			return arc, nil
		}
		poll := remaining
		if poll > 2*time.Second {
			poll = 2 * time.Second
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-ch:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func isPlainLogFilename(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range []string{".log", ".txt", ".out", ".json", ".csv", ".err", ".trace", ".syslog"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// wrapPlainLogsAsTarGz bundles plain log files into a single temporary .tar.gz archive
// and returns an updated slice of *multipart.FileHeader ready for Worker append.
func wrapPlainLogsAsTarGz(headers []*multipart.FileHeader) ([]*multipart.FileHeader, func(), error) {
	cleanup := func() {}
	needWrap := false
	for _, fh := range headers {
		if isPlainLogFilename(fh.Filename) {
			needWrap = true
			break
		}
	}
	if !needWrap {
		return headers, cleanup, nil
	}

	var archives []*multipart.FileHeader
	var plain []*multipart.FileHeader
	for _, fh := range headers {
		if isPlainLogFilename(fh.Filename) {
			plain = append(plain, fh)
		} else {
			archives = append(archives, fh)
		}
	}

	tmpDir, err := os.MkdirTemp("", "chat-append-wrap-*")
	if err != nil {
		return nil, cleanup, err
	}
	cleanup = func() { _ = os.RemoveAll(tmpDir) }

	tarGzPath := filepath.Join(tmpDir, fmt.Sprintf("im_logs_%d.tar.gz", time.Now().UnixNano()))
	outFile, err := os.Create(tarGzPath)
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}
	gzw := gzip.NewWriter(outFile)
	tw := tar.NewWriter(gzw)

	for i, fh := range plain {
		rc, oErr := fh.Open()
		if oErr != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = outFile.Close()
			cleanup()
			return nil, func() {}, oErr
		}
		data, rErr := io.ReadAll(rc)
		_ = rc.Close()
		if rErr != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = outFile.Close()
			cleanup()
			return nil, func() {}, rErr
		}
		entryName := model.NormalizeFilename(filepath.Base(fh.Filename))
		if entryName == "" {
			entryName = fmt.Sprintf("log_%d.log", i+1)
		}
		hdr := &tar.Header{
			Name:    entryName,
			Mode:    0644,
			Size:    int64(len(data)),
			ModTime: time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = outFile.Close()
			cleanup()
			return nil, func() {}, err
		}
		if _, err := tw.Write(data); err != nil {
			_ = tw.Close()
			_ = gzw.Close()
			_ = outFile.Close()
			cleanup()
			return nil, func() {}, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		_ = outFile.Close()
		cleanup()
		return nil, func() {}, err
	}
	if err := gzw.Close(); err != nil {
		_ = outFile.Close()
		cleanup()
		return nil, func() {}, err
	}
	if err := outFile.Close(); err != nil {
		cleanup()
		return nil, func() {}, err
	}

	raw, err := os.ReadFile(tarGzPath)
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("files", filepath.Base(tarGzPath))
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}
	if _, err := part.Write(raw); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	if err := mw.Close(); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	req, err := http.NewRequest(http.MethodPost, "/", &body)
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if err := req.ParseMultipartForm(32 << 20); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	wrappedCleanup := func() {
		if req.MultipartForm != nil {
			_ = req.MultipartForm.RemoveAll()
		}
		cleanup()
	}
	wrappedHeaders := req.MultipartForm.File["files"]
	return append(archives, wrappedHeaders...), wrappedCleanup, nil
}

func (s *Server) handleChatArchiveSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/chat/v1/archives/")
	if rest == "upload" {
		s.handleChatArchiveUpload(w, r)
		return
	}
	if strings.HasSuffix(rest, "/append") {
		archiveID := strings.TrimSpace(strings.TrimSuffix(rest, "/append"))
		if archiveID == "" || strings.Contains(archiveID, "/") {
			writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "invalid archive id"})
			return
		}
		s.handleChatArchiveAppend(w, r, archiveID)
		return
	}
	if strings.HasSuffix(rest, "/media") {
		archiveID := strings.TrimSpace(strings.TrimSuffix(rest, "/media"))
		if archiveID == "" || strings.Contains(archiveID, "/") {
			writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "invalid archive id"})
			return
		}
		s.handleChatArchiveMedia(w, r, archiveID)
		return
	}
	writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "unknown chat archive endpoint"})
}

func (s *Server) handleChatArchiveAppend(w http.ResponseWriter, r *http.Request, archiveID string) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_multipart", "error": fmt.Sprintf("追加文件解析失败: %v", err)})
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
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "访客模式无权追加日志包"})
		return
	}
	if !u.HasPermission(model.PermArchiveUpload) {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "缺少上传日志权限 (archive:upload)"})
		return
	}

	var uploadedHeaders []*multipart.FileHeader
	if r.MultipartForm != nil {
		if headers, ok := r.MultipartForm.File["files"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		} else if headers, ok := r.MultipartForm.File["file"]; ok && len(headers) > 0 {
			uploadedHeaders = headers
		}
	}
	if len(uploadedHeaders) == 0 {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "missing_file", "error": "请选择需要追加的日志文件或压缩包"})
		return
	}

	var totalAddedSize int64
	for _, fh := range uploadedHeaders {
		totalAddedSize += fh.Size
	}
	if err := s.store.CheckUserQuota(u.Username, totalAddedSize); err != nil {
		writeAgentJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "quota_exceeded", "error": err.Error()})
		return
	}

	ch := firstNonEmpty(strings.TrimSpace(r.Header.Get("X-Chat-Channel")), "internal")
	groupID := strings.TrimSpace(r.Header.Get("X-Chat-Group-ID"))
	groupName := decodeChatGroupName(r)
	chatType := decodeChatType(r)
	isDirect := model.IsDirectChatTarget(chatType, groupID)

	// Allow any group member with PermArchiveUpload to append to that group's active bound archive;
	// otherwise enforce normal archive access checks.
	isGroupBound := false
	if !isDirect && groupID != "" && s.store != nil {
		if rec, _ := s.store.GetChatGroupArchive(ch, groupID); rec != nil && rec.ArchiveID == archiveID {
			isGroupBound = true
		}
	}
	if !isGroupBound && !s.canUserAccessArchive(u, archiveID) {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": fmt.Sprintf("无权追加到归档 %s", archiveID)})
		return
	}

	// Serialize concurrent appends targeting the same archiveID and wait for extracting/merging/repacking to finish.
	unlock := s.acquireArchiveAppendLock(archiveID)
	defer unlock()

	archive, waitErr := s.waitForArchiveAppendable(r.Context(), archiveID, defaultArchiveAppendWait)
	if waitErr != nil {
		status := http.StatusConflict
		if strings.Contains(waitErr.Error(), "不存在") {
			status = http.StatusNotFound
		}
		writeAgentJSON(w, status, map[string]string{"code": "archive_busy", "error": waitErr.Error()})
		return
	}

	var targetNode *model.Node
	if archive.StorageNodeID != "" && archive.StorageNodeID != "manager_primary" {
		if n, nErr := s.store.GetNode(archive.StorageNodeID); nErr == nil && n != nil && n.Status == "online" {
			targetNode = n
		} else if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 {
			targetNode = &model.Node{
				ID:   archive.StorageNodeID,
				Name: archive.StorageNodeName,
				IP:   archive.StorageNodeIP,
				Port: archive.StorageNodePort,
			}
		}
	}
	if targetNode == nil {
		s.recordSystemLog("WARN", "archive", "manager", fmt.Sprintf("IM 归档追加失败（节点离线）: archive=%s node=%s", archive.ID, archive.StorageNodeID), "")
		writeAgentJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "worker_unavailable", "error": "原归档所在业务节点当前离线或不可达，无法追加合并"})
		return
	}

	forwardHeaders, cleanupWrap, wrapErr := wrapPlainLogsAsTarGz(uploadedHeaders)
	if wrapErr != nil {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "wrap_failed", "error": fmt.Sprintf("打包纯文本日志失败: %v", wrapErr)})
		return
	}
	defer cleanupWrap()

	prevStatus := archive.Status
	archive.Status = "merging"
	archive.ErrorMsg = ""
	archive.ExtractStartTime = time.Now()
	if err := s.store.SaveArchive(archive); err != nil {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "store_error", "error": fmt.Sprintf("更新归档状态失败: %v", err)})
		return
	}

	rulesList, _ := s.store.ListRules()
	noiseRules, _ := s.store.GetAINoiseRules()
	if err := s.forwardAppendToWorker(targetNode, forwardHeaders, archive, u.Username, rulesList, noiseRules); err != nil {
		archive.Status = prevStatus
		archive.ErrorMsg = err.Error()
		_ = s.store.SaveArchive(archive)
		s.notifyArchiveReady(archive.ID)
		writeAgentJSON(w, http.StatusBadGateway, map[string]string{"code": "worker_append_failed", "error": err.Error()})
		return
	}

	if !isDirect && groupID != "" && s.effectiveChatGatewayConfig().ShouldAppendGroupArchive(groupID) {
		s.recordGroupArchiveBinding(ch, groupID, groupName, archive, true)
	}
	if s.store != nil {
		_ = s.store.SaveChatFileUpload(&model.ChatFileUploadRecord{
			Channel:          ch,
			GroupID:          groupID,
			ThreadID:         strings.TrimSpace(r.Header.Get("X-Chat-Thread-ID")),
			ReplyToMessageID: strings.TrimSpace(r.Header.Get("X-Chat-Reply-To")),
			Owner:            u.Username,
			IMFileKey:        strings.TrimSpace(r.Header.Get("X-Chat-File-Key")),
			SHA256:           strings.TrimSpace(r.Header.Get("X-Chat-File-SHA256")),
			Filename:         model.NormalizeFilename(uploadedHeaders[0].Filename),
			ArchiveID:        archive.ID,
			CreatedAt:        time.Now().UTC(),
		})
	}
	s.RecordAuditLog(r, u, "archive", "append", archive.ID, archive.Filename,
		fmt.Sprintf("通过 IM 网关向归档包 %s 追加合并 %d 个文件", archive.Filename, len(uploadedHeaders)),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(archive)
}

func (s *Server) handleChatArchiveRotate(u *model.User, req model.ChatInboundRequest) model.ChatInboundResponse {
	if req.IsDirectChat() {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "help",
			ReplyText:      "私聊上传本就不会绑定固定群归档；每次发送附件时指定新标签即可创建独立归档。",
			MentionUserIDs: []string{req.SenderID},
		}
	}
	if u.Role == "guest" || !u.HasPermission(model.PermArchiveUpload) {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "forbidden",
			ReplyText:      "当前账号缺少归档管理权限 (archive:upload)，无法轮换群归档包。",
			MentionUserIDs: []string{req.SenderID},
		}
	}
	ch := firstNonEmpty(strings.TrimSpace(req.Channel), "internal")
	prev, _ := s.store.GetChatGroupArchive(ch, req.GroupID)
	_ = s.store.DeleteChatGroupArchive(ch, req.GroupID)
	newBase := formatGroupArchiveBaseName(req.GroupName, req.GroupID)
	msg := fmt.Sprintf("🔄 已重置本群的归档包绑定。\n下次在本群上传附件时将创建全新归档包（默认命名：`%s`），之后继续单包追加。", newBase)
	if prev != nil && prev.ArchiveID != "" {
		msg = fmt.Sprintf("🔄 已解除与旧归档 `%s`（%s）的追加绑定。\n下次在本群上传附件时将创建全新归档包（默认命名：`%s`），旧归档仍保留可随时查阅。", prev.ArchiveID, firstNonEmpty(prev.ArchiveFilename, prev.ArchiveTag, prev.ArchiveID), newBase)
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "archive_rotated",
		ReplyText:      msg,
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) promptDirectChatUploadTag(u *model.User, req model.ChatInboundRequest, refs []model.ChatFileRef, merge bool, remark, softwareVersion, incidentSummary string, followUp *model.ChatBridgeUploadFollowUp, prefixNote, customPrompt string) model.ChatInboundResponse {
	cfg := s.effectiveChatGatewayConfig()
	ttlMin := cfg.DraftTTLMinutes
	if ttlMin <= 0 {
		ttlMin = 15
	}
	draft := &model.ChatPendingDraft{
		ID:              diagnosis.ID("cdraft-"),
		Channel:         req.Channel,
		GroupID:         req.GroupID,
		GroupName:       req.GroupName,
		ChatType:        firstNonEmpty(req.ChatType, "direct"),
		ThreadID:        req.ThreadID,
		Owner:           u.Username,
		Kind:            "require_upload_tag",
		MessageID:       req.MessageID,
		FileRefs:        refs,
		MergeArchives:   merge,
		Remark:          strings.TrimSpace(remark),
		IncidentSummary: strings.TrimSpace(incidentSummary),
		SoftwareVersion: strings.TrimSpace(softwareVersion),
		FollowUp:        followUp,
		CreatedAt:       time.Now().UTC(),
		ExpiresAt:       time.Now().UTC().Add(time.Duration(ttlMin) * time.Minute),
	}
	_ = s.store.SaveChatDraft(draft)

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   req.Channel,
		GroupID:   req.GroupID,
		ThreadID:  req.ThreadID,
		DraftID:   draft.ID,
		Owner:     u.Username,
		CreatedAt: time.Now().UTC(),
	})

	var names []string
	for _, r := range refs {
		names = append(names, r.Name)
	}
	lines := []string{}
	if prefixNote != "" {
		lines = append(lines, prefixNote, "")
	}
	if strings.TrimSpace(customPrompt) != "" {
		lines = append(lines, customPrompt)
	} else {
		lines = append(lines, fmt.Sprintf("🏷️ 已识别到 %d 个待上传文件：%s", len(refs), strings.Join(names, "、")))
		lines = append(lines, "私聊上传不会自动生成标签，请直接回复一个**归档标签**（例如：`prod-node03-1229` 或 `客户A故障`），或回复“取消”。")
		lines = append(lines, "💡 提示：下次也可随消息一起写 `标签:你的标签`、`tag:xxx` 或 `#xxx` 一步完成上传。")
	}

	return model.ChatInboundResponse{
		OK:             true,
		Action:         "require_upload_tag",
		ReplyText:      strings.Join(lines, "\n"),
		DraftID:        draft.ID,
		BindingID:      bindingID,
		MentionUserIDs: []string{req.SenderID},
	}
}
