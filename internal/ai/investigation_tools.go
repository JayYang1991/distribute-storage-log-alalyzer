package ai

import (
	"context"
	diagnosis "dist-log-analyzer/internal/diagnostictools"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
)

// ArchiveInvestigator executes the same read-only contracts as diagnosis Jobs.
// The Manager rechecks the actor and archive/file scope on every invocation.
type ArchiveInvestigator interface {
	Catalog(context.Context, string, string, string) ([]diagnosis.ToolDefinition, error)
	Execute(context.Context, string, string, string, diagnosis.ToolRequest) (json.RawMessage, error)
}

type investigationActorKey struct{}

// WithInvestigationActor preserves restricted API-token permissions across async runs.
func WithInvestigationActor(ctx context.Context, actor *model.User) context.Context {
	if actor == nil {
		return ctx
	}
	copy := *actor
	copy.Permissions = append([]string{}, actor.Permissions...)
	copy.TokenPermissions = append([]string{}, actor.TokenPermissions...)
	return context.WithValue(ctx, investigationActorKey{}, &copy)
}
func InvestigationActor(ctx context.Context) *model.User {
	actor, _ := ctx.Value(investigationActorKey{}).(*model.User)
	return actor
}

type investigationKey struct{}
type investigationSession struct {
	backend                 ArchiveInvestigator
	username, archive, file string
	catalog                 []diagnosis.ToolDefinition
	calls                   atomic.Int32
}

func (s *Service) SetArchiveInvestigator(backend ArchiveInvestigator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.investigator = backend
}

func (s *Service) investigationContext(ctx context.Context, username, archive, file string) context.Context {
	s.mu.RLock()
	backend := s.investigator
	s.mu.RUnlock()
	if backend == nil || username == "" || archive == "" {
		return ctx
	}
	session := &investigationSession{backend: backend, username: username, archive: archive, file: file}
	catalog, err := backend.Catalog(ctx, username, archive, file)
	if err == nil {
		session.catalog = catalog
	}
	// Retain the session on failure: never fall back to less restricted file I/O.
	return context.WithValue(ctx, investigationKey{}, session)
}

func investigationPrompt(ctx context.Context) string {
	session, _ := ctx.Value(investigationKey{}).(*investigationSession)
	if session == nil {
		return ""
	}
	raw, _ := json.Marshal(diagnosis.CompactToolCatalog(session.catalog))
	return "\nShared diagnostic tools (authoritative for this entry point): " + string(raw) +
		"\nUse Thought: ...\nAction: <tool name>\nAction Input: <JSON object with the listed parameters, omit name>. list_tools expands help. All paths are archive-relative. Scope is enforced by the Manager. No Job blackboard, native shell or collaboration tools are granted. Search is bounded; absent hits do not establish health.\n"
}

func renderSREToolsPrompt(ctx context.Context, enabled bool) string {
	if enabled {
		if prompt := investigationPrompt(ctx); prompt != "" {
			return prompt
		}
	}
	return RenderSREToolsPrompt(enabled)
}

func executeInvestigation(ctx context.Context, name, input string) (string, bool) {
	session, _ := ctx.Value(investigationKey{}).(*investigationSession)
	if session == nil {
		return "", false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	// Stateless legacy aliases retain compatibility while sharing canonical validation.
	switch name {
	case "read_log_window", "readlogwindow":
		var args struct {
			File  string `json:"file_path"`
			Start int    `json:"start_line"`
			End   int    `json:"end_line"`
		}
		if err := json.Unmarshal([]byte(input), &args); err != nil {
			return fmt.Sprint("[Observation Error: ", err, "]"), true
		}
		if args.End < args.Start || args.End-args.Start >= 100 {
			return "[Observation Error: read window must contain 1..100 lines]", true
		}
		raw, _ := json.Marshal(map[string]any{"file": args.File, "start_line": args.Start, "line_count": args.End - args.Start + 1})
		input = string(raw)
		name = "read_log_context"
	}
	switch name {
	case "search_archive_logs", "searcharchivelogs":
		var legacy struct {
			Keyword  string   `json:"keyword"`
			Terms    []string `json:"terms"`
			Operator string   `json:"operator"`
			Level    string   `json:"level"`
			File     string   `json:"file_path"`
			Files    []string `json:"file_paths"`
			Regex    bool     `json:"is_regex"`
			Case     bool     `json:"case_sensitive"`
			Limit    int      `json:"max_results"`
			Start    string   `json:"start_time"`
			End      string   `json:"end_time"`
		}
		decoder := json.NewDecoder(strings.NewReader(input))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&legacy); err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err), true
		}
		if len(legacy.Files) > 0 {
			return "[Observation Error: use canonical global_search with one exact file or no file; file_paths is unsupported]", true
		}
		if legacy.Limit > 20 {
			legacy.Limit = 20
		}
		raw, _ := json.Marshal(map[string]any{"query": legacy.Keyword, "terms": legacy.Terms, "operator": legacy.Operator, "level": legacy.Level, "file": legacy.File, "is_regex": legacy.Regex, "case_sensitive": legacy.Case, "limit": legacy.Limit, "start_time": legacy.Start, "end_time": legacy.End})
		input = string(raw)
		name = "global_search"
	}
	definition := diagnosis.FindTool(session.catalog, name)
	if definition == nil {
		return "[Observation Error: tool unavailable in this entry point; use list_tools]", true
	}
	if session.calls.Add(1) > 30 {
		return "[Observation Error: investigation tool budget exhausted; summarize known facts and unknowns]", true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(input), &fields); err != nil || fields == nil {
		return "[Observation Error: parameters must be a JSON object]", true
	}
	if _, exists := fields["name"]; exists {
		return "[Observation Error: name belongs in Action, not parameters]", true
	}
	fields["name"], _ = json.Marshal(name)
	raw, _ := json.Marshal(fields)
	var req diagnosis.ToolRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return fmt.Sprintf("[Observation Error: %v; use list_tools for exact parameters]", err), true
	}
	result, err := session.backend.Execute(ctx, session.username, session.archive, session.file, req)
	if err != nil {
		return fmt.Sprintf("[Observation Error: %v]", err), true
	}
	return string(result), true
}

func investigationResult(observation string) *model.ToolResult {
	result := &model.ToolResult{Status: "success", RawText: observation}
	if strings.HasPrefix(observation, "[Observation Error:") {
		result.Status = "failed"
		return result
	}
	var payload struct {
		Evidence []model.DiagnosisEvidence `json:"evidence"`
	}
	if json.Unmarshal([]byte(observation), &payload) == nil {
		for _, ev := range payload.Evidence {
			result.Evidence = append(result.Evidence, model.CopilotEvidenceItem{EvidenceID: ev.ID, FilePath: ev.File, LineStart: ev.LineStart, LineEnd: ev.LineEnd, RawText: strings.Split(ev.Content, "\n"), Confidence: "verified_fact"})
		}
	}
	return result
}
