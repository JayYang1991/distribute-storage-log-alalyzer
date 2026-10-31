package diagnosis

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupTestMetricDir(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()

	nodeDir := filepath.Join(tmpDir, "node1")
	if err := os.MkdirAll(nodeDir, 0755); err != nil {
		t.Fatalf("failed to create node dir: %v", err)
	}

	iostatContent := `Linux 5.15.0-generic (node1) 	10/22/2026 	_x86_64_	(16 CPU)

10/22/2026 10:00:00 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             12.00   45.00    500.00   2000.00     0.00     5.00   0.00  10.00    1.50    5.20   0.20    41.67    44.44   0.50  15.50
sdb              1.00    0.00     10.00      0.00     0.00     0.00   0.00   0.00    0.80    0.00   0.00    10.00     0.00   0.10   0.20

10/22/2026 10:00:05 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda             20.00   80.00    800.00   4000.00     0.00    10.00   0.00  11.11    2.00    8.00   0.50    40.00    50.00   0.80  25.00
sdb              2.00    0.00     20.00      0.00     0.00     0.00   0.00   0.00    0.90    0.00   0.00    10.00     0.00   0.15   0.30

10/22/2026 10:00:10 AM
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda            100.00  500.00   5000.00  20000.00     0.00    50.00   0.00  10.00   15.00   30.00   5.00   100.00   100.00   5.00  99.99
sdb              2.00    0.00     20.00      0.00     0.00     0.00   0.00   0.00    0.90    0.00   0.00    10.00     0.00   0.15   0.30
`
	if err := os.WriteFile(filepath.Join(nodeDir, "iostat.log"), []byte(iostatContent), 0644); err != nil {
		t.Fatalf("failed to write iostat.log: %v", err)
	}

	unsupported := "Plain text file without metrics structure\nline 2\n"
	if err := os.WriteFile(filepath.Join(tmpDir, "unsupported.txt"), []byte(unsupported), 0644); err != nil {
		t.Fatalf("failed to write unsupported.txt: %v", err)
	}

	return tmpDir
}

func TestBatchC_ListMetricsCatalog(t *testing.T) {
	tmpDir := setupTestMetricDir(t)
	allowed := []string{"node1/iostat.log", "unsupported.txt"}

	catalog, err := ListMetricsCatalog(tmpDir, allowed)
	if err != nil {
		t.Fatalf("ListMetricsCatalog failed: %v", err)
	}

	if len(catalog) != 1 {
		t.Fatalf("expected 1 metric file discovered, got %d", len(catalog))
	}

	desc := catalog[0]
	if desc.File != "node1/iostat.log" {
		t.Errorf("expected file node1/iostat.log, got %s", desc.File)
	}
	if desc.Node != "node1" {
		t.Errorf("expected node node1, got %s", desc.Node)
	}
	if desc.Category != "disk" {
		t.Errorf("expected category disk, got %s", desc.Category)
	}
	if desc.Engine != "native:iostat" {
		t.Errorf("expected engine native:iostat, got %s", desc.Engine)
	}
	if len(desc.Devices) == 0 {
		t.Errorf("expected devices discovered, got 0")
	}

	// Verify that unsupported file was filtered out
	for _, d := range catalog {
		if d.File == "unsupported.txt" {
			t.Errorf("unsupported.txt should not be in metric catalog")
		}
	}
}

func TestBatchC_QueryMetricsStream(t *testing.T) {
	tmpDir := setupTestMetricDir(t)
	ctx := context.Background()

	// 1. Query %util on device sda
	res, err := QueryMetricsStream(ctx, tmpDir, "node1/iostat.log", "%util", "sda", "", "", "avg", 0, 100)
	if err != nil {
		t.Fatalf("QueryMetricsStream failed: %v", err)
	}

	if res.Metric != "%util" {
		t.Errorf("expected metric '%%util', got %s", res.Metric)
	}
	if res.Device != "sda" {
		t.Errorf("expected device 'sda', got %s", res.Device)
	}
	if len(res.Points) == 0 {
		t.Fatalf("expected data points, got 0")
	}
	if res.TotalPoints != len(res.Points) {
		t.Errorf("expected TotalPoints %d, got %d", len(res.Points), res.TotalPoints)
	}
	if !strings.Contains(res.Derivation, "native:iostat") {
		t.Errorf("expected derivation to contain parser ID, got %s", res.Derivation)
	}
	if len(res.AnomalySpikes) == 0 {
		t.Errorf("expected anomaly spikes detected for 99.99%% util, got 0")
	}

	// 2. Query with max aggregation
	resMax, err := QueryMetricsStream(ctx, tmpDir, "node1/iostat.log", "%util", "sda", "", "", "max", 0, 100)
	if err != nil {
		t.Fatalf("QueryMetricsStream max failed: %v", err)
	}
	if resMax.Max < resMax.Min {
		t.Errorf("invalid min/max: min=%f, max=%f", resMax.Min, resMax.Max)
	}

	// 3. Unsupported file should fail explicitly
	_, err = QueryMetricsStream(ctx, tmpDir, "unsupported.txt", "%util", "", "", "", "avg", 0, 100)
	if err == nil {
		t.Fatalf("expected unsupported metric format error, got nil")
	}
	if !strings.Contains(err.Error(), "unsupported metric format") {
		t.Errorf("expected unsupported format error message, got: %v", err)
	}
}

func TestBatchC_ResolveEntity(t *testing.T) {
	tmpDir := t.TempDir()
	logDir := filepath.Join(tmpDir, "cluster", "node-prod-01")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatalf("failed to create log dir: %v", err)
	}

	content := `2026-10-22 10:00:00.100 [storage-daemon] PID 4512 [WARN] OSD osd.4 reported slow disk on sdb (192.168.1.10:6800)
2026-10-22 10:00:01.200 [storage-daemon] PID 4512 [ERROR] osd.4 heartbeat timeout from 192.168.1.11
`
	logPath := filepath.Join(logDir, "daemon.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write daemon.log: %v", err)
	}

	allowed := []string{"cluster/node-prod-01/daemon.log"}

	// 1. Resolve osd.4
	res := ResolveEntity(tmpDir, allowed, "osd.4")
	if len(res.Candidates) == 0 {
		t.Fatalf("expected candidate for osd.4, got 0")
	}

	cand := res.Candidates[0]
	if cand.Name != "osd.4" || cand.Type != "osd" {
		t.Errorf("unexpected candidate: %+v", cand)
	}
	if len(cand.AssociatedIPs) != 2 {
		t.Errorf("expected 2 IPs (192.168.1.10, 192.168.1.11), got %v", cand.AssociatedIPs)
	}
	if len(cand.EvidenceBasis) == 0 {
		t.Errorf("expected evidence basis lines, got 0")
	}

	// 2. Check 1-to-many ambiguity detection
	if len(res.Ambiguities) == 0 {
		t.Errorf("expected ambiguity reported for multiple associated IPs")
	}

	// 3. Resolve empty query
	resEmpty := ResolveEntity(tmpDir, allowed, "")
	if len(resEmpty.Candidates) != 0 {
		t.Errorf("expected empty candidates for blank entity")
	}
}

func TestBatchC_QueryEventTimeline(t *testing.T) {
	tmpDir := t.TempDir()
	n1Dir := filepath.Join(tmpDir, "node1")
	n2Dir := filepath.Join(tmpDir, "node2")
	_ = os.MkdirAll(n1Dir, 0755)
	_ = os.MkdirAll(n2Dir, 0755)

	n1Log := `2026-10-22T10:00:00.000Z node1 kernel: disk read error on sdb
2026-10-22T10:00:02.000Z node1 ceph-osd[4512]: heartbeat failed to node2
`
	n2Log := `2026-10-22T10:00:01.000Z node2 ceph-mon[2100]: marked osd.4 down
2026-10-22T10:00:03.000Z node2 ceph-mon[2100]: peering initiated for pg 1.0
`
	_ = os.WriteFile(filepath.Join(n1Dir, "ceph.log"), []byte(n1Log), 0644)
	_ = os.WriteFile(filepath.Join(n2Dir, "mon.log"), []byte(n2Log), 0644)

	allowed := []string{"node1/ceph.log", "node2/mon.log"}

	events, total, hasMore, err := QueryEventTimeline(tmpDir, allowed, "", "", "", "ALL", 0, 50)
	if err != nil {
		t.Fatalf("QueryEventTimeline failed: %v", err)
	}

	if total != 4 || len(events) != 4 {
		t.Fatalf("expected 4 total events, got total=%d len=%d", total, len(events))
	}
	if hasMore {
		t.Errorf("expected hasMore=false")
	}

	// Check chronological ordering across different files/nodes
	for i := 1; i < len(events); i++ {
		tPrev, _ := time.Parse(time.RFC3339Nano, events[i-1].NormalizedTime)
		tCurr, _ := time.Parse(time.RFC3339Nano, events[i].NormalizedTime)
		if tCurr.Before(tPrev) {
			t.Fatalf("events not sorted chronologically: event %d (%s) before %d (%s)", i, tCurr, i-1, tPrev)
		}
	}

	// Clock uncertainty verification: events must mention unknown clock offset
	for _, ev := range events {
		if !strings.Contains(ev.ClockOffsetUncertainty, "unknown") {
			t.Errorf("expected unknown clock offset uncertainty, got: %s", ev.ClockOffsetUncertainty)
		}
	}

	// Test pagination
	paged, _, pagedMore, err := QueryEventTimeline(tmpDir, allowed, "", "", "", "ALL", 0, 2)
	if err != nil {
		t.Fatalf("QueryEventTimeline pagination failed: %v", err)
	}
	if len(paged) != 2 {
		t.Errorf("expected 2 paged events, got %d", len(paged))
	}
	if !pagedMore {
		t.Errorf("expected pagedMore=true when offset+limit < total")
	}
}

func TestBatchC_TraceRequest(t *testing.T) {
	tmpDir := t.TempDir()

	clientLog := `2026-10-22T10:00:00.000Z [client] Sending req req-9988 to gateway
2026-10-22T10:00:00.800Z [client] Received retry response for req-9988
2026-10-22T10:00:00.810Z [client] Resending req req-9988
2026-10-22T10:00:01.500Z [client] Finished req req-9988 status=200
`
	gatewayLog := `2026-10-22T10:00:00.050Z [gateway] Received req-9988 routing to storage
2026-10-22T10:00:00.750Z [gateway] req-9988 failed: upstream timeout, returned 503
2026-10-22T10:00:00.850Z [gateway] Received retry for req-9988
2026-10-22T10:00:01.400Z [gateway] req-9988 success
`
	_ = os.WriteFile(filepath.Join(tmpDir, "client.log"), []byte(clientLog), 0644)
	_ = os.WriteFile(filepath.Join(tmpDir, "gateway.log"), []byte(gatewayLog), 0644)

	allowed := []string{"client.log", "gateway.log"}

	trace, err := TraceRequestAggregator(tmpDir, allowed, "req-9988", 0, 50)
	if err != nil {
		t.Fatalf("TraceRequestAggregator failed: %v", err)
	}

	if trace.TraceID != "req-9988" {
		t.Fatalf("expected trace ID req-9988, got %s", trace.TraceID)
	}
	if len(trace.Stages) == 0 {
		t.Fatalf("expected stages, got 0")
	}
	if trace.RetriesDetected == 0 {
		t.Errorf("expected RetriesDetected > 0, got %d", trace.RetriesDetected)
	}
	if len(trace.FailurePoints) == 0 {
		t.Errorf("expected FailurePoints flagged, got 0")
	}
	if trace.DurationMs <= 0 {
		t.Errorf("expected positive DurationMs, got %d", trace.DurationMs)
	}

	// Verify hops order and latency
	for i := 1; i < len(trace.Stages); i++ {
		if trace.Stages[i].HopIndex <= trace.Stages[i-1].HopIndex {
			t.Errorf("stages not properly indexed: hop %d vs %d", trace.Stages[i].HopIndex, trace.Stages[i-1].HopIndex)
		}
	}
}
