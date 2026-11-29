package manager

import (
	"context"
	"net/http"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) handleAgentDesign(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method == http.MethodGet {
		diagnosisJSON(w, http.StatusOK, diagnosis.AgentDesignAssistants())
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Description    string                     `json:"description"`
		Executor       string                     `json:"executor"`
		RefinementNote string                     `json:"refinement_note"`
		Current        diagnosis.AgentDesignDraft `json:"current"`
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
		http.Error(w, "请先配置并启用 AI 模型", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	archiveFiles, code, err := s.resolveDesignArchiveFiles(ctx, u, body.ArchiveID)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	process := newDesignProcess(w, r)
	opts := diagnosis.DesignOptions{
		MaxRepairAttempts: 2,
		Executor:          body.Executor,
		RefinementNote:    body.RefinementNote,
		SampleLog:         body.SampleLog,
		ArchiveFiles:      archiveFiles,
		EnableDryRun:      body.EnableDryRun,
	}
	result, err := diagnosis.DesignAgentWithOptions(ctx, body.Description, body.Current, cfg, opts, process.streamCompletionWithModel(diagnosis.AgentDesignAssistants(), s.buildDesignStreamExecutor(u, body.designRoutingOptions)))
	if err != nil {
		process.finish(result, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "design_agent", "", "Agent 设计与审核", result.Review.Summary, "success", "", 0)
	process.finish(result, nil)
}
