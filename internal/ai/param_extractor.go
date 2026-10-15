package ai

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"dist-log-analyzer/internal/model"
)

var (
	// reEntityPhysicalDisks 匹配物理盘符 (传统 /dev/sd..., NVMe /dev/nvme0n1..., Device Mapper dm-1 等)
	reEntityPhysicalDisks = regexp.MustCompile(`(?i)(?:/dev/(?:sd[a-z0-9]+|nvme\d+n\d+(?:p\d+)?|vd[a-z0-9]+|dm-\d+)|\bdm-\d+)\b`)

	// reEntityMountPaths 匹配核心挂载路径与卷路径
	reEntityMountPaths = regexp.MustCompile(`/(?:data\w*|var/lib/(?:ceph|docker|containerd|clickhouse|hdfs)|mnt/\w+)\b`)

	// reEntityEndpoints 匹配 IP 端口
	reEntityEndpoints = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(?::\d+)?\b`)

	// reEntityNodeIDs 匹配集群关键节点标识符 (如 osd.0, mon.a, node-1, peer-12)
	reEntityNodeIDs = regexp.MustCompile(`(?i)\b(?:osd|mon|mds|node|host|peer)[.-][a-zA-Z0-9]+\b`)

	// reMetricLatency 匹配延迟与耗时数值 (支持 ms, s, us, sec 等单位并自动换算为毫秒)
	reMetricLatency = regexp.MustCompile(`(?i)\b(?:latency|timeout|delay|cost|elapsed|took|wait|duration)\D*?(\d+(?:\.\d+)?)\s*(ms|msec|s|sec|us)?\b`)
)

// ParamAccumulator 单个聚类簇内的参数与指标累加器
type ParamAccumulator struct {
	mu           sync.Mutex
	entityMap    map[string]bool
	entities     []string
	metricName   string
	values       []float64
	minVal       float64
	maxVal       float64
	sumVal       float64
	spikeCount   int     // 超过长尾毛刺阈值 (>=1000ms) 的次数
	thresholdMs  float64 // 判定长尾毛刺的基准线 (默认 1000ms)
}

func newParamAccumulator() *ParamAccumulator {
	return &ParamAccumulator{
		entityMap:   make(map[string]bool),
		minVal:      math.MaxFloat64,
		maxVal:      -math.MaxFloat64,
		thresholdMs: 1000.0,
	}
}

func (pa *ParamAccumulator) recordEntity(entity string) {
	if entity == "" || pa.entityMap[entity] {
		return
	}
	if len(pa.entities) < 8 { // 最多保留 8 个代表性实体，避免 Prompt 膨胀
		pa.entityMap[entity] = true
		pa.entities = append(pa.entities, entity)
	}
}

func (pa *ParamAccumulator) recordMetric(name string, valMs float64) {
	if pa.metricName == "" {
		pa.metricName = name
	}
	pa.values = append(pa.values, valMs)
	pa.sumVal += valMs
	if valMs < pa.minVal {
		pa.minVal = valMs
	}
	if valMs > pa.maxVal {
		pa.maxVal = valMs
	}
	if valMs >= pa.thresholdMs {
		pa.spikeCount++
	}
}

// ExtractParamsFromLine 从单行文本中提取实体与关键指标
func (pa *ParamAccumulator) ExtractParamsFromLine(line string) {
	if line == "" {
		return
	}

	pa.mu.Lock()
	defer pa.mu.Unlock()

	// 1. 提取物理存储盘符
	for _, m := range reEntityPhysicalDisks.FindAllString(line, -1) {
		pa.recordEntity(m)
	}

	// 2. 提取挂载路径
	for _, m := range reEntityMountPaths.FindAllString(line, -1) {
		pa.recordEntity(m)
	}

	// 3. 提取端点 IP:Port
	for _, m := range reEntityEndpoints.FindAllString(line, -1) {
		// 忽略本地域名掩码或常见非端点
		if m != "127.0.0.1" && m != "0.0.0.0" {
			pa.recordEntity(m)
		}
	}

	// 4. 提取集群节点角色标识
	for _, m := range reEntityNodeIDs.FindAllString(line, -1) {
		pa.recordEntity(strings.ToLower(m))
	}

	// 5. 提取耗时与延迟指标
	if matches := reMetricLatency.FindAllStringSubmatch(line, -1); len(matches) > 0 {
		for _, m := range matches {
			if len(m) >= 2 {
				num, err := strconv.ParseFloat(m[1], 64)
				if err == nil {
					unit := "ms"
					if len(m) >= 3 && m[2] != "" {
						unit = strings.ToLower(m[2])
					}
					valMs := num
					if unit == "s" || unit == "sec" {
						valMs = num * 1000.0
					} else if unit == "us" {
						valMs = num / 1000.0
					}
					pa.recordMetric("latency(ms)", valMs)
				}
			}
		}
	}
}

// GetSummary 输出该聚类内提取的实体与数值长尾统计
func (pa *ParamAccumulator) GetSummary() ([]string, *model.ParamMetricStats) {
	pa.mu.Lock()
	defer pa.mu.Unlock()

	var entities []string
	if len(pa.entities) > 0 {
		entities = make([]string, len(pa.entities))
		copy(entities, pa.entities)
	}

	var stats *model.ParamMetricStats
	count := len(pa.values)
	if count > 0 {
		avg := pa.sumVal / float64(count)

		// 计算 P95 分位数 (防止均值被稀释掩盖毛刺)
		sorted := make([]float64, count)
		copy(sorted, pa.values)
		sort.Float64s(sorted)
		p95Idx := int(math.Floor(float64(count) * 0.95))
		if p95Idx >= count {
			p95Idx = count - 1
		}
		p95 := sorted[p95Idx]

		stats = &model.ParamMetricStats{
			MetricName: pa.metricName,
			Min:        math.Round(pa.minVal*10) / 10,
			Max:        math.Round(pa.maxVal*10) / 10,
			Avg:        math.Round(avg*10) / 10,
			P95:        math.Round(p95*10) / 10,
			SpikeCount: pa.spikeCount,
			Count:      count,
		}
	}

	return entities, stats
}

// ClusterParamManager 管理所有 Drain 聚类模式的参数累加器
type ClusterParamManager struct {
	mu           sync.Mutex
	accumulators map[string]*ParamAccumulator
}

// NewClusterParamManager 创建聚类参数管理器
func NewClusterParamManager() *ClusterParamManager {
	return &ClusterParamManager{
		accumulators: make(map[string]*ParamAccumulator),
	}
}

// GetOrCreate 获取或创建聚类参数累加器
func (cpm *ClusterParamManager) GetOrCreate(clusterKey string) *ParamAccumulator {
	cpm.mu.Lock()
	defer cpm.mu.Unlock()

	acc, ok := cpm.accumulators[clusterKey]
	if !ok {
		acc = newParamAccumulator()
		cpm.accumulators[clusterKey] = acc
	}
	return acc
}
