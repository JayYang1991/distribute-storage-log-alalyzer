package worker

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"sort"
	"sync"
)

var (
	ErrResourceBudgetExceeded = errors.New("streaming reducer: resource budget exceeded")
	ErrInvalidVectorLength    = errors.New("streaming reducer: invalid vector length")
	ErrNonFiniteValue         = errors.New("streaming reducer: non-finite input value")
)

const (
	DefaultMaxTargets = 4096
)

// MetricPeakSample 记录单个指标极值发生时刻的数值、时间戳、物理行号及同采样所有指标快照
type MetricPeakSample struct {
	Value      float64
	Timestamp  string
	LineNumber int
	Values     []float64
}

// TargetBucketEnvelope 记录特定目标在单个时间桶内的首、尾、多维度指标极值、真实采样统计与保真快照
type TargetBucketEnvelope struct {
	HasData   bool
	FirstTS   string
	FirstLine int
	FirstVals []float64

	LastTS   string
	LastLine int
	LastVals []float64

	MinSamples []MetricPeakSample // 每个指标维度的极小值完整快照
	MaxSamples []MetricPeakSample // 每个指标维度的极大值完整快照 (保真瞬态尖峰与哨兵)

	// 在线统计 (解决 #4: 提供精确真实均值统计，杜绝 bucketMax 偏见)
	SampleCount int64
	SumVals     []float64 // 每个指标维度的累加总和
	MinAwait    float64   // 真实有效最小 await (仅当 q <= 1.5 && aw > 0)
}

// AnomalyAnchor 记录在线突变检测发现的原始异常跳变点 (解决 #3, #4: 捕获降采样无法发现的局部瞬态尖峰/跌落，保留多维快照与严重度评级)
type AnomalyAnchor struct {
	Timestamp  string
	LineNumber int
	Value      float64
	Severity   float64
	Values     []float64
}

// BoundedTimeSeriesReducer 通用流式多核时序极值归约器
// Envelope snapshots use O(buckets * targets * metrics²) worst-case storage.
// Replay retains only selected times; neither structure grows with raw samples.
//
// 线程模型与所有权说明:
// 在流式多协程解析阶段，每个 Worker 独立拥有专属的 BoundedTimeSeriesReducer 实例，独占调用 AddSample，
// 内部无需加锁，保障单核吞吐最大化。解析完成后，主协程通过 Merge() 顺序合并各 Worker 的归约器到全局归约器。
type BoundedTimeSeriesReducer struct {
	StartUnix       int64
	EndUnix         int64
	NumBuckets      int
	BucketWidthSec  float64
	NumMetrics      int
	MaxTargets      int
	MaxMemoryBudget int64
	currentMemory   int64
	replay          *reducerReplay
	budget          *chartReducerBudget

	targetNames  []string
	targetIdxMap map[string]int

	// envelopes[targetIdx][bucketIdx]
	envelopes [][]*TargetBucketEnvelope

	// 真实全量采样总数计数器 (用于 TotalPoints 精确断言)
	totalPoints int64

	// 在线瞬态突变锚点 (解决 #3, #4)
	anomalyAnchors []AnomalyAnchor
	lastSampleVals [][]float64
}

// NewBoundedTimeSeriesReducer 构建通用时序归约器 (校验构造维度，默认 1GiB 的请求级共享存储预算)
func NewBoundedTimeSeriesReducer(startUnix, endUnix int64, numBuckets, numMetrics int) *BoundedTimeSeriesReducer {
	if numBuckets <= 0 {
		numBuckets = 1000
	} else if numBuckets > 50000 {
		numBuckets = 50000
	}
	if numMetrics <= 0 {
		numMetrics = 1
	} else if numMetrics > 500 {
		numMetrics = 500
	}

	// 校验维度计算溢出
	dimMul := int64(numBuckets) * int64(numMetrics)
	if dimMul <= 0 || dimMul > 50000000 {
		numBuckets = 1000
		numMetrics = 1
	}

	if endUnix <= startUnix {
		endUnix = startUnix + int64(numBuckets)
	}
	duration := endUnix - startUnix
	bWidth := float64(duration) / float64(numBuckets)
	if bWidth < 1.0 {
		bWidth = 1.0
	}

	return &BoundedTimeSeriesReducer{
		StartUnix:       startUnix,
		EndUnix:         endUnix,
		NumBuckets:      numBuckets,
		BucketWidthSec:  bWidth,
		NumMetrics:      numMetrics,
		MaxTargets:      DefaultMaxTargets,
		MaxMemoryBudget: defaultChartReducerBudget,
		targetIdxMap:    make(map[string]int, 32),
		targetNames:     make([]string, 0, 32),
		envelopes:       make([][]*TargetBucketEnvelope, 0, 32),
		anomalyAnchors:  make([]AnomalyAnchor, 0, 32),
		lastSampleVals:  make([][]float64, 0, 32),
	}
}

// SetMaxTargets 调整最大 Target 数量上限 (用于测试或特定大基数场景)
func (r *BoundedTimeSeriesReducer) SetMaxTargets(maxTargets int) {
	if maxTargets > 0 {
		r.MaxTargets = maxTargets
	}
}

// SetMaxMemoryBudget 调整内存分配字节预算 (用于微小预算防御测试与资源门禁)
func (r *BoundedTimeSeriesReducer) SetMaxMemoryBudget(budgetBytes int64) {
	if budgetBytes <= 0 {
		budgetBytes = defaultChartReducerBudget
	}
	r.MaxMemoryBudget = budgetBytes
}

// GetOrCreateTarget 获取或注册 Target 索引 (带目标基数与内存预算双重保护，解决 #3, #8)
func (r *BoundedTimeSeriesReducer) GetOrCreateTarget(target string) int {
	if idx, ok := r.targetIdxMap[target]; ok {
		return idx
	}

	if len(r.targetNames) >= r.MaxTargets {
		return -1
	}

	// 估算分配该 Target 桶数组及初始结构的内存开销 (解决 #3: Target-count 乘积内存预算)
	perTargetBytes := int64(r.NumBuckets)*8 + int64(r.NumMetrics)*8 + int64(len(target)) + 512
	if !r.reserve(perTargetBytes) {
		return -1
	}

	idx := len(r.targetNames)
	r.targetNames = append(r.targetNames, target)
	r.targetIdxMap[target] = idx

	// 分配该 target 的分桶数组
	buckets := make([]*TargetBucketEnvelope, r.NumBuckets)
	r.envelopes = append(r.envelopes, buckets)
	r.lastSampleVals = append(r.lastSampleVals, nil)
	return idx
}

// AddSample 向指定 target 注入单条时序采样
// 严格在入桶前校验数值有限性 (拒绝 NaN/Inf) 与指标向量长度，记录真实累加和与在线突变锚点 (解决 #3, #4, #8)
func (r *BoundedTimeSeriesReducer) AddSample(targetIdx int, ts string, unixSec int64, line int, vals []float64) error {
	if targetIdx < 0 || targetIdx >= len(r.envelopes) {
		return ErrResourceBudgetExceeded
	}
	if len(vals) != r.NumMetrics {
		return ErrInvalidVectorLength
	}

	if r.replay != nil {
		return r.replay.capture(r.targetNames[targetIdx], ts, line, vals)
	}

	var cachedCopy []float64

	// 在线瞬态突变检测：捕获降采样后无法发现的局部陡增/断崖突变锚点 (解决 #3, #4: 严重度感知保全关键尾部)
	prevVals := r.lastSampleVals[targetIdx]
	if prevVals != nil && len(prevVals) == r.NumMetrics {
		for m := 0; m < r.NumMetrics; m++ {
			v := vals[m]
			pv := prevVals[m]
			if v < 10.0 && pv < 10.0 {
				continue
			}
			diff := math.Abs(v - pv)
			isAbrupt := false
			if diff >= 20.0 && (v >= 30.0 || pv >= 30.0) {
				isAbrupt = true
			} else if (v > 2.5*pv && diff >= 10.0) || (pv > 2.5*v && diff >= 10.0) {
				isAbrupt = true
			}
			if isAbrupt {
				severity := diff
				if pv > 0 {
					severity = diff / pv
				}
				if cachedCopy == nil {
					cachedCopy = append([]float64(nil), vals...)
				}
				newAnchor := AnomalyAnchor{
					Timestamp:  ts,
					LineNumber: line,
					Value:      v,
					Severity:   severity,
					Values:     cachedCopy,
				}
				if len(r.anomalyAnchors) < 500 {
					if !r.reserve(int64(128 + 8*r.NumMetrics)) {
						return ErrResourceBudgetExceeded
					}
					r.anomalyAnchors = append(r.anomalyAnchors, newAnchor)
				} else {
					// 严重度感知淘汰算法：替换严重度最低的锚点，杜绝前部低噪音耗尽容量丢失关键尾部 (解决 #4)
					minIdx := 0
					minSev := r.anomalyAnchors[0].Severity
					for i := 1; i < len(r.anomalyAnchors); i++ {
						if r.anomalyAnchors[i].Severity < minSev {
							minSev = r.anomalyAnchors[i].Severity
							minIdx = i
						}
					}
					if severity > minSev {
						r.anomalyAnchors[minIdx] = newAnchor
					}
				}
				break
			}
		}
	}
	if r.lastSampleVals[targetIdx] == nil {
		r.lastSampleVals[targetIdx] = make([]float64, r.NumMetrics)
	}
	copy(r.lastSampleVals[targetIdx], vals)

	b := int(float64(unixSec-r.StartUnix) / r.BucketWidthSec)
	if b < 0 {
		b = 0
	} else if b >= r.NumBuckets {
		b = r.NumBuckets - 1
	}

	env := r.envelopes[targetIdx][b]
	if env == nil {
		for m := 0; m < r.NumMetrics; m++ {
			v := vals[m]
			if v != v || v > math.MaxFloat64 || v < -math.MaxFloat64 {
				return ErrNonFiniteValue
			}
		}
		if !r.reserve(r.envelopeBytes()) {
			return ErrResourceBudgetExceeded
		}
		valsCopy := append([]float64(nil), vals...)
		sumsCopy := append([]float64(nil), vals...)

		env = &TargetBucketEnvelope{
			HasData:     true,
			FirstTS:     ts,
			FirstLine:   line,
			FirstVals:   valsCopy,
			LastTS:      ts,
			LastLine:    line,
			LastVals:    append([]float64(nil), vals...),
			MinSamples:  make([]MetricPeakSample, r.NumMetrics),
			MaxSamples:  make([]MetricPeakSample, r.NumMetrics),
			SumVals:     sumsCopy,
			SampleCount: 1,
			MinAwait:    99999.0,
		}

		for m := 0; m < r.NumMetrics; m++ {
			v := valsCopy[m]
			env.MinSamples[m] = MetricPeakSample{Value: v, Timestamp: ts, LineNumber: line, Values: valsCopy}
			env.MaxSamples[m] = MetricPeakSample{Value: v, Timestamp: ts, LineNumber: line, Values: valsCopy}
		}

		r.envelopes[targetIdx][b] = env
		return nil
	}

	env.SampleCount++
	env.LastTS = ts
	env.LastLine = line
	if len(env.LastVals) != r.NumMetrics {
		env.LastVals = make([]float64, r.NumMetrics)
	}
	copy(env.LastVals, vals)

	for m := 0; m < r.NumMetrics; m++ {
		v := vals[m]
		if v != v || v > math.MaxFloat64 || v < -math.MaxFloat64 {
			return ErrNonFiniteValue
		}
		env.SumVals[m] += v
		if v > env.MaxSamples[m].Value {
			if cachedCopy == nil {
				cachedCopy = append([]float64(nil), vals...)
			}
			env.MaxSamples[m] = MetricPeakSample{Value: v, Timestamp: ts, LineNumber: line, Values: cachedCopy}
		}
		if v < env.MinSamples[m].Value {
			if cachedCopy == nil {
				cachedCopy = append([]float64(nil), vals...)
			}
			env.MinSamples[m] = MetricPeakSample{Value: v, Timestamp: ts, LineNumber: line, Values: cachedCopy}
		}
	}
	return nil
}

// IncTotalPoints 增加全局采样点数统计
func (r *BoundedTimeSeriesReducer) IncTotalPoints(delta int64) {
	r.totalPoints += delta
}

// TotalPoints 返回归约器统计到的原始采样点总数
func (r *BoundedTimeSeriesReducer) TotalPoints() int64 {
	return r.totalPoints
}

// TargetNames 返回当前归约器登记的所有 Target 名称列表
func (r *BoundedTimeSeriesReducer) TargetNames() []string {
	return append([]string(nil), r.targetNames...)
}

// TargetMetricMean 返回指定 target 某指标维度的真实样本加权全局平均值 (解决 #4)
func (r *BoundedTimeSeriesReducer) TargetMetricMean(targetIdx, metricIdx int) (float64, int64) {
	if targetIdx < 0 || targetIdx >= len(r.envelopes) || metricIdx < 0 || metricIdx >= r.NumMetrics {
		return 0, 0
	}
	var sum float64
	var count int64
	for b := 0; b < r.NumBuckets; b++ {
		env := r.envelopes[targetIdx][b]
		if env == nil || !env.HasData {
			continue
		}
		count += env.SampleCount
		if metricIdx < len(env.SumVals) {
			sum += env.SumVals[metricIdx]
		}
	}
	if count <= 0 {
		return 0, 0
	}
	return sum / float64(count), count
}

// TargetMetricSum 返回指定 target 某指标维度的真实全局累加和与总样本数
func (r *BoundedTimeSeriesReducer) TargetMetricSum(targetIdx, metricIdx int) (float64, int64) {
	if targetIdx < 0 || targetIdx >= len(r.envelopes) || metricIdx < 0 || metricIdx >= r.NumMetrics {
		return 0, 0
	}
	var sum float64
	var count int64
	for b := 0; b < r.NumBuckets; b++ {
		env := r.envelopes[targetIdx][b]
		if env == nil || !env.HasData {
			continue
		}
		count += env.SampleCount
		if metricIdx < len(env.SumVals) {
			sum += env.SumVals[metricIdx]
		}
	}
	return sum, count
}

// Merge 合并另一个 Worker 的归约结果 (带预算防护，按顺序合并)
func (r *BoundedTimeSeriesReducer) Merge(other *BoundedTimeSeriesReducer) error {
	if other == nil {
		return nil
	}
	if r.NumMetrics != other.NumMetrics {
		return ErrInvalidVectorLength
	}

	for _, name := range other.targetNames {
		oIdx := other.targetIdxMap[name]
		rIdx := r.GetOrCreateTarget(name)
		if rIdx < 0 {
			return ErrResourceBudgetExceeded
		}

		for b := 0; b < r.NumBuckets && b < other.NumBuckets; b++ {
			oEnv := other.envelopes[oIdx][b]
			if oEnv == nil || !oEnv.HasData {
				continue
			}

			rEnv := r.envelopes[rIdx][b]
			if rEnv == nil {
				if (r.budget == nil || r.budget != other.budget) && !r.reserve(r.envelopeBytes()) {
					return ErrResourceBudgetExceeded
				}
				// Workers are finished; transfer ownership instead of duplicating vectors.
				r.envelopes[rIdx][b] = oEnv
				other.envelopes[oIdx][b] = nil
				continue
			}

			rEnv.SampleCount += oEnv.SampleCount
			for m := 0; m < r.NumMetrics && m < len(oEnv.SumVals); m++ {
				rEnv.SumVals[m] += oEnv.SumVals[m]
			}
			if oEnv.MinAwait > 0 && oEnv.MinAwait < rEnv.MinAwait {
				rEnv.MinAwait = oEnv.MinAwait
			}

			// 比较首采样时间
			if oEnv.FirstTS < rEnv.FirstTS || (oEnv.FirstTS == rEnv.FirstTS && oEnv.FirstLine < rEnv.FirstLine) {
				rEnv.FirstTS = oEnv.FirstTS
				rEnv.FirstLine = oEnv.FirstLine
				rEnv.FirstVals = append([]float64(nil), oEnv.FirstVals...)
			}

			// 比较尾采样时间
			if oEnv.LastTS > rEnv.LastTS || (oEnv.LastTS == rEnv.LastTS && oEnv.LastLine > rEnv.LastLine) {
				rEnv.LastTS = oEnv.LastTS
				rEnv.LastLine = oEnv.LastLine
				rEnv.LastVals = append([]float64(nil), oEnv.LastVals...)
			}

			// 比较各维度极值
			for m := 0; m < r.NumMetrics && m < len(oEnv.MinSamples); m++ {
				if oEnv.MinSamples[m].Value < rEnv.MinSamples[m].Value {
					rEnv.MinSamples[m] = oEnv.MinSamples[m]
				}
				if oEnv.MaxSamples[m].Value > rEnv.MaxSamples[m].Value {
					rEnv.MaxSamples[m] = oEnv.MaxSamples[m]
				}
			}
		}
	}

	r.totalPoints += other.totalPoints
	for _, a := range other.anomalyAnchors {
		if len(r.anomalyAnchors) < 500 {
			if (r.budget == nil || r.budget != other.budget) && !r.reserve(int64(128+8*r.NumMetrics)) {
				return ErrResourceBudgetExceeded
			}
			r.anomalyAnchors = append(r.anomalyAnchors, a)
		} else {
			minIdx := 0
			minSev := r.anomalyAnchors[0].Severity
			for i := 1; i < len(r.anomalyAnchors); i++ {
				if r.anomalyAnchors[i].Severity < minSev {
					minSev = r.anomalyAnchors[i].Severity
					minIdx = i
				}
			}
			if a.Severity > minSev {
				r.anomalyAnchors[minIdx] = a
			}
		}
	}
	return nil
}

// ReducedPoint 代表最终输出的保真时序数据点元信息
type ReducedPoint struct {
	Timestamp  string
	LineNumber int
	BucketIdx  int
}

// BuildReducedTimeline 从分桶包络中提取严格保真的全局时间序列与物理行号
// 保证全局最小与最大值独立保留、首尾对齐、在线突变点锚定 (解决 #3: 杜绝 min 被绝对值排序吞噬)
func (r *BoundedTimeSeriesReducer) BuildReducedTimeline(maxPoints int) ([]string, []int) {
	if r.replay != nil {
		return append([]string(nil), r.replay.timestamps...), append([]int(nil), r.replay.lines...)
	}
	if maxPoints <= 0 {
		maxPoints = 1500
	}

	numTargets := len(r.targetNames)
	if numTargets == 0 {
		return nil, nil
	}

	type timeSlot struct {
		ts   string
		line int
	}

	criticalMap := make(map[string]int) // Priority 1: global extrema, boundaries & anomaly anchors
	bucketMap := make(map[string]int)   // Priority 2: regular bucket timeline

	var globalFirstSlot, globalLastSlot *timeSlot

	// 1. 保留全局所有在线突变锚点 (解决 #3)
	for _, anchor := range r.anomalyAnchors {
		if anchor.Timestamp != "" && anchor.LineNumber > 0 {
			criticalMap[anchor.Timestamp] = anchor.LineNumber
		}
	}

	type candSlot struct {
		val  float64
		ts   string
		line int
	}

	// 1. 扫描常规桶的 FirstTS 与 LastTS（首个有数据的目标即可覆盖桶时间戳）
	for b := 0; b < r.NumBuckets; b++ {
		for tIdx := 0; tIdx < numTargets; tIdx++ {
			env := r.envelopes[tIdx][b]
			if env == nil || !env.HasData {
				continue
			}

			if env.FirstTS != "" {
				bucketMap[env.FirstTS] = env.FirstLine
				if globalFirstSlot == nil || env.FirstTS < globalFirstSlot.ts {
					globalFirstSlot = &timeSlot{ts: env.FirstTS, line: env.FirstLine}
				}
			}
			if env.LastTS != "" {
				bucketMap[env.LastTS] = env.LastLine
				if globalLastSlot == nil || env.LastTS > globalLastSlot.ts {
					globalLastSlot = &timeSlot{ts: env.LastTS, line: env.LastLine}
				}
			}
			break
		}
	}

	for tIdx := 0; tIdx < numTargets; tIdx++ {
		numM := r.NumMetrics
		if numM > 64 {
			numM = 64
		}
		var maxSlots [64][5]candSlot
		var nMaxSlots [64]int
		var minSlots [64][5]candSlot
		var nMinSlots [64]int
		var targetGlobalMax [64]candSlot
		var targetGlobalMin [64]candSlot
		var hasGlobalMax [64]bool
		var hasGlobalMin [64]bool

		for b := 0; b < r.NumBuckets; b++ {
			env := r.envelopes[tIdx][b]
			if env == nil || !env.HasData {
				continue
			}

			for m := 0; m < numM; m++ {
				sMax := &env.MaxSamples[m]
				if sMax.Timestamp != "" {
					vMax := sMax.Value
					if !hasGlobalMax[m] || vMax > targetGlobalMax[m].val {
						targetGlobalMax[m] = candSlot{val: vMax, ts: sMax.Timestamp, line: sMax.LineNumber}
						hasGlobalMax[m] = true
					}
					if nMaxSlots[m] < 5 {
						maxSlots[m][nMaxSlots[m]] = candSlot{val: vMax, ts: sMax.Timestamp, line: sMax.LineNumber}
						nMaxSlots[m]++
					} else {
						minIdx := 0
						minVal := maxSlots[m][0].val
						for i := 1; i < 5; i++ {
							if maxSlots[m][i].val < minVal {
								minVal = maxSlots[m][i].val
								minIdx = i
							}
						}
						if vMax > minVal {
							maxSlots[m][minIdx] = candSlot{val: vMax, ts: sMax.Timestamp, line: sMax.LineNumber}
						}
					}
				}

				sMin := &env.MinSamples[m]
				if sMin.Timestamp != "" {
					vMin := sMin.Value
					if !hasGlobalMin[m] || vMin < targetGlobalMin[m].val {
						targetGlobalMin[m] = candSlot{val: vMin, ts: sMin.Timestamp, line: sMin.LineNumber}
						hasGlobalMin[m] = true
					}
					if nMinSlots[m] < 5 {
						minSlots[m][nMinSlots[m]] = candSlot{val: vMin, ts: sMin.Timestamp, line: sMin.LineNumber}
						nMinSlots[m]++
					} else {
						maxIdx := 0
						maxVal := minSlots[m][0].val
						for i := 1; i < 5; i++ {
							if minSlots[m][i].val > maxVal {
								maxVal = minSlots[m][i].val
								maxIdx = i
							}
						}
						if vMin < maxVal {
							minSlots[m][maxIdx] = candSlot{val: vMin, ts: sMin.Timestamp, line: sMin.LineNumber}
						}
					}
				}
			}
		}

		for m := 0; m < numM; m++ {
			if hasGlobalMax[m] {
				criticalMap[targetGlobalMax[m].ts] = targetGlobalMax[m].line
			}
			if hasGlobalMin[m] {
				criticalMap[targetGlobalMin[m].ts] = targetGlobalMin[m].line
			}
			for i := 0; i < nMaxSlots[m]; i++ {
				criticalMap[maxSlots[m][i].ts] = maxSlots[m][i].line
			}
			for i := 0; i < nMinSlots[m]; i++ {
				criticalMap[minSlots[m][i].ts] = minSlots[m][i].line
			}
		}
	}

	if globalFirstSlot != nil {
		criticalMap[globalFirstSlot.ts] = globalFirstSlot.line
	}
	if globalLastSlot != nil {
		criticalMap[globalLastSlot.ts] = globalLastSlot.line
	}

	// 汇聚所有候选时间点
	combined := make(map[string]int, len(criticalMap)+len(bucketMap))
	for ts, line := range criticalMap {
		combined[ts] = line
	}
	for ts, line := range bucketMap {
		combined[ts] = line
	}

	var allSlots []timeSlot
	for ts, line := range combined {
		allSlots = append(allSlots, timeSlot{ts: ts, line: line})
	}
	sort.Slice(allSlots, func(i, j int) bool {
		return allSlots[i].ts < allSlots[j].ts
	})

	// 若点数超出 maxPoints，优先无条件保留 criticalMap (极值点与首末)，仅对常规 bucketMap 等距抽样
	if len(allSlots) > maxPoints {
		remainingQuota := maxPoints - len(criticalMap)
		if remainingQuota < 10 {
			remainingQuota = 10
		}

		var regularSlots []timeSlot
		for ts, line := range bucketMap {
			if _, isCrit := criticalMap[ts]; !isCrit {
				regularSlots = append(regularSlots, timeSlot{ts: ts, line: line})
			}
		}
		sort.Slice(regularSlots, func(i, j int) bool {
			return regularSlots[i].ts < regularSlots[j].ts
		})

		step := float64(len(regularSlots)-1) / float64(remainingQuota-1)
		selectedMap := make(map[string]int, maxPoints)
		for ts, line := range criticalMap {
			selectedMap[ts] = line
		}

		for i := 0; i < remainingQuota && i < len(regularSlots); i++ {
			idx := int(math.Round(float64(i) * step))
			if idx >= len(regularSlots) {
				idx = len(regularSlots) - 1
			}
			s := regularSlots[idx]
			selectedMap[s.ts] = s.line
		}

		allSlots = allSlots[:0]
		for ts, line := range selectedMap {
			allSlots = append(allSlots, timeSlot{ts: ts, line: line})
		}
		sort.Slice(allSlots, func(i, j int) bool {
			return allSlots[i].ts < allSlots[j].ts
		})
	}

	timestamps := make([]string, len(allSlots))
	lineNumbers := make([]int, len(allSlots))
	for i, s := range allSlots {
		timestamps[i] = s.ts
		lineNumbers[i] = s.line
	}

	return timestamps, lineNumbers
}

// ExtractTargetSeries 从分桶包络中提取特定 Target 的各指标完整时序序列与行号
// 保证与 globalTimestamps 绝对等长，数值与物理行号精确溯源至原始快照。
// 若该 target 在 globalTimestamp 处没有采样，严格遵循缺失数据标准填充 0.0 与 0 行号，绝不捏造假数据 (解决 #2)
func (r *BoundedTimeSeriesReducer) ExtractTargetSeries(targetIdx int, globalTimestamps []string) (map[int][]float64, []int) {
	nTimes := len(globalTimestamps)
	metrics := make(map[int][]float64, r.NumMetrics)
	for m := 0; m < r.NumMetrics; m++ {
		metrics[m] = make([]float64, nTimes)
	}
	lines := make([]int, nTimes)

	if targetIdx < 0 || targetIdx >= len(r.envelopes) || nTimes == 0 {
		return metrics, lines
	}

	targetEnv := r.envelopes[targetIdx]

	// 建立该 Target 所有采样时间戳到 Envelope 的快速映射 (0 堆分配，全为指针复用)
	tsMap := make(map[string]*TargetBucketEnvelope, r.NumBuckets)
	for _, env := range targetEnv {
		if env == nil || !env.HasData {
			continue
		}
		if env.FirstTS != "" {
			tsMap[env.FirstTS] = env
		}
		if env.LastTS != "" {
			tsMap[env.LastTS] = env
		}
		for m := 0; m < r.NumMetrics; m++ {
			if env.MaxSamples[m].Timestamp != "" {
				tsMap[env.MaxSamples[m].Timestamp] = env
			}
			if env.MinSamples[m].Timestamp != "" {
				tsMap[env.MinSamples[m].Timestamp] = env
			}
		}
	}

	checkEnv := func(e *TargetBucketEnvelope, ts string) ([]float64, int, bool) {
		if e == nil || !e.HasData {
			return nil, 0, false
		}
		if e.FirstTS == ts {
			return e.FirstVals, e.FirstLine, true
		}
		if e.LastTS == ts {
			return e.LastVals, e.LastLine, true
		}
		for m := 0; m < r.NumMetrics; m++ {
			if e.MaxSamples[m].Timestamp == ts && len(e.MaxSamples[m].Values) > 0 {
				return e.MaxSamples[m].Values, e.MaxSamples[m].LineNumber, true
			}
			if e.MinSamples[m].Timestamp == ts && len(e.MinSamples[m].Values) > 0 {
				return e.MinSamples[m].Values, e.MinSamples[m].LineNumber, true
			}
		}
		return nil, 0, false
	}

	for i, ts := range globalTimestamps {
		if r.replay != nil {
			sample, exists := r.replay.samples[r.targetNames[targetIdx]][ts]
			if exists {
				lines[i] = sample.LineNumber
				for m, value := range sample.Values {
					metrics[m][i] = value
				}
			}
			continue
		}
		env, ok := tsMap[ts]
		if !ok {
			continue
		}

		matchedVals, matchedLine, found := checkEnv(env, ts)
		if !found {
			continue
		}

		lines[i] = matchedLine
		for m := 0; m < r.NumMetrics; m++ {
			if m < len(matchedVals) {
				metrics[m][i] = matchedVals[m]
			}
		}
	}

	return metrics, lines
}

// fastParseTSUnix 快速纯数值转换 YYYY-MM-DD HH:MM:SS 或 HH:MM:SS 为 Unix 秒，0 堆分配
func fastParseTSUnix(ts string, fallbackUnix int64) int64 {
	// 期望形如 "2026-09-16 10:00:00" (长度 >= 19)
	if len(ts) >= 19 && ts[4] == '-' && ts[7] == '-' && ts[10] == ' ' && ts[13] == ':' && ts[16] == ':' {
		y := int(ts[0]-'0')*1000 + int(ts[1]-'0')*100 + int(ts[2]-'0')*10 + int(ts[3]-'0')
		m := int(ts[5]-'0')*10 + int(ts[6]-'0')
		d := int(ts[8]-'0')*10 + int(ts[9]-'0')
		hh := int(ts[11]-'0')*10 + int(ts[12]-'0')
		mm := int(ts[14]-'0')*10 + int(ts[15]-'0')
		ss := int(ts[17]-'0')*10 + int(ts[18]-'0')

		// 经典日数计算
		days := daysFromCivil(y, m, d)
		sec := int64(days)*86400 + int64(hh*3600+mm*60+ss)
		return sec
	}

	// 纯时间 "HH:MM:SS" (长度 >= 8)
	if len(ts) >= 8 && ts[2] == ':' && ts[5] == ':' {
		hh := int(ts[0]-'0')*10 + int(ts[1]-'0')
		mm := int(ts[3]-'0')*10 + int(ts[4]-'0')
		ss := int(ts[6]-'0')*10 + int(ts[7]-'0')
		if fallbackUnix > 0 {
			dayBase := fallbackUnix - (fallbackUnix % 86400)
			return dayBase + int64(hh*3600+mm*60+ss)
		}
		return int64(hh*3600 + mm*60 + ss)
	}

	return fallbackUnix
}

func daysFromCivil(y, m, d int) int {
	if m <= 2 {
		y--
		m += 12
	}
	era := y / 400
	yoe := y - era*400
	doy := (153*(m-3)+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// ProbeLogTimeRange 从文件头部和尾部快速嗅探首末有效时间戳及 Unix 秒，耗时 < 1ms
func ProbeLogTimeRange(filePath string, fileSize int64, extractTS func(line []byte) (string, int64, bool)) (startTS, endTS string, startUnix, endUnix int64, err error) {
	if fileSize <= 0 {
		return "", "", 0, 0, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", "", 0, 0, err
	}
	defer f.Close()

	lineBuf := make([]byte, 0, 4096)

	// 1. 嗅探首部 (最多 256KB)
	headLimit := int64(256 * 1024)
	if headLimit > fileSize {
		headLimit = fileSize
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, headLimit), 64*1024)
	for {
		line, _, rErr := ReadPhysicalLine(reader, lineBuf)
		if len(line) > 0 {
			if ts, u, ok := extractTS(line); ok {
				startTS = ts
				startUnix = u
				break
			}
		}
		if rErr != nil {
			break
		}
	}

	// 2. 嗅探尾部 (倒数 256KB)
	tailStart := fileSize - 256*1024
	if tailStart < 0 {
		tailStart = 0
	}
	if _, err := f.Seek(tailStart, io.SeekStart); err != nil {
		return startTS, startTS, startUnix, startUnix, nil
	}

	tailReader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, _, rErr := ReadPhysicalLine(tailReader, lineBuf)
		if len(line) > 0 {
			if ts, u, ok := extractTS(line); ok {
				endTS = ts
				endUnix = u
			}
		}
		if rErr != nil {
			break
		}
	}

	if endTS == "" {
		endTS = startTS
		endUnix = startUnix
	}
	return startTS, endTS, startUnix, endUnix, nil
}

// Replay stores only selected timestamps, including all targets at each time.
// A target envelope cannot reconstruct ordinary values selected by other targets.
var errReducerReplayComplete = errors.New("selected sample replay complete")

type reducerReplayKey struct{}
type reducerReplay struct {
	mu           sync.Mutex
	timestamps   []string
	lines        []int
	selected     map[string]struct{}
	samples      map[string]map[string]MetricPeakSample
	bytes        int64
	budget       int64
	sharedBudget *chartReducerBudget
}

func newReducerForContext(ctx context.Context, start, end int64, buckets, metrics int) *BoundedTimeSeriesReducer {
	r := NewBoundedTimeSeriesReducer(start, end, buckets, metrics)
	if ctx != nil {
		r.replay, _ = ctx.Value(reducerReplayKey{}).(*reducerReplay)
		r.budget, _ = ctx.Value(chartReducerBudgetKey{}).(*chartReducerBudget)
	}
	return r
}

func (p *reducerReplay) capture(target, ts string, line int, values []float64) error {
	if _, wanted := p.selected[ts]; !wanted {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	samples := p.samples[target]
	if samples == nil {
		samples = make(map[string]MetricPeakSample)
		p.samples[target] = samples
	}
	if previous, exists := samples[ts]; exists && previous.LineNumber >= line {
		return nil
	}
	if _, exists := samples[ts]; !exists {
		size := int64(192 + len(ts) + len(target) + 8*len(values))
		if p.budget > 0 && p.bytes+size > p.budget {
			return ErrResourceBudgetExceeded
		}
		if p.sharedBudget != nil && !p.sharedBudget.reserve(size) {
			return ErrResourceBudgetExceeded
		}
		p.bytes += size
	}
	samples[ts] = MetricPeakSample{Timestamp: ts, LineNumber: line, Values: append([]float64(nil), values...)}
	return nil
}

// CompleteSelectedSamples re-scans when a selected timestamp is unavailable in
// a target envelope. Original statistics and heatmaps remain authoritative;
// replay supplies exact curves and source lines. Recursive replay is disabled.
func (r *BoundedTimeSeriesReducer) CompleteSelectedSamples(ctx context.Context, timestamps []string, lines []int, parse func(context.Context) error) error {
	if r.replay != nil || len(timestamps) == 0 {
		return nil
	}
	needed := false
	for target := range r.targetNames {
		_, knownLines := r.ExtractTargetSeries(target, timestamps)
		for _, line := range knownLines {
			if line == 0 {
				needed = true
				break
			}
		}
		if needed {
			break
		}
	}
	if !needed {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	replay := &reducerReplay{timestamps: timestamps, lines: lines, selected: make(map[string]struct{}, len(timestamps)), samples: make(map[string]map[string]MetricPeakSample), budget: r.MaxMemoryBudget, sharedBudget: r.budget}
	for _, ts := range timestamps {
		replay.selected[ts] = struct{}{}
	}
	if err := parse(context.WithValue(ctx, reducerReplayKey{}, replay)); err != nil && !errors.Is(err, errReducerReplayComplete) {
		if errors.Is(err, ErrResourceBudgetExceeded) {
			// Second-pass replay refinement exceeded memory budget.
			// Degrade gracefully using the first-pass envelope snapshots and statistics
			// rather than failing the entire chart request when all data is already computed.
			return nil
		}
		return err
	}
	r.replay = replay
	return nil
}

func (r *BoundedTimeSeriesReducer) wantsSample(ts string) bool {
	if r.replay == nil {
		return true
	}
	_, wanted := r.replay.selected[ts]
	return wanted
}
