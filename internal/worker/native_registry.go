package worker

import (
	"context"
	"os"
	"sort"
	"strings"
	"sync"

	"dist-log-analyzer/internal/model"
)

var builtinRuleIDToNativeParserID = map[string]string{
	"chart_script_iostat_default":     "native:iostat",
	"chart_script_sar_dev_default":    "native:sar_dev",
	"chart_script_buddyinfo_default":  "native:buddyinfo",
	"chart_script_vmstat_default":     "native:vmstat",
	"chart_script_meminfo_default":    "native:meminfo",
	"chart_script_ipcs_default":       "native:ipcs",
	"chart_script_mpstat_default":     "native:mpstat",
	"chart_script_cpu_default":        "native:mpstat",
	"chart_script_interrupts_default": "native:interrupts",
	"chart_script_irq_default":        "native:interrupts",
	"chart_script_perf_default":       "native:perf",
	"chart_script_pump_default":       "native:pump",
}

// FindNativeParser 动态路由：根据规则设定或文件名特征匹配最适合的原生引擎
func FindNativeParser(rule *model.ChartScriptRule, filePath string) NativeChartParser {
	if rule == nil {
		return nil
	}

	nativeParsersMu.RLock()
	defer nativeParsersMu.RUnlock()

	interpreter := strings.TrimSpace(rule.Interpreter)
	if interpreter != "" {
		if strings.HasPrefix(interpreter, "native:") {
			if interpreter == "native:cpu" {
				return nativeParsers["native:mpstat"]
			}
			return nativeParsers[interpreter]
		}
		// 显式指定了外部解释器（如 /usr/bin/python3, /bin/bash 等），必须执行自定义脚本，绝不能被原生引擎拦截
		return nil
	}

	// 规则未显式指定解释器：优先根据官方内置规则 ID 确定性精准路由
	if rule.ID != "" {
		if parserID, ok := builtinRuleIDToNativeParserID[rule.ID]; ok {
			if parser, exists := nativeParsers[parserID]; exists {
				return parser
			}
		}
	}

	// 若规则自带自定义脚本内容，且不是官方内置规则，说明是自定义脚本，不能被文件名启发式旁路拦截
	if strings.TrimSpace(rule.ScriptContent) != "" {
		return nil
	}

	// 确定性顺序的启发式探测匹配（按 parser ID 字典序稳定遍历，避免 map 随机迭代）
	parserIDs := make([]string, 0, len(nativeParsers))
	for id := range nativeParsers {
		parserIDs = append(parserIDs, id)
	}
	sort.Strings(parserIDs)

	for _, id := range parserIDs {
		parser := nativeParsers[id]
		if parser.Match(rule, filePath) {
			return parser
		}
	}

	return nil
}

// NativeParseContext 传递给原生解析引擎的上下文参数
type NativeParseContext struct {
	TargetFilePath       string
	TargetGroup          string // 目标分组名称或 ID，用于流式扫描列投影剪枝与按需返回
	TargetPoints         string // 定向点位过滤 (逗号分隔或单个点位名，指定时仅返回这些点位的 series)
	StartTime            string
	EndTime              string
	MaxPoints            int
	BucketCount          int    // 时间分桶数 (用于 128 核热力图等超大日志的高性能分桶下采样，默认 800~1200)
	CoreDrilldown        string // 单核下钻标识 (如 "cpu37")，指定时仅返回该核心详细指标
	ViewMode             string // 期望视图模式 ("heatmap" | "line")
	MetricDimension      string // 指标透视维度 ("util" | "kernel" | "io" | "user")
	DeviceExcludePattern string // 排除设备模式 (正则或通配符列表)
	DeviceIncludePattern string // 包含设备模式 (正则或通配符列表)
	FileInfo             os.FileInfo
	Rule                 *model.ChartScriptRule // 当前匹配命中的图表规则 (包含 ClusterMappings 等配置)
	ForceStreaming       bool                   // 测试或特殊场景：单次调用强制启用流式归约器并发路径 (解决 #1)
	ChunkSizeBytes       int64                  // 测试或调优：单次调用自定义切片分块大小，允许用小文件强制切分为多个 worker (解决 #1)
	MaxWorkers           int                    // 测试或调优：显式指定并发 worker 数上限 (解决 #1)
	MaxTargets           int                    // 资源预算测试与保护：最大 Target 目标基数上限 (解决 #3)
	MaxMemoryBudget      int64                  // 资源预算测试与保护：最大内存分配字节预算 (解决 #3)
}

// NativeChartParser 所有 Go 原生时序解析插件必须遵循的接口契约
type NativeChartParser interface {
	// ID 返回引擎的唯一代号，如 "native:iostat", "native:vmstat"
	ID() string
	// Name 返回引擎的展示名称，如 "Go 原生 iostat 引擎 (内置)"
	Name() string
	// Description 返回引擎的说明描述
	Description() string
	// Match 根据规则配置与目标文件路径判定是否承接解析
	Match(rule *model.ChartScriptRule, filePath string) bool
	// ParseStream 执行零拷贝流式极速解析
	ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error)
}

// NativeChartParserInfo 用于前端与 API 查询的原生引擎元数据描述
type NativeChartParserInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

var (
	nativeParsersMu sync.RWMutex
	nativeParsers   = make(map[string]NativeChartParser)
)

// RegisterNativeParser 供各原生解析引擎在 init() 中自注册
func RegisterNativeParser(parser NativeChartParser) {
	if parser == nil {
		return
	}
	nativeParsersMu.Lock()
	defer nativeParsersMu.Unlock()
	nativeParsers[parser.ID()] = parser
}

// GetNativeParser 根据引擎 ID 获取对应的原生解析器
func GetNativeParser(id string) NativeChartParser {
	nativeParsersMu.RLock()
	defer nativeParsersMu.RUnlock()
	return nativeParsers[id]
}

// ListNativeParsers 获取已注册的所有原生引擎元数据列表
func ListNativeParsers() []NativeChartParserInfo {
	nativeParsersMu.RLock()
	defer nativeParsersMu.RUnlock()

	list := make([]NativeChartParserInfo, 0, len(nativeParsers))
	for _, p := range nativeParsers {
		list = append(list, NativeChartParserInfo{
			ID:          p.ID(),
			Name:        p.Name(),
			Description: p.Description(),
		})
	}
	return list
}
