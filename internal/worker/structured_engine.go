package worker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
)

func findMetricParser(relPath string) NativeChartParser {
	base := strings.ToLower(filepath.Base(relPath))
	if strings.Contains(base, "iostat") {
		return GetNativeParser("native:iostat")
	} else if strings.Contains(base, "mpstat") || strings.Contains(base, "cpu") {
		return GetNativeParser("native:mpstat")
	} else if strings.Contains(base, "sar") {
		return GetNativeParser("native:sar_dev")
	} else if strings.Contains(base, "meminfo") {
		return GetNativeParser("native:meminfo")
	} else if strings.Contains(base, "vmstat") {
		return GetNativeParser("native:vmstat")
	} else if strings.Contains(base, "buddyinfo") {
		return GetNativeParser("native:buddyinfo")
	} else if strings.Contains(base, "interrupts") {
		return GetNativeParser("native:interrupts")
	} else if strings.Contains(base, "pump") {
		return GetNativeParser("native:pump")
	} else if strings.Contains(base, "ipcs") {
		return GetNativeParser("native:ipcs")
	} else if strings.Contains(base, "perf") {
		return GetNativeParser("native:perf")
	}
	return FindNativeParser(nil, relPath)
}

var eventTimePattern = regexp.MustCompile(`^\[?(\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)`)

func EventTimestamp(line string) (string, time.Time, bool) {
	m := eventTimePattern.FindStringSubmatch(strings.TrimSpace(line))
	if len(m) < 2 {
		if len(line) >= 15 {
			if t, err := time.Parse("Jan _2 15:04:05", line[:15]); err == nil {
				return line[:15], t, false
			}
		}
		return "", time.Time{}, false
	}
	raw := m[1]
	normalized := strings.ReplaceAll(strings.Replace(raw, " ", "T", 1), "/", "-")
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700"} {
		if t, err := time.Parse(layout, normalized); err == nil {
			return raw, t, true
		}
	}
	t, _ := time.Parse("2006-01-02T15:04:05.999999999", normalized)
	return raw, t, false
}

func parseTimestampSafe(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	_, t, _ := EventTimestamp(raw)
	return t
}

func ExactTraceID(line, id string) bool {
	isID := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./-", rune(c)) || c >= 128
	}
	for start := 0; start < len(line); {
		n := strings.Index(line[start:], id)
		if n < 0 {
			return false
		}
		pos := start + n
		beforeOK := pos == 0 || !isID(line[pos-1])
		afterPos := pos + len(id)
		afterOK := afterPos >= len(line) || !isID(line[afterPos])
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// MetricDescriptor summarizes a structured metric stream discovered in an archive.
type MetricDescriptor struct {
	File                 string            `json:"file"`
	Node                 string            `json:"node"`
	Engine               string            `json:"engine"`
	Category             string            `json:"category"`
	AvailableMetrics     []string          `json:"available_metrics"`
	Units                map[string]string `json:"units,omitempty"`
	Devices              []string          `json:"devices,omitempty"`
	EstimatedIntervalSec float64           `json:"estimated_interval_sec,omitempty"`
}

// ListMetricsCatalog inspects authorized files in the archive to find metric-capable files.
func ListMetricsCatalog(baseDir string, allowedFiles []string) ([]MetricDescriptor, error) {
	out := []MetricDescriptor{}

	for _, rel := range allowedFiles {
		fullPath := filepath.Join(baseDir, rel)
		fi, err := os.Stat(fullPath)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			continue
		}

		matchedParser := findMetricParser(rel)
		if matchedParser != nil {
			node := extractNodeFromPath(rel)
			desc := MetricDescriptor{
				File:     rel,
				Node:     node,
				Engine:   matchedParser.ID(),
				Category: "system",
			}

			switch matchedParser.ID() {
			case "native:iostat":
				desc.Category = "disk"
				desc.AvailableMetrics = []string{"%util", "r/s", "w/s", "rkB/s", "wkB/s", "r_await", "w_await", "svctm", "aqu-sz"}
				desc.Units = map[string]string{
					"%util": "%", "r/s": "iops", "w/s": "iops", "rkB/s": "kB/s", "wkB/s": "kB/s",
					"r_await": "ms", "w_await": "ms", "svctm": "ms", "aqu-sz": "count",
				}
				desc.EstimatedIntervalSec = 1.0
				desc.Devices = sniffDevices(fullPath, 50)
			case "native:mpstat":
				desc.Category = "cpu"
				desc.AvailableMetrics = []string{"%usr", "%sys", "%iowait", "%idle", "%soft", "%irq"}
				desc.Units = map[string]string{
					"%usr": "%", "%sys": "%", "%iowait": "%", "%idle": "%", "%soft": "%", "%irq": "%",
				}
				desc.EstimatedIntervalSec = 1.0
			case "native:sar_dev":
				desc.Category = "network"
				desc.AvailableMetrics = []string{"rxpck/s", "txpck/s", "rxkB/s", "txkB/s", "%ifutil"}
				desc.Units = map[string]string{
					"rxpck/s": "pkt/s", "txpck/s": "pkt/s", "rxkB/s": "kB/s", "txkB/s": "kB/s", "%ifutil": "%",
				}
				desc.EstimatedIntervalSec = 1.0
				desc.Devices = sniffDevices(fullPath, 50)
			case "native:meminfo":
				desc.Category = "memory"
				desc.AvailableMetrics = []string{"MemTotal", "MemFree", "MemAvailable", "Buffers", "Cached", "Dirty", "Writeback"}
				desc.Units = map[string]string{"MemTotal": "kB", "MemFree": "kB", "MemAvailable": "kB"}
			case "native:vmstat":
				desc.Category = "os"
				desc.AvailableMetrics = []string{"r", "b", "swpd", "free", "buff", "cache", "si", "so", "bi", "bo", "in", "cs", "us", "sy", "id", "wa"}
				desc.EstimatedIntervalSec = 1.0
			case "native:buddyinfo":
				desc.Category = "memory"
				desc.AvailableMetrics = []string{"frag_order_0", "frag_order_1", "frag_order_2", "frag_order_3", "frag_order_4", "frag_order_5", "frag_order_6", "frag_order_7", "frag_order_8", "frag_order_9", "frag_order_10"}
			case "native:interrupts":
				desc.Category = "os"
				desc.AvailableMetrics = []string{"irq_rate", "total_irq"}
			case "native:pump":
				desc.Category = "io_queue"
				desc.AvailableMetrics = []string{"io_latency_ms", "queue_depth", "inflight_ops", "slow_io_count"}
			case "native:ipcs":
				desc.Category = "ipc"
				desc.AvailableMetrics = []string{"shm_segments", "sem_arrays", "msg_queues"}
			default:
				desc.AvailableMetrics = []string{"value"}
			}

			out = append(out, desc)
		}
	}

	return out, nil
}

func sniffDevices(filePath string, maxLines int) []string {
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	devMap := map[string]bool{}
	lineCount := 0

	for scanner.Scan() && lineCount < maxLines {
		lineCount++
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 {
			candidate := fields[0]
			if strings.HasPrefix(candidate, "sd") || strings.HasPrefix(candidate, "nvme") || strings.HasPrefix(candidate, "vd") ||
				strings.HasPrefix(candidate, "eth") || strings.HasPrefix(candidate, "en") || strings.HasPrefix(candidate, "bond") {
				devMap[candidate] = true
			}
		}
	}

	res := make([]string, 0, len(devMap))
	for d := range devMap {
		res = append(res, d)
	}
	sort.Strings(res)
	return res
}

func extractNodeFromPath(relPath string) string {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	for _, p := range parts {
		if strings.Contains(p, "node") || strings.Contains(p, "host") || strings.Contains(p, "server") {
			return p
		}
	}
	if len(parts) > 1 {
		return parts[0]
	}
	return "unknown-node"
}

// MetricPoint represents a single aggregated or raw metric sample point.
type MetricPoint struct {
	Timestamp   string  `json:"timestamp"`
	Value       float64 `json:"value"`
	SampleCount int     `json:"sample_count,omitempty"`
}

// MetricAnomaly captures a spike or drop that exceeds statistical thresholds.
type MetricAnomaly struct {
	Timestamp string  `json:"timestamp"`
	Value     float64 `json:"value"`
	Reason    string  `json:"reason"`
}

// TimeInterval marks a gap in metric collection.
type TimeInterval struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// MetricQueryResult returns structured time-series data with derivation transparency.
type MetricQueryResult struct {
	File             string          `json:"file"`
	Metric           string          `json:"metric"`
	Device           string          `json:"device,omitempty"`
	Unit             string          `json:"unit"`
	Derivation       string          `json:"derivation"`
	Points           []MetricPoint   `json:"points"`
	TotalPoints      int             `json:"total_points"`
	Min              float64         `json:"min"`
	Max              float64         `json:"max"`
	Avg              float64         `json:"avg"`
	AnomalySpikes    []MetricAnomaly `json:"anomaly_spikes,omitempty"`
	MissingIntervals []TimeInterval  `json:"missing_intervals,omitempty"`
}

func QueryMetricsCatalog(baseDir string, allowedFiles []string, metricName, startTime, endTime string, stepSec int) (*MetricQueryResult, error) {
	for _, f := range allowedFiles {
		p := findMetricParser(f)
		if p != nil {
			return QueryMetricsStream(context.Background(), baseDir, f, metricName, "", startTime, endTime, "avg", stepSec, 100)
		}
	}
	return nil, fmt.Errorf("no metric provider file found for metric %q", metricName)
}

// QueryMetricsStream parses metric streams using native chart parsers and aggregates values.
func QueryMetricsStream(ctx context.Context, baseDir, relPath, metric, device, startTime, endTime, aggregation string, stepSeconds, limit int) (*MetricQueryResult, error) {
	fullPath := filepath.Join(baseDir, relPath)
	fi, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("metric file %q not found", relPath)
	}

	p := findMetricParser(relPath)
	if p == nil {
		return nil, fmt.Errorf("unsupported metric format for %q; supported formats include iostat, mpstat, vmstat, sar_dev, meminfo", relPath)
	}

	pCtx := NativeParseContext{
		TargetFilePath: fullPath,
		StartTime:      startTime,
		EndTime:        endTime,
		MaxPoints:      1000,
		FileInfo:       fi,
	}
	if device != "" {
		pCtx.DeviceIncludePattern = device
	}

	resp, err := p.ParseStream(ctx, pCtx)
	if err != nil {
		return nil, fmt.Errorf("native parser execution failed: %w", err)
	}

	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	// Find the matching series
	var matchedSeries *model.ChartSeries
	metricLower := strings.ToLower(metric)
	for idx := range resp.Series {
		sName := strings.ToLower(resp.Series[idx].Name)
		if strings.Contains(sName, metricLower) {
			if device == "" || strings.Contains(sName, strings.ToLower(device)) {
				matchedSeries = &resp.Series[idx]
				break
			}
		}
	}

	// Fallback to first series if no exact match
	if matchedSeries == nil && len(resp.Series) > 0 {
		matchedSeries = &resp.Series[0]
	}

	if matchedSeries == nil || len(matchedSeries.Data) == 0 {
		return &MetricQueryResult{
			File:       relPath,
			Metric:     metric,
			Device:     device,
			Derivation: fmt.Sprintf("%s (native_stream_parser)", p.ID()),
			Points:     []MetricPoint{},
		}, nil
	}

	// Convert raw series data points
	var rawPoints []MetricPoint
	var totalVal, minVal, maxVal float64
	minVal = math.MaxFloat64
	maxVal = -math.MaxFloat64

	for idx, val := range matchedSeries.Data {
		ts := ""
		if idx < len(resp.XAxis.Data) {
			ts = resp.XAxis.Data[idx]
		}
		rawPoints = append(rawPoints, MetricPoint{
			Timestamp:   ts,
			Value:       val,
			SampleCount: 1,
		})
		totalVal += val
		if val < minVal {
			minVal = val
		}
		if val > maxVal {
			maxVal = val
		}
	}

	avgVal := totalVal / float64(len(rawPoints))
	if minVal == math.MaxFloat64 {
		minVal = 0
	}
	if maxVal == -math.MaxFloat64 {
		maxVal = 0
	}

	// Detect statistical anomaly spikes (3-sigma or 3x mean)
	var sumSq float64
	for _, pt := range rawPoints {
		diff := pt.Value - avgVal
		sumSq += diff * diff
	}
	stddev := 0.0
	if len(rawPoints) > 1 {
		stddev = math.Sqrt(sumSq / float64(len(rawPoints)))
	}
	var spikes []MetricAnomaly
	for _, pt := range rawPoints {
		isSpike := false
		reason := ""
		if stddev > 0.001 && pt.Value > avgVal+3*stddev {
			isSpike = true
			reason = fmt.Sprintf("value %.2f exceeds 3-sigma (mean=%.2f, stddev=%.2f)", pt.Value, avgVal, stddev)
		} else if avgVal > 0.001 && pt.Value >= 2*avgVal && pt.Value > avgVal+stddev {
			isSpike = true
			reason = fmt.Sprintf("value %.2f is >= 2x mean and > 1-sigma spike (mean=%.2f)", pt.Value, avgVal)
		} else if avgVal > 0.001 && pt.Value > 3*avgVal {
			isSpike = true
			reason = fmt.Sprintf("value %.2f is > 3x mean (mean=%.2f)", pt.Value, avgVal)
		}
		if isSpike {
			spikes = append(spikes, MetricAnomaly{
				Timestamp: pt.Timestamp,
				Value:     math.Round(pt.Value*100) / 100,
				Reason:    reason,
			})
			if len(spikes) >= 10 {
				break
			}
		}
	}

	// Apply downsampling / aggregation if points exceed limit
	points := rawPoints
	if len(points) > limit {
		bucketSize := int(math.Ceil(float64(len(points)) / float64(limit)))
		aggregated := make([]MetricPoint, 0, limit)
		for i := 0; i < len(points); i += bucketSize {
			end := i + bucketSize
			if end > len(points) {
				end = len(points)
			}
			chunk := points[i:end]
			bVal := 0.0
			bMax := -math.MaxFloat64
			bMin := math.MaxFloat64
			for _, pt := range chunk {
				bVal += pt.Value
				if pt.Value > bMax {
					bMax = pt.Value
				}
				if pt.Value < bMin {
					bMin = pt.Value
				}
			}
			var finalVal float64
			switch aggregation {
			case "max":
				finalVal = bMax
			case "min":
				finalVal = bMin
			default: // avg or raw
				finalVal = bVal / float64(len(chunk))
			}
			aggregated = append(aggregated, MetricPoint{
				Timestamp:   chunk[0].Timestamp,
				Value:       math.Round(finalVal*100) / 100,
				SampleCount: len(chunk),
			})
		}
		points = aggregated
	}

	unit := matchedSeries.Unit
	if unit == "" {
		if strings.Contains(metric, "%") || strings.Contains(metric, "util") {
			unit = "%"
		} else if strings.Contains(metric, "await") {
			unit = "ms"
		} else if strings.Contains(metric, "/s") {
			unit = "ops/sec"
		} else if strings.Contains(metric, "kB") {
			unit = "kB/s"
		}
	}

	return &MetricQueryResult{
		File:             relPath,
		Metric:           metric,
		Device:           device,
		Unit:             unit,
		Derivation:       fmt.Sprintf("%s (native_stream_parser:v2, agg=%s)", p.ID(), aggregation),
		Points:           points,
		TotalPoints:      len(rawPoints),
		Min:              math.Round(minVal*100) / 100,
		Max:              math.Round(maxVal*100) / 100,
		Avg:              math.Round(avgVal*100) / 100,
		AnomalySpikes:    spikes,
		MissingIntervals: []TimeInterval{},
	}, nil
}

// EntityMappingCandidate represents an identified association between entities.
type EntityMappingCandidate struct {
	Type               string   `json:"type"` // node, ip, osd, device, process
	Name               string   `json:"name"`
	AssociatedNodes    []string `json:"associated_nodes,omitempty"`
	AssociatedIPs      []string `json:"associated_ips,omitempty"`
	AssociatedDevices  []string `json:"associated_devices,omitempty"`
	AssociatedServices []string `json:"associated_services,omitempty"`
	RelevantFiles      []string `json:"relevant_files"`
	EvidenceBasis      []string `json:"evidence_basis"`
}

// EntityResolutionResult holds candidates and ambiguities for an entity query.
type EntityResolutionResult struct {
	EntityQueried string                   `json:"entity_queried"`
	Candidates    []EntityMappingCandidate `json:"candidates"`
	Ambiguities   []string                 `json:"ambiguities,omitempty"`
}

var ipRegex = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
var osdRegex = regexp.MustCompile(`\bosd[.\-_]?(\d+)\b`)
var devRegex = regexp.MustCompile(`\b(sd[a-z]+|nvme\d+n\d+|vd[a-z]+)\b`)

func boundedText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// ResolveEntity inspects authorized files in the archive to discover entity relationships without hallucination.
func ResolveEntity(baseDir string, allowedFiles []string, entity string) EntityResolutionResult {
	entity = strings.TrimSpace(entity)
	result := EntityResolutionResult{
		EntityQueried: entity,
		Candidates:    []EntityMappingCandidate{},
		Ambiguities:   []string{},
	}
	if entity == "" {
		return result
	}

	entityLower := strings.ToLower(entity)
	fileMatchCount := 0

	nodesMap := map[string]bool{}
	ipsMap := map[string]bool{}
	devicesMap := map[string]bool{}
	servicesMap := map[string]bool{}
	relevantFiles := map[string]bool{}
	evidenceBasis := []string{}

	for _, rel := range allowedFiles {
		fullPath := filepath.Join(baseDir, rel)
		relLower := strings.ToLower(rel)

		pathMatched := strings.Contains(relLower, entityLower)
		nodeFromPath := extractNodeFromPath(rel)

		if pathMatched {
			relevantFiles[rel] = true
			nodesMap[nodeFromPath] = true
			evidenceBasis = append(evidenceBasis, fmt.Sprintf("Path hierarchy contains entity: %s", rel))
			fileMatchCount++
		}

		f, err := os.Open(fullPath)
		if err != nil {
			continue
		}

		scanner := bufio.NewScanner(f)
		lineIdx := 0
		for scanner.Scan() && lineIdx < 100 {
			lineIdx++
			line := scanner.Text()
			if strings.Contains(strings.ToLower(line), entityLower) {
				relevantFiles[rel] = true
				fileMatchCount++
				evidenceBasis = append(evidenceBasis, fmt.Sprintf("%s:line %d: %s", rel, lineIdx, boundedText(line, 100)))

				for _, ip := range ipRegex.FindAllString(line, -1) {
					if !strings.HasPrefix(ip, "127.") && ip != "0.0.0.0" {
						ipsMap[ip] = true
					}
				}
				for _, osdMatch := range osdRegex.FindAllString(line, -1) {
					servicesMap[osdMatch] = true
				}
				for _, dev := range devRegex.FindAllString(line, -1) {
					devicesMap[dev] = true
				}
			}
		}
		f.Close()
	}

	cand := EntityMappingCandidate{
		Name:          entity,
		RelevantFiles: sortedMapKeys(relevantFiles),
	}

	if strings.HasPrefix(entityLower, "osd.") || strings.HasPrefix(entityLower, "osd_") {
		cand.Type = "osd"
	} else if ipRegex.MatchString(entity) {
		cand.Type = "ip"
	} else if devRegex.MatchString(entityLower) {
		cand.Type = "device"
	} else if strings.Contains(entityLower, "node") || strings.Contains(entityLower, "host") {
		cand.Type = "node"
	} else {
		cand.Type = "service"
	}

	cand.AssociatedNodes = sortedMapKeys(nodesMap)
	cand.AssociatedIPs = sortedMapKeys(ipsMap)
	cand.AssociatedDevices = sortedMapKeys(devicesMap)
	cand.AssociatedServices = sortedMapKeys(servicesMap)
	if len(evidenceBasis) > 10 {
		evidenceBasis = evidenceBasis[:10]
	}
	cand.EvidenceBasis = evidenceBasis

	if len(cand.RelevantFiles) > 0 {
		result.Candidates = append(result.Candidates, cand)
	}

	if len(cand.AssociatedNodes) > 1 {
		result.Ambiguities = append(result.Ambiguities, fmt.Sprintf("Entity %q is associated with %d distinct nodes: %v", entity, len(cand.AssociatedNodes), cand.AssociatedNodes))
	}
	if len(cand.AssociatedIPs) > 1 {
		result.Ambiguities = append(result.Ambiguities, fmt.Sprintf("Entity %q is associated with %d distinct IPs: %v", entity, len(cand.AssociatedIPs), cand.AssociatedIPs))
	}

	return result
}

func sortedMapKeys(m map[string]bool) []string {
	res := make([]string, 0, len(m))
	for k := range m {
		res = append(res, k)
	}
	sort.Strings(res)
	return res
}

// TimelineEvent describes a normalized chronological incident event.
type TimelineEvent struct {
	OriginalTime           string `json:"original_time"`
	NormalizedTime         string `json:"normalized_time"`
	Timezone               string `json:"timezone"`
	TimeSource             string `json:"time_source"`
	ClockOffsetUncertainty string `json:"clock_offset_uncertainty"`
	File                   string `json:"file"`
	LineNumber             int64  `json:"line_number"`
	Level                  string `json:"level"`
	Content                string `json:"content"`
	EvidenceID             string `json:"evidence_id,omitempty"`
}

// TimelineCoverage tracks scanned lines and timestamp exclusions.
type TimelineCoverage struct {
	ScannedLines        int64 `json:"scanned_lines"`
	ExcludedNoTimestamp int64 `json:"excluded_no_timestamp"`
	AssumedTimezone     int64 `json:"assumed_timezone"`
	ScannedFiles        int   `json:"scanned_files"`
}

func QueryEventTimeline(baseDir string, allowedFiles []string, query, startTime, endTime, level string, offset, limit int) ([]TimelineEvent, int, bool, error) {
	return QueryEventTimelineWithCoverage(baseDir, allowedFiles, query, startTime, endTime, level, offset, limit, &TimelineCoverage{})
}

func QueryEventTimelineWithCoverage(baseDir string, allowedFiles []string, query, startTime, endTime, level string, offset, limit int, coverage *TimelineCoverage) ([]TimelineEvent, int, bool, error) {
	if coverage == nil {
		coverage = &TimelineCoverage{}
	}
	*coverage = TimelineCoverage{}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	var allEvents []TimelineEvent
	queryLower := strings.ToLower(query)
	levelUpper := strings.ToUpper(level)
	if levelUpper == "" {
		levelUpper = "ALL"
	}

	var parsedStart, parsedEnd time.Time
	if startTime != "" {
		parsedStart = parseTimestampSafe(startTime)
		if parsedStart.IsZero() {
			return nil, 0, false, errors.New("invalid start_time")
		}
	}
	if endTime != "" {
		parsedEnd = parseTimestampSafe(endTime)
		if parsedEnd.IsZero() {
			return nil, 0, false, errors.New("invalid end_time")
		}
	}

	if !parsedStart.IsZero() && !parsedEnd.IsZero() && parsedStart.After(parsedEnd) {
		return nil, 0, false, errors.New("start_time exceeds end_time")
	}
	for _, rel := range allowedFiles {
		fullPath := filepath.Join(baseDir, rel)
		f, err := os.Open(fullPath)
		if err != nil {
			return nil, 0, false, fmt.Errorf("read %s: %w", rel, err)
		}

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		coverage.ScannedFiles++
		var lineNum int64 = 0

		for scanner.Scan() {
			lineNum++
			coverage.ScannedLines++
			line := scanner.Text()
			if queryLower != "" && !strings.Contains(strings.ToLower(line), queryLower) {
				continue
			}

			rawTime, tParsed, explicitZone := EventTimestamp(line)
			if tParsed.IsZero() {
				coverage.ExcludedNoTimestamp++
				continue
			}

			if !explicitZone {
				coverage.AssumedTimezone++
			}
			if !parsedStart.IsZero() && tParsed.Before(parsedStart) {
				continue
			}
			if !parsedEnd.IsZero() && tParsed.After(parsedEnd) {
				continue
			}

			lvl := "INFO"
			lineUpper := strings.ToUpper(line)
			if strings.Contains(lineUpper, "ERROR") || strings.Contains(lineUpper, "ERR") {
				lvl = "ERROR"
			} else if strings.Contains(lineUpper, "WARN") {
				lvl = "WARN"
			} else if strings.Contains(lineUpper, "FATAL") || strings.Contains(lineUpper, "CRIT") {
				lvl = "CRITICAL"
			}

			if levelUpper != "ALL" && lvl != levelUpper {
				continue
			}

			zone := "unknown (UTC assumed for sorting)"
			if explicitZone {
				zone = tParsed.Format("Z07:00")
			}

			ev := TimelineEvent{
				OriginalTime:           rawTime,
				NormalizedTime:         tParsed.UTC().Format(time.RFC3339Nano),
				Timezone:               zone,
				TimeSource:             "timestamp_prefix; missing timezone or syslog year is unverified",
				ClockOffsetUncertainty: "unknown (no PTP/NTP clock synchronization evidence in archive)",
				File:                   rel,
				LineNumber:             lineNum,
				Level:                  lvl,
				Content:                boundedText(line, 500),
			}
			allEvents = append(allEvents, ev)
		}
		scanErr := scanner.Err()
		f.Close()
		if scanErr != nil {
			return nil, 0, false, fmt.Errorf("scan %s: %w", rel, scanErr)
		}
	}

	sort.Slice(allEvents, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, allEvents[i].NormalizedTime)
		b, _ := time.Parse(time.RFC3339Nano, allEvents[j].NormalizedTime)
		return a.Before(b)
	})

	total := len(allEvents)
	hasMore := false
	paged := []TimelineEvent{}

	if offset < total {
		end := offset + limit
		if end >= total {
			end = total
		} else {
			hasMore = true
		}
		paged = allEvents[offset:end]
	}

	return paged, total, hasMore, nil
}

// TraceStage describes an individual hop or stage in a traced request.
type TraceStage struct {
	HopIndex   int    `json:"hop_index"`
	File       string `json:"file"`
	LineNumber int64  `json:"line_number"`
	Timestamp  string `json:"timestamp"`
	LatencyMs  int64  `json:"latency_ms,omitempty"`
	Stage      string `json:"stage"` // enqueue, process, dispatch, ack, retry, failure
	Component  string `json:"component"`
	Content    string `json:"content"`
	IsExactID  bool   `json:"is_exact_id"`
	EvidenceID string `json:"evidence_id,omitempty"`
}

func boundedFailures(items []TraceStage) []TraceStage {
	if len(items) > 100 {
		return items[:100]
	}
	return items
}

// RequestTraceResult aggregates the lifecycle hops of a traced request ID.
type RequestTraceResult struct {
	HasMore                bool         `json:"has_more"`
	NextOffset             int          `json:"next_offset"`
	CausalityWarning       string       `json:"causality_warning"`
	FailurePointsTruncated bool         `json:"failure_points_truncated"`
	TraceID                string       `json:"trace_id"`
	TotalHops              int          `json:"total_hops"`
	DurationMs             int64        `json:"duration_ms"`
	Stages                 []TraceStage `json:"stages"`
	RetriesDetected        int          `json:"retries_detected"`
	FailurePoints          []TraceStage `json:"failure_points,omitempty"`
	LinkIncomplete         bool         `json:"link_incomplete"`
	PotentialIDReuse       bool         `json:"potential_id_reuse"`
}

func TraceRequestAggregator(baseDir string, allowedFiles []string, traceID string, offset, limit int) (*RequestTraceResult, error) {
	traceID = strings.TrimSpace(traceID)
	if traceID == "" || len(traceID) > 256 {
		return nil, errors.New("trace_id is required and must be at most 256 bytes")
	}

	var hops []TraceStage
	var failurePoints []TraceStage
	retries := 0

	for _, rel := range allowedFiles {
		fullPath := filepath.Join(baseDir, rel)
		f, err := os.Open(fullPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var lineNum int64 = 0

		for scanner.Scan() {
			lineNum++
			line := scanner.Text()

			if ExactTraceID(line, traceID) {
				tParsed := parseTimestampSafe(line)
				tsStr := ""
				if !tParsed.IsZero() {
					tsStr = tParsed.UTC().Format(time.RFC3339Nano)
				}

				stage := "process"
				lineLower := strings.ToLower(line)
				if strings.Contains(lineLower, "retry") || strings.Contains(lineLower, "resend") {
					stage = "retry"
					retries++
				} else if strings.Contains(lineLower, "error") || strings.Contains(lineLower, "fail") || strings.Contains(lineLower, "timeout") || strings.Contains(lineLower, "abort") {
					stage = "failure"
				} else if strings.Contains(lineLower, "enqueue") || strings.Contains(lineLower, "submit") || strings.Contains(lineLower, "start") || strings.Contains(lineLower, "queue") {
					stage = "enqueue"
				} else if strings.Contains(lineLower, "ack") || strings.Contains(lineLower, "finish") || strings.Contains(lineLower, "done") || strings.Contains(lineLower, "success") {
					stage = "ack"
				} else if strings.Contains(lineLower, "dispatch") || strings.Contains(lineLower, "send") {
					stage = "dispatch"
				}

				hop := TraceStage{
					HopIndex:   len(hops) + 1,
					File:       rel,
					LineNumber: lineNum,
					Timestamp:  tsStr,
					Stage:      stage,
					Component:  extractNodeFromPath(rel),
					Content:    boundedText(line, 500),
					IsExactID:  true,
				}
				hops = append(hops, hop)

				if stage == "failure" {
					failurePoints = append(failurePoints, hop)
				}
			}
		}
		f.Close()
	}

	sort.Slice(hops, func(i, j int) bool {
		if hops[i].Timestamp != "" && hops[j].Timestamp != "" {
			t1, _ := time.Parse(time.RFC3339Nano, hops[i].Timestamp)
			t2, _ := time.Parse(time.RFC3339Nano, hops[j].Timestamp)
			if !t1.Equal(t2) {
				return t1.Before(t2)
			}
		}
		return hops[i].HopIndex < hops[j].HopIndex
	})

	for idx := range hops {
		hops[idx].HopIndex = idx + 1
	}

	var durationMs int64 = 0
	idReuse := false
	if len(hops) > 1 {
		var firstT, lastT time.Time
		for _, h := range hops {
			if h.Timestamp != "" {
				t, err := time.Parse(time.RFC3339Nano, h.Timestamp)
				if err == nil {
					if firstT.IsZero() || t.Before(firstT) {
						firstT = t
					}
					if t.After(lastT) {
						lastT = t
					}
				}
			}
		}
		if !firstT.IsZero() && !lastT.IsZero() {
			durationMs = lastT.Sub(firstT).Milliseconds()
			if durationMs > 24*3600*1000 {
				idReuse = true
			}
		}
	}

	linkIncomplete := len(hops) <= 1
	if len(hops) > 0 {
		lastStage := hops[len(hops)-1].Stage
		if lastStage != "ack" && lastStage != "failure" {
			linkIncomplete = true
		}
	}

	total := len(hops)
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return &RequestTraceResult{
		HasMore:                end < total,
		NextOffset:             end,
		CausalityWarning:       "Stages are keyword-derived candidates; timestamps and cross-node latency are unverified without timezone and clock synchronization evidence.",
		TraceID:                traceID,
		TotalHops:              total,
		DurationMs:             durationMs,
		Stages:                 hops[offset:end],
		RetriesDetected:        retries,
		FailurePoints:          boundedFailures(failurePoints),
		FailurePointsTruncated: len(failurePoints) > 100,
		LinkIncomplete:         linkIncomplete,
		PotentialIDReuse:       idReuse,
	}, nil
}

// PerfHotspotResult represents profiling hotspot results from perf logs.
type PerfHotspotResult struct {
	File            string                      `json:"file"`
	TotalSamples    int64                       `json:"total_samples"`
	MaxDepth        int                         `json:"max_depth"`
	EventName       string                      `json:"event_name"`
	SymbolMode      string                      `json:"symbol_mode,omitempty"`
	SymbolNotice    string                      `json:"symbol_notice,omitempty"`
	Processes       []string                    `json:"processes"`
	TopFunctions    []model.FlameGraphHotFunc   `json:"top_functions"`
	TopModules      []model.FlameGraphHotModule `json:"top_modules,omitempty"`
	CallStacks      []string                    `json:"call_stacks,omitempty"`
	EvidenceID      string                      `json:"evidence_id,omitempty"`
	FlamegraphReady bool                        `json:"flamegraph_ready"`
	CoverageNotice  string                      `json:"coverage_notice"`
}

// QueryPerfHotspots parses perf files and returns top-K hotspot functions.
func QueryPerfHotspots(baseDir string, allowedFiles []string, relFile string, topK int, sortBy, processFilter string) (*PerfHotspotResult, error) {
	if relFile == "" {
		return nil, errors.New("file is required for query_perf_hotspots")
	}
	found := false
	for _, f := range allowedFiles {
		if f == relFile {
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("file %q outside authorized scope", relFile)
	}

	fullPath := filepath.Join(baseDir, relFile)
	fi, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("perf file %q not found: %w", relFile, err)
	}

	parser := GetNativeParser("native:perf")
	if parser == nil {
		return nil, errors.New("native:perf parser not registered")
	}

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: fullPath,
		FileInfo:       fi,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to parse perf data: %w", err)
	}

	if resp.Flamegraph == nil {
		return nil, errors.New("no flamegraph data parsed from perf file")
	}

	topList := append([]model.FlameGraphHotFunc(nil), resp.Flamegraph.TopFunctions...)
	topMods := append([]model.FlameGraphHotModule(nil), resp.Flamegraph.TopModules...)
	if sortBy == "total" {
		sort.Slice(topList, func(i, j int) bool {
			if topList[i].TotalSamples != topList[j].TotalSamples {
				return topList[i].TotalSamples > topList[j].TotalSamples
			}
			return topList[i].SelfSamples > topList[j].SelfSamples
		})
		sort.Slice(topMods, func(i, j int) bool {
			if topMods[i].TotalSamples != topMods[j].TotalSamples {
				return topMods[i].TotalSamples > topMods[j].TotalSamples
			}
			return topMods[i].SelfSamples > topMods[j].SelfSamples
		})
	} else {
		sort.Slice(topList, func(i, j int) bool {
			if topList[i].SelfSamples != topList[j].SelfSamples {
				return topList[i].SelfSamples > topList[j].SelfSamples
			}
			return topList[i].TotalSamples > topList[j].TotalSamples
		})
		sort.Slice(topMods, func(i, j int) bool {
			if topMods[i].SelfSamples != topMods[j].SelfSamples {
				return topMods[i].SelfSamples > topMods[j].SelfSamples
			}
			return topMods[i].TotalSamples > topMods[j].TotalSamples
		})
	}

	if topK <= 0 {
		topK = 20
	}
	if topK > 100 {
		topK = 100
	}
	if len(topList) > topK {
		topList = topList[:topK]
	}
	if len(topMods) > topK {
		topMods = topMods[:topK]
	}

	return &PerfHotspotResult{
		File:            relFile,
		TotalSamples:    resp.Flamegraph.TotalSamples,
		MaxDepth:        resp.Flamegraph.MaxDepth,
		EventName:       resp.Flamegraph.EventName,
		SymbolMode:      resp.Flamegraph.SymbolMode,
		SymbolNotice:    resp.Flamegraph.SymbolNotice,
		Processes:       resp.Flamegraph.Processes,
		TopFunctions:    topList,
		TopModules:      topMods,
		FlamegraphReady: true,
		CoverageNotice:  fmt.Sprintf("Scanned %d samples; returned top %d hotspot functions sorted by %s.", resp.Flamegraph.TotalSamples, len(topList), sortBy),
	}, nil
}

// ReadLogByTimeWorker executes read_log_by_time locally on worker storage.
func ReadLogByTimeWorker(baseDir, relFile, targetTimeStr string, windowSec, limit int) (map[string]any, error) {
	if relFile == "" || targetTimeStr == "" {
		return nil, errors.New("file and timestamp are required for read_log_by_time")
	}
	fullPath := filepath.Join(baseDir, relFile)
	targetTime := parseTimestampSafe(targetTimeStr)
	if targetTime.IsZero() {
		return nil, errors.New("invalid timestamp format; use ISO8601/RFC3339 or 'YYYY-MM-DD HH:MM:SS'")
	}
	if windowSec <= 0 {
		windowSec = 30
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relFile, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var closestLine int = 1
	var minDiff time.Duration = time.Duration(math.MaxInt64)
	var closestTime time.Time
	var lines []string
	var lineNum int = 0
	hasClockSkew := false

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()
		_, tParsed, explicitZone := EventTimestamp(line)
		if !tParsed.IsZero() {
			if !explicitZone {
				hasClockSkew = true
			}
			diff := tParsed.Sub(targetTime)
			if diff < 0 {
				diff = -diff
			}
			if diff < minDiff {
				minDiff = diff
				closestLine = lineNum
				closestTime = tParsed
			}
		}
	}

	start := closestLine - limit/2
	if start < 1 {
		start = 1
	}

	readLines, more, actualStart, totalLines, err := ReadFileLinesWithIndexAndStart(fullPath, start, limit)
	if err != nil {
		return nil, err
	}
	lines = readLines

	res := map[string]any{
		"file":              relFile,
		"target_timestamp":  targetTimeStr,
		"window_seconds":    windowSec,
		"matched_line":      closestLine,
		"closest_timestamp": closestTime.UTC().Format(time.RFC3339Nano),
		"time_diff_ms":      minDiff.Milliseconds(),
		"start_line":        actualStart,
		"line_count":        len(lines),
		"lines":             lines,
		"has_more":          more,
		"total_lines":       totalLines,
	}
	if hasClockSkew {
		res["clock_skew_hint"] = "检测到无时区时间戳，按 UTC 解释；请注意节点间可能存在的时钟偏移"
	}
	return res, nil
}

// AggregateLogPatternWorker runs log pattern regex aggregation directly on the worker storage.
func AggregateLogPatternWorker(baseDir, relFile, pattern, groupBy, metricField, aggregation string, limit int) (map[string]any, error) {
	fullPath := filepath.Join(baseDir, relFile)
	aggRes, err := logdata.AggregateLogPattern(context.Background(), []string{fullPath}, []string{relFile}, pattern, groupBy, metricField, "", "", limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"file":          relFile,
		"pattern":       pattern,
		"group_by":      groupBy,
		"metric_field":  metricField,
		"files_scanned": aggRes.FilesScanned,
		"lines_scanned": aggRes.LinesScanned,
		"total_matches": aggRes.TotalMatches,
		"group_count":   len(aggRes.Groups),
		"groups":        aggRes.Groups,
	}, nil
}
