package worker

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDeviceMatcher_WildcardsAndRegex(t *testing.T) {
	// 1. 逗号通配符列表
	matcher, err := CompileDeviceMatcher("", "loop*, dm-*, ram*, sr*")
	if err != nil {
		t.Fatalf("failed to compile wildcard matcher: %v", err)
	}
	if !matcher.IsActive() {
		t.Fatalf("expected matcher to be active")
	}

	tests := []struct {
		device   string
		expected bool
	}{
		{"sda", true},
		{"sdb", true},
		{"nvme0n1", true},
		{"loop0", false},
		{"loop100", false},
		{"dm-0", false},
		{"dm-12", false},
		{"ram0", false},
		{"sr0", false},
	}

	for _, tt := range tests {
		if got := matcher.Matches(tt.device); got != tt.expected {
			t.Errorf("device '%s': expected %v, got %v", tt.device, tt.expected, got)
		}
	}

	// 2. 正则表达式
	regexMatcher, err := CompileDeviceMatcher("^(sd[a-z]|nvme\\d+n\\d+)$", "^(dm-|loop)")
	if err != nil {
		t.Fatalf("failed to compile regex matcher: %v", err)
	}

	regexTests := []struct {
		device   string
		expected bool
	}{
		{"sda", true},
		{"sdb1", false}, // not full match with sd[a-z]
		{"nvme0n1", true},
		{"loop0", false},
		{"dm-0", false},
		{"vda", false}, // not included
	}

	for _, tt := range regexTests {
		if got := regexMatcher.Matches(tt.device); got != tt.expected {
			t.Errorf("regex device '%s': expected %v, got %v", tt.device, tt.expected, got)
		}
	}

	// 3. 网卡过滤测试
	nicMatcher, err := CompileDeviceMatcher("", "lo, docker*, veth*, cali*, br-*")
	if err != nil {
		t.Fatalf("failed to compile nic matcher: %v", err)
	}

	nicTests := []struct {
		iface    string
		expected bool
	}{
		{"eth0", true},
		{"bond0", true},
		{"ens33", true},
		{"lo", false},
		{"docker0", false},
		{"veth1234", false},
		{"cali-xyz", false},
		{"br-a8f8", false},
	}

	for _, tt := range nicTests {
		if got := nicMatcher.Matches(tt.iface); got != tt.expected {
			t.Errorf("nic '%s': expected %v, got %v", tt.iface, tt.expected, got)
		}
	}
}

func TestFilterChartResponseByDevice(t *testing.T) {
	resp := &model.ChartDataResponse{
		XAxis: model.ChartXAxis{
			Data: []string{"10:00:00", "10:00:01"},
		},
		Series: []model.ChartSeries{
			{Name: "sda: %util", Target: "sda", Group: "磁盘利用率", Data: []float64{10.0, 20.0}},
			{Name: "loop0: %util", Target: "loop0", Group: "磁盘利用率", Data: []float64{1.0, 1.0}},
			{Name: "dm-0: %util", Target: "dm-0", Group: "磁盘利用率", Data: []float64{5.0, 5.0}},
			{Name: "sdb: %util", Target: "sdb", Group: "磁盘利用率", Data: []float64{30.0, 40.0}},
		},
		Groups: []model.ChartGroupMeta{
			{ID: "util", Name: "磁盘利用率", Count: 4},
		},
		Heatmap: &model.ChartHeatmapData{
			Cores:      []string{"sda", "loop0", "dm-0", "sdb"},
			Timestamps: []string{"10:00:00", "10:00:01"},
			Matrix: [][]float64{
				{10.0, 20.0},
				{1.0, 1.0},
				{5.0, 5.0},
				{30.0, 40.0},
			},
			DeviceSummaries: []model.ChartDeviceSummary{
				{Device: "sda", PeakUtil: 20.0},
				{Device: "loop0", PeakUtil: 1.0},
				{Device: "dm-0", PeakUtil: 5.0},
				{Device: "sdb", PeakUtil: 40.0},
			},
		},
		Anomalies: []model.ChartAnomaly{
			{Metric: "sda: %util", Value: 20.0},
			{Metric: "loop0: %util", Value: 1.0},
		},
	}

	matcher, err := CompileDeviceMatcher("", "loop*, dm-*")
	if err != nil {
		t.Fatalf("failed to compile matcher: %v", err)
	}

	filtered := FilterChartResponseByDevice(resp, matcher)

	// Series should only have sda and sdb
	if len(filtered.Series) != 2 {
		t.Fatalf("expected 2 series, got %d", len(filtered.Series))
	}
	if filtered.Series[0].Target != "sda" || filtered.Series[1].Target != "sdb" {
		t.Errorf("unexpected series targets: %v, %v", filtered.Series[0].Target, filtered.Series[1].Target)
	}

	// Heatmap cores and matrix should only have sda and sdb
	if len(filtered.Heatmap.Cores) != 2 {
		t.Fatalf("expected 2 heatmap cores, got %d", len(filtered.Heatmap.Cores))
	}
	if len(filtered.Heatmap.Matrix) != 2 {
		t.Fatalf("expected 2 heatmap matrix rows, got %d", len(filtered.Heatmap.Matrix))
	}
	if len(filtered.Heatmap.DeviceSummaries) != 2 {
		t.Fatalf("expected 2 summaries, got %d", len(filtered.Heatmap.DeviceSummaries))
	}

	// Anomalies should only have sda
	if len(filtered.Anomalies) != 1 || filtered.Anomalies[0].Metric != "sda: %util" {
		t.Errorf("unexpected anomalies: %+v", filtered.Anomalies)
	}

	// Group count should be 2
	if filtered.Groups[0].Count != 2 {
		t.Errorf("expected group count 2, got %d", filtered.Groups[0].Count)
	}

	// FilteredDeviceCount should be 2 (loop0, dm-0)
	if filtered.FilteredDeviceCount != 2 {
		t.Errorf("expected FilteredDeviceCount 2, got %d", filtered.FilteredDeviceCount)
	}
}
