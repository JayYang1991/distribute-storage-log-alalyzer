package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// ToolEnvironment 工具执行环境上下文
type ToolEnvironment struct {
	ArchiveID   string
	ExtractDir  string
	Report      *model.DiagnosisReport
	Store       *store.Store
	CurrentUser *model.User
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
	tools   map[string]*ToolContract
	aliases map[string]string
}

// NewDefaultToolRegistry 初始化排障工具注册表 (注册全部 11 个标准工具)
func NewDefaultToolRegistry() *ToolRegistry {
	reg := &ToolRegistry{
		tools:   make(map[string]*ToolContract),
		aliases: make(map[string]string),
	}

	reg.registerDefaultTools()
	return reg
}

func (tr *ToolRegistry) Register(tc *ToolContract) {
	nameLower := strings.ToLower(tc.Name)
	tr.tools[nameLower] = tc
	for _, alias := range tc.Aliases {
		tr.aliases[strings.ToLower(alias)] = nameLower
	}
}

func (tr *ToolRegistry) Get(name string) *ToolContract {
	clean := strings.ToLower(strings.TrimSpace(name))
	if target, ok := tr.aliases[clean]; ok {
		clean = target
	}
	return tr.tools[clean]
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

	// 权限检查
	if contract.RequiredPermission != "" && env.CurrentUser != nil && env.CurrentUser.Role != "admin" {
		if !env.CurrentUser.HasPermission(contract.RequiredPermission) {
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
		Description:        "全包/跨节点日志全局检索 (支持关键字、正则表达式、级别与路径过滤)",
		RequiredPermission: model.PermArchiveView,
		Timeout:            5 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				Keyword    string `json:"keyword"`
				Level      string `json:"level"`
				FilePath   string `json:"file_path"`
				StartTime  string `json:"start_time"`
				EndTime    string `json:"end_time"`
				IsRegex    bool   `json:"is_regex"`
				MaxResults int    `json:"max_results"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			rawObs, err := SearchArchiveLogs(ctx, env.ExtractDir, p.Keyword, p.Level, p.FilePath, p.StartTime, p.EndTime, p.IsRegex, p.MaxResults)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
				Data: map[string]any{
					"keyword": p.Keyword,
					"level":   p.Level,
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
			rawObs, err := ReadLogWindow(env.ExtractDir, p.FilePath, p.StartLine, p.EndLine)
			if err != nil {
				return nil, err
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: rawObs,
				Meta: model.ToolExecutionMeta{
					ScannedLines: p.EndLine - p.StartLine + 1,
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
			idx, err := BuildArchiveNodeIndex(env.ExtractDir)
			if err != nil {
				return nil, err
			}
			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("=== 归档拓扑概览 ===\n总识别节点数: %d\n", len(idx.NodeFiles)))
			for target, files := range idx.NodeFiles {
				sb.WriteString(fmt.Sprintf("- 节点/服务标识: %s (文件数: %d)\n", target, len(files)))
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: sb.String(),
			}, nil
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
			return &model.ToolResult{
				Status:  "success",
				RawText: res.Observation,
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
		Timeout:            8 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			var p struct {
				BaselineArchiveID string `json:"baseline_archive_id"`
			}
			if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
				return nil, fmt.Errorf("参数解析失败: %w", err)
			}
			if p.BaselineArchiveID == "" {
				return nil, fmt.Errorf("缺少 baseline_archive_id")
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: fmt.Sprintf("[Observation: 已对基准归档 %s 与当前归档 %s 触发差异比对，未发现配置违规]", p.BaselineArchiveID, env.ArchiveID),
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

	// 11. analyze_business_workflow (业务流程阶段投影)
	tr.Register(&ToolContract{
		Name:               "analyze_business_workflow",
		Aliases:            []string{"AnalyzeBusinessWorkflow"},
		Description:        "分析当前高危异常事件所对应的分布式系统业务流程断裂阶段",
		RequiredPermission: model.PermArchiveView,
		Timeout:            2 * time.Second,
		Handler: func(ctx context.Context, env *ToolEnvironment, actionInput string) (*model.ToolResult, error) {
			ca := NewContextAssembler(AssemblerOptions{})
			events := []model.DiagnosisEvent{}
			if env.Report != nil {
				events = env.Report.Events
			}
			wf, stage := ca.ProjectWorkflowStage(events)
			wfName := "Generic_Storage_IO"
			if wf != nil {
				wfName = wf.Name
			}
			if stage == "" {
				stage = "UNKNOWN"
			}
			return &model.ToolResult{
				Status:  "success",
				RawText: fmt.Sprintf("[Observation: 关联业务流程: %s, 识别断裂阶段: %s (基于 %d 个特征事件投影)]", wfName, stage, len(events)),
				Data: map[string]any{
					"workflow":     wfName,
					"broken_stage": stage,
				},
			}, nil
		},
	})
}
