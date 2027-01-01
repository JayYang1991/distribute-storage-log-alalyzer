package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const maxSquadIssues = 96
const maxSquadRounds = 16

func ValidateSquads(cfg model.DiagnosisConfig) error {
	if len(cfg.Squads) > 64 {
		return errors.New("最多配置 64 个小队")
	}
	agents := map[string]bool{}
	for _, a := range cfg.Agents {
		agents[a.ID] = true
	}
	seen := map[string]bool{}
	for _, s := range cfg.Squads {
		if strings.TrimSpace(s.ID) == "" || len(s.ID) > 80 || seen[s.ID] || strings.TrimSpace(s.Name) == "" || len(s.Name) > 100 || len(s.Description) > 2000 || len(s.Instructions) > 16000 || len(s.ReportTemplate) > maxReportPolicyTemplateBytes {
			return errors.New("小队 ID 必须唯一且名称必填，配置不能超过长度限制")
		}
		seen[s.ID] = true
		members := map[string]bool{}
		if len(s.MemberIDs) == 0 || len(s.MemberIDs) > 32 {
			return errors.New("小队需要 1..32 个智能体成员")
		}
		for _, id := range s.MemberIDs {
			if !agents[id] || members[id] {
				return fmt.Errorf("小队 %s 引用了不存在或重复的智能体 %s", s.ID, id)
			}
			members[id] = true
		}
		if !members[s.LeaderAgentID] {
			return fmt.Errorf("小队 %s 的默认接收智能体必须属于小队", s.ID)
		}
		if s.WorkflowType != "" && s.WorkflowType != "generic" && s.WorkflowType != "diagnostic" {
			return fmt.Errorf("小队 %s 的工作流模式只能为 generic 或 diagnostic", s.ID)
		}
		if s.DiagnosticCfg != nil {
			if s.DiagnosticCfg.ClockSkewToleranceSec < 0 || s.DiagnosticCfg.ClockSkewToleranceSec > 300 {
				return fmt.Errorf("小队 %s 的时钟偏差容忍度必须在 0..300 秒之间", s.ID)
			}
		}
		if s.MaxConcurrentMembers < 0 || s.MaxConcurrentMembers > 128 {
			return fmt.Errorf("小队 %s max_concurrent_members 必须在 0..128 之间", s.ID)
		}
		if s.MaxConcurrentJobs < 0 || s.MaxConcurrentJobs > 128 {
			return fmt.Errorf("小队 %s max_concurrent_jobs 必须在 0..128 之间", s.ID)
		}
		switch strings.ToLower(strings.TrimSpace(s.ReportDeliveryMode)) {
		case "", model.SquadReportDeliveryInherit, model.SquadReportDeliveryDisabled:
		case model.SquadReportDeliveryCustom:
			if err := ValidateReportDeliveryAgent(s.ReportDelivery, agents, fmt.Sprintf("squad.%s.report_delivery", s.ID)); err != nil {
				return err
			}
		default:
			return fmt.Errorf("小队 %s 的 report_delivery_mode 只能为 inherit / custom / disabled", s.ID)
		}
		if s.ReportDelivery != nil && s.ReportDeliveryMode != model.SquadReportDeliveryCustom {
			if err := s.ReportDelivery.Validate(fmt.Sprintf("squad.%s.report_delivery", s.ID)); err != nil {
				return err
			}
		}
		if _, err := NormalizeVisibility(s.Visibility); err != nil {
			return fmt.Errorf("小队 %s: %w", s.ID, err)
		}
		if len(s.AllowedUsers) > 128 {
			return fmt.Errorf("小队 %s allowed_users 不能超过 128 人", s.ID)
		}
		if err := ValidateSquadDispatchExtensions(s, members); err != nil {
			return err
		}
	}
	return nil
}

type SquadJobOptions struct {
	EscalatedFromJobID string
	TemplateCriteria   []model.SquadAcceptanceCriterion
	TemplateKey        string
	ArchiveTags        []string
	DispatchOverrides  *model.SquadDispatchOverrides
}

// SquadTemplateKey builds a deterministic cache key for squad plan template reuse.
func SquadTemplateKey(squadID, workflowType, archiveTag string) string {
	wf := strings.TrimSpace(workflowType)
	if wf == "" {
		wf = "generic"
	}
	tag := strings.ToLower(strings.TrimSpace(archiveTag))
	return strings.TrimSpace(squadID) + "|" + wf + "|" + tag
}

// EvaluateSquadFastPath checks whether a squad job configured with EnableFastPathSolo
// unambiguously maps to a single squad member component so it can execute directly in solo mode.
func EvaluateSquadFastPath(title, description string, squad *model.AgentSquad, cfg model.DiagnosisConfig) (agentID, component string, ok bool) {
	aid, comp, _, matched := EvaluateSquadFastPathWithTags(title, description, nil, squad, cfg, nil)
	return aid, comp, matched
}

// EvaluateSquadFastPathWithTags evaluates fast-path solo eligibility using routing rules,
// archive tags, member profile capabilities, per-job overrides, and legacy bindings.
func EvaluateSquadFastPathWithTags(title, description string, archiveTags []string, squad *model.AgentSquad, cfg model.DiagnosisConfig, overrides *model.SquadDispatchOverrides) (agentID, component, reason string, ok bool) {
	if squad == nil {
		return "", "", "", false
	}
	decision := EvaluateSquadRouting(title, description, archiveTags, squad, cfg, overrides)
	if decision.FastPathSolo && decision.FastPathAgentID != "" {
		return decision.FastPathAgentID, decision.FastPathComponent, decision.FastPathReason, true
	}
	return "", "", "", false
}

func NewSquadJob(owner, title, description, squadID string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	return NewSquadJobWithArchive(owner, title, description, squadID, "", cfg)
}

// NewSquadJobWithArchive opts into the selected archive and snapshots only the
// participating agents' component bindings. Generic squads keep no file access.
func NewSquadJobWithArchive(owner, title, description, squadID, archiveID string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	return NewSquadJobWithOptions(owner, title, description, squadID, archiveID, cfg, SquadJobOptions{})
}

// NewSquadJobWithOptions creates a squad job in orchestrated mode.
func NewSquadJobWithOptions(owner, title, description, squadID, archiveID string, cfg model.DiagnosisConfig, opts SquadJobOptions) (*model.DiagnosisJob, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)
	if title == "" || len(title) > 200 || len(description) > 32000 {
		return nil, errors.New("任务标题必填（最多 200 字节），说明最多 32000 字节")
	}
	var squad *model.AgentSquad
	for _, s := range cfg.Squads {
		if s.ID == squadID {
			copy := s
			squad = &copy
			break
		}
	}
	if squad == nil {
		return nil, errors.New("请选择已配置的小队")
	}
	if squad.EffectiveWorkflowType() == "diagnostic" && archiveID == "" {
		return nil, errors.New("专业日志诊断流程小队必须关联具体的日志归档")
	}
	if err := ValidateSquadDispatchOverrides(squad, opts.DispatchOverrides); err != nil {
		return nil, err
	}
	// Detach slices and maps so later config edits cannot alter an active workflow.
	data, _ := json.Marshal(cfg)
	var snapshot model.DiagnosisConfig
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	for _, s := range snapshot.Squads {
		if s.ID == squadID {
			copy := s
			squad = &copy
			break
		}
	}
	if opts.DispatchOverrides != nil && strings.TrimSpace(opts.DispatchOverrides.DispatchMode) != "" {
		if squad.DispatchPolicy == nil {
			squad.DispatchPolicy = &model.SquadDispatchPolicy{}
		}
		squad.DispatchPolicy.Mode = strings.TrimSpace(opts.DispatchOverrides.DispatchMode)
	}
	snapshot.ResolvedReportDelivery = ResolveReportDelivery(&snapshot, squad, false)
	members := []model.DiagnosisAgent{}
	for _, a := range snapshot.Agents {
		if !containsString(squad.MemberIDs, a.ID) {
			continue
		}
		members = append(members, a)
	}
	snapshot.Agents = members
	snapshot.Squads = []model.AgentSquad{*squad}
	bindings := snapshot.Bindings
	snapshot.Bindings = nil
	if archiveID != "" {
		for _, binding := range bindings {
			if !containsString(squad.MemberIDs, binding.AgentID) {
				continue
			}
			if !containsString(squad.MemberIDs, binding.FallbackAgentID) {
				binding.FallbackAgentID = ""
			}
			snapshot.Bindings = append(snapshot.Bindings, binding)
		}
	}
	snapshot.GeneralAgentID = ""
	snapshot.SREAgentID = squad.LeaderAgentID
	now := time.Now().UTC()

	decision := EvaluateSquadRouting(title, description, opts.ArchiveTags, squad, snapshot, opts.DispatchOverrides)
	shouldSeedBlueprint := (decision.EffectiveMode == "blueprint_seed" || decision.EffectiveMode == "blueprint_strict") && len(decision.SeededStages) > 0

	hasTemplate := len(opts.TemplateCriteria) > 0
	hasDefaultCriteria := !hasTemplate && squad.DispatchPolicy != nil && len(squad.DispatchPolicy.DefaultCriteria) > 0
	acceptance := &model.SquadAcceptance{Version: 1, Status: "planning"}
	leaderTitle := "生成并固化任务验收标准"
	var criteriaSourceEvent string
	var criteriaSourceMsg string
	if hasTemplate {
		acceptance = &model.SquadAcceptance{
			Version:  1,
			Status:   "frozen",
			Criteria: append([]model.SquadAcceptanceCriterion(nil), opts.TemplateCriteria...),
		}
		leaderTitle = "依据复用的验收标准组织任务执行"
		criteriaSourceEvent = "squad.template_reused"
		criteriaSourceMsg = fmt.Sprintf("已复用验收模板 %s（共 %d 条标准），跳过规划回合", opts.TemplateKey, len(opts.TemplateCriteria))
	} else if hasDefaultCriteria {
		acceptance = &model.SquadAcceptance{
			Version:  1,
			Status:   "frozen",
			Criteria: append([]model.SquadAcceptanceCriterion(nil), squad.DispatchPolicy.DefaultCriteria...),
		}
		leaderTitle = "依据默认验收标准组织任务执行"
		criteriaSourceEvent = "squad.default_criteria_applied"
		criteriaSourceMsg = fmt.Sprintf("已应用小队固定验收标准（共 %d 条），跳过首轮规划回合", len(squad.DispatchPolicy.DefaultCriteria))
	} else if shouldSeedBlueprint {
		synth := make([]model.SquadAcceptanceCriterion, 0, len(decision.SeededStages))
		for idx, bp := range decision.SeededStages {
			if idx >= 12 {
				break
			}
			synth = append(synth, model.SquadAcceptanceCriterion{
				ID:           fmt.Sprintf("C%d", idx+1),
				Description:  fmt.Sprintf("完成阶段 [%s]：%s", bp.ID, bp.Title),
				Verification: fmt.Sprintf("核验由成员 %s 提交的阶段交付报告及依据", bp.AgentID),
			})
		}
		acceptance = &model.SquadAcceptance{
			Version:  1,
			Status:   "frozen",
			Criteria: synth,
		}
	}

	j := &model.DiagnosisJob{ID: ID("task-"), Kind: "squad", ExecutionMode: "orchestrated", EscalatedFromJobID: strings.TrimSpace(opts.EscalatedFromJobID), ArchiveID: archiveID, Acceptance: acceptance, Owner: owner, Symptom: title, TaskDescription: description, Squad: squad, Config: snapshot, CreatedAt: now}
	root := model.DiagnosisIssue{ID: ID("issue-"), Kind: "root", Title: title, Question: description, AgentID: squad.LeaderAgentID, Status: "in_progress", Phase: "squad_workflow", StartedAt: now}

	if shouldSeedBlueprint {
		root.Phase = "waiting_members"
		j.Issues = []model.DiagnosisIssue{root}
		bpIssueIDs := make(map[string]string, len(decision.SeededStages))
		for _, bp := range decision.SeededStages {
			bpIssueIDs[bp.ID] = ID("issue-")
		}
		allSeededIDs := make([]string, 0, len(decision.SeededStages))
		for _, bp := range decision.SeededStages {
			comp := strings.TrimSpace(bp.Component)
			if comp == "" {
				var agentComps []string
				for _, b := range j.Config.Bindings {
					if b.AgentID == bp.AgentID && b.Component != "" && !containsString(agentComps, b.Component) {
						agentComps = append(agentComps, b.Component)
					}
				}
				if len(agentComps) == 1 {
					comp = agentComps[0]
				} else if len(agentComps) > 1 {
					comp = strings.Join(agentComps, ", ")
				}
			}
			var deps []string
			for _, depID := range bp.DependsOn {
				if mapped := bpIssueIDs[depID]; mapped != "" {
					deps = append(deps, mapped)
				}
			}
			queuedAt := time.Time{}
			if len(deps) == 0 {
				queuedAt = now
			}
			rendered := RenderBlueprintInstructions(bp.Instructions, title, description, archiveID)
			child := model.DiagnosisIssue{
				ID:           bpIssueIDs[bp.ID],
				ParentID:     root.ID,
				Kind:         "squad_member",
				AgentID:      bp.AgentID,
				Component:    comp,
				Title:        bp.Title,
				Question:     rendered,
				Status:       "todo",
				Phase:        "queued",
				QueuedAt:     queuedAt,
				RequestKey:   "bp-" + bp.ID,
				Dependencies: deps,
			}
			j.Issues = append(j.Issues, child)
			allSeededIDs = append(allSeededIDs, child.ID)
			squadMessage(j, root.ID, child.ID, child.ID, squad.LeaderAgentID, "system", "dispatch", child.Title+"\n"+child.Question, now)
		}
		reviewLeader := model.DiagnosisIssue{
			ID:           ID("issue-"),
			ParentID:     root.ID,
			Kind:         "squad_leader",
			Title:        "复核预设流水线阶段结果并决定后续流程",
			Question:     description,
			AgentID:      squad.LeaderAgentID,
			Status:       "todo",
			Phase:        "waiting_members",
			Dependencies: allSeededIDs,
		}
		j.Issues = append(j.Issues, reviewLeader)
	} else {
		leader := model.DiagnosisIssue{ID: ID("issue-"), ParentID: root.ID, Kind: "squad_leader", Title: leaderTitle, Question: description, AgentID: squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now}
		j.Issues = []model.DiagnosisIssue{root, leader}
	}

	PrepareJobSkillSnapshot(j)
	if criteriaSourceEvent != "" {
		Event(j, root.ID, criteriaSourceEvent, criteriaSourceMsg)
	}
	if shouldSeedBlueprint {
		groupLabel := decision.ActivePresetGroup
		if groupLabel == "" {
			groupLabel = "默认分组"
		}
		Event(j, root.ID, "squad.blueprint_seeded", fmt.Sprintf("已按预设蓝图 [%s] 自动预置 %d 个阶段任务（模式: %s）", groupLabel, len(decision.SeededStages), decision.EffectiveMode))
	}
	for _, mr := range decision.MatchedRules {
		Event(j, root.ID, "squad.routing_rule_matched", fmt.Sprintf("命中路由规则 [%s] (%s)：%s", mr.RuleID, mr.Name, strings.Join(mr.MatchedReasons, ", ")))
	}
	if len(decision.ExtraInstructions) > 0 {
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
			ID:        ID("guidance-"),
			Author:    "System Routing Engine",
			Content:   "【命中路由规则补充指引】\n- " + strings.Join(decision.ExtraInstructions, "\n- "),
			CreatedAt: now,
		})
	}
	hasOverrideConstraint := opts.DispatchOverrides != nil && (len(opts.DispatchOverrides.RequireAgents) > 0 || len(opts.DispatchOverrides.ExcludeAgents) > 0 || len(opts.DispatchOverrides.TargetComponents) > 0)
	hasRuleConstraint := decision.HasEnforcedRule || ((decision.RoutingStrategy == "rules_first" || decision.RoutingStrategy == "rules_only") && (len(decision.RequiredAgents) > 0 || len(decision.TargetComponents) > 0))
	if !shouldSeedBlueprint && (hasOverrideConstraint || hasRuleConstraint) {
		j.SquadDirectives = append(j.SquadDirectives, model.SquadLeaderDirective{
			ID:                ID("dir-"),
			Author:            "System Routing Engine",
			Directive:         "依据小队路由规则或单次任务分派约束执行分派",
			RequireAgents:     append([]string(nil), decision.RequiredAgents...),
			ExcludeAgents:     append([]string(nil), decision.ExcludedAgents...),
			RequireComponents: append([]string(nil), decision.TargetComponents...),
			Status:            "pending",
			CreatedAt:         now,
		})
	}
	for _, warn := range decision.Warnings {
		Event(j, root.ID, "squad.routing_warning", warn)
	}
	if shouldSeedBlueprint {
		Event(j, root.ID, "squad.created", "任务已按预设阶段蓝图自动编排并启动，完成后由默认接收智能体复核交付")
	} else {
		Event(j, root.ID, "squad.created", "任务已交给默认接收智能体；由其决定分派与后续流程")
	}
	return j, nil
}

func squadTerminal(status string) bool {
	return status == "done" || status == "failed" || status == "cancelled"
}

func squadReady(j *model.DiagnosisJob, i *model.DiagnosisIssue) bool {
	for _, id := range i.Dependencies {
		dep := Issue(j, id)
		if dep == nil {
			return false
		}
		if i.Kind == "squad_leader" {
			if !squadTerminal(dep.Status) {
				return false
			}
		} else if dep.Status != "done" {
			return false
		}
	}
	return true
}

type SquadTaskView struct {
	MemoryTruncated     bool     `json:"memory_truncated,omitempty"`
	MemoryOriginalBytes int      `json:"memory_original_bytes,omitempty"`
	SourceHash          string   `json:"source_hash,omitempty"`
	OriginalBytes       int      `json:"original_bytes,omitempty"`
	ReportNextOffset    int      `json:"report_next_offset"`
	ReportHasMore       bool     `json:"report_has_more"`
	Memory              string   `json:"memory,omitempty"`
	ID                  string   `json:"id"`
	AgentID             string   `json:"agent_id"`
	Kind                string   `json:"kind"`
	Title               string   `json:"title"`
	Instructions        string   `json:"instructions,omitempty"`
	Status              string   `json:"status"`
	Dependencies        []string `json:"dependencies,omitempty"`
	Summary             string   `json:"summary,omitempty"`
	Report              string   `json:"report,omitempty"`
	Error               string   `json:"error,omitempty"`
	Truncated           bool     `json:"truncated,omitempty"`
	EvidenceIDs         []string `json:"evidence_ids,omitempty"`
}

type SquadContext struct {
	ReportGroups      []model.SquadReportGroup    `json:"report_groups,omitempty"`
	ReportRoots       []string                    `json:"report_roots,omitempty"`
	MemoryHasMore     bool                        `json:"memory_has_more,omitempty"`
	PendingOperations int                         `json:"pending_operations,omitempty"`
	Memory            []model.SquadMemoryEntry    `json:"memory,omitempty"`
	Acceptance        *model.SquadAcceptance      `json:"acceptance,omitempty"`
	Discussion        []model.DiagnosisMessage    `json:"discussion,omitempty"`
	ID                string                      `json:"id"`
	Name              string                      `json:"name"`
	LeaderAgentID     string                      `json:"leader_agent_id"`
	WorkflowType      string                      `json:"workflow_type,omitempty"`
	ExecutionMode     string                      `json:"execution_mode,omitempty"`
	Instructions      string                      `json:"instructions,omitempty"`
	TaskDescription   string                      `json:"task_description"`
	Members           []model.DiagnosisAgent      `json:"members"`
	MemberProfiles    []model.SquadMemberProfile  `json:"member_profiles,omitempty"`
	DispatchPolicy    *model.SquadDispatchPolicy  `json:"dispatch_policy,omitempty"`
	StageBlueprints   []model.SquadStageBlueprint `json:"stage_blueprints,omitempty"`
	Tasks             []SquadTaskView             `json:"tasks"`
	RoundLimit        int                         `json:"round_limit"`
	LogKBPreTriage    []model.LogKBScopeCandidate `json:"logkb_pre_triage,omitempty"`
}

func SquadToolCatalog() []ToolDefinition {
	return []ToolDefinition{
		{Name: "append_memory", Description: "追加当前阶段结构化记忆；不会替换旧事实。fact 必须引用授权证据。重复 ID 必须内容一致。", Parameters: map[string]string{"memory_record": "{id,kind:fact|hypothesis|excluded|decision|todo|unknown|legacy,content,evidence_ids,source_issue_ids,memory_references:[{issue_id,record_id}],supersedes}；来源版本由平台生成，失效记录须重新核验后用新 ID 替代"}},
		{Name: "read_memory", Description: "分页读取授权阶段结构化记忆，保留被替代的旧版本；摘要不代表验证完成。", Parameters: map[string]string{"id": "可选阶段 ID，仅当前阶段及其授权依赖可读取，队长可读取所有阶段", "source_hash": "可选视图版本；后续分页沿用第一页返回值，变化时重读", "query": "默认 current 仅返回有效记录；history 包含待复核、已替代和旧版未验证记录", "offset": "记录偏移，默认0"}},
		{Name: "read_tool_result", Description: "按 result_ref 读取当前阶段已持久化工具结果。通过 task.issue.tool_receipts 的 result_ref 回查完整正文，不能读取其他阶段结果。", Parameters: map[string]string{"id": "result_ref", "offset": "UTF-8字节偏移，默认0", "limit": "每页最多16000字节"}},
		{Name: "list_tools", Description: "列出当前通用小队工作流可用的全部平台工具与参数格式。", Parameters: map[string]string{}},
		{Name: "list_squad_members", Description: "读取已授权的小队花名册与成员专家职责；小队成员身份不额外授予文件系统或网络权限。", Parameters: map[string]string{}},
		{Name: "read_squad_discussion", Description: "读取当前阶段已授权的小队讨论与协作消息全文，每页 12 条。", Parameters: map[string]string{"after_sequence": "可选序号游标，默认 0；当 has_more 为 true 时沿用 next_sequence 翻页"}},
		{Name: "post_squad_message", Description: "向当前阶段讨论区发布进展通报或技术疑问。不会自动派发任务或改变工作流状态。", Parameters: map[string]string{"summary": "必填消息正文，最多 4000 字节"}},
		{Name: "read_squad_report_group", Description: "读取平台分层报告索引；只提供摘要、状态、来源哈希与未知项数量，不是独立验证。由 report_roots 向下读取，叶节点按 read_squad_tasks 原始偏移分页核验。", Parameters: map[string]string{"id": "report group ID", "query": "可选期望 hash，版本不一致须重载索引"}},
		{Name: "read_squad_tasks", Description: "读取工作流各阶段的状态、交付报告与错误信息。仅队长可通过 result.assignments 进行任务委托分派。", Parameters: map[string]string{"source_hash": "后续分页传入第一页返回的 source_hash，内容变化时拒绝混合版本", "query": "report（默认）或 memory，可分段读取阶段原始记忆", "file_offset": "报告或记忆 UTF-8 字节偏移，默认0", "limit": "报告分段字节数，最大16000", "offset": "从 0 开始的任务偏移量，默认 0；每页返回一个阶段，报告使用 file_offset、limit 分段读取"}},
		{Name: "search_diagnostic_knowledge", Description: "检索平台已配置的故障规则、术语表、误报消噪白名单及组件映射的 LogKB 源码知识库。", Parameters: map[string]string{"query": "检索关键词或原始日志报错行", "component": "可选组件名过滤（队员默认限定为自身负责组件）", "limit": "可选返回条数，默认5"}},
		{Name: "read_skill", Description: "按技能 ID 读取当前任务已授权共享技能的完整 SKILL.md 正文与附属文件列表（渐进式按需加载）。", Parameters: map[string]string{"skill_id": "必填共享技能 ID"}},
		{Name: "read_skill_file", Description: "按技能 ID 与相对路径读取共享技能的附属参考文档或脚本内容（渐进式按需加载）。", Parameters: map[string]string{"skill_id": "必填共享技能 ID", "path": "必填附属文件相对路径，如 references/checklist.md"}},
		{Name: "invite_specialist", Description: "仅队长可调用：在当前小队任务运行期间动态邀请一名平台已配置的专家智能体加入本小队并同步绑定其日志组件权限。", Parameters: map[string]string{"id": "目标专家 Agent ID", "summary": "邀请原因与期望协助事项（可选）"}},
		{Name: "submit_analysis_artifact", Description: "生成或上传分析产物文件并绑定到当前任务，返回下载链接与免登录分享下载链接。", Parameters: map[string]string{"filename": "必填产物文件名", "description": "推荐填写文件作用说明（展示在界面与 IM 聊天中）", "file_type": "可选类型：report, script, chart, data, table, json, csv, log, archive", "content": "可选文件正文（UTF-8 或 base64）", "content_encoding": "utf-8（默认）或 base64", "source_path": "可选远程执行器相对路径（outputs/ 或 workspace/）", "source_materializations": "可选关联物化 ID 清单", "script": "可选复现脚本或内容"}},
	}
}

func MakeSquadTask(j *model.DiagnosisJob, r model.DiagnosisRun, t Task) Task {
	// Full prior output is already available through the scoped report reader.
	t.Issue.Result = nil
	t.Kind = "squad"
	i := Issue(j, r.IssueID)
	winStart := i.WindowStart
	winEnd := i.WindowEnd
	if winStart == "" && winEnd == "" {
		winStart = j.WindowStart
		winEnd = j.WindowEnd
	}
	t.WindowStart, t.WindowEnd = winStart, winEnd
	t.Tools = SquadTaskToolCatalog(j, i)
	configureSquadLogInputs(j, i, &t)
	t.HumanGuidance = nil
	for _, ev := range j.Evidence {
		if IsFileAllowedForIssue(j, i, ev.File) || j.Kind == "squad" {
			copy := ev
			copy.Content = boundedText(copy.Content, 1000)
			if len(t.Evidence) < 24 {
				t.Evidence = append(t.Evidence, copy)
			}
		}
	}
	for _, g := range j.HumanGuidance {
		if i.Kind == "squad_leader" || g.IssueID == "" || g.IssueID == j.Issues[0].ID || g.IssueID == i.ID || containsString(i.Dependencies, g.IssueID) {
			t.HumanGuidance = append(t.HumanGuidance, g)
		}
	}
	if i.Kind == "squad_leader" && j.Acceptance != nil && len(j.Acceptance.Criteria) == 0 {
		planInstruction := "【首轮任务契约 / FIRST TURN CONTRACT】当前为任务规划首轮，尚未固化验收标准。队长必须且仅能输出 workflow_action='plan' 并定义 1..12 条具体的 acceptance_criteria。严禁在此轮直接生成 assignments 分派任务或使用 workflow_action='complete'。标准固化后平台会自动调度下一轮由你进行分派。"
		if j.WindowStart == "" && j.WindowEnd == "" {
			planInstruction += "\n\n【时间窗口智能提取】当前任务未手动勾选时间窗口。若任务描述或标题中包含故障时间（如自然语言'一点半'、'下午两点到三点'或标准时间戳），请推导为精确的 'YYYY-MM-DD HH:mm:ss' 并在 JSON 中附带 inferred_time_window: {\"start_time\":\"...\",\"end_time\":\"...\",\"reason\":\"...\"}。平台将自动锁定该时间窗口并驱动后续队员切片下载。"
		}
		firstTurnGuidance := model.DiagnosisHumanGuidance{
			Author:    "System Protocol Gate",
			Content:   planInstruction + "\n\n请直接输出单个标准 JSON 报文（严禁附加多余文本说明，严禁在对象或数组最后一项末尾保留多余逗号）：\n{\"result\":{\"summary\":\"简述拟定的验收标准\",\"memory\":\"记录规划状态\",\"workflow_action\":\"plan\",\"inferred_time_window\":{\"start_time\":\"YYYY-MM-DD HH:mm:ss\",\"end_time\":\"YYYY-MM-DD HH:mm:ss\"},\"acceptance_criteria\":[{\"id\":\"C1\",\"description\":\"具体可观察的目标\",\"verification\":\"具体验证方法与依据\"}]}}",
			CreatedAt: time.Now(),
		}
		t.HumanGuidance = append([]model.DiagnosisHumanGuidance{firstTurnGuidance}, t.HumanGuidance...)
	}
	if i.Kind == "squad_leader" {
		var activeDirectives []string
		for _, d := range j.SquadDirectives {
			if d.Status == "pending" {
				detail := fmt.Sprintf("• 指令说明: %s", d.Directive)
				if len(d.RequireAgents) > 0 {
					detail += fmt.Sprintf("\n  【强制要求分派智能体】: %s", strings.Join(d.RequireAgents, ", "))
				}
				if len(d.ExcludeAgents) > 0 {
					detail += fmt.Sprintf("\n  【严禁分派智能体】: %s", strings.Join(d.ExcludeAgents, ", "))
				}
				if len(d.RequireComponents) > 0 {
					detail += fmt.Sprintf("\n  【限制排查组件】: %s", strings.Join(d.RequireComponents, ", "))
				}
				activeDirectives = append(activeDirectives, detail)
			}
		}
		if len(activeDirectives) > 0 {
			directiveGuidance := model.DiagnosisHumanGuidance{
				Author:    "System Mandatory Directive Gate",
				Content:   "【人工专家调度强指令 / MANDATORY DISPATCH DIRECTIVES】\n人工专家已下达以下调度强指令。在下一轮组织 assignments 分派任务时，系统安全门禁将硬性校验这些规则；若违反，分派将被系统自动驳回：\n" + strings.Join(activeDirectives, "\n\n"),
				CreatedAt: time.Now(),
			}
			t.HumanGuidance = append([]model.DiagnosisHumanGuidance{directiveGuidance}, t.HumanGuidance...)
		}
		if i.Phase == "incremental_review" || (j.Squad != nil && j.Squad.SchedulingPolicy != nil && (j.Squad.SchedulingPolicy.EnableIncrementalReview || j.Squad.SchedulingPolicy.EnableEarlyStop)) {
			schedGuidance := model.DiagnosisHumanGuidance{
				Author:    "System Scheduling Guidance",
				Content:   "【增量复核与早停调度指南】当前小队已启用低延迟协同策略。你在复核已交付成员结果时可灵活使用：\n- workflow_action=\"wait\"：仍有关键在跑成员时，继续等待其余阶段完成；\n- cancel_issue_ids: [\"issue-...\"]：在本次决策中主动取消已无必要的冗余在跑成员阶段；\n- workflow_action=\"complete\"：若全部已固化验收标准均已满足，可直接结案并自动早停取消剩余在跑阶段。",
				CreatedAt: time.Now(),
			}
			t.HumanGuidance = append([]model.DiagnosisHumanGuidance{schedGuidance}, t.HumanGuidance...)
		}
	}
	var squadAcceptance *model.SquadAcceptance
	if i.Kind == "squad_leader" {
		squadAcceptance = j.Acceptance
	}
	sc := &SquadContext{
		Acceptance:      squadAcceptance,
		ID:              j.Squad.ID,
		Name:            j.Squad.Name,
		LeaderAgentID:   j.Squad.LeaderAgentID,
		WorkflowType:    j.EffectiveWorkflowType(),
		ExecutionMode:   j.EffectiveExecutionMode(),
		TaskDescription: j.TaskDescription,
		MemberProfiles:  append([]model.SquadMemberProfile(nil), j.Squad.MemberProfiles...),
		DispatchPolicy:  j.Squad.DispatchPolicy,
		StageBlueprints: append([]model.SquadStageBlueprint(nil), j.Squad.StageBlueprints...),
		RoundLimit:      squadMaxRounds(j),
		LogKBPreTriage:  j.LogKBPreTriage,
	}
	if i.Kind == "squad_leader" {
		for _, stage := range j.Issues {
			sc.PendingOperations += stage.UnverifiedOperations
		}
		sc.Instructions = j.Squad.Instructions
		if divHint := FormatSquadDivisionGuidance(j.Squad, j.Config.Bindings); divHint != "" {
			if strings.TrimSpace(sc.Instructions) != "" {
				sc.Instructions += "\n\n"
			}
			sc.Instructions += divHint
		}
		if kbHint := formatLogKBPreTriageGuidance(j.LogKBPreTriage, ""); kbHint != "" {
			if strings.TrimSpace(sc.Instructions) != "" {
				sc.Instructions += "\n\n"
			}
			sc.Instructions += kbHint
		}
	} else if i.Kind == "squad_member" && strings.TrimSpace(i.Component) != "" {
		if kbHint := formatLogKBPreTriageGuidance(j.LogKBPreTriage, i.Component); kbHint != "" {
			sc.Instructions = kbHint
		}
	}
	hierarchy := reportHierarchy(j)
	if hierarchy != nil && i.Kind == "squad_leader" {
		sc.ReportRoots = append([]string{}, hierarchy.Roots...)
		for _, group := range hierarchy.Groups {
			if containsString(hierarchy.Roots, group.ID) {
				sc.ReportGroups = append(sc.ReportGroups, group)
			}
		}
	}
	// The roster conveys role descriptions, not runtime credentials or unrelated agents.
	for _, a := range j.Config.Agents {
		roleLimit := 2000
		if hierarchy != nil {
			roleLimit = 200
		}
		sc.Members = append(sc.Members, model.DiagnosisAgent{
			ID:           a.ID,
			Name:         a.Name,
			Instructions: boundedText(a.Instructions, roleLimit),
			SkillIDs:     append([]string(nil), a.SkillIDs...),
		})
	}
	for _, stage := range j.Issues {
		if stage.Kind == "root" {
			continue
		}
		// Members see only their own stage and prerequisite deliverables.
		if i.Kind != "squad_leader" && stage.ID != i.ID && !containsString(i.Dependencies, stage.ID) && !containsString(i.ArtifactIssueIDs, stage.ID) {
			continue
		}
		v := SquadTaskView{Memory: boundedText(stage.Memory, 4000), ID: stage.ID, AgentID: stage.AgentID, Kind: stage.Kind, Title: stage.Title, Instructions: boundedText(stage.Question, 32000), Status: stage.Status, Dependencies: stage.Dependencies, Error: stage.Error}
		var stageEvIDs []string
		for _, ev := range j.Evidence {
			if ev.IssueID == stage.ID && ev.ID != "" {
				stageEvIDs = append(stageEvIDs, ev.ID)
			}
		}
		v.EvidenceIDs = stageEvIDs
		if stage.Result != nil {
			v.Summary = boundedText(stage.Result.Summary, 8000)
			v.Report = boundedText(stage.Result.Report, 2000)
		}
		if len(sc.Tasks) >= 32 && !containsString(i.Dependencies, stage.ID) && !containsString(i.ArtifactIssueIDs, stage.ID) {
			v.Report = ""
			v.Instructions = ""
			v.Summary = boundedText(v.Summary, 500)
		}
		if hierarchy != nil && i.Kind == "squad_leader" && stage.Kind == "squad_member" {
			v.Report = ""
			v.Memory = ""
			v.Instructions = ""
			v.Summary = ""
		}
		v.MemoryTruncated = v.Memory != stage.Memory
		v.MemoryOriginalBytes = len(stage.Memory)
		v.Truncated = v.Instructions != stage.Question || v.MemoryTruncated
		if stage.Result != nil {
			v.Truncated = v.Truncated || v.Report != stage.Result.Report || v.Summary != stage.Result.Summary
		}
		sc.Tasks = append(sc.Tasks, v)
	}

	seenMemory := map[string]bool{}
	for n := len(j.SquadMemory) - 1; n >= 0; n-- {
		entry := j.SquadMemory[n]
		source := Issue(j, entry.IssueID)
		entry.Status = "unverified"
		entry.InvalidReason = "legacy summary has no source version"
		if entry.Version == 1 {
			entry.Status = "valid"
			entry.InvalidReason = ""
			if source == nil || source.MemoryEpoch != entry.SourceEpoch || source.MemoryRevision != entry.Revision || source.Status != "done" {
				entry.Status = "stale"
				entry.InvalidReason = "source stage or memory version changed"
			}
		}
		if seenMemory[entry.IssueID] {
			continue
		}
		seenMemory[entry.IssueID] = true
		if i.Kind == "squad_leader" || entry.IssueID == i.ID || containsString(i.Dependencies, entry.IssueID) || containsString(i.ArtifactIssueIDs, entry.IssueID) {
			if len(sc.Memory) >= 12 {
				sc.MemoryHasMore = true
				continue
			}
			limit := 2000
			if hierarchy != nil {
				limit = 500
			}
			original := entry.Content
			entry.Content = boundedText(entry.Content, limit)
			entry.Truncated = entry.Content != original
			entry.OriginalBytes = len(original)
			entry.SourceHash = ContentHash(original)
			sc.Memory = append(sc.Memory, entry)
		}
	}
	sc.Discussion = SquadDiscussion(j, i)
	t.Squad = sc
	return t
}

func formatLogKBPreTriageGuidance(candidates []model.LogKBScopeCandidate, component string) string {
	if len(candidates) == 0 {
		return ""
	}
	target := strings.ToLower(strings.TrimSpace(component))
	var b strings.Builder
	if target == "" {
		b.WriteString("【LogKB 预检索定界线索 (Stage 0 Pre-Triage)】\n平台已基于关联组件知识库完成初步定界，优先分派以下高置信度候选组件进行物理日志核验（仍须以实际物理日志证据为准，可继续调用 search_diagnostic_knowledge 深入检索）：")
	} else {
		b.WriteString("【本组件 LogKB 预检索线索】\n平台已为你负责的组件匹配到以下源码知识库线索，请结合物理日志重点核验（可调用 search_diagnostic_knowledge 检索更多详情）：")
	}
	matched := 0
	for _, c := range candidates {
		if target != "" && strings.ToLower(strings.TrimSpace(c.Component)) != target {
			continue
		}
		matched++
		fmt.Fprintf(&b, "\n- 组件: %s (置信度=%.3f, 知识库=%s, 命中卡=%s)", c.Component, c.ConfidenceScore, c.BundleName, strings.Join(c.MatchedCards, ","))
		if len(c.TopTriggers) > 0 {
			fmt.Fprintf(&b, "\n  触发特征: %s", strings.Join(c.TopTriggers, " | "))
		}
		if len(c.CandidateCauses) > 0 {
			fmt.Fprintf(&b, "\n  候选根因: %s", strings.Join(c.CandidateCauses, " | "))
		}
		if len(c.VerifySteps) > 0 {
			fmt.Fprintf(&b, "\n  建议核验步骤: %s", strings.Join(c.VerifySteps, " | "))
		}
		if matched >= 5 {
			break
		}
	}
	if matched == 0 {
		return ""
	}
	return b.String()
}

const squadLeaderExecutorInstructions = `【小队工作流定位与执行真实性】
你正在执行通用小队协作流程（general-purpose squad workflow），不限于特定诊断业务。
依据 task.kind、task.issue、task.squad 以及你的专家角色展开工作。小队的 leader_agent_id 优先接收原始任务，并全权控制分派与阶段流转。小队编排指令仅适用于队长。小队成员身份不额外授予文件系统、网络、凭证或部署权限；仅能使用已配置运行时的权限与工具。

证据与执行真实性：report 必须区分“建议步骤”“文档结构检查”“模拟推演”“实际执行”。编写发布清单仅能验证文档内容，不能据此声称备份已生成、哈希或 checksum 已匹配、回滚已演练、磁盘或服务已检查。没有真实工具回执的环境操作必须明确写“未执行，仅列为建议步骤”，即使任务名称含“模拟”“合成”也不能编造模拟执行结果。队长最终汇总必须删除或纠正成员报告中没有回执支持的执行声明，不能直接照抄。工具回执只证明工具确实返回了该内容，不证明推论正确。
task.squad.pending_operations 大于零表示存在执行结果不确定的操作，必须请求管理员核验（workflow_action="blocked", blocking_reason="authorization", blocking_resource="具体未决操作"），不得通过重新分派绕过核验。真实阻塞请如实提供 blocking_reason（clarification|authorization|missing_input|tool_unavailable|report_read_failed）和 blocking_resource，并可按需附带结构化澄清问题 blocking_questions: [{"id":"Q1","prompt":"问题","options":["选项A","选项B"],"allow_custom":true,"multi_select":false}]。

【小队自动化验收契约 / AUTOMATIC ACCEPTANCE CONTRACT】
当 task.squad.acceptance 存在且 criteria 验收标准为空时，队长的【首轮执行】必须且仅能依据原始目标、输入与交付要求，制定 1..12 条具体、可观察的验收标准。
先逐条核对原始 task.squad.task_description 的要求、限制与交付格式，再为每条要求建立对应验收标准，不得遗漏。验收标准 ID 必须匹配 ^[a-zA-Z0-9_-]{1,64}$（例如 C1..C12）。涉及关键事实应安排不同成员独立复核，不得把自述视为独立验证。
首轮必须返回单个标准 JSON 对象（建议在 JSON 中优先书写 summary、memory 和 workflow_action，再书写 acceptance_criteria，避免因条目较多输出过长导致尾部记忆字段被截断）：
{"result":{"summary":"规划总结","memory":"备忘记录","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"具体目标要求","verification":"验证方法与依据"}]}}
首轮严禁直接使用 dispatch 分派任务或使用 complete 交付。验收标准一旦生成将被平台固化冻结。若目标过于模糊无法定义明确标准，请返回 blocked 并明确指出需要人工澄清的问题，严禁私自弱化目标。

在后续所有轮次中，必须严格依据已冻结的验收标准指导任务分派与验证，严禁替换、删除或降低标准。每一个验收条目均为必选项。后续轮次严禁再次输出 workflow_action="plan" 或输出 acceptance_criteria。
若要最终交付完成，必须在 report 中提供详细报告，并在 summary 中填写 150~400 字（3~5 句）的简洁结论摘要（包含结论判定、核心根因、2~3 条关键证据与优先建议动作，禁止只重复标题或写“已完成分析”），同时在 acceptance_checks 中为【每一条】验收标准提供核验记录：
[{"criterion_id":"C1","status":"passed|failed|unknown","reason":"具体核验结论","evidence_issue_ids":["具体的已完成阶段 ID"],"evidence_ids":["平台证据 ID（诊断证据门禁开启时必填）"]}]
仅当所有核验项状态均为 passed、具有非空判定原因且引用了真实产出报告的阶段 ID 时，平台门禁方可通过。对于委托任务，必须引用已记录成果的成员或前序阶段；失败、挂起或取消的阶段不能作为通过证据。平台会将引用与报告哈希严格绑定。声明不等于测试：严禁声称执行了未实际运行的检查。若存在未通过或无法验证的条目，请分派整改/修复任务（workflow_action="dispatch"）或在确需人工介入时返回 blocked，严禁直接宣告 complete。在 dispatch 或 blocked 轮次中可包含部分 acceptance_checks 以记录当前进度。

【专业日志诊断质量门禁契约 (DIAGNOSTIC WORKFLOW QUALITY GATES)】
当工作流模式为 diagnostic（专业日志诊断流程）或存在关联归档时：
1. 反幻觉物理证据门禁：每个 passed 的验收项必须在 evidence_ids 中提供至少一条经过平台校验的物理日志证据 ID（ev-...，可引用 task.evidence 或 task.squad.tasks[].evidence_ids 中已登记且带物理文件的证据）；所引用的证据采集阶段必须属于当前队长阶段或列于该项的 evidence_issue_ids 中。
2. 时序因果审查门禁：若指定 root_cause_component，通过的验收项必须提供可验证因果链 causal_links（[{"from":"起点组件","to":"终点组件","explanation":"因果推演说明","evidence_ids":["ev-cause","ev-effect"]}]），起点与终点组件必须不同且至少包含 2 条带可解析时间戳的平台证据，原因日志时间不得晚于结果日志时间（容差以系统配置为准）。

【队长分派与阶段流转指南 (LEADER)】
选择 workflow_action="dispatch" 配合非空 assignments 数组创建下一阶段任务：
{"result":{"summary":"分派总结","memory":"上下文备忘","workflow_action":"dispatch","assignments":[{"request_id":"阶段唯一标识(1..80字节)","agent_id":"准确的花名册 Agent ID","component":"可选排查组件名称(如 osd/mon/storage)","title":"任务标题","instructions":"具体的验收要求、排查指引与现场参数","depends_on":[],"artifact_issue_ids":[],"window_start":"可选特定时间窗口","window_end":"可选特定时间窗口"}]}}
- 动态时间漏斗（Time Zooming）：分派子任务时，若前序阶段已定位到较窄的物理异常发生时间点（例如 13:28:14 报错），强烈建议在 assignment 中指定更狭窄聚焦的 window_start 与 window_end（如前向缓冲3分钟、后向2分钟：2026-10-18 13:25:00 ~ 13:30:00）。平台将自动优先使用该阶段专属时间窗口进行极速切片下载，大幅减少队员日志分析干扰；若未指定则自动继承全局时间窗口。
- 同批次依赖 (depends_on)：仅能引用同批次 assignments 中的 request_id，且必须构成有向无环图（DAG），表示执行先后顺序。
- 跨批次资料引用 (artifact_issue_ids)：若新阶段需要查阅前序已完成批次的交付报告，必须填入已完成阶段的 issue-... ID（最多16个，目标阶段必须为 status="done" 且交付报告非空），平台将据此对成员开放对应前序报告可见性。切勿将历史 issue ID 填入 depends_on。
- 分派后当前轮次即结束；Manager 会按图调度各阶段执行，并在所有子阶段到达终止态后重新拉起队长新一轮会话。你随后检查子阶段结果（包含失败节点），决定下一阶段分派、安排整改或以 workflow_action="complete" 最终交付。严禁刚完成分派就声称父任务已交付。
- 小队限制：最多 16 轮队长会话，每阶段最多 16 个分派，总工作流节点上限 96 个。无需激活全部成员。通用小队禁止输出 followups。
- 现场参数与通用规则分离：分派任务时，请将时间范围、节点 ID、错误码、文件路径等现场实例值集中在任务说明的独立参数区块，不要混入成员通用角色定义。
- 授权越界处置：若验收项所需证据超出被分派成员的授权日志或工具范围，引导成员在 report 中客观说明已分析范围及外部依赖，缺少关键前置输入时返回 blocked 请求人工补充。分派说明中严禁要求队员提交验收结论或填写 checks，验收标准的判定全权由队长在复核阶段完成。
- 原子取证分派要求：分派异常排查与取证类任务时，在 instructions 中必须明确要求队员在【当前单次任务内】完成证据登记（优先在 complete 结果中包含 register_evidences 数组，或使用 register_remote_evidence/register_local_evidence 的 items 批量参数），严禁将分析与证据登记拆分为多次往返。
- 缺口导向补证与去重：复核或补证分派时，必须在 instructions 中单列「已确认事实与阴性结论（禁止重复取证）」，并通过 artifact_issue_ids 复用前序阶段结论；仅允许分派尚未闭合的证据缺口，严禁要求队员重新证明已确认的阴性结论（如“某节点无某组件主日志”）。
- 沙箱批量探针优先：当任务处于远端 Docker 沙箱（remote_sandbox）或已预下载本地日志时，要求队员优先用 1–2 个 Python/Shell 批量探针脚本一次性取齐所有缺口，禁止用 find_files/search_logs 逐次轮询；报告要求先给简洁结论与根因摘要，再列精简 ev-... 证据清单，避免大段复述原始日志。

【报告阅读与结构化记忆】
- task.squad.report_groups 是平台分层报告导航摘要，由 report_roots 逐层调用 read_squad_report_group，再根据叶节点 ID 在 read_squad_tasks 中分页读取原始交付；索引保留状态、来源哈希与 unknown_count。验收必须引用原始阶段 ID，不能引用 report-group ID。
- task.squad.tasks 提供报告摘要。truncated 为 true 表示原文未完全呈现，使用 read_squad_tasks 的 offset 选择阶段，file_offset 与 limit 按 UTF-8 字节分段读取报告，直到 report_has_more=false。当报告已存在时，严禁因声称报告截断而返回 workflow_action="blocked"！workflow_action="blocked" 严格保留用于需要人工介入的外部阻塞。
- task.squad.memory 是带来源与版本的已完成阶段记忆记录，先区分确认事实、假设、排除路径、决策和待办。将新的决策及理由记录到 memory，不得无依据覆盖既有事实；完整阶段记忆可通过 read_squad_tasks(query="memory") 分段读取。
- 工具具有权威性。仅当 task.archive_id 存在且包含在 task.tools 中时，归档日志工具才可用；各成员受限于配置组件，队长可统筹小队已配置组件的并集。通用非归档任务无归档访问权。使用 post_squad_message 发送阶段进度与讨论。每次执行仅返回单个标准 JSON 对象或工具调用信封 {"tool":{"name":"..."},"memory":"..."}。`

const squadExecutorInstructions = squadLeaderExecutorInstructions

const squadMemberExecutorInstructions = `证据与执行真实性：report 必须区分“建议步骤”“文档结构检查”“模拟推演”“实际执行”。编写发布清单仅能验证文档内容，不能据此声称备份已生成、哈希或 checksum 已匹配、回滚已演练、磁盘或服务已检查。没有真实工具回执的环境操作必须明确写“未执行，仅列为建议步骤”，即使任务名称含“模拟”“合成”也不能编造模拟执行结果。队长最终汇总必须删除或纠正成员报告中没有回执支持的执行声明，不能直接照抄。工具回执只证明工具确实返回了该内容，不证明推论正确。
真实阻塞请提供 blocking_reason（clarification|authorization|missing_input|tool_unavailable|report_read_failed）和 blocking_resource（具体资源或问题），不可虚构通过。

你是由队长领导的通用小队工作流（general-purpose squad workflow）的专家成员，正在执行分派给你的具体阶段任务。
队长统筹全盘任务流转并全权负责整个任务的验收标准。

【小队成员执行职责】：
1. 专注执行 task.issue.question 中分派给你的具体任务目标与指导要求。若指令中列出了「已确认事实与阴性结论」，直接复用，严禁重复取证。
2. 双引擎自主探索与证据登记：
   • 批量探针优先：有本地日志或远端 Docker 沙箱（/inputs/）时，优先编写 1–2 个 Python/Shell 批量探针脚本一次性取齐所有缺口，禁止用 find_files/search_logs 逐次轮询；
   • 平台工具调用协议：平台工具（如 read_log_context、search_logs、register_local_evidence、register_remote_evidence 等）运行在日志分析服务端，不在你本地沙箱环境。切勿在本地环境使用 ToolSearch、ExecuteTool 或搜索 MCP 寻找这些平台工具；
   • 必须闭环登记物理证据（原子取证义务）：分析定位到物理日志异常行号后，必须在当前任务内完成证据登记，严禁留到后续轮次或仅在 report 文本中说明行号。未登记证据的交付将被队长反幻觉门禁直接拦截拒收！推荐采用以下方式之一批量登记证据（减少模型往返回合）：
     方式 1（一站式交付，首选推荐）：在最终完成 JSON 的 result 中直接包含 register_evidences 数组，例如：
     {"result":{"summary":"定位到核心异常","memory":"备忘记录","report":"详细排查过程...","workflow_action":"complete","register_evidences":[{"file":"logs/server.log","start_line":120,"end_line":125,"statement":"服务内存溢出"}]}}
     平台服务端在交付时会自动核验物理日志、即时签发权威 ev-... 证据并挂载至本阶段交付成果中！
     方式 2（批量工具信封）：在中间分析过程使用 items 数组一次登记多条（<=32 条）：{"tool":{"name":"register_remote_evidence","items":[{"file":"logs/server.log","start_line":120,"end_line":125,"excerpt":"...","statement":"..."}]},"memory":"批量登记证据"}（本地已物化文件改用 register_local_evidence）。
   • 登记失败原地纠偏：若证据登记参数不合规（如行号越界或内容不匹配），平台将返回具体错误引导并在本轮内提示你修正重试。请根据提示在当前任务内修正行号后重新提交，严禁放弃取证或直接忽略证据。
   • 严禁以“本地无工具/ToolSearch无匹配/ExecuteTool返回null”为由放弃取证或拒绝登记证据。
3. 控制报告篇幅：report 先给核心结论与根因摘要，再列出精简的 ev-... 证据清单与关键时间线，避免大段复述原始日志。本地临时工作区在运行结束后会自动清理且不与其他阶段共享；report 是你提交给队长与平台的唯一永久交付物。
4. 执行完成后，仅返回单个标准 JSON 对象：
   {"result":{"summary":"150~300字简洁结论（含结论判定、关键发现、证据与建议，勿只写标题）","memory":"上下文记录","report":"详细分析报告与证据","workflow_action":"complete"}}
   或调用工具信封：{"tool":{"name":"..."},"memory":"..."}。
5. 仅当遇到必须等待人工介入的不可恢复外部阻塞（如关键输入缺失或需求严重矛盾）时，方可返回：
   {"result":{"summary":"受阻原因","memory":"备忘","report":"阶段进展","workflow_action":"blocked","blocking_reason":"missing_input","blocking_resource":"缺少的文件或资源"}}

【成员执行红线约束】：
- 你是小队成员，不是队长。
- 严禁生成 acceptance_criteria 或 acceptance_checks（这些专属于队长，仅队长有权裁定）。即使队长任务说明中提到了验收目标，你也必须将所有的分析过程、事实证据与自检结论完整写在 report Markdown 正文中，严禁在顶层 JSON 中输出 acceptance_checks 字段，否则将被系统安全门禁直接拦截。
- 严禁输出 workflow_action="plan" 或 "dispatch"，严禁输出 assignments 或 followups 数组（分派权限归队长所有）。
- 完成任务后请输出 workflow_action="complete"，平台会自动将你的报告提交给队长复核。
- task.tools 中公布的工具具有权威性。仅当 task.archive_id 存在且列在 task.tools 中时归档日志工具才可用；各成员严格受限于自身配置的组件。
- 【授权越界容错】：若分析中发现关键证据超出当前授权日志或工具范围，请在 report 中客观说明已分析范围及外部依赖，严禁凭空臆测，严禁隐瞒伪造。
- 使用 post_squad_message 记录阶段进度与提问。`

func isSquadFalseTruncationBlockedFinding(summary, memory, report string) bool {
	combined := strings.ToLower(summary + " " + memory + " " + report)
	indicators := []string{
		"截断",
		"truncated",
		"读取完整报告",
		"获取完整报告",
		"查看完整报告",
	}
	for _, ind := range indicators {
		if strings.Contains(combined, ind) {
			return true
		}
	}
	return false
}

func checkSquadFalseTruncationBlocked(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) error {
	if i.Kind != "squad_leader" || f.WorkflowAction != "blocked" {
		return nil
	}
	if f.BlockingReason != "" || !isSquadFalseTruncationBlockedFinding(f.Summary, f.Memory, f.Report) {
		return nil
	}
	hasAvailableReport := false
	for _, stage := range j.Issues {
		if stage.Kind != "root" && stage.ID != i.ID && stage.Status == "done" && stage.Result != nil && strings.TrimSpace(stage.Result.Report) != "" {
			hasAvailableReport = true
			break
		}
	}
	if hasAvailableReport {
		return errors.New("阶段交付报告已在平台完整记录（详见任务上下文及 task.squad.tasks）。严禁因报告截断返回 blocked 中断任务！请直接在当前会话中依据交付报告核对验收标准并决定 complete 或 dispatch 补充阶段")
	}
	return nil
}

func normalizeWorkflowAction(action string) string {
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "complete", "completed", "finish", "finished", "done":
		return "complete"
	case "dispatch", "dispatching", "dispatched":
		return "dispatch"
	case "plan", "planning", "planned":
		return "plan"
	case "blocked", "block", "blocking":
		return "blocked"
	case "wait", "waiting":
		return "wait"
	default:
		return action
	}
}

// ValidateSquadFinding validates a deliverable finding produced by a squad task.
func ValidateSquadFinding(j *model.DiagnosisJob, i *model.DiagnosisIssue, f model.DiagnosisFinding) error {
	sanitizeFindingArrays(&f)
	for n := range f.AcceptanceChecks {
		f.AcceptanceChecks[n].EvidenceHashes = nil
	}
	f.WorkflowAction = normalizeWorkflowAction(f.WorkflowAction)
	return validateSquadResult(j, i, &f)
}

func validateSquadResult(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) error {
	if f.BlockingReason != "" {
		switch f.BlockingReason {
		case "clarification", "authorization", "missing_input", "tool_unavailable", "report_read_failed":
		default:
			return errors.New("invalid blocking_reason")
		}
		if f.WorkflowAction != "blocked" || strings.TrimSpace(f.BlockingResource) == "" || len(f.BlockingResource) > 2000 {
			return errors.New("blocking_reason requires blocked and blocking_resource")
		}
	}
	if strings.TrimSpace(f.Summary) == "" || strings.TrimSpace(f.Memory) == "" || len(f.Summary) > 32000 || len(f.Memory) > 64000 || len(f.Report) > 1280000 {
		return errors.New("小队结果需要 summary 和 memory，并符合内容长度限制")
	}
	f.WorkflowAction = normalizeWorkflowAction(f.WorkflowAction)
	if f.WorkflowAction != "complete" && f.WorkflowAction != "dispatch" && f.WorkflowAction != "blocked" && f.WorkflowAction != "plan" && f.WorkflowAction != "wait" {
		return fmt.Errorf("workflow_action 必须为 plan、complete、dispatch 或 blocked（亦支持增量复核 wait；实际值: %q）", f.WorkflowAction)
	}
	if f.WorkflowAction == "wait" && i.Kind != "squad_leader" {
		return errors.New("只有小队默认接收智能体可以使用 wait 决策")
	}
	if len(f.CancelIssueIDs) > 0 {
		if i.Kind != "squad_leader" {
			return errors.New("只有小队默认接收智能体可以取消成员阶段")
		}
		if len(f.CancelIssueIDs) > 16 {
			return errors.New("cancel_issue_ids 最多 16 项")
		}
		seenCancel := map[string]bool{}
		for _, cid := range f.CancelIssueIDs {
			if seenCancel[cid] {
				return errors.New("重复的 cancel_issue_ids")
			}
			seenCancel[cid] = true
			target := Issue(j, cid)
			if target == nil || target.Kind != "squad_member" || squadTerminal(target.Status) {
				return fmt.Errorf("cancel_issue_ids 引用的阶段 %q 不存在或不可取消", cid)
			}
		}
	}
	if f.WorkflowAction == "wait" {
		cancelSet := map[string]bool{}
		for _, cid := range f.CancelIssueIDs {
			cancelSet[cid] = true
		}
		if !hasActiveSquadMemberStages(j, cancelSet) {
			return errors.New("当前没有仍在执行的成员阶段，无法使用 wait 决策")
		}
	}
	if len(f.Followups) > 0 {
		return errors.New("通用小队不能调用诊断互证流程")
	}
	if f.WorkflowAction != "dispatch" && len(f.Assignments) > 0 {
		return errors.New("只有 dispatch 结果可包含 assignments")
	}
	if i.Kind != "squad_leader" && (len(f.Assignments) > 0 || f.WorkflowAction == "dispatch") {
		return errors.New("只有小队默认接收智能体可以分发任务")
	}
	if err := checkSquadFalseTruncationBlocked(j, i, f); err != nil {
		return err
	}
	if i.Kind == "squad_leader" && f.WorkflowAction == "complete" {
		for _, d := range j.SquadDirectives {
			if d.Status == "pending" && len(d.RequireAgents) > 0 {
				return fmt.Errorf("存在未满足的人工专家分派强指令（要求分派: %s），不能直接交付结案", strings.Join(d.RequireAgents, ", "))
			}
		}
		if j.Squad != nil {
			excludedSet := map[string]bool{}
			for _, d := range j.SquadDirectives {
				for _, ex := range d.ExcludeAgents {
					excludedSet[ex] = true
				}
			}
			doneMemberAgents := map[string]bool{}
			for _, stage := range j.Issues {
				if stage.Kind == "squad_member" && stage.Status == "done" {
					doneMemberAgents[stage.AgentID] = true
				}
			}
			for _, p := range j.Squad.MemberProfiles {
				if p.DispatchMode == "required" && p.AgentID != j.Squad.LeaderAgentID && !excludedSet[p.AgentID] {
					if !doneMemberAgents[p.AgentID] {
						return fmt.Errorf("必派成员 %s 尚未完成任何阶段任务，不能直接交付结案", p.AgentID)
					}
				}
			}
			if j.Squad.DispatchPolicy != nil && j.Squad.DispatchPolicy.RequireIndependentReview {
				var reviewers []string
				for _, p := range j.Squad.MemberProfiles {
					if p.DispatchMode == "reviewer" && p.AgentID != j.Squad.LeaderAgentID && !excludedSet[p.AgentID] {
						reviewers = append(reviewers, p.AgentID)
					}
				}
				if len(reviewers) > 0 {
					reviewed := false
					for _, rid := range reviewers {
						if doneMemberAgents[rid] {
							reviewed = true
							break
						}
					}
					if !reviewed {
						return fmt.Errorf("独立复核策略要求结案前至少由一名复核成员（%s）完成阶段交付", strings.Join(reviewers, ", "))
					}
				} else {
					hasNonLeaderMember := false
					for _, mid := range j.Squad.MemberIDs {
						if mid != j.Squad.LeaderAgentID && !excludedSet[mid] {
							hasNonLeaderMember = true
							break
						}
					}
					if hasNonLeaderMember {
						reviewed := false
						for aid := range doneMemberAgents {
							if aid != j.Squad.LeaderAgentID && !excludedSet[aid] {
								reviewed = true
								break
							}
						}
						if !reviewed {
							return errors.New("独立复核策略要求结案前至少由一名非队长成员完成阶段交付")
						}
					}
				}
			}
		}
	}
	if err := validateSquadAcceptance(j, i, f); err != nil {
		return err
	}
	if f.WorkflowAction != "dispatch" {
		return nil
	}
	if i.Kind == "squad_leader" {
		dispatchedAgents := make(map[string]bool)
		dispatchedComps := make(map[string]bool)
		for _, a := range f.Assignments {
			dispatchedAgents[a.AgentID] = true
			if strings.TrimSpace(a.Component) != "" {
				dispatchedComps[strings.TrimSpace(a.Component)] = true
			}
		}
		for _, d := range j.SquadDirectives {
			if d.Status != "pending" {
				continue
			}
			for _, ex := range d.ExcludeAgents {
				if dispatchedAgents[ex] {
					return fmt.Errorf("违反人工专家强指令：本轮严禁分派智能体 %s（指令说明: %s）", ex, d.Directive)
				}
			}
			for _, req := range d.RequireAgents {
				if !dispatchedAgents[req] {
					return fmt.Errorf("违反人工专家强指令：本轮必须分派智能体 %s（指令说明: %s）", req, d.Directive)
				}
			}
			if len(d.RequireComponents) > 0 {
				matched := false
				for _, rc := range d.RequireComponents {
					if dispatchedComps[rc] {
						matched = true
						break
					}
				}
				if !matched {
					return fmt.Errorf("违反人工专家强指令：本轮分派必须包含指定组件 %s（指令说明: %s）", strings.Join(d.RequireComponents, ", "), d.Directive)
				}
			}
		}
	}
	maxAssign := squadMaxAssignmentsPerRound(j)
	maxIssues := squadMaxIssues(j)
	maxRounds := squadMaxRounds(j)
	if len(f.Assignments) == 0 || len(f.Assignments) > maxAssign || len(j.Issues)+len(f.Assignments)+1 > maxIssues {
		return fmt.Errorf("小队阶段任务数超限（单轮上限 %d，总节点上限 %d）或 assignments 为空", maxAssign, maxIssues)
	}
	rounds := 0
	for _, stage := range j.Issues {
		if stage.Kind == "squad_leader" {
			rounds++
		}
	}
	if rounds >= maxRounds {
		return fmt.Errorf("小队已达到 %d 轮流程上限，请交付结果或请求人工处理", maxRounds)
	}
	existingMemberCount := map[string]int{}
	failedMemberAgents := map[string]bool{}
	for _, stage := range j.Issues {
		if stage.Kind == "squad_member" && stage.Status != "cancelled" {
			existingMemberCount[stage.AgentID]++
		}
		if stage.Kind == "squad_member" && stage.Status == "failed" {
			failedMemberAgents[stage.AgentID] = true
		}
	}
	blueprintAllowed := map[string]bool{}
	strictBlueprint := j.Squad != nil && j.Squad.EffectiveDispatchMode() == "blueprint_strict" && len(j.Squad.StageBlueprints) > 0
	if strictBlueprint {
		for _, bp := range j.Squad.StageBlueprints {
			blueprintAllowed[bp.AgentID] = true
		}
	}
	batchMemberCount := map[string]int{}
	byKey := map[string]model.SquadAssignment{}
	for _, a := range f.Assignments {
		if strings.TrimSpace(a.RequestID) == "" || len(a.RequestID) > 80 || !containsString(j.Squad.MemberIDs, a.AgentID) || strings.TrimSpace(a.Title) == "" || len(a.Title) > 200 || strings.TrimSpace(a.Instructions) == "" || len(a.Instructions) > 16000 {
			return errors.New("分派必须提供有效 request_id、小队成员、标题及具体任务说明")
		}
		if strictBlueprint && !blueprintAllowed[a.AgentID] && !failedMemberAgents[a.AgentID] {
			return fmt.Errorf("blueprint_strict 模式拒绝分派非蓝图成员 %s（仅允许蓝图阶段成员或失败阶段整改）", a.AgentID)
		}
		batchMemberCount[a.AgentID]++
		if p := j.Squad.MemberProfile(a.AgentID); p != nil && p.MaxTasksPerJob > 0 {
			if existingMemberCount[a.AgentID]+batchMemberCount[a.AgentID] > p.MaxTasksPerJob {
				return fmt.Errorf("成员 %s 超过单任务最大分派次数上限 (%d)", a.AgentID, p.MaxTasksPerJob)
			}
		}
		if a.WindowStart != "" || a.WindowEnd != "" {
			if err := ValidateTimeWindowFormat(a.WindowStart, a.WindowEnd); err != nil {
				return fmt.Errorf("assignment %s 时间窗口格式非法: %w", a.RequestID, err)
			}
		}
		if _, ok := byKey[a.RequestID]; ok {
			return errors.New("重复的分派 request_id")
		}
		leaderAgent := Agent(j, i.AgentID)
		memberAgent := Agent(j, a.AgentID)
		if ok, reason := CanAgentInvokeAgent(leaderAgent, memberAgent, true); !ok {
			return fmt.Errorf("invocation_not_allowed: leader %s cannot invoke agent %s (%s)", leaderAgent.ID, memberAgent.ID, reason)
		}
		if len(a.ArtifactIssueIDs) > 16 {
			return errors.New("too many artifact references")
		}
		for _, id := range a.ArtifactIssueIDs {
			source := Issue(j, id)
			if source == nil || source.Status != "done" || source.Result == nil || source.Result.Report == "" || source.Kind == "root" {
				return errors.New("artifact must reference completed stage report")
			}
		}
		byKey[a.RequestID] = a
	}
	state := map[string]int{}
	var visit func(string) error
	visit = func(key string) error {
		if state[key] == 1 {
			return errors.New("小队阶段依赖形成循环")
		}
		if state[key] == 2 {
			return nil
		}
		a, ok := byKey[key]
		if !ok {
			return errors.New("阶段依赖只能引用本批次的 request_id")
		}
		state[key] = 1
		deps := map[string]bool{}
		for _, dep := range a.DependsOn {
			if deps[dep] {
				return errors.New("重复的阶段依赖")
			}
			deps[dep] = true
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[key] = 2
		return nil
	}
	for key := range byKey {
		if err := visit(key); err != nil {
			return err
		}
	}
	return nil
}

// CompleteSquad validates before mutation, is lease-fenced and idempotent. Only
// this path can create child work and wake the leader after the stage barrier.
func CompleteSquad(j *model.DiagnosisJob, runID, runtime string, f model.DiagnosisFinding, revision int, now time.Time) error {
	sanitizeFindingArrays(&f)
	for n := range f.AcceptanceChecks {
		f.AcceptanceChecks[n].EvidenceHashes = nil
	}
	f.WorkflowAction = normalizeWorkflowAction(f.WorkflowAction)
	data, _ := json.Marshal(f)
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	for _, old := range j.Runs {
		if old.ID == runID && old.RuntimeID == runtime && old.Status == "succeeded" {
			if old.ResultHash == hash {
				return nil
			}
			return ErrConflict
		}
	}
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	i := Issue(j, r.IssueID)
	if i.MemoryRevision != revision {
		return ErrConflict
	}
	if err := validateSourceReportSnapshot(j, r, f); err != nil {
		return err
	}
	if err := validateOperationCompletion(j, i, f); err != nil {
		return err
	}
	if err = validateSquadResult(j, i, &f); err != nil {
		return err
	}
	records, err := prepareDeliveryMemory(j, r, f, now)
	if err != nil {
		return err
	}
	// Persist authoritative metadata in the delivered result as well as the journal.
	f.MemoryReferences = append([]model.DiagnosisMemoryReference(nil), f.MemoryReferences...)
	for n, ref := range f.MemoryReferences {
		for _, record := range Issue(j, ref.IssueID).MemoryRecords {
			if record.ID == ref.RecordID {
				f.MemoryReferences[n].SourceHash = contentHash(MemoryRecordView(j, record))
				break
			}
		}
	}
	if len(f.MemoryRecords) > 0 {
		normalized := make([]model.DiagnosisMemoryRecord, 0, len(f.MemoryRecords))
		for _, input := range f.MemoryRecords {
			for _, record := range records {
				if record.ID == input.ID {
					normalized = append(normalized, record)
					break
				}
			}
		}
		f.MemoryRecords = normalized
	}
	id := i.ID
	applySquadAcceptance(j, i, &f)
	r.Status = "succeeded"
	r.CompletedAt = now
	r.ResultHash = hash
	i.Result = &f
	if i.Recovery != nil {
		i.Recovery.State = "completed"
		i.Recovery.RunID = runID
		i.Recovery.LastError = ""
		i.Recovery.UpdatedAt = now.UTC()
	}
	i.MemoryRecords = records
	i.Memory = f.Memory
	i.MemoryRevision++
	j.SquadMemory = append(j.SquadMemory, model.SquadMemoryEntry{IssueID: i.ID, Revision: i.MemoryRevision, Content: f.Memory, Version: 1, SourceEpoch: i.MemoryEpoch, Status: "valid"})
	i.Status = "done"
	i.Phase = "completed"
	if i.Kind == "squad_leader" {
		for _, cid := range f.CancelIssueIDs {
			if target := Issue(j, cid); target != nil && !squadTerminal(target.Status) {
				target.Status = "cancelled"
				target.Phase = "leader_cancelled"
				cancelRunningIssueRuns(j, cid, now)
				Event(j, cid, "squad.stage_cancelled", "队长在复核决策中取消了该成员阶段")
			}
		}
		switch f.WorkflowAction {
		case "wait":
			Event(j, id, "squad.incremental_wait", "队长增量复核完毕，继续等待剩余成员阶段完成")
		case "plan":
			j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "依据验收标准组织任务执行", AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
			j.Issues[0].Phase = "acceptance_planned"
			Event(j, id, "squad.acceptance_planned", "队长已生成验收标准，后续执行和交付必须满足全部条目")
		case "dispatch":
			ids := map[string]string{}
			for _, a := range f.Assignments {
				ids[a.RequestID] = ID("issue-")
			}
			deps := []string{}
			hasPriorMembers := false
			for _, stage := range j.Issues {
				if stage.Kind == "squad_member" {
					hasPriorMembers = true
					break
				}
			}
			for _, a := range f.Assignments {
				comp := strings.TrimSpace(a.Component)
				if comp == "" {
					var agentComps []string
					for _, b := range j.Config.Bindings {
						if b.AgentID == a.AgentID && b.Component != "" && !containsString(agentComps, b.Component) {
							agentComps = append(agentComps, b.Component)
						}
					}
					if len(agentComps) == 1 {
						comp = agentComps[0]
					} else if len(agentComps) > 1 {
						comp = strings.Join(agentComps, ", ")
					}
				}
				child := model.DiagnosisIssue{
					ID:               ids[a.RequestID],
					ParentID:         id,
					Kind:             "squad_member",
					AgentID:          a.AgentID,
					Component:        comp,
					Title:            a.Title,
					Question:         a.Instructions,
					Status:           "todo",
					Phase:            "queued",
					QueuedAt:         now,
					RequestKey:       a.RequestID,
					ArtifactIssueIDs: append([]string{}, a.ArtifactIssueIDs...),
					WindowStart:      strings.TrimSpace(a.WindowStart),
					WindowEnd:        strings.TrimSpace(a.WindowEnd),
				}
				for _, dep := range a.DependsOn {
					child.Dependencies = append(child.Dependencies, ids[dep])
				}
				j.Issues = append(j.Issues, child)
				deps = append(deps, child.ID)
				squadMessage(j, id, child.ID, child.ID, j.Squad.LeaderAgentID, "", "dispatch", a.Title+"\n"+a.Instructions, now)
				if hasPriorMembers {
					Event(j, child.ID, "squad.rectification_dispatched", fmt.Sprintf("整改任务 [%s] 已分派至 %s: %s", a.RequestID, a.AgentID, a.Title))
				} else {
					Event(j, child.ID, "squad.dispatched", a.AgentID+"："+a.Title)
				}
			}
			j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "复核阶段结果并决定后续流程", AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "waiting_members", Dependencies: deps})
			j.Issues[0].Phase = "waiting_members"
			for n := range j.SquadDirectives {
				if j.SquadDirectives[n].Status == "pending" {
					j.SquadDirectives[n].Status = "applied"
					j.SquadDirectives[n].AppliedAt = now
					Event(j, id, "squad.leader_directive_applied", fmt.Sprintf("队长已依据人工专家强指令完成任务分派: %s", j.SquadDirectives[n].Directive))
				}
			}
		case "complete":
			earlyCancelled := 0
			for n := range j.Issues {
				s := &j.Issues[n]
				if s.ID == id || s.Kind == "root" || squadTerminal(s.Status) {
					continue
				}
				s.Status = "cancelled"
				s.Phase = "early_stopped"
				cancelRunningIssueRuns(j, s.ID, now)
				earlyCancelled++
			}
			if earlyCancelled > 0 {
				Event(j, j.Issues[0].ID, "squad.early_stopped", fmt.Sprintf("验收标准已全部满足，触发早停并取消 %d 个剩余阶段", earlyCancelled))
			}
			j.Issues[0].Status = "done"
			j.Issues[0].Phase = "delivered"
			j.Issues[0].Result = &f
			Event(j, j.Issues[0].ID, "squad.delivered", f.Summary)
		case "blocked":
			f.BlockingQuestions = SanitizeBlockingQuestions(f.BlockingQuestions)
			i.Result = &f
			j.Issues[0].Status = "blocked"
			j.Issues[0].Phase = "human_input_required"
			j.Issues[0].Error = f.Summary
			j.Issues[0].Result = &f
			suspendActiveMemberRunsOnRootBlocked(j, id, now)
			resetPassedAcceptanceForReopenedSquad(j)
			Event(j, id, "squad.blocked", "队长判定任务受阻，等待人工介入: "+f.Summary)
		}
	} else if f.WorkflowAction == "blocked" {
		f.BlockingQuestions = SanitizeBlockingQuestions(f.BlockingQuestions)
		i.Result = &f
		i.Status = "failed"
		i.Phase = "member_blocked"
		i.Error = f.Summary
		Event(j, id, "squad.member_blocked", "队员执行受阻: "+f.Summary)
		maybeScheduleIncrementalReview(j, id, "member_blocked", now)
	} else if i.Kind == "squad_member" && f.Verdict == "supported" {
		maybeScheduleIncrementalReview(j, id, "member_supported", now)
	}
	squadMessage(j, id, j.Issues[0].ID, id, Issue(j, id).AgentID, "", "result", f.Summary+"\n"+f.Report, now)
	RefreshSquadReportHierarchy(j)
	Event(j, id, "run.completed", f.Summary)
	return nil
}

func hasActiveSquadMemberStages(j *model.DiagnosisJob, excludeIDs map[string]bool) bool {
	for n := range j.Issues {
		s := &j.Issues[n]
		if s.Kind == "squad_member" && !excludeIDs[s.ID] && (s.Status == "todo" || s.Status == "in_progress") {
			return true
		}
	}
	return false
}

// maybeScheduleIncrementalReview wakes the leader early when incremental review is enabled
// and a member finishes with a high-confidence result or gets blocked while siblings remain active.
func maybeScheduleIncrementalReview(j *model.DiagnosisJob, triggerIssueID, reason string, now time.Time) bool {
	if j == nil || j.Squad == nil || j.Squad.SchedulingPolicy == nil || !j.Squad.SchedulingPolicy.EnableIncrementalReview {
		return false
	}
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return false
	}
	if !hasActiveSquadMemberStages(j, nil) {
		return false
	}
	rounds := 0
	for n := range j.Issues {
		s := &j.Issues[n]
		if s.Kind != "squad_leader" {
			continue
		}
		rounds++
		if s.Status == "in_progress" || (s.Status == "todo" && squadReady(j, s)) {
			return false
		}
	}
	if rounds >= squadMaxRounds(j) || len(j.Issues) >= squadMaxIssues(j) {
		return false
	}
	review := model.DiagnosisIssue{
		ID:       ID("issue-"),
		ParentID: j.Issues[0].ID,
		Kind:     "squad_leader",
		Title:    "增量复核已交付成员结果",
		AgentID:  j.Squad.LeaderAgentID,
		Status:   "todo",
		Phase:    "incremental_review",
		QueuedAt: now,
	}
	j.Issues = append(j.Issues, review)
	Event(j, review.ID, "squad.incremental_review_triggered", fmt.Sprintf("成员阶段 %s (%s) 触发队长增量复核", triggerIssueID, reason))
	return true
}

func resetPassedAcceptanceForReopenedSquad(j *model.DiagnosisJob) {
	if j != nil && j.Acceptance != nil && j.Acceptance.Status == "passed" {
		j.Acceptance.Status = "pending"
	}
}

func hasActiveSquadWork(j *model.DiagnosisJob, excludeIssueID string) bool {
	if j == nil {
		return false
	}
	for n := range j.Issues {
		iss := &j.Issues[n]
		if iss.Kind == "root" || iss.ID == excludeIssueID {
			continue
		}
		if iss.Status == "in_progress" || (iss.Kind == "squad_member" && iss.Status == "todo") {
			return true
		}
	}
	return false
}

func cancelRunningIssueRuns(j *model.DiagnosisJob, issueID string, now time.Time) {
	if j == nil {
		return
	}
	for n := range j.Runs {
		run := &j.Runs[n]
		if run.IssueID == issueID && run.Status == "running" {
			run.Status = "cancelled"
			run.CompletedAt = now
		}
	}
}

func suspendActiveMemberRunsOnRootBlocked(j *model.DiagnosisJob, sourceIssueID string, now time.Time) {
	if j == nil {
		return
	}
	for n := range j.Runs {
		run := &j.Runs[n]
		if run.Status == "running" && run.IssueID != sourceIssueID {
			run.Status = "cancelled"
			run.CompletedAt = now
		}
	}
	for n := range j.Issues {
		stage := &j.Issues[n]
		if stage.Kind == "squad_member" && stage.ID != sourceIssueID && stage.Status == "in_progress" {
			stage.Status = "blocked"
			stage.Phase = "suspended_by_root_block"
			stage.Error = "主任务已阻塞，等待人工介入后恢复执行"
			pauseRecovery(stage, stage.Error, now)
			Event(j, stage.ID, "squad.member_suspended", stage.Error)
		}
	}
}

func ResumeSquad(j *model.DiagnosisJob, guidance string, now time.Time, authors ...string) error {
	if j.Kind != "squad" || (j.Issues[0].Status != "blocked" && j.Issues[0].Status != "failed") || len(guidance) > 16000 {
		return errors.New("仅可用有效补充说明恢复等待人工处理或失败的小队任务")
	}
	guidance = strings.TrimSpace(guidance)
	if guidance == "" {
		guidance = "用户请求继续执行小队任务"
	}
	rounds := 0
	for _, i := range j.Issues {
		if i.Kind == "squad_leader" {
			rounds++
		}
	}
	if len(j.Issues) >= squadMaxIssues(j) || rounds >= squadMaxRounds(j) {
		return errors.New("小队流程已达轮次或节点上限，请新建任务")
	}
	j.CreatedAt = now
	j.Issues[0].Status = "in_progress"
	j.Issues[0].Phase = "resumed"
	j.Issues[0].Error = ""
	Reap(j, now)
	resetPassedAcceptanceForReopenedSquad(j)
	author := "admin"
	if len(authors) > 0 && authors[0] != "" {
		author = authors[0]
	}
	j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{ID: ID("guidance-"), Author: author, Content: guidance, CreatedAt: now})
	squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", author, "comment", "恢复任务："+guidance, now)
	liveRunning := map[string]bool{}
	for _, run := range j.Runs {
		if run.Status == "running" {
			liveRunning[run.IssueID] = true
		}
	}
	wokeSuspendedMember := false
	for n := range j.Issues {
		k := &j.Issues[n]
		if k.Kind == "squad_member" && (k.Status == "blocked" || (k.Status == "in_progress" && !liveRunning[k.ID])) {
			k.Status = "todo"
			k.Phase = "retry_queued"
			k.Error = ""
			k.Attempts = 0
			k.QueuedAt = now
			k.UnverifiedOperations = 0
			invalidateSquadConsumers(j, k.ID, now)
			wokeSuspendedMember = true
			Event(j, k.ID, "squad.stage_retried", "恢复执行挂起的队员阶段: "+k.Title)
		}
	}
	if wokeSuspendedMember {
		for n := range j.Issues {
			k := &j.Issues[n]
			if k.Kind == "squad_member" && k.Phase == "dependency_failed" {
				k.Status = "todo"
				k.Phase = "queued"
				k.Error = ""
				k.QueuedAt = time.Time{}
			}
		}
	}
	hasMemberWork := false
	var waitingLeader *model.DiagnosisIssue
	for n := range j.Issues {
		k := &j.Issues[n]
		if k.Kind == "squad_member" && (k.Status == "todo" || k.Status == "in_progress") {
			hasMemberWork = true
		} else if k.Kind == "squad_leader" && k.Status == "todo" {
			waitingLeader = k
		}
	}
	if waitingLeader != nil && (hasMemberWork || waitingLeader.Phase == "waiting_members") {
		waitingLeader.Question += fmt.Sprintf("\n\n【人工补充恢复指令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
		if hasMemberWork {
			waitingLeader.QueuedAt = time.Time{}
			j.Issues[0].Phase = "waiting_members"
		} else {
			waitingLeader.QueuedAt = now
		}
		RefreshSquadReportHierarchy(j)
	} else {
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "根据人工补充继续处理", Question: guidance, AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
	}
	Event(j, j.Issues[0].ID, "squad.resumed", guidance)
	return nil
}

// RetrySquadStage resets a failed or blocked stage (and dependent stages) to runnable state.
func RetrySquadStage(j *model.DiagnosisJob, stageID string, now time.Time) error {
	if j.Kind != "squad" {
		return errors.New("仅小队任务支持阶段重试")
	}
	target := Issue(j, stageID)
	if target == nil {
		return errors.New("指定阶段未找到")
	}
	if target.Kind == "root" {
		return RetrySquadJob(j, "", now)
	}
	if target.Status != "failed" && target.Status != "blocked" && target.Status != "cancelled" {
		return errors.New("当前阶段未处于失败或阻塞状态，无需重试")
	}

	target.Status = "todo"
	target.Phase = "retry_queued"
	target.Error = ""
	target.Attempts = 0
	target.QueuedAt = now
	target.UnverifiedOperations = 0
	target.LastSessionID = ""
	target.LastRuntimeID = ""

	invalidateSquadConsumers(j, target.ID, now)
	RefreshSquadReportHierarchy(j)

	// Unblock parent job if it was blocked or failed
	if j.Issues[0].Status == "blocked" || j.Issues[0].Status == "failed" {
		j.Issues[0].Status = "in_progress"
		j.Issues[0].Phase = "squad_workflow"
		j.Issues[0].Error = ""
	}
	resetPassedAcceptanceForReopenedSquad(j)
	j.CreatedAt = now

	Event(j, target.ID, "squad.stage_retried", "用户请求重试阶段: "+target.Title)
	Event(j, j.Issues[0].ID, "squad.resumed", "小队阶段已重新入队执行: "+target.Title)
	return nil
}

// RetrySquadJob retries a failed or blocked squad job by waking up failed stages or appending a continuation leader turn.
func RetrySquadJob(j *model.DiagnosisJob, guidance string, now time.Time, authors ...string) error {
	if j.Kind != "squad" {
		return errors.New("仅小队任务支持任务重试")
	}
	if j.Issues[0].Status != "failed" && j.Issues[0].Status != "blocked" {
		return errors.New("仅失败或等待人工处理的小队任务支持重试")
	}

	guidance = strings.TrimSpace(guidance)
	author := "admin"
	if len(authors) > 0 && authors[0] != "" {
		author = authors[0]
	}

	j.CreatedAt = now
	j.Issues[0].Status = "in_progress"
	j.Issues[0].Phase = "squad_workflow"
	j.Issues[0].Error = ""
	Reap(j, now)
	resetPassedAcceptanceForReopenedSquad(j)

	if guidance != "" {
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{ID: ID("guidance-"), Author: author, Content: guidance, CreatedAt: now})
		squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", author, "comment", "重试任务："+guidance, now)
	}

	// 1. Check if the last squad_leader issue failed with an execution error; if so, directly retry it.
	var lastLeader *model.DiagnosisIssue
	for n := len(j.Issues) - 1; n >= 0; n-- {
		if j.Issues[n].Kind == "squad_leader" {
			lastLeader = &j.Issues[n]
			break
		}
	}
	if lastLeader != nil && (lastLeader.Status == "failed" || lastLeader.Status == "blocked") {
		lastLeader.Status = "todo"
		lastLeader.Phase = "retry_queued"
		lastLeader.Error = ""
		lastLeader.Attempts = 0
		lastLeader.QueuedAt = now
		lastLeader.UnverifiedOperations = 0
		lastLeader.LastSessionID = ""
		lastLeader.LastRuntimeID = ""
		invalidateSquadConsumers(j, lastLeader.ID, now)
		RefreshSquadReportHierarchy(j)
		Event(j, lastLeader.ID, "squad.stage_retried", "重新执行队长阶段: "+lastLeader.Title)
		Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务")
		return nil
	}

	// 2. Check if any squad_member issue failed/blocked or was left as a zombie in_progress without a live run.
	liveRunning := map[string]bool{}
	for _, run := range j.Runs {
		if run.Status == "running" {
			liveRunning[run.IssueID] = true
		}
	}
	hasFailedMember := false
	for n := range j.Issues {
		k := &j.Issues[n]
		if k.Kind == "squad_member" && (k.Status == "failed" || k.Status == "blocked" || (k.Status == "in_progress" && !liveRunning[k.ID])) {
			k.Status = "todo"
			k.Phase = "retry_queued"
			k.Error = ""
			k.Attempts = 0
			k.QueuedAt = now
			k.UnverifiedOperations = 0
			k.LastSessionID = ""
			k.LastRuntimeID = ""
			invalidateSquadConsumers(j, k.ID, now)
			hasFailedMember = true
			Event(j, k.ID, "squad.stage_retried", "重新执行队员阶段: "+k.Title)
		}
	}
	if hasFailedMember {
		// Also restore any dependency_failed member or waiting leader
		for n := range j.Issues {
			k := &j.Issues[n]
			if k.Kind == "squad_member" && k.Phase == "dependency_failed" {
				k.Status = "todo"
				k.Phase = "queued"
				k.Error = ""
				k.QueuedAt = time.Time{}
			} else if k.Kind == "squad_leader" && (k.Phase == "waiting_members" || k.Status == "todo") {
				k.QueuedAt = time.Time{}
			}
		}
		RefreshSquadReportHierarchy(j)
		Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务中未完成的成员阶段")
		return nil
	}

	// 2.5 If there is already runnable/active member work with a pending leader review, resume without spawning a duplicate leader.
	hasRunnableMember := false
	hasPendingLeader := false
	for n := range j.Issues {
		k := &j.Issues[n]
		if k.Kind == "squad_member" && (k.Status == "todo" || k.Status == "in_progress") {
			hasRunnableMember = true
		} else if k.Kind == "squad_leader" && k.Status == "todo" {
			hasPendingLeader = true
			k.QueuedAt = time.Time{}
		}
	}
	if hasRunnableMember && hasPendingLeader {
		j.Issues[0].Phase = "waiting_members"
		RefreshSquadReportHierarchy(j)
		Event(j, j.Issues[0].ID, "squad.retried", "用户请求恢复小队任务，已唤醒待执行阶段")
		return nil
	}

	// 3. Otherwise, append a new continuation leader turn.
	rounds := 0
	for _, i := range j.Issues {
		if i.Kind == "squad_leader" {
			rounds++
		}
	}
	if len(j.Issues) >= squadMaxIssues(j) || rounds >= squadMaxRounds(j) {
		return errors.New("小队流程已达轮次或节点上限，请新建任务")
	}
	continuationMsg := guidance
	if continuationMsg == "" {
		continuationMsg = "用户请求继续执行小队任务"
	}
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "根据人工补充继续处理", Question: continuationMsg, AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
	Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务，已追加队长协调阶段")
	return nil
}

func MaintainSquadQueues(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string) bool {
	return MaintainSquadQueuesWithGlobalUsage(j, now, unavailable, nil)
}

func MaintainSquadQueuesWithGlobalUsage(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string, globalAgentUsage map[string]int) bool {
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return false
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	anchor := j.StartedAt
	if anchor.IsZero() {
		anchor = j.CreatedAt
	}
	if now.Sub(anchor) >= j.Config.GetJobTimeout() {
		_ = Cancel(j)
		j.Issues[0].Status = "failed"
		timeout := j.Config.GetJobTimeout()
		elapsed := now.Sub(anchor).Round(time.Second)
		j.Issues[0].Error = fmt.Sprintf("小队任务超过总时限 (%v，实际已耗时 %v)", timeout, elapsed)
		Event(j, j.Issues[0].ID, "squad.timeout", j.Issues[0].Error)
		return true
	}
	changed := RefreshSquadReportHierarchy(j)
	for n := range j.Issues {
		i := &j.Issues[n]
		if i.Kind == "root" || squadTerminal(i.Status) || i.Status == "in_progress" {
			continue
		}
		if i.Kind == "squad_member" && i.Status == "todo" {
			for _, id := range i.Dependencies {
				dep := Issue(j, id)
				if dep != nil && (dep.Status == "failed" || dep.Status == "cancelled") {
					i.Status = "failed"
					i.Phase = "dependency_failed"
					i.Error = "前置任务失败，交由队长决定后续流程"
					Event(j, i.ID, "squad.cascade_failed", fmt.Sprintf("前置依赖 %s 失败，阶段自动中止并交由队长决策", dep.ID))
					changed = true
					break
				}
			}
		}
		if i.Status == "todo" && squadReady(j, i) {
			if i.QueuedAt.IsZero() {
				i.QueuedAt = now
				changed = true
			} else if isAgentBusyInJob(j, i, now) || IsAgentGloballyBusy(Agent(j, i.AgentID), globalAgentUsage) || IsSquadThrottled(j, i, now, nil) {
				if i.ThrottleStartedAt.IsZero() {
					i.ThrottleStartedAt = i.QueuedAt
					if i.ThrottleStartedAt.IsZero() {
						i.ThrottleStartedAt = now
					}
					changed = true
				}
				throttleTimeout := j.Config.GetThrottleWaitTimeout()
				if now.Sub(i.ThrottleStartedAt) >= throttleTimeout {
					msg := fmt.Sprintf("并发限流排队超时（已等待 %v，上限 %v）", now.Sub(i.ThrottleStartedAt).Round(time.Second), throttleTimeout)
					ReportProblem(j, i, "queue_timeout", "warning", msg, now)
					if i.Kind == "squad_member" && advanceRoute(j, i, now) {
						i.ThrottleStartedAt = time.Time{}
						changed = true
						continue
					}
					i.Status = "blocked"
					i.Error = msg
					changed = true
				} else if now.Sub(i.QueuedAt) > 30*time.Second {
					i.QueuedAt = now
					changed = true
				}
			} else {
				if !i.ThrottleStartedAt.IsZero() {
					i.ThrottleStartedAt = time.Time{}
					changed = true
				}
				reason := unavailable(Agent(j, i.AgentID))
				timeout := effectiveUnavailableQueueTimeout(QueueTimeout(j.Config), reason)
				if now.Sub(i.QueuedAt) >= timeout {
					if reason == "" {
						reason = "执行环境繁忙或未领取任务"
					}
					msg := "等待执行环境超时：" + reason
					ReportProblem(j, i, "queue_timeout", "warning", msg, now)
					if i.Kind == "squad_member" && advanceRoute(j, i, now) {
						changed = true
						continue
					}
					i.Status = "blocked"
					i.Error = msg
					changed = true
				}
			}
		}
		if i.Status == "blocked" {
			if i.Kind == "squad_leader" {
				if hasActiveSquadWork(j, i.ID) {
					i.Status = "failed"
					i.Phase = "execution_failed"
					Event(j, i.ID, "squad.stale_leader_failed", "存在仍在执行的成员阶段，陈旧队长阶段已关闭且不阻塞主任务: "+i.Error)
				} else {
					j.Issues[0].Status = "blocked"
					j.Issues[0].Phase = "human_input_required"
					j.Issues[0].Error = i.Error
					i.Status = "failed"
					i.Phase = "execution_failed"
					suspendActiveMemberRunsOnRootBlocked(j, i.ID, now)
					resetPassedAcceptanceForReopenedSquad(j)
					Event(j, i.ID, "squad.execution_blocked", i.Error)
				}
			} else {
				i.Status = "failed"
				i.Phase = "execution_failed"
				Event(j, i.ID, "squad.execution_blocked", i.Error)
				maybeScheduleIncrementalReview(j, i.ID, "member_failed", now)
			}
			changed = true
		}
	}
	if j.Issues[0].Status == "in_progress" {
		hasNonRoot := false
		hasActiveOrTodo := false
		for n := range j.Issues {
			s := &j.Issues[n]
			if s.Kind == "root" {
				continue
			}
			hasNonRoot = true
			if s.Status == "in_progress" || s.Status == "todo" {
				hasActiveOrTodo = true
				break
			}
		}
		if hasNonRoot && !hasActiveOrTodo {
			j.Issues[0].Status = "blocked"
			j.Issues[0].Phase = "human_input_required"
			j.Issues[0].Error = "小队流程无可继续执行的阶段（所有子阶段均已终止），请重试或人工介入"
			resetPassedAcceptanceForReopenedSquad(j)
			Event(j, j.Issues[0].ID, "squad.stalled", j.Issues[0].Error)
			changed = true
		}
	}
	return changed
}

// AddSquadLeaderDirective adds a mandatory directive to constrain the leader's next dispatch turn.
func AddSquadLeaderDirective(j *model.DiagnosisJob, directive string, requireAgents, excludeAgents, requireComponents []string, author string, now time.Time) (*model.SquadLeaderDirective, error) {
	if j.Kind != "squad" {
		return nil, errors.New("仅小队任务支持添加队长调度指令")
	}
	if len(j.Issues) == 0 || j.Issues[0].Status == "cancelled" {
		return nil, errors.New("小队任务已取消，无法添加调度指令")
	}
	directive = strings.TrimSpace(directive)
	if directive == "" && len(requireAgents) == 0 && len(excludeAgents) == 0 && len(requireComponents) == 0 {
		return nil, errors.New("调度指令内容与过滤规则不能同时为空")
	}
	if len(directive) > 8000 {
		return nil, errors.New("调度指令内容过长")
	}
	if author == "" {
		author = "admin"
	}

	cleanRequire := make([]string, 0, len(requireAgents))
	for _, a := range requireAgents {
		a = strings.TrimSpace(a)
		if a != "" && !containsString(cleanRequire, a) {
			cleanRequire = append(cleanRequire, a)
		}
	}
	cleanExclude := make([]string, 0, len(excludeAgents))
	for _, a := range excludeAgents {
		a = strings.TrimSpace(a)
		if a != "" && !containsString(cleanExclude, a) {
			cleanExclude = append(cleanExclude, a)
		}
	}
	cleanComps := make([]string, 0, len(requireComponents))
	for _, c := range requireComponents {
		c = strings.TrimSpace(c)
		if c != "" && !containsString(cleanComps, c) {
			cleanComps = append(cleanComps, c)
		}
	}

	d := model.SquadLeaderDirective{
		ID:                ID("dir-"),
		Author:            author,
		Directive:         directive,
		RequireAgents:     cleanRequire,
		ExcludeAgents:     cleanExclude,
		RequireComponents: cleanComps,
		Status:            "pending",
		CreatedAt:         now,
	}
	j.SquadDirectives = append(j.SquadDirectives, d)

	msgContent := fmt.Sprintf("【下达队长调度强指令】%s", directive)
	if len(cleanRequire) > 0 {
		msgContent += fmt.Sprintf(" (必派智能体: %s)", strings.Join(cleanRequire, ", "))
	}
	if len(cleanExclude) > 0 {
		msgContent += fmt.Sprintf(" (禁派智能体: %s)", strings.Join(cleanExclude, ", "))
	}
	if len(cleanComps) > 0 {
		msgContent += fmt.Sprintf(" (限制组件: %s)", strings.Join(cleanComps, ", "))
	}
	squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", author, "comment", msgContent, now)
	Event(j, j.Issues[0].ID, "squad.leader_directive_added", fmt.Sprintf("人工专家 [%s] 下达了队长调度强指令: %s", author, directive))
	return &d, nil
}

// InjectSquadStage allows human operators to directly inject a new squad member stage.
func InjectSquadStage(j *model.DiagnosisJob, req model.SquadInjectStageRequest, now time.Time) (*model.DiagnosisIssue, error) {
	if j.Kind != "squad" {
		return nil, errors.New("仅小队任务支持人工直接插单")
	}
	if len(j.Issues) == 0 || j.Issues[0].Status == "cancelled" {
		return nil, errors.New("小队任务已取消，无法插单")
	}
	req.AgentID = strings.TrimSpace(req.AgentID)
	if req.AgentID == "" || !containsString(j.Squad.MemberIDs, req.AgentID) {
		return nil, fmt.Errorf("指定的专家智能体 %q 不在当前小队花名册中", req.AgentID)
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		return nil, errors.New("插单标题不能为空且不得超过 200 字符")
	}
	req.Instructions = strings.TrimSpace(req.Instructions)
	if req.Instructions == "" || len(req.Instructions) > 16000 {
		return nil, errors.New("插单排查指引不能为空且不得超过 16000 字符")
	}
	if req.WindowStart != "" || req.WindowEnd != "" {
		if err := ValidateTimeWindowFormat(req.WindowStart, req.WindowEnd); err != nil {
			return nil, fmt.Errorf("插单时间窗口格式非法: %w", err)
		}
	} else {
		req.WindowStart = j.WindowStart
		req.WindowEnd = j.WindowEnd
	}
	if len(j.Issues)+2 > squadMaxIssues(j) {
		return nil, fmt.Errorf("小队总阶段数已达上限 (%d)", squadMaxIssues(j))
	}
	for _, id := range req.ArtifactIssueIDs {
		source := Issue(j, id)
		if source == nil || source.Status != "done" || source.Result == nil || source.Result.Report == "" || source.Kind == "root" {
			return nil, errors.New("artifact 必须引用已完成阶段的成果报告")
		}
	}

	comp := strings.TrimSpace(req.Component)
	if comp == "" {
		var agentComps []string
		for _, b := range j.Config.Bindings {
			if b.AgentID == req.AgentID && b.Component != "" && !containsString(agentComps, b.Component) {
				agentComps = append(agentComps, b.Component)
			}
		}
		if len(agentComps) == 1 {
			comp = agentComps[0]
		} else if len(agentComps) > 1 {
			comp = strings.Join(agentComps, ", ")
		}
	}

	author := req.Author
	if author == "" {
		author = "admin"
	}

	// 若主任务处于非活跃运行态 (如 blocked, done, failed)，自动唤醒为 in_progress
	if j.Issues[0].Status != "in_progress" {
		j.Issues[0].Status = "in_progress"
		j.Issues[0].Phase = "squad_workflow"
		j.Issues[0].Error = ""
	}
	resetPassedAcceptanceForReopenedSquad(j)
	j.CreatedAt = now

	childID := ID("issue-")
	child := model.DiagnosisIssue{
		ID:               childID,
		ParentID:         j.Issues[0].ID,
		Kind:             "squad_member",
		AgentID:          req.AgentID,
		Component:        comp,
		Title:            req.Title,
		Question:         req.Instructions,
		Status:           "todo",
		Phase:            "queued",
		QueuedAt:         now,
		RequestKey:       fmt.Sprintf("human-%d", now.UnixNano()),
		ArtifactIssueIDs: append([]string{}, req.ArtifactIssueIDs...),
		WindowStart:      strings.TrimSpace(req.WindowStart),
		WindowEnd:        strings.TrimSpace(req.WindowEnd),
		InjectedBy:       author,
	}

	// 动态屏障挂载：将插单节点挂入正在等待的队长节点依赖中
	var waitingLeader *model.DiagnosisIssue
	for n := len(j.Issues) - 1; n >= 0; n-- {
		if j.Issues[n].Kind == "squad_leader" && (j.Issues[n].Phase == "waiting_members" || j.Issues[n].Status == "todo") {
			waitingLeader = &j.Issues[n]
			break
		}
	}
	j.Issues = append(j.Issues, child)
	if waitingLeader != nil {
		waitingLeader.Dependencies = append(waitingLeader.Dependencies, childID)
	} else {
		// 当前无等待中的队长（例如流程此前已 blocked 或已 done 结案），自动配套追加后置队长复核阶段
		reviewLeader := model.DiagnosisIssue{
			ID:           ID("issue-"),
			ParentID:     j.Issues[0].ID,
			Kind:         "squad_leader",
			Title:        "复核追问/插单阶段结果并继续推进",
			Question:     fmt.Sprintf("人工专家 [%s] 注入了追问/插单阶段 [%s]，请复核其执行报告并依据验收标准决定继续深入定位或更新最终交付结论。", author, req.Title),
			AgentID:      j.Squad.LeaderAgentID,
			Status:       "todo",
			Phase:        "waiting_members",
			QueuedAt:     now,
			Dependencies: []string{childID},
		}
		j.Issues = append(j.Issues, reviewLeader)
		j.Issues[0].Phase = "waiting_members"
	}

	squadMessage(j, j.Issues[0].ID, child.ID, child.ID, j.Squad.LeaderAgentID, author, "dispatch", fmt.Sprintf("【人工专家直接指派】%s\n%s", req.Title, req.Instructions), now)
	Event(j, child.ID, "squad.stage_injected", fmt.Sprintf("人工专家 [%s] 针对 %s 直接插入阶段任务: %s", author, req.AgentID, req.Title))
	RefreshSquadReportHierarchy(j)
	return &child, nil
}

// SteerSquadStage allows human operators to append commands or preemptively rectify an existing squad stage.
func SteerSquadStage(j *model.DiagnosisJob, stageID string, guidance string, preempt bool, now time.Time, author string) error {
	if j.Kind != "squad" {
		return errors.New("仅小队任务支持阶段纠偏与追加命令")
	}
	if len(j.Issues) == 0 || j.Issues[0].Status == "cancelled" {
		return errors.New("小队任务已取消，无法执行追问或纠偏")
	}
	target := Issue(j, stageID)
	if target == nil {
		return errors.New("指定阶段未找到")
	}
	guidance = strings.TrimSpace(guidance)
	if guidance == "" {
		return errors.New("纠偏与追加命令内容不能为空")
	}
	if len(guidance) > 16000 {
		return errors.New("命令内容过长")
	}
	if author == "" {
		author = "admin"
	}

	// 场景 A：针对 root 或 squad_leader 节点发起追问/纠偏
	if target.Kind == "root" || target.Kind == "squad_leader" {
		if target.Kind == "squad_leader" && target.Status == "todo" {
			target.Question += fmt.Sprintf("\n\n【人工专家补充追问/指令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
		} else if target.Kind == "squad_leader" && target.Status == "in_progress" {
			resetPassedAcceptanceForReopenedSquad(j)
			if preempt {
				target.Question += fmt.Sprintf("\n\n【人工专家抢占重跑纠偏命令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
				cancelRunningIssueRuns(j, target.ID, now)
				target.Status = "todo"
				target.Phase = "retry_queued"
				target.Error = ""
				target.Attempts = 0
				target.QueuedAt = now
				target.UnverifiedOperations = 0
				target.MemoryRevision++
				pauseRecovery(target, "preempted by human steer", now)
				invalidateSquadConsumers(j, target.ID, now)
			} else {
				target.Question += fmt.Sprintf("\n\n【人工专家在航补充提示】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
			}
		} else {
			// 唤醒主任务并追加新一轮队长协调节点（或挂入已有的 waiting_members 队长）
			if j.Issues[0].Status != "in_progress" {
				j.Issues[0].Status = "in_progress"
				j.Issues[0].Phase = "resumed"
				j.Issues[0].Error = ""
			}
			resetPassedAcceptanceForReopenedSquad(j)
			j.CreatedAt = now
			var waitingLeader *model.DiagnosisIssue
			for n := len(j.Issues) - 1; n >= 0; n-- {
				if j.Issues[n].Kind == "squad_leader" && (j.Issues[n].Phase == "waiting_members" || j.Issues[n].Status == "todo") {
					waitingLeader = &j.Issues[n]
					break
				}
			}
			if waitingLeader != nil {
				waitingLeader.Question += fmt.Sprintf("\n\n【人工专家补充追问/指令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
			} else {
				if len(j.Issues)+1 > squadMaxIssues(j) {
					return fmt.Errorf("小队总阶段数已达上限 (%d)", squadMaxIssues(j))
				}
				j.Issues = append(j.Issues, model.DiagnosisIssue{
					ID:       ID("issue-"),
					ParentID: j.Issues[0].ID,
					Kind:     "squad_leader",
					Title:    "根据人工追问继续深入排查",
					Question: guidance,
					AgentID:  j.Squad.LeaderAgentID,
					Status:   "todo",
					Phase:    "queued",
					QueuedAt: now,
				})
			}
		}
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
			ID:        ID("guidance-"),
			Author:    author,
			IssueID:   target.ID,
			Content:   guidance,
			CreatedAt: now,
		})
		squadMessage(j, j.Issues[0].ID, target.ID, target.ID, "", author, "comment", "追加追问指令："+guidance, now)
		Event(j, target.ID, "squad.stage_steered", fmt.Sprintf("人工专家 [%s] 针对 [%s] 下达了深入追问指令", author, target.Title))
		RefreshSquadReportHierarchy(j)
		return nil
	}

	// 场景 B：针对 squad_member 专家阶段发起纠偏或追问
	switch target.Status {
	case "todo":
		target.Question += fmt.Sprintf("\n\n【人工专家补充命令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
			ID:        ID("guidance-"),
			Author:    author,
			IssueID:   target.ID,
			Content:   guidance,
			CreatedAt: now,
		})
		squadMessage(j, j.Issues[0].ID, target.ID, target.ID, "", author, "comment", "补充指令："+guidance, now)
		Event(j, target.ID, "squad.stage_steered", fmt.Sprintf("人工专家 [%s] 对待执行阶段 [%s] 补充了命令", author, target.Title))
		return nil

	case "in_progress":
		if preempt {
			target.Question += fmt.Sprintf("\n\n【人工专家抢占重跑纠偏命令】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
			cancelRunningIssueRuns(j, target.ID, now)
			target.Status = "todo"
			target.Phase = "retry_queued"
			target.Error = ""
			target.Attempts = 0
			target.QueuedAt = now
			target.UnverifiedOperations = 0
			target.MemoryRevision++
			pauseRecovery(target, "preempted by human steer", now)
			invalidateSquadConsumers(j, target.ID, now)
			RefreshSquadReportHierarchy(j)
			j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
				ID:        ID("guidance-"),
				Author:    author,
				IssueID:   target.ID,
				Content:   "【抢占纠偏】" + guidance,
				CreatedAt: now,
			})
			squadMessage(j, j.Issues[0].ID, target.ID, target.ID, "", author, "comment", "抢占中止并纠偏重跑："+guidance, now)
			Event(j, target.ID, "squad.stage_steered", fmt.Sprintf("人工专家 [%s] 对正在执行的阶段 [%s] 发起抢占纠偏重跑", author, target.Title))
			return nil
		}
		// 温和追加
		target.Question += fmt.Sprintf("\n\n【人工专家在航补充提示】(%s 下达于 %s):\n%s", author, now.Format("15:04:05"), guidance)
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{
			ID:        ID("guidance-"),
			Author:    author,
			IssueID:   target.ID,
			Content:   guidance,
			CreatedAt: now,
		})
		squadMessage(j, j.Issues[0].ID, target.ID, target.ID, "", author, "comment", "在航补充指令："+guidance, now)
		Event(j, target.ID, "squad.stage_steered", fmt.Sprintf("人工专家 [%s] 向正在执行的阶段 [%s] 注入在航指令", author, target.Title))
		return nil

	case "done", "failed", "blocked":
		// 已完成、失败或受阻的阶段：派生一个带有前序报告引用的新专家任务，并挂载到当前 waiting_members
		req := model.SquadInjectStageRequest{
			AgentID:          target.AgentID,
			Component:        target.Component,
			Title:            fmt.Sprintf("%s (追加排查)", target.Title),
			Instructions:     fmt.Sprintf("基于前序阶段 [%s] 的分析成果，人工专家追加以下排查指令：\n%s", target.ID, guidance),
			WindowStart:      target.WindowStart,
			WindowEnd:        target.WindowEnd,
			ArtifactIssueIDs: []string{target.ID},
			Author:           author,
		}
		if target.Status != "done" || target.Result == nil || target.Result.Report == "" {
			req.ArtifactIssueIDs = nil
		}
		_, err := InjectSquadStage(j, req, now)
		return err

	default:
		return fmt.Errorf("当前阶段状态 %s 不支持纠偏", target.Status)
	}
}

// InviteSquadSpecialist dynamically enrolls an authorized specialist agent into an active squad job.
// When caller.ID is non-empty, caller must be the squad leader and satisfy target's A2A policy.
func InviteSquadSpecialist(j *model.DiagnosisJob, target model.DiagnosisAgent, targetBindings []model.DiagnosisBinding, inviter string, callerIsLeader bool, caller model.DiagnosisAgent, now time.Time) error {
	if j == nil || j.Kind != "squad" || j.Squad == nil {
		return errors.New("仅协同小队任务支持动态邀请专家成员")
	}
	if len(j.Issues) == 0 {
		return errors.New("小队任务状态异常：缺少根任务")
	}
	switch j.Issues[0].Status {
	case "done", "failed", "cancelled":
		return fmt.Errorf("任务已处于终态 (%s)，无法动态邀请新专家", j.Issues[0].Status)
	}
	targetID := strings.TrimSpace(target.ID)
	if targetID == "" {
		return errors.New("目标专家 Agent ID 不能为空")
	}
	if containsString(j.Squad.MemberIDs, targetID) {
		return fmt.Errorf("专家 %s 已在当前小队成员列表中", targetID)
	}
	if len(j.Squad.MemberIDs) >= 32 {
		return errors.New("小队成员数量已达上限 (32)")
	}
	if caller.ID != "" {
		if !callerIsLeader {
			return errors.New("仅小队队长可动态邀请新专家加入")
		}
		if j.Squad != nil && !j.Squad.AllowsDynamicInvite() {
			return errors.New("当前小队分发策略禁止队长动态邀请外部专家")
		}
		if allowed, reason := CanAgentInvokeAgent(caller, target, true); !allowed {
			return fmt.Errorf("A2A 策略拒绝邀请专家 %s: %s", targetID, reason)
		}
	}
	// Detach target agent snapshot before appending.
	var targetCopy model.DiagnosisAgent
	rawAgent, err := json.Marshal(target)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(rawAgent, &targetCopy); err != nil {
		return err
	}
	j.Squad.MemberIDs = append(j.Squad.MemberIDs, targetID)
	hasAgent := false
	for _, a := range j.Config.Agents {
		if a.ID == targetID {
			hasAgent = true
			break
		}
	}
	if !hasAgent {
		j.Config.Agents = append(j.Config.Agents, targetCopy)
	}
	if j.ArchiveID != "" && len(targetBindings) > 0 {
		existingBinding := make(map[string]bool, len(j.Config.Bindings))
		for _, b := range j.Config.Bindings {
			existingBinding[b.AgentID+"\x00"+strings.ToLower(strings.TrimSpace(b.Component))] = true
		}
		for _, b := range targetBindings {
			if b.AgentID != targetID {
				continue
			}
			key := b.AgentID + "\x00" + strings.ToLower(strings.TrimSpace(b.Component))
			if existingBinding[key] {
				continue
			}
			bCopy := b
			if !containsString(j.Squad.MemberIDs, bCopy.FallbackAgentID) {
				bCopy.FallbackAgentID = ""
			}
			j.Config.Bindings = append(j.Config.Bindings, bCopy)
			existingBinding[key] = true
		}
	}
	actor := strings.TrimSpace(inviter)
	if actor == "" {
		actor = "system"
	}
	label := strings.TrimSpace(target.Name)
	if label == "" {
		label = targetID
	}
	msg := fmt.Sprintf("[%s] 动态邀请专家 %s (%s) 加入当前小队", actor, label, targetID)
	Event(j, j.Issues[0].ID, "squad.specialist_invited", msg)
	squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", actor, "comment", msg, now)
	return nil
}
