package model

import (
	"strings"
	"time"
)

// ChatGatewayConfig configures the minimal internal IM chat gateway on Manager.
// Authentication uses a dedicated shared secret (never ordinary dlat_* tokens)
// so sender_id may map directly to the matching platform User for RBAC.
type ChatGatewayConfig struct {
	Enabled                     bool     `json:"enabled"`
	Secret                      string   `json:"secret,omitempty"`
	PublicWebURL                string   `json:"public_web_url,omitempty"`
	MaxActiveTasksPerUser       int      `json:"max_active_tasks_per_user,omitempty"`
	RequireConfirmForSquad      bool     `json:"require_confirm_for_squad,omitempty"`
	DraftTTLMinutes             int      `json:"draft_ttl_minutes,omitempty"`
	GroupContextEnabled         *bool    `json:"group_context_enabled,omitempty"`
	ContextWindowMinutes        int      `json:"context_window_minutes,omitempty"`
	MaxUploadSizeMB             int      `json:"max_upload_size_mb,omitempty"`
	AutoPushPrecheckAlerts      *bool    `json:"auto_push_precheck_alerts,omitempty"`
	AllowedGroups               []string `json:"allowed_groups,omitempty"`
	RoutingMode                 string   `json:"routing_mode,omitempty"` // builtin | llm_gateway_mcp | executor_mcp
	GatewayModelID              string   `json:"gateway_model_id,omitempty"`
	GatewayModelGroup           string   `json:"gateway_model_group,omitempty"`
	GatewayMaxSteps             int      `json:"gateway_max_steps,omitempty"`
	GatewayToolProtocol         string   `json:"gateway_tool_protocol,omitempty"` // auto | react_json | native_tools
	ExecutorRuntimeID           string   `json:"executor_runtime_id,omitempty"`
	ExecutorRuntimeGroup        string   `json:"executor_runtime_group,omitempty"`
	ExecutorID                  string   `json:"executor_id,omitempty"`
	ExecutorTimeoutSec          int      `json:"executor_timeout_sec,omitempty"`
	ExecutorFallbackToBuiltin   *bool    `json:"executor_fallback_to_builtin,omitempty"`
	CustomSystemPrompt          string   `json:"custom_system_prompt,omitempty"`
	AllowedMCPTools             []string `json:"allowed_mcp_tools,omitempty"`
	DefaultUploadPipeline       string   `json:"default_upload_pipeline,omitempty"` // "" | none | auto_report | auto_solo | auto_squad
	DefaultPipelineSquadID      string   `json:"default_pipeline_squad_id,omitempty"`
	DefaultPipelineAgentID      string   `json:"default_pipeline_agent_id,omitempty"`
	PipelineUploadTimeoutSec    int      `json:"pipeline_upload_timeout_sec,omitempty"`
	PipelineReportTimeoutSec    int      `json:"pipeline_report_timeout_sec,omitempty"`
	PipelineDiagnoseTimeoutSec  int      `json:"pipeline_diagnose_timeout_sec,omitempty"`
	PipelineWebhookAllowedHosts []string `json:"pipeline_webhook_allowed_hosts,omitempty"`
	// Group single-archive append & direct chat tag policy.
	GroupArchiveMode         string   `json:"group_archive_mode,omitempty"` // single_append (default) | allowlist_append | legacy_per_message
	GroupAppendGroups        []string `json:"group_append_groups,omitempty"`
	DirectRequireTag         *bool    `json:"direct_require_tag,omitempty"` // defaults to true
	GroupArchiveMaxSizeGB    int      `json:"group_archive_max_size_gb,omitempty"`
	GroupArchiveMaxAppends   int      `json:"group_archive_max_appends,omitempty"`
	MaxActiveUploadsPerGroup *int     `json:"max_active_uploads_per_group,omitempty"` // nil -> default 1; 0 -> unlimited
	MaxActiveTasksPerGroup   *int     `json:"max_active_tasks_per_group,omitempty"`   // nil -> default 1; 0 -> unlimited
}

// EffectiveMaxActiveUploadsPerGroup returns the max concurrent active upload operations allowed per group chat.
// Defaults to 1 when unset; returns 0 to indicate unlimited.
func (c ChatGatewayConfig) EffectiveMaxActiveUploadsPerGroup() int {
	if c.MaxActiveUploadsPerGroup == nil {
		return 1
	}
	if *c.MaxActiveUploadsPerGroup <= 0 {
		return 0
	}
	return *c.MaxActiveUploadsPerGroup
}

// EffectiveMaxActiveTasksPerGroup returns the max concurrent active diagnosis tasks allowed per group chat.
// Defaults to 1 when unset; returns 0 to indicate unlimited.
func (c ChatGatewayConfig) EffectiveMaxActiveTasksPerGroup() int {
	if c.MaxActiveTasksPerGroup == nil {
		return 1
	}
	if *c.MaxActiveTasksPerGroup <= 0 {
		return 0
	}
	return *c.MaxActiveTasksPerGroup
}

// EffectiveGroupArchiveMode returns the normalized group archive mode, defaulting to "single_append".
func (c ChatGatewayConfig) EffectiveGroupArchiveMode() string {
	switch strings.ToLower(strings.TrimSpace(c.GroupArchiveMode)) {
	case "allowlist_append":
		return "allowlist_append"
	case "legacy_per_message":
		return "legacy_per_message"
	default:
		return "single_append"
	}
}

// ShouldAppendGroupArchive reports whether attachments from groupID should append into a single group archive.
func (c ChatGatewayConfig) ShouldAppendGroupArchive(groupID string) bool {
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return false
	}
	switch c.EffectiveGroupArchiveMode() {
	case "legacy_per_message":
		return false
	case "allowlist_append":
		for _, g := range c.GroupAppendGroups {
			if strings.TrimSpace(g) == gid {
				return true
			}
		}
		return false
	default:
		return true
	}
}

// IsDirectRequireTag returns true unless direct-chat explicit tag requirement is explicitly disabled.
func (c ChatGatewayConfig) IsDirectRequireTag() bool {
	if c.DirectRequireTag == nil {
		return true
	}
	return *c.DirectRequireTag
}

// ShouldFallbackToBuiltin returns true unless fallback to builtin routing is explicitly disabled.
func (c ChatGatewayConfig) ShouldFallbackToBuiltin() bool {
	if c.ExecutorFallbackToBuiltin == nil {
		return true
	}
	return *c.ExecutorFallbackToBuiltin
}

// IsGroupContextEnabled returns true unless explicitly disabled.
func (c ChatGatewayConfig) IsGroupContextEnabled() bool {
	if c.GroupContextEnabled == nil {
		return true
	}
	return *c.GroupContextEnabled
}

// IsPrecheckAlertsEnabled returns true unless explicitly disabled.
func (c ChatGatewayConfig) IsPrecheckAlertsEnabled() bool {
	if c.AutoPushPrecheckAlerts == nil {
		return true
	}
	return *c.AutoPushPrecheckAlerts
}

// IsGroupAllowed checks whether groupID is allowed when AllowedGroups is configured.
func (c ChatGatewayConfig) IsGroupAllowed(groupID string) bool {
	if len(c.AllowedGroups) == 0 {
		return true
	}
	gid := strings.TrimSpace(groupID)
	for _, g := range c.AllowedGroups {
		if strings.TrimSpace(g) == gid {
			return true
		}
	}
	return false
}

// ChatAttachment represents an uploaded archive or reference passed with an inbound chat message.
type ChatAttachment struct {
	Name      string `json:"name,omitempty"`
	ArchiveID string `json:"archive_id,omitempty"`
}

// ChatFileRef describes metadata for a remote or local IM file without transferring file bytes upfront.
type ChatFileRef struct {
	RefID       string    `json:"ref_id,omitempty"`
	IMFileKey   string    `json:"im_file_key,omitempty"`
	DownloadURL string    `json:"download_url,omitempty"`
	MessageID   string    `json:"message_id,omitempty"`
	Name        string    `json:"name"`
	Size        int64     `json:"size,omitempty"`
	MimeType    string    `json:"mime_type,omitempty"`
	Kind        string    `json:"kind,omitempty"` // archive | log | image | other
	SenderID    string    `json:"sender_id,omitempty"`
	SenderName  string    `json:"sender_name,omitempty"`
	Timestamp   time.Time `json:"timestamp,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	ArchiveID   string    `json:"archive_id,omitempty"`
	Snippet     string    `json:"snippet,omitempty"`
	Source      string    `json:"source,omitempty"` // current | quoted | recent
}

// ChatQuotedMessage captures a quoted/replied-to group message (supporting nested parent quote).
type ChatQuotedMessage struct {
	MessageID        string             `json:"message_id"`
	ReplyToMessageID string             `json:"reply_to_message_id,omitempty"`
	SenderID         string             `json:"sender_id,omitempty"`
	SenderName       string             `json:"sender_name,omitempty"`
	Text             string             `json:"text,omitempty"`
	Timestamp        time.Time          `json:"timestamp,omitempty"`
	FileRefs         []ChatFileRef      `json:"file_refs,omitempty"`
	ParentQuote      *ChatQuotedMessage `json:"parent_quote,omitempty"`
}

// ChatContextMessage captures a single buffered group chat message sent on demand for summarization.
type ChatContextMessage struct {
	MessageID        string        `json:"message_id"`
	ReplyToMessageID string        `json:"reply_to_message_id,omitempty"`
	SenderID         string        `json:"sender_id,omitempty"`
	SenderName       string        `json:"sender_name,omitempty"`
	Role             string        `json:"role,omitempty"`
	Text             string        `json:"text,omitempty"`
	Timestamp        time.Time     `json:"timestamp,omitempty"`
	FileRefs         []ChatFileRef `json:"file_refs,omitempty"`
}

// ChatImageAttachment carries an optional inline screenshot or pre-extracted OCR text.
type ChatImageAttachment struct {
	RefID      string `json:"ref_id,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	Name       string `json:"name,omitempty"`
	MimeType   string `json:"mime_type,omitempty"`
	Base64Data string `json:"base64_data,omitempty"`
	OCRText    string `json:"ocr_text,omitempty"`
}

// ChatBridgeUploadFollowUp describes an optional follow-up action to trigger after bridge upload completes.
type ChatBridgeUploadFollowUp struct {
	Kind         string `json:"kind,omitempty"` // report | squad | solo | pipeline
	PipelineID   string `json:"pipeline_id,omitempty"`
	SquadID      string `json:"squad_id,omitempty"`
	AgentID      string `json:"agent_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	WorkflowType string `json:"workflow_type,omitempty"`
}

// ChatBridgeAction instructs chat-bridge to perform an asynchronous side effect (such as lazy file fetch + upload).
type ChatBridgeAction struct {
	Type                 string                    `json:"type"` // upload_files
	ActionID             string                    `json:"action_id"`
	SenderID             string                    `json:"sender_id"`
	Mode                 string                    `json:"mode,omitempty"` // create | append
	TargetArchiveID      string                    `json:"target_archive_id,omitempty"`
	ArchiveName          string                    `json:"archive_name,omitempty"`
	FileRefs             []ChatFileRef             `json:"file_refs"`
	ImageRefs            []ChatFileRef             `json:"image_refs,omitempty"`
	ImageVisionSummaries map[string]string         `json:"image_vision_summaries,omitempty"`
	MergeArchives        bool                      `json:"merge_archives,omitempty"`
	Tags                 []string                  `json:"tags,omitempty"`
	Remark               string                    `json:"remark,omitempty"`
	SoftwareVersion      string                    `json:"software_version,omitempty"`
	IncidentSummary      string                    `json:"incident_summary,omitempty"`
	FollowUp             *ChatBridgeUploadFollowUp `json:"follow_up,omitempty"`
}

// ChatUploadedFileRecord reports one uploaded file back from chat-bridge on completion.
type ChatUploadedFileRecord struct {
	RefID     string `json:"ref_id,omitempty"`
	IMFileKey string `json:"im_file_key,omitempty"`
	Name      string `json:"name,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	ArchiveID string `json:"archive_id"`
}

// ChatUploadCompleteRequest notifies Manager when an async bridge upload action finishes or fails.
type ChatUploadCompleteRequest struct {
	ActionID         string                    `json:"action_id"`
	Channel          string                    `json:"channel,omitempty"`
	GroupID          string                    `json:"group_id"`
	GroupName        string                    `json:"group_name,omitempty"`
	ChatType         string                    `json:"chat_type,omitempty"`
	Mode             string                    `json:"mode,omitempty"` // create | append
	ThreadID         string                    `json:"thread_id,omitempty"`
	ReplyToMessageID string                    `json:"reply_to_message_id,omitempty"`
	SenderID         string                    `json:"sender_id"`
	ArchiveIDs       []string                  `json:"archive_ids,omitempty"`
	UploadedFiles    []ChatUploadedFileRecord  `json:"uploaded_files,omitempty"`
	Error            string                    `json:"error,omitempty"`
	IncidentSummary  string                    `json:"incident_summary,omitempty"`
	FollowUp         *ChatBridgeUploadFollowUp `json:"follow_up,omitempty"`
}

// ChatGroupArchiveRecord maps a (channel, group_id) pair to its active single-append archive.
type ChatGroupArchiveRecord struct {
	Channel         string    `json:"channel"`
	GroupID         string    `json:"group_id"`
	GroupName       string    `json:"group_name,omitempty"`
	ArchiveID       string    `json:"archive_id"`
	ArchiveTag      string    `json:"archive_tag,omitempty"`
	ArchiveFilename string    `json:"archive_filename,omitempty"`
	Owner           string    `json:"owner,omitempty"`
	AppendCount     int       `json:"append_count,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ChatFileUploadRecord tracks IM file deduplication and precheck alert state in bbolt.
type ChatFileUploadRecord struct {
	Channel          string    `json:"channel"`
	GroupID          string    `json:"group_id"`
	ThreadID         string    `json:"thread_id,omitempty"`
	ReplyToMessageID string    `json:"reply_to_message_id,omitempty"`
	Owner            string    `json:"owner"`
	IMFileKey        string    `json:"im_file_key,omitempty"`
	SHA256           string    `json:"sha256,omitempty"`
	Filename         string    `json:"filename,omitempty"`
	ArchiveID        string    `json:"archive_id"`
	PrecheckNotified bool      `json:"precheck_notified,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ChatInboundRequest is the standardized inbound chat message payload sent by chat-bridge adapters.
type ChatInboundRequest struct {
	Channel          string                `json:"channel,omitempty"`
	GroupID          string                `json:"group_id"`
	GroupName        string                `json:"group_name,omitempty"`
	ChatType         string                `json:"chat_type,omitempty"` // group | direct
	ThreadID         string                `json:"thread_id,omitempty"`
	MessageID        string                `json:"message_id"`
	ReplyToMessageID string                `json:"reply_to_message_id,omitempty"`
	SenderID         string                `json:"sender_id"`
	SenderName       string                `json:"sender_name,omitempty"`
	Text             string                `json:"text"`
	Mentioned        bool                  `json:"mentioned"`
	Attachments      []ChatAttachment      `json:"attachments,omitempty"`
	QuotedMessage    *ChatQuotedMessage    `json:"quoted_message,omitempty"`
	FileRefs         []ChatFileRef         `json:"file_refs,omitempty"`
	CandidateFiles   []ChatFileRef         `json:"candidate_files,omitempty"`
	RecentMessages   []ChatContextMessage  `json:"recent_messages,omitempty"`
	Images           []ChatImageAttachment `json:"images,omitempty"`
}

// IsDirectChat reports whether the inbound chat message originated from a 1:1 direct message.
func (r ChatInboundRequest) IsDirectChat() bool {
	return IsDirectChatTarget(r.ChatType, r.GroupID)
}

// IsDirectChatTarget reports whether a (chatType, groupID) pair represents a direct message conversation.
func IsDirectChatTarget(chatType, groupID string) bool {
	switch strings.ToLower(strings.TrimSpace(chatType)) {
	case "direct", "private", "dm", "p2p", "single":
		return true
	case "group", "channel", "room":
		return false
	}
	gid := strings.ToLower(strings.TrimSpace(groupID))
	return strings.HasPrefix(gid, "dm:") ||
		strings.HasPrefix(gid, "direct:") ||
		strings.HasPrefix(gid, "p2p:") ||
		strings.HasPrefix(gid, "private:")
}

// ChatInboundResponse is returned synchronously to chat-bridge for immediate group reply.
type ChatInboundResponse struct {
	OK             bool               `json:"ok"`
	Ignored        bool               `json:"ignored,omitempty"`
	Deduplicated   bool               `json:"deduplicated,omitempty"`
	Action         string             `json:"action,omitempty"`
	ReplyText      string             `json:"reply_text,omitempty"`
	JobID          string             `json:"job_id,omitempty"`
	PipelineID     string             `json:"pipeline_id,omitempty"`
	DraftID        string             `json:"draft_id,omitempty"`
	BindingID      string             `json:"binding_id,omitempty"`
	WebURL         string             `json:"web_url,omitempty"`
	MentionUserIDs []string           `json:"mention_user_ids,omitempty"`
	BridgeActions  []ChatBridgeAction `json:"bridge_actions,omitempty"`
	ArchiveIDs     []string           `json:"archive_ids,omitempty"`
}

// ChatAckRequest binds the real IM bot message ID returned after sending a reply or outbound event.
type ChatAckRequest struct {
	Channel      string `json:"channel,omitempty"`
	GroupID      string `json:"group_id"`
	ThreadID     string `json:"thread_id,omitempty"`
	BotMessageID string `json:"bot_message_id"`
	BindingID    string `json:"binding_id,omitempty"`
	JobID        string `json:"job_id,omitempty"`
	PipelineID   string `json:"pipeline_id,omitempty"`
	DraftID      string `json:"draft_id,omitempty"`
	Owner        string `json:"owner,omitempty"`
}

// ChatBindingRecord maps a bot message inside a group back to a job, pipeline, archive, or pending draft.
type ChatBindingRecord struct {
	ID              string    `json:"id"`
	Channel         string    `json:"channel"`
	GroupID         string    `json:"group_id"`
	ThreadID        string    `json:"thread_id,omitempty"`
	BotMessageID    string    `json:"bot_message_id,omitempty"`
	JobID           string    `json:"job_id,omitempty"`
	PipelineID      string    `json:"pipeline_id,omitempty"`
	DraftID         string    `json:"draft_id,omitempty"`
	ArchiveID       string    `json:"archive_id,omitempty"`
	AsyncExecID     string    `json:"async_exec_id,omitempty"`
	IncidentSummary string    `json:"incident_summary,omitempty"`
	Owner           string    `json:"owner,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// ChatClarifyOption stores one numbered choice for a pending clarification prompt.
type ChatClarifyOption struct {
	Index     int    `json:"index"`
	Label     string `json:"label"`
	Kind      string `json:"kind"` // squad | solo | archive | file | task_result
	Value     string `json:"value"`
	ArchiveID string `json:"archive_id,omitempty"`
	FileRefID string `json:"file_ref_id,omitempty"`
}

// ChatPendingDraft stores a pending squad confirmation, clarification, or upload-selection draft awaiting the owner's reply.
type ChatPendingDraft struct {
	ID              string                    `json:"id"`
	Channel         string                    `json:"channel"`
	GroupID         string                    `json:"group_id"`
	GroupName       string                    `json:"group_name,omitempty"`
	ChatType        string                    `json:"chat_type,omitempty"`
	ThreadID        string                    `json:"thread_id,omitempty"`
	Owner           string                    `json:"owner"`
	Kind            string                    `json:"kind"` // confirm_squad | clarify | confirm_upload | confirm_action | require_upload_tag
	Action          string                    `json:"action,omitempty"`
	Title           string                    `json:"title,omitempty"`
	Description     string                    `json:"description,omitempty"`
	SquadID         string                    `json:"squad_id,omitempty"`
	AgentID         string                    `json:"agent_id,omitempty"`
	ArchiveID       string                    `json:"archive_id,omitempty"`
	WorkflowType    string                    `json:"workflow_type,omitempty"`
	MessageID       string                    `json:"message_id,omitempty"`
	Options         []ChatClarifyOption       `json:"options,omitempty"`
	FileRefs        []ChatFileRef             `json:"file_refs,omitempty"`
	MergeArchives   bool                      `json:"merge_archives,omitempty"`
	Remark          string                    `json:"remark,omitempty"`
	IncidentSummary string                    `json:"incident_summary,omitempty"`
	SoftwareVersion string                    `json:"software_version,omitempty"`
	FollowUp        *ChatBridgeUploadFollowUp `json:"follow_up,omitempty"`
	ToolName        string                    `json:"tool_name,omitempty"`
	ToolArgs        map[string]interface{}    `json:"tool_args,omitempty"`
	CreatedAt       time.Time                 `json:"created_at"`
	ExpiresAt       time.Time                 `json:"expires_at"`
}

// ChatOutboundEvent is a durable, cursor-addressable outbound notification pushed to chat-bridge over SSE.
type ChatOutboundEvent struct {
	Seq              uint64             `json:"seq"`
	EventID          string             `json:"event_id"`
	Channel          string             `json:"channel"`
	GroupID          string             `json:"group_id"`
	ThreadID         string             `json:"thread_id,omitempty"`
	ReplyToMessageID string             `json:"reply_to_message_id,omitempty"`
	MentionUserIDs   []string           `json:"mention_user_ids,omitempty"`
	JobID            string             `json:"job_id,omitempty"`
	PipelineID       string             `json:"pipeline_id,omitempty"`
	BindingID        string             `json:"binding_id,omitempty"`
	DraftID          string             `json:"draft_id,omitempty"`
	Owner            string             `json:"owner,omitempty"`
	Status           string             `json:"status,omitempty"`
	Title            string             `json:"title,omitempty"`
	Text             string             `json:"text"`
	WebURL           string             `json:"web_url,omitempty"`
	Artifacts        []ChatArtifactLink `json:"artifacts,omitempty"`
	BridgeActions    []ChatBridgeAction `json:"bridge_actions,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
}

// ChatArtifactLink describes a downloadable generated file attached to an IM notification.
type ChatArtifactLink struct {
	ArtifactID  string `json:"artifact_id"`
	Filename    string `json:"filename"`
	FileType    string `json:"file_type,omitempty"`
	Description string `json:"description,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	DownloadURL string `json:"download_url"`
	DeliverToIM bool   `json:"deliver_to_im,omitempty"`
	MediaKind   string `json:"media_kind,omitempty"`   // "file" | "image"
	GatewayPath string `json:"gateway_path,omitempty"` // e.g. /api/chat/v1/jobs/{job_id}/artifacts/{artifact_id}
	SHA256      string `json:"sha256,omitempty"`
}

// ChatBridgeRPCRequest asks a connected chat-bridge instance to perform a lightweight synchronous
// lookup (fetch_history, fetch_message, or list_files) over the existing SSE channel.
type ChatBridgeRPCRequest struct {
	RPCID         string    `json:"rpc_id"`
	Channel       string    `json:"channel,omitempty"`
	GroupID       string    `json:"group_id"`
	Method        string    `json:"method"` // fetch_history | fetch_message | list_files
	MessageID     string    `json:"message_id,omitempty"`
	WindowMinutes int       `json:"window_minutes,omitempty"`
	Limit         int       `json:"limit,omitempty"`
	Keyword       string    `json:"keyword,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// ChatBridgeRPCReply carries the synchronous response posted by chat-bridge to /api/chat/v1/rpc/reply.
type ChatBridgeRPCReply struct {
	RPCID         string               `json:"rpc_id"`
	Channel       string               `json:"channel,omitempty"`
	GroupID       string               `json:"group_id"`
	Messages      []ChatContextMessage `json:"messages,omitempty"`
	QuotedMessage *ChatQuotedMessage   `json:"quoted_message,omitempty"`
	Files         []ChatFileRef        `json:"files,omitempty"`
	Error         string               `json:"error,omitempty"`
}

// ChatPipelineStep represents one durable step inside a ChatPipelineRun.
type ChatPipelineStep struct {
	ID            string    `json:"id"`
	Type          string    `json:"type"`   // upload_files | wait_archive_report | run_solo | run_squad | post_report | webhook
	Status        string    `json:"status"` // pending | running | waiting_event | waiting_confirm | succeeded | skipped | failed | cancelled | timed_out
	Label         string    `json:"label,omitempty"`
	TimeoutSec    int       `json:"timeout_sec,omitempty"`
	Condition     string    `json:"condition,omitempty"` // optional expression e.g. "health_score < 80 || fatal > 0"
	SquadID       string    `json:"squad_id,omitempty"`
	AgentID       string    `json:"agent_id,omitempty"`
	WorkflowType  string    `json:"workflow_type,omitempty"`
	WebhookURL    string    `json:"webhook_url,omitempty"`
	ReportFormat  string    `json:"report_format,omitempty"` // summary | detailed
	StartedAt     time.Time `json:"started_at,omitempty"`
	FinishedAt    time.Time `json:"finished_at,omitempty"`
	Error         string    `json:"error,omitempty"`
	OutputSummary string    `json:"output_summary,omitempty"`
}

// ChatPipelineRun is a durable, event-driven pipeline decoupling long-running IM workflows
// (upload -> report/diagnosis -> outbound reply/webhook) from the 600s executor timeout.
type ChatPipelineRun struct {
	ID               string             `json:"id"`
	Owner            string             `json:"owner"`
	SourceMode       string             `json:"source_mode,omitempty"` // builtin | llm_gateway_mcp | executor_mcp | api
	Preset           string             `json:"preset,omitempty"`      // upload_and_report | upload_and_solo | upload_and_squad | custom
	Channel          string             `json:"channel"`
	GroupID          string             `json:"group_id"`
	ThreadID         string             `json:"thread_id,omitempty"`
	ReplyToMessageID string             `json:"reply_to_message_id,omitempty"`
	IdempotencyKey   string             `json:"idempotency_key,omitempty"`
	Status           string             `json:"status"` // pending | running | waiting_event | waiting_confirm | succeeded | failed | cancelled | timed_out
	CurrentStepIndex int                `json:"current_step_index"`
	Steps            []ChatPipelineStep `json:"steps"`
	UploadActionID   string             `json:"upload_action_id,omitempty"`
	ArchiveIDs       []string           `json:"archive_ids,omitempty"`
	JobID            string             `json:"job_id,omitempty"`
	DraftID          string             `json:"draft_id,omitempty"`
	Title            string             `json:"title,omitempty"`
	Description      string             `json:"description,omitempty"`
	IncidentSummary  string             `json:"incident_summary,omitempty"`
	SquadID          string             `json:"squad_id,omitempty"`
	AgentID          string             `json:"agent_id,omitempty"`
	WorkflowType     string             `json:"workflow_type,omitempty"`
	ReportTemplate   string             `json:"report_template,omitempty"`
	LastError        string             `json:"last_error,omitempty"`
	NotifiedDone     bool               `json:"notified_done,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
	UpdatedAt        time.Time          `json:"updated_at"`
	FinishedAt       time.Time          `json:"finished_at,omitempty"`
}

// EffectiveDefaultUploadPipeline returns the normalized default upload pipeline policy.
func (c ChatGatewayConfig) EffectiveDefaultUploadPipeline() string {
	switch strings.ToLower(strings.TrimSpace(c.DefaultUploadPipeline)) {
	case "auto_report", "auto_solo", "auto_squad", "none":
		return strings.ToLower(strings.TrimSpace(c.DefaultUploadPipeline))
	default:
		return "none"
	}
}

// IMActionAuditLog records a single non-query action triggered via IM messages.
// Stored separately from general system AuditLog (bbolt bucket: im_audit_logs_v1).
type IMActionAuditLog struct {
	ID          string    `json:"id"`
	Timestamp   time.Time `json:"timestamp"`
	Channel     string    `json:"channel,omitempty"`
	GroupID     string    `json:"group_id,omitempty"`
	ThreadID    string    `json:"thread_id,omitempty"`
	MessageID   string    `json:"message_id,omitempty"`
	SenderID    string    `json:"sender_id,omitempty"`
	Username    string    `json:"username,omitempty"`
	UserRole    string    `json:"user_role,omitempty"`
	RoutingMode string    `json:"routing_mode,omitempty"` // builtin | llm_gateway_mcp | executor_mcp | l0_command | draft_reply | callback
	Category    string    `json:"category,omitempty"`     // upload | diagnosis | pipeline | control | confirm | mcp_write
	Action      string    `json:"action"`
	TargetID    string    `json:"target_id,omitempty"`
	ArchiveID   string    `json:"archive_id,omitempty"`
	JobID       string    `json:"job_id,omitempty"`
	PipelineID  string    `json:"pipeline_id,omitempty"`
	ToolName    string    `json:"tool_name,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Status      string    `json:"status"` // success | failed | denied | cancelled | pending
	ErrorMsg    string    `json:"error_msg,omitempty"`
	DurationMs  int64     `json:"duration_ms,omitempty"`
}

// IMActionAuditFilter filters dedicated IM action audit log queries.
type IMActionAuditFilter struct {
	Channel     string
	GroupID     string
	Username    string
	RoutingMode string
	Category    string
	Action      string
	Status      string
	Keyword     string
	StartTime   *time.Time
	EndTime     *time.Time
	Page        int
	PageSize    int
}

// IMActionAuditStats aggregates summary counts for the filtered IM audit set.
type IMActionAuditStats struct {
	Total     int `json:"total"`
	Success   int `json:"success"`
	Failed    int `json:"failed"`
	Denied    int `json:"denied"`
	Cancelled int `json:"cancelled"`
	Pending   int `json:"pending"`
}

// ChatSessionTurn stores one persisted conversational turn for an IM (channel, group_id, thread_id) session.
type ChatSessionTurn struct {
	TurnID           string    `json:"turn_id"`
	MessageID        string    `json:"message_id,omitempty"`
	ReplyToMessageID string    `json:"reply_to_message_id,omitempty"`
	SenderID         string    `json:"sender_id,omitempty"`
	SenderName       string    `json:"sender_name,omitempty"`
	UserText         string    `json:"user_text,omitempty"`
	AssistantText    string    `json:"assistant_text,omitempty"`
	Action           string    `json:"action,omitempty"`
	ToolsUsed        []string  `json:"tools_used,omitempty"`
	ArchiveID        string    `json:"archive_id,omitempty"`
	JobID            string    `json:"job_id,omitempty"`
	PipelineID       string    `json:"pipeline_id,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ChatTaskListEntry records one numbered diagnosis task shown to an IM chat session.
type ChatTaskListEntry struct {
	Index    int       `json:"index"`
	JobID    string    `json:"job_id"`
	Title    string    `json:"title,omitempty"`
	Kind     string    `json:"kind,omitempty"`
	Status   string    `json:"status,omitempty"`
	ListedAt time.Time `json:"listed_at,omitempty"`
}

// ChatSessionState persists per-session IM working state, rolling summary, and recent hot turns in bbolt.
type ChatSessionState struct {
	SessionKey       string              `json:"session_key"`
	Channel          string              `json:"channel"`
	GroupID          string              `json:"group_id"`
	ThreadID         string              `json:"thread_id,omitempty"`
	ActiveArchiveID  string              `json:"active_archive_id,omitempty"`
	ActiveJobID      string              `json:"active_job_id,omitempty"`
	ActivePipelineID string              `json:"active_pipeline_id,omitempty"`
	IncidentSummary  string              `json:"incident_summary,omitempty"`
	RollingSummary   string              `json:"rolling_summary,omitempty"`
	CompactedTurns   int                 `json:"compacted_turns,omitempty"`
	Turns            []ChatSessionTurn   `json:"turns,omitempty"`
	LastListedTasks  []ChatTaskListEntry `json:"last_listed_tasks,omitempty"`
	UpdatedAt        time.Time           `json:"updated_at"`
	ResetAt          time.Time           `json:"reset_at,omitempty"`
}
