package manager

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestSharedArchiveInvestigationMatchesJob(t *testing.T) {
	s, task, _ := diagnosisFileFixture(t)
	gateway := &serverArchiveInvestigator{srv: s}
	ctx := context.Background()
	before, _ := s.store.ListDiagnoses()
	catalog, err := gateway.Catalog(ctx, "admin", "archive", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog {
		canonical := diagnosis.FindTool(diagnosis.ToolCatalog(), tool.Name)
		if canonical == nil || !reflect.DeepEqual(tool.Parameters, canonical.Parameters) {
			t.Fatalf("divergent contract: %s", tool.Name)
		}
	}
	if diagnosis.FindTool(catalog, "post_blackboard_event") != nil || diagnosis.FindTool(catalog, "request_log_materialization") != nil {
		t.Fatal("chat advertised Job/native-only tools")
	}
	req := diagnosis.ToolRequest{Name: "global_search", Query: "disk", Limit: 1}
	job := diagnosisCall(t, s, task, req)
	raw, err := gateway.Execute(ctx, "admin", "archive", "", req)
	if err != nil {
		t.Fatal(err)
	}
	var chat map[string]any
	if err = json.Unmarshal(raw, &chat); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"total_hits", "has_more", "next_page", "scope_file_count"} {
		if !reflect.DeepEqual(job["details"].(map[string]any)[key], chat["details"].(map[string]any)[key]) {
			t.Fatalf("search semantics differ for %s", key)
		}
	}
	// Single-file global search cannot expose sibling file names or content.
	raw, err = gateway.Execute(ctx, "admin", "archive", "node-a/storage.log", diagnosis.ToolRequest{Name: "list_directory", Recursive: true})
	if err != nil || strings.Contains(string(raw), "node-b") || strings.Contains(string(raw), "app.conf") {
		t.Fatalf("file scope leak: %s %v", raw, err)
	}
	for _, req := range []diagnosis.ToolRequest{
		{Name: "read_log_context", File: "node-b/storage.log", StartLine: 1},
		{Name: "compare_files", File: "node-a/storage.log", FileB: "node-b/storage.log"},
		{Name: "read_log_context", File: "../secret", StartLine: 1},
		{Name: "post_blackboard_event"},
	} {
		if _, err = gateway.Execute(ctx, "admin", "archive", "node-a/storage.log", req); err == nil {
			t.Fatalf("scope escape accepted: %+v", req)
		}
	}
	if _, err = gateway.Execute(ctx, "missing-user", "archive", "", diagnosis.ToolRequest{Name: "find_files"}); err == nil {
		t.Fatal("unverified actor accepted")
	}
	after, _ := s.store.ListDiagnoses()
	if len(after) != len(before) {
		t.Fatal("chat created hidden Jobs")
	}
}

func TestSharedArchiveInvestigationPermissionsAndStructuredTools(t *testing.T) {
	s, _, _ := diagnosisFileFixture(t)
	gateway := &serverArchiveInvestigator{srv: s}
	ctx := context.Background()
	if err := s.store.SaveUser(&model.User{Username: "reader", Role: "user", Status: "active", Permissions: []string{model.PermArchiveView}}); err != nil {
		t.Fatal(err)
	}
	a, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	a.Username = "reader"
	a.UserID = ""
	if err = s.store.SaveArchive(a); err != nil {
		t.Fatal(err)
	}
	catalog, err := gateway.Catalog(ctx, "reader", "archive", "")
	if err != nil {
		t.Fatal(err)
	}
	if diagnosis.FindTool(catalog, "compare_files") != nil {
		t.Fatal("diff exposed without permission")
	}
	if _, err = gateway.Execute(ctx, "reader", "archive", "", diagnosis.ToolRequest{Name: "compare_files"}); err == nil {
		t.Fatal("diff execution bypassed permission")
	}
	raw, err := gateway.Execute(ctx, "reader", "archive", "node-a/storage.log", diagnosis.ToolRequest{Name: "query_event_timeline", Level: "ERROR"})
	if err != nil || !strings.Contains(string(raw), "clock_sync_status") || strings.Contains(string(raw), "node-b") {
		t.Fatalf("structured scope/result: %s %v", raw, err)
	}
	// Revoking access after catalog discovery must take effect on execution.
	reader, err := s.store.GetUserByUsername("reader")
	if err != nil {
		t.Fatal(err)
	}
	reader.Status = "disabled"
	if err = s.store.SaveUser(reader); err != nil {
		t.Fatal(err)
	}
	if _, err = gateway.Execute(ctx, "reader", "archive", "", diagnosis.ToolRequest{Name: "find_files"}); err == nil {
		t.Fatal("revoked access remained usable")
	}
}

func TestSharedInvestigationPreservesRestrictedToken(t *testing.T) {
	s, _, _ := diagnosisFileFixture(t)
	gateway := &serverArchiveInvestigator{srv: s}
	actor := &model.User{Username: "admin", Role: model.RoleToken, IsAPIToken: true, Status: "active", TokenPermissions: []string{model.PermArchiveView}}
	ctx := ai.WithInvestigationActor(context.Background(), actor)
	catalog, err := gateway.Catalog(ctx, "admin", "archive", "")
	if err != nil {
		t.Fatal(err)
	}
	if diagnosis.FindTool(catalog, "compare_files") != nil {
		t.Fatal("admin username escalated token permissions")
	}
	if _, err = gateway.Execute(ctx, "admin", "archive", "", diagnosis.ToolRequest{Name: "compare_files"}); err == nil {
		t.Fatal("token bypassed diff permission")
	}
	actor.TokenPermissions = nil
	denied := ai.WithInvestigationActor(context.Background(), actor)
	if _, err = gateway.Catalog(denied, "admin", "archive", ""); err == nil {
		t.Fatal("token without archive permission was accepted")
	}
	// The original context owns a permission snapshot.
	if _, err = gateway.Catalog(ctx, "admin", "archive", ""); err != nil {
		t.Fatal("caller mutation changed in-flight permissions", err)
	}
}
