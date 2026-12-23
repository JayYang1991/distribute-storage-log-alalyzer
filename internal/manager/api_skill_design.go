package manager

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type skillDesignPublishOptions struct {
	AutoPublish   bool
	ShareMode     string
	ShareAgentIDs []string
	GlobalShared  *bool
	PublishStatus string
	AlwaysApply   *bool
	Compatibility string
	ChangeNote    string
}

func normalizeSkillDesignShareMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "global":
		return "global", nil
	case "all", "recommended", "selected", "library_only":
		return strings.ToLower(strings.TrimSpace(mode)), nil
	default:
		return "", fmt.Errorf("无效的共享模式 %q（仅支持 global、recommended、all、selected 或 library_only）", mode)
	}
}

func isAgentCompatibleWithSkill(sk model.DiagnosisSkill, agent model.DiagnosisAgent) bool {
	compat := model.NormalizeSkillCompatibility(sk.Compatibility)
	if compat == "" || compat == "all" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(agent.Executor), compat)
}

func (s *Server) publishDesignedSkill(editingID string, user *model.User, creatorAgent *model.DiagnosisAgent, target *expertDesignTarget, result *diagnosis.SkillDesignResult, opts skillDesignPublishOptions) {
	shareMode, _ := normalizeSkillDesignShareMode(opts.ShareMode)
	sk := result.Draft.DiagnosisSkill
	if status := strings.TrimSpace(opts.PublishStatus); status != "" {
		sk.Status = model.NormalizeSkillStatus(status)
	} else {
		sk.Status = model.NormalizeSkillStatus(sk.Status)
	}
	if compat := strings.TrimSpace(opts.Compatibility); compat != "" {
		sk.Compatibility = model.NormalizeSkillCompatibility(compat)
	} else {
		sk.Compatibility = model.NormalizeSkillCompatibility(sk.Compatibility)
	}
	if opts.AlwaysApply != nil {
		sk.AlwaysApply = *opts.AlwaysApply
	}
	if opts.GlobalShared != nil {
		sk.GlobalShared = *opts.GlobalShared
	} else if shareMode == "global" {
		sk.GlobalShared = true
	}

	now := time.Now().UTC()
	src := &model.SkillSource{
		Kind:      "agent",
		AgentID:   creatorAgent.ID,
		AgentName: creatorAgent.Name,
		SyncedAt:  now,
	}
	if target != nil {
		src.RuntimeID = target.runtimeID
		src.ExecutorID = target.executorID
	}
	sk.Source = src

	if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
		result.Published = false
		result.PublishError = "自动发布校验失败：" + err.Error()
		return
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	if editingID == "" {
		if existing, err := s.store.GetDiagnosisSkill(sk.ID); err == nil && existing != nil {
			result.Published = false
			result.PublishError = fmt.Sprintf("技能 ID %q 已存在，已保留草稿供调整", sk.ID)
			return
		}
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		result.Published = false
		result.PublishError = "读取诊断配置失败：" + err.Error()
		return
	}

	agentByID := make(map[string]model.DiagnosisAgent, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		agentByID[ag.ID] = ag
	}

	targetSet := make(map[string]bool)
	addIfExists := func(id string, requireCompat bool) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return
		}
		ag, ok := agentByID[trimmed]
		if !ok {
			return
		}
		if requireCompat && !isAgentCompatibleWithSkill(sk, ag) {
			return
		}
		targetSet[trimmed] = true
	}

	switch shareMode {
	case "global":
		for _, id := range opts.ShareAgentIDs {
			addIfExists(id, false)
		}
	case "all":
		for _, ag := range cfg.Agents {
			if isAgentCompatibleWithSkill(sk, ag) {
				targetSet[ag.ID] = true
			}
		}
	case "recommended":
		if creatorAgent != nil {
			addIfExists(creatorAgent.ID, true)
		}
		for _, id := range result.Draft.RecommendedAgentIDs {
			addIfExists(id, true)
		}
	case "selected":
		for _, id := range opts.ShareAgentIDs {
			addIfExists(id, false)
		}
	case "library_only":
		// Keep in shared skill library with no forced explicit bindings.
	}

	targetAgentIDs := make([]string, 0, len(targetSet))
	for id := range targetSet {
		targetAgentIDs = append(targetAgentIDs, id)
	}
	sort.Strings(targetAgentIDs)

	var previewAgents []model.DiagnosisAgent
	for _, id := range targetAgentIDs {
		previewAgents = append(previewAgents, agentByID[id])
	}
	check := diagnosis.CheckSkillSecurityAndSyntax(sk, previewAgents)
	result.StaticCheck = &check
	if !check.Passed {
		result.Published = false
		result.PublishError = "静态安全检查未通过，已保留为草稿供人工修订"
		return
	}

	sk.Source.SHA256 = model.ComputeSkillSHA256(sk)
	note := strings.TrimSpace(opts.ChangeNote)
	if note == "" {
		label := strings.TrimSpace(creatorAgent.Name)
		if label == "" {
			label = creatorAgent.ID
		}
		note = fmt.Sprintf("由专家「%s」创建并自动发布", label)
	}

	saved, err := s.store.UpsertDiagnosisSkill(sk, user.Username, note)
	if err != nil {
		result.Published = false
		result.PublishError = "保存共享技能失败：" + err.Error()
		return
	}

	var boundIDs []string
	shouldUpdateBindings := len(targetAgentIDs) > 0 || (shareMode == "selected" && editingID != "")
	if shouldUpdateBindings {
		latestCfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			result.Published = true
			result.SavedSkill = saved
			result.GlobalShared = saved.GlobalShared
			result.PublishError = "技能已入库，但更新智能体绑定失败：" + err.Error()
			return
		}
		finalIDs := targetAgentIDs
		if editingID != "" && (shareMode == "all" || shareMode == "recommended" || shareMode == "global") {
			merged := make(map[string]bool, len(targetAgentIDs))
			for _, id := range targetAgentIDs {
				merged[id] = true
			}
			for _, ag := range boundAgentsForSkill(latestCfg, saved.ID) {
				merged[ag.ID] = true
			}
			finalIDs = make([]string, 0, len(merged))
			for id := range merged {
				finalIDs = append(finalIDs, id)
			}
			sort.Strings(finalIDs)
		}
		if err := applySkillAgentBindings(&latestCfg, saved.ID, finalIDs); err != nil {
			result.Published = true
			result.SavedSkill = saved
			result.GlobalShared = saved.GlobalShared
			result.PublishError = "技能已入库，但更新智能体绑定失败：" + err.Error()
			return
		}
		if err := s.store.SaveDiagnosisConfig(latestCfg); err != nil {
			result.Published = true
			result.SavedSkill = saved
			result.GlobalShared = saved.GlobalShared
			result.PublishError = "技能已入库，但保存智能体绑定失败：" + err.Error()
			return
		}
		boundIDs = finalIDs
	}

	result.Published = true
	result.SavedSkill = saved
	result.SharedAgentIDs = boundIDs
	result.GlobalShared = saved.GlobalShared
}

func (s *Server) resolveRemoteSkillCreator(user *model.User, cfg model.DiagnosisConfig, creatorAgentID string) (*model.DiagnosisAgent, *expertDesignTarget, int, error) {
	cid := strings.TrimSpace(creatorAgentID)
	if cid == "" {
		return nil, nil, http.StatusBadRequest, fmt.Errorf("已移除内置 Manager 创建 Skill 方式，请指定已绑定远程执行器的专家智能体")
	}
	var matched *model.DiagnosisAgent
	for i := range cfg.Agents {
		if cfg.Agents[i].ID == cid {
			ag := cfg.Agents[i]
			matched = &ag
			break
		}
	}
	if matched == nil {
		return nil, nil, http.StatusBadRequest, fmt.Errorf("指定的创建专家 %q 不存在", cid)
	}
	if !diagnosis.CanUserUseAgent(user, *matched) {
		return nil, nil, http.StatusForbidden, fmt.Errorf("无权使用指定的创建专家")
	}
	if !strings.EqualFold(strings.TrimSpace(matched.Executor), "remote") {
		return nil, nil, http.StatusBadRequest, fmt.Errorf("已移除内置 Manager 创建 Skill 方式，仅支持绑定远程执行器的专家智能体")
	}
	target, err := s.resolveExpertDesignTarget(*matched)
	if err != nil {
		return nil, nil, http.StatusBadRequest, err
	}
	return matched, target, http.StatusOK, nil
}

func (s *Server) handleSkillDesign(w http.ResponseWriter, r *http.Request, user *model.User) {
	if r.Method == http.MethodGet {
		diagnosisJSON(w, 200, diagnosis.SkillDesignAssistants())
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var body struct {
		Description    string                     `json:"description"`
		EditingID      string                     `json:"editing_id"`
		RefinementNote string                     `json:"refinement_note"`
		Current        diagnosis.SkillDesignDraft `json:"current"`
		CreatorAgentID string                     `json:"creator_agent_id,omitempty"`
		AutoPublish    bool                       `json:"auto_publish,omitempty"`
		ShareMode      string                     `json:"share_mode,omitempty"`
		ShareAgentIDs  []string                   `json:"share_agent_ids,omitempty"`
		GlobalShared   *bool                      `json:"global_shared,omitempty"`
		PublishStatus  string                     `json:"publish_status,omitempty"`
		AlwaysApply    *bool                      `json:"always_apply,omitempty"`
		Compatibility  string                     `json:"compatibility,omitempty"`
		ChangeNote     string                     `json:"change_note,omitempty"`
		designRoutingOptions
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if err := validateDesignTemperatures(body.DesignerTemperature, body.ReviewerTemperature); err != nil {
		diagnosisError(w, err)
		return
	}
	shareMode, err := normalizeSkillDesignShareMode(body.ShareMode)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if st := strings.TrimSpace(body.PublishStatus); st != "" {
		norm := model.NormalizeSkillStatus(st)
		if norm != "published" && norm != "draft" {
			http.Error(w, fmt.Sprintf("无效的发布状态 %q（仅支持 published 或 draft）", st), http.StatusBadRequest)
			return
		}
	}
	if cp := strings.TrimSpace(body.Compatibility); cp != "" {
		norm := model.NormalizeSkillCompatibility(cp)
		if norm != "all" && norm != "builtin" && norm != "remote" {
			http.Error(w, fmt.Sprintf("无效的兼容性范围 %q（仅支持 all、builtin 或 remote）", cp), http.StatusBadRequest)
			return
		}
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	agentByID := make(map[string]model.DiagnosisAgent, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		agentByID[ag.ID] = ag
	}
	for _, id := range body.ShareAgentIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, ok := agentByID[trimmed]; !ok {
			http.Error(w, fmt.Sprintf("共享目标智能体 %q 不存在", trimmed), http.StatusBadRequest)
			return
		}
	}

	creatorAgent, target, code, err := s.resolveRemoteSkillCreator(user, cfg, body.CreatorAgentID)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}

	needsDirectAI := strings.TrimSpace(body.ReviewerModelID) != "" || strings.TrimSpace(body.ReviewerModelGroup) != ""
	if needsDirectAI && s.aiSvc == nil {
		http.Error(w, "独立审核模型需要配置并启用 AI 模型", 503)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	archiveFiles, code, err := s.resolveDesignArchiveFiles(ctx, user, body.ArchiveID)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	process := newDesignProcess(w, r)
	opts := diagnosis.DesignOptions{
		MaxRepairAttempts: 2,
		CreatorAgent:      creatorAgent,
		RefinementNote:    body.RefinementNote,
		SampleLog:         body.SampleLog,
		ArchiveFiles:      archiveFiles,
		EnableDryRun:      body.EnableDryRun,
	}
	result, err := diagnosis.DesignSkillWithOptions(ctx, body.Description, body.EditingID, body.Current, cfg, opts, process.streamCompletionWithModel(diagnosis.SkillDesignAssistants(), s.buildExpertDesignStreamExecutor(user, body.designRoutingOptions, target)))
	if err != nil {
		process.finish(result, err)
		return
	}
	result.CreatorExecutor = target.displayModel
	if body.AutoPublish && result.Review.Approved {
		s.publishDesignedSkill(body.EditingID, user, creatorAgent, target, &result, skillDesignPublishOptions{
			AutoPublish:   body.AutoPublish,
			ShareMode:     shareMode,
			ShareAgentIDs: body.ShareAgentIDs,
			GlobalShared:  body.GlobalShared,
			PublishStatus: body.PublishStatus,
			AlwaysApply:   body.AlwaysApply,
			Compatibility: body.Compatibility,
			ChangeNote:    body.ChangeNote,
		})
	}
	action := "design_skill"
	targetID := body.EditingID
	summary := result.Review.Summary
	if result.Published && result.SavedSkill != nil {
		action = "design_and_publish_skill"
		targetID = result.SavedSkill.ID
		summary = fmt.Sprintf("已发布 %s (v%d)", result.SavedSkill.ID, result.SavedSkill.Version)
	}
	s.RecordAuditLog(r, user, "diagnosis", action, targetID, "Skill 创建与审核", summary, "success", "", 0)
	process.finish(result, nil)
}
