# v1.1.4 超大日志分析使用与运维说明

## 1. 入口与推荐步骤

1. 在“日志归档与文件”中找到目标归档，打开“文件浏览”。通过完整目录确认文件；同名日志可能来自不同节点，不能只按 basename 判断。
2. 打开文件，点击“🤖 AI 降噪诊断”。检查起止时间。模型分析与“完整文件扫描与全部匹配导出”是两项独立操作。
3. 展开“完整文件扫描与全部匹配导出”，点击“开始完整扫描”。任务在存储 Worker 或 Manager 执行，不依赖模型额度。关闭窗口不会取消后台任务，需显式点击取消。
4. 完成后检查已扫描行数/字节、匹配数量是否精确、未解析和无时间戳排除项。预览截断与完整匹配集状态分别显示。
5. 点击“下载完整匹配 JSONL”，获得全部已保存匹配及物理行号、字节偏移、原文。下载直接流入浏览器文件，不先在网页内存中拼接整份数据。
6. 展开“查看扫描参数与聚类明细”检查查询、时间范围、首次/末次、模板、直方图与 trace 统计。级别统计对应扫描输入，不等于某个查询过滤后的匹配分布。
7. 继续模型分析或多 Agent 诊断时，请明确要求复用同版本扫描记录，并对关键首发、恢复及反证注册原文证据。完整扫描只是数据覆盖，不等于因果关系已经成立。

![真实浏览器完整扫描与完整导出](images/v1.1.4/full-scan.png)

## 2. 多 Agent 与本地执行器

归档“AI 智能诊断”→“Agent 协同工作台”→“发起新任务”。描述故障、节点、范围及必须完成的检查。任务视图的“大文件数据与完整分析过程”可折叠，显示文件物化、哈希、执行位置、本地声明/平台扫描、缓存命中、覆盖与结果下载。实时控制台还记录实际提示词、命令、模型输出与工具动作。多个专家复用同源结果不属于独立复核。

![真实 AGY 协同任务完成与扫描过程](images/v1.1.4/multi-agent-agy.png)

建议描述：

> 对 node-a/var/log/storage.log 做完整扫描，查看首次 ERROR 和最后恢复；比较 node-b 同期现象。先 plan_log_analysis，再 run_log_analysis；明确扫描精确性和排除项，并通过原文注册证据。无法排除的解释放到 unknowns。

原生工具协议：

| 工具 | 用法与结果 |
| --- | --- |
| plan_log_analysis | 授权文件大小、版本、相关历史分析 ID、建议位置和检查清单；规划本身不表示完成 |
| request_log_materialization | full 完整文件，line_window 最多 20,000 行，time_window 时间切片；返回版本、SHA256 和实际范围 |
| list_local_inputs | 当前执行轮次已校验的输入清单与路径 |
| run_log_analysis | 默认在 Windows/本地客户端计算；mode=platform 在存储侧独立计算；匹配流式保存为完整 JSONL |
| export_match_results | 复用已完成结果 ID，无需让模型逐页阅读全部匹配 |
| read_local_log_context | 原生客户端的稀疏行索引读取，1..100 行且最多 64 KiB；物理行号不变，明确截断 |
| read_log_context / register_local_evidence | 平台读取/核验原文后生成证据 ID；本地脚本或聚合结果不能代替原文核验 |

大文件超过 500 MiB 不直接拒绝。预下载只准备已确认完整路径且合计不超过 64 MiB 的输入；大文件按需显式获取，资源不足时请求 Worker 完整计算。通配符需要分页发现后选择，不会只把前几个文件当作整个授权集合。

## 3. 原生 CLI

不要求 Windows 预装 rg/Python，客户端自带扫描器：

```powershell
agent-cli.exe analyze-log --input D:\logs\storage.log --output-dir D:\log-cache\analysis --query timeout
agent-cli.exe read-log-context --input D:\logs\storage.log --index-dir D:\log-cache\index --line 10000001 --count 20
agent-cli.exe test --config config.json --id agy --timeout 90s --prompt 'Reply with OK. Do not use tools.' --json
```

两种计算命令输出 JSON，正文匹配集另存 JSONL。相同授权域、文件版本/哈希和参数可复用；查询或扫描器版本变化会重新计算。行索引每 1024 行保存一个 64 位偏移，按文件版本复用。缓存匹配集命中会复核输出哈希。输入任务副本只读，结束清理；原生宿主执行仍依赖本机权限，不是操作系统级安全沙箱。

原生任务提供 TASK_INPUTS、TASK_WORKSPACE、TASK_OUTPUTS；由 agent-cli 启动时还提供 TASK_LOG_ANALYZER。请通过清单获取路径，不拼接服务器绝对路径或任意下载 URL。

## 4. OpenCode / AGY 配置

可在客户端 executors 中并列配置，重启后自动上报：

```json
{
  "default_executor": "agy",
  "executors": [
    {"id":"agy","name":"Windows AGY","kind":"agy","command":"C:/Users/your-name/AppData/Local/agy/bin/agy.exe"},
    {"id":"opencode","name":"Windows OpenCode","kind":"opencode","command":"C:/Users/your-name/.opencode/bin/opencode.exe","model":{"model":"provider/model"}}
  ]
}
```

在系统 AI 模型配置和远程专家配置中分别选择相同运行环境的实际执行器。AGY 使用 stdin NDJSON，等待 SUCCESS result 且有非空 response；默认每次新会话，连续性来自当前任务的显式记忆，不读取其他归档对话。没有使用全局 --continue。此适配要求 AGY 通过平台 JSON 工具信封调用诊断工具，由客户端在本地执行确定性扫描或转交 Worker；AGY 原生工具不作为这个传输协议的一部分。其他原生 CLI 的宿主工具能力保持其原有配置。

OpenCode 的 Free usage limit reached 会明确显示并停止本轮进程，避免无结束事件时无限等待。test 默认 90 秒，可用 --timeout 调整，任务总期限仍独立控制。恢复额度或切换可用模型属于提供商配置，不应通过反复重试伪装成功。

## 5. 缓存与容量

| 配置 | 默认值 / 语义 |
| --- | --- |
| DISTLOG_LOG_CACHE_BYTES | 21474836480（20 GiB），每个进程的日志缓存资源组上限 |
| DISTLOG_LOG_CACHE_TTL_HOURS | 24，小于等于 0 或无效值使用默认值 |
| 磁盘底线 | 保留至少 256 MiB；下载、扫描、结果上传还持续检查实际空间 |
| 传输 | 流式小缓冲、Range/If-Range 重试、长度+SHA256 校验、原子发布 |
| 输入 / 派生数据 | 原生 input、analysis、index 共用资源预算；Manager 物化/结果共用预算；Worker 自己有独立预算 |

客户端的任务副本也消耗磁盘。20 GiB 不是 10 GiB 全命中场景的总磁盘保证：源缓存、任务副本、结果 JSONL 和上传产物可能需要数倍空间。空间不足返回具体错误，不能静默抽样。当前实现串行合并同进程的下载/准备，避免重复传输；多个服务进程并不共享全局配额协调器。

TTL/LRU 清理保护正在写入的 .part/.upload、近期文件及短期物化快照。原生任务输入为独立只读副本，缓存淘汰不会破坏已挂载任务输入；缓存被淘汰后允许重算。权限校验在新物化、上下文读取、证据注册、上传和用户下载时执行。关闭/撤销任务不会把已下载到本机的字节远程抹除。

## 6. 完整性的判读

- scan_complete：是否读完源输入；bytes_scanned/total_bytes 是源文件字节，不是窗口内日志字节。
- match_count_exact：计数是否可以称精确；result_set_complete：匹配集是否全部落盘。
- preview_truncated：仅摘要预览是否省略记录，不代表磁盘匹配集不完整。
- unparsed_records：非法 UTF-8、超过 1 MiB 的单条物理日志等无法完整解析的记录。仍继续扫描其他行，但不得声称精确覆盖。
- excluded_no_timestamp：要求时间过滤却没有可解析时间戳的行；缩进续行继承前文时间并独立计数。乱序时间不会提前停止。
- aggregation_truncated：模板/trace/时间桶达到摘要预算，或模板文字作了截断；原文结果集有独立状态。

多 Agent 协议中的最终根因字段必须有证据文件对应版本的完整平台扫描、完整任务时间范围、无查询/级别缩窄、无解析或时间排除。native_client_reported 可供分析参考，但不能独立通过此门槛。局部事实及部分假设仍可交付，并说明未完成项。该门槛不保证模型的因果推断永远正确。

## 7. 兼容、回退与当前边界

客户端上报 materialization_v2、resumable_download、local_scan_v1、coverage_v2。旧客户端继续使用原接口；完整匹配不依赖旧搜索分页。原有 search_logs 的预览响应明确不构成完整扫描证明。

此次使用显式工具/完整扫描按钮启用新路径，现有搜索保持原入口；不另加一个声称关闭全部新能力的全局 feature flag。Manager 中转数据，未启用 Worker 直连短期凭证下载。下载准备请求仍需等待快照就绪；单文件完整扫描本身为后台任务。尚未实现时间/请求 ID 的独立持久索引、自定义脚本内容寻址缓存或跨进程租户资源调度；当前有行索引、按查询参数复用的完整扫描结果，以及有界时间/trace 聚合。这些设计增强不能作为已实现能力宣传。

缓存可重建。回退版本前保留业务数据库、归档与证据目录；不要为清理缓存删除业务归档。新字段增量存储。完整 JSONL 下载链接为五分钟单用途授权票据，过期重新点击下载即可。
