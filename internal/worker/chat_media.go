package worker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	maxChatMediaContextRunes = 500
	maxChatMediaVisionRunes  = 2000
)

var chatMediaLocks sync.Map // map[string]*sync.Mutex

func getChatMediaLock(key string) *sync.Mutex {
	v, _ := chatMediaLocks.LoadOrStore(key, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// IncomingChatMedia holds raw bytes and optional metadata for one image to persist.
type IncomingChatMedia struct {
	Data []byte
	Meta model.ChatMediaMetaInput
}

type detectedImageFormat struct {
	mime string
	ext  string
}

func detectAllowedChatImage(data []byte) (detectedImageFormat, bool) {
	if len(data) < 12 {
		return detectedImageFormat{}, false
	}
	// Reject GIF explicitly (often animated stickers/noise).
	if bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")) {
		return detectedImageFormat{}, false
	}
	// PNG: 89 50 4E 47 0D 0A 1A 0A
	if bytes.HasPrefix(data, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return detectedImageFormat{mime: "image/png", ext: ".png"}, true
	}
	// JPEG: FF D8 FF
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return detectedImageFormat{mime: "image/jpeg", ext: ".jpg"}, true
	}
	// WebP: RIFF....WEBP
	if bytes.HasPrefix(data[0:4], []byte("RIFF")) && bytes.HasPrefix(data[8:12], []byte("WEBP")) {
		return detectedImageFormat{mime: "image/webp", ext: ".webp"}, true
	}
	// BMP: BM
	if data[0] == 'B' && data[1] == 'M' {
		return detectedImageFormat{mime: "image/bmp", ext: ".bmp"}, true
	}
	return detectedImageFormat{}, false
}

func truncateRunesChatMedia(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" || maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func loadChatMediaManifest(path, archiveID string) model.ChatMediaManifest {
	m := model.ChatMediaManifest{
		Version:   model.ChatMediaSchemaVersion,
		ArchiveID: archiveID,
		Items:     []model.ChatMediaItem{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	var parsed model.ChatMediaManifest
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return m
	}
	if parsed.Version <= 0 {
		parsed.Version = model.ChatMediaSchemaVersion
	}
	if parsed.ArchiveID == "" {
		parsed.ArchiveID = archiveID
	}
	if parsed.Items == nil {
		parsed.Items = []model.ChatMediaItem{}
	}
	return parsed
}

func writeChatMediaManifestAtomic(path string, manifest model.ChatMediaManifest) error {
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, raw, 0644); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// PersistChatMediaToDir validates, deduplicates, writes images with 0644 permissions
// under extractDir/_chat_context/images/ (dirs 0755 for sandbox uid 65534), and
// atomically updates _chat_context/media_manifest.json without re-extracting or rescanning.
func PersistChatMediaToDir(extractDir, archiveID string, incoming []IncomingChatMedia) (*model.ChatMediaUploadResult, error) {
	if strings.TrimSpace(extractDir) == "" {
		return nil, fmt.Errorf("extract_dir is empty")
	}
	if strings.TrimSpace(archiveID) == "" {
		return nil, fmt.Errorf("archive_id is empty")
	}
	if len(incoming) > model.MaxChatMediaPerRequest {
		return nil, fmt.Errorf("too many images in one request (max %d)", model.MaxChatMediaPerRequest)
	}

	cleanExtract := filepath.Clean(extractDir)
	lock := getChatMediaLock(cleanExtract + "|" + archiveID)
	lock.Lock()
	defer lock.Unlock()

	ctxDir := filepath.Join(cleanExtract, model.ChatContextDir)
	imgDir := filepath.Join(ctxDir, model.ChatMediaImagesSubdir)
	manifestPath := filepath.Join(ctxDir, model.ChatMediaManifestName)
	if !model.IsSafeSubpath(cleanExtract, ctxDir) || !model.IsSafeSubpath(cleanExtract, imgDir) || !model.IsSafeSubpath(cleanExtract, manifestPath) {
		return nil, fmt.Errorf("unsafe chat media path")
	}

	manifest := loadChatMediaManifest(manifestPath, archiveID)
	bySHA := make(map[string]int, len(manifest.Items))
	for idx, it := range manifest.Items {
		if it.SHA256 != "" {
			bySHA[strings.ToLower(it.SHA256)] = idx
		}
	}

	if err := os.MkdirAll(imgDir, 0755); err != nil {
		return nil, fmt.Errorf("create chat media dir failed: %w", err)
	}
	// Ensure directory modes remain traversable for sandbox nobody (uid=65534) even under strict umask.
	_ = os.Chmod(ctxDir, 0755)
	_ = os.Chmod(imgDir, 0755)

	res := &model.ChatMediaUploadResult{
		OK:    true,
		Items: make([]model.ChatMediaItem, 0, len(incoming)),
	}
	manifestDirty := false
	nextSeq := len(manifest.Items) + 1
	now := time.Now().UTC()

	for i, entry := range incoming {
		label := strings.TrimSpace(entry.Meta.OriginalName)
		if label == "" {
			label = fmt.Sprintf("image_%d", i+1)
		}
		if len(entry.Data) == 0 {
			res.Rejected = append(res.Rejected, fmt.Sprintf("%s: empty payload", label))
			continue
		}
		if len(entry.Data) > model.MaxChatMediaBytes {
			res.Rejected = append(res.Rejected, fmt.Sprintf("%s: exceeds %d bytes", label, model.MaxChatMediaBytes))
			continue
		}
		fmtInfo, ok := detectAllowedChatImage(entry.Data)
		if !ok {
			res.Rejected = append(res.Rejected, fmt.Sprintf("%s: unsupported or invalid image format (only PNG/JPEG/WebP/BMP allowed)", label))
			continue
		}
		sum := sha256.Sum256(entry.Data)
		shaHex := hex.EncodeToString(sum[:])
		if existingIdx, dup := bySHA[shaHex]; dup {
			updated := false
			if vs := truncateRunesChatMedia(entry.Meta.VisionSummary, maxChatMediaVisionRunes); vs != "" && manifest.Items[existingIdx].VisionSummary == "" {
				manifest.Items[existingIdx].VisionSummary = vs
				updated = true
			}
			if ct := truncateRunesChatMedia(entry.Meta.ContextText, maxChatMediaContextRunes); ct != "" && manifest.Items[existingIdx].ContextText == "" {
				manifest.Items[existingIdx].ContextText = ct
				updated = true
			}
			if updated {
				manifestDirty = true
			}
			res.Deduplicated++
			res.Items = append(res.Items, manifest.Items[existingIdx])
			continue
		}

		sentAt := entry.Meta.SentAt
		if sentAt.IsZero() {
			sentAt = now
		} else {
			sentAt = sentAt.UTC()
		}

		seq := nextSeq
		nextSeq++
		filename := fmt.Sprintf("img_%03d_%s%s", seq, sentAt.Format("20060102150405"), fmtInfo.ext)
		dstPath := filepath.Join(imgDir, filename)
		for {
			if _, statErr := os.Stat(dstPath); os.IsNotExist(statErr) {
				break
			}
			seq = nextSeq
			nextSeq++
			filename = fmt.Sprintf("img_%03d_%s%s", seq, sentAt.Format("20060102150405"), fmtInfo.ext)
			dstPath = filepath.Join(imgDir, filename)
		}
		if !model.IsSafeSubpath(imgDir, dstPath) {
			res.Rejected = append(res.Rejected, fmt.Sprintf("%s: unsafe target path", label))
			continue
		}
		if err := os.WriteFile(dstPath, entry.Data, 0644); err != nil {
			return nil, fmt.Errorf("write chat media file failed: %w", err)
		}
		_ = os.Chmod(dstPath, 0644)

		width, height := 0, 0
		if cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(entry.Data)); cfgErr == nil {
			width = cfg.Width
			height = cfg.Height
		}

		source := strings.TrimSpace(entry.Meta.Source)
		switch source {
		case "same_message", "quoted", "recent_window", "appended":
		default:
			source = "appended"
		}

		imageID := fmt.Sprintf("img_%03d", seq)
		// Ensure unique image_id even if manifest had gaps or custom IDs.
		usedID := func(id string) bool {
			for _, it := range manifest.Items {
				if it.ImageID == id {
					return true
				}
			}
			return false
		}
		for usedID(imageID) {
			seq++
			nextSeq = seq + 1
			imageID = fmt.Sprintf("img_%03d", seq)
		}

		item := model.ChatMediaItem{
			ImageID:       imageID,
			RelPath:       model.ChatMediaImagesRelDir + "/" + filename,
			SHA256:        shaHex,
			MimeType:      fmtInfo.mime,
			SizeBytes:     int64(len(entry.Data)),
			Width:         width,
			Height:        height,
			MessageID:     strings.TrimSpace(entry.Meta.MessageID),
			RefID:         strings.TrimSpace(entry.Meta.RefID),
			OriginalName:  filepath.Base(strings.ReplaceAll(strings.TrimSpace(entry.Meta.OriginalName), "\\", "/")),
			SenderID:      strings.TrimSpace(entry.Meta.SenderID),
			SenderName:    strings.TrimSpace(entry.Meta.SenderName),
			SentAt:        sentAt,
			ContextText:   truncateRunesChatMedia(entry.Meta.ContextText, maxChatMediaContextRunes),
			VisionSummary: truncateRunesChatMedia(entry.Meta.VisionSummary, maxChatMediaVisionRunes),
			Source:        source,
		}
		if item.OriginalName == "." || item.OriginalName == "/" {
			item.OriginalName = ""
		}

		manifest.Items = append(manifest.Items, item)
		bySHA[shaHex] = len(manifest.Items) - 1
		manifestDirty = true
		res.Added++
		res.Items = append(res.Items, item)
	}

	if manifestDirty || len(incoming) == 0 {
		manifest.Version = model.ChatMediaSchemaVersion
		manifest.ArchiveID = archiveID
		manifest.UpdatedAt = now
		if err := writeChatMediaManifestAtomic(manifestPath, manifest); err != nil {
			return nil, fmt.Errorf("write chat media manifest failed: %w", err)
		}
	}
	res.Manifest = manifest
	return res, nil
}

// handleStorageChatMedia persists uploaded IM group chat images under
// <extractDir>/_chat_context/images/ and updates _chat_context/media_manifest.json.
func (a *Agent) handleStorageChatMedia(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if !a.isDiskReady() {
		http.Error(w, fmt.Sprintf("存储磁盘 (%s) 尚未就绪，暂不接受写入", a.cfg.DiskDev), http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	maxMem := int64(model.MaxChatMediaBytes*model.MaxChatMediaPerRequest + (2 << 20))
	if err := r.ParseMultipartForm(maxMem); err != nil {
		http.Error(w, fmt.Sprintf("解析群聊图片上传请求失败: %v", err), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	archiveID := strings.TrimSpace(r.FormValue("archive_id"))
	extractPath := strings.TrimSpace(r.FormValue("extract_path"))
	username := strings.TrimSpace(r.FormValue("username"))
	if archiveID == "" {
		http.Error(w, "缺少必要参数 archive_id", http.StatusBadRequest)
		return
	}
	if strings.ContainsAny(archiveID, "/\\") || strings.Contains(archiveID, "..") {
		http.Error(w, "非法 archive_id", http.StatusBadRequest)
		return
	}

	if extractPath == "" {
		if username == "" || strings.ContainsAny(username, "/\\") || strings.Contains(username, "..") {
			http.Error(w, "缺少必要参数 extract_path 或合法 username", http.StatusBadRequest)
			return
		}
		extractPath = filepath.Join(a.cfg.DataDir, "users", username, "extracted", archiveID)
	}
	safeExtract, err := a.isSafeStoragePath(extractPath, ".")
	if err != nil {
		http.Error(w, "非法存储路径: "+err.Error(), http.StatusForbidden)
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
		http.Error(w, "未提供群聊图片文件", http.StatusBadRequest)
		return
	}
	if len(headers) > model.MaxChatMediaPerRequest {
		http.Error(w, fmt.Sprintf("单次最多上传 %d 张图片", model.MaxChatMediaPerRequest), http.StatusBadRequest)
		return
	}

	var metas []model.ChatMediaMetaInput
	if metaRaw := strings.TrimSpace(r.FormValue("meta")); metaRaw != "" {
		if err := json.Unmarshal([]byte(metaRaw), &metas); err != nil {
			http.Error(w, fmt.Sprintf("解析 meta JSON 失败: %v", err), http.StatusBadRequest)
			return
		}
	}

	incoming := make([]IncomingChatMedia, 0, len(headers))
	for i, fh := range headers {
		f, oErr := fh.Open()
		if oErr != nil {
			http.Error(w, fmt.Sprintf("读取图片 [%s] 失败: %v", fh.Filename, oErr), http.StatusInternalServerError)
			return
		}
		data, rErr := io.ReadAll(io.LimitReader(f, model.MaxChatMediaBytes+1))
		_ = f.Close()
		if rErr != nil {
			http.Error(w, fmt.Sprintf("读取图片 [%s] 内容失败: %v", fh.Filename, rErr), http.StatusInternalServerError)
			return
		}
		var meta model.ChatMediaMetaInput
		if i < len(metas) {
			meta = metas[i]
		}
		if strings.TrimSpace(meta.OriginalName) == "" {
			meta.OriginalName = fh.Filename
		}
		incoming = append(incoming, IncomingChatMedia{
			Data: data,
			Meta: meta,
		})
	}

	result, err := PersistChatMediaToDir(safeExtract, archiveID, incoming)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
