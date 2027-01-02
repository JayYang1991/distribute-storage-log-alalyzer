package chatbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// InboundAttachment describes a local file downloaded by an adapter that chat-bridge
// should upload to Manager before forwarding the inbound chat message.
type InboundAttachment struct {
	Name      string `json:"name,omitempty"`
	LocalPath string `json:"local_path,omitempty"`
	ArchiveID string `json:"archive_id,omitempty"`
}

// FileRef describes metadata for an IM file without requiring upfront download.
type FileRef struct {
	RefID           string            `json:"ref_id,omitempty"`
	IMFileKey       string            `json:"im_file_key,omitempty"`
	DownloadURL     string            `json:"download_url,omitempty"`
	DownloadHeaders map[string]string `json:"download_headers,omitempty"`
	StreamURL       string            `json:"stream_url,omitempty"`
	StreamHeaders   map[string]string `json:"stream_headers,omitempty"`
	LocalPath       string            `json:"local_path,omitempty"`
	MessageID       string            `json:"message_id,omitempty"`
	Name            string            `json:"name"`
	Size            int64             `json:"size,omitempty"`
	MimeType        string            `json:"mime_type,omitempty"`
	Kind            string            `json:"kind,omitempty"` // archive | log | image | other
	SenderID        string            `json:"sender_id,omitempty"`
	SenderName      string            `json:"sender_name,omitempty"`
	Timestamp       time.Time         `json:"timestamp,omitempty"`
	SHA256          string            `json:"sha256,omitempty"`
	ArchiveID       string            `json:"archive_id,omitempty"`
	Snippet         string            `json:"snippet,omitempty"`
	Source          string            `json:"source,omitempty"` // current | quoted | recent
}

// QuotedMessage describes a replied-to/quoted message and optional nested parent quote.
type QuotedMessage struct {
	MessageID        string         `json:"message_id"`
	ReplyToMessageID string         `json:"reply_to_message_id,omitempty"`
	SenderID         string         `json:"sender_id,omitempty"`
	SenderName       string         `json:"sender_name,omitempty"`
	Text             string         `json:"text,omitempty"`
	Timestamp        time.Time      `json:"timestamp,omitempty"`
	FileRefs         []FileRef      `json:"file_refs,omitempty"`
	ParentQuote      *QuotedMessage `json:"parent_quote,omitempty"`
}

// ContextMessage represents a buffered group message attached on demand to Manager requests.
type ContextMessage struct {
	MessageID        string    `json:"message_id"`
	ReplyToMessageID string    `json:"reply_to_message_id,omitempty"`
	SenderID         string    `json:"sender_id,omitempty"`
	SenderName       string    `json:"sender_name,omitempty"`
	Role             string    `json:"role,omitempty"`
	Text             string    `json:"text,omitempty"`
	Timestamp        time.Time `json:"timestamp,omitempty"`
	FileRefs         []FileRef `json:"file_refs,omitempty"`
}

// ImageAttachment carries an inline image payload or OCR text for multimodal error extraction.
type ImageAttachment struct {
	RefID      string `json:"ref_id,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	Name       string `json:"name,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	Base64Data string `json:"base64_data,omitempty"`
	OCRText    string `json:"ocr_text,omitempty"`
}

// BridgeUploadFollowUp describes an optional follow-up diagnosis task after async upload finishes.
type BridgeUploadFollowUp struct {
	Kind         string `json:"kind,omitempty"` // squad | solo
	SquadID      string `json:"squad_id,omitempty"`
	AgentID      string `json:"agent_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	WorkflowType string `json:"workflow_type,omitempty"`
}

// BridgeAction is an asynchronous instruction returned by Manager /api/chat/v1/inbound.
type BridgeAction struct {
	Type                 string                `json:"type"` // upload_files
	ActionID             string                `json:"action_id"`
	SenderID             string                `json:"sender_id"`
	Mode                 string                `json:"mode,omitempty"` // create | append
	TargetArchiveID      string                `json:"target_archive_id,omitempty"`
	ArchiveName          string                `json:"archive_name,omitempty"`
	FileRefs             []FileRef             `json:"file_refs"`
	ImageRefs            []FileRef             `json:"image_refs,omitempty"`
	ImageVisionSummaries map[string]string     `json:"image_vision_summaries,omitempty"`
	MergeArchives        bool                  `json:"merge_archives,omitempty"`
	Tags                 []string              `json:"tags,omitempty"`
	Remark               string                `json:"remark,omitempty"`
	SoftwareVersion      string                `json:"software_version,omitempty"`
	IncidentSummary      string                `json:"incident_summary,omitempty"`
	FollowUp             *BridgeUploadFollowUp `json:"follow_up,omitempty"`
}

// FetchFileRequest asks an adapter to resolve an IM file on demand via download_url, stream_url, or local_path.
type FetchFileRequest struct {
	ReqID     string  `json:"req_id"`
	GroupID   string  `json:"group_id"`
	MessageID string  `json:"message_id,omitempty"`
	FileRef   FileRef `json:"file_ref"`
}

// FetchFileResult is returned by an adapter after resolving a file on demand.
type FetchFileResult struct {
	LocalPath       string            `json:"local_path,omitempty"`
	DownloadURL     string            `json:"download_url,omitempty"`
	DownloadHeaders map[string]string `json:"download_headers,omitempty"`
	StreamURL       string            `json:"stream_url,omitempty"`
	StreamHeaders   map[string]string `json:"stream_headers,omitempty"`
	Name            string            `json:"name,omitempty"`
	Size            int64             `json:"size,omitempty"`
	SHA256          string            `json:"sha256,omitempty"`
	Cleanup         bool              `json:"cleanup,omitempty"`
	Error           string            `json:"error,omitempty"`
}

// InboundMessage is the normalized message emitted by any IM adapter.
type InboundMessage struct {
	Channel          string              `json:"channel,omitempty"`
	GroupID          string              `json:"group_id"`
	GroupName        string              `json:"group_name,omitempty"`
	ChatType         string              `json:"chat_type,omitempty"` // group | direct
	ThreadID         string              `json:"thread_id,omitempty"`
	MessageID        string              `json:"message_id"`
	ReplyToMessageID string              `json:"reply_to_message_id,omitempty"`
	SenderID         string              `json:"sender_id"`
	SenderName       string              `json:"sender_name,omitempty"`
	Role             string              `json:"role,omitempty"`
	Text             string              `json:"text"`
	Timestamp        time.Time           `json:"timestamp,omitempty"`
	Mentioned        bool                `json:"mentioned"`
	Attachments      []InboundAttachment `json:"attachments,omitempty"`
	FileRefs         []FileRef           `json:"file_refs,omitempty"`
	QuotedMessage    *QuotedMessage      `json:"quoted_message,omitempty"`
	Images           []ImageAttachment   `json:"images,omitempty"`
	IsContextOnly    bool                `json:"is_context_only,omitempty"`
}

// OutboundMessage is delivered from chat-bridge to an IM adapter.
type OutboundMessage struct {
	DeliveryID       string   `json:"delivery_id"`
	Channel          string   `json:"channel,omitempty"`
	GroupID          string   `json:"group_id"`
	ThreadID         string   `json:"thread_id,omitempty"`
	ReplyToMessageID string   `json:"reply_to_message_id,omitempty"`
	MentionUserIDs   []string `json:"mention_user_ids,omitempty"`
	JobID            string   `json:"job_id,omitempty"`
	BindingID        string   `json:"binding_id,omitempty"`
	DraftID          string   `json:"draft_id,omitempty"`
	Status           string   `json:"status,omitempty"`
	Title            string   `json:"title,omitempty"`
	Text             string   `json:"text"`
	WebURL           string   `json:"web_url,omitempty"`
}

// Adapter abstracts any private internal IM transport (stdio subprocess, declarative ws-json, or console).
type Adapter interface {
	Start(ctx context.Context, onInbound func(InboundMessage)) error
	Send(ctx context.Context, msg OutboundMessage) (botMessageID string, err error)
	Close() error
}

// FileFetcher is an optional adapter capability for lazy on-demand IM file downloads.
type FileFetcher interface {
	FetchFile(ctx context.Context, req FetchFileRequest) (FetchFileResult, error)
}

// MessageFetcher is an optional adapter capability for fetching uncached quoted messages.
type MessageFetcher interface {
	FetchMessage(ctx context.Context, groupID, messageID string) (*QuotedMessage, error)
}

// ErrFileSendUnsupported indicates the IM adapter cannot send native files/images.
var ErrFileSendUnsupported = errors.New("adapter does not support send_file")

// OutboundArtifact describes a downloadable generated file or chat image carried on an SSE outbound event.
type OutboundArtifact struct {
	ArtifactID  string `json:"artifact_id"`
	Filename    string `json:"filename"`
	FileType    string `json:"file_type,omitempty"`
	Description string `json:"description,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	DownloadURL string `json:"download_url"`
	DeliverToIM bool   `json:"deliver_to_im,omitempty"`
	MediaKind   string `json:"media_kind,omitempty"` // "file" | "image"
	GatewayPath string `json:"gateway_path,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// OutboundFile is delivered from chat-bridge to a FileSender-capable IM adapter.
type OutboundFile struct {
	DeliveryID       string `json:"delivery_id"`
	Channel          string `json:"channel,omitempty"`
	GroupID          string `json:"group_id"`
	ThreadID         string `json:"thread_id,omitempty"`
	ReplyToMessageID string `json:"reply_to_message_id,omitempty"`
	MediaKind        string `json:"media_kind,omitempty"` // "file" | "image"
	Filename         string `json:"filename"`
	LocalPath        string `json:"local_path"`
	SizeBytes        int64  `json:"size_bytes,omitempty"`
	Caption          string `json:"caption,omitempty"`
}

// FileSender is an optional adapter capability for native IM file/image delivery.
type FileSender interface {
	SendFile(ctx context.Context, file OutboundFile) (botMessageID string, err error)
}

// HistoryFetcher is an optional adapter capability for backfilling group chat history on demand.
type HistoryFetcher interface {
	FetchHistory(ctx context.Context, groupID string, windowMinutes, limit int) ([]ContextMessage, []FileRef, error)
}

// WSJSONConfig declaratively maps a standard JSON WebSocket protocol without modifying code.
type WSJSONConfig struct {
	WSURL                   string            `json:"ws_url"`
	Headers                 map[string]string `json:"headers,omitempty"`
	InitFrames              []string          `json:"init_frames,omitempty"`
	HeartbeatIntervalSec    int               `json:"heartbeat_interval_sec,omitempty"`
	HeartbeatFrame          string            `json:"heartbeat_frame,omitempty"`
	ReconnectDelaySec       int               `json:"reconnect_delay_sec,omitempty"`
	EventTypePath           string            `json:"event_type_path,omitempty"`
	EventTypeValue          string            `json:"event_type_value,omitempty"`
	GroupIDPath             string            `json:"group_id_path"`
	GroupNamePath           string            `json:"group_name_path,omitempty"`
	ChatTypePath            string            `json:"chat_type_path,omitempty"`
	ThreadIDPath            string            `json:"thread_id_path,omitempty"`
	MessageIDPath           string            `json:"message_id_path"`
	ReplyToPath             string            `json:"reply_to_path,omitempty"`
	QuotedMessageIDPath     string            `json:"quoted_message_id_path,omitempty"`
	SenderIDPath            string            `json:"sender_id_path"`
	SenderNamePath          string            `json:"sender_name_path,omitempty"`
	TextPath                string            `json:"text_path"`
	AttachmentsPath         string            `json:"attachments_path,omitempty"`
	FileDownloadURLTemplate string            `json:"file_download_url_template,omitempty"`
	FileDownloadHeaders     map[string]string `json:"file_download_headers,omitempty"`
	MentionedPath           string            `json:"mentioned_path,omitempty"`
	MentionContains         string            `json:"mention_contains,omitempty"`
	OutboundWSTemplate      string            `json:"outbound_ws_template,omitempty"`
	SendFileFrame           string            `json:"send_file_frame,omitempty"`
	OutboundHTTPURL         string            `json:"outbound_http_url,omitempty"`
	OutboundHTTPHeaders     map[string]string `json:"outbound_http_headers,omitempty"`
	OutboundHTTPTemplate    string            `json:"outbound_http_template,omitempty"`
	ResponseMessageIDPath   string            `json:"response_msg_id_path,omitempty"`
}

// BridgeConfig configures agent-cli chat-bridge.
type BridgeConfig struct {
	ManagerURL    string        `json:"manager_url,omitempty"`
	GatewaySecret string        `json:"gateway_secret,omitempty"`
	Channel       string        `json:"channel,omitempty"`
	StateFile     string        `json:"state_file,omitempty"`
	AdapterMode   string        `json:"adapter_mode,omitempty"` // stdio | ws-json | console
	AdapterCmd    string        `json:"adapter_cmd,omitempty"`
	AdapterArgs   []string      `json:"adapter_args,omitempty"`
	WSJSON        *WSJSONConfig `json:"ws_json,omitempty"`
}

// LoadBridgeConfig reads a JSON bridge config file and expands ${ENV_VAR} references.
func LoadBridgeConfig(path string) (*BridgeConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg BridgeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse bridge config: %w", err)
	}
	cfg.ManagerURL = os.ExpandEnv(strings.TrimSpace(cfg.ManagerURL))
	cfg.GatewaySecret = os.ExpandEnv(strings.TrimSpace(cfg.GatewaySecret))
	cfg.Channel = os.ExpandEnv(strings.TrimSpace(cfg.Channel))
	cfg.StateFile = os.ExpandEnv(strings.TrimSpace(cfg.StateFile))
	cfg.AdapterMode = strings.ToLower(strings.TrimSpace(cfg.AdapterMode))
	cfg.AdapterCmd = os.ExpandEnv(strings.TrimSpace(cfg.AdapterCmd))
	for i := range cfg.AdapterArgs {
		cfg.AdapterArgs[i] = os.ExpandEnv(cfg.AdapterArgs[i])
	}
	if cfg.WSJSON != nil {
		cfg.WSJSON.WSURL = os.ExpandEnv(strings.TrimSpace(cfg.WSJSON.WSURL))
		cfg.WSJSON.HeartbeatFrame = os.ExpandEnv(cfg.WSJSON.HeartbeatFrame)
		cfg.WSJSON.OutboundWSTemplate = os.ExpandEnv(cfg.WSJSON.OutboundWSTemplate)
		cfg.WSJSON.OutboundHTTPURL = os.ExpandEnv(strings.TrimSpace(cfg.WSJSON.OutboundHTTPURL))
		cfg.WSJSON.OutboundHTTPTemplate = os.ExpandEnv(cfg.WSJSON.OutboundHTTPTemplate)
		for k, v := range cfg.WSJSON.Headers {
			cfg.WSJSON.Headers[k] = os.ExpandEnv(v)
		}
		for i := range cfg.WSJSON.InitFrames {
			cfg.WSJSON.InitFrames[i] = os.ExpandEnv(cfg.WSJSON.InitFrames[i])
		}
		for k, v := range cfg.WSJSON.OutboundHTTPHeaders {
			cfg.WSJSON.OutboundHTTPHeaders[k] = os.ExpandEnv(v)
		}
	}
	return &cfg, nil
}

// extractJSONPath resolves a dot-separated field path inside decoded JSON maps.
func extractJSONPath(root interface{}, path string) interface{} {
	path = strings.TrimSpace(path)
	if path == "" || root == nil {
		return nil
	}
	cur := root
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]interface{})
		if !ok {
			return nil
		}
		val, exists := m[part]
		if !exists {
			return nil
		}
		cur = val
	}
	return cur
}

func jsonPathString(root interface{}, path string) string {
	v := extractJSONPath(root, path)
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

func jsonPathBool(root interface{}, path string) bool {
	v := extractJSONPath(root, path)
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return t != 0
	default:
		return false
	}
}

// renderJSONTemplate safely substitutes {{placeholder}} tokens inside a JSON template string.
// Values are JSON-escaped (without surrounding quotes if the placeholder already sits inside quotes).
func renderJSONTemplate(tpl string, msg OutboundMessage) string {
	escapeContent := func(s string) string {
		b, _ := json.Marshal(s)
		if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
			return string(b[1 : len(b)-1])
		}
		return s
	}
	mentionsJSON, _ := json.Marshal(msg.MentionUserIDs)
	repl := strings.NewReplacer(
		"{{delivery_id}}", escapeContent(msg.DeliveryID),
		"{{channel}}", escapeContent(msg.Channel),
		"{{group_id}}", escapeContent(msg.GroupID),
		"{{thread_id}}", escapeContent(msg.ThreadID),
		"{{reply_to_message_id}}", escapeContent(msg.ReplyToMessageID),
		"{{job_id}}", escapeContent(msg.JobID),
		"{{binding_id}}", escapeContent(msg.BindingID),
		"{{status}}", escapeContent(msg.Status),
		"{{title}}", escapeContent(msg.Title),
		"{{text}}", escapeContent(msg.Text),
		"{{web_url}}", escapeContent(msg.WebURL),
		"{{mention_user_ids_json}}", string(mentionsJSON),
	)
	return repl.Replace(tpl)
}

var errAdapterClosed = errors.New("chat adapter closed")
