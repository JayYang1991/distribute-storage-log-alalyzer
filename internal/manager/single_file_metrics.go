package manager

import (
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
)

var defaultDurationBuckets = []float64{
	0.005, 0.025, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0,
}

type durationHistogram struct {
	mu      sync.RWMutex
	buckets []float64
	counts  []uint64
	count   uint64
	sum     float64
}

func newDurationHistogram(buckets []float64) *durationHistogram {
	b := make([]float64, len(buckets))
	copy(b, buckets)
	sort.Float64s(b)
	return &durationHistogram{
		buckets: b,
		counts:  make([]uint64, len(b)),
	}
}

func (h *durationHistogram) Observe(val float64) {
	if val < 0 {
		val = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	h.count++
	h.sum += val

	for i, upper := range h.buckets {
		if val <= upper {
			h.counts[i]++
		}
	}
}

type histogramSnapshot struct {
	buckets []float64
	counts  []uint64
	count   uint64
	sum     float64
}

func (h *durationHistogram) Snapshot() histogramSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()

	snapCounts := make([]uint64, len(h.counts))
	copy(snapCounts, h.counts)

	return histogramSnapshot{
		buckets: h.buckets,
		counts:  snapCounts,
		count:   h.count,
		sum:     h.sum,
	}
}

// SingleFileMetrics 线程安全的单文件 AI 深度分析低基数指标聚合器 (遵循 Prometheus 0.0.4 标准)
type SingleFileMetrics struct {
	admissionCtrl atomic.Pointer[SingleFileAdmissionController]

	// 准入请求计数 (status: accepted | rejected)
	admissionAccepted atomic.Uint64
	admissionRejected atomic.Uint64

	// API 请求计数 (action: create_new | create_reused | get | events | cancel)
	apiCreateNew    atomic.Uint64
	apiCreateReused atomic.Uint64
	apiGet          atomic.Uint64
	apiEvents       atomic.Uint64
	apiCancel       atomic.Uint64

	// 执行终态计数 (status: completed | partial | failed | cancelled | interrupted)
	runCompleted   atomic.Uint64
	runPartial     atomic.Uint64
	runFailed      atomic.Uint64
	runCancelled   atomic.Uint64
	runInterrupted atomic.Uint64

	// 阶段延迟直方图 (stage: queuewait | transfer | scan | first_token | total)
	histQueueWait  *durationHistogram
	histTransfer   *durationHistogram
	histScan       *durationHistogram
	histFirstToken *durationHistogram
	histTotal      *durationHistogram

	// 缓存查询计数 (tier: inference_l1 | inference_l2 | scan_l1, status: hit | miss)
	cacheInfL1Hit   atomic.Uint64
	cacheInfL1Miss  atomic.Uint64
	cacheInfL2Hit   atomic.Uint64
	cacheInfL2Miss  atomic.Uint64
	cacheScanL1Hit  atomic.Uint64
	cacheScanL1Miss atomic.Uint64

	// 输入字节数 (kind: scanned | transfer)
	bytesScanned  atomic.Uint64
	bytesTransfer atomic.Uint64

	// Token 计数 (kind: actual | estimated)
	tokensActual    atomic.Uint64
	tokensEstimated atomic.Uint64

	// 轮询与 Agent 迭代计数
	continuationsTotal atomic.Uint64
}

// NewSingleFileMetrics 创建单文件 AI 指标收集器
func NewSingleFileMetrics(ctrl *SingleFileAdmissionController) *SingleFileMetrics {
	m := &SingleFileMetrics{
		histQueueWait:  newDurationHistogram(defaultDurationBuckets),
		histTransfer:   newDurationHistogram(defaultDurationBuckets),
		histScan:       newDurationHistogram(defaultDurationBuckets),
		histFirstToken: newDurationHistogram(defaultDurationBuckets),
		histTotal:      newDurationHistogram(defaultDurationBuckets),
	}
	m.admissionCtrl.Store(ctrl)
	return m
}

// SetAdmissionController 设置准入控制器句柄
func (m *SingleFileMetrics) SetAdmissionController(ctrl *SingleFileAdmissionController) {
	m.admissionCtrl.Store(ctrl)
}

// RecordAdmissionRequest 记录准入请求
func (m *SingleFileMetrics) RecordAdmissionRequest(status string) {
	switch status {
	case "accepted":
		m.admissionAccepted.Add(1)
	case "rejected":
		m.admissionRejected.Add(1)
	}
}

// RecordAPIRequest 记录 API 路由访问动作
func (m *SingleFileMetrics) RecordAPIRequest(action string) {
	switch action {
	case "create_new":
		m.apiCreateNew.Add(1)
	case "create_reused":
		m.apiCreateReused.Add(1)
	case "get":
		m.apiGet.Add(1)
	case "events":
		m.apiEvents.Add(1)
	case "cancel":
		m.apiCancel.Add(1)
	}
}

// RecordRunTerminal 记录一次真实执行的终态跃迁 (单次执行严格仅记录一次)
func (m *SingleFileMetrics) RecordRunTerminal(status string) {
	switch status {
	case "completed":
		m.runCompleted.Add(1)
	case "partial":
		m.runPartial.Add(1)
	case "failed":
		m.runFailed.Add(1)
	case "cancelled":
		m.runCancelled.Add(1)
	case "interrupted":
		m.runInterrupted.Add(1)
	}
}

// RecordStageDuration 记录流水线各阶段耗时 (秒)
func (m *SingleFileMetrics) RecordStageDuration(stage string, seconds float64) {
	switch stage {
	case "queuewait":
		m.histQueueWait.Observe(seconds)
	case "transfer":
		m.histTransfer.Observe(seconds)
	case "scan":
		m.histScan.Observe(seconds)
	case "first_token":
		m.histFirstToken.Observe(seconds)
	case "total":
		m.histTotal.Observe(seconds)
	}
}

// RecordCacheLookup 记录多级缓存查询与命中状态
func (m *SingleFileMetrics) RecordCacheLookup(tier, status string) {
	switch tier {
	case "inference_l1":
		if status == "hit" {
			m.cacheInfL1Hit.Add(1)
		} else {
			m.cacheInfL1Miss.Add(1)
		}
	case "inference_l2":
		if status == "hit" {
			m.cacheInfL2Hit.Add(1)
		} else {
			m.cacheInfL2Miss.Add(1)
		}
	case "scan_l1":
		if status == "hit" {
			m.cacheScanL1Hit.Add(1)
		} else {
			m.cacheScanL1Miss.Add(1)
		}
	}
}

// RecordInputBytes 记录处理的字节流体积
func (m *SingleFileMetrics) RecordInputBytes(kind string, bytes int64) {
	if bytes <= 0 {
		return
	}
	switch kind {
	case "scanned":
		m.bytesScanned.Add(uint64(bytes))
	case "transfer":
		m.bytesTransfer.Add(uint64(bytes))
	}
}

// RecordTokens 记录 Token 消耗量
func (m *SingleFileMetrics) RecordTokens(kind string, count int) {
	if count <= 0 {
		return
	}
	switch kind {
	case "actual":
		m.tokensActual.Add(uint64(count))
	case "estimated":
		m.tokensEstimated.Add(uint64(count))
	}
}

// RecordContinuations 累加多轮/Agent continuation 轮数
func (m *SingleFileMetrics) RecordContinuations(count int) {
	if count <= 0 {
		return
	}
	m.continuationsTotal.Add(uint64(count))
}

// WriteMetrics 将指标格式化为 Prometheus 0.0.4 文本格式写入
func (m *SingleFileMetrics) WriteMetrics(w io.Writer) {
	if m == nil {
		return
	}

	// 1. Admission 请求计数
	fmt.Fprintf(w, "# HELP dist_log_single_file_admission_requests_total Total single-file AI admission requests by acceptance status\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_admission_requests_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_admission_requests_total{status=\"accepted\"} %d\n", m.admissionAccepted.Load())
	fmt.Fprintf(w, "dist_log_single_file_admission_requests_total{status=\"rejected\"} %d\n", m.admissionRejected.Load())

	// 2. Admission 控制器实时同步 Gauges
	var activeSlots, reservedSlots, pendingQueue int
	var tempBytes int64
	if ctrl := m.admissionCtrl.Load(); ctrl != nil {
		activeSlots, reservedSlots, pendingQueue, tempBytes = ctrl.MetricsSnapshot()
	}

	fmt.Fprintf(w, "# HELP dist_log_single_file_admission_active_slots Current active single-file AI execution slots\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_admission_active_slots gauge\n")
	fmt.Fprintf(w, "dist_log_single_file_admission_active_slots %d\n", activeSlots)

	fmt.Fprintf(w, "# HELP dist_log_single_file_admission_reserved_slots Current reserved single-file AI execution slots\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_admission_reserved_slots gauge\n")
	fmt.Fprintf(w, "dist_log_single_file_admission_reserved_slots %d\n", reservedSlots)

	fmt.Fprintf(w, "# HELP dist_log_single_file_admission_pending_queue Current pending queue depth for single-file AI\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_admission_pending_queue gauge\n")
	fmt.Fprintf(w, "dist_log_single_file_admission_pending_queue %d\n", pendingQueue)

	// 3. API 请求动作计数 (去重/复用区分)
	fmt.Fprintf(w, "# HELP dist_log_single_file_api_requests_total Total single-file AI API requests by action\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_api_requests_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_api_requests_total{action=\"cancel\"} %d\n", m.apiCancel.Load())
	fmt.Fprintf(w, "dist_log_single_file_api_requests_total{action=\"create_new\"} %d\n", m.apiCreateNew.Load())
	fmt.Fprintf(w, "dist_log_single_file_api_requests_total{action=\"create_reused\"} %d\n", m.apiCreateReused.Load())
	fmt.Fprintf(w, "dist_log_single_file_api_requests_total{action=\"events\"} %d\n", m.apiEvents.Load())
	fmt.Fprintf(w, "dist_log_single_file_api_requests_total{action=\"get\"} %d\n", m.apiGet.Load())

	// 4. 后台任务真实终态统计 (严格每次执行只记录一次)
	fmt.Fprintf(w, "# HELP dist_log_single_file_runs_terminal_total Total terminal single-file AI executions by status\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_runs_terminal_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_runs_terminal_total{status=\"cancelled\"} %d\n", m.runCancelled.Load())
	fmt.Fprintf(w, "dist_log_single_file_runs_terminal_total{status=\"completed\"} %d\n", m.runCompleted.Load())
	fmt.Fprintf(w, "dist_log_single_file_runs_terminal_total{status=\"failed\"} %d\n", m.runFailed.Load())
	fmt.Fprintf(w, "dist_log_single_file_runs_terminal_total{status=\"interrupted\"} %d\n", m.runInterrupted.Load())
	fmt.Fprintf(w, "dist_log_single_file_runs_terminal_total{status=\"partial\"} %d\n", m.runPartial.Load())

	// 5. 流水线阶段耗时直方图
	fmt.Fprintf(w, "# HELP dist_log_single_file_stage_duration_seconds Latency histogram of single-file AI pipeline stages\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_stage_duration_seconds histogram\n")
	stages := []struct {
		name string
		hist *durationHistogram
	}{
		{"first_token", m.histFirstToken},
		{"queuewait", m.histQueueWait},
		{"scan", m.histScan},
		{"total", m.histTotal},
		{"transfer", m.histTransfer},
	}
	for _, st := range stages {
		snap := st.hist.Snapshot()
		for i, upper := range snap.buckets {
			fmt.Fprintf(w, "dist_log_single_file_stage_duration_seconds_bucket{le=\"%g\",stage=\"%s\"} %d\n", upper, st.name, snap.counts[i])
		}
		fmt.Fprintf(w, "dist_log_single_file_stage_duration_seconds_bucket{le=\"+Inf\",stage=\"%s\"} %d\n", st.name, snap.count)
		fmt.Fprintf(w, "dist_log_single_file_stage_duration_seconds_sum{stage=\"%s\"} %.4f\n", st.name, snap.sum)
		fmt.Fprintf(w, "dist_log_single_file_stage_duration_seconds_count{stage=\"%s\"} %d\n", st.name, snap.count)
	}

	// 6. 缓存查询分布
	fmt.Fprintf(w, "# HELP dist_log_single_file_cache_lookups_total Total cache lookups by tier and status\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_cache_lookups_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"hit\",tier=\"inference_l1\"} %d\n", m.cacheInfL1Hit.Load())
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"hit\",tier=\"inference_l2\"} %d\n", m.cacheInfL2Hit.Load())
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"hit\",tier=\"scan_l1\"} %d\n", m.cacheScanL1Hit.Load())
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"miss\",tier=\"inference_l1\"} %d\n", m.cacheInfL1Miss.Load())
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"miss\",tier=\"inference_l2\"} %d\n", m.cacheInfL2Miss.Load())
	fmt.Fprintf(w, "dist_log_single_file_cache_lookups_total{status=\"miss\",tier=\"scan_l1\"} %d\n", m.cacheScanL1Miss.Load())

	// 7. 输入字节流
	fmt.Fprintf(w, "# HELP dist_log_single_file_input_bytes_total Total single-file AI input bytes by kind\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_input_bytes_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_input_bytes_total{kind=\"scanned\"} %d\n", m.bytesScanned.Load())
	fmt.Fprintf(w, "dist_log_single_file_input_bytes_total{kind=\"transfer\"} %d\n", m.bytesTransfer.Load())

	// 8. 实时临时磁盘消耗
	fmt.Fprintf(w, "# HELP dist_log_single_file_temp_bytes Current tracked temporary bytes for single-file AI\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_temp_bytes gauge\n")
	fmt.Fprintf(w, "dist_log_single_file_temp_bytes %d\n", tempBytes)

	// 9. Token 统计
	fmt.Fprintf(w, "# HELP dist_log_single_file_tokens_total Total tokens consumed by single-file AI by measurement kind\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_tokens_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_tokens_total{kind=\"actual\"} %d\n", m.tokensActual.Load())
	fmt.Fprintf(w, "dist_log_single_file_tokens_total{kind=\"estimated\"} %d\n", m.tokensEstimated.Load())

	// 10. Continuations 统计
	fmt.Fprintf(w, "# HELP dist_log_single_file_continuations_total Total continuation rounds across model and agent calls\n")
	fmt.Fprintf(w, "# TYPE dist_log_single_file_continuations_total counter\n")
	fmt.Fprintf(w, "dist_log_single_file_continuations_total %d\n", m.continuationsTotal.Load())
}
