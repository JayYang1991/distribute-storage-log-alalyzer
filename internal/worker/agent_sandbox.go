package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/sandbox"
)

const maxSandboxImageUploadBytes = int64(2 << 30) // 2 GiB safety limit

func (a *Agent) sandboxManager() *sandbox.Manager {
	if a.sandboxMgr != nil {
		return a.sandboxMgr
	}
	dataDir := ""
	nodeName := ""
	if a.cfg != nil {
		dataDir = a.cfg.DataDir
		nodeName = a.cfg.NodeName
	}
	a.sandboxMgr = sandbox.NewManager(sandbox.Config{
		DataDir:      dataDir,
		NodeName:     nodeName,
		DefaultImage: os.Getenv("DLA_SANDBOX_IMAGE"),
	})
	return a.sandboxMgr
}

func (a *Agent) registerSandboxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/worker/storage/sandbox/status", a.handleSandboxStatus)
	mux.HandleFunc("/api/worker/storage/sandbox/push", a.handleSandboxPush)
	mux.HandleFunc("/api/worker/storage/sandbox/exec", a.handleSandboxExec)
	mux.HandleFunc("/api/worker/storage/sandbox/pull", a.handleSandboxPull)
	mux.HandleFunc("/api/worker/storage/sandbox/cleanup", a.handleSandboxCleanup)
	mux.HandleFunc("/api/worker/storage/sandbox/read-lines", a.handleSandboxReadLines)
	mux.HandleFunc("/api/worker/storage/sandbox/image/import", a.handleSandboxImageImport)
}

func (a *Agent) startSandboxReaper(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.sandboxMgr != nil {
				a.sandboxMgr.ReapIdle(ctx)
			}
		}
	}
}

func (a *Agent) cachedSandboxStatus(ctx context.Context) *model.SandboxStatus {
	a.sandboxStatusMu.Lock()
	defer a.sandboxStatusMu.Unlock()
	if a.sandboxStatusCache != nil && time.Since(a.sandboxStatusCache.UpdatedAt) < 30*time.Second {
		cp := *a.sandboxStatusCache
		return &cp
	}
	st := a.sandboxManager().Status(ctx)
	a.sandboxStatusCache = &st
	cp := st
	return &cp
}

func (a *Agent) invalidateSandboxStatus() {
	a.sandboxStatusMu.Lock()
	a.sandboxStatusCache = nil
	a.sandboxStatusMu.Unlock()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *Agent) handleSandboxStatus(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	st := a.sandboxManager().Status(r.Context())
	a.sandboxStatusMu.Lock()
	a.sandboxStatusCache = &st
	a.sandboxStatusMu.Unlock()
	writeJSON(w, http.StatusOK, st)
}

func (a *Agent) handleSandboxPush(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxPushRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}
	if req.ExtractPath != "" {
		if _, err := a.isSafeStoragePath(req.ExtractPath, "."); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
	}
	resp, err := a.sandboxManager().Push(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleSandboxExec(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxExecRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}
	safeExtract, err := a.isSafeStoragePath(req.ExtractPath, ".")
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	req.ExtractPath = safeExtract

	resp, err := a.sandboxManager().Exec(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleSandboxPull(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxPullRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}
	resp, err := a.sandboxManager().Pull(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleSandboxCleanup(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxCleanupRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}
	if err := a.sandboxManager().Cleanup(r.Context(), req.RunID); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "run_id": req.RunID})
}

func (a *Agent) handleSandboxReadLines(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxReadLinesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
		return
	}
	safeExtract, err := a.isSafeStoragePath(req.ExtractPath, ".")
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	resp, err := a.sandboxManager().ReadLines(safeExtract, req.File, req.StartLine, req.EndLine)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleSandboxImageImport(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	expectedSHA := strings.TrimSpace(r.Header.Get("X-Image-SHA256"))
	if expectedSHA == "" {
		expectedSHA = strings.TrimSpace(r.URL.Query().Get("sha256"))
	}

	tmpDir := filepath.Join(a.cfg.DataDir, "sandbox-runtime", "tmp")
	if a.cfg.DataDir == "" {
		tmpDir = os.TempDir()
	}
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tmpFile, err := os.CreateTemp(tmpDir, "sandbox-img-*.tar.gz")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	var src io.Reader = r.Body
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, fmt.Sprintf("invalid multipart body: %v", err), http.StatusBadRequest)
			return
		}
		found := false
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if part.FormName() == "file" {
				src = part
				found = true
				break
			}
			_ = part.Close()
		}
		if !found {
			http.Error(w, "missing multipart file field", http.StatusBadRequest)
			return
		}
	}

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(src, maxSandboxImageUploadBytes+1))
	if err != nil {
		http.Error(w, fmt.Sprintf("stream write failed: %v", err), http.StatusInternalServerError)
		return
	}
	if written > maxSandboxImageUploadBytes {
		http.Error(w, "sandbox image archive exceeds 2 GiB limit", http.StatusRequestEntityTooLarge)
		return
	}
	if err := tmpFile.Close(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actualSHA) {
		http.Error(w, fmt.Sprintf("sha256 mismatch: expected %s, got %s", expectedSHA, actualSHA), http.StatusBadRequest)
		return
	}

	resp, err := a.sandboxManager().ImportImage(r.Context(), tmpPath, expectedSHA)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.invalidateSandboxStatus()
	writeJSON(w, http.StatusOK, resp)
}
