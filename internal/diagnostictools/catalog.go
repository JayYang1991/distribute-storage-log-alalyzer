package diagnostictools

import (
	"strings"

	"dist-log-analyzer/internal/model"
)

// ToolDefinition is sent by the Manager rather than inferred from the daemon's
// installed version. Examples are tool objects inside Execute's JSON envelope.
type ToolDefinition struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Parameters  map[string]string `json:"parameters"`
	Example     *ToolRequest      `json:"example,omitempty"`
}

// Preserve exact parameters in task context without duplicating verbose
// examples and descriptions on every model turn. list_tools can expand one.
func CompactToolCatalog(catalog []ToolDefinition) []ToolDefinition {
	out := append([]ToolDefinition{}, catalog...)
	for n := range out {
		out[n].Example = nil
		desc := out[n].Description
		if idx := strings.Index(desc, "。"); idx >= 0 {
			desc = desc[:idx+len("。")]
		} else {
			desc = strings.SplitN(desc, ". ", 2)[0]
		}
		out[n].Description = desc
	}
	return out
}

func ToolCatalog() []ToolDefinition {
	return []ToolDefinition{
		{Name: "read_tool_result", Description: "按结果引用读取当前阶段的完整工具结果，返回UTF-8分页正文。", Parameters: map[string]string{"id": "result_ref", "offset": "字节偏移，默认0", "limit": "4..16000"}},
		{"list_tools", "发现 Manager 管理节点支持的全部只读诊断工具及精确参数规范。所有文件路径均相对于当前任务归档；绝非宿主机真实绝对路径。组件专家受限于已分配文件；SRE 专家可统筹全工作流并集。原生客户端宿主工具取决于其执行器配置；内置/API 模型仅具备平台工具。原生分析前需物化授权输入，并在分析后登记原始日志证据。", map[string]string{"query": "可选工具名称；用于展开指定工具的完整帮助说明"}, &ToolRequest{Name: "list_tools", Query: "global_search"}},
		{"list_component_logs", "列出已分配的日志文件路径（兼容旧接口）；对于大型归档建议使用分页的 list_directory/find_files。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_component_logs"}},
		{"get_archive_version", "查询当前归档包的软件版本信息（包括主版本号、来源 manual/auto 及各规则识别明细）。不接受任何参数，也不返回文件清单（如需查看文件列表请调用 list_directory 或 find_files）。", map[string]string{}, &ToolRequest{Name: "get_archive_version"}},
		{"list_directory", "浏览已授权归档目录下的条目。目录范围仅派生自已许可的文件；不包含隐藏目录。返回 entries、total、next_offset、has_more 及授权范围。", map[string]string{"path": "可选相对目录，默认根目录", "recursive": "布尔值，是否递归，默认 false", "offset": "整数 >=0", "limit": "1..200，默认 100"}, &ToolRequest{Name: "list_directory", Path: "", Limit: 100}},
		{"find_files", "在已授权范围内根据 glob 通配符（* 和 ?）匹配相对路径或文件名，可限定在特定子目录下。查询结果为分页元数据，不包含文件内容。", map[string]string{"path": "可选相对目录", "pattern": "可选通配符，如 *.log", "query": "可选路径子串", "case_sensitive": "布尔值，默认 false", "offset": "整数 >=0", "limit": "1..200，默认 100"}, &ToolRequest{Name: "find_files", Pattern: "*.log", Limit: 100}},
		{"search_logs", "搜索日志文件内容。省略 file 参数时将按批次跨所有已授权文件检索；query 为日志文本内容，绝非文件名。返回已登记证据、总命中数及显式分页信息。query/terms 为空时默认采样 warning/error 级别的日志。", searchParameters(), &ToolRequest{Name: "search_logs", Query: "timeout", Page: 1}},
		{"global_search", "在当前 Issue 的全部已授权组件范围内进行全局关键字检索（SRE：工作流全组件并集）。参数与结果契约与 search_logs 相同。支持单批次内的 page 翻页与跨批次的 next_file_offset 游标。不会额外授予其他归档或组件权限。", searchParameters(), &ToolRequest{Name: "global_search", Terms: []string{"disk", "timeout"}, Operator: "AND", Page: 1}},
		{"read_log_context", "读取指定物理日志行号上下文并自动登记为平台证据，单次最多 100 行。当 has_more 为 true 时可沿 next_start_line 继续读取。此物理行号窗口不进行时间过滤。", map[string]string{"file": "必填，相对于归档根目录的精确相对路径", "start_line": "必填起始正整数物理行号；支持负数从文件末尾倒序读取（如 -50 读取末尾 50 行）", "line_count": "1..100，默认 100"}, &ToolRequest{Name: "read_log_context", File: "storage.log", StartLine: 1, LineCount: 50}},
		{"read_log_by_time", "按时间戳或对端实体定位微时间窗口日志并自动登记证据，支持时钟偏移提示。", map[string]string{"file": "可选精确授权相对路径；与 entity 至少提供一项", "entity": "可选对端节点或进程标识（如 osd.2、192.168.1.10）", "timestamp": "必填目标时间戳", "window_sec": "可选时间探查半径秒数，1..300，默认 30", "query": "可选窗口内筛选词", "limit": "可选最大返回条数，1..100，默认 50"}, &ToolRequest{Name: "read_log_by_time", File: "storage.log", Timestamp: "2026-10-20 09:15:30", WindowSec: 30}},
		{"aggregate_log_pattern", "在已授权日志上执行流式正则字段提取与分组统计，支持 Top-K 频次与数值分位数（P50/P90/P99/Max/Avg），自动登记极值证据。", map[string]string{"file": "可选精确授权相对路径", "pattern": "必填带命名捕获组的正则表达式", "group_by": "可选分组捕获组名称", "metric_field": "可选数值指标捕获组名称", "start_time": "可选起始时间", "end_time": "可选截止时间", "limit": "可选返回分组数，1..50，默认 20"}, &ToolRequest{Name: "aggregate_log_pattern", File: "storage.log", Pattern: "slow request (?P<lat>\\d+\\.\\d+)s", MetricField: "lat", Limit: 10}},
		{"get_log_statistics", "带有降噪过滤的日志文件扫描，输出平台覆盖率/截断统计与证据采样；在根据无警告得出健康结论前应先检查此项。", map[string]string{"file": "必填已授权文件相对路径"}, &ToolRequest{Name: "get_log_statistics", File: "storage.log"}},
		{"compare_files", "对两个受限窗口（包括配置文件）执行精确行对比。返回基于已登记物理行号的 equal/add/remove 操作。比对仅证明当前窗口；has_more 表示有未读内容。需要 diff 权限。", map[string]string{"file": "必填左侧已授权文件", "file_b": "必填右侧已授权文件", "start_line": "左侧起始行号，默认 1", "start_line_b": "右侧起始行号，默认 1", "line_count": "比对行数，1..100，默认 100"}, &ToolRequest{Name: "compare_files", File: "node-a/storage.log", FileB: "node-b/storage.log", StartLine: 1, StartLineB: 1, LineCount: 100}},
		{"compare_time_ranges", "在单个已授权文件上运行日志模式/时间窗口对比引擎，包含异常与配置分析。报告有界；使用证据采样验证差异。需要 diff 权限。时间窗口必须在任务时间范围内。", map[string]string{"file": "必填已授权文件", "start_time": "左侧起始时间", "end_time": "左侧截止时间；至少提供一个左侧边界", "start_time_b": "右侧起始时间", "end_time_b": "右侧截止时间；至少提供一个右侧边界"}, &ToolRequest{Name: "compare_time_ranges", File: "storage.log", StartTime: "2026-10-20 09:00:00", EndTime: "2026-10-20 10:00:00", StartTimeB: "2026-10-20 10:00:00", EndTimeB: "2026-10-20 11:00:00"}},
		{"compare_scopes", "在此归档中对比两个目录范围之间的异常、模板与配置差异。两个目录下的所有文件必须全部获得授权。需要 diff 权限。不能跨归档访问。", map[string]string{"path": "必填左侧相对目录（全部授权时允许根目录）", "path_b": "必填右侧相对目录"}, &ToolRequest{Name: "compare_scopes", Path: "node-a", PathB: "node-b"}},
		{"read_evidence", "读取当前任务中共享的已登记平台证据项。", map[string]string{"evidence_id": "必填平台证据 ID"}, &ToolRequest{Name: "read_evidence", EvidenceID: "ev-..."}},
		{"find_evidence", "按文件、文本内容、实体、采集 Issue 或时间范围检索已登记的平台证据。分页结果严格限定在已授权文件内。", map[string]string{"file": "可选相对路径子串或精确路径", "query": "可选内容关键字", "entity": "可选日志中的实体名称或标识", "issue_id": "可选采集 Issue ID", "start_time": "可选起始时间", "end_time": "可选截止时间", "offset": "整数 >=0，默认 0", "limit": "1..100，默认 20"}, &ToolRequest{Name: "find_evidence", Query: "error", Limit: 20}},
		{"get_analysis_coverage", "获取已授权文件与时间窗口的扫描及分析覆盖率统计，包含扫描行数、采样计数、截断、噪声过滤及未分析文件。无命中不等于系统健康。", map[string]string{"file": "可选已授权文件过滤", "path": "可选目录前缀", "offset": "整数 >=0，默认 0", "limit": "1..100，默认 50"}, &ToolRequest{Name: "get_analysis_coverage", Limit: 50}},
		{"list_collaborators", "查看当前组件/SRE Issue ID、类型、专家角色与状态；角色不额外授予权限。仅包含非空 component 的组件条目（当前客户端 can_verify=true）才是合法验证目标；SRE 综合分析仅作上下文参考。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_collaborators"}},
		{"list_specialists", "列出已配置的专科 Agent、专业领域、所属组件及运行时在线状态。在调用 spawn_specialist_inquiry 前用此工具发现有效 Agent ID。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_specialists"}},
		{"read_collaboration", "读取最多 12 条关联的请求/回复/不可用协作消息。当 has_more 为 true 时沿 next_sequence 继续翻页；task.collaboration.earlier_messages 为 true 时从 0 开始。", map[string]string{"after_sequence": "整数 >=0，默认 0"}, &ToolRequest{Name: "read_collaboration"}},
		{"request_verification", "创建授权复核子任务，目标必须为 list_collaborators 中具备非空 component 的组件 Issue，严禁发给综合分析/根因/SRE Issue。超出所有组件范围的缺失数据属于 unknowns，不要重复发起复核。提交阶段结果与记忆以让出运行时槽位；收到回复后同一会话自动恢复。等待期间切勿霸占运行槽位。", map[string]string{"verification": "对象 {request_id?: 稳定重试键, target_issue_id?: 目标组件 Issue ID, target_component?: 目标组件名, question: 可证伪复核问题, evidence_ids?: 已登记证据 ID 清单}；target_issue_id 或 target_component 至少提供一项"}, &ToolRequest{Name: "request_verification", Verification: &model.DiagnosisFollowup{TargetIssueID: "issue-from-collaborators", Question: "Does independent evidence support the observed failure order?"}}},
		{"read_blackboard", "分页增量读取黑板事件与假说。", map[string]string{"since_event_id": "可选事件游标", "since_version": "可选整数假说版本游标", "component": "可选组件过滤", "status": "可选假说状态过滤", "offset": "整数 >=0，默认 0", "limit": "1..200，默认 50"}, &ToolRequest{Name: "read_blackboard", Limit: 50}},
		{"post_blackboard_event", "向黑板发布按时间排序的客观事实事件。必须提供至少一个平台证据 ID（防幻觉）。事件时间必须反映日志发生时钟，而非发帖时间。", map[string]string{"event_time": "可选日志时钟或故障发生时间（未知时留空）", "timestamp": "event_time 的别名", "source": "必填组件或探测源", "summary": "必填客观事实摘要", "evidence_ids": "必填已登记平台证据 ID 清单（至少 1 项）"}, &ToolRequest{Name: "post_blackboard_event", Source: "storage", Summary: "Disk I/O timeout detected", EvidenceIDs: []string{"ev-..."}}},
		{"post_blackboard_hypothesis", "在黑板发布或更新假说。必须关联已登记证据 ID。标记为 verified 必须具备支撑证据，若存在反证需完成非排他性替代分析，并记录验证人。", map[string]string{"id": "可选需更新的已有假说 ID", "version": "可选期望当前版本（冲突检测）", "parent_id": "可选父假说 ID", "statement": "必填假说陈述", "component": "必填关联组件名", "status": "状态：proposed, verified, refuted 或 insufficient", "confidence": "0.0..1.0 置信度得分", "evidence_ids": "平台证据 ID 清单", "counter_evidence_ids": "反面证据 ID 清单", "unexcluded_alternative": "未排除替代假说或反证分析", "verified_by": "可选验证人 Agent ID"}, &ToolRequest{Name: "post_blackboard_hypothesis", Component: "storage", Statement: "Slow disk caused queue overflow", Status: "verified", Confidence: 0.9, EvidenceIDs: []string{"ev-..."}, VerifiedBy: "storage-expert"}},
		{"spawn_specialist_inquiry", "招募专科 Agent 进行专项咨询。目标专科 Agent 必须存在于目录中。", map[string]string{"agent_id": "必填已登记专科 Agent ID", "component": "必填目标组件", "question": "必填可证伪问题", "evidence_ids": "可选已登记证据 ID 数组"}, &ToolRequest{Name: "spawn_specialist_inquiry", AgentID: "network-expert", Component: "Network", Question: "Were TCP retransmissions observed during the same interval?"}},
		{"list_metrics", "列出已授权文件中的可用指标时序序列（如 iostat, mpstat, meminfo, sar_dev）。返回指标名、单位、设备与采样间隔。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_metrics"}},
		{"query_metrics", "从已授权指标文件中查询时序指标数值。支持聚合函数（avg, max, min, raw）、设备过滤与时间间隔采样。", map[string]string{"file": "必填已授权指标文件", "metric": "必填指标名（如 %util, r_await, usr）", "device": "可选设备或 CPU 核心过滤", "start_time": "可选起始时间", "end_time": "可选截止时间", "aggregation": "聚合方式：avg（默认）、max、min 或 raw", "limit": "1..500，默认 100"}, &ToolRequest{Name: "query_metrics", File: "iostat.log", Metric: "%util", Limit: 100}},
		{"resolve_entity", "解析节点、IP、进程、OSD、设备与文件之间的实体拓扑关系。保留一对多的歧义性与已授权范围内的证据依据。", map[string]string{"entity": "必填实体标识符（节点名、IP、OSD ID、设备或进程）"}, &ToolRequest{Name: "resolve_entity", Entity: "osd.1"}},
		{"query_event_timeline", "查询跨已授权文件的时间线事件，返回归一化 UTC 时间、原始时间、时区与时钟偏移不确定度。", map[string]string{"query": "可选关键字过滤", "file": "可选已授权文件", "start_time": "可选起始时间", "end_time": "可选截止时间", "level": "日志级别：ALL（默认）、WARN、ERROR、CRITICAL", "offset": "整数 >=0，默认 0", "limit": "1..200，默认 50"}, &ToolRequest{Name: "query_event_timeline", Level: "ERROR", Limit: 50}},
		{"trace_request", "在已授权文件中跨文件匹配请求 ID 或跟踪 ID。各阶段为关键字提取的候选点，并非验证 span。返回分页阶段；延迟基于假定同步的时钟。", map[string]string{"trace_id": "必填跟踪 ID、请求 ID 或操作 ID", "offset": "整数 >=0，默认 0", "limit": "1..100，默认 50"}, &ToolRequest{Name: "trace_request", TraceID: "req-123", Limit: 50}},
		{"search_diagnostic_knowledge", "按组件、版本、错误码或配置项搜索本地故障规则、术语词汇表、降噪模式与管理员手册。知识仅作为诊断线索，不能替代真实日志证据，无外部互联网访问。", map[string]string{"query": "可选检索关键字", "component": "可选组件名（如 storage）", "software_version": "可选软件版本", "error_code": "可选错误码或规则 ID", "config_key": "可选配置项名称", "limit": "1..50，默认 10"}, &ToolRequest{Name: "search_diagnostic_knowledge", Component: "storage", Query: "I/O error", Limit: 10}},
		{"discover_baselines", "发现已授权的基线归档候选。未知运行时版本、角色、日志时间覆盖或采集完整性会导致无法进行有效比对。切勿假设最新归档就是健康基线。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "discover_baselines"}},
		{"compare_baseline", "在当前归档与已授权基线归档之间对比已授权文件。两个归档均必须可访问且文件严格在组件授权范围内。", map[string]string{"baseline_archive_id": "必填已授权基线归档 ID", "file": "必填当前文件路径", "baseline_file": "必填基线文件路径", "mode": "可选对比模式：config（默认）或 lines"}, &ToolRequest{Name: "compare_baseline", BaselineArchiveID: "arch-baseline-01", File: "app.conf", BaselineFile: "app.conf"}},
		{"request_additional_evidence", "针对缺失文件、指标、配置或日志生成结构化申请，并给出只读采集建议命令。仅提供只读建议，不会直接远程执行命令。", map[string]string{"missing_type": "缺失类型：file, metric, config 或 log", "target_identifier": "必填文件名、指标名或设备", "target_node": "可选节点名或 IP", "time_window": "可选时间窗口", "reason": "必填需要该证据的原因说明", "hypothesis_id": "可选待验证假说 ID", "suggested_read_only_command": "安全只读诊断命令建议"}, &ToolRequest{Name: "request_additional_evidence", MissingType: "metric", TargetIdentifier: "iostat %util", Reason: "Need to verify if disk saturation caused slow requests", SuggestedReadOnlyCommand: "iostat -xz 1 10"}},
		{"plan_log_analysis", "规划已授权文件的全量分析。返回源文件大小、版本、推荐的全量/本地 vs Worker 策略、所需覆盖率检查及可复用的分析 ID。仅返回元数据，不执行扫描。", map[string]string{"file": "可选精确授权路径", "offset": "默认 0", "limit": "1..100，默认 20"}, &ToolRequest{Name: "plan_log_analysis", Limit: 20}},
		{"run_log_analysis", "对单个已授权文件执行有界内存扫描，完全解析时返回精确匹配计数、首末条预览、聚类模式、时间线及请求 ID。原生客户端在本地计算并缓存；内置专家在存储 Worker 计算。全量匹配结果保存为 JSONL，不受搜索分页限制。请检查所有完整性字段；在得出结论前登记原始行号证据。", map[string]string{"mode": "运行模式：native 默认；platform 请求独立 Worker 扫描核验", "file": "必填已授权相对路径", "query": "可选文本或正则，为空时扫描全量记录", "terms": "最多 8 个检索词", "operator": "AND 或 OR", "is_regex": "布尔值", "case_sensitive": "布尔值", "whole_word": "布尔值", "level": "可选日志级别", "start_time": "可选起始时间", "end_time": "可选截止时间", "timezone": "IANA 时区，默认 UTC"}, &ToolRequest{Name: "run_log_analysis", File: "storage.log"}},
		{"export_match_results", "获取之前已完成的完整 JSONL 匹配数据集，无需在模型中逐页预览。原生客户端返回已验证的本地结果路径；内置客户端返回授权结果引用。此操作不会重新扫描源文件。", map[string]string{"id": "必填由 run_log_analysis 返回的分析 ID"}, &ToolRequest{Name: "export_match_results", ID: "analysis-..."}},
		{"query_perf_hotspots", "分析系统性能热点，解析 Linux perf 采样日志 (perf.script / perf.folded / perf.data)，提取 Top-K Self/Total 热点函数与调用栈路径。自动登记热点证据，避免下载大体积 perf 堆栈文件。", map[string]string{"file": "必填 perf 采样日志相对路径", "top_k": "返回热点函数的最大数量，默认 20，最大 100", "sort_by": "排序依据：self (函数自身耗时占比，默认) 或 total (包含子调用的总耗时占比)", "process": "可选过滤特定进程名"}, &ToolRequest{Name: "query_perf_hotspots", File: "perf.script", TopK: 20, SortBy: "self"}},
		{"query_analysis_results", "在已完成的分析结果集上按 matches、clusters、histogram 与 traces 视图进行二次下钻，自动登记匹配证据。", map[string]string{"id": "必填分析 ID", "mode": "查询视图：matches（默认）、clusters、histogram 或 traces", "query": "可选筛选词", "level": "可选日志级别", "start_time": "可选起始时间", "end_time": "可选截止时间", "offset": "整数 >=0，默认 0", "limit": "1..100，默认 20"}, &ToolRequest{Name: "query_analysis_results", ID: "analysis-...", Mode: "matches", Limit: 20}},
		{"request_log_materialization", "将已授权的日志文件或指定行号/时间窗口下载到本地任务 inputs/ 目录，供原生宿主机工具（grep、Python、Shell）离线分析。支持流式全量下载（带配额与缓存校验）或指定 line_window/time_window。", map[string]string{"file": "必填待下载的相对日志文件路径", "selection": "可选对象 {kind: full|line_window|time_window, start_line: 整数, end_line: 整数, start_time: 字符串, end_time: 字符串}"}, &ToolRequest{Name: "request_log_materialization", File: "storage.log"}},
		{"read_local_log_context", "原生客户端专用：通过可复用的稀疏物理行索引在已验证的完整本地输入中检索。最多返回 100 行 / 64 KiB；显式标明截断。需单独登记原始证据。内置专家请使用 read_log_context。", map[string]string{"file": "精确已物化路径", "start_line": "正整数物理行号", "limit": "1..100"}, &ToolRequest{Name: "read_local_log_context", File: "storage.log", StartLine: 1}},
		{"list_local_inputs", "列出当前已物化并校验在本地任务 inputs/ 目录下的所有文件清单，包含相对路径、字节大小及 SHA256 校验和。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_local_inputs"}},
		{"register_local_evidence", "从本地 inputs/ 目录下的日志文件中提取片断，正式登记为具备 formal evidence ID 的平台验证证据。支持传入 items 数组（<=32 条）一次批量登记。", map[string]string{"materialization_id": "可选清单中的物化 ID（提供 file 时可省略）", "file": "可选本地或授权源文件相对路径", "start_line": "基于 1 的起始行号（切片相对行号或原始物理行号）", "end_line": "基于 1 的截止行号，默认等于 start_line", "excerpt": "引用的真实文本片段", "statement": "支持该观察的事实陈述", "items": "可选批量数组（<=32），每项包含 materialization_id/file/start_line/end_line/excerpt/statement"}, &ToolRequest{Name: "register_local_evidence", MaterializationID: "mat-sample", StartLine: 1, EndLine: 5, Excerpt: "error timeout", Statement: "Observed timeout error in local log"}},
		{"sandbox_push", "将小型分析脚本（<=2 MiB，禁止 .git/）上传至日志所在节点的隔离 Docker 沙箱 /workspace 目录，供远端原地执行。", map[string]string{"dest": "必填相对于 /workspace 的目标路径", "content": "必填脚本内容"}, &ToolRequest{Name: "sandbox_push"}},
		{"sandbox_exec", "在日志所在节点的只读断网 Docker 沙箱（/inputs 为授权日志只读挂载，/workspace 与 /outputs 跨轮持久）内执行任意分析命令。", map[string]string{"command": "必填待执行 Shell/Python 命令", "work_dir": "可选相对工作目录", "timeout_sec": "可选超时秒数（默认 120，最大 600）", "max_bytes": "可选输出上限字节数"}, &ToolRequest{Name: "sandbox_exec"}},
		{"sandbox_pull", "从远端 Docker 沙箱 /outputs 目录拉取小型结果文件（禁止拉取 /inputs 原始日志，上限 4 MiB）。", map[string]string{"path": "必填相对于 /outputs 的文件路径", "max_bytes": "可选字节上限"}, &ToolRequest{Name: "sandbox_pull"}},
		{"register_remote_evidence", "零下载证据核验：直接由 Manager 回到 Worker 读取授权日志文件对应 1-based 物理行并核验 excerpt，登记为正式平台证据。支持传入 items 数组（<=32 条）一次批量登记。", map[string]string{"file": "单条时必填授权日志相对路径", "start_line": "单条时必填起始 1-based 行号", "end_line": "可选截止 1-based 行号", "excerpt": "单条时必填引用原始日志片段", "statement": "可选事实陈述", "items": "可选批量数组（<=32），每项包含 file/start_line/end_line/excerpt/statement"}, &ToolRequest{Name: "register_remote_evidence"}},
		{"submit_analysis_artifact", "生成或上传分析产物文件（脚本、报告、CSV/JSON、图表等）并绑定到当前任务，返回下载链接与免登录分享下载链接。远程执行器优先读取 outputs/ 或 workspace/ 文件，也支持直接传入 content（UTF-8 或 base64）。", map[string]string{"filename": "必填产物文件名（如 report.md、analysis.py、metrics.csv）", "description": "推荐填写文件作用说明（将随下载链接展示在界面与 IM 聊天中）", "file_type": "可选类型：report, script, chart, data, table, json, csv, log, archive（留空按扩展名推断）", "content": "可选文件正文（UTF-8 文本或 base64 编码，内置执行器与无本地文件场景直接传入）", "content_encoding": "可选内容编码：utf-8（默认）或 base64", "source_path": "可选远程执行器相对路径（相对于 outputs/ 或 workspace/）", "source_materializations": "可选关联的物化 ID 清单", "script": "可选复现脚本或内容（兼容旧参数，未传 content 时也可作为正文）"}, &ToolRequest{Name: "submit_analysis_artifact", Filename: "analysis.py", FileType: "script", Description: "日志延迟统计分析脚本"}},
		{"read_skill", "按技能 ID 读取当前任务已授权共享技能的完整 SKILL.md 正文与附属文件列表（渐进式按需加载）。", map[string]string{"skill_id": "必填共享技能 ID"}, &ToolRequest{Name: "read_skill", SkillID: "storage-review"}},
		{"read_skill_file", "按技能 ID 与相对路径读取共享技能的附属参考文档或脚本内容（渐进式按需加载）。", map[string]string{"skill_id": "必填共享技能 ID", "path": "必填附属文件相对路径，如 references/checklist.md"}, &ToolRequest{Name: "read_skill_file", SkillID: "storage-review", Path: "references/checklist.md"}},
		{"list_chat_media", "列出当前归档中随群聊沉淀的截图清单（_chat_context/media_manifest.json），包含 image_id、发送人、时间、上下文文本与 Vision 摘要。不接受任何参数。", map[string]string{}, &ToolRequest{Name: "list_chat_media"}},
		{"read_chat_image", "按 image_id 读取当前归档中的群聊截图元数据与 base64 内容（单张上限 2 MiB，供支持视觉的模型直接分析）。", map[string]string{"image_id": "必填图片 ID（来自 list_chat_media，如 img_001）"}, &ToolRequest{Name: "read_chat_image", ImageID: "img_001"}},
	}
}

func searchParameters() map[string]string {
	return map[string]string{"query": "字面关键字或正则表达式，最大 256 字节", "terms": "最多 8 个检索词，提供时优先于 query", "operator": "布尔运算：AND（默认）或 OR", "is_regex": "布尔值，是否为正则表达式（Go RE2 语法），默认 false", "case_sensitive": "布尔值，是否区分大小写，默认 false", "whole_word": "布尔值，是否全词匹配，默认 false", "level": "日志级别：ALL（默认）、DEBUG、INFO、WARN、ERROR、CRITICAL、FATAL", "file": "可选精确授权文件相对路径；省略时进行全局搜索", "page": "当前批次内的页码，整数 1..1000，默认 1", "limit": "每页返回条数，1..20，默认 20", "context_lines": "可选前后上下文行数，0..10，默认 0", "file_offset": "上一批次返回的 next_file_offset 游标，默认 0；每批最多检索 512 个文件", "start_time": "可选起始时间下限（默认任务起始时间）", "end_time": "可选截止时间上限（默认任务截止时间）"}
}

func FindTool(catalog []ToolDefinition, name string) *ToolDefinition {
	for n := range catalog {
		if catalog[n].Name == name {
			return &catalog[n]
		}
	}
	return nil
}
