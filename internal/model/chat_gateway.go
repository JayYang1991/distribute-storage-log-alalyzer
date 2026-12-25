package model

import "time"

// ChatGatewayConfig configures the minimal internal IM chat gateway on Manager.
// Authentication uses a dedicated shared secret (never ordinary dlat_* tokens)
// so sender_id may map directly to the matching platform User for RBAC.
type ChatGatewayConfig struct {
	Enabled                bool   `json:"enabled"`
	Secret                 string `json:"secret,omitempty"`
	PublicWebURL           string `json:"public_web_url,omitempty"`
	MaxActiveTasksPerUser  int    `json:"max_active_tasks_per_user,omitempty"`
	RequireConfirmForSquad bool   `json:"require_confirm_for_squad,omitempty"`
	DraftTTLMinutes        int    `json:"draft_ttl_minutes,omitempty"`
}

// ChatAttachment represents an uploaded archive or reference passed with an inbound chat message.
type ChatAttachment struct {
	Name      string `json:"name,omitempty"`
	ArchiveID string `json:"archive_id,omitempty"`
}

// ChatInboundRequest is the standardized inbound chat message payload sent by chat-bridge adapters.
type ChatInboundRequest struct {
	Channel          string           `json:"channel,omitempty"`
	GroupID          string           `json:"group_id"`
	ThreadID         string           `json:"thread_id,omitempty"`
	MessageID        string           `json:"message_id"`
	ReplyToMessageID string           `json:"reply_to_message_id,omitempty"`
	SenderID         string           `json:"sender_id"`
	SenderName       string           `json:"sender_name,omitempty"`
	Text             string           `json:"text"`
	Mentioned        bool             `json:"mentioned"`
	Attachments      []ChatAttachment `json:"attachments,omitempty"`
}

// ChatInboundResponse is returned synchronously to chat-bridge for immediate group reply.
type ChatInboundResponse struct {
	OK             bool     `json:"ok"`
	Ignored        bool     `json:"ignored,omitempty"`
	Deduplicated   bool     `json:"deduplicated,omitempty"`
	Action         string   `json:"action,omitempty"`
	ReplyText      string   `json:"reply_text,omitempty"`
	JobID          string   `json:"job_id,omitempty"`
	DraftID        string   `json:"draft_id,omitempty"`
	BindingID      string   `json:"binding_id,omitempty"`
	WebURL         string   `json:"web_url,omitempty"`
	MentionUserIDs []string `json:"mention_user_ids,omitempty"`
}

// ChatAckRequest binds the real IM bot message ID returned after sending a reply or outbound event.
type ChatAckRequest struct {
	Channel      string `json:"channel,omitempty"`
	GroupID      string `json:"group_id"`
	ThreadID     string `json:"thread_id,omitempty"`
	BotMessageID string `json:"bot_message_id"`
	BindingID    string `json:"binding_id,omitempty"`
	JobID        string `json:"job_id,omitempty"`
	DraftID      string `json:"draft_id,omitempty"`
	Owner        string `json:"owner,omitempty"`
}

// ChatBindingRecord maps a bot message inside a group back to a job or pending confirmation/clarification draft.
type ChatBindingRecord struct {
	ID           string    `json:"id"`
	Channel      string    `json:"channel"`
	GroupID      string    `json:"group_id"`
	ThreadID     string    `json:"thread_id,omitempty"`
	BotMessageID string    `json:"bot_message_id,omitempty"`
	JobID        string    `json:"job_id,omitempty"`
	DraftID      string    `json:"draft_id,omitempty"`
	Owner        string    `json:"owner,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// ChatClarifyOption stores one numbered choice for a pending clarification prompt.
type ChatClarifyOption struct {
	Index     int    `json:"index"`
	Label     string `json:"label"`
	Kind      string `json:"kind"` // squad | solo | archive
	Value     string `json:"value"`
	ArchiveID string `json:"archive_id,omitempty"`
}

// ChatPendingDraft stores a pending squad confirmation or clarification draft awaiting the owner's reply.
type ChatPendingDraft struct {
	ID           string              `json:"id"`
	Channel      string              `json:"channel"`
	GroupID      string              `json:"group_id"`
	ThreadID     string              `json:"thread_id,omitempty"`
	Owner        string              `json:"owner"`
	Kind         string              `json:"kind"` // confirm_squad | clarify
	Action       string              `json:"action,omitempty"`
	Title        string              `json:"title,omitempty"`
	Description  string              `json:"description,omitempty"`
	SquadID      string              `json:"squad_id,omitempty"`
	AgentID      string              `json:"agent_id,omitempty"`
	ArchiveID    string              `json:"archive_id,omitempty"`
	WorkflowType string              `json:"workflow_type,omitempty"`
	MessageID    string              `json:"message_id,omitempty"`
	Options      []ChatClarifyOption `json:"options,omitempty"`
	CreatedAt    time.Time           `json:"created_at"`
	ExpiresAt    time.Time           `json:"expires_at"`
}

// ChatOutboundEvent is a durable, cursor-addressable outbound notification pushed to chat-bridge over SSE.
type ChatOutboundEvent struct {
	Seq              uint64    `json:"seq"`
	EventID          string    `json:"event_id"`
	Channel          string    `json:"channel"`
	GroupID          string    `json:"group_id"`
	ThreadID         string    `json:"thread_id,omitempty"`
	ReplyToMessageID string    `json:"reply_to_message_id,omitempty"`
	MentionUserIDs   []string  `json:"mention_user_ids,omitempty"`
	JobID            string    `json:"job_id,omitempty"`
	BindingID        string    `json:"binding_id,omitempty"`
	Status           string    `json:"status,omitempty"`
	Title            string    `json:"title,omitempty"`
	Text             string    `json:"text"`
	WebURL           string    `json:"web_url,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}
