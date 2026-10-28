package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTraceIDBoundariesAndPagination(t *testing.T) {
	dir := t.TempDir()
	data := "2026-10-28T10:00:00Z request=req-123 timeout\n2026-10-28T10:00:01Z request=req-12 enqueue\n2026-10-28T10:00:02Z {\"request_id\":\"req-12\"} success\n2026-10-28T10:00:03Z request=req-12-extra fail\n"
	if err := os.WriteFile(filepath.Join(dir, "app.log"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := TraceRequestAggregator(dir, []string{"app.log"}, "req-12", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.TotalHops != 2 || len(r.Stages) != 1 || !r.HasMore || r.NextOffset != 1 || r.Stages[0].LineNumber != 2 || r.CausalityWarning == "" {
		t.Fatalf("bad first page: %+v", r)
	}
	r, err = TraceRequestAggregator(dir, []string{"app.log"}, "req-12", 1, 1)
	if err != nil || len(r.Stages) != 1 || r.HasMore || r.Stages[0].LineNumber != 3 {
		t.Fatalf("bad second page: %+v %v", r, err)
	}
	for _, line := range []string{"req-123", "prefix_req-12", "req-12/child", "req-12.extra"} {
		if exactTraceID(line, "req-12") {
			t.Errorf("false match: %s", line)
		}
	}
}

func TestTimelineZonesAndCoverage(t *testing.T) {
	dir := t.TempDir()
	data := "2026-10-28T10:00:00.123456789+08:00 ERROR first\n2026-10-28T02:00:00.2Z ERROR second\n2026-10-28 03:00:00 ERROR assumed\nno timestamp ERROR\n"
	if err := os.WriteFile(filepath.Join(dir, "app.log"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	c := TimelineCoverage{}
	events, total, _, err := QueryEventTimelineWithCoverage(dir, []string{"app.log"}, "", "", "", "ALL", 0, 100, &c)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || c.ScannedLines != 4 || c.ExcludedNoTimestamp != 1 || c.AssumedTimezone != 1 {
		t.Fatalf("coverage: %+v total %d", c, total)
	}
	if events[0].Timezone != "+08:00" || !strings.Contains(events[2].Timezone, "assumed") {
		t.Fatalf("zones: %+v", events)
	}
	parsed, _ := time.Parse(time.RFC3339Nano, events[0].NormalizedTime)
	if parsed.Nanosecond() != 123456789 {
		t.Fatal("fraction lost")
	}
	_, _, _, err = QueryEventTimeline(dir, []string{"missing.log"}, "", "", "", "ALL", 0, 100)
	if err == nil {
		t.Fatal("missing source must fail")
	}
	if err := os.WriteFile(filepath.Join(dir, "long.log"), []byte(strings.Repeat("x", 5*1024*1024)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = QueryEventTimeline(dir, []string{"long.log"}, "", "", "", "ALL", 0, 100); err == nil {
		t.Fatal("oversized line must not silently truncate")
	}
}

func TestBaselineEmptyAuthorizationDoesNotDiscover(t *testing.T) {
	archives := []*model.LogArchive{{ID: "other", Status: "ready", ExtractPath: t.TempDir(), FileCount: 1, Category: "Ceph"}}
	r, err := DiscoverBaselines(&model.LogArchive{ID: "current"}, archives, nil)
	if err != nil || len(r) != 0 {
		t.Fatalf("unauthorized candidates: %+v %v", r, err)
	}
}

func TestTaskCapabilitiesDoNotAssumeHostTools(t *testing.T) {
	if TaskCapabilities("builtin").HostTools != "unavailable" {
		t.Fatal("builtin model must not advertise shell")
	}
	if !strings.Contains(TaskCapabilities("remote").HostTools, "executor_dependent") {
		t.Fatal("remote CLI must not assume installed tools")
	}
}

func TestTimelineTimestampFormats(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		zone bool
	}{
		{"2026-10-28T10:00:00Z log", true},
		{"[2026-10-28T10:00:00.123+0800] log", true},
		{"2026/10/28 10:00:00 log", false},
		{"Oct 28 10:00:00 log", false},
	} {
		raw, parsed, zone := eventTimestamp(tc.raw)
		if raw == "" || parsed.IsZero() || zone != tc.zone {
			t.Errorf("parse %q: %q %v %v", tc.raw, raw, parsed, zone)
		}
	}
	if !exactTraceID("request_id:req-12 timeout", "req-12") {
		t.Fatal("field separator rejected")
	}
}

func TestTimelineRejectsInvalidBounds(t *testing.T) {
	for _, bounds := range [][2]string{{"invalid", ""}, {"", "invalid"}, {"2026-10-29T00:00:00Z", "2026-10-28T00:00:00Z"}} {
		if _, _, _, err := QueryEventTimeline(t.TempDir(), nil, "", bounds[0], bounds[1], "ALL", 0, 20); err == nil {
			t.Fatalf("accepted bounds: %v", bounds)
		}
	}
}
