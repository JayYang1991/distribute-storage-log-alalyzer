package react

import (
	"context"
	"time"

	"dist-log-analyzer/internal/model"
)

// ToolCall represents a unified invocation request for an agent tool.
type ToolCall struct {
	ID         string         `json:"id,omitempty"`
	Name       string         `json:"name"`
	InputRaw   string         `json:"input_raw,omitempty"`
	Args       map[string]any `json:"args,omitempty"`
	IsReadOnly bool           `json:"is_read_only,omitempty"`
}

// ToolOutcome captures the execution result and metadata of a tool call.
type ToolOutcome struct {
	CallID      string `json:"call_id,omitempty"`
	Name        string `json:"name"`
	InputRaw    string `json:"input_raw,omitempty"`
	Output      []byte `json:"output,omitempty"`
	OutputText  string `json:"output_text,omitempty"`
	Status      string `json:"status,omitempty"`
	Err         error  `json:"-"`
	ErrorString string `json:"error,omitempty"`
	IsBlocked   bool   `json:"is_blocked,omitempty"`
	BlockReason string `json:"block_reason,omitempty"`
	ToolCallLog string `json:"tool_call_log,omitempty"`
	ToolResLog  string `json:"tool_res_log,omitempty"`
}

// ParsedStep is the decoded structure of a model turn.
type ParsedStep struct {
	Thought       string                  `json:"thought,omitempty"`
	ToolCalls     []ToolCall              `json:"tool_calls,omitempty"`
	ResultFinding *model.DiagnosisFinding `json:"result_finding,omitempty"`
	FinalText     string                  `json:"final_text,omitempty"`
	IsFinal       bool                    `json:"is_final"`
	Memory        string                  `json:"memory,omitempty"`
	WasTruncated  bool                    `json:"was_truncated,omitempty"`
	Raw           string                  `json:"raw,omitempty"`
}

// ModelInvoker defines the model completion invocation function.
type ModelInvoker func(ctx context.Context, systemPrompt, userPrompt string) (string, error)

// ToolExecutor defines the execution of a single tool call.
type ToolExecutor func(ctx context.Context, call ToolCall) ToolOutcome

// DeliverableValidator validates a deliverable finding in-loop for self-healing.
type DeliverableValidator func(step *ParsedStep) error

// CheckpointHooks specifies hooks for persistence lifecycle checkpoints.
type CheckpointHooks struct {
	OnResume     func(memory string) error
	OnCompaction func(memory string) error
	OnRecovery   func(memory string) error
	OnPhase      func(phase string) error
	OnToolStart  func(memory, toolName, callLog string) error
	OnToolEnd    func(memory, toolName, resLog string) error
}

// EventSink provides hooks for streaming, telemetry, or external event broadcasting.
type EventSink interface {
	OnStepStart(step int)
	OnThought(thought string)
	OnToolStart(call ToolCall)
	OnToolEnd(call ToolCall, outcome ToolOutcome)
	OnWarning(warn string)
}

// NopEventSink is a default no-op implementation of EventSink.
type NopEventSink struct{}

func (NopEventSink) OnStepStart(step int)                         {}
func (NopEventSink) OnThought(thought string)                     {}
func (NopEventSink) OnToolStart(call ToolCall)                    {}
func (NopEventSink) OnToolEnd(call ToolCall, outcome ToolOutcome) {}
func (NopEventSink) OnWarning(warn string)                        {}

// ProtocolCodec decodes raw model output into ParsedStep and formats prompts.
type ProtocolCodec interface {
	Decode(raw string) (*ParsedStep, error)
	FormatToolResult(outcomes []ToolOutcome, incremental bool, ledger []string) string
	FormatInvalidCorrection(err error, kind string) string
	FormatIncompleteCorrection(reason string, isPlanning bool) string
	FormatBudgetLimitWarning() string
	FormatSoftDeadlineWarning(remainingSteps int) string
}

// RunRequest encapsulates all configuration and dependencies for Engine.Run.
type RunRequest struct {
	SystemPrompt         string
	BasePrompt           string
	InitialPrompt        string
	InitialMemory        string
	SliceLimit           int
	Incremental          bool
	Policy               model.ReActEnginePolicy
	AvailableTools       []string
	ToolHelpProvider     func(name string) any
	ModelInvoker         ModelInvoker
	ToolExecutor         ToolExecutor
	DeliverableValidator DeliverableValidator
	IncompleteChecker    func(step *ParsedStep) string
	BogusMissingChecker  func(step *ParsedStep) bool
	CheckpointHooks      CheckpointHooks
	EventSink            EventSink
	Codec                ProtocolCodec
	GeneratePrompt       func(basePrompt string, traces []string, step int) string
	CompactPrompt        func(basePrompt, latestTool string) string
	RecoverPrompt        func(basePrompt, latestTool string) string
	InitialRecoveries    int
	InitialCompactions   int
	PriorStateResume     bool
	IsSearchTool         func(name string) bool
	IsReadOnlyTool       func(name string) bool
}

// RunResult captures the final state of the ReAct execution.
type RunResult struct {
	FinalStep      *ParsedStep
	FinalFinding   *model.DiagnosisFinding
	FinalText      string
	StepsCompleted int
	Traces         []string
	EvidenceLedger []string
	HaltedByBudget bool
	Duration       time.Duration
}
