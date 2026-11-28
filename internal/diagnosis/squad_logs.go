package diagnosis

import (
	"strings"

	"dist-log-analyzer/internal/model"
)

// SquadArchiveBindings is the single scope policy for catalog, reads, downloads
// and evidence. A member cannot gain another component by choosing a tool name.
func SquadArchiveBindings(j *model.DiagnosisJob, issue *model.DiagnosisIssue) []model.DiagnosisBinding {
	if j == nil || issue == nil || j.Kind != "squad" || j.ArchiveID == "" || j.Squad == nil {
		return nil
	}
	var result []model.DiagnosisBinding
	leader := issue.Kind == "squad_leader" && issue.AgentID == j.Squad.LeaderAgentID
	for _, binding := range j.Config.Bindings {
		if containsString(j.Squad.MemberIDs, binding.AgentID) && (leader || binding.AgentID == issue.AgentID) {
			result = append(result, binding)
		}
	}
	if len(result) > 0 {
		return result
	}
	// Fallback when no explicit bindings matched this issue in an archive squad:
	// If the entire job configuration has no component bindings, provide default full-archive access.
	if len(j.Config.Bindings) == 0 {
		return []model.DiagnosisBinding{{
			Component: "General",
			AgentID:   issue.AgentID,
			FileAccess: &model.ComponentFileAccess{
				Mode:    "custom",
				Include: []string{"**"},
			},
		}}
	}
	// If there are bindings for other squad members, inherit the union of the squad's authorized bindings.
	var squadBindings []model.DiagnosisBinding
	for _, binding := range j.Config.Bindings {
		if containsString(j.Squad.MemberIDs, binding.AgentID) {
			squadBindings = append(squadBindings, binding)
		}
	}
	if len(squadBindings) > 0 {
		return squadBindings
	}
	// If no squad members have bindings in j.Config.Bindings, fallback to general full-archive access.
	return []model.DiagnosisBinding{{
		Component: "General",
		AgentID:   issue.AgentID,
		FileAccess: &model.ComponentFileAccess{
			Mode:    "custom",
			Include: []string{"**"},
		},
	}}
}

func IsSquadArchiveTool(name string) bool {
	switch name {
	case "list_directory", "find_files", "plan_log_analysis", "request_log_materialization", "list_local_inputs", "read_local_log_context", "run_log_analysis", "export_match_results", "register_local_evidence", "submit_analysis_artifact", "read_log_context", "search_logs", "find_evidence", "read_evidence", "list_component_logs", "search_diagnostic_knowledge":
		return true
	}
	return false
}

func SquadTaskToolCatalog(j *model.DiagnosisJob, issue *model.DiagnosisIssue) []ToolDefinition {
	var tools []ToolDefinition
	isDirect := j != nil && j.IsDirectSquad()
	for _, tool := range SquadToolCatalog() {
		if isDirect && (tool.Name == "list_squad_members" || tool.Name == "read_squad_report_group") {
			continue
		}
		tools = append(tools, tool)
	}
	if len(SquadArchiveBindings(j, issue)) == 0 {
		return tools
	}
	for _, tool := range ToolCatalog() {
		if IsSquadArchiveTool(tool.Name) {
			tools = append(tools, tool)
		}
	}
	return tools
}

func configureSquadLogInputs(j *model.DiagnosisJob, issue *model.DiagnosisIssue, t *Task) {
	if j.ArchiveID == "" || issue == nil {
		return
	}
	winStart := issue.WindowStart
	winEnd := issue.WindowEnd
	if winStart == "" && winEnd == "" {
		winStart = j.WindowStart
		winEnd = j.WindowEnd
	}
	t.ArchiveID, t.WindowStart, t.WindowEnd = j.ArchiveID, winStart, winEnd

	isLeader := issue.Kind == "squad_leader" && j.Squad != nil && issue.AgentID == j.Squad.LeaderAgentID

	// 1. 查找客户为当前 Agent 显式配置的关联日志绑定 (优先精准匹配当前 AgentID)
	var explicitBindings []model.DiagnosisBinding
	for _, b := range j.Config.Bindings {
		if b.AgentID == issue.AgentID {
			explicitBindings = append(explicitBindings, b)
		}
	}

	var targetBindings []model.DiagnosisBinding
	if len(explicitBindings) > 0 {
		// 客户显式配置了关联日志：严格且仅预下载客户配置的关联日志
		targetBindings = explicitBindings
	} else if !isLeader {
		// 队员未配置专属 AgentID 规则时，若任务指定了具体的组件 Component，则继承该组件的关联规则
		if issue.Component != "" {
			parts := strings.Split(issue.Component, ",")
			for _, part := range parts {
				compName := strings.TrimSpace(part)
				if compName == "" {
					continue
				}
				for _, b := range j.Config.Bindings {
					if b.Component == compName {
						targetBindings = append(targetBindings, b)
					}
				}
			}
		}
		// 若仍未精准匹配到任何专属规则，但任务关联了归档：队员作为实际日志分析者，继承小队已授权绑定的范围或全归档
		if len(targetBindings) == 0 && j.Squad != nil {
			for _, b := range j.Config.Bindings {
				if containsString(j.Squad.MemberIDs, b.AgentID) {
					targetBindings = append(targetBindings, b)
				}
			}
			if len(targetBindings) == 0 && len(j.Config.Bindings) == 0 {
				targetBindings = []model.DiagnosisBinding{{
					Component: "General",
					AgentID:   issue.AgentID,
					FileAccess: &model.ComponentFileAccess{
						Mode:    "custom",
						Include: []string{"**"},
					},
				}}
			}
		}
	}
	// 注意：若队长未显式配置专属关联日志，队长作为任务编排者，绝不兜底预下载全队所有日志或全包 "**"

	seenFiles := map[string]bool{}
	var mergedIncludes []string
	var mergedExcludes []string
	var components []string
	hasCustom := false
	hasLegacy := false

	for _, binding := range targetBindings {
		if binding.Component != "" && !containsString(components, binding.Component) {
			components = append(components, binding.Component)
		}
		if binding.FileAccess == nil {
			hasLegacy = true
			continue
		}
		if binding.FileAccess.Mode == "legacy" {
			hasLegacy = true
			continue
		}
		hasCustom = true
		for _, pattern := range binding.FileAccess.Include {
			// 队长即使在自定义规则中，也过滤掉直接匹配整个归档的全局 "**"，防范意外全量拉取
			if pattern == "**" && isLeader {
				continue
			}
			if !seenFiles[pattern] {
				t.ConfiguredFiles = append(t.ConfiguredFiles, pattern)
				mergedIncludes = append(mergedIncludes, pattern)
				seenFiles[pattern] = true
			}
		}
		for _, exc := range binding.FileAccess.Exclude {
			if !containsString(mergedExcludes, exc) {
				mergedExcludes = append(mergedExcludes, exc)
			}
		}
	}

	// 保证 t.Issue.Component 具备准确的组件元信息，避免客户端因 Component 为空误报协同编排跳过下载
	if t.Issue.Component == "" && len(components) > 0 {
		t.Issue.Component = strings.Join(components, ", ")
	}

	// 构造聚合后的 FileAccess
	if hasCustom || len(mergedIncludes) > 0 {
		t.FileAccess = &model.ComponentFileAccess{
			Mode:    "custom",
			Include: mergedIncludes,
			Exclude: mergedExcludes,
		}
	} else if hasLegacy && len(targetBindings) > 0 {
		t.FileAccess = &model.ComponentFileAccess{
			Mode: "legacy",
		}
	}
}
