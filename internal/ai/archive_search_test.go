package ai

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

type archiveSearchFunc func(context.Context, *model.User, string, model.SearchQuery) (*model.SearchResponse, error)

func (f archiveSearchFunc) SearchArchive(ctx context.Context, user *model.User, id string, q model.SearchQuery) (*model.SearchResponse, error) {
	return f(ctx, user, id, q)
}

func TestArchiveSearchToolRoutedQueryAndEvidence(t *testing.T) {
	user := &model.User{Username: "alice", Role: model.RoleUser}
	var got model.SearchQuery
	env := &ToolEnvironment{ArchiveID: "remote-archive", CurrentUser: user,
		SearchService: archiveSearchFunc(func(ctx context.Context, actualUser *model.User, id string, q model.SearchQuery) (*model.SearchResponse, error) {
			if actualUser != user || id != "remote-archive" {
				t.Fatal("lost authenticated archive scope")
			}
			got = q
			return &model.SearchResponse{TotalHits: 42, Hits: []model.SearchHit{{FilePath: "node/service.log", LineNumber: 17, Content: "[ERR] disk failure", Level: "ERROR"}}}, nil
		}),
	}
	result := NewDefaultToolRegistry().Execute(context.Background(), env, "search_archive_logs", `{"terms":["disk","failure"],"operator":"OR","file_paths":["node/"],"level":"ERROR","case_sensitive":true,"max_results":1000}`)
	if result.Status != "success" || !strings.Contains(result.RawText, "node/service.log#L17") || len(result.Evidence) != 1 {
		t.Fatalf("search result lost verified evidence: %+v", result)
	}
	if got.ArchiveID != env.ArchiveID || got.Page != 1 || got.PageSize != 20 || got.Limit != 20 || got.NormalizedOperator() != "OR" || !got.CaseSensitive || got.Level != "ERROR" || len(got.Terms) != 2 || len(got.FilePaths) != 1 {
		t.Fatalf("routed query changed filters or lost bounds: %+v", got)
	}
	if evidence := result.Evidence[0]; evidence.LineStart != 17 || evidence.LineEnd != 17 || evidence.RawText[0] != "[ERR] disk failure" || evidence.Confidence != "verified_fact" {
		t.Fatalf("incorrect evidence: %+v", evidence)
	}
	// Do not call storage for an empty search, and do not hide storage errors as missing paths or empty results.
	env.SearchService = archiveSearchFunc(func(context.Context, *model.User, string, model.SearchQuery) (*model.SearchResponse, error) {
		return nil, fmt.Errorf("Worker unavailable")
	})
	failed := NewDefaultToolRegistry().Execute(context.Background(), env, "search_archive_logs", `{"keyword":"err"}`)
	if failed.Status != "failed" || !strings.Contains(failed.RawText, "Worker unavailable") {
		t.Fatalf("lost Worker failure: %+v", failed)
	}
	empty := NewDefaultToolRegistry().Execute(context.Background(), env, "search_archive_logs", `{}`)
	if empty.Status != "failed" || strings.Contains(empty.RawText, "Worker unavailable") {
		t.Fatalf("empty query reached storage: %+v", empty)
	}
}
