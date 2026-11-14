package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func TestBatch5_RemoteStructuredQuery(t *testing.T) {
	s, symptom := diagnosisServer(t)
	localDir := t.TempDir()

	// Prepare mock worker files
	traceContent := "2026-10-22 10:00:00.050 [storage] Dispatch req-remote-1 to disk\n2026-10-22 10:00:00.500 [storage] Retry req-remote-1 resend\n2026-10-22 10:00:01.000 [storage] Ack req-remote-1 done\n"
	timeLogContent := "2026-10-22 10:00:00.100 [storage] read latency=12ms\n2026-10-22 10:00:00.500 [storage] read latency=850ms\n"
	_ = os.WriteFile(filepath.Join(localDir, "trace.log"), []byte(traceContent), 0600)
	_ = os.WriteFile(filepath.Join(localDir, "storage.log"), []byte(timeLogContent), 0600)

	remoteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/worker/storage/files":
			_ = json.NewEncoder(w).Encode([]*model.LogFileItem{
				{RelativePath: "trace.log", Size: int64(len(traceContent))},
				{RelativePath: "storage.log", Size: int64(len(timeLogContent))},
			})
		case "/api/worker/storage/file-content":
			rel := r.URL.Query().Get("path")
			start, _ := strconv.Atoi(r.URL.Query().Get("start_line"))
			lines, more, actualStart, totalLines, err := worker.ReadFileLinesWithIndexAndStart(filepath.Join(localDir, rel), start, 100)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_path":   rel,
				"start_line":  actualStart,
				"line_count":  len(lines),
				"lines":       lines,
				"has_more":    more,
				"total_lines": totalLines,
			})
		case "/api/worker/storage/structured-query":
			var req worker.WorkerStructuredQueryRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			switch req.Tool {
			case "query_event_timeline":
				var cov worker.TimelineCoverage
				events, total, hasMore, err := worker.QueryEventTimelineWithCoverage(localDir, []string{req.File}, req.Query, req.StartTime, req.EndTime, req.Level, req.Offset, req.Limit, &cov)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total":             total,
					"offset":            req.Offset,
					"limit":             req.Limit,
					"has_more":          hasMore,
					"events":            events,
					"clock_sync_status": "unsynchronized_or_unknown",
					"coverage":          cov,
					"scan_complete":     true,
				})
			case "trace_request":
				res, err := worker.TraceRequestAggregator(localDir, []string{"trace.log"}, req.TraceID, req.Offset, req.Limit)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_ = json.NewEncoder(w).Encode(res)
			case "read_log_by_time":
				res, err := worker.ReadLogByTimeWorker(localDir, req.File, req.Timestamp, req.WindowSec, req.Limit)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_ = json.NewEncoder(w).Encode(res)
			case "aggregate_log_pattern":
				res, err := worker.AggregateLogPatternWorker(localDir, req.File, req.Pattern, req.GroupBy, req.MetricField, req.Aggregation, req.Limit)
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				_ = json.NewEncoder(w).Encode(res)
			default:
				http.Error(w, "unsupported tool", 400)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteServer.Close()

	u, _ := url.Parse(remoteServer.URL)
	port, _ := strconv.Atoi(u.Port())

	// Save remote archive in store
	remoteArch := &model.LogArchive{
		ID:              "remote-arch",
		Status:          "ready",
		ExtractPath:     localDir,
		StorageNodeIP:   u.Hostname(),
		StorageNodePort: port,
		StorageNodeID:   "worker-remote",
	}
	if err := s.store.SaveArchive(remoteArch); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		Agents:     []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}},
		Bindings:   []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}},
		SREAgentID: "expert",
	}
	j, err := diagnosis.NewJob("admin", remoteArch.ID, symptom, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatal("failed to claim task", err)
	}

	ctx := context.Background()

	// 1. Test remote query_event_timeline
	rawTL, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:  "query_event_timeline",
		File:  "storage.log",
		Level: "ALL",
	})
	if err != nil {
		t.Fatalf("remote query_event_timeline failed: %v", err)
	}
	var tlOut struct {
		Total  int                       `json:"total"`
		Events []diagnosis.TimelineEvent `json:"events"`
	}
	if err := json.Unmarshal(rawTL, &tlOut); err != nil {
		t.Fatalf("unmarshal timeline: %v", err)
	}
	if tlOut.Total == 0 || len(tlOut.Events) == 0 {
		t.Fatalf("expected timeline events from remote worker, got 0")
	}
	if tlOut.Events[0].EvidenceID == "" {
		t.Errorf("expected auto evidence_id for remote timeline event")
	}

	// 2. Test remote trace_request
	rawTrace, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:    "trace_request",
		File:    "trace.log",
		TraceID: "req-remote-1",
	})
	if err != nil {
		t.Fatalf("remote trace_request failed: %v", err)
	}
	var trOut diagnosis.RequestTraceResult
	if err := json.Unmarshal(rawTrace, &trOut); err != nil {
		t.Fatalf("unmarshal trace: %v", err)
	}
	if trOut.TraceID != "req-remote-1" || trOut.TotalHops != 3 {
		t.Errorf("expected 3 hops for req-remote-1, got %d", trOut.TotalHops)
	}
	if len(trOut.Stages) > 0 && trOut.Stages[0].EvidenceID == "" {
		t.Errorf("expected auto evidence_id for remote trace stage")
	}

	// 3. Test remote read_log_by_time
	rawByTime, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:      "read_log_by_time",
		File:      "storage.log",
		Timestamp: "2026-10-22 10:00:00.100",
		WindowSec: 10,
	})
	if err != nil {
		t.Fatalf("remote read_log_by_time failed: %v", err)
	}
	var byTimeOut struct {
		Details struct {
			MatchedLine int      `json:"matched_line"`
			Lines       []string `json:"lines"`
		} `json:"details"`
		Evidence []model.DiagnosisEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(rawByTime, &byTimeOut); err != nil {
		t.Fatalf("unmarshal read_log_by_time: %v", err)
	}
	if len(byTimeOut.Details.Lines) == 0 && len(byTimeOut.Evidence) == 0 {
		t.Errorf("expected lines from remote read_log_by_time, got 0")
	}

	// 4. Test remote aggregate_log_pattern
	rawAgg, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:        "aggregate_log_pattern",
		File:        "storage.log",
		Pattern:     `latency=(?P<lat>\d+)ms`,
		MetricField: "lat",
		GroupBy:     "lat",
	})
	if err != nil {
		t.Fatalf("remote aggregate_log_pattern failed: %v", err)
	}
	var aggOut struct {
		Details struct {
			TotalMatches int64 `json:"total_matches"`
			GroupCount   int   `json:"group_count"`
		} `json:"details"`
		Evidence []model.DiagnosisEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(rawAgg, &aggOut); err != nil {
		t.Fatalf("unmarshal aggregate_log_pattern: %v", err)
	}
	if aggOut.Details.TotalMatches != 2 {
		t.Errorf("expected 2 matches in remote aggregate_log_pattern, got %d", aggOut.Details.TotalMatches)
	}

	// 5. Test compare_baseline with remote archive
	baselineDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(baselineDir, "storage.log"), []byte("2026-10-22 10:00:00.100 [storage] read latency=10ms\n"), 0600)
	baseArch := &model.LogArchive{
		ID:          "baseline-arch",
		Status:      "ready",
		ExtractPath: baselineDir,
	}
	if err := s.store.SaveArchive(baseArch); err != nil {
		t.Fatal(err)
	}
	rawBL, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:              "compare_baseline",
		BaselineArchiveID: baseArch.ID,
		File:              "storage.log",
		BaselineFile:      "storage.log",
	})
	if err != nil {
		t.Fatalf("compare_baseline across remote/local failed: %v", err)
	}
	var blOut struct {
		ComparabilityVerified bool `json:"comparability_verified"`
	}
	if err := json.Unmarshal(rawBL, &blOut); err != nil {
		t.Fatalf("unmarshal compare_baseline: %v", err)
	}
	if !blOut.ComparabilityVerified {
		t.Errorf("expected comparability_verified to be true")
	}
}

func TestBatch6_PerfHotspotsAndLogKB(t *testing.T) {
	s, _ := diagnosisServer(t)

	// 1. Test query_perf_hotspots
	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath

	foldedData := `main;process;spinLock 120
main;process;computeHash 50
main;handle;readDisk 30
`
	_ = os.WriteFile(filepath.Join(dir, "storage.perf.folded"), []byte(foldedData), 0600)

	cfg := model.DiagnosisConfig{
		Agents:     []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}},
		Bindings:   []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}},
		SREAgentID: "expert",
	}
	j, err := diagnosis.NewJob("admin", "archive", "CPU 瓶颈与锁自旋", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatal("claim task failed", err)
	}

	ctx := context.Background()
	rawPerf, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:   "query_perf_hotspots",
		File:   "storage.perf.folded",
		TopK:   5,
		SortBy: "self",
	})
	if err != nil {
		t.Fatalf("query_perf_hotspots failed: %v", err)
	}

	var perfOut struct {
		TotalSamples int64                     `json:"total_samples"`
		TopFunctions []model.FlameGraphHotFunc `json:"top_functions"`
		EvidenceID   string                    `json:"evidence_id"`
	}
	if err := json.Unmarshal(rawPerf, &perfOut); err != nil {
		t.Fatalf("unmarshal perf hotspots: %v", err)
	}
	if perfOut.TotalSamples != 200 {
		t.Errorf("expected 200 samples, got %d", perfOut.TotalSamples)
	}
	if len(perfOut.TopFunctions) == 0 {
		t.Fatalf("expected top functions in perf hotspots")
	}
	if perfOut.TopFunctions[0].Name != "spinLock" {
		t.Errorf("expected top function to be spinLock, got %s", perfOut.TopFunctions[0].Name)
	}
	if perfOut.EvidenceID == "" {
		t.Errorf("expected auto evidence_id for top hotspot function")
	}

	// Verify evidence registered on job
	jFresh, _ := s.store.GetDiagnosis(j.ID)
	foundPerfEvidence := false
	for _, ev := range jFresh.Evidence {
		if ev.ID == perfOut.EvidenceID {
			foundPerfEvidence = true
			if !strings.Contains(ev.Content, "spinLock") {
				t.Errorf("expected evidence content to mention spinLock, got: %s", ev.Content)
			}
			break
		}
	}
	if !foundPerfEvidence {
		t.Errorf("expected perf evidence %s in job.Evidence", perfOut.EvidenceID)
	}

	// 2. Test search_diagnostic_knowledge with LogKB
	rawKB, err := s.diagnosisTool(ctx, j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:  "search_diagnostic_knowledge",
		Query: "replica",
	})
	if err != nil {
		t.Fatalf("search_diagnostic_knowledge failed: %v", err)
	}
	var kbOut struct {
		Total   int                             `json:"total"`
		Results []model.DiagnosticKnowledgeItem `json:"results"`
	}
	if err := json.Unmarshal(rawKB, &kbOut); err != nil {
		t.Fatalf("unmarshal knowledge: %v", err)
	}
	foundLogKB := false
	for _, item := range kbOut.Results {
		if item.Source == "logkb" {
			foundLogKB = true
			if !strings.Contains(item.Title, "replica") && !strings.Contains(item.Content, "replica") {
				t.Errorf("expected logkb item to match query replica, got title=%s", item.Title)
			}
			break
		}
	}
	if !foundLogKB {
		t.Fatalf("expected logkb item to be found from sample_card.json, got total=%d", kbOut.Total)
	}
}

func TestLoadLogKBCardsFromDir_BundleTarGzAndJSONL(t *testing.T) {
	dir := t.TempDir()

	cardLine := `{"card_id":"card-bundle-1","repo_id":"ceph-core","module":"osd","source_commit":"abc123","log":{"raw_format":"heartbeat timeout to osd.%d","level":"ERROR"},"direct_trigger":{"text":"missed 3 heartbeats"},"candidate_causes":[{"description":"network congestion"}],"recovery_signals":["osd heartbeat restored"]}` + "\n"

	// 1. Write a .tar.gz bundle containing cards/cards-000001.jsonl
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{Name: "cards/cards-000001.jsonl", Mode: 0644, Size: int64(len(cardLine))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(cardLine)); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	if err := os.WriteFile(filepath.Join(dir, "kb-bundle.tar.gz"), buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	items := loadLogKBCardsFromDir(dir)
	if len(items) != 1 {
		t.Fatalf("expected 1 card loaded from bundle tar.gz, got %d", len(items))
	}
	if items[0].Key != "card-bundle-1" {
		t.Errorf("unexpected card key: %s", items[0].Key)
	}
	if !strings.Contains(items[0].Suggestion, "osd heartbeat restored") {
		t.Errorf("expected recovery_signals in suggestion, got %q", items[0].Suggestion)
	}
}
