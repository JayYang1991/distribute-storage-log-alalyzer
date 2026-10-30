package manager

import (
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"net/http"
)

func (s *Server) handleContextOperations(w http.ResponseWriter, r *http.Request, parts []string, user *model.User) {
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	job, err := s.store.GetDiagnosis(parts[1])
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if user.Role != "admin" && job.Owner != user.Username {
		http.Error(w, "operation journal access denied", 403)
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("result_ref") != "" {
		issue := r.URL.Query().Get("issue_id")
		found := false
		for _, i := range job.Issues {
			if i.ID == issue {
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		result, e := s.store.ReadContextResult(job.ID, issue, r.URL.Query().Get("result_ref"))
		if e != nil {
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, map[string]any{"tool": result.Tool, "request": result.Request, "content": string(result.Content)})
		return
	}
	if r.Method == http.MethodGet {
		ops, e := s.store.ListContextOperations(job.ID)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, map[string]any{"operations": ops})
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	if user.Role != "admin" {
		http.Error(w, "administrator result verification required", 403)
		return
	}
	var body struct {
		Key       string          `json:"key"`
		Outcome   string          `json:"outcome"`
		ResultRef string          `json:"result_ref"`
		Reason    string          `json:"reason"`
		Proof     json.RawMessage `json:"proof,omitempty"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	err = s.store.ResolveContextOperation(job.ID, body.Key, body.Outcome, body.ResultRef, user.Username, body.Reason, body.Proof, func(current *model.DiagnosisJob) error {
		if current.ID != job.ID {
			return errors.New("job changed")
		}
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}
	s.RecordAuditLog(r, user, "diagnosis", "verify_operation", body.Key, job.ID, body.Outcome+": "+body.Reason, "success", "", 0)
	diagnosisJSON(w, 200, map[string]bool{"ok": true})
}
