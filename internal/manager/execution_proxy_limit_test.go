package manager

import (
	"context"
	"dist-log-analyzer/internal/model"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecutionProxy_OutputBudgetAllowsUpTo1280KB(t *testing.T) {
	s := &Server{
		modelProxyRequests: make(map[string]*modelProxyRequest),
	}

	largeOutput := strings.Repeat("A", 1200000) // 1.2 MB > 512 KB, but <= 1.28 MB

	rt := model.DiagnosisRuntime{
		ID:         "test-rt",
		Approved:   true,
		ModelProxy: true,
	}

	reqID := "test-model-req-1"
	req := &modelProxyRequest{
		runtimeID: rt.ID,
		claimed:   true,
		ctx:       context.Background(),
		response:  make(chan modelProxyResponse, 1),
	}
	s.modelProxyRequests[reqID] = req

	w := httptest.NewRecorder()
	body := `{"request_id":"` + reqID + `","text":"` + largeOutput + `"}`
	r := httptest.NewRequest(http.MethodPost, "/api/diagnosis/execution-model/complete", strings.NewReader(body))

	s.handleExecutionModelComplete(w, r, rt)

	if w.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200 for 1.2MB output within 1.28MB limit, got HTTP %d: %s", w.Code, w.Body.String())
	}
}

