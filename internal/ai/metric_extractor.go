package ai

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

// ExtractCriticalSpikesFromFile 从指定 iostat 日志文件中提取关键物理硬件指标突变 (await 剧增、%util 满载等)
func ExtractCriticalSpikesFromFile(filePath string, maxSpikes int) ([]model.MetricAnomaly, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ExtractCriticalSpikesFromReader(f, maxSpikes)
}

// ExtractCriticalSpikesFromReader 从输入流中提炼物理指标异常突变（按突变倍率降序截断）
func ExtractCriticalSpikesFromReader(r io.Reader, maxSpikes int) ([]model.MetricAnomaly, error) {
	return ExtractCriticalSpikesFromReaderWithMatcher(r, maxSpikes, isDeviceName)
}

// ExtractCriticalSpikesFromReaderWithMatcher allows callers to supply a custom device-name predicate
// while sharing the full-scan, scanner.Err, and PeakValue/Baseline sorting pipeline.
func ExtractCriticalSpikesFromReaderWithMatcher(r io.Reader, maxSpikes int, matchDevice func(string) bool) ([]model.MetricAnomaly, error) {
	if maxSpikes <= 0 {
		maxSpikes = 6
	}
	if matchDevice == nil {
		matchDevice = isDeviceName
	}

	scanner := bufio.NewScanner(r)
	currentTimestamp := "未知时段"
	var headerMap map[string]int
	var anomalies []model.MetricAnomaly

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// 检查时间戳行 (如 "Time: 15:04:05" 或 "09/16/2026 12:00:00")
		if strings.HasPrefix(line, "Time:") {
			currentTimestamp = strings.TrimSpace(strings.TrimPrefix(line, "Time:"))
			continue
		}
		if len(line) >= 8 && (strings.Contains(line, ":") || strings.Contains(line, "-") || strings.Contains(line, "/")) {
			fields := strings.Fields(line)
			if len(fields) <= 3 && !strings.HasPrefix(fields[0], "Device") && !matchDevice(fields[0]) {
				currentTimestamp = line
				continue
			}
		}

		// 表头行解析
		if strings.HasPrefix(line, "Device") || strings.HasPrefix(line, "avg-cpu") {
			if strings.HasPrefix(line, "Device") {
				fields := strings.Fields(line)
				headerMap = make(map[string]int, len(fields))
				for idx, f := range fields {
					headerMap[strings.ToLower(f)] = idx
				}
			}
			continue
		}

		if headerMap == nil {
			continue
		}

		fields := strings.Fields(line)
		devIdx, okDev := headerMap["device"]
		if !okDev || devIdx >= len(fields) {
			continue
		}
		devName := fields[devIdx]
		if !matchDevice(devName) {
			continue
		}

		// 检查 await / w_await / r_await
		awaitIdx, hasAwait := headerMap["await"]
		if !hasAwait {
			awaitIdx, hasAwait = headerMap["w_await"]
		}
		if hasAwait && awaitIdx < len(fields) {
			var awaitVal float64
			if _, err := fmt.Sscanf(fields[awaitIdx], "%f", &awaitVal); err == nil && awaitVal >= 500.0 {
				sev := "WARN"
				if awaitVal >= 2000.0 {
					sev = "CRITICAL"
				}
				anomalies = append(anomalies, model.MetricAnomaly{
					Timestamp:  currentTimestamp,
					Device:     "/dev/" + devName,
					MetricType: "await",
					PeakValue:  awaitVal,
					Baseline:   15.0,
					Unit:       "ms",
					Severity:   sev,
				})
			}
		}

		// 检查 %util
		utilIdx, hasUtil := headerMap["%util"]
		if hasUtil && utilIdx < len(fields) {
			var utilVal float64
			if _, err := fmt.Sscanf(fields[utilIdx], "%f", &utilVal); err == nil && utilVal >= 95.0 {
				sev := "WARN"
				if utilVal >= 99.0 {
					sev = "CRITICAL"
				}
				anomalies = append(anomalies, model.MetricAnomaly{
					Timestamp:  currentTimestamp,
					Device:     "/dev/" + devName,
					MetricType: "%util",
					PeakValue:  utilVal,
					Baseline:   40.0,
					Unit:       "%",
					Severity:   sev,
				})
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	sort.Slice(anomalies, func(i, j int) bool {
		return anomalies[i].PeakValue/anomalies[i].Baseline > anomalies[j].PeakValue/anomalies[j].Baseline
	})
	if len(anomalies) > maxSpikes {
		anomalies = anomalies[:maxSpikes]
	}

	return anomalies, nil
}

func isDeviceName(s string) bool {
	if s == "" || strings.HasPrefix(s, "avg-cpu") || strings.HasPrefix(s, "Device") {
		return false
	}
	return strings.HasPrefix(s, "sd") || strings.HasPrefix(s, "vd") ||
		strings.HasPrefix(s, "nvme") || strings.HasPrefix(s, "hd") ||
		strings.HasPrefix(s, "xvd") || strings.HasPrefix(s, "dm-")
}
