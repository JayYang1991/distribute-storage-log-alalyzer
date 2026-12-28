package diagnosis

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

// SquadRoutingRuleMatch records why a routing rule matched a given task request.
type SquadRoutingRuleMatch struct {
	RuleID         string   `json:"rule_id"`
	Name           string   `json:"name"`
	Priority       int      `json:"priority,omitempty"`
	MatchedReasons []string `json:"matched_reasons,omitempty"`
	Enforce        bool     `json:"enforce,omitempty"`
	StagePresetID  string   `json:"stage_preset_id,omitempty"`
	FastPathSolo   bool     `json:"fast_path_solo,omitempty"`
}

// SquadRoutingDecision is the deterministic output of evaluating a squad's routing rules,
// member profiles, dispatch policy, and per-job overrides before creating or previewing a task.
type SquadRoutingDecision struct {
	EffectiveMode     string                      `json:"effective_mode"`
	RoutingStrategy   string                      `json:"routing_strategy"`
	ActivePresetGroup string                      `json:"active_preset_group,omitempty"`
	MatchedRules      []SquadRoutingRuleMatch     `json:"matched_rules,omitempty"`
	RecommendedAgents []string                    `json:"recommended_agents,omitempty"`
	RequiredAgents    []string                    `json:"required_agents,omitempty"`
	ExcludedAgents    []string                    `json:"excluded_agents,omitempty"`
	TargetComponents  []string                    `json:"target_components,omitempty"`
	ExtraInstructions []string                    `json:"extra_instructions,omitempty"`
	FastPathSolo      bool                        `json:"fast_path_solo,omitempty"`
	FastPathAgentID   string                      `json:"fast_path_agent_id,omitempty"`
	FastPathComponent string                      `json:"fast_path_component,omitempty"`
	FastPathReason    string                      `json:"fast_path_reason,omitempty"`
	SeededStages      []model.SquadStageBlueprint `json:"seeded_stages,omitempty"`
	HasEnforcedRule   bool                        `json:"has_enforced_rule,omitempty"`
	Warnings          []string                    `json:"warnings,omitempty"`
}

func squadMaxRounds(j *model.DiagnosisJob) int {
	if j == nil || j.Squad == nil {
		return maxSquadRounds
	}
	return j.Squad.EffectiveMaxRounds()
}

func squadMaxIssues(j *model.DiagnosisJob) int {
	if j == nil || j.Squad == nil {
		return maxSquadIssues
	}
	return j.Squad.EffectiveMaxTotalStages()
}

func squadMaxAssignmentsPerRound(j *model.DiagnosisJob) int {
	if j == nil || j.Squad == nil {
		return 16
	}
	return j.Squad.EffectiveMaxAssignmentsPerRound()
}

func appendUniqueString(dst []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" || containsString(dst, val) {
		return dst
	}
	return append(dst, val)
}

func isValidDispatchMode(mode string) bool {
	switch mode {
	case "", "leader_free", "blueprint_seed", "blueprint_strict":
		return true
	default:
		return false
	}
}

func isValidMemberDispatchMode(mode string) bool {
	switch mode {
	case "", "auto", "required", "standby", "reviewer":
		return true
	default:
		return false
	}
}

func isValidRoutingStrategy(strategy string) bool {
	switch strategy {
	case "", "llm", "rules_first", "rules_only":
		return true
	default:
		return false
	}
}

// ValidateSquadDispatchExtensions validates member_profiles, dispatch_policy,
// routing_rules, and stage_blueprints for a single AgentSquad.
func ValidateSquadDispatchExtensions(s model.AgentSquad, members map[string]bool) error {
	if len(s.MemberProfiles) > 32 {
		return fmt.Errorf("小队 %s member_profiles 最多 32 条", s.ID)
	}
	seenProfiles := map[string]bool{}
	for _, p := range s.MemberProfiles {
		aid := strings.TrimSpace(p.AgentID)
		if aid == "" || !members[aid] {
			return fmt.Errorf("小队 %s member_profiles 引用了非小队成员 %q", s.ID, p.AgentID)
		}
		if seenProfiles[aid] {
			return fmt.Errorf("小队 %s member_profiles 存在重复的成员配置 %q", s.ID, aid)
		}
		seenProfiles[aid] = true
		if len(p.Role) > 80 {
			return fmt.Errorf("小队 %s 成员 %s 的 role 不能超过 80 字节", s.ID, aid)
		}
		if len(p.Responsibility) > 4000 {
			return fmt.Errorf("小队 %s 成员 %s 的 responsibility 不能超过 4000 字节", s.ID, aid)
		}
		if len(p.Capabilities) > 32 {
			return fmt.Errorf("小队 %s 成员 %s 的 capabilities 最多 32 项", s.ID, aid)
		}
		if !isValidMemberDispatchMode(p.DispatchMode) {
			return fmt.Errorf("小队 %s 成员 %s 的 dispatch_mode %q 非法", s.ID, aid, p.DispatchMode)
		}
		if p.Priority < 0 || p.Priority > 100 {
			return fmt.Errorf("小队 %s 成员 %s 的 priority 必须在 0..100 之间", s.ID, aid)
		}
		if p.MaxTasksPerJob < 0 || p.MaxTasksPerJob > 32 {
			return fmt.Errorf("小队 %s 成员 %s 的 max_tasks_per_job 必须在 0..32 之间", s.ID, aid)
		}
		if fb := strings.TrimSpace(p.FallbackAgentID); fb != "" {
			if fb == aid {
				return fmt.Errorf("小队 %s 成员 %s 的 fallback_agent_id 不能指向自己", s.ID, aid)
			}
			if !members[fb] {
				return fmt.Errorf("小队 %s 成员 %s 的 fallback_agent_id %q 不在小队成员中", s.ID, aid, fb)
			}
		}
	}

	if dp := s.DispatchPolicy; dp != nil {
		if !isValidDispatchMode(dp.Mode) {
			return fmt.Errorf("小队 %s dispatch_policy.mode %q 非法", s.ID, dp.Mode)
		}
		if dp.MaxRounds < 0 || dp.MaxRounds > 32 {
			return fmt.Errorf("小队 %s dispatch_policy.max_rounds 必须在 0..32 之间", s.ID)
		}
		if dp.MaxAssignmentsPerRound < 0 || dp.MaxAssignmentsPerRound > 32 {
			return fmt.Errorf("小队 %s dispatch_policy.max_assignments_per_round 必须在 0..32 之间", s.ID)
		}
		if dp.MaxTotalStages != 0 && (dp.MaxTotalStages < 4 || dp.MaxTotalStages > 128) {
			return fmt.Errorf("小队 %s dispatch_policy.max_total_stages 必须为 0 或在 4..128 之间", s.ID)
		}
		if !isValidRoutingStrategy(dp.RoutingStrategy) {
			return fmt.Errorf("小队 %s dispatch_policy.routing_strategy %q 非法", s.ID, dp.RoutingStrategy)
		}
		if len(dp.DefaultCriteria) > 12 {
			return fmt.Errorf("小队 %s dispatch_policy.default_criteria 最多 12 条", s.ID)
		}
		seenCrit := map[string]bool{}
		for _, c := range dp.DefaultCriteria {
			if !acceptanceID.MatchString(c.ID) || seenCrit[c.ID] {
				return fmt.Errorf("小队 %s default_criteria ID %q 非法或重复", s.ID, c.ID)
			}
			if strings.TrimSpace(c.Description) == "" || len(c.Description) > 2000 || strings.TrimSpace(c.Verification) == "" || len(c.Verification) > 2000 {
				return fmt.Errorf("小队 %s default_criteria %s 需要有效的描述与验证方法（最多 2000 字节）", s.ID, c.ID)
			}
			seenCrit[c.ID] = true
		}
	}

	if len(s.RoutingRules) > 32 {
		return fmt.Errorf("小队 %s routing_rules 最多 32 条", s.ID)
	}
	seenRules := map[string]bool{}
	for _, r := range s.RoutingRules {
		rid := strings.TrimSpace(r.ID)
		if rid == "" || len(rid) > 80 || seenRules[rid] {
			return fmt.Errorf("小队 %s routing_rules ID %q 必须唯一且不超过 80 字节", s.ID, r.ID)
		}
		seenRules[rid] = true
		if strings.TrimSpace(r.Name) == "" || len(r.Name) > 120 {
			return fmt.Errorf("小队 %s 路由规则 %s 名称必填且不超过 120 字节", s.ID, rid)
		}
		if len(r.Regex) > 512 {
			return fmt.Errorf("小队 %s 路由规则 %s 正则长度不能超过 512 字节", s.ID, rid)
		}
		if strings.TrimSpace(r.Regex) != "" {
			if _, err := regexp.Compile(r.Regex); err != nil {
				return fmt.Errorf("小队 %s 路由规则 %s 正则非法: %w", s.ID, rid, err)
			}
		}
		if len(r.ExtraInstructions) > 4000 {
			return fmt.Errorf("小队 %s 路由规则 %s extra_instructions 不能超过 4000 字节", s.ID, rid)
		}
		targetSet := map[string]bool{}
		for _, aid := range r.TargetAgentIDs {
			aid = strings.TrimSpace(aid)
			if !members[aid] {
				return fmt.Errorf("小队 %s 路由规则 %s target_agent_ids 引用了非小队成员 %q", s.ID, rid, aid)
			}
			targetSet[aid] = true
		}
		for _, ex := range r.ExcludeAgentIDs {
			ex = strings.TrimSpace(ex)
			if !members[ex] {
				return fmt.Errorf("小队 %s 路由规则 %s exclude_agent_ids 引用了非小队成员 %q", s.ID, rid, ex)
			}
			if targetSet[ex] {
				return fmt.Errorf("小队 %s 路由规则 %s 不能同时指定并排除同一成员 %q", s.ID, rid, ex)
			}
		}
	}

	if len(s.StageBlueprints) > 32 {
		return fmt.Errorf("小队 %s stage_blueprints 最多 32 个阶段", s.ID)
	}
	byGroup := map[string]map[string]model.SquadStageBlueprint{}
	for _, bp := range s.StageBlueprints {
		bid := strings.TrimSpace(bp.ID)
		grp := strings.TrimSpace(bp.Group)
		if bid == "" || len(bid) > 80 {
			return fmt.Errorf("小队 %s stage_blueprints 阶段 ID 必填且不超过 80 字节", s.ID)
		}
		if strings.TrimSpace(bp.Title) == "" || len(bp.Title) > 200 {
			return fmt.Errorf("小队 %s 蓝图阶段 %s 标题必填且不超过 200 字节", s.ID, bid)
		}
		if !members[strings.TrimSpace(bp.AgentID)] {
			return fmt.Errorf("小队 %s 蓝图阶段 %s 引用了非小队成员 %q", s.ID, bid, bp.AgentID)
		}
		if strings.TrimSpace(bp.Instructions) == "" || len(bp.Instructions) > 16000 {
			return fmt.Errorf("小队 %s 蓝图阶段 %s instructions 必填且不超过 16000 字节", s.ID, bid)
		}
		if byGroup[grp] == nil {
			byGroup[grp] = map[string]model.SquadStageBlueprint{}
		}
		if _, dup := byGroup[grp][bid]; dup {
			return fmt.Errorf("小队 %s 蓝图分组 %q 下存在重复阶段 ID %q", s.ID, grp, bid)
		}
		byGroup[grp][bid] = bp
	}
	for grp, stages := range byGroup {
		state := map[string]int{}
		var visit func(string) error
		visit = func(id string) error {
			if state[id] == 1 {
				return fmt.Errorf("小队 %s 蓝图分组 %q 存在循环依赖（涉及 %s）", s.ID, grp, id)
			}
			if state[id] == 2 {
				return nil
			}
			bp, ok := stages[id]
			if !ok {
				return fmt.Errorf("小队 %s 蓝图分组 %q 依赖了不存在或跨组的阶段 %q", s.ID, grp, id)
			}
			state[id] = 1
			seenDep := map[string]bool{}
			for _, dep := range bp.DependsOn {
				dep = strings.TrimSpace(dep)
				if dep == "" {
					continue
				}
				if seenDep[dep] {
					return fmt.Errorf("小队 %s 蓝图阶段 %s 存在重复依赖 %q", s.ID, id, dep)
				}
				seenDep[dep] = true
				if err := visit(dep); err != nil {
					return err
				}
			}
			state[id] = 2
			return nil
		}
		for id := range stages {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateSquadDispatchOverrides verifies per-job dispatch overrides against the target squad.
func ValidateSquadDispatchOverrides(squad *model.AgentSquad, overrides *model.SquadDispatchOverrides) error {
	if squad == nil || overrides == nil {
		return nil
	}
	if !isValidDispatchMode(overrides.DispatchMode) {
		return fmt.Errorf("无效的 dispatch_mode: %q", overrides.DispatchMode)
	}
	reqSet := map[string]bool{}
	for _, id := range overrides.RequireAgents {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !containsString(squad.MemberIDs, id) {
			return fmt.Errorf("require_agents 中的 %q 不在小队成员列表中", id)
		}
		reqSet[id] = true
	}
	for _, id := range overrides.ExcludeAgents {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if !containsString(squad.MemberIDs, id) {
			return fmt.Errorf("exclude_agents 中的 %q 不在小队成员列表中", id)
		}
		if reqSet[id] {
			return fmt.Errorf("不能在单次任务覆盖中同时要求并排除成员 %q", id)
		}
	}
	return nil
}

// RenderBlueprintInstructions replaces supported task placeholders in blueprint instructions.
func RenderBlueprintInstructions(tpl, title, description, archiveID string) string {
	return strings.NewReplacer(
		"{{title}}", title,
		"{{description}}", description,
		"{{archive_id}}", archiveID,
	).Replace(tpl)
}

// FormatSquadDivisionGuidance summarizes per-squad member profiles and dispatch rules for the Leader.
func FormatSquadDivisionGuidance(squad *model.AgentSquad, bindings []model.DiagnosisBinding) string {
	if squad == nil {
		return ""
	}
	hasProfiles := len(squad.MemberProfiles) > 0
	hasPolicy := squad.DispatchPolicy != nil && (squad.DispatchPolicy.Mode != "" ||
		squad.DispatchPolicy.RoutingStrategy != "" ||
		squad.DispatchPolicy.RequireIndependentReview ||
		(squad.DispatchPolicy.AllowDynamicInvite != nil && !*squad.DispatchPolicy.AllowDynamicInvite))
	if !hasProfiles && !hasPolicy {
		return ""
	}

	var b strings.Builder
	b.WriteString("【小队分工与分发策略契约】\n")
	if hasPolicy {
		b.WriteString(fmt.Sprintf("- 分发模式: %s | 路由策略: %s | 轮次上限: %d | 单轮分派上限: %d | 总阶段上限: %d\n",
			squad.EffectiveDispatchMode(),
			squad.EffectiveRoutingStrategy(),
			squad.EffectiveMaxRounds(),
			squad.EffectiveMaxAssignmentsPerRound(),
			squad.EffectiveMaxTotalStages()))
		if !squad.AllowsDynamicInvite() {
			b.WriteString("- 动态邀请: 已禁止调用 invite_specialist 临时拉入外部专家\n")
		}
		if squad.DispatchPolicy != nil && squad.DispatchPolicy.RequireIndependentReview {
			b.WriteString("- 独立复核: 结案前必须存在至少一个已完成的独立复核阶段（优先 reviewer 角色成员，否则非队长成员）\n")
		}
	}
	if hasProfiles {
		b.WriteString("- 成员分工矩阵:\n")
		profiles := append([]model.SquadMemberProfile(nil), squad.MemberProfiles...)
		sort.SliceStable(profiles, func(i, j int) bool {
			return profiles[i].Priority > profiles[j].Priority
		})
		for _, p := range profiles {
			var parts []string
			if strings.TrimSpace(p.Role) != "" {
				parts = append(parts, "角色="+strings.TrimSpace(p.Role))
			}
			if p.DispatchMode != "" {
				parts = append(parts, "调度="+p.DispatchMode)
			}
			if p.Priority > 0 {
				parts = append(parts, fmt.Sprintf("优先级=%d", p.Priority))
			}
			if p.FallbackAgentID != "" {
				parts = append(parts, "备选="+p.FallbackAgentID)
			}
			if p.MaxTasksPerJob > 0 {
				parts = append(parts, fmt.Sprintf("单任务上限=%d", p.MaxTasksPerJob))
			}
			if len(p.Capabilities) > 0 {
				parts = append(parts, "能力="+strings.Join(p.Capabilities, "/"))
			}
			var comps []string
			for _, bind := range bindings {
				if bind.AgentID == p.AgentID && strings.TrimSpace(bind.Component) != "" && !containsString(comps, bind.Component) {
					comps = append(comps, bind.Component)
				}
			}
			if len(comps) > 0 {
				parts = append(parts, "组件="+strings.Join(comps, "/"))
			}
			line := fmt.Sprintf("  • %s", p.AgentID)
			if len(parts) > 0 {
				line += " (" + strings.Join(parts, ", ") + ")"
			}
			if strings.TrimSpace(p.Responsibility) != "" {
				line += ": " + boundedText(strings.TrimSpace(p.Responsibility), 300)
			}
			b.WriteString(line + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// EvaluateSquadRouting evaluates routing rules, member profiles, dispatch policy, and
// optional per-job overrides deterministically without side effects.
func EvaluateSquadRouting(title, description string, archiveTags []string, squad *model.AgentSquad, cfg model.DiagnosisConfig, overrides *model.SquadDispatchOverrides) SquadRoutingDecision {
	decision := SquadRoutingDecision{
		EffectiveMode:   squad.EffectiveDispatchMode(),
		RoutingStrategy: squad.EffectiveRoutingStrategy(),
	}
	if squad == nil {
		return decision
	}
	if overrides != nil && strings.TrimSpace(overrides.DispatchMode) != "" {
		decision.EffectiveMode = strings.TrimSpace(overrides.DispatchMode)
	}

	combined := strings.ToLower(strings.TrimSpace(title + " " + description))
	combinedRaw := strings.TrimSpace(title + " " + description)
	tagSet := map[string]bool{}
	for _, t := range archiveTags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			tagSet[t] = true
		}
	}

	// Sort enabled rules by Priority DESC preserving config order on ties.
	rules := make([]model.SquadRoutingRule, 0, len(squad.RoutingRules))
	for _, r := range squad.RoutingRules {
		if r.Enabled {
			rules = append(rules, r)
		}
	}
	sort.SliceStable(rules, func(i, j int) bool {
		return rules[i].Priority > rules[j].Priority
	})

	var fastPathRule *model.SquadRoutingRule
	for idx := range rules {
		r := &rules[idx]
		var reasons []string
		hasCond := false

		// Keywords condition (any match)
		var cleanKWs []string
		for _, kw := range r.Keywords {
			kw = strings.TrimSpace(kw)
			if kw != "" {
				cleanKWs = append(cleanKWs, kw)
			}
		}
		if len(cleanKWs) > 0 {
			hasCond = true
			matched := false
			for _, kw := range cleanKWs {
				if strings.Contains(combined, strings.ToLower(kw)) {
					reasons = append(reasons, "keyword:"+kw)
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}

		// Regex condition
		if rx := strings.TrimSpace(r.Regex); rx != "" {
			hasCond = true
			re, err := regexp.Compile(rx)
			if err != nil {
				decision.Warnings = append(decision.Warnings, fmt.Sprintf("规则 %s 正则编译失败: %v", r.ID, err))
				continue
			}
			if !re.MatchString(combinedRaw) {
				continue
			}
			reasons = append(reasons, "regex:"+rx)
		}

		// ArchiveTags condition (any match)
		var cleanTags []string
		for _, tag := range r.ArchiveTags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				cleanTags = append(cleanTags, tag)
			}
		}
		if len(cleanTags) > 0 {
			hasCond = true
			matched := false
			for _, tag := range cleanTags {
				if tagSet[strings.ToLower(tag)] {
					reasons = append(reasons, "tag:"+tag)
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}

		if !hasCond {
			reasons = append(reasons, "default")
		}

		decision.MatchedRules = append(decision.MatchedRules, SquadRoutingRuleMatch{
			RuleID:         r.ID,
			Name:           r.Name,
			Priority:       r.Priority,
			MatchedReasons: reasons,
			Enforce:        r.Enforce,
			StagePresetID:  strings.TrimSpace(r.StagePresetID),
			FastPathSolo:   r.ForceFastPathSolo,
		})
		if r.Enforce {
			decision.HasEnforcedRule = true
		}
		for _, aid := range r.TargetAgentIDs {
			decision.RecommendedAgents = appendUniqueString(decision.RecommendedAgents, aid)
			if r.Enforce || decision.RoutingStrategy == "rules_first" || decision.RoutingStrategy == "rules_only" {
				decision.RequiredAgents = appendUniqueString(decision.RequiredAgents, aid)
			}
		}
		for _, comp := range r.TargetComponents {
			decision.TargetComponents = appendUniqueString(decision.TargetComponents, comp)
		}
		for _, ex := range r.ExcludeAgentIDs {
			decision.ExcludedAgents = appendUniqueString(decision.ExcludedAgents, ex)
		}
		if decision.ActivePresetGroup == "" && strings.TrimSpace(r.StagePresetID) != "" {
			decision.ActivePresetGroup = strings.TrimSpace(r.StagePresetID)
		}
		if extra := strings.TrimSpace(r.ExtraInstructions); extra != "" {
			decision.ExtraInstructions = appendUniqueString(decision.ExtraInstructions, extra)
		}
		if fastPathRule == nil && r.ForceFastPathSolo {
			fastPathRule = r
		}
	}

	// Merge member profile required agents (unless excluded).
	for _, ex := range func() []string {
		if overrides != nil {
			return overrides.ExcludeAgents
		}
		return nil
	}() {
		decision.ExcludedAgents = appendUniqueString(decision.ExcludedAgents, ex)
	}
	if overrides != nil {
		for _, aid := range overrides.RequireAgents {
			decision.RequiredAgents = appendUniqueString(decision.RequiredAgents, aid)
			decision.RecommendedAgents = appendUniqueString(decision.RecommendedAgents, aid)
		}
		for _, comp := range overrides.TargetComponents {
			decision.TargetComponents = appendUniqueString(decision.TargetComponents, comp)
		}
		if strings.TrimSpace(overrides.StagePresetID) != "" {
			decision.ActivePresetGroup = strings.TrimSpace(overrides.StagePresetID)
		}
	}
	for _, p := range squad.MemberProfiles {
		if p.DispatchMode == "required" && !containsString(decision.ExcludedAgents, p.AgentID) {
			decision.RequiredAgents = appendUniqueString(decision.RequiredAgents, p.AgentID)
			decision.RecommendedAgents = appendUniqueString(decision.RecommendedAgents, p.AgentID)
		}
	}

	// Prune any excluded agents from RequiredAgents / RecommendedAgents and warn if conflicted.
	var finalRequired []string
	for _, aid := range decision.RequiredAgents {
		if containsString(decision.ExcludedAgents, aid) {
			decision.Warnings = append(decision.Warnings, fmt.Sprintf("成员 %s 同时命中必派与排除规则，排除优先级更高", aid))
			continue
		}
		finalRequired = append(finalRequired, aid)
	}
	decision.RequiredAgents = finalRequired

	var finalRecommended []string
	for _, aid := range decision.RecommendedAgents {
		if containsString(decision.ExcludedAgents, aid) {
			continue
		}
		finalRecommended = append(finalRecommended, aid)
	}
	decision.RecommendedAgents = finalRecommended

	// Evaluate fast-path solo eligibility.
	hasMultiAgentOverride := overrides != nil && (len(overrides.RequireAgents) > 1 || overrides.StagePresetID != "" || overrides.DispatchMode == "blueprint_seed" || overrides.DispatchMode == "blueprint_strict")
	if !hasMultiAgentOverride {
		// Priority 1: explicit rule ForceFastPathSolo with exactly 1 non-excluded target agent.
		if fastPathRule != nil {
			var eligible []string
			for _, aid := range fastPathRule.TargetAgentIDs {
				if !containsString(decision.ExcludedAgents, aid) {
					eligible = appendUniqueString(eligible, aid)
				}
			}
			if len(eligible) == 1 {
				decision.FastPathSolo = true
				decision.FastPathAgentID = eligible[0]
				if len(fastPathRule.TargetComponents) == 1 {
					decision.FastPathComponent = strings.TrimSpace(fastPathRule.TargetComponents[0])
				} else {
					for _, b := range cfg.Bindings {
						if b.AgentID == eligible[0] && strings.TrimSpace(b.Component) != "" {
							decision.FastPathComponent = b.Component
							break
						}
					}
				}
				decision.FastPathReason = fmt.Sprintf("命中规则 %s 强制快速通道", fastPathRule.Name)
			}
		}

		// Priority 2: squad EnableFastPathSolo using member profile capabilities or legacy bindings.
		if !decision.FastPathSolo && squad.SchedulingPolicy != nil && squad.SchedulingPolicy.EnableFastPathSolo {
			if len(squad.MemberProfiles) > 0 {
				var capMatched []string
				for _, p := range squad.MemberProfiles {
					if containsString(decision.ExcludedAgents, p.AgentID) {
						continue
					}
					for _, capTag := range p.Capabilities {
						capLower := strings.ToLower(strings.TrimSpace(capTag))
						if capLower != "" && strings.Contains(combined, capLower) {
							capMatched = appendUniqueString(capMatched, p.AgentID)
							break
						}
					}
				}
				if len(capMatched) == 1 {
					decision.FastPathSolo = true
					decision.FastPathAgentID = capMatched[0]
					for _, b := range cfg.Bindings {
						if b.AgentID == capMatched[0] && strings.TrimSpace(b.Component) != "" {
							decision.FastPathComponent = b.Component
							break
						}
					}
					decision.FastPathReason = fmt.Sprintf("单成员能力标签命中 (%s)", capMatched[0])
				}
			}
			if !decision.FastPathSolo {
				if aid, comp, ok := evaluateLegacyComponentFastPath(title, description, squad, cfg); ok && !containsString(decision.ExcludedAgents, aid) {
					decision.FastPathSolo = true
					decision.FastPathAgentID = aid
					decision.FastPathComponent = comp
					decision.FastPathReason = fmt.Sprintf("单组件绑定命中 (%s)", comp)
				}
			}
		}
	}

	// Resolve seeded blueprint stages when in blueprint mode or explicit preset requested.
	shouldSeed := (decision.EffectiveMode == "blueprint_seed" || decision.EffectiveMode == "blueprint_strict") ||
		(decision.ActivePresetGroup != "" && decision.ActivePresetGroup != "none")
	if shouldSeed && decision.ActivePresetGroup != "none" && len(squad.StageBlueprints) > 0 {
		selectedGroup := decision.ActivePresetGroup
		var filtered []model.SquadStageBlueprint
		for _, bp := range squad.StageBlueprints {
			if strings.TrimSpace(bp.Group) == selectedGroup {
				filtered = append(filtered, bp)
			}
		}
		if len(filtered) == 0 && selectedGroup != "" {
			decision.Warnings = append(decision.Warnings, fmt.Sprintf("未找到分组为 %q 的阶段蓝图，已回退为空", selectedGroup))
		} else {
			ordered := topologicalSortBlueprints(filtered)
			kept := map[string]bool{}
			skipped := map[string]bool{}
			for _, bp := range ordered {
				if containsString(decision.ExcludedAgents, bp.AgentID) {
					skipped[bp.ID] = true
					if !bp.Optional {
						decision.Warnings = append(decision.Warnings, fmt.Sprintf("蓝图阶段 %s (%s) 被排除规则跳过", bp.ID, bp.AgentID))
					}
					continue
				}
				kept[bp.ID] = true
			}
			for _, bp := range ordered {
				if skipped[bp.ID] {
					continue
				}
				bpCopy := bp
				var cleanDeps []string
				for _, dep := range bp.DependsOn {
					if kept[dep] {
						cleanDeps = append(cleanDeps, dep)
					}
				}
				bpCopy.DependsOn = cleanDeps
				decision.SeededStages = append(decision.SeededStages, bpCopy)
			}
		}
	}

	return decision
}

func topologicalSortBlueprints(stages []model.SquadStageBlueprint) []model.SquadStageBlueprint {
	byID := make(map[string]model.SquadStageBlueprint, len(stages))
	for _, s := range stages {
		byID[s.ID] = s
	}
	visited := map[string]bool{}
	var out []model.SquadStageBlueprint
	var visit func(id string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		bp, ok := byID[id]
		if !ok {
			return
		}
		for _, dep := range bp.DependsOn {
			visit(dep)
		}
		out = append(out, bp)
	}
	for _, s := range stages {
		visit(s.ID)
	}
	return out
}

func evaluateLegacyComponentFastPath(title, description string, squad *model.AgentSquad, cfg model.DiagnosisConfig) (agentID, component string, ok bool) {
	if squad == nil || squad.SchedulingPolicy == nil || !squad.SchedulingPolicy.EnableFastPathSolo {
		return "", "", false
	}
	if len(cfg.Bindings) == 0 || len(squad.MemberIDs) == 0 {
		return "", "", false
	}
	var filteredBindings []model.DiagnosisBinding
	for _, b := range cfg.Bindings {
		if containsString(squad.MemberIDs, b.AgentID) {
			filteredBindings = append(filteredBindings, b)
		}
	}
	if len(filteredBindings) == 0 {
		return "", "", false
	}
	filteredCfg := cfg
	filteredCfg.Bindings = filteredBindings
	text := strings.ToLower(strings.TrimSpace(title + " " + description))
	var matched []model.DiagnosisBinding
	for _, b := range filteredBindings {
		comp := strings.ToLower(strings.TrimSpace(b.Component))
		if comp != "" && strings.Contains(text, comp) {
			matched = append(matched, b)
		}
	}
	if len(matched) == 1 {
		return matched[0].AgentID, matched[0].Component, true
	}
	if len(matched) > 1 {
		return "", "", false
	}
	triage := fallbackSRETriage(title+" "+description, filteredCfg)
	if triage != nil && len(triage.DispatchedTasks) == 1 && len(filteredBindings) == 1 {
		return filteredBindings[0].AgentID, filteredBindings[0].Component, true
	}
	return "", "", false
}
