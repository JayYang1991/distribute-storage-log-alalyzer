package manager

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type serverArchiveInvestigator struct{ srv *Server }

func (g *serverArchiveInvestigator) actor(ctx context.Context, username string) (*model.User, error) {
	user, err := g.srv.store.GetUserByUsername(username)
	if err != nil || user == nil {
		return nil, errors.New("unknown investigation user")
	}
	if actor := ai.InvestigationActor(ctx); actor != nil {
		if actor.Username != username {
			return nil, errors.New("investigation actor mismatch")
		}
		if actor.IsAPIToken || actor.Role == model.RoleToken {
			copy := *user
			copy.Role = model.RoleToken
			copy.IsAPIToken = true
			copy.TokenPermissions = nil
			copy.Permissions = nil
			for _, permission := range []string{model.PermArchiveView, model.PermDiffView} {
				if user.HasPermission(permission) && actor.HasPermission(permission) {
					copy.TokenPermissions = append(copy.TokenPermissions, permission)
				}
			}
			user = &copy
		}
	}
	return user, nil
}

func (g *serverArchiveInvestigator) scope(ctx context.Context, username, id, file string) (*model.User, *model.LogArchive, []*model.LogFileItem, []string, error) {
	u, err := g.actor(ctx, username)
	if err != nil || u == nil || u.Role == "guest" || !u.HasPermission(model.PermArchiveView) || !g.srv.canUserAccessArchive(u, id) {
		return nil, nil, nil, nil, errors.New("archive investigation permission denied")
	}
	a, err := g.srv.store.GetArchive(id)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if a.Status != "ready" {
		return nil, nil, nil, nil, errors.New("archive is not ready")
	}
	files, err := (&serverArchiveCatalog{srv: g.srv}).ListArchiveFiles(ctx, u, id)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	allowed := []string{}
	remote := a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary"
	for _, f := range files {
		if f == nil || f.IsDirectory || !diagnosis.IsBaseSecurityAllowed(f.RelativePath) || file != "" && f.RelativePath != file {
			continue
		}
		if !remote {
			base, e := filepath.EvalSymlinks(a.ExtractPath)
			if e != nil {
				return nil, nil, nil, nil, e
			}
			full, e := filepath.EvalSymlinks(filepath.Join(base, f.RelativePath))
			if e != nil || !model.IsSafeSubpath(base, full) {
				continue
			}
		}
		allowed = append(allowed, f.RelativePath)
	}
	if file != "" && len(allowed) == 0 {
		return nil, nil, nil, nil, errors.New("file outside authorized archive scope")
	}
	sort.Strings(allowed)
	return u, a, files, allowed, nil
}

func archiveChatCatalog(u *model.User, a *model.LogArchive) []diagnosis.ToolDefinition {
	out := []diagnosis.ToolDefinition{}
	remote := a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary"
	for _, tool := range diagnosis.ArchiveToolCatalog() {
		if strings.HasPrefix(tool.Name, "compare_") && !u.HasPermission(model.PermDiffView) {
			continue
		}
		// Structured parsers require local inputs; do not open a Worker path on Manager.
		if remote && isStructuredArchiveTool(tool.Name) && tool.Name != "search_diagnostic_knowledge" {
			continue
		}
		out = append(out, tool)
	}
	return out
}

func (g *serverArchiveInvestigator) Catalog(ctx context.Context, username, id, file string) ([]diagnosis.ToolDefinition, error) {
	u, err := g.actor(ctx, username)
	if err != nil || u == nil || u.Role == "guest" || !u.HasPermission(model.PermArchiveView) || !g.srv.canUserAccessArchive(u, id) {
		return nil, errors.New("archive investigation permission denied")
	}
	a, err := g.srv.store.GetArchive(id)
	if err != nil {
		return nil, err
	}
	if a.Status != "ready" {
		return nil, errors.New("archive is not ready")
	}
	// Catalog discovery is metadata-only; fetch exact files lazily on execution.
	if file != "" && !diagnosis.IsBaseSecurityAllowed(file) {
		return nil, errors.New("invalid file scope")
	}
	return archiveChatCatalog(u, a), nil
}

func (g *serverArchiveInvestigator) Execute(ctx context.Context, username, id, file string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	u, a, files, allowed, err := g.scope(ctx, username, id, file)
	if err != nil {
		return nil, err
	}
	catalog := archiveChatCatalog(u, a)
	if diagnosis.FindTool(catalog, req.Name) == nil {
		return nil, errors.New("tool unavailable for this scope or runtime")
	}
	// Direct callers receive the same strict schema validation as model transports.
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var checked diagnosis.ToolRequest
	if err = json.Unmarshal(raw, &checked); err != nil {
		return nil, err
	}
	for _, candidate := range []string{req.File, req.FileB} {
		if candidate == "" {
			continue
		}
		found := false
		for _, path := range allowed {
			if candidate == path {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("file outside authorized scope")
		}
	}
	if req.Name == "list_tools" {
		if req.Query != "" {
			tool := diagnosis.FindTool(catalog, req.Query)
			if tool == nil {
				return nil, errors.New("unknown or unavailable tool")
			}
			return json.Marshal(tool)
		}
		return json.Marshal(catalog)
	}
	if req.Name == "list_directory" || req.Name == "find_files" {
		return diagnosisFileCatalog(req, allowed, files)
	}
	// A scope carrier only: chat does not create hidden Jobs, leases or evidence records.
	j := &model.DiagnosisJob{ArchiveID: id, Config: model.DiagnosisConfig{Bindings: []model.DiagnosisBinding{{Component: "chat", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"**"}}}}}}
	i := &model.DiagnosisIssue{ID: "chat", Component: "chat"}
	if isStructuredArchiveTool(req.Name) {
		return g.srv.structuredArchiveTool(ctx, j, i, a, allowed, req, "")
	}
	selected := allowed
	if req.File != "" {
		selected = []string{req.File}
	}
	if len(selected) == 0 {
		return nil, errors.New("no authorized files; cannot infer health")
	}
	result, err := g.srv.archiveEvidenceTool(ctx, j, i, u, a, req, selected, allowed, files)
	if err != nil {
		return nil, err
	}
	for n := range result.Samples {
		ev := &result.Samples[n]
		// Reproducible chat anchors; Job evidence has separate persistence and identity.
		ev.ID = fmt.Sprintf("chat-%s-%s-%d-%d-%s", id, ev.File, ev.LineStart, ev.LineEnd, ev.SHA256)
	}
	if req.Name == "compare_files" {
		ids := []string{}
		for _, ev := range result.Samples {
			ids = append(ids, ev.ID)
		}
		result.Details["evidence_ids"] = ids
	}
	return json.Marshal(map[string]any{"evidence": result.Samples, "stats": result.Stats, "details": result.Details, "coverage": result.Coverage, "evidence_persistence": "chat response anchors; not registered diagnosis Job evidence"})
}
