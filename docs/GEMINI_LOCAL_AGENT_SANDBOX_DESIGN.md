# Gemini 实施设计：Manager 授权下载与本地 Agent 沙箱分析

日期：2026-10-22
代码阅读基线：`cbdd3bb`（实施前必须复核最新 HEAD）

## 0. 给 Gemini 的任务指令

你负责按本文实现“平台发现和授权数据 → 按需下载日志 → 独立沙箱中运行原生 Agent → 平台验证证据并汇总”的完整功能。先阅读 `AGENTS.md`、`docs/AI_WORKFLOW.md`、现有实现和测试，检查工作区改动，再按本文分批实施、审查、测试和交付。不要以提示词限制、不同工作目录或工具注册成功代替功能与隔离验收。

本文生成阶段仅编写文档，没有启动 Gemini 或授权部署。用户将本文作为实施任务交给 Gemini 时，构成对本任务的明确委派；不永久改变默认 Codex 工作流，不调用其他实现代理。最终接受仍需 Codex 独立审查。遵循仓库每批验收后提交、推送的约定，禁止强推、改写历史、绕过 hooks 或提交无关改动。

本文是 `docs/GEMINI_MULTI_AGENT_OPTIMIZATION_TASK.md` 的后续架构设计：保留前文的数据权限、证据和协作要求，将执行架构升级为原生 Agent 在隔离环境内自主使用工具。前文中“只能通过 stdout JSON 每轮调用一个平台工具、禁止所有本地工具”的限制，仅保留给兼容模式，不应用于新的沙箱原生模式。现有已完成工具必须复用并复核，不重复建设。

本任务不部署生产、不操作真实磁盘或真实集群，不在宿主机自动安装容器引擎，不自动改宿主防火墙。使用本地可丢弃测试环境验证；缺少环境时明确报告，不以不安全模式冒充完成。

## 1. 目标、边界与关键决策

### 1.1 产品目标

1. Agent 能通过平台发现相关日志，并按需下载自己获准访问的完整文件或片段。
2. Agent 能在沙箱内使用原生文件读取、全文搜索、编辑、Shell、Python/JavaScript、绘图等功能，自主编写和迭代分析脚本。
3. 同一宿主机可运行多个组件任务，各任务不能读取彼此的数据、会话和凭据。
4. 所有最终引用可映射到平台原始文件与行号；本地计算结果具有明确来源。
5. 保留现有租约、重试、互证、续跑、部分结果和管理员文件范围机制。

### 1.2 安全边界

- 工作目录是组织方式，不是访问隔离。同一系统用户通常能读其他任务目录。
- 平台日志权限由 Manager 决定；本地 CLI、模型和脚本不能扩大授权。
- 可信边界包含 Manager、存储 Worker、客户端 supervisor、宿主管理员及容器运行时。Agent、日志内容、脚本及产物均不可信。
- 宿主管理员可以读取已下载数据；不要宣称容器可防宿主所有者。对不可信客户端宿主，必须保持服务端分析或选择受控服务器运行时。
- 容器隔离适用于可信宿主上的任务隔离，不是对内核漏洞的绝对防护；更高要求可扩展 VM 后端。
- 允许日志进入已批准模型服务意味着模型服务可能接收日志内容。网络关闭不能同时阻断必要模型推理；必须设计明确的模型出站通道。

### 1.3 两种执行模式

| 模式 | 用途 | 行为 |
| --- | --- | --- |
| `platform_only` | 兼容既有客户端与 API 执行器 | 使用当前平台工具 JSON 循环，不宣称具备本地隔离计算 |
| `sandbox_native` | 本设计新增 | 原生 CLI 在任务沙箱内运行，可直接使用本地工具；平台能力经受控桥接调用 |

不新增“宿主无限权限但宣称隔离”的模式。管理员明确选择模式及允许的运行时；不满足沙箱能力时排队、报告不可用，或按预先配置的策略降级到 platform_only，不能静默回退宿主执行。

## 2. 当前实现与复用位置

- `internal/model/diagnosis.go`：任务、run、runtime、组件配置；当前已有 `ComponentFileAccess`，包括 legacy/custom 和 include/exclude。
- `internal/diagnosis/file_access.go`：现有路径策略。以实际实现为准，测试覆盖后复用。
- `internal/diagnosis/executor.go`：现有 JSON 循环、任务上下文；必须与 sandbox_native 分流。
- `internal/diagnosis/collaboration.go`、`routing.go`、`engine.go`：调度、互证、租约及结果接受。
- `internal/manager/api_diagnosis.go`：client register/claim/tool/heartbeat/complete 等现有端点。
- `internal/manager/diagnosis_tools.go`、`diagnosis_file_tools.go`：授权、远端 Worker 路由和证据。
- `internal/diagnosisclient/client.go`：客户端领取任务、心跳和结果回传。
- `internal/diagnosisclient/executors.go`：Claude/Codex/OpenCode/command 适配与工具限制。
- `internal/diagnosisclient/sessions.go`：会话持久化与恢复。
- `internal/web/static/js/modules/multi_agent.js`、`index.html`：管理员与任务界面。
- `internal/store/store_diagnosis.go`、`docs/AGENT_CLI.md`、`docs/AGENT_TOOLS.md`：存储和文档。

当前 Claude 原生工具被关闭；OpenCode 原生工具被 deny；Codex 使用 read-only 与忽略用户配置；自定义 command 并不自动获得等价隔离。新的原生执行模式必须在完成外层沙箱后才调整这些限制，不能只删除 CLI 参数。

## 3. 整体架构与职责

```text
Manager                         本地客户端可信 supervisor
 ├─任务/租约/权限                 ├─调度与心跳
 ├─文件目录与检索  ←控制连接→     ├─任务级平台工具 broker
 ├─下载授权/清单                  ├─下载、校验、只读发布
 ├─Worker 数据读取 ←数据流→       ├─沙箱创建、暂停、终止、清理
 ├─证据核验/产物登记              └─模型连接代理
 └─互证与 SRE 汇总                          │
                                    组件任务独立沙箱
                                    ├─原生 Agent CLI
                                    ├─inputs 只读
                                    ├─workspace 可写
                                    └─outputs 可写
```

### 3.1 Manager

- 维护组件文件访问策略和任务策略快照。
- 验证运行时批准状态、任务所有者归档权限、当前有效租约和每次下载请求。
- 生成授权文件清单和下载 grant，按存储所有权从 Manager/Worker 流式读取。
- 维护下载配额、版本、撤销状态和审计记录。
- 核验原始证据与派生产物，接受最终结构化结果。
- 调度跨组件互证、动态专家及 SRE；不给组件专家自动开放其他组件日志。

### 3.2 本地 supervisor

- 是唯一持有 Manager runtime token、控制容器引擎及共享缓存的进程。
- 使用本地管理员配置的固定镜像、执行器及资源策略；Manager 任务不能传入任意宿主命令、挂载路径或镜像。
- 限制并发、下载、磁盘、运行时间；每个 run 独立计量和心跳。
- 提供绑定具体 sandbox/job/issue/run 的 broker，不能相信 Agent 传来的身份字段。
- 管理下载续传、哈希校验、原子发布与沙箱生命周期。
- 收集 CLI 的结构化事件和产物，不能把 stdout 中随意出现的 JSON 当成授权命令。

### 3.3 Agent

- 通过平台工具发现、检索和申请数据。
- 直接使用本地工具分析已下载数据，不需要每个 grep、Python 计算都经过 Manager。
- 需要新增日志时继续调用 broker，不可直接访问 Worker 或原始存储。
- 通过证据登记工具提交出处，通过产物工具提交派生分析，通过完成工具提交最终报告。

## 4. Manager 数据权限与策略

权限有效范围 = 用户归档权限 ∩ 任务组件文件范围 ∩ 运行时/下载策略 ∩ 当前有效租约。

- 组件主专家、备用和通用接管者均继承该组件范围。
- 互证子任务使用目标组件范围；动态招募不授予新文件权限。
- SRE 使用参与组件范围的并集，不能因 Kind=synthesis 直接全包放行。
- 当前有组件规则及共享证据过滤实现时，逐项验收再复用。
- evidence、黑板、协作、任务摘要及恢复上下文同样检查可见性；不得借报告原文绕过文件权限。
- 文件范围与任务配置为快照，配额及撤销为运行时限制。修改配置通常只影响新任务；紧急撤权取消 run、吊销 grant、终止沙箱。
- 已下载内容无法通过服务器配置变化自动收回；展示并审计本地清理状态，离线客户端不能声称已完成撤销。

建议新增管理员策略：execution_mode、允许运行时、允许镜像 profile、最大并发、单文件/任务下载字节、文件数、CPU/内存/进程/磁盘上限、最长运行时间、空闲等待时限、保留时间、模型出站 profile、依赖策略、允许平台工具集合。有效值取服务端策略与本地宿主策略中更严格者。所有上限非无限且可配置。

## 5. 文件发现、授权下载与版本清单

### 5.1 发现与下载分离

继续使用 list_directory/find_files/search_logs 等原子工具定位文件。Agent 可申请整文件、行窗口或时间窗口，不能默认下载整个归档。Manager 返回不透明 file_id；后续使用 ID，不接受宿主路径、Worker URL 或任意下载地址。

首版默认由 Manager 代理流式下载，避免给 Agent/客户端暴露集群 token。Worker 按固定内部接口读取指定归档及文件。直接 Worker 下载作为后续优化，需独立短期、受限授权，不复用集群凭据。

### 5.2 manifest 契约

每个 materialization 至少包含：

```json
{
  "schema_version": 1,
  "materialization_id": "mat-...",
  "job_id": "job-...",
  "issue_id": "issue-...",
  "policy_revision": 12,
  "archive_id": "archive-...",
  "file_id": "file-...",
  "source_relative_path": "node-a/ceph/osd.2.log",
  "source_version": "immutable-version-id",
  "source_sha256": "optional-if-full-source-hash-known",
  "content_sha256": "hash-of-exported-bytes",
  "content_size": 123456,
  "selection": {"kind": "line_window", "start_line": 1000, "end_line": 1200},
  "local_relative_path": "inputs/mat-.../content.log",
  "line_map_id": "map-...",
  "complete": false,
  "encoding": "utf-8"
}
```

这是协议示例，不是真实数据。字段名称可结合现有模型调整，但语义不可省略。

- 完整文件按原始字节传输，压缩日志先按平台统一规则导出可寻址文本，明确原文件与导出内容的关系。
- 连续行窗口保存原行起点；时间过滤通常产生不连续行，必须保存逐段映射，不能用一个起点假装连续。
- 保留空行、换行和编码规则；明确末尾换行及多字节字符处理，与平台证据读取一致。
- source_version 不能仅依赖大小和 mtime 保证不可变；首次导出生成不可变快照/版本并持久化，或使用现有已验证的不可变存储版本。
- 大文件哈希和导出异步完成，返回 pending，不在 store 事务中进行大文件 I/O。
- 变更期间返回 source_changed/409，不混合两个版本；无完整源哈希时保留未知，不能把片段哈希当完整文件哈希。
- 本地 supervisor 验证 manifest 来源与内容哈希，.part 校验完成后原子发布为只读文件。Agent 提供的 manifest 不是权威清单。

### 5.3 下载生命周期

请求 → 授权/配额预留 → preparing → ready → downloading → verified → mounted；失败有明确 failed/cancelled/expired 状态。

- 每次请求带幂等键，重复请求不重复预留配额。
- grant 绑定 runtime、job、issue、run/lease generation、file version 和导出范围；短期有效，不写入命令行或日志 URL。
- Range 续传仅用于同一 ready materialization，以强版本/ETag 校验；不支持时明确完整重试。
- 区分逻辑授权数据字节、实际传输字节及重试开销，分别限额，避免重复续传绕过带宽预算。
- 撤权或过期阻止新请求；长流周期检查取消。先预留再结算，避免并发超额。

## 6. 客户端任务目录与沙箱

### 6.1 存储结构

```text
client-state/                 # 仅 supervisor 可访问
  credentials/
  cache/                     # 不直接挂载给 Agent
  jobs/<job-key>/<issue-key>/
    manifest/
    inputs/                  # supervisor 写入，沙箱只读
    workspace/               # Agent 可写
    outputs/                 # Agent 可写
    session/                 # 专属 CLI 会话，可恢复
    lifecycle.json
```

目录 key 由 supervisor 根据服务器身份与任务 ID 生成，拒绝路径注入。不同 run 记录 lease generation；issue 续跑允许受控复用状态，不允许旧 run 与新 run 并发写同一目录。

### 6.2 首版沙箱后端

以 Linux OCI 容器作为首版可验证后端，支持已安装、受支持的 Docker/Podman 中至少一种，并报告实际版本与能力。Windows/macOS 可通过受支持 Linux 容器环境运行；缺少环境时 sandbox_native 标为不可用。不得把 Windows Job Object、进程工作目录或 WSL 目录视为等价文件隔离。

- 非 root，禁止 privileged、host PID/IPC/network、docker.sock 和宿主根目录挂载。
- 只读 root filesystem；仅 inputs、workspace、outputs、session 及限定 tmp 可用。
- inputs 以只读 bind mount 发布；禁用挂载传播，Agent 无法写入或替换权威数据。
- 降低 capabilities，启用 no-new-privileges、运行时支持的 seccomp/LSM 和资源限额。
- 限制 CPU、内存、进程数、磁盘空间、执行时长与输出；实现无法保证的限额要报告，不能假装已生效。
- 使用固定 digest 的管理员批准镜像，预装 CLI、Python、Node 和常用分析库；禁止任务指定任意镜像。
- 首版禁用运行时任意联网安装依赖，缺库返回明确需求；后续通过审核后的镜像或包代理提供。
- 容器引擎 API 仅 supervisor 可用，远程任务不得执行任意引擎参数。

inputs 新增文件时由 supervisor 发布，不需授予 Agent 写权限。客户端在镜像、文件系统及网络限制自检通过后才宣告 available。

## 7. 原生 Agent 运行与工具桥接

### 7.1 执行协议改变

sandbox_native 不再调用“每步 JSON → CLI 退出 → 平台工具 → 再次启动”的 20 步循环作为主要执行方式。原生 CLI 可在一次会话内反复使用文件编辑、终端和计算工具，平台仅限制总资源与平台调用预算。

新增可测试的执行抽象，例如 SandboxRuntime（Prepare/Start/Stop/Inspect/Cleanup）和 NativeExecutor（Probe/Start/Resume/Events）。具体接口由仓库风格决定。

- 平台工具通过任务级 MCP bridge 或等价受控工具代理接入。
- bridge 的外部凭据只在 supervisor；沙箱只得到本任务短期 capability，且 capability 不授予文件范围以外访问。
- broker 根据连接身份绑定任务，不接受模型声称的 job/run/runtime。
- 在沙箱内提供 `diagctl` 作为 MCP 不支持时的等价桥接入口，仍经相同授权路径；不要直接把 Manager token 放进环境变量。
- broker 仅支持明确工具，不提供任意 URL 代理、任意路径写入或宿主 shell。
- CLI 原生 MCP/工具支持必须以实际版本探测和集成测试确认。不能仅删除 --tools/permission 参数后宣称支持。

### 7.2 沙箱内平台工具

| 工具 | 职责 |
| --- | --- |
| 已有发现/检索工具 | 在授权归档范围定位数据 |
| `request_log_materialization` | 申请完整文件/片段，返回 materialization ID 与状态 |
| `get_materialization_status` | 查看下载进度和校验结果 |
| `list_local_inputs` | 返回已就绪的本任务输入文件、版本及行映射 |
| `register_local_evidence` | 提交来源范围，平台核验后返回真实 evidence ID |
| `submit_analysis_artifact` | 提交派生结果的清单与文件，由 supervisor 读取上传 |
| 已有互证/黑板工具 | 受原有权限和调度约束 |
| `submit_diagnosis_result` | 提交最终结构化结果并由 Manager 校验 |

日志数据可从平台查询返回，也可在校验后落地；不要要求模型把大文件正文再次复制到 stdout。平台工具预算与本地脚本预算分开。

### 7.3 CLI 适配

- Claude、Codex、OpenCode 分别建立 sandbox_native 专用 profile，与旧模式参数分离。
- 允许沙箱内文件/终端工具；不直接继承宿主全部插件、MCP、skills 和配置。
- 原生子 agent 如支持，必须继承同一沙箱及同等或更窄权限，并计入资源预算；跨组件派工走 Manager。
- 未通过版本与能力自检的适配器标为 unsupported；禁止用 unrestricted command 旁路。
- generic command 只能由本地管理员绑定到已批准镜像中的可执行文件及参数模板，不能由 Manager prompt 注入命令行。
- 首批至少完成一个真实 CLI 端到端集成；其余适配器逐个验收后开放，不能用假 CLI 测试声称三个都可用。

## 8. 模型联网与凭据

原生 Agent 需要模型连接，但任意联网会让数据绕过边界。采用以下明确策略：

1. 默认通过 supervisor 管理的模型代理访问管理员批准的 provider/model；沙箱不得持有平台 runtime token、Worker cluster token 或宿主登录目录。
2. 沙箱使用独立网络，仅访问本任务 broker 和模型代理；代理限制目标、路由、方法、请求体上限与连接预算，拒绝任意 CONNECT、重定向、SSRF 和云元数据地址。
3. provider 密钥保留在可信代理；向 Agent 提供短期任务凭据。环境变量过滤不能替代凭据隔离。
4. 若某 CLI 的订阅/OAuth 登录方式无法通过代理工作，必须明确报告该能力未支持。可设计显式管理员启用的“专属诊断账号”profile：仅注入诊断专用凭据，限制模型端点，接受该凭据可能被沙箱内脚本读取的风险。不能把个人主账号凭据挂入沙箱后仍声称凭据不可读。
5. 宿主登录信息、浏览器 profile、SSH agent、Git 凭据均不共享。
6. 本地模型可作为一个经过批准的模型端点；“无外网”模式必须有可达的批准模型，否则不可执行。

不要在正文、日志、错误和下载地址中打印凭据。所有非本机控制和下载连接要求 TLS；开发明文模式必须显式配置且仅用于可丢弃环境。

## 9. 证据与派生产物

### 9.1 原始证据验证

Agent 提交 materialization_id、局部行范围及可选摘录。Manager 从服务端清单解析到原文件版本和行范围，重新读取并核对，生成/复用平台 evidence ID。Supervisor 的文件哈希校验有助于传输完整性，但不能代替平台证据校验。

- Agent 自己填写的路径、哈希、行号和内容不是可信事实。
- 修改 workspace 中复制的日志不能冒充 inputs 原始证据。
- 原版本不存在或验证失败时返回 evidence_unverifiable，不接受为已验证事实。
- 原始文件存在不代表诊断结论成立；最终因果与反证评审继续执行。

### 9.2 派生分析产物

记录 artifact_id、类型、内容 hash、输入 materialization/evidence IDs、脚本 hash/可复现脚本、参数、镜像 digest、时间、随机种子（适用时）及执行状态。

客户端回传的执行记录本身不是受远程证明的事实，标为 client_reported；必要时在受控环境复算后标为 reproduced。图表和统计是派生分析，不伪造原始日志行号。

上传采用 prepare → upload → finalize，配额先预留。Supervisor 安全读取 outputs 下普通文件，拒绝符号链接、硬链接旁路、设备文件和路径逃逸，防止检查与读取之间的竞态。服务端限制格式/体积，HTML 等主动内容不可直接执行展示；SVG/HTML 等按安全策略处理。

## 10. API 与模型建议

沿用 `/api/diagnosis/client/` 前缀，新增协议版本，保留旧端点兼容。以下为建议命名，落地前与现有路由统一：

| 方法/端点 | 输入与输出 |
| --- | --- |
| POST register | 上报 protocol_versions、execution_modes、sandbox_backends、自检结果、executor 版本、资源容量 |
| POST claim | 返回 task、execution_mode、policy_snapshot、lease_generation、平台工具能力 |
| POST materializations | job/run + file_id + selection + idempotency_key；返回 pending/ready manifest |
| GET materializations/{id} | 同一 runtime 下查询状态，重新校验任务可见性 |
| GET materializations/{id}/content | 单独流式下载，支持受约束 Range，不使用现有 2 MiB JSON helper |
| POST evidence/register-local | materialization ID + 局部行范围；返回已验证 evidence IDs |
| POST artifacts/prepare | 预留大小/类型/来源，返回上传 ID |
| PUT artifacts/{id}/content | 流式上传 |
| POST artifacts/{id}/finalize | 校验大小/hash/来源，登记派生产物 |
| POST heartbeat | 原有字段 + sandbox 状态、资源/下载进度、lease_generation |
| POST complete/fail | 兼容现有结果，新增执行模式、产物引用、状态与用量 |

所有对象 ID 均做服务端归属校验，知道 ID 不代表有权限。幂等键限 job/run/operation 范围，参数不同的同键重放返回冲突。

建议新增模型：ExecutionPolicy、SandboxCapability、MaterializationManifest/Grant、LocalEvidenceRequest、AnalysisArtifact、SandboxLifecycle。grant 不持久化明文 secret；持久化必要状态、hash、过期与撤销信息。

统一机器可读错误：scope_denied、lease_expired、runtime_revoked、source_changed、quota_exceeded、sandbox_unavailable、unsupported_executor、dependency_unavailable、checksum_mismatch、evidence_unverifiable。附 retryable 与可恢复提示，不包含敏感路径。

## 11. 生命周期、并发与续跑

状态：claimed → preparing → downloading（可与运行并行）→ running → waiting_verification / submitting → completed；旁路为 partial、failed、cancelled、expired、cleanup_pending、cleaned。与现有 issue/run 状态做明确映射，不用工具执行结束代表任务完成。

- supervisor 独立心跳，Agent 长时间执行脚本也不阻塞续租。
- claim lease generation 作为 fencing token；旧 run 的下载授权、证据登记和最终提交均拒绝。
- Agent 可主动提出互证；broker 通知 supervisor 保存检查点并停止/暂停计算，释放执行资源。保留受配额管理的输入和会话，等待回复后恢复。
- 等待任务不计入活动计算槽，但占用磁盘配额；避免双方互证占满所有计算槽。
- 网络断开后只允许在本地有效租约剩余时间内继续，使用可信 supervisor 的单调时钟截止时间；过期终止，不能无限离线运行。
- supervisor 崩溃后重新启动，先枚举受自身标签管理的容器并与 Manager 核对，停掉孤儿/失效 run，再恢复合法任务。不得操作其他服务容器。
- 续跑恢复前检查权限快照、输入版本、执行器 profile 和 lease；原生会话只能在同一授权范围复用，任务换宿主不得夹带个人 profile。
- 取消/超时要结束整个沙箱及子进程，不仅 kill CLI 父进程。保留已经验证的部分证据并明确标记状态。
- 运行时容量应由服务端和客户端同时执行；当前若限制每 runtime 一个 run，需显式扩展 slot 模型和原子 claim，而不是只加本地 goroutine。

## 12. 缓存与清理

- 默认每个 issue 独立数据目录；共享内容寻址缓存仅 supervisor 访问，不直接挂载整个 cache。
- 缓存命中仍重新验证当前任务授权，按 source version/content hash 复用；用只读挂载或安全复制发布到本任务。
- 不向 Agent 暴露其他任务缓存是否存在；Agent 写操作不能污染共享缓存。
- 限制总磁盘与单任务磁盘，活动数据有引用计数；清理不删除正在使用的输入。
- 完成后按管理员保留策略删除日志、会话与临时数据，必要审计和已上传产物独立保留。
- 删除只是逻辑清理，不保证 SSD 物理擦除。高敏数据使用加密存储与密钥生命周期，不宣称 rm 等于不可恢复。
- 清理失败、客户端离线和 orphan 状态在 Manager 可见，不能提前标记 cleaned。

## 13. 界面与运维体验

### Manager 管理页

- 组件文件规则沿用现有入口，并展示“允许本地下载”及下载配额。
- 专家配置选择 platform_only/sandbox_native、运行时及允许的 sandbox profile。
- 执行环境显示 CLI 版本、容器后端、自检结果、资源容量、模型连接支持情况和拒绝原因。
- 任务页显示下载文件与范围、字节量、版本、沙箱状态、资源用量、脚本/产物、证据核验状态及清理结果。
- 明确原始证据、客户端派生结果、平台复算结果和未验证结论的区别。
- 提供取消任务和撤销运行时功能，提示“客户端离线时无法确认本地副本已清理”。

### 本地客户端

- 新增 doctor/preflight 命令，检测容器引擎、镜像、资源限制、网络、模型适配和工具桥接。
- 提供任务状态、占用、缓存、清理失败和执行器错误查询；避免输出日志正文与凭据。
- 镜像由本地管理员预置/显式拉取，缺失时给出部署说明，不运行远程脚本自动安装。

## 14. 分批实施与验收

### 批次 1：协议、授权导出与证据核验

实现 execution mode 能力协商、manifest、受限下载、版本/哈希/行映射、配额和 local evidence 登记。保持原生工具未放开。用模拟 Worker 和客户端验证完整流。

### 批次 2：supervisor 与真实沙箱

实现本地目录、下载原子发布、OCI 生命周期、资源限制、broker、模型通道和 doctor；用恶意脚本验证跨目录、宿主文件和网络隔离。测试完成前不开放 sandbox_native。

### 批次 3：至少一个原生 CLI 端到端

真实 Agent 通过 bridge 下载文件、写 Python、运行分析、补查日志、登记证据和提交报告。CLI 版本、模型配置和输出证据留档。其余 CLI 按相同标准逐个开放，不以模拟器代替真实适配验收。

### 批次 4：并发、互证、恢复、界面与其余适配器

多个同机 agent、SRE 汇总、等待让出槽、租约过期、重启恢复、清理和 UI 完整实现；测试旧客户端兼容，完成文档和性能对比。

### 必测矩阵

| 场景 | 通过标准 |
| --- | --- |
| 同机 A/B 任务 | A 无法读取 B 的 input/workspace/session，绝对路径与脚本也不能绕过 |
| 原始日志入口 | 未授权文件即使知道 ID 也不能下载；不能直接访问 Worker |
| 文件完整性 | 截断、错误 hash、原版本变更均不能被标记 ready |
| 部分导出 | 时间过滤含空行/多行事件时，引用仍精确对应原文件 |
| 本地计算 | Agent 自主编辑脚本、运行统计/绘图并迭代，而非仅调用预设统计函数 |
| 证据伪造 | 修改本地副本、虚构行号或摘录被 Manager 拒绝 |
| 网络/凭据 | 任意外网、宿主服务、云元数据和未批准模型端点不可达；runtime/cluster token 不在沙箱 |
| 多进程/资源 | fork/内存/磁盘/超时受限，取消后子进程不残留 |
| 互证与续跑 | 等待释放计算槽，恢复不跨权限混入数据 |
| 租约与撤销 | 旧 run 被 fencing，失联过期终止；离线清理状态准确 |
| 缓存 | 命中不能绕过授权，Agent 不能污染缓存或读取其他任务缓存 |
| 模式兼容 | 老客户端继续 platform_only；沙箱不可用不得静默宿主运行 |
| UI | 配置、失败恢复、进度、下载范围、证据状态与清理提示正确 |

## 15. 验证命令、评估与交付

先运行相关单元/集成测试，再完成：

```bash
go test ./internal/diagnosis ./internal/diagnosisclient
go test ./internal/manager -run TestDiagnosis -count=1
go test ./...
node tools/js_linter/check_js.js --strict
go build -o bin/dist-log-analyzer ./cmd/analyzer
```

真实沙箱集成测试明确标记，CI 无容器环境时报告 skipped 原因；不能仅通过 mock 测试声称隔离已验收。跨平台构建检查与原生执行验收分别记录。不得对真实集群运行破坏性端到端测试。

在固定故障样本上对比 platform_only 与 sandbox_native：根因判断、无证据断言、下载字节、峰值磁盘/内存、模型 token、首个有效证据耗时、完整任务耗时、复算成功率。包含大日志、稀疏命中、时钟偏移、缺日志、恶意日志提示注入和多个并发任务。报告硬件、模型/CLI版本、样本规模和计时范围，不编造能力提升比例。

每批交付应包含：行为变化、修改文件、协议及兼容变化、通过/失败/未运行检查及原因、截图/真实集成证据、限制与剩余风险、提交 SHA 与 push 结果。最终提供需求对照表，明确哪些执行器与平台完成了真实验证。

验收底线：不仅能下载文件，而且 Agent 确实能在隔离环境中自主编写运行脚本；不仅能运行脚本，而且权限、证据来源和取消回收仍然成立。
