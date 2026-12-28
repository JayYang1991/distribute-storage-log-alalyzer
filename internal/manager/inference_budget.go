package manager

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"time"
)

func (s *Server) inferenceContext(ctx context.Context, job, run, runtime string) context.Context {
	return aicontext.WithRequiredCapabilities(aicontext.WithInferenceLedger(ctx, aicontext.InferenceLedger{
		Reserve: func(ctx context.Context, request model.InferenceReservation) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return s.store.UpdateDiagnosisBatched(job, func(j *model.DiagnosisJob) error {
				if _, err := diagnosis.ActiveRun(j, run, runtime, time.Now()); err != nil {
					return err
				}
				return model.ReserveInference(j, request, time.Now())
			})
		},
		Failed: func(ctx context.Context, id string) error {
			return s.recordContextModelFailure(ctx, job, run, runtime, id)
		},
		Allowed: func(ctx context.Context, id string) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			j, err := s.store.GetDiagnosis(job)
			if err != nil {
				return false, err
			}
			if _, err = diagnosis.ActiveRun(j, run, runtime, time.Now()); err != nil {
				return false, err
			}
			if j.InferenceBudget != nil {
				for _, failed := range j.InferenceBudget.ContextFailedModels {
					if failed == id {
						return false, nil
					}
				}
			}
			return true, nil
		},
	}), "platform_json")
}
func (s *Server) recordContextModelFailure(ctx context.Context, job, run, runtime, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(id) > 600 {
		return fmt.Errorf("invalid capacity failure key")
	}
	return s.store.UpdateDiagnosis(job, func(j *model.DiagnosisJob) error {
		if _, err := diagnosis.ActiveRun(j, run, runtime, time.Now()); err != nil {
			return err
		}
		if j.InferenceBudget == nil {
			j.InferenceBudget = &model.InferenceBudgetState{}
		}
		for _, failed := range j.InferenceBudget.ContextFailedModels {
			if failed == id {
				return nil
			}
		}
		values := j.InferenceBudget.ContextFailedModels
		if len(values) >= 64 {
			values = values[len(values)-63:]
		}
		j.InferenceBudget.ContextFailedModels = append(values, id)
		return nil
	})
}
