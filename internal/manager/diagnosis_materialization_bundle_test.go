package manager

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisMaterializationBundle(t *testing.T) {
	s, symptom := diagnosisServer(t)

	// 1. Provision & approve runtime
	created := seedLegacyRuntime(t, s, "Bundle Test Runtime")
	w := diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve runtime: %d %s", w.Code, w.Body)
	}

	regPayload := map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.0.0",
		"agents": []model.DiagnosisCapability{
			{ID: "cmd-exec", Name: "Host Native", Kind: "command", Available: true},
		},
		"host_capability": &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
			HostNative:       true,
			OS:               "linux",
			Arch:             "amd64",
			CanCleanup:       true,
			MaxConcurrency:   2,
		},
	}
	w = diagnosisRequest(s, "POST", "client/register", created.Token, regPayload)
	if w.Code != 200 {
		t.Fatalf("register runtime: %d %s", w.Code, w.Body)
	}

	// 2. Add extra component files to the archive ExtractPath
	arc, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatalf("get archive: %v", err)
	}
	_ = os.WriteFile(filepath.Join(arc.ExtractPath, "osd.1.log"), []byte("2026-11-10 10:00:00 [ERROR] osd.1 disk read timeout\n"), 0600)
	_ = os.WriteFile(filepath.Join(arc.ExtractPath, "osd.2.log"), []byte("2026-11-10 10:00:05 [WARN] osd.2 peer heartbeat delay\n"), 0600)

	// 3. Setup diagnosis job
	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Expert", Executor: "remote", ExecutorID: "cmd-exec", RuntimeIDs: []string{created.Runtime.ID}, Instructions: "inspect storage"},
		},
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"storage.log", "osd.1.log", "osd.2.log"},
				},
			},
		},
		SREAgentID: "expert",
	}
	if err := s.store.SaveDiagnosisConfig(diagCfg); err != nil {
		t.Fatal(err)
	}

	w = diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    symptom,
		"priority":   1,
	})
	if w.Code != 201 {
		t.Fatalf("create job: %d %s", w.Code, w.Body)
	}
	var jobCreated map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &jobCreated); err != nil {
		t.Fatal(err)
	}
	jobID := jobCreated["id"].(string)

	// Claim task
	w = diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if w.Code != 200 {
		t.Fatalf("claim: %d %s", w.Code, w.Body)
	}
	var task struct {
		JobID string             `json:"job_id"`
		Run   model.DiagnosisRun `json:"run"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	runID := task.Run.ID

	// 4. Request bundle materialization
	bundleReq := model.MaterializationBundleRequest{
		JobID:          jobID,
		RunID:          runID,
		Component:      "storage",
		Files:          []string{"osd.1.log", "osd.2.log"},
		MaxTotalBytes:  10 << 20,
		MaxSingleBytes: 5 << 20,
	}

	w = diagnosisRequest(s, "POST", "client/materializations/bundle", created.Token, bundleReq)
	if w.Code != 200 {
		t.Fatalf("bundle request failed: %d %s", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("expected application/gzip, got %s", ct)
	}

	// 5. Decompress and verify tarball contents
	gzr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("gzip reader failed: %v", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)

	foundFiles := make(map[string]string)
	var bundleManifest *model.MaterializationBundleManifest

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read tar entry %s: %v", hdr.Name, err)
		}
		if hdr.Name == "bundle-manifest.json" {
			var bm model.MaterializationBundleManifest
			if err := json.Unmarshal(content, &bm); err != nil {
				t.Fatalf("unmarshal bundle manifest: %v", err)
			}
			bundleManifest = &bm
		} else {
			foundFiles[hdr.Name] = string(content)
		}
	}

	if bundleManifest == nil {
		t.Fatal("bundle-manifest.json missing from tarball")
	}
	if len(bundleManifest.Entries) != 2 {
		t.Fatalf("expected 2 manifest entries, got %d", len(bundleManifest.Entries))
	}
	if len(foundFiles) != 2 {
		t.Fatalf("expected 2 files extracted, got %d", len(foundFiles))
	}

	// Verify entries were saved to job.Materializations
	refreshed, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		t.Fatalf("get diagnosis: %v", err)
	}
	for _, entry := range bundleManifest.Entries {
		rec, ok := refreshed.Materializations[entry.MaterializationID]
		if !ok || rec.Status != "available" {
			t.Fatalf("materialization %s missing or status %s", entry.MaterializationID, rec.Status)
		}
		if !strings.Contains(rec.Manifest.FileID, "osd.") {
			t.Fatalf("unexpected fileID in manifest: %s", rec.Manifest.FileID)
		}
	}
}
