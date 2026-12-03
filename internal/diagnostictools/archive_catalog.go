package diagnostictools

// ArchiveToolCatalog is the stateless, read-only subset shared by chat and Job
// entry points. Evidence persistence and collaboration remain owned by a Job.
func ArchiveToolCatalog() []ToolDefinition {
	var out []ToolDefinition
	for _, tool := range ToolCatalog() {
		switch tool.Name {
		case "list_tools", "get_archive_version", "list_directory", "find_files", "search_logs", "global_search", "read_log_context", "get_log_statistics", "compare_files", "compare_time_ranges", "compare_scopes", "list_metrics", "query_metrics", "resolve_entity", "query_event_timeline", "trace_request", "search_diagnostic_knowledge":
			out = append(out, tool)
		}
	}
	return out
}
