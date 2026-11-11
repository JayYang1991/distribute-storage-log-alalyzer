package diagnosis

import "dist-log-analyzer/internal/model"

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
	case "list_directory", "find_files", "plan_log_analysis", "request_log_materialization", "list_local_inputs", "read_local_log_context", "run_log_analysis", "export_match_results", "register_local_evidence", "submit_analysis_artifact", "read_log_context", "search_logs", "find_evidence", "read_evidence", "list_component_logs":
		return true
	}
	return false
}

func SquadTaskToolCatalog(j *model.DiagnosisJob, issue *model.DiagnosisIssue) []ToolDefinition {
	tools := SquadToolCatalog()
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
			for _, b := range j.Config.Bindings {
				if b.Component == issue.Component {
					targetBindings = append(targetBindings, b)
				}
			}
		}
	}
	// 注意：若队长未显式配置专属关联日志，队长作为任务编排者，绝不兜底预下载全队所有日志或全包 "**"

	seen := map[string]bool{}
	for _, binding := range targetBindings {
		if binding.FileAccess == nil || binding.FileAccess.Mode == "legacy" {
			continue
		}
		for _, pattern := range binding.FileAccess.Include {
			// 队长即使在自定义规则中，也过滤掉直接匹配整个归档的全局 "**"，防范意外全量拉取
			if pattern == "**" && isLeader {
				continue
			}
			if !seen[pattern] {
				t.ConfiguredFiles = append(t.ConfiguredFiles, pattern)
				seen[pattern] = true
			}
		}
	}

	if len(targetBindings) == 1 {
		t.Issue.Component = targetBindings[0].Component
		if source := targetBindings[0].FileAccess; source != nil {
			copy := *source
			copy.Include = append([]string(nil), source.Include...)
			copy.Exclude = append([]string(nil), source.Exclude...)
			t.FileAccess = &copy
		}
	}
}
