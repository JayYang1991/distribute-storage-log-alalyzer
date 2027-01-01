package model

// SquadDiagnosticConfig defines quality gates and execution policies for diagnostic squad workflows.
type SquadDiagnosticConfig struct {
	EnableAutoTriage         bool     `json:"enable_auto_triage"`
	EnableEvidenceGate       bool     `json:"enable_evidence_gate"`
	EnableTemporalCausalGate bool     `json:"enable_temporal_causal_gate"`
	ClockSkewToleranceSec    int      `json:"clock_skew_tolerance_sec"`
	RequireStructuredReport  bool     `json:"require_structured_report"`
	EnableLogKBPreTriage     bool     `json:"enable_logkb_pre_triage"`
	LogKBTopK                int      `json:"logkb_top_k,omitempty"`
	TargetComponents         []string `json:"target_components,omitempty"`
}

func DefaultSquadDiagnosticConfig() SquadDiagnosticConfig {
	return SquadDiagnosticConfig{
		EnableAutoTriage:         true,
		EnableEvidenceGate:       true,
		EnableTemporalCausalGate: true,
		ClockSkewToleranceSec:    3,
		RequireStructuredReport:  true,
	}
}

// SquadSchedulingPolicy opts a squad into lower-latency orchestration behaviors.
// Zero value preserves legacy full-barrier behavior.
type SquadSchedulingPolicy struct {
	EnableIncrementalReview bool `json:"enable_incremental_review,omitempty"`
	EnableEarlyStop         bool `json:"enable_early_stop,omitempty"`
	EnableFastPathSolo      bool `json:"enable_fast_path_solo,omitempty"`
	EnableTemplateReuse     bool `json:"enable_template_reuse,omitempty"`
}

// SquadPlanTemplate caches frozen acceptance criteria from successful squad deliveries
// so matching follow-up tasks can skip the initial planning LLM turn.
type SquadPlanTemplate struct {
	Key          string                     `json:"key"`
	SquadID      string                     `json:"squad_id"`
	Signature    string                     `json:"signature,omitempty"`
	WorkflowType string                     `json:"workflow_type,omitempty"`
	Criteria     []SquadAcceptanceCriterion `json:"criteria"`
	SourceJobID  string                     `json:"source_job_id,omitempty"`
	UseCount     int                        `json:"use_count,omitempty"`
	UpdatedAt    string                     `json:"updated_at,omitempty"`
}

// SquadMemberProfile defines per-squad role, responsibility, capabilities, dispatch mode,
// and squad-scoped fallback routing without mutating the shared DiagnosisAgent definition.
type SquadMemberProfile struct {
	AgentID         string   `json:"agent_id"`
	Role            string   `json:"role,omitempty"`
	Responsibility  string   `json:"responsibility,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
	DispatchMode    string   `json:"dispatch_mode,omitempty"` // "", "auto", "required", "standby", "reviewer"
	Priority        int      `json:"priority,omitempty"`      // 0..100
	FallbackAgentID string   `json:"fallback_agent_id,omitempty"`
	MaxTasksPerJob  int      `json:"max_tasks_per_job,omitempty"` // 0..32 (0 = unlimited)
}

// SquadDispatchPolicy configures orchestration mode, guardrails, routing strategy, and
// reusable default acceptance criteria for a squad.
type SquadDispatchPolicy struct {
	Mode                     string                     `json:"mode,omitempty"` // "", "leader_free", "blueprint_seed", "blueprint_strict"
	MaxRounds                int                        `json:"max_rounds,omitempty"`
	MaxAssignmentsPerRound   int                        `json:"max_assignments_per_round,omitempty"`
	MaxTotalStages           int                        `json:"max_total_stages,omitempty"`
	AllowDynamicInvite       *bool                      `json:"allow_dynamic_invite,omitempty"`
	RequireIndependentReview bool                       `json:"require_independent_review,omitempty"`
	RoutingStrategy          string                     `json:"routing_strategy,omitempty"` // "", "llm", "rules_first", "rules_only"
	DefaultCriteria          []SquadAcceptanceCriterion `json:"default_criteria,omitempty"`
}

// SquadRoutingRule declaratively maps incident text / archive tags to target agents,
// components, stage presets, or fast-path solo execution.
type SquadRoutingRule struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Enabled           bool     `json:"enabled"`
	Priority          int      `json:"priority,omitempty"`
	Keywords          []string `json:"keywords,omitempty"`
	Regex             string   `json:"regex,omitempty"`
	ArchiveTags       []string `json:"archive_tags,omitempty"`
	TargetAgentIDs    []string `json:"target_agent_ids,omitempty"`
	TargetComponents  []string `json:"target_components,omitempty"`
	ExcludeAgentIDs   []string `json:"exclude_agent_ids,omitempty"`
	StagePresetID     string   `json:"stage_preset_id,omitempty"`
	ForceFastPathSolo bool     `json:"force_fast_path_solo,omitempty"`
	Enforce           bool     `json:"enforce,omitempty"`
	ExtraInstructions string   `json:"extra_instructions,omitempty"`
}

// SquadStageBlueprint defines a reusable stage node in a squad's DAG blueprint.
// Stages sharing the same Group form one selectable preset pipeline.
type SquadStageBlueprint struct {
	ID           string   `json:"id"`
	Group        string   `json:"group,omitempty"`
	Title        string   `json:"title"`
	AgentID      string   `json:"agent_id"`
	Component    string   `json:"component,omitempty"`
	Instructions string   `json:"instructions"`
	DependsOn    []string `json:"depends_on,omitempty"`
	Optional     bool     `json:"optional,omitempty"`
}

// SquadDispatchOverrides captures per-job dispatch overrides provided when creating a task.
type SquadDispatchOverrides struct {
	DispatchMode     string   `json:"dispatch_mode,omitempty"`
	StagePresetID    string   `json:"stage_preset_id,omitempty"`
	RequireAgents    []string `json:"require_agents,omitempty"`
	ExcludeAgents    []string `json:"exclude_agents,omitempty"`
	TargetComponents []string `json:"target_components,omitempty"`
}

// AgentSquad is administrator-owned routing configuration, not an access grant.
type AgentSquad struct {
	ID                   string                 `json:"id"`
	Name                 string                 `json:"name"`
	Description          string                 `json:"description,omitempty"`
	Instructions         string                 `json:"instructions,omitempty"`
	ReportTemplate       string                 `json:"report_template,omitempty"`
	ReportDeliveryMode   string                 `json:"report_delivery_mode,omitempty"` // "", "inherit", "custom", "disabled"
	ReportDelivery       *ReportDeliveryPolicy  `json:"report_delivery,omitempty"`
	MemberIDs            []string               `json:"member_ids"`
	LeaderAgentID        string                 `json:"leader_agent_id"`
	SkillIDs             []string               `json:"skill_ids,omitempty"`
	WorkflowType         string                 `json:"workflow_type,omitempty"` // "generic" (default) | "diagnostic"
	DiagnosticCfg        *SquadDiagnosticConfig `json:"diagnostic_config,omitempty"`
	SchedulingPolicy     *SquadSchedulingPolicy `json:"scheduling_policy,omitempty"`
	MemberProfiles       []SquadMemberProfile   `json:"member_profiles,omitempty"`
	DispatchPolicy       *SquadDispatchPolicy   `json:"dispatch_policy,omitempty"`
	RoutingRules         []SquadRoutingRule     `json:"routing_rules,omitempty"`
	StageBlueprints      []SquadStageBlueprint  `json:"stage_blueprints,omitempty"`
	MaxConcurrentMembers int                    `json:"max_concurrent_members,omitempty"`
	MaxConcurrentJobs    int                    `json:"max_concurrent_jobs,omitempty"`
	Visibility           string                 `json:"visibility,omitempty"` // "", "workspace", "private", "restricted"
	AllowedUsers         []string               `json:"allowed_users,omitempty"`
	Owner                string                 `json:"owner,omitempty"`
}

func (s *AgentSquad) EffectiveWorkflowType() string {
	if s == nil || s.WorkflowType == "" {
		return "generic"
	}
	return s.WorkflowType
}

func (s *AgentSquad) EffectiveDiagnosticConfig() SquadDiagnosticConfig {
	if s == nil || s.DiagnosticCfg == nil {
		return DefaultSquadDiagnosticConfig()
	}
	cfg := *s.DiagnosticCfg
	if cfg.ClockSkewToleranceSec <= 0 {
		cfg.ClockSkewToleranceSec = 3
	}
	return cfg
}

func (s *AgentSquad) EffectiveDispatchMode() string {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.Mode == "" {
		return "leader_free"
	}
	return s.DispatchPolicy.Mode
}

func (s *AgentSquad) EffectiveRoutingStrategy() string {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.RoutingStrategy == "" {
		return "llm"
	}
	return s.DispatchPolicy.RoutingStrategy
}

func (s *AgentSquad) EffectiveMaxRounds() int {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.MaxRounds <= 0 {
		return 16
	}
	if s.DispatchPolicy.MaxRounds > 32 {
		return 32
	}
	return s.DispatchPolicy.MaxRounds
}

func (s *AgentSquad) EffectiveMaxAssignmentsPerRound() int {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.MaxAssignmentsPerRound <= 0 {
		return 16
	}
	if s.DispatchPolicy.MaxAssignmentsPerRound > 32 {
		return 32
	}
	return s.DispatchPolicy.MaxAssignmentsPerRound
}

func (s *AgentSquad) EffectiveMaxTotalStages() int {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.MaxTotalStages <= 0 {
		return 96
	}
	if s.DispatchPolicy.MaxTotalStages < 4 {
		return 4
	}
	if s.DispatchPolicy.MaxTotalStages > 128 {
		return 128
	}
	return s.DispatchPolicy.MaxTotalStages
}

func (s *AgentSquad) AllowsDynamicInvite() bool {
	if s == nil || s.DispatchPolicy == nil || s.DispatchPolicy.AllowDynamicInvite == nil {
		return true
	}
	return *s.DispatchPolicy.AllowDynamicInvite
}

func (s *AgentSquad) MemberProfile(agentID string) *SquadMemberProfile {
	if s == nil || agentID == "" {
		return nil
	}
	for i := range s.MemberProfiles {
		if s.MemberProfiles[i].AgentID == agentID {
			return &s.MemberProfiles[i]
		}
	}
	return nil
}

// SquadAssignment is a leader's next stage. Dependencies refer to request IDs
// within this batch; the Manager resolves and validates the DAG atomically.
type SquadAssignment struct {
	ArtifactIssueIDs []string `json:"artifact_issue_ids,omitempty"`
	RequestID        string   `json:"request_id"`
	AgentID          string   `json:"agent_id"`
	Component        string   `json:"component,omitempty"`
	Title            string   `json:"title"`
	Instructions     string   `json:"instructions"`
	DependsOn        []string `json:"depends_on,omitempty"`
	WindowStart      string   `json:"window_start,omitempty"`
	WindowEnd        string   `json:"window_end,omitempty"`
}

// SquadAcceptance is generated by the first leader turn and frozen thereafter.
type SquadAcceptance struct {
	Version  int                        `json:"version"`
	Status   string                     `json:"status"`
	Criteria []SquadAcceptanceCriterion `json:"criteria"`
	Checks   []SquadAcceptanceCheck     `json:"checks,omitempty"`
}
type SquadAcceptanceCriterion struct {
	ID           string `json:"id"`
	Description  string `json:"description"`
	Verification string `json:"verification"`
}
type SquadAcceptanceCheck struct {
	CriterionID      string                `json:"criterion_id"`
	Status           string                `json:"status"`
	Reason           string                `json:"reason"`
	EvidenceIssueIDs []string              `json:"evidence_issue_ids,omitempty"`
	EvidenceIDs      []string              `json:"evidence_ids,omitempty"`
	CausalLinks      []DiagnosisCausalLink `json:"causal_links,omitempty"`
	// Hashes are always computed by Manager, never trusted from a model.
	EvidenceHashes map[string]string `json:"evidence_hashes,omitempty"`
}
