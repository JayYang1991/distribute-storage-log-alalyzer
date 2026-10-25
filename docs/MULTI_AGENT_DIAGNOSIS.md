# 业务流多 Agent 诊断

## 使用入口

本功能以 Issue 树组织业务流诊断：组件专家独立分析，交叉验证生成子 Issue，SRE 专家审阅后汇总。Issue 是持续工作记录，Run 是一次执行尝试；执行成功并不直接代表业务问题已完成。

1. 使用 **standalone Manager**。当前明确拒绝在 primary/backup 模式创建或执行新诊断，尚不支持跨 Manager 租约接管。
2. 管理员进入“规则与引擎中心 → Agent 专家配置”，或在多 Agent 任务中心点击“管理 Agent 专家”。在“Agent 专家”页点击 **新增 Agent**，填写唯一 ID、角色职责、参考知识和执行方式，再点“添加 Agent 到配置”；重复此步骤可创建存储、网络、SRE 等多个专家。列表显示全部 Agent、执行环境、组件分工，提供编辑和移除入口。新增时重复 ID 会报错，不覆盖已有专家；仍被引用的专家需先调整分工再移除。
3. 切换“组件分工与汇总”，为各组件指定主分析和可选备用 Agent，选择 SRE 汇总、可选通用兜底及排队时限，最后点 **保存并启用全部配置**。页面明确显示 Agent 数量、分工数量、配置版本及是否有未发布更改；切换页签后保留本页面已添加的配置草稿，刷新浏览器前需发布。组件匹配业务流阶段的 `component_name`，为空时使用 `target_module`，再回退到阶段名称；匹配区分大小写。
4. 从日志包业务流窗口选择/编辑阶段，设置可选的日志时间窗和优先级，点击“多 Agent 后台诊断”。日志包必须已解包并处于 ready 状态。
5. “多 Agent 诊断任务”和“Agent 专家配置”与“AI 知识与模型配置”同为规则与引擎中心的页面内页签，不弹出子窗口。无规则管理权限的普通用户仅显示诊断任务，Agent 专家配置仍仅限管理员。在任务页查看任务树/看板、组件结果、验证子任务、持久化分析状态、证据和执行历史。切换页签不会取消任务；明确点击“取消任务”才取消。

内置专家使用发起用户的有效 AI 模型配置。远程专家使用客户端自己的模型配置，Manager 不发送模型密钥。角色、知识、绑定、流程和诊断时间范围保存为任务快照；管理员后续修改只影响新任务。停用 Runtime 会立即拒绝其后续领取、工具调用和结果提交，但无法撤回已经发出的日志或保证离线进程立即退出。

## 远程客户端

客户端连接 Manager 后自动登记执行环境并上报执行器，由管理员在“执行环境”页核对并批准，凭据自动签发并保存到客户端配置；无需预先创建环境或手动生成凭据。随后新增/编辑远程 Agent，在“允许的执行环境”中选择一个或多个 Runtime，并指定客户端执行器 ID（Codex、Claude Code、OpenCode 或 API）。一个客户端可承载多个专家角色，注册客户端不会自动创建这些专家。执行环境列表展示批准状态、连接状态与上报执行器；环境读取失败不阻止新增内置模型 Agent。

```bash
export DIAGNOSIS_MANAGER_URL='https://analyzer.example.internal'
export DIAGNOSIS_RUNTIME_TOKEN='<管理员生成的运行环境凭据>'
export DIAGNOSIS_AI_PROVIDER='openai'
export DIAGNOSIS_AI_BASE_URL='https://model.example.internal/v1'
export DIAGNOSIS_AI_MODEL='<模型名称>'
export DIAGNOSIS_AI_API_KEY='<客户端模型凭据>'
./dist-log-analyzer agent-client
```

客户端与非回环 Manager 的连接必须使用 HTTPS，可在 Manager 前配置企业现有反向代理。本地验收允许 `http://127.0.0.1:<port>`。客户端注册凭据是持续使用的 Runtime 身份凭据，数据库只保存其 SHA-256 摘要；不应放进提示词、URL、仓库或截图。停用旧环境并创建新环境可更换凭据，既有任务中的绑定快照需要重新创建诊断才能使用新 ID。

独立 `agent-cli` 提供常驻 daemon、可执行 Agent 注册、Codex/Claude/OpenCode/通用 JSON 命令及模型 API 适配器，并内置 `agent-cli test` 支持在脱机离线状态下一键本地自测执行器连通性与参数映射。完整配置字段、测试命令、Windows/Linux 接入步骤及 Manager 签发 `DIAGNOSIS_RUNTIME_TOKEN` 的方法详见 [AGENT_CLI.md](AGENT_CLI.md)。主程序的 `agent-client` 子命令保留模型 API 接入兼容性。平台不自动执行报告中的处置命令。

日志片段可能发送给客户端所配置的模型服务，管理员应只批准满足数据策略的环境。本版没有通用自动脱敏和离线证据包下载功能；敏感日志接入前需使用既有预处理能力或受信任的内部模型。

## 任务与工具协议

管理员 API（需要有效管理员 Authorization 请求头）：

| 路径 | 方法 | 用途 |
|---|---|---|
| `/api/diagnosis/config` | GET / PUT | 读取/更新专家与绑定；PUT 携带当前 revision，过期版本返回 409 |
| `/api/diagnosis/config/preview-file-access` | POST | 预览组件文件访问规则命中情况与旧版迁移差异，支持分页与状态过滤 |
| `/api/diagnosis/runtimes` | GET | 列举客户端自动登记的环境；手动创建接口已移除 |
| `/api/diagnosis/runtimes/{id}` | PUT | `{"approved":true}` 批准；false 停用 |

### 组件文件访问范围规则（批次 A）

管理员可在“组件分工与汇总”中为每个组件绑定独立配置 `file_access` 访问规则：
- **规则模式**：`custom`（自定义规则）与 `legacy`（旧版自动匹配兼容模式）。新建组件默认采用显式自定义规则。
- **匹配语义**：以归档根目录为基准的相对路径，区分大小写。多条允许规则（`include`）取并集，排除规则（`exclude`）优先生效。
- **通配符支持**：单层通配 `*`（单段内字符）、单字符 `?`、跨目录递归完整段 `**`（匹配零层或多层目录，如 `**/ceph/osd.*.log`）。
- **安全与边界**：自定义模式下 include 为空即拒绝全部访问；系统公共日志（messages/syslog/dmesg 等）需显式声明或通过预设按钮一键导入展开；绝对路径、反斜杠、`..` 目录穿越及敏感文件（`.secret`、`.key`、`.pem`、隐藏文件）在基础安全层强制熔断拦截，任何规则均不可越权。
- **执行与隔离**：
  - 组件专家仅可探查该组件规则允许的文件。备用与通用专家接管、交叉验证、动态招募均保持目标组件的受限范围。
  - SRE 汇总使用本次任务所有参与组件允许文件的并集，移除全包放行旁路；某组件的排除规则只限制该组件自身，不破坏其他组件明确允许的并集。
  - 任务注入（`MakeTask`）、证据读取（`read_evidence`）、黑板（`Blackboard`）与组件报告均根据任务权限过滤，严防越权日志原文泄露。
  - 规则修改仅影响新发起的诊断任务，已有历史任务严格持有创建时的不可变策略快照。

用户 API（访客禁止，访问必须满足任务归属或管理员权限，以及实时归档权限）：

| 路径 | 方法 | 用途 |
|---|---|---|
| `/api/diagnosis/jobs` | POST | 创建任务，字段为 archive_id、workflow、priority（0..3）、可选 window_start/window_end |
| `/api/diagnosis/jobs` | GET | 返回最近 100 个可访问任务摘要 |
| `/api/diagnosis/jobs/{id}` | GET | 完整任务树、Run、记忆、结果、证据与事件 |
| `/api/diagnosis/jobs/{id}/events?after=N` | GET | SSE 事件，支持 Last-Event-ID 续接 |
| `/api/diagnosis/jobs/{id}/cancel` | POST | 取消后台任务及所有未完成工作 |
| `/api/diagnosis/jobs/{id}/retry/{issueID}` | POST | 在尝试预算内重试阻塞的 Issue |

创建支持 `Idempotency-Key` 请求头（最多 128 字节）：同一用户、同一键和相同请求内容返回已有任务；内容不同返回 409。时间格式为 `YYYY-MM-DD HH:mm:ss`，表示日志本身的时钟，不自动校正不同节点时区或时钟偏差。直接按行读取上下文可能包含时间窗外的相邻日志，供关联分析使用。

客户端 API（POST，Authorization 使用 Runtime 凭据）：

| `/api/diagnosis/client/` 后缀 | 用途 |
|---|---|
| `register` | 注册/更新在线时间；返回 Runtime 审批状态 |
| `claim` | 按管理员绑定、优先级与 FIFO 领取一个可执行任务；无任务返回 null |
| `heartbeat` | 续租及可选记忆检查点 |
| `tool` | 在当前 Run 范围内调用工具 |
| `complete` | 提交结构化结果与可选 usage |
| `fail` | 提交执行错误；符合配置时转交备用专家，否则阻塞 |
| `session-status` | 携带 job_id、issue_id，仅查询本 Runtime 曾执行的 Issue 是否结束，供原生会话清理使用 |

领取结果包含 job_id、run、issue、agent、workflow、日志时间窗、组件报告与证据摘要，不包含 Manager/Worker 的绝对解包目录或用户登录凭据。后续请求携带 `job_id`、`run_id`；更新记忆/提交结果携带该 Issue 的 `revision`（即 memory_revision）。非空记忆检查点成功后 revision 加一。相同 Run 的相同结果重发可幂等确认，修改结果则冲突。

工具请求示例：

```json
{
  "job_id": "dia-...",
  "run_id": "run-...",
  "tool": {"name":"read_log_context","file":"storage-03/storage.log","start_line":120}
}
```

可用工具：
- 基础探查：`list_directory`、`find_files`、`search_logs`、`global_search`、`read_log_context`、`get_log_statistics`、`compare_files`、`compare_time_ranges`、`compare_scopes`、`list_tools`
- 证据与协作：`read_evidence`、`find_evidence`、`get_analysis_coverage`、`list_specialists`、`list_collaborators`、`request_verification`、`read_collaboration`、`read_blackboard`、`post_blackboard_event`、`post_blackboard_hypothesis`
- 结构化时序与追踪：`list_metrics`、`query_metrics`、`resolve_entity`、`query_event_timeline`、`trace_request`
- 效率、知识与补采：`search_diagnostic_knowledge`、`discover_baselines`、`compare_baseline`、`request_additional_evidence`
日志位于远端 Worker 时在该 Worker 检索/扫描，不下载整个归档，也不在 Manager 打开远端绝对路径。跨组件原始文件访问仅对 SRE 开放；组件专家可读取同一诊断中已被授权收集的共享证据以交叉核对。

`get_log_statistics` 逐文件复用现有扫描与白名单消噪，返回统计和有界事件样本；普通 search/read 返回原始日志，便于复核被消噪的事实。所有引用须使用网关生成的证据 ID。证据保存文件版本指纹、行号、内容摘要；检测到同一文件版本变化时拒绝混合新证据，需重新创建诊断。文件版本为元数据指纹，内容 SHA-256 对应保存的片段，不等价于整包不可变快照。

## 交叉验证与记忆

Agent 的目录、文件查找、高级全局搜索、差分、动态工具目录与调用示例见 [Agent 日志探查工具](AGENT_TOOLS.md)。Manager 每次领取均下发当前可用工具，客户端续跑时也重新注入；新增工具不依赖客户端本地的目录结构。

Codex、Claude Code 和 OpenCode 按 Issue 复用各自原生 session；首轮注入角色与完整任务，工具循环后续轮次只传新增结果。映射保存在客户端 state_dir，daemon 重启或 SRE 等待验证后可按明确 ID 恢复。待审、阻塞和等待互证期间保留，Issue/Job 完成或取消后由客户端核实并清理。Manager 的 memory 检查点、结构化结论与证据继续作为持久状态，跨机器或原生会话失效后的下一次重试从检查点重建。API/通用 command 仍使用上下文重放。版本要求、清理范围和故障边界详见 [Agent CLI 会话生命周期](AGENT_CLI.md#同一-issue-的-session-与记忆生命周期)。

专家通过 `request_verification` 工具或结果中的 `followups` 提出验证请求。平台按既有绑定创建验证子 Issue，并保存请求与回复。发起者提交阶段结果后释放 Run，等待验证完成或明确缺口，再按原 Issue ID 续跑、修正判断，之后才允许 SRE 汇总。按来源、目标、规范化问题与证据集合去重，新证据不会被旧问题吞掉；不建立两个原组件互相等待的依赖。完整对比、协议与边界见 [Multica 交互对比与优化](MULTICA_COLLABORATION_COMPARISON.md)。

`followups` 也可在不知道 Issue ID 时填写 `target_component`，Manager 只匹配当前业务流已有组件。未知 ID、流程外的组件或缺少授权日志范围的请求会创建“未完成验证”记录并上报问题，不会自动给通用专家整包日志访问权。

## 分发兜底、排队期限与问题上报

管理员在“专家与环境配置”设置：

- 每个组件的 `agent_id`、可选 `fallback_agent_id`：专用专家与备用专家。
- 顶层 `general_agent_id`：可选通用兜底专家，必须引用管理员已创建的专家。远程模式同样要求批准的 Runtime 及可用执行器。建议其角色明确要求跨组件排查、保留反证和证据缺口；不要配置自动执行处置命令。
- 顶层 `queue_timeout_sec`：每一级达到可执行状态后的最长排队时间，默认 **120 秒**；`0` 使用默认值，可显式设置 **30～3600 秒**。配置随 Job 保存快照，修改只影响后续新建的 Job。

分发顺序为“组件专用专家 → 该组件备用专家 → 通用兜底专家”。达到排队时限，即使原因是执行槽繁忙，也会转向下一候选；执行失败或租约/执行时限到期时同样按授权策略切换。缺少专用绑定时仅可使用显式配置的通用专家；未配置通用专家则记录分析缺口。SRE 汇总使用“SRE 专家 → 通用专家”。重复专家 ID 只尝试一次路由，不会在主备之间反复切换；每个 Issue 的三次执行尝试上限继续生效。

例如三位不同候选均未领取任务时，默认最多经历约 3 × 120 秒的排队，然后转入未验证处理，另加调度轮询延迟；这不是整个诊断的总时间上限，已开始的 Run 仍受独立的租约、10 分钟总时限和三次尝试预算约束。等待前置组件/互证结果时，不消耗 SRE 的排队时间。

Manager 每次调度都会维护等待队列，即使没有远程客户端上线、两个内置执行槽都在忙，也会执行超时处理。`queued_at`、已尝试候选、问题与事件均持久化，Manager 重启后继续原来的计时与分发位置；没有时间字段的旧记录从首次维护时开始计时。Manager 关闭期间无法实际转派，恢复后根据保存的时间继续处理。

全部候选不可执行时：

1. 组件分析或验证 Issue 标记 `unverified=true`，保留原因并生成平台 `insufficient` 结果，状态转为待审阅，让 SRE 的依赖可以继续。
2. SRE 收到这些缺口；平台会强制最终判断为 `insufficient`、清空已确认根因与因果连线、加入缺失信息，不能靠模型遗漏问题来“确诊”。可保留已有证据和候选假设供人工复核。
3. 若 SRE 与通用专家也都不可执行，根任务进入 **failed / needs_attention**，保留系统生成的失败说明，提示管理员补充专家或修复环境后重新发起诊断。不会一直显示“等待汇总”。
4. 验证轮次或 64 个 Issue 的预算耗尽，也记录明确缺口；不会继续创建任务或无限追问。

问题通过以下渠道上报，均受原有任务访问权限约束：

- 任务列表显示异常数和未验证数；任务树/看板显示“未完成验证”、本级排队期限和原因，问题区可跳转相关 Issue。
- Job API 返回 `problems`（问题 ID、Issue、专家、代码、级别、说明、时间）及各 Issue 的 `unverified`。SSE/时间线发布 `problem.reported`、`issue.fallback` 等事件。
- SRE 结果包含平台写入的 `scheduling_problems`，最终报告显示“调度与验证异常”。备用专家成功接手后，历史转派记录仍保留，但不会因此单独把结果判为未验证。
- Manager 日志以 `[Diagnosis] job=… issue=… code=… severity=…` 输出已提交的问题，可接入既有日志监控；同一 Issue、专家和问题代码去重，避免每次轮询重复上报。每个任务最多保存 512 条结构化问题。

常见代码：`missing_binding`、`queue_timeout`、`fallback_assigned`、`execution_failed`、`run_timed_out`、`routing_exhausted`、`verification_target_unmatched`、`verification_rounds_exhausted`、`verification_budget_exhausted`。未匹配的互证请求可在问题记录及子 Issue 的 question/target 中查看详情。当前不会向邮件、即时消息或外部 webhook 自动发送通知。

通用专家和备用专家继承原目标组件的日志范围；仅 SRE 汇总按既有授权规则读取业务流组件范围。平台问题上报不会自动安装 Agent、批准 Runtime 或扩大日志权限。修复配置后需重新发起使用新配置的诊断；历史问题和报告不被覆盖。

结果包含 summary、verdict（supported/refuted/partial/insufficient）、observations、hypotheses、unknowns、memory，可选 followups、suggested_actions 和 SRE 专属 causal_links/root_cause_component。事实和假设必须引用已登记证据；证据不足时必须说明缺失信息。相同来源、位置、版本和内容的证据复用 ID，不能通过重复读取获得多份独立支持。

观察事实必须有正向证据；被反驳的假设可以只有已登记的反证，但仍校验证据存在性与组件文件范围。远程客户端收到 Manager 的结果校验错误（HTTP 400）后，会在同一 Run 内最多追加两次纠正机会；校验原因会写入实时控制台，原有租约、工具预算及文件权限继续生效。互证回复不会授予引用其他组件文件证据的权限，跨组件证据由 SRE 汇总。租约冲突等错误不走此纠正流程。

由 Manager 或其认证 Worker 读取的日志片段标记为已核验来源；旧记录只有在重新读取并匹配文件版本、位置与内容摘要后才升级标记，同时保持原证据 ID。该标记确认来源与内容，不代表模型推断或因果结论已经正确。

### 批次 B 证据检索、覆盖检查与黑板可靠性

- **`find_evidence` 证据检索**：支持按文件路径、关键词、实体标识、采集 Issue 及时间窗过滤已登记证据，分页返回并复用已有证据 ID。检索结果严格执行调用者组件文件授权范围，越权证据完全隔离不可见。
- **`get_analysis_coverage` 覆盖检查**：基于真实工具（`search_logs`、`global_search`、`get_log_statistics`、`read_log_context` 等）执行记录，统计授权范围内文件的扫描、消噪、截断、未分析状态。响应明确返回 `summary_health_warning` 提示“未命中日志警告或存在未分析文件不代表系统健康”。
- **`list_specialists` 专家发现**：提供管理员配置的可招募专家 ID、专长说明、授权组件及运行可用性（内置始终可用，远程检查 Runtime 在线状态）。招募前无需猜测 ID，严格杜绝凭据与 Token 泄露。
- **黑板可靠性与校验**：
  - 区分事件发生时间 `event_time` 与发布记录时间 `recorded_at`；未知事件时间保持未知，不伪造系统时钟。
  - 事实事件（`post_blackboard_event`）强制要求至少一条真实登记证据，无证据内容必须以假设（hypothesis）形式提出。
  - 假设更新（`post_blackboard_hypothesis`）采用乐观锁版本冲突检查（`version`）并维护完整历史记录（`history`）；置信度限制在 `[0.0, 1.0]` 区间；状态设为 `verified` 时必须具备支撑证据，且若存在反证必须记录未排除替代解释（`unexcluded_alternative`）与验证人（`verified_by`）。
  - 黑板增量与分页读取（`read_blackboard`）：支持游标 `since_event_id`、`since_version` 及组件、状态过滤与条数限制，防止全量上下文膨胀，并自动对越权证据执行视图脱敏。
- **确定性结论校验**：
  - `ValidateFinding` 校验结构和时间约束：因果链（`causal_links`）原因事件时间严禁晚于结果事件时间；SRE 综合分析在互证子任务未结束时严禁声明 `supported`；引用范围外证据直接拒绝。

Issue 的 memory、memory_revision、历史 Run 和事件是平台记忆。每轮恢复时注入角色快照、任务、上次记忆和报告；客户端丢失会话也可恢复。当前 API 执行器每轮创建模型调用上下文，不依赖第三方原生会话 ID。历史诊断不会自动进入其他任务的专家知识。

SRE 结果通过校验后关闭根 Issue；组件结果在此之前保留“待审阅”。摘要、根因、处置建议和 Mermaid 文本从同一结构化结果生成，界面按文本显示，避免模型 HTML 注入。引用存在性校验不代表语义或因果正确性；有证据争议时应保留候选原因、反证与未知项。

## 执行限制与恢复

- Manager 内置执行槽 2 个；每个远程 Runtime 同时执行 1 个任务。
- 每个用户最多 16 个活跃诊断；每个诊断 1..32 个业务阶段、最多 64 个 Issue。
- 每个 Issue 最多 3 次执行尝试（包含超时、重试和各类 Issue 的互证续跑）；单次结果最多提出 4 个验证任务，每 Issue 最多 8 个验证子任务，最多三层验证嵌套。排队每级默认 120 秒，耗尽兜底链后上报未验证或任务失败。
- 租约 90 秒，客户端每 20 秒续租；单次 Run 总时限 10 分钟。Manager 重启后等待租约失效，再从已保存记忆重试，拒绝旧 Run 迟到结果。
- 专家每轮最多 20 次模型调用，网关每个 Run 最多 30 次工具请求；单次工具最长 60 秒。
- 文件范围最多 512 个；搜索最多返回 20 条样本；上下文最多 100 行；样本响应按 64 KiB 限制并标注遗漏。
- 单任务最多 1000 条证据，任务记录最大 16 MiB；超限会明确失败。模型上下文和输出另有预算保护。
- 高优先级优先，其次先入先出；不抢占正在执行的 Run，不承诺离线环境队列的开始时间。

使用前需按真实日志规模评估容量。当前没有自动清理历史诊断、价格换算、跨 Manager 故障接管或向量知识库。Run 记录模型返回的 Token 用量，未返回时为 0，不能解释为免费；远程用量由客户端上报。生产备份使用既有数据库备份流程，并保护其中的日志证据。

## 验收

```bash
go test ./internal/diagnosis ./internal/store
go test ./internal/manager -run TestDiagnosis -count=1
go test -race ./internal/diagnosis ./internal/manager -run 'TestDiagnosis|TestLeases|TestVerification|TestFallback' -count=1
go test ./...
go build -o bin/dist-log-analyzer ./cmd/analyzer
node tools/js_linter/check_js.js --strict
```

回归覆盖租约过期、迟到结果、记忆版本冲突、重启持久化、验证依赖、虚假引用、主备专家切换、幂等创建、Runtime 容量与停用、越权文件读取、符号链接边界、消噪统计，以及真实 agent-client 通过 HTTP 连接 Manager 与模拟模型完成诊断。模拟模型只验证协议与状态流，不构成真实故障诊断准确率或性能证明；上线前仍需使用脱敏故障集进行人工标注评估。
