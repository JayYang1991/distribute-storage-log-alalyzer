package diagnosisclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestRegisterSkipsStorageInspectDuringVerifying(t *testing.T) {
	var sawStorage bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/register" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var payload map[string]interface{}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode register payload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, sawStorage = payload["storage"]
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.DiagnosisRuntime{ID: "rt-1", Approved: true})
	}))
	defer srv.Close()

	workDir := t.TempDir()
	c := &Client{
		ManagerURL: srv.URL,
		Token:      "tok",
		WorkDir:    workDir,
		Executors:  []Executor{{ID: "api", Kind: "api", ForwardOnly: true}},
		UpgradeReport: func() *model.ClientUpgradeReport {
			return &model.ClientUpgradeReport{ID: "up-1", Status: "verifying"}
		},
	}

	if _, err := c.Register(context.Background()); err != nil {
		t.Fatalf("Register during verifying failed: %v", err)
	}
	if sawStorage {
		t.Fatal("expected Register to skip InspectStorage while upgrade status is verifying")
	}

	c.UpgradeReport = func() *model.ClientUpgradeReport {
		return &model.ClientUpgradeReport{ID: "up-1", Status: "succeeded"}
	}
	if _, err := c.Register(context.Background()); err != nil {
		t.Fatalf("Register after verifying failed: %v", err)
	}
	if !sawStorage {
		t.Fatal("expected Register to include storage payload once verifying completes")
	}
}
