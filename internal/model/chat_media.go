package model

import (
	"path/filepath"
	"strings"
	"time"
)

const (
	// ChatContextDir is the reserved root subdirectory inside an archive extract dir
	// holding persisted IM group chat context assets.
	ChatContextDir = "_chat_context"
	// ChatMediaImagesSubdir holds normalized image files under ChatContextDir.
	ChatMediaImagesSubdir = "images"
	// ChatMediaManifestName is the JSON manifest filename under ChatContextDir.
	ChatMediaManifestName = "media_manifest.json"

	// ChatMediaImagesRelDir is the normalized slash-separated relative path to images.
	ChatMediaImagesRelDir = ChatContextDir + "/" + ChatMediaImagesSubdir
	// ChatMediaManifestRelPath is the normalized slash-separated relative path to the manifest.
	ChatMediaManifestRelPath = ChatContextDir + "/" + ChatMediaManifestName

	// MaxChatMediaBytes is the per-image byte cap enforced on upload (5 MiB).
	MaxChatMediaBytes = 5 << 20
	// MaxChatMediaPerRequest is the maximum number of images accepted per upload request.
	MaxChatMediaPerRequest = 10
	// ChatMediaSchemaVersion is the current manifest schema version.
	ChatMediaSchemaVersion = 1
)

// ChatMediaItem describes a single group chat image persisted inside an archive.
type ChatMediaItem struct {
	ImageID       string    `json:"image_id"`
	RelPath       string    `json:"rel_path"`
	SHA256        string    `json:"sha256"`
	MimeType      string    `json:"mime_type"`
	SizeBytes     int64     `json:"size_bytes"`
	Width         int       `json:"width,omitempty"`
	Height        int       `json:"height,omitempty"`
	MessageID     string    `json:"message_id,omitempty"`
	RefID         string    `json:"ref_id,omitempty"`
	OriginalName  string    `json:"original_name,omitempty"`
	SenderID      string    `json:"sender_id,omitempty"`
	SenderName    string    `json:"sender_name,omitempty"`
	SentAt        time.Time `json:"sent_at,omitempty"`
	ContextText   string    `json:"context_text,omitempty"`
	VisionSummary string    `json:"vision_summary,omitempty"`
	Source        string    `json:"source,omitempty"` // same_message | quoted | recent_window | appended
}

// ChatMediaManifest indexes all group chat images persisted in an archive.
type ChatMediaManifest struct {
	Version   int             `json:"version"`
	ArchiveID string          `json:"archive_id"`
	UpdatedAt time.Time       `json:"updated_at"`
	Items     []ChatMediaItem `json:"items"`
}

// ChatMediaMetaInput supplies optional metadata for an uploaded chat image.
type ChatMediaMetaInput struct {
	RefID         string    `json:"ref_id,omitempty"`
	MessageID     string    `json:"message_id,omitempty"`
	OriginalName  string    `json:"original_name,omitempty"`
	SenderID      string    `json:"sender_id,omitempty"`
	SenderName    string    `json:"sender_name,omitempty"`
	SentAt        time.Time `json:"sent_at,omitempty"`
	ContextText   string    `json:"context_text,omitempty"`
	VisionSummary string    `json:"vision_summary,omitempty"`
	Source        string    `json:"source,omitempty"`
}

// ChatMediaUploadResult summarizes the outcome of persisting chat images into an archive.
type ChatMediaUploadResult struct {
	OK           bool              `json:"ok"`
	Added        int               `json:"added"`
	Deduplicated int               `json:"deduplicated"`
	Rejected     []string          `json:"rejected,omitempty"`
	Items        []ChatMediaItem   `json:"items,omitempty"`
	Manifest     ChatMediaManifest `json:"manifest"`
}

func normalizeChatContextRel(p string) string {
	if p == "" {
		return ""
	}
	s := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	s = filepath.ToSlash(s)
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	return strings.ToLower(s)
}

// IsChatContextMedia reports whether p refers to a binary image stored under
// _chat_context/images/. Text scanners, indexers, and rule engines must skip these
// files while keeping _chat_context/media_manifest.json readable and searchable.
func IsChatContextMedia(p string) bool {
	norm := normalizeChatContextRel(p)
	if norm == "" {
		return false
	}
	prefix := strings.ToLower(ChatMediaImagesRelDir) + "/"
	return strings.HasPrefix(norm, prefix) || strings.Contains(norm, "/"+prefix)
}

// IsChatContextManifest reports whether p refers to _chat_context/media_manifest.json.
func IsChatContextManifest(p string) bool {
	norm := normalizeChatContextRel(p)
	if norm == "" {
		return false
	}
	target := strings.ToLower(ChatMediaManifestRelPath)
	return norm == target || strings.HasSuffix(norm, "/"+target)
}

// IsChatContextPath reports whether p is inside the reserved _chat_context/ namespace.
func IsChatContextPath(p string) bool {
	norm := normalizeChatContextRel(p)
	if norm == "" {
		return false
	}
	dir := strings.ToLower(ChatContextDir)
	return norm == dir || strings.HasPrefix(norm, dir+"/") || strings.Contains(norm, "/"+dir+"/")
}
