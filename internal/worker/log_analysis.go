package worker

import (
	"dist-log-analyzer/internal/logdata"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (a *Agent) handleLogAnalysis(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}
	dir := filepath.Join(a.cfg.DataDir, "log-analysis-v1")
	if r.Method == "GET" {
		file, e := logdata.ResultPath(dir, r.URL.Query().Get("id"))
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		f, e := os.Open(file)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		i, e := f.Stat()
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		http.ServeContent(w, r, i.Name(), i.ModTime(), f)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var req struct {
		ExtractPath string              `json:"extract_path"`
		File        string              `json:"file"`
		Scope       string              `json:"scope"`
		Options     logdata.ScanOptions `json:"options"`
	}
	if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	full, e := a.isSafeStoragePath(req.ExtractPath, req.File)
	if e != nil {
		http.Error(w, e.Error(), 403)
		return
	}
	i, e := os.Stat(full)
	if e != nil {
		http.Error(w, e.Error(), 404)
		return
	}
	version := fmt.Sprintf("%d-%d", i.Size(), i.ModTime().UnixNano())
	result, path, e := logdata.RunCached(r.Context(), full, dir, req.Scope+"\x00"+full+"\x00"+version, req.Options)
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "result_key": strings.TrimSuffix(filepath.Base(path), ".jsonl"), "source_version": version})
}
