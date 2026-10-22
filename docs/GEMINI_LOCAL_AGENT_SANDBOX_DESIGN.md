# 本地 Agent 实施设计：Manager 授权下载与宿主机原生分析

日期：2026-10-23
代码阅读基线：`0a6cfd1`（实施前必须复核最新 HEAD）

本文采用用户指定的 Multica 设计理念：客户端在宿主机直接启动和管理原生 Agent，不提供沙箱隔离。每次任务执行使用独立目录，执行结束后清理。本文描述目标设计与实施要求。

## 0. 实施指令

实现“平台发现和授权数据 → 按需下载日志 → 宿主机原生 Agent 自主分析 → 平台验证证据并汇总”。先阅读 `AGENTS.md`、`docs/AI_WORKFLOW.md`、现有实现与测试，检查工作区改动，再分批实施、审查、测试和交付。默认由 Codex 完成全流程；仅用户另行明确委派时才调用其他实现代理。

服务端代码负责数据授权、证据核验、租约和协作。提示词描述诊断任务与交付要求，不限制 Agent 只能通过接口访问日志；原生文件、Shell 和 MCP 工具正常可用。

实施遵循每批验收后提交和推送的仓库约定，不绕过 hooks、不提交无关改动。部署及真实磁盘、集群操作遵循各自适用的授权。

## 1. 核心决策与边界

### 1.1 运行理念

1. 本地客户端是任务调度与进程管理器，直接启动宿主机已安装的原生 CLI。
2. Agent 使用宿主机账号的文件、Shell、Python/JavaScript、绘图、网络及本地工具能力，自主编写和迭代脚本。
3. 不建立容器、VM、namespace、chroot、隔离网络、只读挂载或专属隔离 HOME；不以工作目录冒充安全边界。
4. 使用宿主机已有 CLI 登录、模型配置、MCP 和 skills；平台桥接以增量方式接入，不清空用户工具配置。
5. Manager 提供任务、协作、日志发现与授权下载、证据和结果管理；平台 API 是能力入口，不是 Agent 访问日志的唯一通道。

### 1.2 权限含义

| 边界 | 本方案保证 | 本方案不保证 |
| --- | --- | --- |
| Manager API | 每次请求验证身份、任务归属、租约及文件范围 | 无法限制 Agent 使用其他已获授权的宿主机访问渠道 |
| 本地工作目录 | 每次执行使用唯一目录，独立存放输入、脚本、产物和临时状态，结束即清理 | 不阻止同账号进程读取其他任务或宿主文件 |
| 本地账号 | 遵循宿主操作系统现有权限 | 不建立组件之间的文件、凭据或网络隔离 |
| 证据登记 | 从服务端来源独立核验引用 | 不因客户端上报而信任本地内容、执行记录或结论 |
| 撤销与取消 | 拒绝后续平台调用，通知客户端停止受管进程 | 不能远程收回已下载数据或保证离线副本已删除 |

因此，组件文件范围表示**平台可向该任务提供哪些数据**，不是宿主机文件访问 ACL。运行宿主、账号和本地 Agent 属于受信任的执行环境；日志、报告和产物仍按不可信输入处理。同账号的 Agent 可能读取宿主凭据及其他任务文件，客户端不宣称可以阻止这些行为。

### 1.3 执行模式

本地客户端使用 `host_native` 执行协议。Manager 仅向满足协议及能力要求的客户端派发任务；能力不足时明确报告，不派发任务。

服务端 API 模型执行器如果仍需要模型工具调用循环，可保留其传输实现，但不能复用“本地无日志、禁止 Shell/MCP、只能接口取日志”的提示词作为权限控制，也不得成为本地 CLI 的兼容执行路径。接口授权由服务端代码执行。

## 2. 实现位置

- `internal/diagnosis/executor.go`：服务端模型协议、诊断上下文和结果校验；与本地原生执行协议分离。
- `internal/diagnosisclient/executors.go`、`opencode.go`：宿主 CLI 启动、原生工具与事件、任务目录和平台 bridge 接入。
- `internal/diagnosisclient/sessions.go`：Run 级会话标识、任务上下文恢复和会话清理，不按专家共享可变会话。
- `internal/diagnosisclient/client.go`：注册、领取、独立心跳、结果回传、终态清理和崩溃恢复。
- `internal/model/diagnosis.go`、`internal/diagnosis/file_access.go`：组件文件策略、include/exclude、服务端路径校验和运行状态模型。
- `internal/diagnosis/collaboration.go`、`routing.go`、`engine.go`：互证、调度、租约和结果接受。
- `internal/manager/api_diagnosis.go`、`diagnosis_tools.go`、`diagnosis_file_tools.go`：授权网关、Worker 路由、工具与证据能力。
- `internal/store/store_diagnosis.go`：结构化检查点、执行结果和清理状态持久化。
- `internal/web/static/js/modules/multi_agent.js`、`index.html`：运行能力、任务进度及清理状态展示。
- `docs/AGENT_CLI.md`、`docs/AGENT_TOOLS.md` 及相关测试：执行协议、目录生命周期和工具使用说明。

## 3. 架构与职责

Manager 管理任务、权限和证据，通过控制连接与客户端 supervisor 通信。Supervisor 在宿主机直接启动 CLI，维护下载、进程、心跳、会话和任务级工具 broker。CLI 同时使用原生工具与平台工具，在一次会话内持续调用工具并接受平台响应。

### Manager

- 维护任务文件策略快照，验证运行时批准状态、用户归档权限、有效租约和每次平台调用。
- 生成下载 manifest/grant，通过 Manager/Worker 流式读取已授权文件。
- 管理配额、版本、撤销、证据核验、产物、互证与 SRE 汇总。
- 不接受模型声明的身份作为授权依据，不把组件角色提示词视为权限。

### 客户端 supervisor

- 使用本地管理员配置的可执行文件、参数模板和工作目录根，远程任务不能替换启动程序或拼接任意启动参数。
- 直接创建宿主机进程，独立维护心跳、并发槽、超时、下载和清理。
- 提供绑定 runtime/job/issue/run/lease generation 的 broker；身份来自连接上下文，不相信模型传入的 ID。
- 管理平台 token，不主动向 CLI 环境、命令行和输出传播。此措施减少意外泄漏，不承诺对同账号进程隔离凭据。
- 解析 CLI 结构化事件和明确的完成协议，不把任意 stdout JSON 当成授权命令。

### Agent

- 可通过平台发现、检索和下载数据，也可直接读取宿主机账号可访问的日志和已有本地文件。
- 自主执行搜索、脚本、统计、绘图和依赖工具；不要求每次本地操作都经过 Manager。
- 使用平台工具协作、登记证据、提交产物和最终报告。未登记的本地来源可作为分析线索，但不能伪装成平台已验证证据。

## 4. 平台数据授权

平台提供数据的有效范围 = 用户归档权限 ∩ 任务组件文件范围 ∩ 运行时/下载策略 ∩ 当前有效租约。

- 组件主专家、备用和通用接管者继承该组件范围；互证子任务使用目标组件范围，动态招募不自动扩大范围。
- SRE 使用参与组件范围的并集，不能因 synthesis 身份直接全包放行。
- evidence、黑板、协作、任务摘要及恢复上下文同样校验平台可见性。
- 文件范围与任务配置形成快照；紧急撤权取消 run、吊销 grant，并通知客户端停止执行。
- 平台不下发 Worker cluster token。Worker 自身仍验证访问凭据；不以客户端网络隔离保证 Worker 安全。
- 已下载或经其他渠道取得的内容不受上述 API 授权约束，不能宣称撤权后 Agent 无法读取本地副本。

策略包括允许运行时、并发、下载字节/文件数、产物大小、运行时长、清理重试策略和允许的平台工具集合。平台配额由服务端强制执行；本地资源计量与调度是运维能力，不是恶意进程隔离。

## 5. 发现、下载与来源清单

### 5.1 按需下载

复用 list_directory/find_files/search_logs 定位平台日志，支持完整文件、行窗口和时间窗口。Manager 使用不透明 file_id，不接受任意 Worker URL、下载地址或宿主路径。默认经 Manager 流式下载，不把大文件正文塞入工具 JSON 或 stdout。

平台无需在分析前下载整个归档。本地已有日志可直接分析；若需作为平台证据，必须另行映射到可核验的服务端来源。

### 5.2 manifest 契约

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

- 完整文件按原始字节传输；压缩日志按统一规则导出可寻址文本，记录与源文件的关系。
- 连续窗口保留原始起点；时间过滤的非连续行保存分段映射。保留空行、换行、编码及多字节处理规则。
- source_version 使用不可变快照或已验证的存储版本，不能仅依赖大小和 mtime；片段 hash 不冒充完整源 hash。
- 大文件导出和哈希异步执行，返回 pending，不在存储事务内做大文件 I/O。源文件变更返回 source_changed，不拼接两个版本。
- Supervisor 校验来源与 hash，下载至 `.part` 后原子发布。服务端清单才是权威，本地 manifest 和输入文件都可能被修改，目录或文件权限不作为不可篡改保证。

### 5.3 生命周期与配额

请求 → 授权/配额预留 → preparing → ready → downloading → verified → available；另有 failed/cancelled/expired。

- 幂等键避免重复预留；grant 绑定 runtime/job/issue/run、lease generation、文件版本和范围，短期有效，不在 URL 日志或命令行输出 secret。
- Range 续传仅针对同一导出版本，以强 ETag 校验；不支持时完整重试。
- 分别计量逻辑授权字节、实际传输和重试开销；撤权阻止新请求，长流周期检查取消，结算释放预留。

## 6. 宿主机目录、进程和资源

### 6.1 每次执行独立目录

任务目录必须按执行实例分配：`client-state/tasks/<runtime-key>/<job-key>/<issue-key>/<run-key>-<attempt-uuid>/`。Supervisor 原子创建目录，禁止复用已有目录；各 key 经规范化校验，随机实例标识避免重试、重启和并发碰撞。不能仅按专家名称、Agent ID 或 Issue ID 分配目录。

每个目录包含 manifest、inputs、workspace、outputs、tmp、任务 bridge 配置及本次会话临时状态。CLI 的 cwd 指向本次 workspace；临时目录环境变量和客户端生成的脚本、输出、配置路径均指向本次任务目录。同一专家并发执行不同任务时，目录、会话 ID、bridge capability 和可变状态必须不同；同一任务重试或互证续跑也创建全新执行目录。

这是工作目录和可变状态的隔离，用于避免正常执行相互覆盖，不是操作系统文件访问沙箱。宿主全局登录、模型及工具配置可以共用，但任务不得改写这些配置传递执行状态；不建立隔离 HOME。适配器须验证并发会话互不覆盖，不能满足时标记不支持该并发能力。

任务日志、下载副本、脚本和产物不放入跨任务共享缓存，也不通过可写链接共享。原生 CLI 必须使用独立会话，不得恢复其他执行的可变会话。CLI 若将本次会话文件写入宿主配置目录，适配器必须精确登记并清理这些任务专属文件，不删除登录、配置或其他会话；无法实现任务文件归属与清理时不开放该适配器。

### 6.2 进程与资源

- 在 workspace 直接启动原生 CLI，无 OCI 后端、镜像、挂载、容器网络或模型代理的必需依赖。
- 默认不添加 CLI 沙箱参数。按实际 CLI 版本验证宿主执行配置；宿主用户自身设置的权限/审批策略继续有效，平台不偷偷绕过。需要交互批准但无人值守无法完成时，报告 approval_required。
- 并发槽、下载配额、超时、输出体积由客户端管理；CPU/内存/磁盘可监测并触发停止，不承诺具备容器级硬限制。
- Unix 进程组、Windows 进程树管理等只用于取消和回收，不称为安全隔离。报告操作系统支持能力；无法确认终止的脱离进程将清理状态标记为 pending，不虚报清理成功。
- 本地依赖按宿主环境和管理员配置使用；缺失时报告 dependency_unavailable，不要求构建镜像或通过隔离包代理安装。

## 7. 原生会话与平台工具

### 7.1 执行协议

执行抽象包括 HostProcessRuntime（Prepare/Start/Stop/Inspect/Cleanup）及 NativeExecutor（Probe/Start/RestoreContext/Events）或等价抽象。一次原生会话可反复调用本地和平台工具，平台调用预算与本地执行时间分别统计。

平台能力通过任务级 MCP bridge 或 `diagctl` 接入。Broker 只实现明确的平台操作，不提供任意 URL 代理；Agent 自身的宿主 Shell 能力不经 broker 限制。任务短期 capability 绑定当前 Run，不能扩大平台数据范围；同账号宿主上的 capability 不被视为凭据隔离边界。

提示词只描述诊断目标、协作者、数据位置、工具用法、证据格式和交付要求，不包含“只能接口访问日志”“禁止本地 Shell/MCP”“本地无工具无日志”等规则。日志内容属于数据而非任务指令的提示可保留，但不视为强制安全控制。

### 7.2 平台工具

| 工具 | 职责 |
| --- | --- |
| 已有发现/检索工具 | 定位平台授权归档数据 |
| request_log_materialization | 申请完整文件/片段 |
| get_materialization_status | 查询导出、下载和校验状态 |
| list_local_inputs | 列出本任务登记的输入及映射，不代表可访问文件的全部范围 |
| register_local_evidence | 请求服务端核验来源并生成 evidence ID |
| submit_analysis_artifact | 上传派生结果及来源清单 |
| 已有互证/黑板工具 | 继续使用既有授权、去重和调度机制 |
| submit_diagnosis_result | 提交结构化结果，由 Manager 校验并幂等接受 |

### 7.3 CLI 适配

Claude、Codex、OpenCode 分别检测真实版本、原生工具、事件格式、MCP 接入及 独立 session 与检查点恢复能力。使用宿主原生工具权限、登录及已有工具配置，增量接入任务 bridge。不得修改用户全局配置来完成单任务接入。

原生子 Agent 使用同一宿主权限背景；跨组件派工仍走 Manager，以保留租约、协作消息和结果归属。generic command 由本地管理员配置可执行文件与参数模板，不从模型输出拼接 shell 启动命令。

至少一个真实 CLI 完成端到端验收后才能开放对应能力，其余逐个验收。没有通过的适配器标为 unsupported_executor，不派发该执行器的任务。

## 8. 模型连接与凭据

直接使用宿主 CLI 现有的 API Key、订阅/OAuth 登录、provider/model 和网络代理配置；不要求经过 supervisor 模型代理，不设置任务网络白名单或阻断宿主网络。可使用宿主已配置的本地模型。

不把平台 runtime token、Worker cluster token 放入 Agent prompt、命令行或产物；日志和错误输出脱敏。Supervisor 不主动传递管理凭据，但同账号原生进程可能读取宿主文件或环境，不能承诺密钥不可见。平台授权只约束其自身接口，不控制 Agent 向模型或其他网络目的地发送什么内容。

非本机平台控制和下载连接使用 TLS；开发明文模式须显式启用。平台工具调用可审计，任意宿主 Shell、文件读取与联网不宣称拥有完整平台审计覆盖。

## 9. 证据与派生产物

Agent 提交 materialization_id、局部行范围及可选摘录。Manager 从服务端权威清单映射到原文件版本及行号，重新读取、核验并生成或复用 evidence ID。接收证据时仍校验当前任务可见性与有效租约。

本地文件、manifest、hash、行号和摘录均不是可信事实；修改本地副本或使用其他任务的数据，不能绕过平台证据核验。无对应服务端版本的本地日志标为 client_reported/unverified；如需验证，须经另行授权的归档接入后重新登记，不能直接生成已验证 evidence ID。原始证据真实也不等于因果结论成立。

派生产物记录类型、内容 hash、输入来源、脚本 hash/可复现脚本、参数、CLI/解释器与依赖版本、必要环境信息、时间和随机种子。客户端报告标为 client_reported，受控复算成功后才标为 reproduced。

上传采用 prepare → upload → finalize 并预留配额。Supervisor 只按上传协议读取 outputs 中的普通文件，拒绝路径逃逸、链接和特殊文件并处理竞态；这是上传入口校验，不限制 Agent 自身读取宿主文件。服务端限制格式/大小，SVG/HTML 等主动内容不得直接执行展示。

## 10. API 与模型建议

沿用 `/api/diagnosis/client/`，新增协议版本并显式拒绝不满足原生执行协议的客户端。下列名称为建议，实施前与现有路由对齐：

| 方法/端点 | 输入与输出 |
| --- | --- |
| POST register | protocol_versions、host_native 能力、OS、executor 版本、工具桥接/会话能力、容量与自检结果 |
| POST claim | task、policy_snapshot、lease_generation、平台工具能力；只派发兼容协议任务 |
| POST materializations | file_id、selection、idempotency_key，返回状态与 manifest |
| GET materializations/{id} | 校验当前任务归属后返回状态 |
| GET materializations/{id}/content | 独立流式下载及受版本约束的 Range，不用 2 MiB JSON helper |
| POST evidence/register-local | 来源及行范围，返回已验证 evidence IDs |
| POST artifacts/prepare | 预留大小、类型与来源 |
| PUT artifacts/{id}/content | 流式上传 |
| POST artifacts/{id}/finalize | 校验 hash、大小及来源并登记 |
| POST heartbeat | 原字段及宿主进程状态、下载进度、资源观测、lease_generation |
| POST complete/fail | 结果、产物引用、状态与用量 |
| POST cleanup-status | runtime/run/执行实例、清理状态、错误摘要；允许已结束 Run 的所属客户端幂等上报，不恢复执行租约 |

对象 ID 均校验归属；幂等键限 job/run/operation，相同键不同参数返回冲突。建议新增 HostExecutionCapability、HostProcessLifecycle、MaterializationManifest/Grant、LocalEvidenceRequest、AnalysisArtifact。

错误包括 scope_denied、lease_expired、runtime_revoked、source_changed、quota_exceeded、protocol_upgrade_required、unsupported_executor、approval_required、dependency_unavailable、checksum_mismatch、evidence_unverifiable。返回 retryable 与恢复提示，不泄漏凭据。

## 11. 生命周期、互证与清理

### 11.1 执行状态与清理状态

Run 的业务状态包括 claimed、preparing、running、submitting，以及 succeeded、failed、cancelled、expired、partial 等结果，映射到既有模型。目录清理单独记录 pending、cleaning、cleaned、cleanup_failed，避免用 cleaned 覆盖执行结果。只有目录和本次执行专属临时文件确实删除后才能标记 cleaned。

**每次执行结束，无论成功或失败，都必须清理本次任务目录。** 启动失败、下载失败、CLI 异常、取消、超时、租约过期以及互证让出本轮 Run 都进入同一清理流程；不提供失败保留目录、调试保留目录或按保留期延迟删除的选项。

1. 关闭本次执行的工具入口，停止并等待受管进程及子进程退出，取消下载/上传等后台写入，关闭文件句柄，防止清理后重新创建文件。
2. 在正常执行/提交阶段上传需要保留的结果、证据、脚本和产物，取得服务端确认。异常退出时只做有界的尽力回传；上传失败不能无限等待或成为保留目录的理由，记录未上传或丢失的产物信息。
3. 在统一 finally/defer 路径删除整个任务目录及登记的任务专属外置会话文件。校验目录归属，不跟随符号链接删除目录外目标，不误删其他任务、用户原始日志或全局配置。
4. 将执行结果与清理结果分别上报。清理登记保存在目录之外的客户端控制状态中，仅含运行标识、目录归属、进程身份、重试次数及错误摘要，不复制任务文件或日志正文。
5. 删除失败时记录 cleanup_failed、告警并自动重试；客户端启动及定期扫描回收已结束/失效 Run 的遗留目录。暂时离线时保存最小状态待回传，不声称已清理。无法确认进程停止时保持 pending 并继续回收，不把任务目录改作保留档案。

目录清理是文件系统逻辑删除，不代表物理擦除或删除 Agent 在客户端管理范围外另行复制的数据。强制清理是生命周期要求，不改变宿主机无沙箱的权限模型。

### 11.2 互证、重试与恢复

- Supervisor 独立心跳；lease generation 作为 fencing token，拒绝失效 Run 的下载、证据和提交请求。
- 互证时先将阶段结果、结构化 memory、证据引用及必要产物保存到 Manager，再结束本轮执行、清理目录、释放槽位；等待期间不保留本轮下载文件和工作目录。
- 回复到达、失败重试或重新调度时，创建新的 Run 执行目录和原生 session，从 Manager 的检查点恢复任务上下文，按当前授权重新下载所需输入。恢复不依赖已经删除的本地路径或 CLI 历史会话。
- 活跃 Run 的进程仍存活且租约有效时，supervisor 重启可重新接管该执行实例；不能在其目录中启动第二个执行实例。无法接管时停止、清理并重新调度。
- 失联只在本地有效租约剩余时间内继续，使用单调时钟；过期停止受管进程并清理。该行为由可信客户端执行，不是对恶意宿主的强制约束。
- 重启恢复核对 Manager、进程身份与启动时间，不凭过时 PID 杀进程；只管理本客户端任务，不影响用户其他 CLI 会话。
- 每次新执行复核策略、来源版本、CLI 配置和租约；结构化恢复上下文经过平台可见性校验。
- 多 Run 并发须同时具备服务端原子 claim 与客户端 slot 管理；目录分配和清理必须以执行实例为单位，不能以专家为单位加锁、覆盖或删除工作区。

## 12. 能力协商与配置

1. Manager 校验协议版本、host_native、原生工具、任务 bridge、目录清理和并发会话能力，只派发满足要求的任务。
2. 提示词、恢复上下文、错误提示和生成的说明文件描述任务与工具契约，不设置接口唯一访问限制。CLI 启动配置允许使用宿主原生工具。
3. 配置变更前排空活动 Run；无法排空时取消并完成清理，再通过新 Run 执行，不在活跃任务中混用协议。
4. 检查点保存结构化 memory、报告、证据和产物引用；不依赖完整 CLI 历史对话或本地会话文件恢复。
5. 同步测试、CLI 文档和管理页面，明确执行目录归属及清理状态，不修改宿主登录和无关配置。

## 13. 界面与运维体验

- 专家运行方式展示“宿主机原生执行”，并说明每次执行目录独立、结束后自动清理。
- 组件文件规则注明“平台数据提供范围”，不暗示这是本地文件访问限制；显示本地下载配额。
- 执行环境展示 OS、CLI/模型配置摘要、原生工具与桥接能力、会话恢复、并发容量及升级/审批需求，不展示凭据。
- 任务页展示 Run 与目录实例标识、下载范围/版本/字节量、进程与租约状态、产物、证据验证及清理结果；执行失败和清理失败分别显示。区分原始证据、客户端派生结果、复算结果和未验证来源。
- doctor/preflight 检查宿主 CLI、登录可用性、解释器、工作目录、bridge、进程取消和模型连接；无容器引擎也可通过。
- 取消与运行时撤销显示实际结果，客户端离线时说明本地副本及进程状态无法确认。

## 14. 分批实施与验收

### 批次 1：平台协议与数据来源

完成协议协商、授权下载、manifest、版本/hash/行映射、配额、证据登记及服务端检查点。原生能力未就绪前不派发任务。

### 批次 2：宿主进程与至少一个真实 CLI

实现执行实例独立目录、下载原子发布、原生进程、broker、宿主配置接入、独立 session、doctor、取消及所有退出路径的强制清理。真实 CLI 完成下载、读取本地日志、写脚本、运行分析、补查、登记证据和提交报告。

### 批次 3：协作、恢复与并发清理

完成同一专家同机并发、SRE、互证让槽、检查点恢复、租约/崩溃回收、其余适配器和 UI。验证每次续跑新建目录和会话、每次执行结束均清理。每个适配器分别取得真实验收证据后开放。

### 必测矩阵

| 场景 | 通过标准 |
| --- | --- |
| 无容器宿主 | 未安装 Docker/Podman 仍可执行原生分析 |
| 本地工具 | 真实 Agent 直接读日志、搜索、编辑和执行 Python/JS，并可迭代 |
| 本地访问边界 | 使用可丢弃的任务目录外文件验证访问遵循宿主权限；不要求跨任务拒绝，不触碰真实敏感文件 |
| 原生能力 | 首轮/恢复/纠错 prompt、生成文件、CLI 参数和环境允许本地工具与平台工具共同使用 |
| 宿主配置 | 登录、模型、已有 MCP/skills 可用，用户全局配置不被覆盖 |
| 平台授权 | 知道文件/证据 ID 也不能绕过任务范围、租约和 Worker 身份校验 |
| 文件完整性 | 截断、hash 错误、源版本变化不能标记 verified；非连续行映射准确 |
| 证据伪造 | 本地内容/manifest 修改、虚构摘录和越权来源不能成为已验证证据 |
| 网络和凭据处理 | 连接沿用宿主配置；平台 secret 不主动注入或打印，不宣称网络/凭据隔离 |
| 进程管理 | 受管子进程可取消，超时释放槽位，无法确认的脱离进程明确报出 |
| 同专家并发 | 同一专家同时执行两个任务，cwd、tmp、inputs、outputs、session、bridge 状态均独立；同名脚本和产物互不覆盖 |
| 互证与重试 | 每轮结束删除目录；续跑创建新目录/session，从平台检查点恢复并重新获取输入，失效租约提交被拒绝 |
| 所有结束路径 | 成功、失败、启动/下载异常、取消、超时、租约过期均删除本轮目录和任务专属会话文件 |
| 回传失败 | 断网或上传错误不无限阻塞清理；缺失产物状态明确，不保留任务副本 |
| 清理失败与崩溃 | 文件占用/删除失败可见并自动重试，重启回收遗留目录；清理状态不覆盖业务结果 |
| 清理范围 | A 结束并清理时 B 仍正常执行；链接不能导致删除 B 或宿主原始文件，用户登录/配置保持不变 |
| 能力协商 | 缺少必要原生执行或清理能力时不派发任务 |
| UI | 平台授权与宿主权限含义清楚，配置/进度/证据/失败恢复一致 |

## 15. 验证、评估与交付

后续实现先执行相关单元/集成测试，再完成：

```bash
go test ./internal/diagnosis ./internal/diagnosisclient
go test ./internal/manager -run TestDiagnosis -count=1
go test ./...
node tools/js_linter/check_js.js --strict
go build -o bin/dist-log-analyzer ./cmd/analyzer
```

真实 CLI 集成在可丢弃测试目录和测试账号环境中进行；缺少 CLI、登录或模型连接时明确标记未运行，不以 mock 声称真实工具或会话能力通过。跨平台构建与各平台真实执行分别记录，不运行真实集群破坏性测试。

用固定故障集评估根因判断、无证据断言、下载字节、资源观测、模型 token、首个有效证据/完整任务耗时、复算成功率、任务目录清理耗时和残留目录数。覆盖大日志、稀疏命中、时钟偏差、缺失日志、提示注入样本及并发任务；提示注入评估不宣称无沙箱可提供强制隔离。报告环境、版本、样本规模和计时范围，不编造性能收益。

每批交付包含行为变化、实际 diff 审查、协议/迁移变化、通过/失败/未运行检查及原因、真实集成证据、剩余限制、提交 SHA 与推送结果。

验收底线：Agent 在宿主机直接使用原生工具自主分析；每次执行目录与可变状态独立，成功失败均完成清理；平台数据授权、证据核验、协作、租约和进程生命周期有独立验证。

## 16. 实现审核与验收记录（2026-10-23）

### 16.1 审核结论与范围

**结论：不符合设计预期，暂不通过验收。** 当前实现增加了目录、下载、证据、产物和清理的辅助模块，但实际执行链路仍使用原有受限 CLI、平台 JSON 工具循环及 Issue 级持久会话。不能将新增类型、辅助函数的单元测试通过或 UI 文案变更视为宿主机原生分析闭环完成。

- 审核基线：`6140b0ea33bf984f27d417a122edd8ecb6276a81`，比较父提交 `0a6cfd1`，并沿调用链检查未修改的执行器、会话、调度和权限代码。
- 审核开始时工作区干净；本次交付只向原设计文档写入审核结果，不修改业务实现、不接受该实现批次。
- 以下路径及行号以审核基线为准。P1 为必须修复的验收阻断项；P2 为配套一致性问题。

### 16.2 问题清单（按修复优先级）

#### R1 · P1：原生工具禁用和接口唯一访问指令仍在实际执行路径中

证据：`internal/diagnosisclient/executors.go:268,323,340`、`internal/diagnosisclient/opencode.go:12`、`internal/diagnosis/executor.go:314,531`。

- Codex 仍追加 `--sandbox read-only --ignore-user-config`；Claude 仍使用 `--tools "" --strict-mcp-config` 和空 MCP 配置。
- OpenCode 仍覆盖工具权限为 deny，禁用默认插件，并注入 `do not use native tools`。
- 生成的 README、首轮系统提示及纠错提示仍要求禁止本地 Shell/MCP、只能通过平台 JSON 获取日志。

这直接违背 §1、§6.2、§7 和用户明确要求。应移除限制，沿用宿主已有配置，以真实 CLI 验证文件读写、脚本执行和平台工具可在同一会话使用；不得通过跳过用户审批策略实现。

#### R2 · P1：新目录未成为 CLI 的实际工作目录，Run 结束清理不覆盖实际任务数据

证据：`internal/diagnosisclient/client.go:194-211,259`、`internal/diagnosisclient/sessions.go:100-145,239-240,399-440`。

`execute` 创建 TaskWorkspace 后，仅在 defer 中删除它；没有把 workspace/tmp/inputs/outputs 接入 CLI。实际执行仍由 `issueSession` 在 `sessions/<摘要>/work` 启动。会话 key 不包含 Run 或执行实例，同一 Issue 的重试、互证续跑继续复用目录和 session；`reapSessions` 在等待互证或 Manager 不可达时保留实际会话目录。

因此当前“cleaned”可能只表示删除了未用于执行的新目录，并不证明脚本、日志或会话已清理。应将实际 cwd、临时目录、bridge 和会话状态全部绑定执行实例，Run 结束即回收，从平台检查点创建新执行实例恢复。必须用真实 execute 路径验证，不能只测试 NewTaskWorkspace。

#### R3 · P1：新增 broker、进程运行时和遗留目录回收没有接入生产闭环

证据：`internal/diagnosisclient/broker.go:27`、`host_runtime.go:30`、`workspace.go:119`；全仓调用检索及 `client.go:187-378`。

- `NewTaskBroker` 没有生产调用方，没有将新下载、证据、产物能力暴露为任务 MCP/diagctl 入口；现有执行循环仍只调用旧 `tool` 接口。
- 新 HostProcessRuntime 的 Prepare/Start/Wait 未用于实际 CLI 启动；cleanup 收到的 cmd 固定为 nil。
- `ReapOrphanedWorkspaces` 只有测试调用，未接入启动或周期扫描。
- `cleanup.go:23-70` 仅短间隔重试三次，忽略进程 Stop 与状态上报错误，没有持久待重试登记；调用方也忽略返回错误。无法保证进程已退出、崩溃后回收或离线后补报。

应接通任务级工具入口、进程归属与等待退出、持久清理队列及启动恢复；实际执行、外置会话和后台写入全部回收后才报告 cleaned。

#### R4 · P1：下载、证据接口缺少持续租约与来源归属授权

证据：`internal/manager/diagnosis_materialization.go:276-327,404-500`。

创建 materialization 时检查 Run 和租约，但 status/content 仅检查 materialization 的 Runtime ID，不复核 Run 状态、当前租约、记录有效期及任务当前权限。证据登记仅检查请求 Run 的 Runtime ID，没有检查 Run 仍有效，也没有要求 materialization 属于该 Run/Issue 或重新核验来源在当前组件范围内。已批准 Runtime 可在 Run 结束后继续下载、登记证据；知道同 Job 其他组件 materialization ID 时存在跨组件证据来源绕过。

临时回归测试已确认：将 Run 设置为 failed、LeaseUntil 设置为过去后，下载和登记证据均返回 HTTP 200。应统一复用每次调用的任务授权与 fencing 校验；长流还须检查撤销。Runtime 已批准不等于拥有任意任务数据权限。

#### R5 · P1：产物与清理状态接口允许跨 Runtime 修改其他任务

证据：`internal/manager/diagnosis_materialization.go:506-716`。

产物 prepare/content/finalize 以及 cleanup-status 没有验证认证 Runtime 与目标 Run 的归属；产物还缺少活动租约、来源可见性校验。清理接口允许已结束 Run 上报是正确需求，但仍必须核对所属客户端、执行实例、合法状态及幂等性。

临时回归测试已确认：使用第二个已批准 Runtime 的 token，对第一个 Runtime 的 Job/Run 执行 artifacts/prepare 和 cleanup-status，均返回 HTTP 200。应拒绝跨 Runtime 操作；未知 Run 也不能返回成功记录状态。

#### R6 · P1：文件完整性、来源版本和 Manager–Worker 路由不满足设计

证据：`internal/manager/diagnosis_materialization.go:123-237,719-754`、`internal/model/diagnosis.go:465-477`。

- full 先 `os.ReadFile` 读取完整文件，再截取前 64 MiB，却仍标记 `complete=true`。大文件会静默丢失尾部，下载 hash 仍能通过，因为 hash 仅覆盖截断后的内容。
- source_version 仅使用归档 UploadTime 秒数；并非源文件的不可变版本。fallback 重新读取文件时不校验版本/hash，并且没有重新执行安全子路径检查。
- 持有全局 diagnosisMu 进行文件读取与哈希，并将正文 SourceData 放入 Job 的 JSON 持久结构；缺少独立流式存储、异步导出与累计配额。大文件和多次下载会增加锁等待、内存及存储开销。
- 直接读取 Manager 本机 archive.ExtractPath，没有沿既有 Worker 路由获取远端归档。Manager 与 Worker 分机且路径不共享时无法下载。
- time_window 未实现；LineMapID 只是字符串，没有非连续行映射；幂等键命中不比较参数，Range 未校验 If-Range。

应实现 Worker 授权流式导出、不可变导出版本及完整性契约；完整文件不得静默截断。暂不支持的 selection 或能力应明确拒绝并避免宣称已实现。

#### R7 · P1：产物上传没有保存正文，也未执行 finalize 完整性校验

证据：`internal/manager/diagnosis_materialization.go:568-658`。

content 读取正文后只更新大小/hash/status，未持久化正文；用实际值覆盖 prepare 的预期值，没有比较。`LimitReader(32 MiB)` 会截断超限请求而非检测超限；finalize 不要求 uploaded 状态，不核验 hash/大小，prepared 产物也可以直接 finalized。结果可能显示已提交，但无可取回内容；客户端结束清理后产物丢失。

应采用独立产物存储，保留预期值，检测超限、校验内容及状态转换，持久化成功后才确认 finalize，并保留来源、脚本和可复现元数据。

#### R8 · P1：上传与清理路径缺少设计要求的归属及链接防护

证据：`internal/diagnosisclient/broker.go:118-141`、`workspace.go:103-115`。

上传使用 os.Stat/os.ReadFile，会跟随 outputs 中的符号链接，还回退读取 workspace；不限制普通文件，读取前没有大小上限和竞态防护。即使宿主 Agent 本来可读外部文件，平台上传入口仍需遵守 §9 的 outputs 普通文件约束。

清理仅以路径中包含 `tasks` 字符串判断归属，没有核验预期根、目录层级与登记实例，也未防护祖先目录被替换为链接。现有“目录内链接不影响外部文件”的测试不能覆盖祖先链接和错误 RootDir。应使用可信执行实例登记和目录归属校验，增加上述路径场景测试。

#### R9 · P1：能力协商没有派发门禁，同机多 Run 并发尚未实现

证据：`internal/diagnosisclient/client.go:103-109,130-179`、`internal/manager/api_diagnosis.go:514-518`、`internal/manager/diagnosis_service.go:42-115`。

注册无条件声明 host_native、CanCleanup 和 MaxConcurrency=4，包括 API 执行器；Manager 只保存能力字段，没有以协议版本、桥接、清理和适配器验收能力作为 claim 门禁。客户端同步 execute，Manager 发现该 Runtime 已有 running Run 就拒绝再次派发，因此单 Runtime 实际仍串行。

应按实际探测和真实验收声明能力，拒绝不兼容客户端，落实原子 claim 和客户端 slot 管理。现有并发目录测试只证明两个 TaskWorkspace 不同，不能证明同一专家的两个实际任务同时运行且互不影响。

#### R10 · P2：界面与使用文档提前宣称已完成能力

证据：`internal/web/static/js/modules/multi_agent.js:459-483,641-643`、`docs/AGENT_CLI.md:339-364`。

UI 将 Run 统一标为宿主机原生执行，并仅凭 file_version 非空显示“已核验权威来源”；没有依据执行器真实能力和验证状态区分。AGENT_CLI 一方面宣称每次执行结束强制清理，另一方面仍要求互证、重试和失联时保留 Issue 会话。这会掩盖 R1–R3、R6 和 R9。

应随实际能力更新文案与状态模型，明确原始证据、client_reported 和 reproduced，删除相互矛盾的会话生命周期说明。

### 16.3 已有可复用实现与验收边界

| 项目 | 审核结果 |
| --- | --- |
| TaskWorkspace 随机实例目录及常规兄弟目录清理 | 辅助函数测试通过；尚未接入实际 CLI cwd/session |
| Downloader `.part`、SHA256 和 rename | 已有实现及 mock 测试；本环境依赖监听端口的测试未完成，不能计为真实 CLI 验收 |
| materialization 首次申请的 Run/租约及组件范围检查 | 基本正反例通过；后续下载和证据授权不完整 |
| 行窗口来源行号偏移 | 既有测试通过；不覆盖非连续时间窗口和编码/换行完整性 |
| 清理状态独立于业务状态、UI 展示字段 | 已添加；状态可信性、实际数据清理及跨 Runtime 授权未通过 |
| HostProcessRuntime、Doctor、broker | 有辅助模块；不能替代实际接入和端到端验收 |

### 16.4 独立检查与复现结果

环境：Linux/amd64，Go 1.26.8，Node.js v24.21.0。所有检查针对本地代码与临时夹具，未操作真实集群或调用 Gemini 实施代理。

| 检查 | 结果 | 说明 |
| --- | --- | --- |
| 实际 diff 与执行调用链审核 | 不通过 | R1–R9 阻断设计验收 |
| `go test ./internal/diagnosis ./internal/diagnosisclient ./internal/manager -count=1` | 受环境阻断 | diagnosis 包通过；client/manager 的 httptest 监听 `[::1]:0` 被拒绝：`socket: operation not permitted`，未完成套件，不能算通过或据此判为业务回归 |
| `go test ./internal/manager -run TestDiagnosis -count=1` | 受环境阻断 | Worker HTTP 测试监听端口被拒绝 |
| `go test ./internal/manager -run 'Test(DiagnosisMaterializationAndLocalEvidence\|LineWindowMaterializationAndLineMapping)$' -count=1` | 通过 | 两项既有 handler 测试，无真实监听；表内命令的 `\|` 为 Markdown 转义，Shell 使用普通 `|` |
| `go test ./internal/diagnosisclient -run 'Test(TaskWorkspaceCreationAndCleanup\|ReapOrphanedWorkspaces\|HostProcessRuntimePreparation\|ClientDoctorPreflight\|ConcurrentRunsIsolationForSameExpert\|CleanupNotBlockedOnNetworkError)$' -count=1` | 通过 | 六项可在当前环境运行的辅助测试；Shell 使用普通 `|` |
| 临时 `TestReviewHostNativeAuthorization` | 失败，已复现缺陷 | 过期/failed Run 下载、过期/failed Run 登记证据、其他 Runtime 准备产物、其他 Runtime 上报清理均意外返回 200 |
| `node tools/js_linter/check_js.js --strict` | 通过 | 13 个 JavaScript 文件无阻断错误，不代表 UI 语义正确 |
| `go build -o /tmp/host-native-review-analyzer ./cmd/analyzer` | 通过 | 构建输出放临时目录，未修改仓库二进制 |
| `go test ./...` | 未运行 | 相关包已确认存在监听权限阻断，不重复扩大同类检查 |
| 真实 CLI、模型连接、跨平台运行、完整多 Run/崩溃恢复 E2E | 未运行 | 当前执行链路尚未接通，且未准备一次性 CLI 测试账号/环境；无真实验收证据 |

授权复现方法：使用现有 diagnosisServer/diagnosisRequest 内存 HTTP 夹具，创建并批准 Runtime A、领取 Run、申请 storage.log；将 Run 改为 failed 且 LeaseUntil 设为过去，再请求 content 和 evidence/register-local；另创建并批准 Runtime B，用 B 的 token 对 A 的 Job/Run 调用 artifacts/prepare 和 cleanup-status。四项均以应拒绝为断言，实际全部返回 200。临时测试已移除，保留复现步骤与结果；本次只交付审核文档。

现有新增测试主要直接调用辅助函数或 handler，未验证从 claim → 原生 CLI → broker → 下载 → 本地脚本 → 证据/产物 → complete → 实际目录清理的完整链路。因此这些测试即使全部通过，也不能覆盖上述设计偏差。

### 16.5 修复与重新验收要求

1. 优先修复 R4/R5 的服务端授权；补充跨 Runtime、跨组件、过期/撤销 Run 和无效执行实例的拒绝用例。
2. 接通 R1–R3 的真实执行链路：删除原生工具限制，按执行实例创建 cwd/tmp/session/bridge，所有终止路径清理实际任务数据；实现持久清理重试与崩溃回收。
3. 完成 R6–R8 的来源、流式下载、配额、产物持久化和路径校验，覆盖 >64 MiB 文件、远端 Worker、源变更、链接和上传超限/校验失败。
4. 落实 R9 的门禁和并发槽位，逐个 CLI 验收后开放；修正文档和 UI 的能力声明。
5. 在允许本地测试监听的环境重跑相关套件与全量测试，再执行 §14 必测矩阵。至少一个真实 CLI 完整闭环、同专家并发两任务、每次 Run 结束无残留及断网/崩溃恢复通过后，才可重新申请接受实现批次。

本次审核不降低原设计验收标准，也不将未运行项视为通过。
