package diagnosis

import (
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"fmt"
)

const OperationJournalVersion = 2
const InferenceBudgetVersion = 3
const ContextProtocolVersion = InferenceBudgetVersion

func LocalToolNeedsJournal(name string) bool {
	switch name {
	case "request_log_materialization", "register_local_evidence", "register_remote_evidence", "submit_analysis_artifact":
		return true
	}
	return false
}

func validateOperationCompletion(j *model.DiagnosisJob, issue *model.DiagnosisIssue, f model.DiagnosisFinding) error {
	if issue.Kind == "synthesis" || (j.Kind == "squad" && issue.Kind == "squad_leader" && (normalizeWorkflowAction(f.WorkflowAction) == "complete" || normalizeWorkflowAction(f.WorkflowAction) == "dispatch")) {
		for _, stage := range j.Issues {
			if stage.UnverifiedOperations > 0 {
				return fmt.Errorf("%w: stage %s has unresolved operations", aicontext.ErrPersistence, stage.ID)
			}
		}
	}
	if issue.UnverifiedOperations > 0 {
		return fmt.Errorf("%w: %d operations require result verification", aicontext.ErrPersistence, issue.UnverifiedOperations)
	}
	return nil
}
