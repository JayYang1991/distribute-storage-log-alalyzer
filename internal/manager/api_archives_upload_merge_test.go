package manager

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func buildTestZipBytes(t *testing.T, filename, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(filename)
	if err != nil {
		t.Fatalf("zip create %s failed: %v", filename, err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatalf("zip write %s failed: %v", filename, err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close failed: %v", err)
	}
	return buf.Bytes()
}

func TestPreserveSingleArchiveExtension(t *testing.T) {
	cases := []struct {
		override string
		orig     string
		want     string
	}{
		{"group_123.tar.gz", "part1.zip", "group_123.zip"},
		{"group_123.tar.gz", "part1.7z", "group_123.7z"},
		{"group_123.tar.gz", "part1.tar.gz", "group_123.tar.gz"},
		{"group_123", "part1.zip", "group_123.zip"},
		{"group_123.zip", "part1.zip", "group_123.zip"},
	}
	for _, tc := range cases {
		if got := preserveSingleArchiveExtension(tc.override, tc.orig); got != tc.want {
			t.Errorf("preserveSingleArchiveExtension(%q, %q) = %q, want %q", tc.override, tc.orig, got, tc.want)
		}
	}
}

func TestUploadMergeMultipleZipsWithTarGzArchiveName(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	srv.cfg.DataDir = t.TempDir()

	var receivedFilename string
	var receivedBytes []byte
	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		receivedFilename = r.FormValue("filename")
		f, fh, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		if receivedFilename == "" {
			receivedFilename = fh.Filename
		}
		data, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		receivedBytes = data
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"archive_id":   r.FormValue("archive_id"),
			"filename":     receivedFilename,
			"total_files":  2,
			"total_lines":  2,
			"health_score": 100,
			"status":       "ready",
		})
	}))
	defer workerSrv.Close()

	host, portStr, err := net.SplitHostPort(strings.TrimPrefix(workerSrv.URL, "http://"))
	if err != nil {
		t.Fatalf("SplitHostPort failed: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("Atoi port failed: %v", err)
	}
	_ = st.SaveNode(&model.Node{
		ID:            "w-merge-test",
		Name:          "Worker Merge Test",
		Role:          "worker",
		IP:            host,
		Port:          port,
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskTotalMB: 100000,
			DiskFreeMB:  50000,
			DiskUsedMB:  50000,
		},
	})

	u := &model.User{Username: "alice", Role: model.RoleAdmin, Status: "active"}
	if err := st.SaveUser(u); err != nil {
		t.Fatalf("SaveUser failed: %v", err)
	}

	const wantName = "XXXX_1048023425588847249_dig_00609205.tar.gz"
	zipA := buildTestZipBytes(t, "a.log", "hello from zip A\n")
	zipB := buildTestZipBytes(t, "b.log", "hello from zip B\n")

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("archive_name", wantName); err != nil {
		t.Fatalf("WriteField failed: %v", err)
	}
	if err := mw.WriteField("tags", "merge-zip-test"); err != nil {
		t.Fatalf("WriteField tags failed: %v", err)
	}
	for _, item := range []struct {
		name string
		data []byte
	}{
		{"part1.zip", zipA},
		{"part2.zip", zipB},
	} {
		fw, err := mw.CreateFormFile("files", item.name)
		if err != nil {
			t.Fatalf("CreateFormFile %s failed: %v", item.name, err)
		}
		if _, err := fw.Write(item.data); err != nil {
			t.Fatalf("Write %s failed: %v", item.name, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/archives/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.handleUploadArchiveForUser(rec, req, u, false, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	if receivedFilename != wantName {
		t.Fatalf("worker received filename %q, want %q", receivedFilename, wantName)
	}
	if len(receivedBytes) < 2 || receivedBytes[0] != 0x1f || receivedBytes[1] != 0x8b {
		t.Fatalf("merged archive %q does not have gzip header; first bytes=%x", receivedFilename, receivedBytes[:min(4, len(receivedBytes))])
	}

	tmpDir := t.TempDir()
	mergedPath := filepath.Join(tmpDir, wantName)
	if err := os.WriteFile(mergedPath, receivedBytes, 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	outDir := filepath.Join(tmpDir, "extracted")
	if err := worker.ExtractOneArchive(mergedPath, outDir); err != nil {
		t.Fatalf("ExtractOneArchive failed on merged tar.gz: %v", err)
	}
	for _, logFile := range []string{"a.log", "b.log"} {
		if _, err := os.Stat(filepath.Join(outDir, logFile)); err != nil {
			t.Fatalf("expected extracted file %s missing: %v", logFile, err)
		}
	}
}
