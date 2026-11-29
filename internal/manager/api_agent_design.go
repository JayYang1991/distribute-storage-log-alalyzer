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
		Description string                     `json:"description"`
		Executor    string                     `json:"executor"`
		Current     diagnosis.AgentDesignDraft `json:"current"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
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
	process := newDesignProcess(w, r)
	opts := diagnosis.DesignOptions{
		MaxRepairAttempts: 2,
		Executor:          body.Executor,
	}
	result, err := diagnosis.DesignAgentWithOptions(ctx, body.Description, body.Current, cfg, opts, process.completion(diagnosis.AgentDesignAssistants(), func(ctx context.Context, system, prompt string) (string, error) {
		answer, _, err := s.aiSvc.CompleteDiagnosis(ctx, u.Username, system, prompt)
		return answer, err
	}))
	if err != nil {
		process.finish(result, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "design_agent", "", "Agent 设计与审核", result.Review.Summary, "success", "", 0)
	process.finish(result, nil)
}
