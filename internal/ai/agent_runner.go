package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

var (
	reactActionRegex      = regexp.MustCompile(`(?i)Action:\s*([A-Za-z0-9_]+)`)
	reactActionInputRegex = regexp.MustCompile(`(?is)Action\s*Input:\s*(.+?)(?:\n\s*(?:Observation:|Thought:|Final\s*Answer:|最终结论:|最终诊断:|最终报告:|排障结论:)|$)`)
	reactThoughtRegex     = regexp.MustCompile(`(?is)Thought:\s*(.+?)(?:\n\s*(?:Action:|Final\s*Answer:|最终结论:|最终诊断:|最终报告:|排障结论:)|$)`)
	reactFinalAnswerRegex = regexp.MustCompile(`(?is)(?:Final\s*Answer|最终结论|最终诊断|最终报告|排障结论):\s*(.+)`)
)

func isFinalAnswer(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "final answer:") ||
		strings.Contains(output, "最终结论:") ||
		strings.Contains(output, "最终诊断:") ||
		strings.Contains(output, "最终报告:") ||
		strings.Contains(output, "排障结论:")
}

func extractFinalReport(output string) string {
	if fam := reactFinalAnswerRegex.FindStringSubmatch(output); len(fam) > 1 && strings.TrimSpace(fam[1]) != "" {
		return strings.TrimSpace(fam[1])
	}
	for _, marker := range []string{"Final Answer:", "final answer:", "最终结论:", "最终诊断:", "最终报告:", "排障结论:"} {
		if idx := strings.Index(output, marker); idx >= 0 {
			sub := strings.TrimSpace(output[idx+len(marker):])
			if sub != "" {
				return sub
			}
		}
	}
	return strings.TrimSpace(output)
}

// AgentReActConfig 控制 Agent ReAct 自主下钻执行参数
type AgentReActConfig struct {
	ArchivePath        string
	ArchiveID          string
	Index              *ArchiveNodeIndex
	MaxHops            int
	PrimaryRelPath     string
	PreferredComponent string
	TimeoutSec         int
}

func isIncompleteToolJSON(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	if strings.HasPrefix(trimmed, "{") || strings.Contains(trimmed, "{") {
		if !strings.HasSuffix(trimmed, "}") {
			return true
		}
		var js json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &js); err != nil {
			return true
		}
	}
	return false
}

// AgentReActResult 记录 ReAct 探索执行产物
type AgentReActResult struct {
	FinalMarkdown      string
	Traces             []model.AgentHopTrace
	PeerEvidences      []model.PeerLogEvidence
	TotalHops          int
	ContinuationRounds int
	HaltedByBudget     bool
	Status             string // completed, partial, failed
	Usage              TokenUsage
	Warnings           []string
}

// AgentReActRunner 驱动单文件与对端跨节点关联 ReAct 探索
type AgentReActRunner struct {
	cfg            AgentReActConfig
	client         *Client
	visitedTargets map[string]bool
	visitedFiles   map[string]bool
	traces         []model.AgentHopTrace
	peerEvidences  []model.PeerLogEvidence
}

// NewAgentReActRunner 初始化 ReAct 执行器
func NewAgentReActRunner(cfg AgentReActConfig, client *Client) *AgentReActRunner {
	if cfg.MaxHops <= 0 {
		cfg.MaxHops = 2
	} else if cfg.MaxHops > 3 {
		cfg.MaxHops = 3
	}
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = 180
	}

	return &AgentReActRunner{
		cfg:            cfg,
		client:         client,
		visitedTargets: make(map[string]bool),
		visitedFiles:   make(map[string]bool),
		traces:         make([]model.AgentHopTrace, 0),
		peerEvidences:  make([]model.PeerLogEvidence, 0),
	}
}

// RenderReActToolsPrompt 构建注入给大模型的工具说明与协议规范
func RenderReActToolsPrompt(archivePath string, index *ArchiveNodeIndex) string {
	var sb strings.Builder
	sb.WriteString("### 【自主下钻与跨文件排障工具箱 (ReAct Autonomous Investigation)】\n")
	sb.WriteString("你具备在归档包中自主跨节点下钻、提取关联证据的能力。如果当前单文件日志已足够确凿，你可以直接输出最终诊断；\n")
	sb.WriteString("如果当前日志中出现了对端节点 (IP、节点名、守护进程名) 的通讯超时或关联报错，且需要确凿证据证实根因，你可以按 ReAct 格式调用工具：\n\n")

	sb.WriteString("#### 可用工具列表：\n")
	sb.WriteString("1. `QueryPeerLog`：探查指定对端在指定时间戳附近的微时间窗口日志 (±30s，最多 10 行)。\n")
	sb.WriteString("   参数：\n")
	sb.WriteString("     - `target`: 对端标识 (支持 IP 如 192.168.1.10 或 192_168_1_10、IPv6、节点名 如 node-2、守护进程名 如 osd.2、或日志名 如 osd.2.log)\n")
	sb.WriteString("     - `timestamp`: 目标时间戳 (如 `2026-10-15 08:00:20`)\n")
	sb.WriteString("     - `window_sec`: 时间探查半径 (可选，默认 30，范围 5~60 秒)\n")
	sb.WriteString("     - `keyword`: 关键词过滤 (可选，如 `heartbeat`, `timeout`, `hang`)\n")
	sb.WriteString("   输入格式样例：`Action Input: {\"target\": \"osd.2\", \"timestamp\": \"2026-10-15 08:00:20\", \"keyword\": \"heartbeat\"}`\n\n")

	sb.WriteString("2. `ListArchiveNodes`：获取归档包内全部节点与日志拓扑概览 (轻量元数据查询，不消耗下钻 Hop 额度)。\n")
	sb.WriteString("   输入格式样例：`Action Input: {}`\n\n")

	sb.WriteString("3. `search_archive_logs`：全包/跨节点日志全局检索 (支持关键字、正则表达式、级别与路径过滤，输出命中上下文与时序直方图)。\n")
	sb.WriteString("   参数：`{\"keyword\": \"error\", \"level\": \"ERROR\", \"file_path\": \"osd\", \"is_regex\": false, \"max_results\": 10}`\n\n")

	sb.WriteString("4. `analyze_log_clusters`：对指定日志文件执行在线 Drain 模式聚类 (快速提取核心模式、通配模板与频次占比)。\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"level\": \"ERROR\", \"top_k\": 5}`\n\n")

	sb.WriteString("5. `get_log_timeseries`：统计指定日志的时间分桶频次直方图 (快速定位流量拐点与突发激增峰值)。\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"buckets\": 10}`\n\n")

	sb.WriteString("6. `read_log_window`：查看目标日志指定行号范围的上下文窗口 (单次最多 80 行)。\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"start_line\": 100, \"end_line\": 140}`\n\n")

	sb.WriteString("#### ReAct 交互协议：\n")
	sb.WriteString("Thought: 思考当前是否需要跨节点下钻、全局检索或聚类分析证明因果关系\n")
	sb.WriteString("Action: 工具名称 (QueryPeerLog, ListArchiveNodes, search_archive_logs, analyze_log_clusters, get_log_timeseries, read_log_window)\n")
	sb.WriteString("Action Input: 工具 JSON 参数\n")
	sb.WriteString("Observation: 工具返回的客观日志证据\n")
	sb.WriteString("... (最多可下钻 2~3 跳)\n")
	sb.WriteString("Thought: 我已掌握充分的多节点证据链\n")
	sb.WriteString("Final Answer: [输出最终完整的单文件 AI 深度推演报告]\n\n")

	sb.WriteString("#### 【出处引用格式规范】\n")
	sb.WriteString("- 优选格式 (绝对精准，免解析歧义): 直接使用工具返回的证据 ID，例如 `[证据: ev_xxxxxx]`\n")
	sb.WriteString("- 本地主文件证据引用: `[出处: Lxxx]` (例如 `[出处: L102]`)\n")
	sb.WriteString("- 跨文件/对端节点证据引用: 务必使用完整唯一路径 `[出处: <NodeID或唯一相对路径>#L<行号>]` (例如 `[出处: node-2/var/log/ceph/osd.2.log#L58]` 或 `[出处: 192.168.1.10#L58]`)，禁止使用可能产生重名冲突的纯日志文件名 (如 osd.2.log#L58)，优先推荐直接引用 `[证据: ID]`。\n\n")

	// 零损耗拓扑优化: 若节点数 <= 30，直接注入拓扑概览，省去模型首次探路交互
	if index != nil && len(index.NodeFiles) <= 30 {
		sb.WriteString("#### 【归档包拓扑概览 (已预加载，节点数 ≤30)】\n")
		sb.WriteString(index.GetTopologySummary(30))
		sb.WriteString("\n")
	}

	return sb.String()
}

// Execute 运行 ReAct 循环
func (r *AgentReActRunner) Execute(
	ctx context.Context,
	basePrompt string,
	systemPrompt string,
	cbs SingleFileAICallbacks,
) (*AgentReActResult, error) {
	// 设置 45 秒硬护栏超时
	runnerCtx, cancel := context.WithTimeout(ctx, time.Duration(r.cfg.TimeoutSec)*time.Second)
	defer cancel()

	if !strings.Contains(systemPrompt, investigationPrompt(ctx)) {
		systemPrompt += investigationPrompt(ctx)
	}
	currentHops := 0
	conversationPrompt := basePrompt

	result := &AgentReActResult{
		Traces:        r.traces,
		PeerEvidences: r.peerEvidences,
	}

	for currentHops < r.cfg.MaxHops {
		select {
		case <-runnerCtx.Done():
			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			if errors.Is(runnerCtx.Err(), context.Canceled) {
				result.Status = "cancelled"
			} else {
				result.Status = "partial"
			}
			return result, fmt.Errorf("Agent ReAct 诊断超时 (限时 %ds): %w", r.cfg.TimeoutSec, runnerCtx.Err())
		default:
		}

		spec := r.client.resolveModelSpec(runnerCtx)
		budgetMsgs := []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": conversationPrompt},
		}
		budget := r.client.RequestBudget(runnerCtx, budgetMsgs, 0)
		if spec.ContextWindow > 0 && !budget.Fits() {
			result.HaltedByBudget = true
			result.Status = "partial"
			result.Warnings = append(result.Warnings, "Agent 下钻触发模型上下文硬限制")
			break
		}

		var chunkAccumulator strings.Builder
		streamWrapper := func(chunk string) error {
			chunkAccumulator.WriteString(chunk)
			if cbs.OnChunk != nil {
				return cbs.OnChunk(chunk)
			}
			return nil
		}

		asm := AssemblyResult{
			Prompt:       conversationPrompt,
			SystemPrompt: systemPrompt,
		}

		chatOpts := DefaultStreamOptions()
		chatOpts.OnFirstToken = cbs.OnFirstToken
		roundOutcome, err := r.client.StreamChatWithOutcome(runnerCtx, conversationPrompt, asm, streamWrapper, chatOpts)
		if roundOutcome != nil {
			result.Usage.PromptTokens += roundOutcome.Usage.PromptTokens
			result.Usage.CompletionTokens += roundOutcome.Usage.CompletionTokens
			result.Usage.TotalTokens += roundOutcome.Usage.TotalTokens
			result.Usage.PromptCacheHitTokens += roundOutcome.Usage.PromptCacheHitTokens
			result.ContinuationRounds += roundOutcome.ContinuationCount
			if roundOutcome.Status != "" && roundOutcome.Status != "completed" {
				result.Status = roundOutcome.Status
			}
			result.Warnings = append(result.Warnings, roundOutcome.Warnings...)
		}
		if err != nil {
			currentStreamedText := chunkAccumulator.String()
			if strings.TrimSpace(currentStreamedText) != "" && result.FinalMarkdown == "" {
				rep := extractFinalReport(currentStreamedText)
				if rep == "" {
					rep = currentStreamedText
				}
				result.FinalMarkdown = rep
			}

			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			if errors.Is(err, context.Canceled) || errors.Is(runnerCtx.Err(), context.Canceled) {
				result.Status = "cancelled"
				return result, err
			}
			if runnerCtx.Err() != nil || (roundOutcome != nil && roundOutcome.FinishReason == "client_abort") {
				result.Status = "partial"
				return result, err
			}
			// 若已经完成至少 1 跳下钻并积累了证据链，避免直接抛错阻断用户，降级使用已有留痕生成保底综述
			if len(r.traces) > 0 || len(r.peerEvidences) > 0 {
				fallback := r.synthesizeFallbackReport()
				result.FinalMarkdown = fallback + fmt.Sprintf("\n\n> ⚠️ **提示**: 大模型在后续交互时连接中断 (%v)，系统已基于前序已捕获的物理证据链自动保底生成排障综述。", err)
				result.Status = "partial"
				result.Warnings = append(result.Warnings, fmt.Sprintf("Agent 交互异常中断，回退降级保底综述: %v", err))
				if cbs.OnChunk != nil {
					if cErr := cbs.OnChunk(result.FinalMarkdown); cErr != nil {
						return result, cErr
					}
				}
				return result, nil
			}
			result.Status = "partial"
			return result, fmt.Errorf("Agent 推理交互失败: %w", err)
		}

		output := chunkAccumulator.String()

		// 提取 Thought
		thought := ""
		if strings.Contains(output, "</think>") {
			parts := strings.SplitN(output, "</think>", 2)
			thought = strings.TrimSpace(strings.ReplaceAll(parts[0], "<think>", ""))
			output = strings.TrimSpace(parts[1])
		}
		if tm := reactThoughtRegex.FindStringSubmatch(output); len(tm) > 1 {
			if thought != "" {
				thought += "\n" + strings.TrimSpace(tm[1])
			} else {
				thought = strings.TrimSpace(tm[1])
			}
		}

		// 检查是否有 Action
		actionMatch := reactActionRegex.FindStringSubmatch(output)
		if len(actionMatch) < 2 || isFinalAnswer(output) {
			// 没有 Action 或已给出 Final Answer，探索阶段结束
			finalReport := extractFinalReport(output)
			if strings.TrimSpace(finalReport) == "" {
				fallback := r.synthesizeFallbackReport()
				result.FinalMarkdown = fallback
				result.Status = "partial"
				result.Warnings = append(result.Warnings, "大模型未输出分析内容，系统自动生成保底综述")
				if cbs.OnChunk != nil {
					if cErr := cbs.OnChunk("\n\n" + fallback); cErr != nil {
						return result, cErr
					}
				}
			} else {
				result.FinalMarkdown = finalReport
				if result.Status == "" {
					if roundOutcome != nil && roundOutcome.Status != "" {
						result.Status = roundOutcome.Status
					} else {
						result.Status = "completed"
					}
				}
			}
			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			return result, nil
		}

		action := strings.TrimSpace(actionMatch[1])
		actionInputRaw := ""
		if aim := reactActionInputRegex.FindStringSubmatch(output); len(aim) > 1 {
			actionInputRaw = strings.TrimSpace(aim[1])
		}

		// 关键防护: 检查本轮是否完整。若本轮流未完整结束 (roundOutcome.Completed=false) 或工具入参 JSON 残缺，严禁执行工具调用！
		if (roundOutcome != nil && !roundOutcome.Completed) || isIncompleteToolJSON(actionInputRaw) {
			result.Status = "partial"
			if roundOutcome != nil && !roundOutcome.Completed {
				result.Warnings = append(result.Warnings, fmt.Sprintf("大模型交互数据流未完整结束 (reason=%s)，停止下钻避免误执行", roundOutcome.FinishReason))
			} else {
				result.Warnings = append(result.Warnings, "工具调用参数 JSON 不完整或被截断，停止下钻")
			}
			report := extractFinalReport(output)
			if report == "" {
				report = output
			}
			result.FinalMarkdown = report
			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			return result, nil
		}

		actLower := strings.ToLower(action)
		if actLower == "none" || actLower == "null" || actLower == "no" || actLower == "finish" || actLower == "done" || actLower == "n/a" {
			// 模型显式表明无需进一步调用工具，直接提取结论报告
			finalReport := extractFinalReport(output)
			if strings.TrimSpace(finalReport) == "" {
				fallback := r.synthesizeFallbackReport()
				result.FinalMarkdown = fallback
				result.Status = "partial"
				result.Warnings = append(result.Warnings, "大模型未输出分析内容，系统自动生成保底综述")
				if cbs.OnChunk != nil {
					if cErr := cbs.OnChunk("\n\n" + fallback); cErr != nil {
						return result, cErr
					}
				}
			} else {
				result.FinalMarkdown = finalReport
				if result.Status == "" {
					if roundOutcome != nil && roundOutcome.Status != "" {
						result.Status = roundOutcome.Status
					} else {
						result.Status = "completed"
					}
				}
			}
			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			return result, nil
		}

		// 推送 Agent 思考与行动事件到回调
		if cbs.OnAgentThought != nil && thought != "" {
			if err := cbs.OnAgentThought(thought, currentHops+1); err != nil {
				result.TotalHops = currentHops
				result.Traces = r.traces
				result.PeerEvidences = r.peerEvidences
				result.Status = "partial"
				if result.FinalMarkdown == "" {
					rep := extractFinalReport(output)
					if rep == "" {
						rep = output
					}
					result.FinalMarkdown = rep
				}
				return result, err
			}
		}
		if cbs.OnAgentAction != nil {
			if err := cbs.OnAgentAction(action, actionInputRaw, currentHops+1); err != nil {
				result.TotalHops = currentHops
				result.Traces = r.traces
				result.PeerEvidences = r.peerEvidences
				result.Status = "partial"
				if result.FinalMarkdown == "" {
					rep := extractFinalReport(output)
					if rep == "" {
						rep = output
					}
					result.FinalMarkdown = rep
				}
				return result, err
			}
		}

		// 执行工具调用
		hopStart := time.Now()
		var observation string
		var targetNode string
		var resolvedFile string
		var linesMatched int

		if shared, handled := executeInvestigation(runnerCtx, action, actionInputRaw); handled {
			observation = shared
		} else {
			switch strings.ToLower(action) {
			case "listarchivenodes":
				// 轻量元数据查询，不消耗 Hop 额度
				obs, listErr := ListArchiveNodes(r.cfg.ArchivePath, r.cfg.Index)
				if listErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", listErr)
				} else {
					observation = obs
				}

			case "querypeerlog":
				// 解析 JSON 参数
				var params struct {
					Target    string `json:"target"`
					Timestamp string `json:"timestamp"`
					WindowSec int    `json:"window_sec"`
					Keyword   string `json:"keyword"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					// 容错: 尝试简易键值解析
					params.Target = extractParamVal(actionInputRaw, "target")
					params.Timestamp = extractParamVal(actionInputRaw, "timestamp")
					params.Keyword = extractParamVal(actionInputRaw, "keyword")
				}

				targetNode = params.Target

				// 环路防御 (Cycle Prevention): 避免 A -> B -> A 重复下钻
				if r.visitedTargets[strings.ToLower(targetNode)] {
					observation = fmt.Sprintf("[Observation: 目标 [%s] 此前已探查过。请避免重复下钻同一节点，转为基于已有线索综合分析或探查其他关联节点。]", targetNode)
				} else {
					r.visitedTargets[strings.ToLower(targetNode)] = true

					res, qErr := QueryPeerLog(
						r.cfg.ArchivePath,
						r.cfg.Index,
						params.Target,
						params.Timestamp,
						params.WindowSec,
						params.Keyword,
						r.cfg.PreferredComponent,
						r.cfg.ArchiveID,
					)

					if qErr != nil {
						observation = fmt.Sprintf("[Observation Error: %v]", qErr)
					} else {
						observation = res.Observation
						resolvedFile = res.ResolvedFile
						linesMatched = len(res.MatchedLines)
						r.visitedFiles[strings.ToLower(res.ResolvedFile)] = true

						// 沉淀物理证据链
						if len(res.Evidences) > 0 {
							r.peerEvidences = append(r.peerEvidences, res.Evidences...)
						}
					}

					// 扣减实质下钻 Hop 计数
					currentHops++
				}

			case "search_archive_logs", "searcharchivelogs":
				var params struct {
					Keyword    string `json:"keyword"`
					Level      string `json:"level"`
					FilePath   string `json:"file_path"`
					StartTime  string `json:"start_time"`
					EndTime    string `json:"end_time"`
					IsRegex    bool   `json:"is_regex"`
					MaxResults int    `json:"max_results"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					params.Keyword = extractParamVal(actionInputRaw, "keyword")
					params.Level = extractParamVal(actionInputRaw, "level")
					params.FilePath = extractParamVal(actionInputRaw, "file_path")
				}
				targetNode = params.FilePath
				if targetNode == "" {
					targetNode = params.Keyword
				}
				obs, sErr := SearchArchiveLogs(runnerCtx, r.cfg.ArchivePath, params.Keyword, params.Level, params.FilePath, params.StartTime, params.EndTime, params.IsRegex, params.MaxResults)
				if sErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", sErr)
				} else {
					observation = obs
					linesMatched = strings.Count(obs, "[出处:")
					resolvedFile = params.FilePath
					currentHops++
				}

			case "analyze_log_clusters", "analyzelogclusters":
				var params struct {
					FilePath string `json:"file_path"`
					Level    string `json:"level"`
					TopK     int    `json:"top_k"`
					MaxLines int    `json:"max_lines"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					params.FilePath = extractParamVal(actionInputRaw, "file_path")
					params.Level = extractParamVal(actionInputRaw, "level")
				}
				if params.FilePath == "" {
					params.FilePath = r.cfg.PrimaryRelPath
				}
				targetNode = params.FilePath
				resolvedFile = params.FilePath
				obs, cErr := AnalyzeLogClusters(runnerCtx, r.cfg.ArchivePath, params.FilePath, params.Level, params.TopK, params.MaxLines)
				if cErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", cErr)
				} else {
					observation = obs
					linesMatched = strings.Count(obs, "模式模板:")
					currentHops++
				}

			case "get_log_timeseries", "getlogtimeseries":
				var params struct {
					FilePath  string `json:"file_path"`
					Level     string `json:"level"`
					StartTime string `json:"start_time"`
					EndTime   string `json:"end_time"`
					Buckets   int    `json:"buckets"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					params.FilePath = extractParamVal(actionInputRaw, "file_path")
					params.Level = extractParamVal(actionInputRaw, "level")
				}
				if params.FilePath == "" {
					params.FilePath = r.cfg.PrimaryRelPath
				}
				targetNode = params.FilePath
				resolvedFile = params.FilePath
				obs, tErr := GetLogTimeSeries(runnerCtx, r.cfg.ArchivePath, params.FilePath, params.Level, params.StartTime, params.EndTime, params.Buckets)
				if tErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", tErr)
				} else {
					observation = obs
					linesMatched = strings.Count(obs, "条 (ERROR:")
					currentHops++
				}

			case "read_log_window", "readlogwindow":
				var params struct {
					FilePath  string `json:"file_path"`
					StartLine int    `json:"start_line"`
					EndLine   int    `json:"end_line"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					params.FilePath = extractParamVal(actionInputRaw, "file_path")
				}
				if params.FilePath == "" {
					params.FilePath = r.cfg.PrimaryRelPath
				}
				targetNode = params.FilePath
				resolvedFile = params.FilePath
				obs, rErr := ReadLogWindow(r.cfg.ArchivePath, params.FilePath, params.StartLine, params.EndLine)
				if rErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", rErr)
				} else {
					observation = obs
					linesMatched = strings.Count(obs, "\n")
					currentHops++
				}

			case "search_log_pattern", "searchlogpattern":
				var params struct {
					FilePath   string `json:"file_path"`
					Pattern    string `json:"pattern"`
					MaxMatches int    `json:"max_matches"`
				}
				if err := json.Unmarshal([]byte(actionInputRaw), &params); err != nil {
					params.FilePath = extractParamVal(actionInputRaw, "file_path")
					params.Pattern = extractParamVal(actionInputRaw, "pattern")
				}
				if params.FilePath == "" {
					params.FilePath = r.cfg.PrimaryRelPath
				}
				targetNode = params.FilePath
				resolvedFile = params.FilePath
				obs, sErr := SearchLogPattern(runnerCtx, r.cfg.ArchivePath, params.FilePath, params.Pattern, params.MaxMatches)
				if sErr != nil {
					observation = fmt.Sprintf("[Observation Error: %v]", sErr)
				} else {
					observation = obs
					linesMatched = strings.Count(obs, "L")
					currentHops++
				}

			default:
				observation = fmt.Sprintf("[Observation: 未知工具名称 [%s]。可用工具包括 QueryPeerLog, ListArchiveNodes, search_archive_logs, analyze_log_clusters, get_log_timeseries, read_log_window, search_log_pattern。]", action)
			}
		}

		durationMs := time.Since(hopStart).Milliseconds()

		// 记录 Hop 留痕轨迹
		trace := model.AgentHopTrace{
			HopIndex:     currentHops,
			Target:       targetNode,
			ToolName:     action,
			ResolvedFile: resolvedFile,
			Thought:      thought,
			ActionInput:  actionInputRaw,
			Observation:  observation,
			LinesMatched: linesMatched,
			DurationMs:   durationMs,
		}
		r.traces = append(r.traces, trace)

		// 推送 Observation 回调
		if cbs.OnAgentObservation != nil {
			if err := cbs.OnAgentObservation(observation, currentHops); err != nil {
				result.TotalHops = currentHops
				result.Traces = r.traces
				result.PeerEvidences = r.peerEvidences
				result.Status = "partial"
				if result.FinalMarkdown == "" {
					rep := extractFinalReport(output)
					if rep == "" {
						rep = output
					}
					result.FinalMarkdown = rep
				}
				return result, err
			}
		}

		if cbs.OnChunk != nil {
			if err := cbs.OnChunk(fmt.Sprintf("\n\n> 🔍 [下钻执行: %s, 捕获证据: %d 行]\n\n", action, linesMatched)); err != nil {
				result.TotalHops = currentHops
				result.Traces = r.traces
				result.PeerEvidences = r.peerEvidences
				result.Status = "partial"
				if result.FinalMarkdown == "" {
					rep := extractFinalReport(output)
					if rep == "" {
						rep = output
					}
					result.FinalMarkdown = rep
				}
				return result, err
			}
		}

		// 构建下一轮对话上下文
		var nextPrompt strings.Builder
		nextPrompt.WriteString(conversationPrompt)
		nextPrompt.WriteString("\n\n")
		if thought != "" {
			nextPrompt.WriteString(fmt.Sprintf("Thought: %s\n", thought))
		}
		nextPrompt.WriteString(fmt.Sprintf("Action: %s\n", action))
		nextPrompt.WriteString(fmt.Sprintf("Action Input: %s\n", actionInputRaw))
		nextPrompt.WriteString(fmt.Sprintf("%s\n", observation))

		if currentHops >= r.cfg.MaxHops {
			nextPrompt.WriteString("\n【系统提示】已达到最大跨节点下钻跳数限制 (Max Hops)。请不要继续调用工具，直接给出 Final Answer 最终深度诊断推演报告。\n")
		}

		conversationPrompt = nextPrompt.String()
	}

	if result.FinalMarkdown == "" {
		// 终局收敛推理：严格使用剩余生命周期 runnerCtx，绝不重新发放超出全局硬限制的新超时配额
		finalPrompt := conversationPrompt + "\n\n【系统终局指令】跨节点工具调用阶段已完成。请基于上述单文件异常及所有跨节点下钻证据链，直接输出最终的系统故障深度诊断推演报告 (包含根本原因推演与排障处置建议)。请直接输出报告正文，不要再调用任何工具。"
		budgetMsgs := []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": finalPrompt},
		}
		if budget := r.client.RequestBudget(runnerCtx, budgetMsgs, 0); !budget.Fits() && budget.Window > 0 {
			// Compact long tool traces if final prompt would exceed context
			compactConversation := basePrompt + "\n\n[跨节点下钻摘要: 已完成多跳下钻并成功记录实体与日志证据]"
			finalPrompt = compactConversation + "\n\n【系统终局指令】请直接输出最终的系统故障深度诊断推演报告 (包含根本原因推演与排障处置建议)。"
		}
		var finalAcc strings.Builder
		finalStreamWrapper := func(chunk string) error {
			finalAcc.WriteString(chunk)
			if cbs.OnChunk != nil {
				return cbs.OnChunk(chunk)
			}
			return nil
		}
		if cbs.OnChunk != nil {
			if err := cbs.OnChunk("\n\n---\n\n### 🎯 深度诊断推演最终结论报告\n\n"); err != nil {
				result.TotalHops = currentHops
				result.Traces = r.traces
				result.PeerEvidences = r.peerEvidences
				result.Status = "partial"
				return result, err
			}
		}
		asm := AssemblyResult{
			Prompt:       finalPrompt,
			SystemPrompt: systemPrompt,
		}
		synthOutcome, synthErr := r.client.StreamChatWithOutcome(runnerCtx, finalPrompt, asm, finalStreamWrapper)
		if synthOutcome != nil {
			result.Usage.PromptTokens += synthOutcome.Usage.PromptTokens
			result.Usage.CompletionTokens += synthOutcome.Usage.CompletionTokens
			result.Usage.TotalTokens += synthOutcome.Usage.TotalTokens
			result.Usage.PromptCacheHitTokens += synthOutcome.Usage.PromptCacheHitTokens
			result.ContinuationRounds += synthOutcome.ContinuationCount
			if synthOutcome.Status != "" && synthOutcome.Status != "completed" {
				result.Status = synthOutcome.Status
			}
			result.Warnings = append(result.Warnings, synthOutcome.Warnings...)
		}
		synthOutput := finalAcc.String()
		trimmedSynth := strings.TrimSpace(synthOutput)

		if trimmedSynth != "" {
			extracted := extractFinalReport(trimmedSynth)
			if extracted == "" {
				extracted = trimmedSynth
			}
			result.FinalMarkdown = extracted
		}

		if synthErr != nil {
			result.TotalHops = currentHops
			result.Traces = r.traces
			result.PeerEvidences = r.peerEvidences
			if errors.Is(synthErr, context.Canceled) || errors.Is(runnerCtx.Err(), context.Canceled) {
				result.Status = "cancelled"
				return result, synthErr
			}
			if runnerCtx.Err() != nil || (synthOutcome != nil && synthOutcome.FinishReason == "client_abort") {
				result.Status = "partial"
				return result, synthErr
			}
			result.Status = "partial"
			result.Warnings = append(result.Warnings, fmt.Sprintf("终局综合推演中断: %v", synthErr))
		}

		if trimmedSynth != "" {
			if synthErr != nil {
				// 若后续输出中断，另起段落追加提示与证据，绝不覆盖丢弃前序内容，且绝不紧贴句末粘连！
				interruptedNotice := fmt.Sprintf("\n\n---\n\n> ⚠️ **提示**: 大模型在生成后续排障建议时连接中断 (%v)，系统已为您完整保留上述已推演的根因分析结论。", synthErr)
				result.FinalMarkdown += interruptedNotice
				if cbs.OnChunk != nil {
					if cErr := cbs.OnChunk(interruptedNotice); cErr != nil {
						return result, cErr
					}
				}
				if len(r.peerEvidences) > 0 {
					evSection := "\n\n#### 跨节点关键物理证据链\n"
					for _, ev := range r.peerEvidences {
						nodeInfo := ev.RelPath
						if ev.NodeID != "" {
							nodeInfo = fmt.Sprintf("%s (%s)", ev.NodeID, ev.RelPath)
						}
						evSection += fmt.Sprintf("- **节点/文件**: `%s` (行号 L%d) [%s]: `%s`\n", nodeInfo, ev.LineNumber, ev.Timestamp, ev.Content)
					}
					result.FinalMarkdown += evSection
					if cbs.OnChunk != nil {
						if cErr := cbs.OnChunk(evSection); cErr != nil {
							return result, cErr
						}
					}
				}
			}
		} else {
			// 仅当大模型完全未输出任何字符时，才使用自动化证据链保底综述
			// 明确标记状态为 partial
			fallback := r.synthesizeFallbackReport()
			result.FinalMarkdown = fallback
			result.Status = "partial"
			result.Warnings = append(result.Warnings, "大模型未输出分析内容，系统自动生成保底综述")
			if cbs.OnChunk != nil {
				if cErr := cbs.OnChunk("\n\n" + fallback); cErr != nil {
					return result, cErr
				}
			}
		}
	}

	result.TotalHops = currentHops
	result.Traces = r.traces
	result.PeerEvidences = r.peerEvidences
	if result.Status == "" {
		if result.HaltedByBudget {
			result.Status = "partial"
		} else {
			result.Status = "completed"
		}
	}
	return result, nil
}

// synthesizeFallbackReport 在大模型推理耗尽或终局超时的情况下，基于已获取的留痕与物理证据保底组装诊断综述
func (r *AgentReActRunner) synthesizeFallbackReport() string {
	var sb strings.Builder
	sb.WriteString("### 🎯 跨节点日志自主下钻排障综述\n\n")
	sb.WriteString("大模型完成多跳排查与证据采集，综合推演结论如下：\n\n")
	if len(r.peerEvidences) > 0 {
		sb.WriteString("#### 1. 跨节点关键物理证据链\n")
		for _, ev := range r.peerEvidences {
			nodeInfo := ev.RelPath
			if ev.NodeID != "" {
				nodeInfo = fmt.Sprintf("%s (%s)", ev.NodeID, ev.RelPath)
			}
			sb.WriteString(fmt.Sprintf("- **节点/文件**: `%s` (行号 L%d) [%s]: `%s`\n", nodeInfo, ev.LineNumber, ev.Timestamp, ev.Content))
		}
		sb.WriteString("\n")
	}
	if len(r.traces) > 0 {
		sb.WriteString("#### 2. 下钻探查轨迹与逻辑链路\n")
		for _, tr := range r.traces {
			sb.WriteString(fmt.Sprintf("- **第 %d 步 (%s)**: 目标 `%s` (耗时 %dms) -> %s\n", tr.HopIndex, tr.ToolName, tr.Target, tr.DurationMs, tr.Thought))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("#### 3. 处置建议\n- 请核对上述对端异常时间戳与网络分区/存储故障事件，协同关联排障。")
	return sb.String()
}

func extractParamVal(s, key string) string {
	idx := strings.Index(strings.ToLower(s), strings.ToLower(key))
	if idx < 0 {
		return ""
	}
	sub := s[idx+len(key):]
	sub = strings.TrimLeft(sub, `":= `)
	end := strings.IndexAny(sub, `",}`)
	if end >= 0 {
		return strings.TrimSpace(sub[:end])
	}
	return strings.TrimSpace(sub)
}
