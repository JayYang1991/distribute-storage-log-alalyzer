package manager

import (
	"context"
	"net/http"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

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
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if s.aiSvc == nil {
		http.Error(w, "请先配置并启用 AI 模型", 503)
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
		RefinementNote:    body.RefinementNote,
		SampleLog:         body.SampleLog,
		ArchiveFiles:      archiveFiles,
		EnableDryRun:      body.EnableDryRun,
	}
	result, err := diagnosis.DesignSkillWithOptions(ctx, body.Description, body.EditingID, body.Current, cfg, opts, process.streamCompletionWithModel(diagnosis.SkillDesignAssistants(), s.buildDesignStreamExecutor(user, body.designRoutingOptions)))
	if err != nil {
		process.finish(result, err)
		return
	}
	s.RecordAuditLog(r, user, "diagnosis", "design_skill", body.EditingID, "Skill 创建与审核", result.Review.Summary, "success", "", 0)
	process.finish(result, nil)
}
