package manager

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const (
	maxSkillAPIRequestBytes = 2 << 20 // 2 MiB
	maxSkillZipBytes        = 2 << 20 // 2 MiB
)

var (
	// skillURLAllowPrivateForTest lets unit tests use httptest.Server on loopback without relaxing production SSRF guards.
	skillURLAllowPrivateForTest = false
	skillSlugSanitizer          = regexp.MustCompile(`[^a-z0-9-]+`)
)

func (s *Server) diagnosisSkillTool(j *model.DiagnosisJob, issue *model.DiagnosisIssue, req diagnosis.ToolRequest) (json.RawMessage, error) {
	if j == nil {
		return nil, errors.New("job context unavailable")
	}
	var agent model.DiagnosisAgent
	if issue != nil {
		agent = diagnosis.Agent(j, issue.AgentID)
	}
	allowed := diagnosis.ResolveTaskSkills(j, issue, agent)
	var target *model.DiagnosisSkill
	for idx := range allowed {
		if allowed[idx].ID == req.SkillID {
			target = &allowed[idx]
			break
		}
	}
	if strings.TrimSpace(req.SkillID) == "" {
		return nil, errors.New("skill_id is required")
	}
	if target == nil {
		return nil, fmt.Errorf("skill %q is not assigned or unavailable for this task", req.SkillID)
	}
	switch req.Name {
	case "read_skill":
		fileNames := make([]string, 0, len(target.Files))
		for name := range target.Files {
			fileNames = append(fileNames, name)
		}
		sort.Strings(fileNames)
		_ = s.store.RecordSkillTelemetry(target.ID, 0, 1, 0, 0)
		return json.Marshal(map[string]interface{}{
			"id":             target.ID,
			"name":           target.Name,
			"description":    target.Description,
			"version":        target.Version,
			"content_sha256": target.ContentSHA256,
			"content":        target.Content,
			"files":          fileNames,
			"tags":           target.Tags,
			"components":     target.Components,
			"requires_bins":  target.RequiresBins,
		})
	case "read_skill_file":
		relPath := strings.TrimSpace(strings.ReplaceAll(req.Path, "\\", "/"))
		if relPath == "" {
			return nil, errors.New("path is required")
		}
		if strings.EqualFold(relPath, "SKILL.md") {
			_ = s.store.RecordSkillTelemetry(target.ID, 0, 1, 0, 0)
			return json.Marshal(map[string]interface{}{
				"skill_id": target.ID,
				"path":     "SKILL.md",
				"content":  target.Content,
				"bytes":    len(target.Content),
			})
		}
		content, ok := target.Files[relPath]
		if !ok {
			for k, v := range target.Files {
				if strings.EqualFold(k, relPath) {
					relPath = k
					content = v
					ok = true
					break
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("supporting file %q not found in skill %q", req.Path, target.ID)
		}
		_ = s.store.RecordSkillTelemetry(target.ID, 0, 1, 0, 0)
		return json.Marshal(map[string]interface{}{
			"skill_id": target.ID,
			"path":     relPath,
			"content":  content,
			"bytes":    len(content),
		})
	default:
		return nil, fmt.Errorf("unsupported skill tool %q", req.Name)
	}
}

func (s *Server) recordTaskSkillsInjected(task *diagnosis.Task) {
	if task == nil || len(task.Skills) == 0 {
		return
	}
	for _, sk := range task.Skills {
		_ = s.store.RecordSkillTelemetry(sk.ID, 1, 0, 0, 0)
	}
}

func (s *Server) recordJobRunSkillsOutcome(j *model.DiagnosisJob, runID string, success bool) {
	if j == nil || len(j.Config.Skills) == 0 {
		return
	}
	var issue *model.DiagnosisIssue
	for _, run := range j.Runs {
		if run.ID == runID {
			issue = diagnosis.Issue(j, run.IssueID)
			break
		}
	}
	if issue == nil {
		return
	}
	agent := diagnosis.Agent(j, issue.AgentID)
	skills := diagnosis.ResolveTaskSkills(j, issue, agent)
	var succDelta, failDelta int64
	if success {
		succDelta = 1
	} else {
		failDelta = 1
	}
	for _, sk := range skills {
		_ = s.store.RecordSkillTelemetry(sk.ID, 0, 0, succDelta, failDelta)
	}
}

func (s *Server) handleSkills(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	isRead := r.Method == http.MethodGet
	if isRead {
		if u.Role != model.RoleAdmin && u.Role != model.RoleUser && !u.HasPermission(model.PermDiagnosisManage) {
			http.Error(w, "无权查看共享技能", http.StatusForbidden)
			return
		}
	} else if !u.HasPermission(model.PermDiagnosisManage) {
		http.Error(w, "无权变更共享技能", http.StatusForbidden)
		return
	}

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			s.handleListSkills(w)
		case http.MethodPost:
			s.handleCreateSkill(w, r, u)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	switch parts[1] {
	case "telemetry":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		tel, err := s.store.ListSkillTelemetry()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, 200, tel)
		return
	case "import-zip":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.handleImportSkillZip(w, r, u)
		return
	case "import-url":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.handleImportSkillURL(w, r, u)
		return
	case "auto-build":
		s.handleSkillAutoBuild(w, r, parts[2:], u)
		return
	}

	skillID := parts[1]
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			s.handleGetSkill(w, skillID)
		case http.MethodPut:
			s.handleUpdateSkill(w, r, skillID, u)
		case http.MethodDelete:
			s.handleDeleteSkill(w, r, skillID, u)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}
	if len(parts) == 3 {
		switch parts[2] {
		case "revisions":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			revs, err := s.store.ListSkillRevisions(skillID)
			if err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, 200, revs)
			return
		case "rollback":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			s.handleRollbackSkill(w, r, skillID, u)
			return
		case "export":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			s.handleExportSkillZip(w, skillID)
			return
		case "check":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			s.handleCheckSkill(w, skillID)
			return
		}
	}
	http.NotFound(w, r)
}

func boundAgentsForSkill(cfg model.DiagnosisConfig, skillID string) []model.DiagnosisAgent {
	out := make([]model.DiagnosisAgent, 0)
	for _, ag := range cfg.Agents {
		for _, id := range ag.SkillIDs {
			if id == skillID {
				out = append(out, ag)
				break
			}
		}
	}
	return out
}

func applySkillAgentBindings(cfg *model.DiagnosisConfig, skillID string, agentIDs []string) error {
	valid := make(map[string]bool, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		valid[ag.ID] = true
	}
	want := make(map[string]bool, len(agentIDs))
	for _, id := range agentIDs {
		if !valid[id] {
			return fmt.Errorf("agent %q does not exist", id)
		}
		want[id] = true
	}
	for i := range cfg.Agents {
		filtered := make([]string, 0, len(cfg.Agents[i].SkillIDs))
		for _, id := range cfg.Agents[i].SkillIDs {
			if id != skillID {
				filtered = append(filtered, id)
			}
		}
		if want[cfg.Agents[i].ID] {
			filtered = append(filtered, skillID)
		}
		cfg.Agents[i].SkillIDs = filtered
	}
	return nil
}

func (s *Server) handleListSkills(w http.ResponseWriter) {
	skills, err := s.store.ListDiagnosisSkills()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	telemetry, err := s.store.ListSkillTelemetry()
	if err != nil {
		telemetry = map[string]model.SkillTelemetry{}
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	agentBindings := make(map[string][]string)
	for _, ag := range cfg.Agents {
		for _, sid := range ag.SkillIDs {
			agentBindings[sid] = append(agentBindings[sid], ag.ID)
		}
	}
	diagnosisJSON(w, 200, map[string]interface{}{
		"skills":         skills,
		"telemetry":      telemetry,
		"agent_bindings": agentBindings,
	})
}

func (s *Server) handleGetSkill(w http.ResponseWriter, skillID string) {
	sk, err := s.store.GetDiagnosisSkill(skillID)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	revs, _ := s.store.ListSkillRevisions(skillID)
	telMap, _ := s.store.ListSkillTelemetry()
	cfg, _ := s.store.GetDiagnosisConfig()
	bound := make([]string, 0)
	for _, ag := range boundAgentsForSkill(cfg, skillID) {
		bound = append(bound, ag.ID)
	}
	diagnosisJSON(w, 200, map[string]interface{}{
		"skill":     sk,
		"telemetry": telMap[skillID],
		"agent_ids": bound,
		"revisions": revs,
	})
}

type skillUpsertPayload struct {
	Skill      model.DiagnosisSkill `json:"skill"`
	AgentIDs   []string             `json:"agent_ids,omitempty"`
	HasAgents  bool                 `json:"update_agents,omitempty"`
	ChangeNote string               `json:"change_note,omitempty"`
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request, u *model.User) {
	var body skillUpsertPayload
	if err := diagnosisDecodeLimit(w, r, &body, maxSkillAPIRequestBytes); err != nil {
		diagnosisError(w, err)
		return
	}
	sk := body.Skill
	if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	if existing, err := s.store.GetDiagnosisSkill(sk.ID); err == nil && existing != nil {
		http.Error(w, fmt.Sprintf("技能 ID %q 已存在", sk.ID), http.StatusConflict)
		return
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	var previewAgents []model.DiagnosisAgent
	if len(body.AgentIDs) > 0 {
		want := make(map[string]bool, len(body.AgentIDs))
		for _, id := range body.AgentIDs {
			want[id] = true
		}
		for _, ag := range cfg.Agents {
			if want[ag.ID] {
				previewAgents = append(previewAgents, ag)
			}
		}
	}
	check := diagnosis.CheckSkillSecurityAndSyntax(sk, previewAgents)
	if !check.Passed {
		diagnosisJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "静态安全检查未通过，已阻止保存",
			"check": check,
		})
		return
	}
	if sk.Source == nil {
		sk.Source = &model.SkillSource{Kind: "manual", SyncedAt: time.Now().UTC()}
	}
	note := strings.TrimSpace(body.ChangeNote)
	if note == "" {
		note = "创建共享技能"
	}
	saved, err := s.store.UpsertDiagnosisSkill(sk, u.Username, note)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if body.HasAgents || len(body.AgentIDs) > 0 {
		cfg, err = s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if err := applySkillAgentBindings(&cfg, saved.ID, body.AgentIDs); err != nil {
			diagnosisError(w, err)
			return
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			diagnosisError(w, err)
			return
		}
	}
	s.RecordAuditLog(r, u, "diagnosis", "create_skill", saved.ID, saved.Name, note, "success", "", 0)
	diagnosisJSON(w, http.StatusCreated, map[string]interface{}{
		"skill": saved,
		"check": check,
	})
}

func (s *Server) handleUpdateSkill(w http.ResponseWriter, r *http.Request, skillID string, u *model.User) {
	var body skillUpsertPayload
	if err := diagnosisDecodeLimit(w, r, &body, maxSkillAPIRequestBytes); err != nil {
		diagnosisError(w, err)
		return
	}
	sk := body.Skill
	if sk.ID == "" {
		sk.ID = skillID
	}
	if sk.ID != skillID {
		http.Error(w, "技能 ID 不可变更", http.StatusBadRequest)
		return
	}
	if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	if _, err := s.store.GetDiagnosisSkill(skillID); err != nil {
		diagnosisError(w, err)
		return
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	var targetAgents []model.DiagnosisAgent
	if body.HasAgents || body.AgentIDs != nil {
		want := make(map[string]bool, len(body.AgentIDs))
		for _, id := range body.AgentIDs {
			want[id] = true
		}
		for _, ag := range cfg.Agents {
			if want[ag.ID] {
				targetAgents = append(targetAgents, ag)
			}
		}
	} else {
		targetAgents = boundAgentsForSkill(cfg, skillID)
	}
	check := diagnosis.CheckSkillSecurityAndSyntax(sk, targetAgents)
	if !check.Passed {
		diagnosisJSON(w, http.StatusBadRequest, map[string]interface{}{
			"error": "静态安全检查未通过，已阻止更新",
			"check": check,
		})
		return
	}
	note := strings.TrimSpace(body.ChangeNote)
	if note == "" {
		note = "更新共享技能"
	}
	saved, err := s.store.UpsertDiagnosisSkill(sk, u.Username, note)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if body.HasAgents || body.AgentIDs != nil {
		cfg, err = s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if err := applySkillAgentBindings(&cfg, saved.ID, body.AgentIDs); err != nil {
			diagnosisError(w, err)
			return
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			diagnosisError(w, err)
			return
		}
	}
	s.RecordAuditLog(r, u, "diagnosis", "update_skill", saved.ID, saved.Name, note, "success", "", 0)
	diagnosisJSON(w, 200, map[string]interface{}{
		"skill": saved,
		"check": check,
	})
}

func (s *Server) handleDeleteSkill(w http.ResponseWriter, r *http.Request, skillID string, u *model.User) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	if _, err := s.store.GetDiagnosisSkill(skillID); err != nil {
		diagnosisError(w, err)
		return
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	// Remove dangling references from Agents, Squads, Bindings, and Skills slice before saving.
	filterID := func(list []string) []string {
		if len(list) == 0 {
			return list
		}
		out := make([]string, 0, len(list))
		for _, id := range list {
			if id != skillID {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	for i := range cfg.Agents {
		cfg.Agents[i].SkillIDs = filterID(cfg.Agents[i].SkillIDs)
	}
	for i := range cfg.Squads {
		cfg.Squads[i].SkillIDs = filterID(cfg.Squads[i].SkillIDs)
	}
	for i := range cfg.Bindings {
		cfg.Bindings[i].SkillIDs = filterID(cfg.Bindings[i].SkillIDs)
	}
	newSkills := make([]model.DiagnosisSkill, 0, len(cfg.Skills))
	for _, sk := range cfg.Skills {
		if sk.ID != skillID {
			newSkills = append(newSkills, sk)
		}
	}
	cfg.Skills = newSkills
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		diagnosisError(w, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "delete_skill", skillID, "删除共享技能", "已移除所有 Agent/小队/组件绑定", "success", "", 0)
	diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "deleted_id": skillID})
}

func (s *Server) handleRollbackSkill(w http.ResponseWriter, r *http.Request, skillID string, u *model.User) {
	var body struct {
		Version int `json:"version"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if body.Version <= 0 {
		http.Error(w, "无效的目标版本号", http.StatusBadRequest)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	saved, err := s.store.RollbackDiagnosisSkill(skillID, body.Version, u.Username)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "rollback_skill", skillID, saved.Name, fmt.Sprintf("回滚至 v%d", body.Version), "success", "", 0)
	diagnosisJSON(w, 200, map[string]interface{}{"skill": saved})
}

func (s *Server) handleCheckSkill(w http.ResponseWriter, skillID string) {
	sk, err := s.store.GetDiagnosisSkill(skillID)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	cfg, _ := s.store.GetDiagnosisConfig()
	res := diagnosis.CheckSkillSecurityAndSyntax(*sk, boundAgentsForSkill(cfg, skillID))
	diagnosisJSON(w, 200, res)
}

func formatSkillExportMarkdown(skill model.DiagnosisSkill) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", skill.ID)
	desc := strings.ReplaceAll(strings.ReplaceAll(skill.Description, "\r", " "), "\n", " ")
	descJSON, _ := json.Marshal(strings.TrimSpace(desc))
	fmt.Fprintf(&b, "description: %s\n", string(descJSON))
	if skill.Name != "" {
		nameJSON, _ := json.Marshal(skill.Name)
		fmt.Fprintf(&b, "display_name: %s\n", string(nameJSON))
	}
	if status := model.NormalizeSkillStatus(skill.Status); status != "published" {
		fmt.Fprintf(&b, "status: %s\n", status)
	}
	if compat := model.NormalizeSkillCompatibility(skill.Compatibility); compat != "all" {
		fmt.Fprintf(&b, "compatibility: %s\n", compat)
	}
	if skill.AlwaysApply {
		b.WriteString("always_apply: true\n")
	}
	if skill.GlobalShared {
		b.WriteString("global_shared: true\n")
	}
	writeList := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		j, _ := json.Marshal(items)
		fmt.Fprintf(&b, "%s: %s\n", key, string(j))
	}
	writeList("tags", skill.Tags)
	writeList("components", skill.Components)
	writeList("keywords", skill.Keywords)
	writeList("requires_bins", skill.RequiresBins)
	writeList("requires_tools", skill.RequiresTools)
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimLeft(skill.Content, "\r\n"))
	return b.String()
}

func (s *Server) handleExportSkillZip(w http.ResponseWriter, skillID string) {
	sk, err := s.store.GetDiagnosisSkill(skillID)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mdPath := sk.ID + "/SKILL.md"
	f, err := zw.Create(mdPath)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if _, err := io.WriteString(f, formatSkillExportMarkdown(*sk)); err != nil {
		diagnosisError(w, err)
		return
	}
	names := make([]string, 0, len(sk.Files))
	for n := range sk.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		header := &zip.FileHeader{
			Name:   sk.ID + "/" + name,
			Method: zip.Deflate,
		}
		if strings.HasPrefix(strings.ToLower(name), "scripts/") || strings.HasPrefix(sk.Files[name], "#!") {
			header.SetMode(0755)
		} else {
			header.SetMode(0644)
		}
		entry, err := zw.CreateHeader(header)
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if _, err := io.WriteString(entry, sk.Files[name]); err != nil {
			diagnosisError(w, err)
			return
		}
	}
	if err := zw.Close(); err != nil {
		diagnosisError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, sk.ID))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func parseYAMLStringScalar(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		var s string
		if json.Unmarshal([]byte(val), &s) == nil {
			return s
		}
		return val[1 : len(val)-1]
	}
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1]
	}
	return val
}

func parseYAMLStringList(val string) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		var arr []string
		if json.Unmarshal([]byte(val), &arr) == nil {
			return arr
		}
		inner := strings.TrimSpace(val[1 : len(val)-1])
		if inner == "" {
			return nil
		}
		parts := strings.Split(inner, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			s := parseYAMLStringScalar(p)
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	parts := strings.Split(val, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		s := parseYAMLStringScalar(p)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ParseSkillMarkdown parses optional YAML frontmatter and returns metadata + body.
func ParseSkillMarkdown(raw string) (meta map[string]string, body string) {
	meta = make(map[string]string)
	trimmed := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	rest := ""
	switch {
	case strings.HasPrefix(trimmed, "---\n"):
		rest = trimmed[len("---\n"):]
	case strings.HasPrefix(trimmed, "---\r\n"):
		rest = trimmed[len("---\r\n"):]
	default:
		return meta, raw
	}
	lines := strings.Split(strings.ReplaceAll(rest, "\r\n", "\n"), "\n")
	endIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			endIdx = i
			break
		}
		colon := strings.IndexByte(line, ':')
		if colon > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:colon]))
			v := strings.TrimSpace(line[colon+1:])
			meta[k] = v
		}
	}
	if endIdx < 0 {
		return map[string]string{}, raw
	}
	return meta, strings.TrimLeft(strings.Join(lines[endIdx+1:], "\n"), "\r\n")
}

func sanitizeSkillIDFromName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = skillSlugSanitizer.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" || !model.IsValidSkillID(s) {
		return ""
	}
	return s
}

func parseSkillZipBytes(data []byte, overrideID string) (model.DiagnosisSkill, error) {
	var skill model.DiagnosisSkill
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return skill, fmt.Errorf("无效的 Zip 压缩包: %w", err)
	}
	rawFiles := make(map[string]string)
	totalBytes := 0
	topDirs := make(map[string]bool)
	allHaveTopDir := true
	for _, zf := range zr.File {
		// Normalize Windows Compress-Archive backslashes to forward slashes.
		norm := strings.ReplaceAll(zf.Name, "\\", "/")
		norm = strings.TrimPrefix(norm, "./")
		if zf.FileInfo().Mode()&0o170000 == 0o120000 { // symlink
			return skill, fmt.Errorf("Zip 包不允许包含符号链接: %s", norm)
		}
		if strings.HasSuffix(norm, "/") {
			continue
		}
		cleaned := path.Clean(norm)
		if cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "..") {
			return skill, fmt.Errorf("Zip 包包含非法路径: %s", zf.Name)
		}
		if strings.HasPrefix(cleaned, "__MACOSX/") || path.Base(cleaned) == ".DS_Store" {
			continue
		}
		if idx := strings.IndexByte(cleaned, '/'); idx > 0 {
			topDirs[cleaned[:idx]] = true
		} else {
			allHaveTopDir = false
		}
		rc, err := zf.Open()
		if err != nil {
			return skill, err
		}
		contentBytes, err := io.ReadAll(io.LimitReader(rc, maxSkillZipBytes+1))
		_ = rc.Close()
		if err != nil {
			return skill, err
		}
		totalBytes += len(contentBytes)
		if totalBytes > maxSkillZipBytes {
			return skill, errors.New("Zip 包解压后内容超过 2 MiB 上限")
		}
		if !utf8.Valid(contentBytes) || bytes.IndexByte(contentBytes, 0) >= 0 {
			return skill, fmt.Errorf("仅支持 UTF-8 文本文件，不支持二进制文件: %s", cleaned)
		}
		rawFiles[cleaned] = string(contentBytes)
	}

	rootPrefix := ""
	if allHaveTopDir && len(topDirs) == 1 {
		for d := range topDirs {
			rootPrefix = d
		}
	}

	files := make(map[string]string)
	skillMD := ""
	hasSkillMD := false
	for p, content := range rawFiles {
		rel := p
		if rootPrefix != "" {
			rel = strings.TrimPrefix(p, rootPrefix+"/")
		}
		if strings.EqualFold(rel, "SKILL.md") {
			skillMD = content
			hasSkillMD = true
			continue
		}
		files[rel] = content
	}
	if !hasSkillMD {
		return skill, errors.New("Zip 包中未找到 SKILL.md 主文件")
	}
	meta, body := ParseSkillMarkdown(skillMD)
	skill.Content = body
	skill.Files = files
	skill.Description = parseYAMLStringScalar(meta["description"])
	skill.Name = parseYAMLStringScalar(meta["display_name"])
	if skill.Name == "" {
		skill.Name = parseYAMLStringScalar(meta["name"])
	}
	skill.ID = sanitizeSkillIDFromName(overrideID)
	if skill.ID == "" {
		skill.ID = sanitizeSkillIDFromName(parseYAMLStringScalar(meta["name"]))
	}
	if skill.ID == "" && rootPrefix != "" {
		skill.ID = sanitizeSkillIDFromName(rootPrefix)
	}
	if skill.ID == "" {
		skill.ID = "imported-skill"
	}
	if skill.Name == "" {
		skill.Name = skill.ID
	}
	if st := parseYAMLStringScalar(meta["status"]); st != "" {
		skill.Status = st
	}
	if c := parseYAMLStringScalar(meta["compatibility"]); c != "" {
		skill.Compatibility = c
	}
	if strings.EqualFold(parseYAMLStringScalar(meta["always_apply"]), "true") {
		skill.AlwaysApply = true
	}
	if strings.EqualFold(parseYAMLStringScalar(meta["global_shared"]), "true") {
		skill.GlobalShared = true
	}
	skill.Tags = parseYAMLStringList(meta["tags"])
	skill.Components = parseYAMLStringList(meta["components"])
	skill.Keywords = parseYAMLStringList(meta["keywords"])
	skill.RequiresBins = parseYAMLStringList(meta["requires_bins"])
	skill.RequiresTools = parseYAMLStringList(meta["requires_tools"])
	return skill, nil
}

func (s *Server) commitImportedSkill(r *http.Request, u *model.User, skill model.DiagnosisSkill, onConflict string, source model.SkillSource) (statusCode int, resp map[string]interface{}, err error) {
	if onConflict == "" {
		onConflict = "skip"
	}
	if onConflict != "skip" && onConflict != "overwrite" && onConflict != "rename" {
		return 400, nil, errors.New("on_conflict 仅支持 skip、overwrite 或 rename")
	}
	if err := model.ValidateSingleDiagnosisSkill(skill); err != nil {
		return 400, nil, err
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	existing, getErr := s.store.GetDiagnosisSkill(skill.ID)
	exists := getErr == nil && existing != nil
	if exists {
		switch onConflict {
		case "skip":
			return 200, map[string]interface{}{"status": "skipped", "skill": existing, "message": "技能已存在，按策略跳过"}, nil
		case "rename":
			base := skill.ID
			for n := 2; n < 1000; n++ {
				suffix := fmt.Sprintf("-%d", n)
				cand := base
				if len(cand)+len(suffix) > 64 {
					cand = strings.Trim(cand[:64-len(suffix)], "-")
				}
				cand += suffix
				if _, e := s.store.GetDiagnosisSkill(cand); errors.Is(e, store.ErrDiagnosisNotFound) {
					skill.ID = cand
					break
				}
			}
		}
	}

	cfg, _ := s.store.GetDiagnosisConfig()
	check := diagnosis.CheckSkillSecurityAndSyntax(skill, boundAgentsForSkill(cfg, skill.ID))
	if !check.Passed {
		return 400, map[string]interface{}{"error": "导入的技能未通过静态安全检查", "check": check}, nil
	}
	source.SyncedAt = time.Now().UTC()
	source.SHA256 = model.ComputeSkillSHA256(skill)
	skill.Source = &source
	note := "导入技能 (" + source.Kind + ")"
	if exists && onConflict == "overwrite" {
		note = "覆盖更新技能 (" + source.Kind + ")"
	}
	saved, err := s.store.UpsertDiagnosisSkill(skill, u.Username, note)
	if err != nil {
		return 400, nil, err
	}
	action := "imported"
	if exists && onConflict == "overwrite" {
		action = "overwritten"
	} else if exists && onConflict == "rename" {
		action = "renamed"
	}
	s.RecordAuditLog(r, u, "diagnosis", "import_skill", saved.ID, saved.Name, note, "success", "", 0)
	return 200, map[string]interface{}{"status": action, "skill": saved, "check": check}, nil
}

func (s *Server) handleImportSkillZip(w http.ResponseWriter, r *http.Request, u *model.User) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSkillZipBytes+128*1024)
	onConflict := strings.TrimSpace(r.URL.Query().Get("on_conflict"))
	overrideID := strings.TrimSpace(r.URL.Query().Get("id"))
	var data []byte
	var filename string
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxSkillZipBytes); err != nil {
			http.Error(w, "解析上传文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		if v := strings.TrimSpace(r.FormValue("on_conflict")); v != "" {
			onConflict = v
		}
		if v := strings.TrimSpace(r.FormValue("id")); v != "" {
			overrideID = v
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "请选择待导入的 .zip / .skill 文件", http.StatusBadRequest)
			return
		}
		defer file.Close()
		filename = hdr.Filename
		data, err = io.ReadAll(io.LimitReader(file, maxSkillZipBytes+1))
		if err != nil {
			http.Error(w, "读取上传文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		var err error
		data, err = io.ReadAll(io.LimitReader(r.Body, maxSkillZipBytes+1))
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if len(data) == 0 || len(data) > maxSkillZipBytes {
		http.Error(w, "Zip 包大小必须在 1 字节到 2 MiB 之间", http.StatusBadRequest)
		return
	}
	skill, err := parseSkillZipBytes(data, overrideID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	code, resp, err := s.commitImportedSkill(r, u, skill, onConflict, model.SkillSource{Kind: "zip", Path: filename})
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	diagnosisJSON(w, code, resp)
}

func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func validateSkillImportURL(ctx context.Context, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("仅支持有效的 http:// 或 https:// URL")
	}
	if skillURLAllowPrivateForTest {
		return u, nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedSSRFIP(ip) {
			return nil, errors.New("出于安全策略禁止访问内网、回环或保留 IP 地址")
		}
		return u, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, errors.New("无法解析目标 URL 域名")
	}
	for _, a := range addrs {
		if isBlockedSSRFIP(a.IP) {
			return nil, errors.New("出于安全策略禁止访问解析至内网或回环地址的 URL")
		}
	}
	return u, nil
}

func (s *Server) handleImportSkillURL(w http.ResponseWriter, r *http.Request, u *model.User) {
	var body struct {
		URL        string `json:"url"`
		ID         string `json:"id"`
		OnConflict string `json:"on_conflict"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	parsed, err := validateSkillImportURL(ctx, body.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			_, err := validateSkillImportURL(req.Context(), req.URL.String())
			return err
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		http.Error(w, "拉取远程技能失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		http.Error(w, fmt.Sprintf("远程服务器返回 HTTP %d", resp.StatusCode), http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSkillZipBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxSkillZipBytes {
		http.Error(w, "远程技能内容为空或超过 2 MiB 限制", http.StatusBadRequest)
		return
	}

	var skill model.DiagnosisSkill
	if len(data) >= 4 && data[0] == 'P' && data[1] == 'K' {
		skill, err = parseSkillZipBytes(data, body.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		if !utf8.Valid(data) {
			http.Error(w, "远程内容非有效 Zip 或 UTF-8 Markdown", http.StatusBadRequest)
			return
		}
		meta, mdBody := ParseSkillMarkdown(string(data))
		skill.Content = mdBody
		skill.Description = parseYAMLStringScalar(meta["description"])
		skill.Name = parseYAMLStringScalar(meta["display_name"])
		if skill.Name == "" {
			skill.Name = parseYAMLStringScalar(meta["name"])
		}
		skill.ID = sanitizeSkillIDFromName(body.ID)
		if skill.ID == "" {
			skill.ID = sanitizeSkillIDFromName(parseYAMLStringScalar(meta["name"]))
		}
		if skill.ID == "" {
			base := strings.TrimSuffix(path.Base(parsed.Path), path.Ext(parsed.Path))
			skill.ID = sanitizeSkillIDFromName(base)
		}
		if skill.ID == "" {
			skill.ID = "imported-skill"
		}
		if skill.Name == "" {
			skill.Name = skill.ID
		}
		if strings.EqualFold(parseYAMLStringScalar(meta["global_shared"]), "true") {
			skill.GlobalShared = true
		}
	}
	code, out, err := s.commitImportedSkill(r, u, skill, body.OnConflict, model.SkillSource{Kind: "url", URL: parsed.String()})
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	diagnosisJSON(w, code, out)
}

func (s *Server) handleDistillSkillFromJob(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, u *model.User) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !u.HasPermission(model.PermDiagnosisManage) {
		http.Error(w, "无权沉淀共享技能", http.StatusForbidden)
		return
	}
	var body struct {
		GoalHint       string `json:"goal_hint,omitempty"`
		TargetSkillID  string `json:"target_skill_id,omitempty"`
		CreatorAgentID string `json:"creator_agent_id,omitempty"`
		designRoutingOptions
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
	}
	if err := validateDesignTemperatures(body.DesignerTemperature, body.ReviewerTemperature); err != nil {
		diagnosisError(w, err)
		return
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	creatorAgent, target, code, err := s.resolveRemoteSkillCreator(u, cfg, body.CreatorAgentID)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	description, sampleLog, suggestedComponents := diagnosis.BuildSkillDistillationRequest(j, body.GoalHint)
	if strings.TrimSpace(description) == "" {
		http.Error(w, "该诊断任务缺少可供提炼的结论与证据", http.StatusBadRequest)
		return
	}
	var current diagnosis.SkillDesignDraft
	editingID := strings.TrimSpace(body.TargetSkillID)
	if editingID != "" {
		sk, err := s.store.GetDiagnosisSkill(editingID)
		if err != nil {
			diagnosisError(w, err)
			return
		}
		current.DiagnosisSkill = *sk
	} else {
		current.Components = suggestedComponents
		current.Source = &model.SkillSource{
			Kind:       "distill",
			Path:       j.ID,
			AgentID:    creatorAgent.ID,
			AgentName:  creatorAgent.Name,
			RuntimeID:  target.runtimeID,
			ExecutorID: target.executorID,
		}
	}
	needsDirectAI := strings.TrimSpace(body.ReviewerModelID) != "" || strings.TrimSpace(body.ReviewerModelGroup) != ""
	if needsDirectAI && s.aiSvc == nil {
		http.Error(w, "独立审核模型需要配置并启用 AI 模型", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	process := newDesignProcess(w, r)
	opts := diagnosis.DesignOptions{
		MaxRepairAttempts: 2,
		CreatorAgent:      creatorAgent,
		SampleLog:         sampleLog,
		EnableDryRun:      body.EnableDryRun,
	}
	result, err := diagnosis.DesignSkillWithOptions(ctx, description, editingID, current, cfg, opts, process.streamCompletionWithModel(diagnosis.SkillDesignAssistants(), s.buildExpertDesignStreamExecutor(u, body.designRoutingOptions, target)))
	if err != nil {
		process.finish(result, err)
		return
	}
	result.CreatorExecutor = target.displayModel
	if len(result.Draft.Components) == 0 && len(suggestedComponents) > 0 {
		result.Draft.Components = suggestedComponents
	}
	if result.Draft.Source == nil {
		result.Draft.Source = &model.SkillSource{Kind: "distill", Path: j.ID}
	}
	if result.Draft.Source.AgentID == "" {
		result.Draft.Source.AgentID = creatorAgent.ID
		result.Draft.Source.AgentName = creatorAgent.Name
		result.Draft.Source.RuntimeID = target.runtimeID
		result.Draft.Source.ExecutorID = target.executorID
	}
	s.RecordAuditLog(r, u, "diagnosis", "distill_skill", j.ID, "从诊断沉淀 Skill", result.Draft.ID, "success", "", 0)
	process.finish(result, nil)
}

func (s *Server) handleRuntimeSkillsGet(w http.ResponseWriter, r *http.Request, runtimeID string) {
	s.diagnosisMu.Lock()
	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	s.diagnosisMu.Unlock()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	existing, _ := s.store.ListDiagnosisSkills()
	byID := make(map[string]model.DiagnosisSkill, len(existing))
	for _, sk := range existing {
		byID[sk.ID] = sk
	}
	type annotatedSkill struct {
		model.DiscoveredRuntimeSkill
		SyncStatus string `json:"sync_status"` // "new", "synced", "modified"
	}
	items := make([]annotatedSkill, 0, len(rt.LocalSkills))
	for _, ls := range rt.LocalSkills {
		st := "new"
		if cur, ok := byID[ls.ID]; ok {
			if cur.ContentSHA256 == ls.ContentSHA256 {
				st = "synced"
			} else {
				st = "modified"
			}
		}
		items = append(items, annotatedSkill{DiscoveredRuntimeSkill: ls, SyncStatus: st})
	}
	diagnosisJSON(w, 200, map[string]interface{}{
		"runtime_id": rt.ID,
		"skills":     items,
		"sync_req":   rt.SkillSyncRequest,
		"sync_res":   rt.SkillSyncResult,
	})
}

func (s *Server) handleRuntimeSkillsImport(w http.ResponseWriter, r *http.Request, runtimeID string, u *model.User) {
	var body struct {
		SkillID    string `json:"skill_id"`
		SourceRoot string `json:"source_root"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	body.SkillID = strings.TrimSpace(body.SkillID)
	body.SourceRoot = strings.TrimSpace(body.SourceRoot)
	if !model.IsValidSkillID(body.SkillID) || body.SourceRoot == "" {
		http.Error(w, "无效的 skill_id 或 source_root", http.StatusBadRequest)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !rt.LastSeen.IsZero() && time.Since(rt.LastSeen) > 90*time.Second {
		http.Error(w, "运行环境离线，无法下发技能同步请求", http.StatusBadRequest)
		return
	}
	req := model.RuntimeSkillSyncRequest{
		RequestID:  diagnosis.ID("skillsync-"),
		SkillID:    body.SkillID,
		SourceRoot: body.SourceRoot,
		CreatedAt:  time.Now().UTC(),
	}
	rt.SkillSyncRequest = &req
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		diagnosisError(w, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "runtime_skill_import", rt.ID, "Runtime 技能同步", body.SkillID, "success", "", 0)
	diagnosisJSON(w, 200, map[string]interface{}{
		"status":     "queued",
		"request_id": req.RequestID,
		"message":    fmt.Sprintf("已下发技能 %s 同步请求，等待客户端下次心跳回传", body.SkillID),
	})
}

func (s *Server) handleClientSkillSyncReport(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var report model.RuntimeSkillSyncResult
	if err := diagnosisDecodeLimit(w, r, &report, maxSkillAPIRequestBytes); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	latest, err := s.store.GetDiagnosisRuntime(rt.ID)
	if err != nil {
		latest = rt
	}
	report.SyncedAt = time.Now().UTC()
	if report.Error == "" && report.Skill != nil {
		sk := *report.Skill
		if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
			report.Error = err.Error()
			report.Skill = nil
		} else {
			cfg, _ := s.store.GetDiagnosisConfig()
			check := diagnosis.CheckSkillSecurityAndSyntax(sk, boundAgentsForSkill(cfg, sk.ID))
			if !check.Passed {
				report.Error = "技能未通过静态安全检查"
				report.Skill = nil
			} else {
				src := model.SkillSource{
					Kind:      "runtime",
					RuntimeID: latest.ID,
					SHA256:    model.ComputeSkillSHA256(sk),
					SyncedAt:  report.SyncedAt,
				}
				if sk.Source != nil {
					src.Path = sk.Source.Path
				}
				sk.Source = &src
				saved, saveErr := s.store.UpsertDiagnosisSkill(sk, "runtime:"+latest.ID, "从 Runtime 同步导入")
				if saveErr != nil {
					report.Error = saveErr.Error()
					report.Skill = nil
				} else {
					report.Skill = saved
				}
			}
		}
	}
	latest.SkillSyncRequest = nil
	latest.SkillSyncResult = &report
	latest.LastSeen = time.Now().UTC()
	if err := s.store.SaveDiagnosisRuntime(latest); err != nil {
		diagnosisError(w, err)
		return
	}
	if report.Error != "" {
		diagnosisJSON(w, 200, map[string]interface{}{"status": "error", "error": report.Error})
		return
	}
	diagnosisJSON(w, 200, map[string]interface{}{"status": "ok", "skill": report.Skill})
}
