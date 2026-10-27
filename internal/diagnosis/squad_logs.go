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
	return result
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
	if j.ArchiveID == "" {
		return
	}
	t.ArchiveID, t.WindowStart, t.WindowEnd = j.ArchiveID, j.WindowStart, j.WindowEnd
	bindings := SquadArchiveBindings(j, issue)
	seen := map[string]bool{}
	for _, binding := range bindings {
		patterns := []string{"**"} // legacy scopes are still filtered authoritatively by the server
		if binding.FileAccess != nil && binding.FileAccess.Mode != "legacy" {
			patterns = binding.FileAccess.Include
		}
		for _, pattern := range patterns {
			if !seen[pattern] {
				t.ConfiguredFiles = append(t.ConfiguredFiles, pattern)
				seen[pattern] = true
			}
		}
	}
	if len(bindings) == 1 {
		t.Issue.Component = bindings[0].Component
		if source := bindings[0].FileAccess; source != nil {
			copy := *source
			copy.Include = append([]string(nil), source.Include...)
			copy.Exclude = append([]string(nil), source.Exclude...)
			t.FileAccess = &copy
		}
	}
}
