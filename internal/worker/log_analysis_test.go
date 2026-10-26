package worker

import (
	"bytes"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/logdata"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerCompleteLogAnalysisAndDataset(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "storage.log")
	_ = os.WriteFile(input, []byte("2026-10-25 10:00:00 [ERROR] first\n2026-10-25 10:00:01 [INFO] recovered\n"), 0600)
	a := NewAgent(&config.Config{DataDir: root, ClusterToken: "cluster"})
	body, _ := json.Marshal(map[string]any{"extract_path": root, "file": "storage.log", "scope": "owner/archive", "options": logdata.ScanOptions{}})
	req := httptest.NewRequest("POST", "/api/worker/tasks/log-analysis", bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", "cluster")
	w := httptest.NewRecorder()
	a.handleLogAnalysis(w, req)
	var result struct {
		Result logdata.ScanResult `json:"result"`
		Key    string             `json:"result_key"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &result); e != nil || w.Code != 200 || !result.Result.MatchCountExact || result.Result.MatchCount != 2 {
		t.Fatalf("worker scan %d %s %v", w.Code, w.Body, e)
	}
	req = httptest.NewRequest("GET", "/api/worker/tasks/log-analysis?id="+result.Key, nil)
	req.Header.Set("X-Cluster-Token", "cluster")
	w = httptest.NewRecorder()
	a.handleLogAnalysis(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
}
