package diagnosisclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSubmitAnalysisArtifactWithOptions(t *testing.T) {
	var mu sync.Mutex
	var lastPrep model.AnalysisArtifactPrepareRequest
	uploaded := map[string][]byte{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/artifacts/prepare"):
			var req model.AnalysisArtifactPrepareRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			lastPrep = req
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"artifact_id": "art-test-1",
				"artifact": model.AnalysisArtifact{
					ID:          "art-test-1",
					JobID:       req.JobID,
					RunID:       req.RunID,
					Filename:    req.Filename,
					FileType:    req.FileType,
					Description: req.Description,
					Status:      "prepared",
				},
			})
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/artifacts/art-test-1/content"):
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			uploaded["art-test-1"] = data
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "uploaded"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/artifacts/art-test-1/finalize"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"artifact_id":        "art-test-1",
				"status":             "finalized",
				"download_url":       "/api/diagnosis/jobs/job-1/artifacts/art-test-1/download",
				"share_download_url": "https://logs.example.com/api/diagnosis/jobs/job-1/artifacts/art-test-1/download?share=sh_abc",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base := t.TempDir()
	ws := &TaskWorkspace{
		JobID:        "job-1",
		RunID:        "run-1",
		OutputsDir:   filepath.Join(base, "outputs"),
		WorkspaceDir: filepath.Join(base, "workspace"),
	}
	if err := os.MkdirAll(ws.OutputsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.WorkspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	broker := NewTaskBroker(&Client{ManagerURL: srv.URL, Token: "tok", HTTP: srv.Client()}, ws)

	// 1. File in outputs/
	if err := os.WriteFile(filepath.Join(ws.OutputsDir, "latency.csv"), []byte("a,b\n1,2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	art1, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename:    "latency.csv",
		Description: "延迟统计 CSV",
	})
	if err != nil {
		t.Fatalf("upload outputs file failed: %v", err)
	}
	if art1.DownloadURL == "" || !strings.Contains(art1.ShareDownloadURL, "?share=sh_abc") || lastPrep.FileType != "table" || lastPrep.Description != "延迟统计 CSV" {
		t.Fatalf("unexpected artifact1=%+v prep=%+v", art1, lastPrep)
	}

	// 2. File in workspace/ via SourcePath
	if err := os.WriteFile(filepath.Join(ws.WorkspaceDir, "analysis.py"), []byte("print('hi')\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename:   "analysis.py",
		SourcePath: "analysis.py",
	}); err != nil {
		t.Fatalf("upload workspace file failed: %v", err)
	}
	if string(uploaded["art-test-1"]) != "print('hi')\n" || lastPrep.FileType != "script" {
		t.Fatalf("unexpected workspace upload: %q type=%q", string(uploaded["art-test-1"]), lastPrep.FileType)
	}

	// 3. Inline UTF-8 content
	if _, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename:    "report.md",
		Description: "排查总结报告",
		Content:     "# Report\n",
	}); err != nil {
		t.Fatalf("upload inline utf-8 failed: %v", err)
	}
	if string(uploaded["art-test-1"]) != "# Report\n" || lastPrep.FileType != "report" {
		t.Fatalf("unexpected inline utf-8 upload")
	}

	// 4. Inline base64 content
	raw := []byte{0x01, 0x02, 0x03, 0xff}
	if _, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename:        "chart.png",
		Content:         base64.StdEncoding.EncodeToString(raw),
		ContentEncoding: "base64",
	}); err != nil {
		t.Fatalf("upload inline base64 failed: %v", err)
	}
	if string(uploaded["art-test-1"]) != string(raw) || lastPrep.FileType != "chart" {
		t.Fatalf("unexpected inline base64 upload")
	}

	// 5. Reject path traversal and symlinks
	if _, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename:   "escape.txt",
		SourcePath: "../escape.txt",
	}); err == nil {
		t.Fatal("expected traversal rejection")
	}
	target := filepath.Join(base, "outside.txt")
	_ = os.WriteFile(target, []byte("secret"), 0600)
	_ = os.Symlink(target, filepath.Join(ws.OutputsDir, "link.txt"))
	if _, err := broker.SubmitAnalysisArtifactWithOptions(context.Background(), SubmitAnalysisArtifactOptions{
		Filename: "link.txt",
	}); err == nil {
		t.Fatal("expected symlink rejection")
	}
}
