package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNativeFullAnalysisUploadsAllMatchesAndReusesComputation(t *testing.T) {
	content := strings.Repeat("2026-10-25 10:00:00 [ERROR] timeout\n", 60001) + "2026-10-25 10:00:01 [INFO] recovery\n"
	h := sha256.Sum256([]byte(content))
	requests, uploads := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/diagnosis/client/materializations":
			_ = json.NewEncoder(w).Encode(model.MaterializationManifest{MaterializationID: "m", JobID: "job", ArchiveID: "arc", FileID: "storage.log", SourceRelativePath: "storage.log", SourceVersion: "v1", ContentSHA256: hex.EncodeToString(h[:]), ContentSize: int64(len(content)), Complete: true, LocalRelativePath: "inputs/storage.log"})
		case strings.HasSuffix(r.URL.Path, "/materializations/m"):
			io.WriteString(w, "{}")
		case strings.HasSuffix(r.URL.Path, "/m/content"):
			requests++
			io.WriteString(w, content)
		case r.URL.Path == "/api/diagnosis/client/log-analyses":
			var payload struct {
				Result logdata.ScanResult `json:"result"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.Result.MatchCount != 60002 || !payload.Result.MatchCountExact {
				t.Errorf("not a full native scan: %+v", payload.Result)
			}
			_ = json.NewEncoder(w).Encode(model.LogAnalysisRecord{ID: "analysis-native", Result: payload.Result})
		case strings.HasSuffix(r.URL.Path, "/analysis-native"):
			uploads++
			scanner := json.NewDecoder(r.Body)
			n := 0
			for scanner.More() {
				var m logdata.LogMatch
				if e := scanner.Decode(&m); e != nil {
					t.Error(e)
					break
				}
				n++
			}
			if n != 60002 {
				t.Errorf("uploaded %d results", n)
			}
			io.WriteString(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := &Client{ManagerURL: server.URL, Token: "token"}
	ws, e := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if e != nil {
		t.Fatal(e)
	}
	broker := NewTaskBroker(c, ws)
	task := diagnosis.Task{JobID: "job", Run: model.DiagnosisRun{ID: "run"}}
	for i := 0; i < 2; i++ {
		raw, e := broker.runLogAnalysis(context.Background(), task, diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
		if e != nil {
			t.Fatal(e)
		}
		if !strings.Contains(string(raw), "native_client_reported") {
			t.Fatal(string(raw))
		}
	}
	for n := 0; n < 2; n++ {
		raw, e := broker.readLocalContext(context.Background(), task, diagnosis.ToolRequest{Name: "read_local_log_context", File: "storage.log", StartLine: 60002, Limit: 1})
		if e != nil || !strings.Contains(string(raw), "recovery") || !strings.Contains(string(raw), fmt.Sprintf(`"index_cache_hit":%t`, n == 1)) {
			t.Fatalf("indexed tail context %s %v", raw, e)
		}
	}
	if requests != 1 || uploads != 2 {
		t.Fatal("unexpected input downloads/result uploads", requests, uploads)
	}
	if _, e = broker.exportMatches("analysis-native"); e != nil {
		t.Fatal(e)
	}
}
