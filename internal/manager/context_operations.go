package manager

import (
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"encoding/json"
	"fmt"
	"time"
)

func managedMutation(name string) bool {
	switch name {
	case "post_squad_message", "post_blackboard_event", "post_blackboard_hypothesis", "request_verification", "spawn_specialist_inquiry", "request_additional_evidence":
		return true
	}
	return false
}
func (s *Server) operationValidator(run, runtime, issue string) func(*model.DiagnosisJob) error {
	return func(job *model.DiagnosisJob) error {
		active, err := diagnosis.ActiveRun(job, run, runtime, time.Now())
		if err != nil {
			return err
		}
		if active.IssueID != issue {
			return store.ErrDiagnosisConflict
		}
		return nil
	}
}
func (s *Server) beginManagedOperation(job, issue, run, runtime string, req diagnosis.ToolRequest) (store.ContextOperation, bool, error) {
	request, err := json.Marshal(req)
	if err != nil {
		return store.ContextOperation{}, false, err
	}
	return s.store.BeginContextOperation(job, issue, run, req.Name, request, s.operationValidator(run, runtime, issue))
}
func (s *Server) replayManagedOperation(job, issue, ref string) (json.RawMessage, error) {
	result, err := s.store.ReadContextResult(job, issue, ref)
	if err != nil {
		return nil, fmt.Errorf("%w: completed operation result unavailable", aicontext.ErrPersistence)
	}
	output := json.RawMessage(result.Content)
	var object map[string]json.RawMessage
	if json.Unmarshal(output, &object) == nil && object != nil {
		object["_result_ref"], _ = json.Marshal(ref)
		output, _ = json.Marshal(object)
	}
	return output, nil
}

func (s *Server) beginClientOperation(jobID, runID, runtime string, req diagnosis.ToolRequest) (store.ContextOperation, bool, error) {
	if !diagnosis.LocalToolNeedsJournal(req.Name) {
		return store.ContextOperation{}, false, fmt.Errorf("local tool does not require an operation journal")
	}
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return store.ContextOperation{}, false, err
	}
	run, err := diagnosis.ActiveRun(job, runID, runtime, time.Now())
	if err != nil {
		return store.ContextOperation{}, false, err
	}
	task := diagnosis.MakeTask(job, *run)
	if diagnosis.FindTool(task.Tools, req.Name) == nil {
		return store.ContextOperation{}, false, fmt.Errorf("local tool is unavailable in this stage")
	}
	return s.beginManagedOperation(jobID, run.IssueID, runID, runtime, req)
}
