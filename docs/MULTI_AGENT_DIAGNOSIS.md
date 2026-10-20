# 业务流多 Agent 诊断

## 使用入口

本功能以 Issue 树组织业务流诊断：组件专家独立分析，交叉验证生成子 Issue，SRE 专家审阅后汇总。Issue 是持续工作记录，Run 是一次执行尝试；执行成功并不直接代表业务问题已完成。

1. 使用 **standalone Manager**。当前明确拒绝在 primary/backup 模式创建或执行新诊断，尚不支持跨 Manager 租约接管。
2. 在“规则与引擎中心 → 多 Agent 诊断任务 → 专家与环境配置”创建专家，填写角色职责、参考知识和执行方式。
3. 配置组件到主专家、可选备用专家的绑定，选择 SRE 汇总专家，再“保存并启用配置”。组件匹配业务流阶段的 `component_name`，为空时使用 `target_module`，再回退到阶段名称；匹配区分大小写。
4. 从日志包业务流窗口选择/编辑阶段，设置可选的日志时间窗和优先级，点击“多 Agent 后台诊断”。日志包必须已解包并处于 ready 状态。
5. 在任务中心查看任务树/看板、组件结果、验证子任务、持久化分析状态、证据和执行历史。关闭窗口不会取消任务；明确点击“取消任务”才取消。

内置专家使用发起用户的有效 AI 模型配置。远程专家使用客户端自己的模型配置，Manager 不发送模型密钥。角色、知识、绑定、流程和诊断时间范围保存为任务快照；管理员后续修改只影响新任务。停用 Runtime 会立即拒绝其后续领取、工具调用和结果提交，但无法撤回已经发出的日志或保证离线进程立即退出。

## 远程客户端

在管理界面创建运行环境，安全保存仅显示一次的注册凭据。客户端启动后上报注册，再由管理员批准；随后为远程专家填写允许的 Runtime ID，并配置组件绑定。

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

独立 `agent-cli` 提供常驻 daemon、可执行 Agent 注册、Codex/Claude/OpenCode/通用 JSON 命令及模型 API 适配器。完整配置字段、Windows/Linux 接入步骤及 Manager 签发 `DIAGNOSIS_RUNTIME_TOKEN` 的方法详见 [AGENT_CLI.md](AGENT_CLI.md)。主程序的 `agent-client` 子命令保留模型 API 接入兼容性。平台不自动执行报告中的处置命令。

日志片段可能发送给客户端所配置的模型服务，管理员应只批准满足数据策略的环境。本版没有通用自动脱敏和离线证据包下载功能；敏感日志接入前需使用既有预处理能力或受信任的内部模型。

## 任务与工具协议

管理员 API（需要有效管理员 Authorization 请求头）：

| 路径 | 方法 | 用途 |
|---|---|---|
| `/api/diagnosis/config` | GET / PUT | 读取/更新专家与绑定；PUT 携带当前 revision，过期版本返回 409 |
| `/api/diagnosis/runtimes` | GET / POST | 列举环境/创建注册凭据，POST 请求为 `{"name":"环境名称"}` |
| `/api/diagnosis/runtimes/{id}` | PUT | `{"approved":true}` 批准；false 停用 |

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

可用工具：`list_component_logs`、`search_logs`、`read_log_context`、`get_log_statistics`、`read_evidence`。日志位于远端 Worker 时在该 Worker 检索/扫描，不下载整个归档，也不在 Manager 打开远端绝对路径。跨组件原始文件访问仅对 SRE 开放；组件专家可读取同一诊断中已被授权收集的共享证据以交叉核对。

`get_log_statistics` 逐文件复用现有扫描与白名单消噪，返回统计和有界事件样本；普通 search/read 返回原始日志，便于复核被消噪的事实。所有引用须使用网关生成的证据 ID。证据保存文件版本指纹、行号、内容摘要；检测到同一文件版本变化时拒绝混合新证据，需重新创建诊断。文件版本为元数据指纹，内容 SHA-256 对应保存的片段，不等价于整包不可变快照。

## 交叉验证与记忆

Codex、Claude Code 和 OpenCode 按 Issue 复用各自原生 session；首轮注入角色与完整任务，工具循环后续轮次只传新增结果。映射保存在客户端 state_dir，daemon 重启或 SRE 等待验证后可按明确 ID 恢复。待审、阻塞和等待互证期间保留，Issue/Job 完成或取消后由客户端核实并清理。Manager 的 memory 检查点、结构化结论与证据继续作为持久状态，跨机器或原生会话失效后的下一次重试从检查点重建。API/通用 command 仍使用上下文重放。版本要求、清理范围和故障边界详见 [Agent CLI 会话生命周期](AGENT_CLI.md#同一-issue-的-session-与记忆生命周期)。

专家结果通过 `followups` 提出带有目标组件 Issue ID、明确问题和证据引用的验证请求。平台按既有绑定创建验证子 Issue，所有验证结果完成后才允许 SRE 汇总。相同来源 Issue、目标 Issue 和问题去重；验证请求不建立相互等待的组件依赖。

结果包含 summary、verdict（supported/refuted/partial/insufficient）、observations、hypotheses、unknowns、memory，可选 followups、suggested_actions 和 SRE 专属 causal_links/root_cause_component。事实和假设必须引用已登记证据；证据不足时必须说明缺失信息。相同来源、位置、版本和内容的证据复用 ID，不能通过重复读取获得多份独立支持。

Issue 的 memory、memory_revision、历史 Run 和事件是平台记忆。每轮恢复时注入角色快照、任务、上次记忆和报告；客户端丢失会话也可恢复。当前 API 执行器每轮创建模型调用上下文，不依赖第三方原生会话 ID。历史诊断不会自动进入其他任务的专家知识。

SRE 结果通过校验后关闭根 Issue；组件结果在此之前保留“待审阅”。摘要、根因、处置建议和 Mermaid 文本从同一结构化结果生成，界面按文本显示，避免模型 HTML 注入。引用存在性校验不代表语义或因果正确性；有证据争议时应保留候选原因、反证与未知项。

## 执行限制与恢复

- Manager 内置执行槽 2 个；每个远程 Runtime 同时执行 1 个任务。
- 每个用户最多 16 个活跃诊断；每个诊断 1..32 个业务阶段、最多 64 个 Issue。
- 每个 Issue 最多 3 次执行尝试（包含超时、重试和 SRE 验证轮次）；单次最多提出 4 个验证任务。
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
