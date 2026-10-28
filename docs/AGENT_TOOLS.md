# Agent 日志探查工具与能力范围

Agent CLI 通过 Manager 的受控工具网关调用日志能力；日志不必复制到客户端，也不要求客户端安装 grep、find、diff 或挂载 Manager/Worker 文件系统。内置模型、API、command、Codex、Claude Code、OpenCode 使用同一套 JSON 工具协议。

## 能力核对

| 能力 | 工具 | 行为与边界 |
| --- | --- | --- |
| 目录浏览 | `list_directory` | 目录、递归文件列表、大小/修改时间、分页；只显示包含授权文件的目录 |
| 查找文件 | `find_files` | 相对路径/文件名 glob、路径文本搜索、目录限制、大小写选项与分页 |
| 文件内容搜索 | `search_logs` | 单文件或全部授权文件；正则、全词、大小写、多关键词 AND/OR、级别及时间过滤 |
| 全局关键字搜索 | `global_search` | 与 search_logs 相同，不指定 file 时遍历本 Issue 的授权文件；跨文件批次与命中结果分别翻页 |
| 读取原文 | `read_log_context` | 保留物理行号；每次 1～100 行，可继续读取，生成证据 ID |
| 消噪与聚类覆盖统计 | `get_log_statistics` | 复用单文件扫描、消噪、聚类筛选及覆盖告警；结果样本不等于全部原文 |
| 证据检索 | `find_evidence` | 按文件、关键词、实体、采集 Issue、时间过滤检索已登记证据，分页返回，受统一文件范围约束 |
| 覆盖检查 | `get_analysis_coverage` | 返回授权范围内文件的扫描、消噪、截断、未分析状态及覆盖告警；未命中不等于健康 |
| 专家发现 | `list_specialists` | 查看已配置专家的专长、授权组件与运行可用性；招募前无需猜测 ID，不暴露凭据 |
| 指标目录 | `list_metrics` | 发现授权文件支持的原生指标解析器（iostat、mpstat、sar、vmstat、meminfo等）、采样间隔与设备列表 |
| 指标时序查询 | `query_metrics` | 流式解析指标时序，支持设备筛选、平均/最大/最小下采样聚合，明确保留派生算法与缺失区间 |
| 实体关系解析 | `resolve_entity` | 解析节点、IP、OSD、设备及服务对应关系与证据依据，保留一对多候选与歧义，杜绝幻觉 |
| 跨文件事件时序 | `query_event_timeline` | 归一化跨文件日志事件至 UTC RFC3339Nano，标注时钟同步不确定性，防止假定微秒跨节点因果 |
| 请求/Trace追踪 | `trace_request` | 聚合请求/Trace各阶段跳步、耗时、重试与失败点，检测链路完整度与 ID 复用，追溯证据 |
| 搜索时序/级别分面/Trace | 搜索结果的 `details` | 返回底层检索引擎的 histogram、facets、extracted_traces；超出预算时明确标注 omitted |
| 文件/配置文本差异 | `compare_files` | 两份原文行窗口的 LCS 差分，返回 equal/add/remove 和物理行号；两边原文都登记证据 |
| 时间段差分 | `compare_time_ranges` | 复用项目现有时间段差分引擎，比较模式、异常和配置线索；支持取消和超时 |
| 同包目录/子包差分 | `compare_scopes` | 复用已有模式、告警及配置差分；两边目录内每个文件都必须属于当前授权范围 |
| 证据回查 | `read_evidence` | 按 ID 查询本 Job 已登记、可共享的证据 |
| 事件黑板 | `read_blackboard`、`post_blackboard_event`、`post_blackboard_hypothesis` | 增量分页读取；事实事件强制证据校验，发生时间与登记时间解耦；假设支持版本冲突检查与历史记录 |
| 协作互证 | `list_collaborators`、`request_verification`、`read_collaboration`、`spawn_specialist_inquiry` | 专家目录、创建验证子 Issue、动态招募专家、持久化请求与回复、原 Issue/session 续跑 |
| 故障知识库检索 | `search_diagnostic_knowledge` | 检索本地故障规则、术语表、噪声抑制与专家手册；作为解释依据，不替代故障证据，不访问外网 |
| 基线发现与比较 | `discover_baselines`、`compare_baseline` | 发现授权基线归档，核验版本/角色/完整性可比性（不得默认最新归档为健康基线），跨归档受限差分 |
| 结构化补采请求 | `request_additional_evidence` | 生成缺失文件/指标/日志的补采请求与只读采集命令建议；保留证据血统，不自动执行远程修复 |
| 工具发现 | `list_tools` | Manager 实际支持的目录、参数、说明和示例；query 可指定一个工具，只读取详细帮助 |

这是**当前诊断 Job 的只读探查能力**。组件专家使用管理员分配的文件范围，SRE 使用本业务流组件的文件合集；global 不表示整台机器、全部租户或所有日志包。历史 Job 的配置快照不自动扩大权限。任意跨包比较、上传/删除日志、修改权限、执行用户脚本或磁盘操作不通过这些诊断工具开放。图表生成、集群管理等其他页面功能也不等于客户端中的任意操作工具。

差分还需要任务所有者保有 `diff:view` 权限；无权限时任务工具目录隐藏 compare 工具，运行时也重新校验。文件搜索的关键字是内容，不应当把 timeout、err 等当作文件路径。

## Agent 如何知道并使用工具

Manager 在每次领取任务返回 `task.tools`，包含每个工具的 name、description、parameters 和 example；同一个 Issue 的新 Run 也重新下发。执行器在模型 Task 中保留精确参数并压缩重复示例，防止工具说明重复挤占上下文。用 `list_tools` 的 query 参数可以随时取得单个工具的完整说明与示例。原生 session 的后续 Run 虽不重发整个系统提示词，仍会收到这一轮的新工具目录。

平台工具使用 JSON 协议；内置/API 模型没有宿主机 shell。原生 CLI 可按实际执行器配置使用 shell、脚本与本机文件能力，先物化授权输入，再登记原文证据；不保证 Python、LSP、MCP 或网络可用。本机执行结果不自动等于平台已验证证据。一次平台响应只能包含一个 tool 或一个 result：

```json
{"tool":{"name":"find_files","pattern":"*.log","query":"storage","limit":100},"memory":"先定位授权的 storage 日志"}
```

Manager 返回目录结果后再按真实路径搜索：

```json
{"tool":{"name":"global_search","terms":["disk","timeout"],"operator":"AND","level":"ERROR","limit":20,"page":1},"memory":"跨授权文件核对磁盘超时"}
```

```json
{"tool":{"name":"list_tools","query":"compare_time_ranges"},"memory":"核对时间段对比参数"}
```

这些 JSON 由 agent-cli 自动转发至 `/api/diagnosis/client/tool`，补充 job_id、run_id，并使用运行环境凭据认证。无需把注册 Token 注入模型，也不要让模型自己拼 HTTP 请求。

拼错参数名（例如把 query 写成 keyword）会被拒绝，不能静默变成默认检索；执行器把解码错误反馈模型修正。工具执行失败时反馈 error、对应 tool_help 和恢复提示。三次无效 JSON 会终止本轮，网关的租约、权限与工具调用预算照常生效。说明与自动化测试能验证工具可见、字段可传递和出错后可纠正；不能保证任意真实模型总能选择正确的排障步骤。

## 目录与搜索分页

- `list_directory`：path 默认根目录，recursive 默认 false；offset 默认 0，limit 默认 100、最大 200。按相对路径稳定排序，读取 next_offset，直到 has_more=false。响应有字节预算，可能少于 limit。
- `find_files`：pattern 匹配相对路径或文件名，支持 Go path.Match 的 `*`、`?`、字符集合；不支持 `**`。query 是路径字面子串，path 是目录前缀；默认忽略大小写，case_sensitive=true 可精确匹配。分页方式同上。
- 搜索 query 最多 256 字节；terms 最多 8 项、每项最多 256 字节，提供 terms 时优先使用它。operator 为 AND/OR；is_regex 使用 Go 正则语法，另支持 whole_word、case_sensitive、level、start_time、end_time。
- 每批扫描最多 512 个精确授权路径，每页最多返回 20 条命中，page 为 1～1000。先读取当前批的 next_page，再把 file_offset 改成 next_file_offset 并将 page 重置为 1。批次 totals 不是所有批次的汇总；最后一批 has_more_files=false。
- 文件批次可以省略 file；指定 file 时只搜索该真实授权路径。路径白名单使用精确匹配，不使用网页旧版搜索的路径模糊匹配。
- 空 query/terms 仍保留旧行为：搜索 WARN/ERROR/FATAL/PANIC/TIMEOUT 样本。要搜索其他内容应明确传参。无匹配、样本缺失、引擎截断或未知时间戳排除均不能直接证明健康。
- details 标明 total_hits、has_more、truncated、scope_file_count、batch_file_count、excluded_no_time_count；聚合/样本超预算会标注 aggregations_omitted/samples_omitted。Worker 的命中熔断后翻页仍保留 truncated=true。
- 搜索时间范围默认 Job 窗口，可进一步收窄；超出 Job 窗口会报错。原始行读取按物理行号定位，不套用时间过滤。

旧 `list_component_logs` 继续可用；超过 512 个文件时提示改用分页目录接口，不再因此阻断目录浏览和分批全局搜索。

## 差分与证据

```json
{"tool":{"name":"compare_files","file":"node-a/app.conf","file_b":"node-b/app.conf","start_line":1,"start_line_b":1,"line_count":100},"memory":"比较两节点配置原文"}
```

compare_files 的窗口最多各 100 行、合计最多 48 KiB。operations 的 a/b 是左右文件物理行号，evidence_ids 指向同时返回且已持久化的原文证据。left_has_more/right_has_more 及 next_start_line/next_start_line_b 支持继续读取；窗口相同不能解释为整个文件相同。

compare_time_ranges 参数为 file、start_time/end_time（A）、start_time_b/end_time_b（B）；每边至少显式提供一个边界，且不得超出已配置 Job 窗口。compare_scopes 使用 path/path_b，在当前日志包内对比两个目录；包含任一未授权文件即报错，应缩小范围或改用 compare_files。

模式/配置差分报告属于**派生分析**，不会伪造原文行号或证据 ID。应根据样例继续搜索/读取原文，引用真正登记的证据。无法安全映射到归档相对路径的临时样本位置会省略并标注 sample_locations_omitted；报告过大时返回汇总并标注 report_truncated。

远端行窗口差分通过 Worker 原文接口执行。既有时间段/模式差分引擎可能按需拉取单文件到 Manager 临时目录；不会下载整个归档。远端目录的配置差分只暂存已授权且不超过 4 MiB 的文件（沿用配置解析器限制），最多 256 个、目录总计 32 MiB，完成或失败后清理。规模超限报错并要求缩小范围，不能把未比较的配置当成一致。

## 结构化时序、实体与调用链探查

### 1. 指标发现与流式查询 (`list_metrics` / `query_metrics`)
- `list_metrics`: 在授权文件范围内匹配原生指标解析器（`native:iostat`、`native:mpstat`、`native:sar_dev`、`native:vmstat`、`native:meminfo` 等），返回可用指标集、设备列表、物理单位及预估采样间隔。
- `query_metrics`: 参数包括 `file`、`metric`（如 `%util`、`r/s`、`%usr`）、可选 `device`、`start_time`/`end_time`、`aggregation`（`avg`、`max`、`min`、`raw`）、`limit`。透明返回算法派生版本（`derivation`）及统计指标（`min`/`max`/`avg`），不支持的格式明确报错，拒绝虚构行号。

### 2. 实体关系解析 (`resolve_entity`)
- `resolve_entity`: 传入 `entity`（如 `osd.4`、`192.168.1.10`、`sdb`）。严格基于授权文件路径层级与文件上下文真实出现内容进行关联分析。返回候选节点、IP、设备、关联文件与物理行号证据依据（`evidence_basis`）。
- 存在多节点或多 IP 对应时，显式在 `ambiguities` 中声明一对多歧义，杜绝强行绑定或幻觉。

### 3. 跨文件事件时序 (`query_event_timeline`)
- `query_event_timeline`: 参数包括 `query`、`level`（`ALL`、`ERROR`、`WARN` 等）、`start_time`/`end_time`、`offset`、`limit`。
- 将多节点跨文件日志事件归一化至 UTC RFC3339Nano 标准时间戳。归档缺乏 PTP/NTP 时钟同步证据时，标注 `clock_offset_uncertainty` 与 `causality_warning`，防止误把跨节点毫秒顺序直接断言为强因果关系。

### 4. 请求调用链路追踪 (`trace_request`)
- `trace_request`: 传入 `trace_id`（如 Request ID、Op ID）。在授权文件范围内聚合该 Trace 经过的所有跳步（stages）。
- 区分 `enqueue`、`dispatch`、`process`、`retry`、`ack`、`failure` 各阶段，计算跳步间延迟与总持续耗时。自动统计 `retries_detected`、标注 `failure_points`、检测链路完整度（`link_incomplete`）及潜在 ID 复用（`potential_id_reuse`），所有跳步保留物理行号和证据依据。

## 工具预算、知识与补采闭环

### 1. 分类成本预算与上下文控制
- 工具调用按业务类别分类核算硬上限：元数据查询（`metadata`: 50 次）、重扫描/计算（`scanning`: 30 次）、专家互证与补采（`collaboration`: 15 次）。
- 当某类别剩余额度 <= 2 时，响应自动返回 `budget_warning`，提醒模型及时预留总结机会，持久化已取得证据与 unknowns。
- 缓存键包含 `archive_id`、`file_version`、`rule_version`、`scope_hash`、`query_hash` 及解析器版本，彻底杜绝跨权限缓存泄露。

### 2. 诊断知识库检索 (`search_diagnostic_knowledge`)
- 参数：`query`、`component`、`software_version`、`error_code`、`config_key`、`limit`。
- 本地检索故障规则库、企业专有术语表、误报噪声过滤规则及管理员维护的专家手册。
- 返回适用组件、版本与更新时间戳。知识作为诊断线索与解释依据，严禁替代当前故障的物理证据；完全离线，不默认连接外部网络。

### 3. 基线发现与受限差分 (`discover_baselines` / `compare_baseline`)
- `discover_baselines`: 扫描经用户授权可访问的其他归档包，系统级自动核验版本、节点角色、时间跨度及文件采集完整性是否可比；在结果中强制输出健康警示，**严禁默认将“最新归档”当做健康基线**。
- `compare_baseline`: 参数包括 `baseline_archive_id`、`file`、`baseline_file`、`mode`。两端归档均重新经过当前 Issue 的授权范围校验，比对配置或行级差异，返回新增/缺失行统计与样例。

### 4. 结构化补采请求 (`request_additional_evidence`)
- 参数：`missing_type`（`file`、`metric`、`config`、`log`）、`target_identifier`、`target_node`、`time_window`、`reason`、`hypothesis_id`、`suggested_read_only_command`。
- 将缺失信息与只读排查建议登记到任务的 `additional_evidence_requests`，追踪 `pending`/`fulfilled`/`unavailable` 状态。
- **安全保障**：仅生成结构化只读采集建议与补采记录，严格禁止平台或客户端自动执行远程写入、重启或修复操作。

## 升级与验证

同时升级 **Manager、存储 Worker 和 agent-cli**；凭据、配置文件及原生 session 映射不变。Worker 搜索响应必须确认 exact_file_paths=true；旧 Worker 缺少此能力时诊断搜索拒绝执行并提示升级，避免把模糊路径扫描当成已授权的精确范围。

```bash
go test ./...
go vet ./...
go test -race ./internal/diagnosis ./internal/diagnosisclient
go test -race ./internal/manager -run TestDiagnosis -count=1
go test -race ./internal/worker -run TestSearch -count=1
bash tools/build_agent_cli.sh
```

回归包括本地/远程目录发现、隐藏文件隔离、精确路径与旧缓存隔离、搜索分页/时间过滤、截断缓存、三种原生 CLI 的高级搜索参数转发、续跑的新工具目录、错误参数纠正、真实差分引擎、远端配置对比及权限/路径/预算/取消边界。模型和 Worker 通过可控测试服务驱动，不进行付费模型或真实集群操作。

## 诊断可信度边界（2026-10-28）

- Trace 使用完整 ID token 边界匹配；阶段仍为关键词派生候选。stages 按 offset/limit 分页，total_hops 为全量命中，failure_points 最多 100 条；跨节点延迟需要另行核实时钟同步。
- 时间线返回 coverage（扫描文件/行、内容过滤后无时间戳行、假定时区行）；有显式时区时保留其偏移，未知时区按 UTC 排序并明确标注假定。syslog 年份未知，不能据此建立跨年因果。读取或扫描失败返回错误，不能用部分结果证明健康。
- 基线发现不再把 Category 当作软件版本、上传/完成时间当作日志时间。现有归档未持久化真实运行版本、节点角色、日志覆盖时间及采集清单；这些信息未核验时 is_comparable=false，需补采核验后人工选择，不能自动宣称健康或完整。
- 诊断 Job、归档 Copilot、报告聊天、单文件聊天与单文件 Agent 下钻共用 internal/diagnostictools 的通用探查契约；各入口按权限、文件范围与运行环境下发可执行目录。归档图表和报告导航仍保留兼容工具。

## AI 入口共享工具（2026-10-28）

通用参数目录及严格 JSON 解码统一放在 `internal/diagnostictools`；`internal/diagnosis` 保留类型别名与兼容函数。Manager 的 `archiveEvidenceTool` / `structuredArchiveTool` 同时供 Job 和聊天使用，避免各自实现搜索、上下文、统计、差分与结构化查询。

共享只读工具共 16 个：`list_tools`、`list_directory`、`find_files`、`search_logs`、`global_search`、`read_log_context`、`get_log_statistics`、`compare_files`、`compare_time_ranges`、`compare_scopes`、`list_metrics`、`query_metrics`、`resolve_entity`、`query_event_timeline`、`trace_request`、`search_diagnostic_knowledge`。知识版本过滤的准确参数为 `software_version`。

- 归档/报告聊天在当前用户可访问的归档安全文件范围内探查；单文件聊天及单文件 Agent 只允许当前文件，不能通过 global、file_b 或目录差分扩大范围。
- 每次执行重新校验用户状态、归档权限和精确文件范围；差分需要 diff:view。聊天每轮共享工具调用最多 30 次，单次执行最多 60 秒，原有模型轮次上限继续生效。错误不会回退为未经网关校验的本机读取。
- 工具目录查询不下载文件；执行时才获取存储节点的准确文件目录。远端搜索、原文、统计和差分复用 Job 的 Worker 路由。远端 Worker 缺少 exact_file_paths 支持时拒绝诊断搜索。
- 聊天暂不下发需要 Manager 本地输入的远端指标、实体、时间线及 Trace 解析工具，避免将 Worker 绝对路径误当作本机目录。以 list_tools 为准。
- 聊天原文证据返回明确的 response anchors 并可转成 Copilot evidence.added 事件；不伪造持久化 Job 证据，不创建隐藏 Job 或租约。Job 继续使用原有证据持久化、覆盖统计与预算。
- 黑板、专家互证、补采登记及全量分析记录等依赖 Job 状态的工具仍通过 Job 提供；原生物化/本机脚本工具仅由对应原生执行器提供。
- 旧 read_log_window 与 search_archive_logs 调用在共享入口转换为标准参数；不兼容的多文件旧参数要求模型改用规范分页查询。归档节点、文件、图表、诊断报告及业务流程导航保持兼容。
