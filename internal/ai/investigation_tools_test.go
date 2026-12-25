package ai

import (
	"context"
	tools "dist-log-analyzer/internal/diagnostictools"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type investigationFixture struct {
	calls               int
	user, archive, file string
	req                 tools.ToolRequest
	fail                bool
}

func (f *investigationFixture) Catalog(context.Context, string, string, string) ([]tools.ToolDefinition, error) {
	if f.fail {
		return nil, errors.New("denied")
	}
	return tools.ArchiveToolCatalog(), nil
}
func (f *investigationFixture) Execute(_ context.Context, user, archive, file string, req tools.ToolRequest) (json.RawMessage, error) {
	f.calls++
	f.user, f.archive, f.file, f.req = user, archive, file, req
	return json.RawMessage(`{"evidence":[{"id":"anchor","file":"app.log","line_start":1,"line_end":1,"content":"timeout","verified":true}]}`), nil
}

func TestInvestigationSharedSchemaAliasesAndScope(t *testing.T) {
	f := &investigationFixture{}
	svc := &Service{}
	svc.SetArchiveInvestigator(f)
	ctx := svc.investigationContext(context.Background(), "alice", "archive", "app.log")
	if prompt := renderSREToolsPrompt(ctx, true); !strings.Contains(prompt, "query_event_timeline") || strings.Contains(prompt, "post_blackboard_event") {
		t.Fatal("wrong catalog", prompt)
	}
	for _, call := range []struct{ name, input string }{
		{"global_search", `{"query":"timeout","limit":2}`},
		{"read_log_window", `{"file_path":"app.log","start_line":1,"end_line":4}`},
		{"search_archive_logs", `{"keyword":"timeout"}`},
	} {
		out, handled := executeInvestigation(ctx, call.name, call.input)
		if !handled || strings.Contains(out, "Observation Error") {
			t.Fatal(out)
		}
		if f.user != "alice" || f.archive != "archive" || f.file != "app.log" {
			t.Fatal("lost actor/file scope")
		}
	}
	before := f.calls
	for _, input := range []string{`{"keyword":"timeout"}`, `{"name":"read_log_context","query":"timeout"}`, `null`, `{"query":"x","file_b":"other"}`} {
		out, _ := executeInvestigation(ctx, "global_search", input)
		if !strings.Contains(out, "Observation Error") {
			t.Fatal("ignored bad arguments", input)
		}
	}
	if before != f.calls {
		t.Fatal("invalid input reached backend")
	}
	out := ExecuteSRETool(ctx, "/untrusted/local/path", nil, "read_log_window", `{"file_path":"app.log","start_line":1,"end_line":1}`)
	result := investigationResult(out)
	if len(result.Evidence) != 1 || result.Evidence[0].EvidenceID != "anchor" {
		t.Fatal("shared evidence missing from UI bridge", out)
	}
}

func TestInvestigationFailsClosedAndBoundsCalls(t *testing.T) {
	f := &investigationFixture{fail: true}
	svc := &Service{}
	svc.SetArchiveInvestigator(f)
	ctx := svc.investigationContext(context.Background(), "alice", "archive", "app.log")
	out := ExecuteSRETool(ctx, t.TempDir(), nil, "read_log_window", `{"file_path":"app.log","start_line":1,"end_line":1}`)
	if !strings.Contains(out, "unavailable") || f.calls != 0 {
		t.Fatal("discovery failure fell back to local files")
	}
	f.fail = false
	ctx = svc.investigationContext(context.Background(), "alice", "archive", "")
	for n := 0; n < 31; n++ {
		out, _ = executeInvestigation(ctx, "global_search", `{"query":"timeout"}`)
	}
	if f.calls != 30 || !strings.Contains(out, "budget exhausted") {
		t.Fatal("unbounded tools", f.calls, out)
	}
}
