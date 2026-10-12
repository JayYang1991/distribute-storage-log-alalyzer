package worker

import (
	"context"
	"os"
	"sync"

	"dist-log-analyzer/internal/model"
)

// NativeParseContext 传递给原生解析引擎的上下文参数
type NativeParseContext struct {
	TargetFilePath string
	TargetGroup    string // 目标分组名称或 ID，用于流式扫描列投影剪枝与按需返回
	StartTime      string
	EndTime        string
	MaxPoints      int
	BucketCount     int    // 时间分桶数 (用于 128 核热力图等超大日志的高性能分桶下采样，默认 800~1200)
	CoreDrilldown   string // 单核下钻标识 (如 "cpu37")，指定时仅返回该核心详细指标
	ViewMode        string // 期望视图模式 ("heatmap" | "line")
	MetricDimension      string // 指标透视维度 ("util" | "kernel" | "io" | "user")
	DeviceExcludePattern string // 排除设备模式 (正则或通配符列表)
	DeviceIncludePattern string // 包含设备模式 (正则或通配符列表)
	FileInfo             os.FileInfo
	Rule                 *model.ChartScriptRule // 当前匹配命中的图表规则 (包含 ClusterMappings 等配置)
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

// FindNativeParser 动态路由：根据规则设定或文件名特征匹配最适合的原生引擎
func FindNativeParser(rule *model.ChartScriptRule, filePath string) NativeChartParser {
	if rule == nil {
		return nil
	}

	nativeParsersMu.RLock()
	defer nativeParsersMu.RUnlock()

	// 1. 若规则显式指定了原生解释器 (如 Interpreter 为 "native:iostat")，精准直达
	if parser, ok := nativeParsers[rule.Interpreter]; ok {
		return parser
	}

	// 2. 启发式探测匹配
	for _, parser := range nativeParsers {
		if parser.Match(rule, filePath) {
			return parser
		}
	}

	return nil
}
