package diagnosis

import (
	"context"
	"time"

	"dist-log-analyzer/internal/worker"
)

type MetricDescriptor = worker.MetricDescriptor
type MetricPoint = worker.MetricPoint
type MetricAnomaly = worker.MetricAnomaly
type TimeInterval = worker.TimeInterval
type MetricQueryResult = worker.MetricQueryResult
type EntityMappingCandidate = worker.EntityMappingCandidate
type EntityResolutionResult = worker.EntityResolutionResult
type TimelineEvent = worker.TimelineEvent
type TimelineCoverage = worker.TimelineCoverage
type TraceStage = worker.TraceStage
type RequestTraceResult = worker.RequestTraceResult
type PerfHotspotResult = worker.PerfHotspotResult

func ListMetricsCatalog(baseDir string, allowedFiles []string) ([]MetricDescriptor, error) {
	return worker.ListMetricsCatalog(baseDir, allowedFiles)
}

func QueryMetricsCatalog(baseDir string, allowedFiles []string, metricName, startTime, endTime string, stepSec int) (*MetricQueryResult, error) {
	return worker.QueryMetricsCatalog(baseDir, allowedFiles, metricName, startTime, endTime, stepSec)
}

func QueryMetricsStream(ctx context.Context, baseDir, relPath, metric, device, startTime, endTime, aggregation string, stepSeconds, limit int) (*MetricQueryResult, error) {
	return worker.QueryMetricsStream(ctx, baseDir, relPath, metric, device, startTime, endTime, aggregation, stepSeconds, limit)
}

func ResolveEntity(baseDir string, allowedFiles []string, entity string) EntityResolutionResult {
	return worker.ResolveEntity(baseDir, allowedFiles, entity)
}

func QueryEventTimeline(baseDir string, allowedFiles []string, query, startTime, endTime, level string, offset, limit int) ([]TimelineEvent, int, bool, error) {
	return worker.QueryEventTimeline(baseDir, allowedFiles, query, startTime, endTime, level, offset, limit)
}

func QueryEventTimelineWithCoverage(baseDir string, allowedFiles []string, query, startTime, endTime, level string, offset, limit int, coverage *TimelineCoverage) ([]TimelineEvent, int, bool, error) {
	return worker.QueryEventTimelineWithCoverage(baseDir, allowedFiles, query, startTime, endTime, level, offset, limit, coverage)
}

func TraceRequestAggregator(baseDir string, allowedFiles []string, traceID string, offset, limit int) (*RequestTraceResult, error) {
	return worker.TraceRequestAggregator(baseDir, allowedFiles, traceID, offset, limit)
}

func QueryPerfHotspots(baseDir string, allowedFiles []string, relFile string, topK int, sortBy, processFilter string) (*PerfHotspotResult, error) {
	return worker.QueryPerfHotspots(baseDir, allowedFiles, relFile, topK, sortBy, processFilter)
}

func eventTimestamp(line string) (string, time.Time, bool) {
	return worker.EventTimestamp(line)
}

func exactTraceID(line, id string) bool {
	return worker.ExactTraceID(line, id)
}
