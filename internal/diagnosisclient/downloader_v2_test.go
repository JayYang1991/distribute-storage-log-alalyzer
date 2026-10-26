package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLargeDownloadResumesAndReusesVersionedCache(t *testing.T) {
	content := strings.Repeat("log line\n", 1000)
	hash := sha256.Sum256([]byte(content))
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(content)))
			fmt.Fprint(w, content[:100])
			return
		}
		if r.Header.Get("Range") != "bytes=100-" {
			t.Errorf("did not resume: %s", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 100-%d/%d", len(content)-1, len(content)))
		w.WriteHeader(206)
		fmt.Fprint(w, content[100:])
	}))
	defer server.Close()
	c := &Client{ManagerURL: server.URL, Token: "credential"}
	base := t.TempDir()
	ws, e := NewTaskWorkspace(base, "r", "j", "i", "run1")
	if e != nil {
		t.Fatal(e)
	}
	m := model.MaterializationManifest{Owner: "alice", ArchiveID: "arc", FileID: "a.log", MaterializationID: "m1", ContentSHA256: hex.EncodeToString(hash[:]), ContentSize: int64(len(content)), SourceVersion: "v1", LocalRelativePath: "inputs/a.log"}
	path, e := NewDownloader(c).Download(context.Background(), ws, m)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(path)
	if string(b) != content || calls != 2 {
		t.Fatal("download corrupted or not resumed", calls)
	}
	ws2, _ := NewTaskWorkspace(base, "r", "j2", "i", "run2")
	m.MaterializationID = "m2"
	if _, e = NewDownloader(c).Download(context.Background(), ws2, m); e != nil || calls != 2 {
		t.Fatal("redownloaded verified input", e, calls)
	}
	// A task's copy cannot corrupt another task or the cache.
	_ = os.Chmod(path, 0600)
	_ = os.WriteFile(path, []byte("mutated"), 0600)
	b, _ = os.ReadFile(filepath.Join(ws2.RootDir, m.LocalRelativePath))
	if string(b) != content {
		t.Fatal("shared writable task input")
	}
}
