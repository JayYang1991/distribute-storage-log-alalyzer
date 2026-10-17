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

const maxReservoirCapacity = 256

type reservoirItem struct {
	priority uint64
	val      float64
}

func splitmix64(x uint64) uint64 {
	z := x + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// ParamAccumulator 单个聚类簇内的参数与指标累加器 (基于 Bottom-k Priority Sampling 实现无偏蓄水池采样)
type ParamAccumulator struct {
	mu          sync.Mutex
	entityMap   map[string]bool
	entities    []string
	metricName  string
	rngState    uint64
	reservoir   []reservoirItem
	minVal      float64
	maxVal      float64
	sumVal      float64
	count       int
	spikeCount  int     // 超过长尾毛刺阈值 (>=1000ms) 的次数
	thresholdMs float64 // 判定长尾毛刺的基准线 (默认 1000ms)
}

func newParamAccumulator(seed uint64) *ParamAccumulator {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &ParamAccumulator{
		entityMap:   make(map[string]bool),
		rngState:    seed,
		reservoir:   make([]reservoirItem, 0, 32),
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
	pa.count++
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

	pa.rngState += 0x9e3779b97f4a7c15
	priority := splitmix64(pa.rngState)
	item := reservoirItem{priority: priority, val: valMs}

	if len(pa.reservoir) < maxReservoirCapacity {
		pa.reservoir = append(pa.reservoir, item)
	} else {
		// Bottom-k Priority Sampling: 寻找当前样本池中 priority 最大的元素，若新元素 priority 更小则替换
		maxIdx := 0
		maxP := pa.reservoir[0].priority
		for i := 1; i < len(pa.reservoir); i++ {
			if pa.reservoir[i].priority > maxP {
				maxP = pa.reservoir[i].priority
				maxIdx = i
			}
		}
		if priority < maxP {
			pa.reservoir[maxIdx] = item
		}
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
	count := pa.count
	if count > 0 {
		avg := pa.sumVal / float64(count)

		// 计算 P95 分位数 (基于有界蓄水池样本，防止均值被稀释掩盖毛刺)
		resLen := len(pa.reservoir)
		p95 := 0.0
		if resLen > 0 {
			values := make([]float64, resLen)
			for i, it := range pa.reservoir {
				values[i] = it.val
			}
			sort.Float64s(values)
			p95Idx := int(math.Floor(float64(resLen) * 0.95))
			if p95Idx >= resLen {
				p95Idx = resLen - 1
			}
			p95 = values[p95Idx]
		}

		stats = &model.ParamMetricStats{
			MetricName:  pa.metricName,
			Min:         math.Round(pa.minVal*10) / 10,
			Max:         math.Round(pa.maxVal*10) / 10,
			Avg:         math.Round(avg*10) / 10,
			Sum:         math.Round(pa.sumVal*10) / 10,
			P95:         math.Round(p95*10) / 10,
			IsP95Approx: count > resLen,
			SpikeCount:  pa.spikeCount,
			Count:       count,
			SampleCount: resLen,
		}
	}

	return entities, stats
}

// Merge 将另一个分块的参数统计合并到当前累加器中 (严格基于 Bottom-k 优先级保持无偏聚合)
func (pa *ParamAccumulator) Merge(other *ParamAccumulator) {
	if other == nil {
		return
	}
	pa.mu.Lock()
	defer pa.mu.Unlock()
	other.mu.Lock()
	defer other.mu.Unlock()

	if other.count == 0 && len(other.entities) == 0 {
		return
	}

	for _, ent := range other.entities {
		pa.recordEntity(ent)
	}

	if other.count > 0 {
		if pa.metricName == "" {
			pa.metricName = other.metricName
		}
		pa.count += other.count
		pa.sumVal += other.sumVal
		if other.minVal < pa.minVal {
			pa.minVal = other.minVal
		}
		if other.maxVal > pa.maxVal {
			pa.maxVal = other.maxVal
		}
		pa.spikeCount += other.spikeCount

		// 蓄水池样本无偏合并：在当前池与对方池的并集中取 priority 最小的 256 项
		for _, item := range other.reservoir {
			if len(pa.reservoir) < maxReservoirCapacity {
				pa.reservoir = append(pa.reservoir, item)
			} else {
				maxIdx := 0
				maxP := pa.reservoir[0].priority
				for i := 1; i < len(pa.reservoir); i++ {
					if pa.reservoir[i].priority > maxP {
						maxP = pa.reservoir[i].priority
						maxIdx = i
					}
				}
				if item.priority < maxP {
					pa.reservoir[maxIdx] = item
				}
			}
		}
	}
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
		// 单任务最多允许追踪 1500 个簇的变元累加器，杜绝内存无界膨胀
		if len(cpm.accumulators) >= 1500 {
			return newParamAccumulator(0)
		}
		var seed uint64 = 0x9e3779b97f4a7c15
		for i := 0; i < len(clusterKey); i++ {
			seed = seed*31 + uint64(clusterKey[i])
		}
		acc = newParamAccumulator(seed)
		cpm.accumulators[clusterKey] = acc
	}
	return acc
}

// RemapAndMerge 依据分块局部聚类映射，将带分块前缀的局部簇参数重映射并聚合至全局最终聚类簇中
func (cpm *ClusterParamManager) RemapAndMerge(clusterMap map[string]string) *ClusterParamManager {
	cpm.mu.Lock()
	defer cpm.mu.Unlock()

	merged := NewClusterParamManager()
	for chunkKey, acc := range cpm.accumulators {
		finalID, ok := clusterMap[chunkKey]
		if !ok || finalID == "" {
			// 关键修复: 如果不在最终有效聚类映射表中 (说明该局部簇因超限已被淘汰丢弃)，
			// 坚决丢弃，绝不可剥离前缀死灰复燃，防止过期或已被淘汰的统计合并至无关簇！
			continue
		}
		targetAcc := merged.GetOrCreate(finalID)
		targetAcc.Merge(acc)
	}
	return merged
}
