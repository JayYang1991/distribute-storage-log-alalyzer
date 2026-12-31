package manager

import (
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"encoding/json"
	"errors"
	"time"
)

// Client results are runtime observations, never automatically registered evidence.
func (s *Server) persistClientToolResult(jobID, runID, runtime string, req diagnosis.ToolRequest, output json.RawMessage, notExecuted bool, opErr string, operationKeys ...string) (string, error) {
	j, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return "", err
	}
	run, err := diagnosis.ActiveRun(j, runID, runtime, time.Now())
	if err != nil {
		return "", err
	}
	if notExecuted {
		// Client deterministically rejected the operation; unwind journal without saving result receipt
		if len(operationKeys) > 0 && operationKeys[0] != "" {
			err = s.store.FinishContextOperation(jobID, operationKeys[0], runID, "", opErr, true, s.operationValidator(runID, runtime, run.IssueID))
		}
		return "", err
	}
	switch req.Name {
	case "read_local_log_context", "run_log_analysis", "export_match_results", "request_log_materialization", "register_local_evidence", "register_remote_evidence", "submit_analysis_artifact":
	default:
		if !diagnosis.LocalToolNeedsJournal(req.Name) {
			return "", errors.New("unsupported local tool result")
		}
	}
	if !json.Valid(output) {
		return "", errors.New("invalid local tool JSON result")
	}
	request, _ := json.Marshal(req)
	ref := ""
	err = s.store.SaveContextResult(jobID, store.ContextResult{IssueID: run.IssueID, Tool: "client:" + req.Name, Request: string(request), Content: output}, func(job *model.DiagnosisJob, id string) error {
		active, e := diagnosis.ActiveRun(job, runID, runtime, time.Now())
		if e != nil {
			return e
		}
		issue := diagnosis.Issue(job, active.IssueID)
		receipt := model.DiagnosisToolReceipt{RunID: runID, Tool: "client:" + req.Name, Request: string(request), Result: string(output), ResultRef: id}
		if len(receipt.Result) > 1000 {
			receipt.Result = receipt.Result[:1000]
			receipt.Truncated = true
		}
		issue.ToolReceipts = append(issue.ToolReceipts, receipt)
		if len(issue.ToolReceipts) > 20 {
			issue.ToolReceipts = issue.ToolReceipts[len(issue.ToolReceipts)-20:]
		}
		ref = id
		return nil
	})
	if err == nil && len(operationKeys) > 0 && operationKeys[0] != "" {
		err = s.store.FinishContextOperation(jobID, operationKeys[0], runID, ref, "", false, s.operationValidator(runID, runtime, run.IssueID))
	}
	return ref, err
}
