package diagnosis

// compactInitialHistory only removes material available through platform tools.
// Authorization, current issue, guidance, acceptance and role/skill instructions survive.
func compactInitialHistory(t Task) Task {
	t.Reports = append([]IssueReport{}, t.Reports...)
	for n := range t.Reports {
		if t.Reports[n].Result != nil {
			copy := *t.Reports[n].Result
			copy.Report = ""
			copy.MemoryRecords = nil
			copy.Memory = ""
			t.Reports[n].Result = &copy
		}
	}
	if t.Squad != nil {
		sc := *t.Squad
		sc.Tasks = append([]SquadTaskView{}, sc.Tasks...)
		for n := range sc.Tasks {
			v := &sc.Tasks[n]
			if v.ID == t.Issue.ID {
				continue
			}
			v.Report = ""
			v.Instructions = ""
			v.Memory = ""
			v.MemoryTruncated = v.MemoryOriginalBytes > 0
			v.Summary = boundedText(v.Summary, 200)
			v.Truncated = true
		}
		t.Squad = &sc
	}
	if len(t.Tools) > 0 {
		compactedTools := make([]ToolDefinition, len(t.Tools))
		for n, tool := range t.Tools {
			copyTool := tool
			copyTool.Description = ""
			if len(copyTool.Parameters) > 0 {
				params := make(map[string]string, len(copyTool.Parameters))
				for k := range copyTool.Parameters {
					params[k] = ""
				}
				copyTool.Parameters = params
			}
			compactedTools[n] = copyTool
		}
		t.Tools = compactedTools
	}
	return t
}
