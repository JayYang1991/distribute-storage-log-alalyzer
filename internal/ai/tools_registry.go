package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// DiffService 归档差异对比契约接口
type DiffService interface {
	CompareArchiveScopes(ctx context.Context, archiveIDA, archiveIDB string) (*model.DiffReport, error)
}

// ArchiveSearchService routes searches to the node that owns the archive.
type ArchiveSearchService interface {
	SearchArchive(ctx context.Context, user *model.User, archiveID string, query model.SearchQuery) (*model.SearchResponse, error)
}

// ArchiveCatalogService discovers files and charts on the archive's storage node.
type ArchiveCatalogService interface {
	ListArchiveFiles(context.Context, *model.User, string) ([]*model.LogFileItem, error)
	ListArchiveCharts(context.Context, *model.User, string) (*model.AvailableChartsResponse, error)
}

// ToolEnvironment 工具执行环境上下文
type ToolEnvironment struct {
	ArchiveID        string
	ExtractDir       string
	Report           *model.DiagnosisReport
	Store            *store.Store
	CurrentUser      *model.User
	DiffService      DiffService
	SearchService    ArchiveSearchService
	CatalogService   ArchiveCatalogService
	CanAccessArchive func(user *model.User, archiveID string) bool
}

// ToolHandler 标准工具执行处理函数
type ToolHandler func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error)

// ToolContract 契约化工具定义
type ToolContract struct {
	Name               string
	Aliases            []string
	Description        string
	RequiredPermission string
	Timeout            time.Duration
	Handler            ToolHandler
}

// ToolRegistry 集中工具注册表
type ToolRegistry struct {
	mu      sync.RWMutex
	tools   map[string]*ToolContract
	aliases map[string]string
}

// NewDefaultToolRegistry 初始化排障工具注册表
func NewDefaultToolRegistry() *ToolRegistry {
	reg := &ToolRegistry{
		tools:   make(map[string]*ToolContract),
		aliases: make(map[string]string),
	}

	reg.registerDefaultTools()
	return reg
}

func (tr *ToolRegistry) Register(tc *ToolContract) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	nameLower := strings.ToLower(tc.Name)
	tr.tools[nameLower] = tc
	for _, alias := range tc.Aliases {
		tr.aliases[strings.ToLower(alias)] = nameLower
	}
}

func (tr *ToolRegistry) Get(name string) *ToolContract {
	tr.mu.RLock()
	defer tr.mu.RUnlock()
	clean := strings.ToLower(strings.TrimSpace(name))
	if target, ok := tr.aliases[clean]; ok {
		clean = target
	}
	return tr.tools[clean]
}

// GeneratePromptCatalog 动态生成注入给大模型的工具目录与调用协议
func (tr *ToolRegistry) GeneratePromptCatalog() string {
	tr.mu.RLock()
	defer tr.mu.RUnlock()

	var sb strings.Builder
	sb.WriteString("【可用自主探查工具目录 (Tool Catalog)】\n")
	sb.WriteString("你可以通过 ReAct 协议调用以下工具来探查客观事实。严禁猜测日志行数或伪造未验证的事实：\n\n")

	names := make([]string, 0, len(tr.tools))
	for name := range tr.tools {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		tool := tr.tools[name]
		sb.WriteString(fmt.Sprintf("- 工具名称: %s\n", tool.Name))
		sb.WriteString(fmt.Sprintf("  功能说明: %s\n", tool.Description))
		switch tool.Name {
		case "search_archive_logs":
			sb.WriteString("  参数格式: {\"keyword\": \"关键词\", \"terms\": [\"关键词1\", \"关键词2\"], \"operator\": \"AND|OR\", \"level\": \"ERROR|WARN|INFO|ALL\", \"file_path\": \"可选相对路径\", \"file_paths\": [\"路径1\"], \"is_regex\": false, \"case_sensitive\": false, \"max_results\": 10}\n")
			sb.WriteString("  用户未指定具体文件时，使用此工具检索整个当前日志包，省略路径过滤；err 等检索词不是文件路径，禁止猜测文件名。\n")
		case "search_log_pattern":
			sb.WriteString("  参数格式: {\"file_path\": \"相对路径\", \"pattern\": \"搜索模式\", \"max_matches\": 10}\n")
		case "read_log_window":
			sb.WriteString("  参数格式: {\"file_path\": \"相对路径\", \"start_line\": 100, \"end_line\": 150}\n")
		case "query_peer_log":
			sb.WriteString("  参数格式: {\"target\": \"对端节点或守护进程\", \"timestamp\": \"2026-10-16 10:30:00\", \"window_sec\": 30, \"keyword\": \"关键词\"}\n")
		case "analyze_log_clusters":
			sb.WriteString("  参数格式: {\"file_path\": \"相对路径\", \"level\": \"ALL\", \"top_k\": 5, \"max_lines\": 5000}\n")
		case "get_log_timeseries":
			sb.WriteString("  参数格式: {\"file_path\": \"相对路径\", \"level\": \"ERROR\"}\n")
		case "inspect_device_metric":
			sb.WriteString("  参数格式: {\"device_name\": \"目标设备名如 osd.2\"}\n")
		case "list_archive_charts":
			sb.WriteString("  参数格式: {\"filter\":\"可选图表类型/节点/路径，例如 perf 或 iostat\"}。用户要求特定图表时带上 filter，再给出 open_charts 动作；图表目录无需通过日志时序工具探测。\n")
		case "list_archive_files":
			sb.WriteString("  参数格式: {\"name\":\"客户描述的文件名或路径片段\"}。返回真实完整相对路径；重名须让客户选择。\n")
		case "execute_archive_diff":
			sb.WriteString("  参数格式: {\"baseline_archive_id\": \"基准归档ID\"}\n")
		case "read_diagnosis_report":
			sb.WriteString("  参数格式: {}\n")
		case "analyze_business_workflow":
			sb.WriteString("  参数格式: {}\n")
		default:
			sb.WriteString("  参数格式: {}\n")
		}
		sb.WriteString("\n")
	}

	sb.WriteString("【ReAct 自主探查调用协议规范】\n")
	sb.WriteString("当需要调动工具查证事实时，请严格遵循以下纯文本格式输出（一次仅输出一步）：\n")
	sb.WriteString("Thought: 说明当前排查意图与下一步探查理由\n")
	sb.WriteString("Action: <tool_name>\n")
	sb.WriteString("Action Input: <严格的单行或多行合法 JSON 参数>\n\n")
	sb.WriteString("系统执行完毕后会回注真实客观的 [Observation: ...]。\n")
	sb.WriteString("当已获得足够证据得出排障结论，或探查结束时，请直接给出最终结论，必须以 Final Answer: 开头：\n")
	sb.WriteString("Final Answer: 面向运维工程师的最终排障结论与操作处置建议\n\n")

	return sb.String()
}

// Execute 统一分发并执行工具
func (tr *ToolRegistry) Execute(ctx context.Context, env *ToolEnvironment, toolName, actionInput string) *model.ToolResult {
	contract := tr.Get(toolName)
	if contract == nil {
		return &model.ToolResult{
			Status:    "failed",
			ErrorCode: "unknown_tool",
			RawText:   fmt.Sprintf("[Observation Error: 未知工具名称 [%s]]", toolName),
		}
	}

	// 严格权限检查
	if contract.RequiredPermission != "" {
		if env == nil || env.CurrentUser == nil {
			return &model.ToolResult{
				Status:    "failed",
				ErrorCode: "unauthorized",
				RawText:   fmt.Sprintf("[Observation Error: 执行工具 [%s] 缺少已验证的用户上下文，拒绝执行]", toolName),
			}
		}
		if env.CurrentUser.Role != "admin" && !env.CurrentUser.HasPermission(contract.RequiredPermission) {
			return &model.ToolResult{
				Status:    "failed",
				ErrorCode: "permission_denied",
				RawText:   fmt.Sprintf("[Observation Error: 缺少执行该工具所需的权限: %s]", contract.RequiredPermission),
			}
		}
	}

	timeout := contract.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	toolCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := contract.Handler(toolCtx, env, actionInput)
	if err != nil {
		return &model.ToolResult{
			Status:    "failed",
			ErrorCode: "tool_execution_error",
			RawText:   fmt.Sprintf("[Observation Error: %v]", err),
		}
	}

	if res == nil {
		res = &model.ToolResult{Status: "success"}
	}
	if res.Status == "" {
		res.Status = "success"
	}
	return res
}

func (tr *ToolRegistry) registerDefaultTools() {
	// 1. search_archive_logs
	tr.Register(&ToolContract{
		Name:               "search_archive_logs",
		Aliases:            []string{"SearchArchiveLogs"},
		Description:        "全包/跨节点日志全局检索 (支持多关键词 AND/OR、正则表达式、大小写敏感、级别与路径过滤)",
		RequiredPermission: model.PermArchiveView,
		Timeout:            5 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				Keyword       string   `json:"keyword"`
				Terms         []string `json:"terms"`
				Operator      string   `json:"operator"`
				Level         string   `json:"level"`
				FilePath      string   `json:"file_path"`
				FilePaths     []string `json:"file_paths"`
				StartTime     string   `json:"start_time"`
				EndTime       string   `json:"end_time"`
				IsRegex       bool     `json:"is_regex"`
				CaseSensitive bool     `json:"case_sensitive"`
				MaxResults    int      `json:"max_results"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			query := model.SearchQuery{
				Keyword:       p.Keyword,
				Terms:         p.Terms,
				Operator:      p.Operator,
				Level:         p.Level,
				FilePath:      p.FilePath,
				FilePaths:     p.FilePaths,
				StartTime:     p.StartTime,
				EndTime:       p.EndTime,
				IsRegex:       p.IsRegex,
				CaseSensitive: p.CaseSensitive,
				Limit:         p.MaxResults,
			}
			rawObs, evidences, err := searchToolArchive(ctx, env, query)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:   "success",
				RawText:  rawObs,
				Evidence: evidences,
				Data: map[string]any{
					"keyword":        p.Keyword,
					"terms":          query.NormalizedTerms(),
					"operator":       query.NormalizedOperator(),
					"level":          p.Level,
					"case_sensitive": p.CaseSensitive,
				},
			}, nil
		},
	})

	// 2. search_log_pattern
	tr.Register(&ToolContract{
		Name:               "search_log_pattern",
		Aliases:            []string{"SearchLogPattern"},
		Description:        "检索指定日志文件中的特定高危错误模式",
		RequiredPermission: model.PermArchiveView,
		Timeout:            3 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				FilePath   string `json:"file_path"`
				Pattern    string `json:"pattern"`
				MaxMatches int    `json:"max_matches"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			if env.SearchService != nil {
				if strings.TrimSpace(p.FilePath) == "" || strings.TrimSpace(p.Pattern) == "" {
					return nil, fmt.Errorf("必须指定 file_path 和 pattern；全包检索请使用 search_archive_logs")
				}
				raw, evidence, err := searchToolArchive(ctx, env, model.SearchQuery{
					FilePath: p.FilePath, Keyword: p.Pattern, IsRegex: true, Limit: p.MaxMatches,
				})
				return &model.ToolResult{Status: "success", RawText: raw, Evidence: evidence}, err
			}
			rawObs, err := SearchLogPattern(ctx, env.ExtractDir, p.FilePath, p.Pattern, p.MaxMatches)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
			}, nil
		},
	})

	// 3. read_log_window (保留原始行号与空行，单行超长截断保护)
	tr.Register(&ToolContract{
		Name:               "read_log_window",
		Aliases:            []string{"ReadLogWindow"},
		Description:        "查看目标日志指定行号范围的上下文窗口 (保留原始行号)",
		RequiredPermission: model.PermArchiveView,
		Timeout:            3 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				FilePath  string `json:"file_path"`
				StartLine int    `json:"start_line"`
				EndLine   int    `json:"end_line"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			rawObs, actualStart, actualEnd, rawLines, err := ReadLogWindowWithDetails(env.ExtractDir, p.FilePath, p.StartLine, p.EndLine)
			if err != nil {
				return nil, err
			}
			var evidences []model.CopilotEvidenceItem
			if len(rawLines) > 0 && actualStart > 0 {
				evidences = []model.CopilotEvidenceItem{
					{
						EvidenceID: fmt.Sprintf("ev_win_%d", time.Now().UnixNano()),
						FilePath:   p.FilePath,
						LineStart:  actualStart,
						LineEnd:    actualEnd,
						RawText:    rawLines,
						Confidence: "verified_fact",
					},
				}
			}
			scannedLines := 0
			if actualEnd >= actualStart && actualStart > 0 {
				scannedLines = int(actualEnd - actualStart + 1)
			}
			return &model.ToolResult{
				Status:   "success",
				RawText:  rawObs,
				Evidence: evidences,
				Meta: model.ToolExecutionMeta{
					ScannedLines: scannedLines,
				},
			}, nil
		},
	})

	// 4. analyze_log_clusters
	tr.Register(&ToolContract{
		Name:               "analyze_log_clusters",
		Aliases:            []string{"AnalyzeLogClusters"},
		Description:        "对指定日志文件执行在线 Drain 模式聚类",
		RequiredPermission: model.PermArchiveView,
		Timeout:            5 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				FilePath string `json:"file_path"`
				Level    string `json:"level"`
				TopK     int    `json:"top_k"`
				MaxLines int    `json:"max_lines"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			rawObs, err := AnalyzeLogClusters(ctx, env.ExtractDir, p.FilePath, p.Level, p.TopK, p.MaxLines)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
			}, nil
		},
	})

	// 5. get_log_timeseries
	tr.Register(&ToolContract{
		Name:               "get_log_timeseries",
		Aliases:            []string{"GetLogTimeSeries", "GetLogTimeseries"},
		Description:        "统计指定日志的时间分桶频次直方图",
		RequiredPermission: model.PermArchiveView,
		Timeout:            4 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				FilePath  string `json:"file_path"`
				Level     string `json:"level"`
				StartTime string `json:"start_time"`
				EndTime   string `json:"end_time"`
				Buckets   int    `json:"buckets"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			rawObs, err := GetLogTimeSeries(ctx, env.ExtractDir, p.FilePath, p.Level, p.StartTime, p.EndTime, p.Buckets)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
			}, nil
		},
	})

	// 6. list_archive_nodes
	tr.Register(&ToolContract{
		Name:               "list_archive_nodes",
		Aliases:            []string{"ListArchiveNodes"},
		Description:        "获取归档包内全部节点与日志拓扑概览",
		RequiredPermission: model.PermArchiveView,
		Timeout:            2 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var idx *ArchiveNodeIndex
			var err error
			if env.CatalogService != nil {
				var files []*model.LogFileItem
				files, err = env.CatalogService.ListArchiveFiles(ctx, env.CurrentUser, env.ArchiveID)
				if err == nil {
					idx = BuildArchiveNodeIndexFromFiles(files)
				}
			} else {
				idx, err = BuildArchiveNodeIndex(env.ExtractDir)
			}
			if err != nil {
				return nil, err
			}
			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("=== 归档拓扑概览 ===\n总识别节点数: %d\n", len(idx.NodeFiles)))
			targets := make([]string, 0, len(idx.NodeFiles))
			for target := range idx.NodeFiles {
				targets = append(targets, target)
			}
			sort.Strings(targets)
			for i, target := range targets {
				if i >= 50 || sb.Len() >= 6000 {
					sb.WriteString("其余节点已省略，可在归档文件树中查看。\n")
					break
				}
				sb.WriteString(fmt.Sprintf("- 节点/服务标识: %s (文件数: %d)\n", target, len(idx.NodeFiles[target])))
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: sb.String(),
			}, nil
		},
	})

	tr.Register(&ToolContract{
		Name: "list_archive_files", Description: "按文件名或路径片段搜索归档真实文件目录，供浏览和单文件 AI 分析定位",
		RequiredPermission: model.PermArchiveView, Timeout: 15 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, input string) (*model.ToolResult, error) {
			var args struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(input), &args); err != nil {
				return nil, err
			}
			var idx *ArchiveNodeIndex
			var err error
			if env.CatalogService != nil {
				files, listErr := env.CatalogService.ListArchiveFiles(ctx, env.CurrentUser, env.ArchiveID)
				err = listErr
				idx = BuildArchiveNodeIndexFromFiles(files)
			} else {
				idx, err = BuildArchiveNodeIndex(env.ExtractDir)
			}
			if err != nil {
				return nil, err
			}
			files := idx.AllFiles
			if strings.TrimSpace(args.Name) != "" {
				files = resolveCopilotFiles(idx, []string{args.Name})
			}
			var b strings.Builder
			fmt.Fprintf(&b, "匹配文件数: %d\n", len(files))
			for i, path := range files {
				if i >= 100 || b.Len() > 12000 {
					b.WriteString("其余结果已省略，请补充目录或节点缩小范围。\n")
					break
				}
				b.WriteString(path + "\n")
			}
			return &model.ToolResult{Status: "success", RawText: b.String()}, nil
		},
	})

	tr.Register(&ToolContract{
		Name: "list_archive_charts", Aliases: []string{"ListArchiveCharts"},
		Description:        "列出当前归档实际可用的图表、文件、节点和指标分类，与界面图表全景一致",
		RequiredPermission: model.PermArchiveView, Timeout: 5 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, input string) (*model.ToolResult, error) {
			var args struct {
				Filter string `json:"filter"`
			}
			if err := json.Unmarshal([]byte(input), &args); err != nil {
				return nil, err
			}
			if env.CatalogService == nil {
				return nil, fmt.Errorf("归档图表目录服务未就绪")
			}
			charts, err := env.CatalogService.ListArchiveCharts(ctx, env.CurrentUser, env.ArchiveID)
			if err != nil {
				return nil, err
			}
			if charts == nil {
				return nil, fmt.Errorf("归档图表目录未返回结果")
			}
			var text strings.Builder
			fmt.Fprintf(&text, "=== 归档可用图表 ===\n图表总数: %d，节点数: %d\n", charts.TotalCharts, len(charts.Nodes))
			matched := make([]model.AvailableChartItem, 0)
			filter := strings.ToLower(strings.TrimSpace(args.Filter))
			for _, chart := range charts.Charts {
				if filter == "" || strings.Contains(strings.ToLower(chart.RuleName+" "+chart.Category+" "+chart.FileRelativePath+" "+chart.HostOrNode+" "+chart.ViewMode), filter) {
					matched = append(matched, chart)
				}
			}
			fmt.Fprintf(&text, "匹配图表数: %d\n", len(matched))
			for i, chart := range matched {
				if i >= 25 || text.Len() >= 6000 {
					text.WriteString("其余图表可在图表全景中查看。\n")
					break
				}
				fmt.Fprintf(&text, "- %s [%s] rule_id: %s，节点: %s，文件: %s\n", chart.RuleName, chart.Category, chart.RuleID, chart.HostOrNode, chart.FileRelativePath)
			}
			text.WriteString("使用 open_charts 动作打开此归档图表全景；可通过 chart_filter 指定图表类型。")
			return &model.ToolResult{Status: "success", RawText: text.String()}, nil
		},
	})

	// 7. query_peer_log (保持时钟偏移未知时填 null，不伪造毫秒偏移)
	tr.Register(&ToolContract{
		Name:               "query_peer_log",
		Aliases:            []string{"QueryPeerLog"},
		Description:        "探查指定对端在指定时间戳附近的微时间窗口日志 (±30s)",
		RequiredPermission: model.PermArchiveView,
		Timeout:            4 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				Target    string `json:"target"`
				Timestamp string `json:"timestamp"`
				WindowSec int    `json:"window_sec"`
				Keyword   string `json:"keyword"`
				Category  string `json:"category"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			idx, _ := BuildArchiveNodeIndex(env.ExtractDir)
			res, err := QueryPeerLog(env.ExtractDir, idx, p.Target, p.Timestamp, p.WindowSec, p.Keyword, p.Category)
			if err != nil {
				return nil, err
			}
			evidences := make([]model.CopilotEvidenceItem, 0, len(res.Evidences))
			for i, ev := range res.Evidences {
				evidences = append(evidences, model.CopilotEvidenceItem{
					EvidenceID: fmt.Sprintf("ev_peer_%d_%d", time.Now().UnixNano(), i),
					FilePath:   ev.RelPath,
					LineStart:  ev.LineNumber,
					LineEnd:    ev.LineNumber,
					RawText:    []string{ev.Content},
					Timestamp:  ev.Timestamp,
					Confidence: "verified_fact",
				})
			}
			return &model.ToolResult{
				Status:   "success",
				RawText:  res.Observation,
				Evidence: evidences,
				Data: map[string]any{
					"resolved_file": res.ResolvedFile,
					"start_line":    res.StartLine,
					"end_line":      res.EndLine,
					"total_matches": res.TotalMatches,
				},
			}, nil
		},
	})

	// 8. inspect_device_metric (结构化提取模式突变与告警事件)
	tr.Register(&ToolContract{
		Name:               "inspect_device_metric",
		Aliases:            []string{"InspectDeviceMetric"},
		Description:        "查询指定设备在诊断报告或指标中的历史异常与模式突变",
		RequiredPermission: model.PermArchiveView,
		Timeout:            2 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				DeviceName string `json:"device_name"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			rawObs, err := InspectDeviceMetric(env.Report, p.DeviceName)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
			}, nil
		},
	})

	// 9. execute_archive_diff (双包差异对比)
	tr.Register(&ToolContract{
		Name:               "execute_archive_diff",
		Aliases:            []string{"ExecuteArchiveDiff"},
		Description:        "执行基准归档与当前归档的模式与配置差异分析",
		RequiredPermission: model.PermDiffView,
		Timeout:            15 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				BaselineArchiveID string `json:"baseline_archive_id"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			baselineID := strings.TrimSpace(p.BaselineArchiveID)
			if baselineID == "" {
				return &model.ToolResult{
					Status:    "failed",
					ErrorCode: "missing_baseline_archive_id",
					RawText:   "[Observation Error: 差分对比必须提供 baseline_archive_id 参数]",
				}, nil
			}

			if env.CanAccessArchive != nil && !env.CanAccessArchive(env.CurrentUser, baselineID) {
				return &model.ToolResult{
					Status:    "failed",
					ErrorCode: "permission_denied",
					RawText:   fmt.Sprintf("[Observation Error: 缺少对基准归档 [%s] 的访问权限]", baselineID),
				}, nil
			}

			if env.Store != nil {
				baseArc, err := env.Store.GetArchive(baselineID)
				if err != nil || baseArc == nil {
					return &model.ToolResult{
						Status:    "failed",
						ErrorCode: "archive_not_found",
						RawText:   fmt.Sprintf("[Observation Error: 基准归档不存在: %s]", baselineID),
					}, nil
				}
				if env.CurrentUser != nil && env.CurrentUser.Role != "admin" {
					if baseArc.Username != "" && baseArc.Username != env.CurrentUser.Username && (baseArc.UserID == "" || baseArc.UserID != env.CurrentUser.ID) {
						return &model.ToolResult{
							Status:    "failed",
							ErrorCode: "permission_denied",
							RawText:   fmt.Sprintf("[Observation Error: 无权跨租户访问私有基准归档: %s]", baselineID),
						}, nil
					}
				}
				currArc, err := env.Store.GetArchive(env.ArchiveID)
				if err != nil || currArc == nil {
					return &model.ToolResult{
						Status:    "failed",
						ErrorCode: "archive_not_found",
						RawText:   fmt.Sprintf("[Observation Error: 当前排障归档不存在: %s]", env.ArchiveID),
					}, nil
				}
			}

			if env.DiffService == nil {
				return &model.ToolResult{
					Status:    "failed",
					ErrorCode: "diff_not_available",
					RawText:   "[Observation Error: 当前系统未挂载或未就绪差分比对服务]",
				}, nil
			}

			// 差分方向约定：第一个参数为 Baseline 基准包，第二个参数为 Target/Fault 待测故障包
			diffRep, err := env.DiffService.CompareArchiveScopes(ctx, baselineID, env.ArchiveID)
			if err != nil {
				return &model.ToolResult{
					Status:    "failed",
					ErrorCode: "diff_execution_failed",
					RawText:   fmt.Sprintf("[Observation Error: 差分比对执行失败: %v]", err),
				}, nil
			}

			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("[Observation: 归档差分分析完成 (基准归档: %s vs 目标/故障归档: %s)]\n", baselineID, env.ArchiveID))
			addedCount := len(diffRep.AddedFiles)
			removedCount := len(diffRep.RemovedFiles)
			newTplCount := len(diffRep.NewTemplates)
			configDriftCount := 0
			if diffRep.ConfigDiff != nil {
				configDriftCount = diffRep.ConfigDiff.TotalDriftCount
			}
			sb.WriteString(fmt.Sprintf("- 文件变动: 新增 %d 个, 缺失 %d 个\n", addedCount, removedCount))
			sb.WriteString(fmt.Sprintf("- 新增异常日志模式: %d 种\n", newTplCount))
			sb.WriteString(fmt.Sprintf("- 配置参数漂移违规: %d 项\n", configDriftCount))

			if diffRep.ConfigDiff != nil && len(diffRep.ConfigDiff.Items) > 0 {
				sb.WriteString("关键违规项:\n")
				limit := 5
				if len(diffRep.ConfigDiff.Items) < limit {
					limit = len(diffRep.ConfigDiff.Items)
				}
				for i := 0; i < limit; i++ {
					item := diffRep.ConfigDiff.Items[i]
					sb.WriteString(fmt.Sprintf("  * [%s] 当前=%s, 基准=%s (原因: %s)\n", item.Key, item.TargetValue, item.BaseValue, item.RiskReason))
				}
			}

			return &model.ToolResult{
				Status:  "success",
				RawText: strings.TrimSpace(sb.String()),
				Data: map[string]any{
					"baseline_archive_id": baselineID,
					"added_files_count":   addedCount,
					"removed_files_count": removedCount,
					"new_templates_count": newTplCount,
					"config_drift_count":  configDriftCount,
				},
			}, nil
		},
	})

	// 10. read_diagnosis_report (提取已有诊断报告元数据)
	tr.Register(&ToolContract{
		Name:               "read_diagnosis_report",
		Aliases:            []string{"ReadDiagnosisReport"},
		Description:        "读取当前归档的自动化诊断报告与 AI 根因推断结果",
		RequiredPermission: model.PermArchiveView,
		Timeout:            2 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			if env.Report == nil && env.Store != nil {
				rep, _ := env.Store.GetReport(env.ArchiveID)
				env.Report = rep
			}
			if env.Report == nil {
				return &model.ToolResult{
					Status:  "success",
					RawText: "[Observation: 当前归档暂无已生成的诊断报告]",
				}, nil
			}
			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("=== 诊断报告概览 ===\n健康评分: %d/100\n", env.Report.HealthScore))
			if env.Report.AIAnalysis != nil {
				sb.WriteString(fmt.Sprintf("- 根因诊断: %s\n- 置信度: %.2f\n- 处置方案: %v\n",
					env.Report.AIAnalysis.RootCause, env.Report.AIAnalysis.Confidence, env.Report.AIAnalysis.ActionPlan))
			} else {
				sb.WriteString(fmt.Sprintf("- 诊断摘要: %s\n", env.Report.SummaryText))
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: sb.String(),
			}, nil
		},
	})

	// 11. analyze_business_workflow (业务流程定义已升级为SRE协同排查)
	tr.Register(&ToolContract{
		Name:               "analyze_business_workflow",
		Aliases:            []string{"AnalyzeBusinessWorkflow"},
		Description:        "分析当前高危异常事件所对应的业务流程（已全面切换为SRE智能体调度）",
		RequiredPermission: model.PermArchiveView,
		Timeout:            2 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			return &model.ToolResult{
				Status:  "success",
				RawText: "[Observation: 业务流程定义已停用，系统已全面升级为 SRE 智能体协同排查与因果推演]",
				Data: map[string]any{
					"workflow":     "UNKNOWN",
					"broken_stage": "UNKNOWN",
				},
			}, nil
		},
	})
}
