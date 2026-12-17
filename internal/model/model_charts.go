package model

import "time"

// ChartScriptRule 客户自定义时序图表解析脚本规则
type ChartScriptRule struct {
	ID                   string               `json:"id"`
	Name                 string               `json:"name"`                             // 规则名称，例如 "Linux iostat 磁盘性能与利用率"
	FilePattern          string               `json:"file_pattern"`                     // 目标文件名通配符/正则表达式，例如 "(?i).*iostat.*\.log$" 或 "**/iostat*.txt"
	Interpreter          string               `json:"interpreter"`                      // 解释器，如 "/usr/bin/python3" 或 "/bin/bash"
	ScriptContent        string               `json:"script_content"`                   // 脚本源码文本
	ScriptName           string               `json:"script_name"`                      // 上传原始文件名，如 "parse_iostat.py"
	Description          string               `json:"description"`                      // 规则描述与指标说明
	DeviceExcludePattern string               `json:"device_exclude_pattern,omitempty"` // 默认排除设备/对象正则或逗号通配符，如 "^(loop|dm-|ram|sr).*$" 或 "loop*,dm-*"
	DeviceIncludePattern string               `json:"device_include_pattern,omitempty"` // 默认只看设备/对象正则或逗号通配符，如 "^(sd|nvme).*$" 或 "sd*,nvme*"
	ClusterMappings      []FileClusterMapping `json:"cluster_mappings,omitempty"`       // 基于文件名特征匹配的用户自定义服务点位聚类分组
	EnableCompare        bool                 `json:"enable_compare"`                   // 是否允许跨节点共图对比 (默认关闭)
	Enabled              bool                 `json:"enabled"`                          // 是否启用
	IsBuiltin            bool                 `json:"is_builtin"`                       // 是否为系统内置出厂规则
	IsUserCustomized     bool                 `json:"is_user_customized"`               // 用户是否进行过自主调整 (防覆盖锁)
	DefaultVersion       int                  `json:"default_version"`                  // 出厂内置规则架构版本号
	CreatedAt            time.Time            `json:"created_at"`
	UpdatedAt            time.Time            `json:"updated_at"`
}

// PointClusterGroup 用户点位聚类分组定义
type PointClusterGroup struct {
	Name        string   `json:"name"`                  // 聚类组名称，如 "关键时延分析"
	Pattern     string   `json:"pattern"`               // 正则表达式，如 "^(WRITE_LATENCY|COMMIT_LATENCY).*"
	Description string   `json:"description,omitempty"` // 说明
	Metrics     []string `json:"metrics,omitempty"`     // 纳入该分组的指标列表，如 ["avg", "max"]
}

// FileClusterMapping 基于文件名特征的服务进程点位聚类映射
type FileClusterMapping struct {
	FilePattern           string              `json:"file_pattern"`                      // 文件名正则，如 "(?i).*osd.*pump\.log.*$"
	ServiceName           string              `json:"service_name"`                      // 服务名称，如 "OSD 存储守护进程"
	ExcludePointPattern   string              `json:"exclude_point_pattern,omitempty"`   // 该服务下需过滤/排除的点位正则，如 "(?i).*(debug|trace|tick|heartbeat|verbose).*"
	Clusters              []PointClusterGroup `json:"clusters"`                          // 用户显式配置的聚类列表
	LatencyPointPattern   string              `json:"latency_point_pattern,omitempty"`   // 时延点位正则 (选填，留空则完全保持原始值，如 ^.*lat$)
	BandwidthPointPattern string              `json:"bandwidth_point_pattern,omitempty"` // 带宽点位正则 (选填，留空则完全保持原始值，如 ^.*bytes$)
	QPSPointPattern       string              `json:"qps_point_pattern,omitempty"`       // 请求数点位正则 (选填，留空则完全保持原始值，如 ^.*(req|msg)$)
	LatencyUnit           string              `json:"latency_unit,omitempty"`            // 时延基准单位: "ms" | "us" | "us_raw" | "s" (留空默认 "ms")
}

// ChartXAxis 图表横坐标配置
type ChartXAxis struct {
	Label       string   `json:"label"`                  // 横坐标标题，如 "采集时间"
	Type        string   `json:"type"`                   // "time" | "category"
	Data        []string `json:"data"`                   // 时间标签数组，如 ["14:00:01", "14:00:02"]
	LineNumbers []int    `json:"line_numbers,omitempty"` // 采样点对应的原始物理行号数组 (用于 100% 精确穿透)
}

// ChartSeries 图表指标数据系列
type ChartSeries struct {
	Name        string            `json:"name"`                   // 展示全名，如 "sda: 最大写时延"
	Metric      string            `json:"metric,omitempty"`       // 纯指标标识，如 "w_await"
	Group       string            `json:"group,omitempty"`        // 业务大类分组，如 "时延分析 (ms)"、"IO 大小与队列"
	Groups      []string          `json:"groups,omitempty"`       // 所属多业务分组列表 (支持单点位共享归属于多个业务分组)
	Target      string            `json:"target,omitempty"`       // 对应目标对象/设备，如 "sda"、"osd.12"
	Unit        string            `json:"unit"`                   // 单位，如 "%", "KB/s", "ms", "IOPS"
	ChartType   string            `json:"chart_type,omitempty"`   // "line" | "area" | "bar"
	Color       string            `json:"color,omitempty"`        // 专属折线与图例颜色 (如 "#38bdf8")，为空则由前端智能调色盘渲染
	Tags        map[string]string `json:"tags,omitempty"`         // 灵活维度标签，如 {"device": "sda", "direction": "write"}
	Data        []float64         `json:"data"`                   // 对应的数值数组
	LineNumbers []int             `json:"line_numbers,omitempty"` // 该系列每个采样点对应的原始物理行号 (用于精准穿透)
}

// ChartGroupMeta 时序指标分组元数据
type ChartGroupMeta struct {
	ID            string   `json:"id"`                        // 分组标识，如 "latency"
	Name          string   `json:"name"`                      // 分组名称，如 "时延分析 (ms)"
	Unit          string   `json:"unit"`                      // 该分组统一单位，如 "ms"
	Count         int      `json:"count"`                     // 包含的系列数量
	Description   string   `json:"description,omitempty"`     // 分组说明
	ViewMode      string   `json:"view_mode,omitempty"`       // 该分组推荐的视图模式 ("line" | "heatmap" | "bar")
	IsUserDefined bool     `json:"is_user_defined,omitempty"` // 是否为用户显式配置的聚类组 (前端优先展示与高光标记)
	Points        []string `json:"points,omitempty"`          // 该分组下包含的所有点位名称（轻量元数据，供前端下拉点位选择器直接消费）
}

// ChartAnomaly 突变异常点
type ChartAnomaly struct {
	Time       string  `json:"time"`                  // 发生时间戳
	Index      int     `json:"index"`                 // 对应横坐标的数据点索引
	Metric     string  `json:"metric"`                // 突变指标系列名称
	Value      float64 `json:"value"`                 // 突变时刻数值
	Severity   string  `json:"severity"`              // CRITICAL | WARNING
	Reason     string  `json:"reason"`                // 突变描述，如 "利用率骤增至 99.8% (+86.3%)"
	LineNumber int     `json:"line_number,omitempty"` // 原始日志文件对应的绝对行号 (用于穿透高亮)
	Diff       float64 `json:"diff,omitempty"`        // 突变跳变/跃变绝对值 (用于排序 Top 变化)
}

// ChartQuantiles 全核整体统计分位数时序，供上方概览带渲染
type ChartQuantiles struct {
	Max []float64 `json:"max"` // 各时间桶内全核最高利用率 (保留瞬态突变峰值)
	P95 []float64 `json:"p95"` // 各时间桶内 P95 分位数
	Avg []float64 `json:"avg"` // 各时间桶内全核平均利用率
	Min []float64 `json:"min"` // 各时间桶内最低利用率
}

// ChartCoreSummary 记录单核全局负载峰值、均值与根因分布，供前端 0ms 即时排序与根因看板呈现
type ChartCoreSummary struct {
	Core          string  `json:"core"`                // 核心名，如 "cpu37"
	PeakUtil      float64 `json:"peak_util"`           // 峰值总利用率 (%)
	PeakLine      int     `json:"peak_line,omitempty"` // 峰值对应物理行号溯源
	PeakTime      string  `json:"peak_time,omitempty"` // 峰值对应时间戳
	AvgUtil       float64 `json:"avg_util"`            // 平均总利用率 (%)
	PeakUsr       float64 `json:"peak_usr"`            // 峰值用户态 (%)
	AvgUsr        float64 `json:"avg_usr"`             // 平均用户态 (%)
	PeakSys       float64 `json:"peak_sys"`            // 峰值内核态 (%)
	AvgSys        float64 `json:"avg_sys"`             // 平均内核态 (%)
	PeakSoft      float64 `json:"peak_soft"`           // 峰值软中断 (%)
	AvgSoft       float64 `json:"avg_soft"`            // 平均软中断 (%)
	PeakIowait    float64 `json:"peak_iowait"`         // 峰值IO等待 (%)
	AvgIowait     float64 `json:"avg_iowait"`          // 平均IO等待 (%)
	PeakSteal     float64 `json:"peak_steal"`          // 峰值虚拟化窃取 (%)
	AvgSteal      float64 `json:"avg_steal"`           // 平均虚拟化窃取 (%)
	DominantCause string  `json:"dominant_cause"`      // 主要瓶颈根因: "soft" | "iowait" | "sys" | "usr" | "steal" | "normal"
}

// DiskMediaType 存储介质分类
type DiskMediaType string

const (
	MediaNVMeSSD    DiskMediaType = "nvme_ssd"     // NVMe 固态硬盘 (时延基线 0.05~0.5ms)
	MediaSASSSD     DiskMediaType = "sas_ssd"      // SAS 固态硬盘 (时延基线 0.2~1.5ms)
	MediaSATASSD    DiskMediaType = "sata_ssd"     // SATA 固态硬盘 (时延基线 0.5~2.5ms)
	MediaSATASASSSD DiskMediaType = "sata_sas_ssd" // SATA/SAS 固态硬盘 (未区分子类型，时延基线 0.5~2.5ms)
	MediaSASHDD     DiskMediaType = "sas_hdd"      // SAS 机械硬盘 10k/15k (时延基线 3~8ms)
	MediaSATAHDD    DiskMediaType = "sata_hdd"     // SATA 机械硬盘 7.2k (时延基线 8~18ms)
	MediaGeneric    DiskMediaType = "generic"      // 通用/虚拟介质
)

// ChartDeviceSummary 记录单个磁盘全局负载峰值、均值与慢盘根因诊断
type ChartDeviceSummary struct {
	Device         string        `json:"device"`                   // 磁盘名，如 "sda", "nvme0n1"
	MediaType      DiskMediaType `json:"media_type"`               // 推断或匹配到的介质类型
	MediaReason    string        `json:"media_reason,omitempty"`   // 介质判定依据 (如 "命名匹配: nvme", "动态指纹: 谷值时延0.4ms")
	PeakUtil       float64       `json:"peak_util"`                // 峰值利用率 (%)
	PeakLine       int           `json:"peak_line,omitempty"`      // 峰值对应物理行号溯源
	PeakTime       string        `json:"peak_time,omitempty"`      // 峰值对应时间戳
	AvgUtil        float64       `json:"avg_util"`                 // 平均利用率 (%)
	PeakReadAwait  float64       `json:"peak_r_await"`             // 峰值读时延 (ms)
	AvgReadAwait   float64       `json:"avg_r_await"`              // 平均读时延 (ms)
	PeakWriteAwait float64       `json:"peak_w_await"`             // 峰值写时延 (ms)
	AvgWriteAwait  float64       `json:"avg_w_await"`              // 平均写时延 (ms)
	PeakIOPS       float64       `json:"peak_iops"`                // 峰值总 IOPS
	AvgIOPS        float64       `json:"avg_iops"`                 // 平均总 IOPS
	PeakQueue      float64       `json:"peak_queue"`               // 峰值队列深度 (aqu-sz)
	AvgQueue       float64       `json:"avg_queue"`                // 平均队列深度
	PeerSkewRatio  float64       `json:"peer_skew_ratio"`          // 同侪偏斜倍数 (相比同类组中位数的倍数)
	SlowDiskScore  float64       `json:"slow_disk_score"`          // 综合慢盘偏斜指数 (0.0~100.0)
	DominantCause  string        `json:"dominant_cause"`           // "slow_disk" | "saturated" | "skew" | "normal"
	DiagnosisDesc  string        `json:"diagnosis_desc,omitempty"` // 人类可读诊断结论 (如 "NVMe 读时延 12.8ms 超标严重, 疑为坏道/GC卡死")
}

// ChartHeatmapDimension 单个指标维度的预分桶热力矩阵与分位数
type ChartHeatmapDimension struct {
	Metric     string         `json:"metric"`                // 指标标签 (如 "%util", "r_await")
	Matrix     [][]float64    `json:"matrix"`                // M 设备/核 × N 分桶数据矩阵
	LineMatrix [][]int        `json:"line_matrix,omitempty"` // M 设备/核 × N 分桶峰值物理行号矩阵
	Quantiles  ChartQuantiles `json:"quantiles"`             // 对应的时序分位数曲线
}

// ChartHeatmapData 多核 CPU / 磁盘阵列时序热力图与分位数概览数据
type ChartHeatmapData struct {
	Cores           []string                         `json:"cores"`                      // 核心/设备标识列表，如 ["sda", "sdb"] 或 ["cpu0", "cpu1"]
	Timestamps      []string                         `json:"timestamps"`                 // 时间分桶序列 (对应矩阵各列)
	Matrix          [][]float64                      `json:"matrix"`                     // 矩阵数据: M 行 × N 列，Matrix[devIdx][timeIdx]
	LineMatrix      [][]int                          `json:"line_matrix,omitempty"`      // 物理行号矩阵: M 行 × N 列，LineMatrix[devIdx][timeIdx]
	Quantiles       ChartQuantiles                   `json:"quantiles"`                  // 全局分位数时序，供上方概览带渲染
	Metric          string                           `json:"metric"`                     // 当前呈现的主指标名称，如 "%util"
	MetricDimension string                           `json:"metric_dimension,omitempty"` // 当前透视维度: "util" | "read_latency" | "write_latency" | "read_iops" | "write_iops"
	CoreSummaries   []ChartCoreSummary               `json:"core_summaries,omitempty"`   // 全核统计汇总
	DeviceSummaries []ChartDeviceSummary             `json:"device_summaries,omitempty"` // 全盘统计与慢盘诊断汇总
	Dimensions      map[string]ChartHeatmapDimension `json:"dimensions,omitempty"`       // 所有指标维度预分桶数据字典 (支持前端 0ms 本地切换)
}

// FlameGraphNode 火焰图单节点树结构
type FlameGraphNode struct {
	Name        string            `json:"name"`                   // 符号/函数名，如 "vfs_write", "fio"
	Value       int64             `json:"value"`                  // 总采样数 (含自身与子调用)
	Self        int64             `json:"self"`                   // 自身采样数 (仅当前函数占用)
	Children    []*FlameGraphNode `json:"children,omitempty"`     // 子调用栈数组
	Percent     float64           `json:"percent,omitempty"`      // 占全局总采样的百分比 (0~100)
	SelfPercent float64           `json:"self_percent,omitempty"` // 自身采样占全局的百分比
	Module      string            `json:"module,omitempty"`       // 所属内核模块或动态库 (如 "[kernel.kallsyms]", "libc.so")
}

// FlameGraphHotFunc 性能热点函数条目
type FlameGraphHotFunc struct {
	Name         string  `json:"name"`          // 函数名
	Module       string  `json:"module"`        // 所属模块或库
	SelfSamples  int64   `json:"self_samples"`  // 自身采样数 (Self Time)
	SelfPercent  float64 `json:"self_percent"`  // 自身占比 (%)
	TotalSamples int64   `json:"total_samples"` // 总采样数 (Total Time)
	TotalPercent float64 `json:"total_percent"` // 总占比 (%)
}

// FlameGraphHotModule 按共享库(.so)/二进制/内核模块聚合的性能热点条目
type FlameGraphHotModule struct {
	Module       string   `json:"module"`                  // 模块展示名 (如 "libcamx.so", "surfaceflinger", "[kernel]")
	FullPath     string   `json:"full_path,omitempty"`     // 原始完整路径 (如 "/vendor/lib64/libcamx.so")
	Category     string   `json:"category,omitempty"`      // 分类: "so" | "binary" | "kernel" | "jit" | "unknown"
	SelfSamples  int64    `json:"self_samples"`            // 叶子自身采样数 (实际 CPU 落在该模块内)
	SelfPercent  float64  `json:"self_percent"`            // 自身占比 (%)
	TotalSamples int64    `json:"total_samples"`           // 包含调用链总采样数 (按样本去重)
	TotalPercent float64  `json:"total_percent"`           // 包含占比 (%)
	TopProcesses []string `json:"top_processes,omitempty"` // 主要关联进程 (Top 3)
}

// ChartFlamegraphData 火焰图全景数据载荷
type ChartFlamegraphData struct {
	Root         *FlameGraphNode       `json:"root"`                    // 根节点
	TotalSamples int64                 `json:"total_samples"`           // 总采样样本数
	MaxDepth     int                   `json:"max_depth"`               // 最大栈深度
	EventName    string                `json:"event_name,omitempty"`    // 采样事件 (如 "cycles", "cpu-clock")
	SymbolMode   string                `json:"symbol_mode,omitempty"`   // "dso_only" | "mixed" | "symbolized"
	SymbolNotice string                `json:"symbol_notice,omitempty"` // 无符号/跨环境防污染提示文案
	TopFunctions []FlameGraphHotFunc   `json:"top_functions,omitempty"` // Top 热点函数排行榜
	TopModules   []FlameGraphHotModule `json:"top_modules,omitempty"`   // Top SO / 二进制 / 内核模块占用排行
	Processes    []string              `json:"processes,omitempty"`     // 涉及的进程/命令列表 (COMM)
}

// ChartDataResponse 完整的时序图表响应数据载荷
type ChartDataResponse struct {
	Title                string               `json:"title"`                            // 图表主标题
	Description          string               `json:"description,omitempty"`            // 图表辅助描述
	XAxis                ChartXAxis           `json:"x_axis"`                           // 横坐标定义
	Series               []ChartSeries        `json:"series"`                           // 指标系列数据
	Groups               []ChartGroupMeta     `json:"groups,omitempty"`                 // 指标分组元数据列表
	AvailablePoints      []string             `json:"available_points,omitempty"`       // 当前日志文件提取到的全量打点点位名称列表 (轻量名录，供点位梳理使用)
	Anomalies            []ChartAnomaly       `json:"anomalies,omitempty"`              // 识别出的突变异常事件列表
	TotalPoints          int                  `json:"total_points"`                     // 原始全量点位总数
	Downsampled          bool                 `json:"downsampled"`                      // 是否经过了框架自动极值降采样
	Resolution           string               `json:"resolution,omitempty"`             // 当前分辨率描述 (如 "降采样全景 (1500点)" 或 "高精原始秒级点位")
	StartTime            string               `json:"start_time,omitempty"`             // 当前视口起始时间
	EndTime              string               `json:"end_time,omitempty"`               // 当前视口结束时间
	MatchedFile          string               `json:"matched_file,omitempty"`           // 命中的日志文件相对路径
	ScriptRuleID         string               `json:"script_rule_id,omitempty"`         // 执行的脚本规则ID
	Heatmap              *ChartHeatmapData    `json:"heatmap,omitempty"`                // 多核 CPU 时序热力图及分位数概览
	Flamegraph           *ChartFlamegraphData `json:"flamegraph,omitempty"`             // 调用栈火焰图全景数据
	SelectedCore         string               `json:"selected_core,omitempty"`          // 当前下钻的特定单核标识 (如 "cpu37")
	ViewMode             string               `json:"view_mode,omitempty"`              // 建议或当前展示模式 ("heatmap" | "line" | "flamegraph")
	TimeFormat           string               `json:"time_format,omitempty"`            // 原始日志时间制式 ("12h" | "24h")
	DeviceExcludePattern string               `json:"device_exclude_pattern,omitempty"` // 当前生效的设备排除模式
	DeviceIncludePattern string               `json:"device_include_pattern,omitempty"` // 当前生效的设备包含模式
	FilteredDeviceCount  int                  `json:"filtered_device_count,omitempty"`  // 本次过滤掉的设备/对象数量
}

// AvailableChartItem 归档包中嗅探识别到的单个可用图表项
type AvailableChartItem struct {
	FileRelativePath  string   `json:"file_relative_path"`  // 归档内相对路径，如 "storage-node-01/var/log/iostat.log"
	FileName          string   `json:"file_name"`           // 文件名，如 "iostat.log"
	FileSize          int64    `json:"file_size"`           // 文件字节大小
	FileSizeFormatted string   `json:"file_size_formatted"` // 人类可读大小，如 "42.5 MB"
	HostOrNode        string   `json:"host_or_node"`        // 推断出的主机或节点名，如 "storage-node-01"
	RuleID            string   `json:"rule_id"`             // 匹配命中的图表解析规则ID
	RuleName          string   `json:"rule_name"`           // 规则显示名称
	Category          string   `json:"category"`            // 指标分类: "disk" | "cpu" | "memory" | "network" | "interrupts" | "perf" | "pump" | "custom"
	CategoryLabel     string   `json:"category_label"`      // 分类标签: "磁盘 I/O" | "CPU 与负载" 等
	CategoryIcon      string   `json:"category_icon"`       // 图标，如 "💽", "⚡", "🧠", "🌐", "🔀", "🔥", "📊"
	Interpreter       string   `json:"interpreter"`         // 解释器 ("native:iostat" 等)
	ViewMode          string   `json:"view_mode"`           // 建议视图 ("line" | "heatmap" | "flamegraph")
	Description       string   `json:"description"`         // 规则描述
	MetricTags        []string `json:"metric_tags"`         // 典型指标标签预览
}

// ChartCategoryCount 分类统计元数据
type ChartCategoryCount struct {
	Key   string `json:"key"`   // "disk", "cpu", etc.
	Label string `json:"label"` // "磁盘 I/O"
	Icon  string `json:"icon"`  // "💽"
	Count int    `json:"count"`
}

// ChartFamily 相同图表类型在多节点间的聚类家族定义 (支持按图表分类展示不同节点)
type ChartFamily struct {
	FamilyID       string               `json:"family_id"`       // 家族唯一代号，如 "family_chart_script_iostat_default"
	RuleID         string               `json:"rule_id"`         // 对应规则ID
	RuleName       string               `json:"rule_name"`       // 规则名称
	Category       string               `json:"category"`        // 分类代码
	CategoryLabel  string               `json:"category_label"`  // 分类标签
	CategoryIcon   string               `json:"category_icon"`   // 分类图标
	ViewMode       string               `json:"view_mode"`       // "line" | "heatmap" | "flamegraph"
	SupportedModes []string             `json:"supported_modes"` // ["overlay", "delta"]
	MetricOptions  []string             `json:"metric_options"`  // 适合对比的核心指标清单
	CompareEnabled bool                 `json:"compare_enabled"` // 对应规则是否开启了跨节点共图对比
	NodeCount      int                  `json:"node_count"`      // 覆盖节点数
	NodeItems      []AvailableChartItem `json:"node_items"`      // 各节点对应的文件条目
}

// AvailableChartsResponse 归档包可用图表发现清单完整响应载荷
type AvailableChartsResponse struct {
	ArchiveID   string               `json:"archive_id"`
	ArchiveName string               `json:"archive_name"`
	TotalCharts int                  `json:"total_charts"`
	Categories  []ChartCategoryCount `json:"categories"`
	Nodes       []string             `json:"nodes"`
	Families    []ChartFamily        `json:"families"`
	Charts      []AvailableChartItem `json:"charts"`
}

// ChartCompareRequest 多节点共图对比请求载荷
type ChartCompareRequest struct {
	ArchiveID    string   `json:"archive_id"`
	RuleID       string   `json:"rule_id"`
	FilePaths    []string `json:"file_paths"`
	Nodes        []string `json:"nodes,omitempty"`
	TargetGroup  string   `json:"target_group,omitempty"`  // 目标指标分组 (复用单节点独立查看的 Groups，如 "磁盘利用率"、"CPU利用率分布")
	Metric       string   `json:"metric,omitempty"`        // 单指标 (向后兼容)
	Metrics      []string `json:"metrics,omitempty"`       // 用户勾选指定的 1 个或多个指标
	TargetDevice string   `json:"target_device,omitempty"` // 可选设备过滤 (针对 iostat 等多盘文件)
	StartTime    string   `json:"start_time,omitempty"`
	EndTime      string   `json:"end_time,omitempty"`
	MaxPoints    int      `json:"max_points,omitempty"`
	CompareMode  string   `json:"compare_mode,omitempty"` // "overlay" | "delta"
}

// MetricCompareGroup 单个指标在多个节点上的时序折线对比组
type MetricCompareGroup struct {
	Metric string        `json:"metric"` // 指标名称，如 "%util"
	Unit   string        `json:"unit"`   // 指标单位，如 "%" 或 "ms"
	Series []ChartSeries `json:"series"` // 该指标下各节点的折线系列
}

// NodeComparisonSkew 记录各节点在对比周期内的离群偏斜度统计
type NodeComparisonSkew struct {
	Node      string  `json:"node"`
	PeakValue float64 `json:"peak_value"`
	AvgValue  float64 `json:"avg_value"`
	SkewRatio float64 `json:"skew_ratio"`
	IsOutlier bool    `json:"is_outlier"`
	SlowScore float64 `json:"slow_score"`
}

// MultiNodeChartResponse 多节点共图对比响应数据载荷
type MultiNodeChartResponse struct {
	Title            string               `json:"title"`
	Metric           string               `json:"metric"`
	Metrics          []string             `json:"metrics,omitempty"`
	Unit             string               `json:"unit"`
	XAxis            ChartXAxis           `json:"x_axis"`
	Series           []ChartSeries        `json:"series"`
	MetricCharts     []MetricCompareGroup `json:"metric_charts,omitempty"` // 用户勾选的 1 个或多个指标对应的多节点对比折线图组
	BaselineSeries   *ChartSeries         `json:"baseline_series,omitempty"`
	DeltaSeries      []ChartSeries        `json:"delta_series,omitempty"`
	NodeSkews        []NodeComparisonSkew `json:"node_skews,omitempty"`
	Groups           []ChartGroupMeta     `json:"groups,omitempty"`        // 所有节点汇总的指标性能分组 (复用独立查看)
	TargetGroup      string               `json:"target_group,omitempty"`  // 当前生效的指标分组
	GroupMetrics     map[string][]string  `json:"group_metrics,omitempty"` // 各分组包含的指标标识列表 (Group -> []Metric)
	MetricLabels     map[string]string    `json:"metric_labels,omitempty"` // 指标展示名映射 (Metric -> Label)
	AvailableMetrics []string             `json:"available_metrics"`
	AvailableDevices []string             `json:"available_devices,omitempty"` // 可选设备清单 (如 sda, sdb 等)
	Downsampled      bool                 `json:"downsampled"`
}
