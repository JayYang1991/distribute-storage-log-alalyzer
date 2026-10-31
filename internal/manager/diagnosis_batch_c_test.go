package manager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func setupBatchCJob(t *testing.T) (*Server, *model.DiagnosisJob, string, string) {
	t.Helper()
	s, _ := diagnosisServer(t)

	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath

	iostatContent := `Linux 5.15.0-generic (node1) 	10/22/2026 	_x86_64_	(16 CPU)

10/22/2026 10:00:00 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             12.00   45.00    500.00   2000.00     0.00     5.00   0.00  10.00    1.50    5.20   0.20    41.67    44.44   0.50  15.50
sdb              1.00    0.00     10.00      0.00     0.00     0.00   0.00   0.00    0.80    0.00   0.00    10.00     0.00   0.10   0.20

10/22/2026 10:00:05 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             20.00   80.00    800.00   4000.00     0.00    10.00   0.00  11.11    2.00    8.00   0.50    40.00    50.00   0.80  25.00
sdb              2.00    0.00     20.00      0.00     0.00     0.00   0.00   0.00    0.90    0.00   0.00    10.00     0.00   0.15   0.30
`

	files := map[string]string{
		"storage/iostat.log": iostatContent,
		"storage/osd.1.log":  "2026-10-22 10:00:00.100 [storage-daemon] PID 4512 [WARN] OSD osd.1 reported slow disk on sdb (192.168.1.10:6800)\n2026-10-22 10:00:01.200 [storage-daemon] PID 4512 [ERROR] osd.1 heartbeat timeout req=req-tx-101\n",
		"storage/trace.log":  "2026-10-22 10:00:00.050 [storage] Dispatch req-tx-101 to disk\n2026-10-22 10:00:00.500 [storage] Fail req-tx-101 disk timeout\n2026-10-22 10:00:00.600 [storage] Retry req-tx-101 resend\n2026-10-22 10:00:01.000 [storage] Ack req-tx-101 done\n",
		"network/nic.log":    "2026-10-22 10:05:00 [WARN] packet drop eth0 dev=nic-1\n",
		"secret/admin.key":   "secret key data\n",
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0700)
		_ = os.WriteFile(full, []byte(content), 0600)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Specialist", Instructions: "analyze storage", Executor: "builtin"},
			{ID: "net-agent", Name: "Network Specialist", Instructions: "analyze network", Executor: "builtin"},
			{ID: "sre-agent", Name: "SRE Lead", Instructions: "synthesis", Executor: "builtin"},
		},
		SREAgentID: "sre-agent",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"storage/**"},
				},
			},
			{
				Component: "network",
				AgentID:   "net-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"network/**"},
				},
			},
		},
	}

	j, err := diagnosis.NewJob("admin", "archive", "storage 磁盘写入延迟与超时", cfg)
	if err != nil {
		t.Fatal(err)
	}

	var storageIssueID string
	for _, issue := range j.Issues {
		if issue.Component == "storage" {
			storageIssueID = issue.ID
			break
		}
	}
	if storageIssueID == "" {
		t.Fatal("storage issue not found")
	}

	runID := "run-batch-c-storage"
	runtimeID := "builtin/0"
	now := time.Now().UTC()
	j.Runs = append(j.Runs, model.DiagnosisRun{
		ID:         runID,
		IssueID:    storageIssueID,
		RuntimeID:  runtimeID,
		Status:     "running",
		StartedAt:  now,
		LeaseUntil: now.Add(time.Hour),
		Deadline:   now.Add(time.Hour),
	})

	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	return s, j, runID, runtimeID
}

func TestBatchC_ManagerTools(t *testing.T) {
	s, j, runID, runtimeID := setupBatchCJob(t)
	ctx := context.Background()

	// 1. list_metrics
	resList, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name: "list_metrics",
	})
	if err != nil {
		t.Fatalf("list_metrics failed: %v", err)
	}
	var listOut struct {
		TotalMetricFiles int                          `json:"total_metric_files"`
		Metrics          []diagnosis.MetricDescriptor `json:"metrics"`
	}
	if err := json.Unmarshal(resList, &listOut); err != nil {
		t.Fatalf("unmarshal list_metrics: %v", err)
	}
	if listOut.TotalMetricFiles != 1 || len(listOut.Metrics) != 1 {
		t.Fatalf("expected 1 metric file in storage scope, got total=%d len=%d", listOut.TotalMetricFiles, len(listOut.Metrics))
	}
	if listOut.Metrics[0].File != "storage/iostat.log" {
		t.Errorf("expected storage/iostat.log, got %s", listOut.Metrics[0].File)
	}

	// 2. query_metrics: authorized vs unauthorized
	resQuery, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:        "query_metrics",
		File:        "storage/iostat.log",
		Metric:      "%util",
		Device:      "sda",
		Aggregation: "avg",
	})
	if err != nil {
		t.Fatalf("query_metrics failed: %v", err)
	}
	var queryOut diagnosis.MetricQueryResult
	if err := json.Unmarshal(resQuery, &queryOut); err != nil {
		t.Fatalf("unmarshal query_metrics: %v", err)
	}
	if queryOut.Metric != "%util" || len(queryOut.Points) == 0 {
		t.Fatalf("expected data points for %%util, got %+v", queryOut)
	}

	// Unauthorized query_metrics (outside storage component scope)
	_, err = s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:   "query_metrics",
		File:   "network/nic.log",
		Metric: "rx_bytes",
	})
	if err == nil || !strings.Contains(err.Error(), "outside assigned component scope") {
		t.Fatalf("expected outside assigned component scope error, got: %v", err)
	}

	// 3. resolve_entity
	resEnt, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:   "resolve_entity",
		Entity: "osd.1",
	})
	if err != nil {
		t.Fatalf("resolve_entity failed: %v", err)
	}
	var entOut diagnosis.EntityResolutionResult
	if err := json.Unmarshal(resEnt, &entOut); err != nil {
		t.Fatalf("unmarshal resolve_entity: %v", err)
	}
	if len(entOut.Candidates) == 0 {
		t.Fatalf("expected candidate for osd.1, got none")
	}
	if entOut.Candidates[0].Name != "osd.1" {
		t.Errorf("expected osd.1 candidate, got %s", entOut.Candidates[0].Name)
	}

	// 4. query_event_timeline
	resTimeline, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:  "query_event_timeline",
		Level: "ALL",
		Limit: 20,
	})
	if err != nil {
		t.Fatalf("query_event_timeline failed: %v", err)
	}
	var tlOut struct {
		Total            int                       `json:"total"`
		Events           []diagnosis.TimelineEvent `json:"events"`
		ClockSyncStatus  string                    `json:"clock_sync_status"`
		CausalityWarning string                    `json:"causality_warning"`
	}
	if err := json.Unmarshal(resTimeline, &tlOut); err != nil {
		t.Fatalf("unmarshal query_event_timeline: %v", err)
	}
	if tlOut.Total == 0 || len(tlOut.Events) == 0 {
		t.Fatalf("expected timeline events, got total=%d", tlOut.Total)
	}
	if tlOut.Events[0].EvidenceID == "" {
		t.Errorf("expected timeline event evidence_id to be populated")
	}
	if tlOut.ClockSyncStatus != "unsynchronized_or_unknown" {
		t.Errorf("expected unsynchronized_or_unknown, got %s", tlOut.ClockSyncStatus)
	}
	if tlOut.CausalityWarning == "" {
		t.Errorf("expected non-empty causality warning")
	}

	// 5. trace_request
	resTrace, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:    "trace_request",
		TraceID: "req-tx-101",
	})
	if err != nil {
		t.Fatalf("trace_request failed: %v", err)
	}
	var trOut diagnosis.RequestTraceResult
	if err := json.Unmarshal(resTrace, &trOut); err != nil {
		t.Fatalf("unmarshal trace_request: %v", err)
	}
	if trOut.TraceID != "req-tx-101" {
		t.Errorf("expected trace ID req-tx-101, got %s", trOut.TraceID)
	}
	if len(trOut.Stages) > 0 && trOut.Stages[0].EvidenceID == "" {
		t.Errorf("expected trace stage evidence_id to be populated")
	}
	if trOut.RetriesDetected == 0 {
		t.Errorf("expected RetriesDetected > 0, got %d", trOut.RetriesDetected)
	}
	if len(trOut.FailurePoints) == 0 {
		t.Errorf("expected FailurePoints flagged")
	}
}
