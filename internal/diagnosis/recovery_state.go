package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"errors"
	"time"
)

func recoveryPhase(phase string) bool {
	switch phase {
	case "context_checkpoint_resume", "context_recovery", "native_context_recovery", "context_compaction", "context_resuming", "context_recovered", "context_recovery_failed":
		return true
	}
	return false
}
func recoveryTransition(i *model.DiagnosisIssue, run, phase string, now time.Time) error {
	action := ""
	switch phase {
	case "context_checkpoint_resume", "context_recovery", "native_context_recovery", "context_compaction":
		action = phase
	}
	if action != "" {
		if i.Recovery != nil && i.Recovery.RunID == run && i.Recovery.Action == action && i.Recovery.State == "prepared" {
			return nil
		}
		generation := 1
		if i.Recovery != nil {
			generation = i.Recovery.Generation + 1
		}
		i.Recovery = &model.DiagnosisRecovery{Version: 1, Generation: generation, State: "prepared", Action: action, RunID: run, StartedAt: now.UTC(), UpdatedAt: now.UTC()}
		return nil
	}
	if phase != "context_resuming" && phase != "context_recovered" && phase != "context_recovery_failed" {
		return nil
	}
	r := i.Recovery
	if r == nil || r.Version != 1 || r.RunID != run {
		return errors.New("recovery transition has no matching persisted preparation")
	}
	switch phase {
	case "context_resuming":
		if r.State != "prepared" && r.State != "resuming" {
			return errors.New("invalid recovery resume transition")
		}
		r.State = "resuming"
	case "context_recovered":
		if r.State != "resuming" && r.State != "running" {
			return errors.New("invalid recovery completion transition")
		}
		r.State = "running"
	case "context_recovery_failed":
		r.State = "paused"
		r.LastError = "model invocation failed during recovery"
	}
	r.UpdatedAt = now.UTC()
	return nil
}
func pauseRecovery(i *model.DiagnosisIssue, reason string, now time.Time) {
	if i.Recovery != nil {
		i.Recovery.State = "paused"
		i.Recovery.LastError = boundedText(reason, 2000)
		i.Recovery.UpdatedAt = now.UTC()
	}
}
