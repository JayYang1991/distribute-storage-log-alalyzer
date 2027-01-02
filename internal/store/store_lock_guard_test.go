package store

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestStoreClosedDBGuardForEmbeddingAndSandbox(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	s.mu.Lock()
	s.db = nil
	s.mu.Unlock()

	checks := []struct {
		name string
		fn   func() error
	}{
		{"SaveEmbeddingModel", func() error { return s.SaveEmbeddingModel(&model.EmbeddingModelAsset{ID: "m1"}) }},
		{"GetEmbeddingModel", func() error { _, err := s.GetEmbeddingModel("m1"); return err }},
		{"ListEmbeddingModels", func() error { _, err := s.ListEmbeddingModels(); return err }},
		{"DeleteEmbeddingModel", func() error { return s.DeleteEmbeddingModel("m1") }},
		{"SaveTEIDeployment", func() error { return s.SaveTEIDeployment(&model.TEIDeployment{ID: "d1"}) }},
		{"GetTEIDeployment", func() error { _, err := s.GetTEIDeployment("d1"); return err }},
		{"ListTEIDeployments", func() error { _, err := s.ListTEIDeployments(); return err }},
		{"DeleteTEIDeployment", func() error { return s.DeleteTEIDeployment("d1") }},
		{"SaveSandboxImage", func() error { return s.SaveSandboxImage(&model.SandboxImageRecord{ID: "i1"}) }},
		{"GetSandboxImage", func() error { _, err := s.GetSandboxImage("i1"); return err }},
		{"ListSandboxImages", func() error { _, err := s.ListSandboxImages(); return err }},
		{"DeleteSandboxImage", func() error { return s.DeleteSandboxImage("i1") }},
		{"SetDefaultSandboxImage", func() error { _, err := s.SetDefaultSandboxImage("i1"); return err }},
		{"UpdateSandboxImageNodeStatus", func() error {
			return s.UpdateSandboxImageNodeStatus("i1", "n1", model.SandboxImageNodeStatus{Status: "ready"})
		}},
	}

	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil || !strings.Contains(err.Error(), "database is closed") {
				t.Fatalf("%s on nil db: want 'database is closed' error, got %v", tc.name, err)
			}
		})
	}
}
