package chatbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// InboundAttachment describes a local file downloaded by an adapter that chat-bridge
// should upload to Manager before forwarding the inbound chat message.
type InboundAttachment struct {
	Name      string `json:"name,omitempty"`
	LocalPath string `json:"local_path,omitempty"`
	ArchiveID string `json:"archive_id,omitempty"`
}

// InboundMessage is the normalized message emitted by any IM adapter.
type InboundMessage struct {
	Channel          string              `json:"channel,omitempty"`
	GroupID          string              `json:"group_id"`
	ThreadID         string              `json:"thread_id,omitempty"`
	MessageID        string              `json:"message_id"`
	ReplyToMessageID string              `json:"reply_to_message_id,omitempty"`
	SenderID         string              `json:"sender_id"`
	SenderName       string              `json:"sender_name,omitempty"`
	Text             string              `json:"text"`
	Mentioned        bool                `json:"mentioned"`
	Attachments      []InboundAttachment `json:"attachments,omitempty"`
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

// WSJSONConfig declaratively maps a standard JSON WebSocket protocol without modifying code.
type WSJSONConfig struct {
	WSURL                 string            `json:"ws_url"`
	Headers               map[string]string `json:"headers,omitempty"`
	InitFrames            []string          `json:"init_frames,omitempty"`
	HeartbeatIntervalSec  int               `json:"heartbeat_interval_sec,omitempty"`
	HeartbeatFrame        string            `json:"heartbeat_frame,omitempty"`
	ReconnectDelaySec     int               `json:"reconnect_delay_sec,omitempty"`
	EventTypePath         string            `json:"event_type_path,omitempty"`
	EventTypeValue        string            `json:"event_type_value,omitempty"`
	GroupIDPath           string            `json:"group_id_path"`
	ThreadIDPath          string            `json:"thread_id_path,omitempty"`
	MessageIDPath         string            `json:"message_id_path"`
	ReplyToPath           string            `json:"reply_to_path,omitempty"`
	SenderIDPath          string            `json:"sender_id_path"`
	SenderNamePath        string            `json:"sender_name_path,omitempty"`
	TextPath              string            `json:"text_path"`
	MentionedPath         string            `json:"mentioned_path,omitempty"`
	MentionContains       string            `json:"mention_contains,omitempty"`
	OutboundWSTemplate    string            `json:"outbound_ws_template,omitempty"`
	OutboundHTTPURL       string            `json:"outbound_http_url,omitempty"`
	OutboundHTTPHeaders   map[string]string `json:"outbound_http_headers,omitempty"`
	OutboundHTTPTemplate  string            `json:"outbound_http_template,omitempty"`
	ResponseMessageIDPath string            `json:"response_msg_id_path,omitempty"`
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
