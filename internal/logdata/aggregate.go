package logdata

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type NumericStats struct {
	Count int64   `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Avg   float64 `json:"avg"`
	P50   float64 `json:"p50"`
	P90   float64 `json:"p90"`
	P99   float64 `json:"p99"`
}

type AggregatedGroup struct {
	Key              string        `json:"key"`
	Count            int64         `json:"count"`
	NumericStats     *NumericStats `json:"numeric_stats,omitempty"`
	SampleFile       string        `json:"sample_file"`
	SampleLine       int64         `json:"sample_line"`
	SampleContent    string        `json:"sample_content"`
	MaxValFile       string        `json:"max_val_file,omitempty"`
	MaxValLine       int64         `json:"max_val_line,omitempty"`
	MaxValContent    string        `json:"max_val_content,omitempty"`
	EvidenceID       string        `json:"sample_evidence_id,omitempty"`
	MaxValEvidenceID string        `json:"max_value_evidence_id,omitempty"`
}

type PatternAggregateResult struct {
	FilesScanned int64             `json:"files_scanned"`
	LinesScanned int64             `json:"lines_scanned"`
	TotalMatches int64             `json:"total_matches"`
	Groups       []AggregatedGroup `json:"groups"`
}

type groupAccumulator struct {
	key           string
	count         int64
	sum           float64
	min           float64
	max           float64
	samples       []float64
	sampleFile    string
	sampleLine    int64
	sampleContent string
	maxValFile    string
	maxValLine    int64
	maxValContent string
}

func (g *groupAccumulator) add(val float64, hasVal bool, file string, line int64, content string) {
	g.count++
	if g.sampleContent == "" {
		g.sampleFile = file
		g.sampleLine = line
		g.sampleContent = content
	}
	if hasVal {
		g.sum += val
		if val < g.min {
			g.min = val
		}
		if val > g.max || g.maxValContent == "" {
			g.max = val
			g.maxValFile = file
			g.maxValLine = line
			g.maxValContent = content
		}
		const maxSamples = 2000
		if len(g.samples) < maxSamples {
			g.samples = append(g.samples, val)
		} else {
			// 蓄水池采样
			idx := rand.Int63n(g.count)
			if idx < maxSamples {
				g.samples[idx] = val
			}
		}
	}
}

func (g *groupAccumulator) finalize() AggregatedGroup {
	res := AggregatedGroup{
		Key:           g.key,
		Count:         g.count,
		SampleFile:    g.sampleFile,
		SampleLine:    g.sampleLine,
		SampleContent: g.sampleContent,
		MaxValFile:    g.maxValFile,
		MaxValLine:    g.maxValLine,
		MaxValContent: g.maxValContent,
	}
	if len(g.samples) > 0 {
		sort.Float64s(g.samples)
		p50 := g.samples[len(g.samples)*50/100]
		p90 := g.samples[len(g.samples)*90/100]
		p99 := g.samples[len(g.samples)*99/100]
		avg := g.sum / float64(g.count)
		res.NumericStats = &NumericStats{
			Count: g.count,
			Min:   math.Round(g.min*1000) / 1000,
			Max:   math.Round(g.max*1000) / 1000,
			Avg:   math.Round(avg*1000) / 1000,
			P50:   math.Round(p50*1000) / 1000,
			P90:   math.Round(p90*1000) / 1000,
			P99:   math.Round(p99*1000) / 1000,
		}
	}
	return res
}

// AggregateLogPattern 执行流式正则字段提取与分组统计
func AggregateLogPattern(
	ctx context.Context,
	fullPaths, relPaths []string,
	patternStr, groupByField, metricField, startTime, endTime string,
	limit int,
) (*PatternAggregateResult, error) {
	if strings.TrimSpace(patternStr) == "" {
		return nil, errors.New("pattern is required")
	}
	re, err := regexp.Compile("(?i)" + patternStr)
	if err != nil {
		return nil, fmt.Errorf("invalid regular expression: %w", err)
	}

	var startT, endT time.Time
	if startTime != "" {
		startT, _ = ParseTimestamp(startTime, time.UTC)
	}
	if endTime != "" {
		endT, _ = ParseTimestamp(endTime, time.UTC)
	}

	subexpNames := re.SubexpNames()
	groupIdx := -1
	metricIdx := -1
	for idx, name := range subexpNames {
		if name != "" {
			if strings.EqualFold(name, groupByField) {
				groupIdx = idx
			}
			if strings.EqualFold(name, metricField) {
				metricIdx = idx
			}
		}
	}

	groups := make(map[string]*groupAccumulator)
	const maxGroupCardinality = 4096
	var filesScanned int64
	var linesScanned int64
	var totalMatches int64

	for fileIdx, fullPath := range fullPaths {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		relPath := relPaths[fileIdx]
		f, err := os.Open(fullPath)
		if err != nil {
			continue
		}

		filesScanned++
		scanner := bufio.NewScanner(f)
		buf := make([]byte, 64*1024)
		scanner.Buffer(buf, MaxLineBytes)

		var curLine int64 = 0
		for scanner.Scan() {
			curLine++
			linesScanned++
			line := scanner.Text()

			// 时间过滤
			if (!startT.IsZero() || !endT.IsZero()) {
				tLine, ok := ParseTimestamp(line, time.UTC)
				if ok {
					if !startT.IsZero() && tLine.Before(startT) {
						continue
					}
					if !endT.IsZero() && tLine.After(endT) {
						continue
					}
				}
			}

			matches := re.FindStringSubmatch(line)
			if len(matches) == 0 {
				continue
			}
			totalMatches++

			groupKey := "all"
			if groupIdx >= 0 && groupIdx < len(matches) && matches[groupIdx] != "" {
				groupKey = matches[groupIdx]
			} else if groupByField != "" && groupIdx < 0 {
				// 未在正则命名捕获组找到，尝试匹配子串
				groupKey = "unknown"
			}

			var metricVal float64
			hasMetric := false
			if metricIdx >= 0 && metricIdx < len(matches) && matches[metricIdx] != "" {
				if parsed, err := strconv.ParseFloat(matches[metricIdx], 64); err == nil {
					metricVal = parsed
					hasMetric = true
				}
			}

			acc, exists := groups[groupKey]
			if !exists {
				if len(groups) >= maxGroupCardinality {
					groupKey = "other"
					acc, exists = groups[groupKey]
					if !exists {
						acc = &groupAccumulator{key: groupKey, min: math.MaxFloat64, max: -math.MaxFloat64}
						groups[groupKey] = acc
					}
				} else {
					acc = &groupAccumulator{key: groupKey, min: math.MaxFloat64, max: -math.MaxFloat64}
					groups[groupKey] = acc
				}
			}

			contentSnippet := line
			if len(contentSnippet) > 2000 {
				contentSnippet = contentSnippet[:2000]
			}
			acc.add(metricVal, hasMetric, relPath, curLine, contentSnippet)
		}
		f.Close()
	}

	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	var groupList []AggregatedGroup
	for _, acc := range groups {
		groupList = append(groupList, acc.finalize())
	}

	// 优先按匹配数量降序排序
	sort.Slice(groupList, func(i, j int) bool {
		return groupList[i].Count > groupList[j].Count
	})

	if len(groupList) > limit {
		groupList = groupList[:limit]
	}

	return &PatternAggregateResult{
		FilesScanned: filesScanned,
		LinesScanned: linesScanned,
		TotalMatches: totalMatches,
		Groups:       groupList,
	}, nil
}

