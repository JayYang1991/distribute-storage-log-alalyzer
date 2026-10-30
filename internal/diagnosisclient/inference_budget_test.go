package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteBudgetFailurePreservesReasonAndRedactsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		fmt.Fprint(w, model.ErrInferenceBudget.Error()+": task call limit reached secret-token")
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "secret-token"}
	ctx := c.inferenceContext(context.Background(), diagnosis.Task{JobID: "job", Run: model.DiagnosisRun{ID: "run"}, ExecutionCapabilities: diagnosis.TaskExecutionCapabilities{ContextProtocolVersion: 3}})
	err := aicontext.ReserveInference(ctx, model.InferenceReservation{InputTokens: 1, OutputTokens: 1})
	if !aicontext.IsPersistence(err) || !model.IsInferenceBudgetError(err) || !strings.Contains(err.Error(), "task call limit") || strings.Contains(err.Error(), "secret-token") {
		t.Fatal(err)
	}
}
