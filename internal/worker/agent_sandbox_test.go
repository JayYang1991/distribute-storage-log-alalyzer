package worker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestWorkerSandboxEndpointsAuthAndPathGuard(t *testing.T) {
	dataDir := t.TempDir()
	extractDir := filepath.Join(dataDir, "users", "u1", "extracted", "arc-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "app.log"), []byte("line1\nline2 ERROR boom\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ag := NewAgent(&config.Config{
		NodeName:     "w1",
		Port:         9001,
		DataDir:      dataDir,
		ClusterToken: "secret-tok",
	})
	mux := http.NewServeMux()
	ag.registerSandboxRoutes(mux)

	// 1. Unauthorized must fail with 401
	req := httptest.NewRequest(http.MethodGet, "/api/worker/storage/sandbox/status", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cluster token, got %d", rec.Code)
	}

	// 2. Authorized read-lines with escaped extract_path must fail with 403
	body, _ := json.Marshal(model.SandboxReadLinesRequest{
		ExtractPath: "/etc",
		File:        "passwd",
		StartLine:   1,
		EndLine:     5,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/worker/storage/sandbox/read-lines", bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", "secret-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for escaped extract_path, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Authorized read-lines within archive succeeds
	body, _ = json.Marshal(model.SandboxReadLinesRequest{
		ExtractPath: extractDir,
		File:        "app.log",
		StartLine:   2,
		EndLine:     2,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/worker/storage/sandbox/read-lines", bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", "secret-tok")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp model.SandboxReadLinesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Content != "line2 ERROR boom" {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
}
