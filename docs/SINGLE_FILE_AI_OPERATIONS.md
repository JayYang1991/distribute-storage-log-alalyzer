# 单日志文件 AI 深度分析运维与容量保护指南 (Single File AI Operations)

> **当前阶段说明 (Phase 3a + Phase 3b + Phase 3c)**:
> 本文档记录单日志文件 AI 深度分析的完整运维架构：**Phase 3a（容量准入保护、有界统计与 Worker 本地结构化扫描）**、**Phase 3b（可复用执行 Seam、持久化后台作业 `/api/reports/ai-single-file/runs`、单用户活跃去重/幂等、有界 SSE 重放/重连/取消/停机恢复与 Web 前端授权迁移）** 以及 **Phase 3c（低基数 Prometheus 可观测性指标、离线黄金评测基准套件与故障注入保障）**。
> 当前已实现后台作业生命周期、容量与配额保护、运行指标和离线防退化评估。重启时未完成任务标记为中断；这些验证不代表生产负载或真实模型质量已通过验收。

---

## 归档权限与全局模型继承

单文件 AI 分析与日志浏览使用相同的归档读取规则：活跃普通用户具有 `archive:view` 时，可以分析其他成员上传的日志包。归档的 `username` / `user_id` 是上传者信息，不表示私有访问范围。AI 接口仍会拒绝无读取权限、被禁用的用户及不存在的归档；分享链接访客不能发起 AI 分析。

普通用户未配置个人模型时，使用管理员配置的全局模型，无需复制模型配置或密钥。归档权限校验发生在模型调用之前；若浏览、检索正常但 AI 返回“缺少目标归档访问权限或归档不存在”，旧版本可能错误地把上传者信息当作读取限制，需升级 Manager。

归档共享读取不共享用户的 AI 会话和后台任务。任务查询、事件订阅、取消仍按任务发起人隔离（管理员可管理任务）；追问历史、清空历史及报告导出使用当前用户的会话。执行和事件订阅过程中继续复核归档读取权限。

## 1. 架构与容量保护概览

在单日志文件 AI 分析中，为了防止用户同时提交大尺寸、高频日志请求拖垮 Manager 内存与 CPU，系统引入了多层硬性配额与准入控制：

```
                    +------------------------------------+
                    |  HTTP 请求 (/ai-stream-file)       |
                    +-----------------+------------------+
                                      |
                                      v
                +---------------------------------------------+
                | SingleFileAdmissionController (容量准入控制) |
                |  - 全局最大活跃推演: 3                       |
                |  - 单用户最大活跃槽位: 1                     |
                |  - FIFO 排队等待上限: 16 (超限 -> HTTP 429)  |
                |  - 原子握手与取消/超时零泄漏 (No Slot Leak)  |
                +---------------------+-----------------------+
                                      | 获得租约 (AdmissionLease)
                                      v
                +---------------------------------------------+
                | 数据源判定与安全路径检测                     |
                +---------------------+-----------------------+
                                      |
                     +----------------+----------------+
                     | 远程 Worker 节点                | 本地节点
                     v                                 v
        +----------------------------+   +----------------------------+
        | 发起 /scan-file RPC        |   | 本地直接分块扫描           |
        | - 严格 Cluster Token 鉴权  |   | - CPU 约束 min(4, NCPU)    |
        | - 绝不传递大模型密钥       |   | - 4KB 单行截断/1000 簇上限 |
        +--------------+-------------+   +----------------------------+
                       |
             +---------+---------+
             | 状态码与响应头    |
             v                   v
      [200 OK]              [404 Not Found] (仅当缺少 X-Worker-Scan-Supported 时降级)
         |                         |
         v                         v
+-----------------------+  +---------------------------------+
| 直接接收结构化扫描数据 |  | 回退至流式下载 (TempBytesTracker)|
| 免除任何临时文件与    |  | - 严格限制临时目录总用量 (2GiB) |
| 全量 GET 下载         |  | - 动态/分块/增长流有界控制      |
+-----------+-----------+  +----------------+----------------+
            |                               |
            +---------------+---------------+
                            |
                            v
+-------------------------------------------------------------+
| 流式推演与上下文构建                                         |
| - 结合知识库误报白名单过滤                                   |
| - 每次 SSE 写入具备 15 秒刷新写超时 (SetWriteDeadline)       |
| - 远程 Agent 模式标记 partial 并注入 CoverageWarning        |
+-------------------------------------------------------------+
```

---

## 2. 系统配置项与默认配额 (Configuration & Defaults)

在 `config.json` 中，可通过 `single_file_ai` 字段配置相关容量与超时限制。系统在启动或加载时具备**零值安全归一化**（Zero-normalization），零值 Server 构造或旧版配置文件将自动填充为安全默认值：

| 配置键名 | 类型 | 默认值 | 作用说明 | 超限表现 / 返回 |
| :--- | :--- | :--- | :--- | :--- |
| `max_active_analyses_global` | `int` | `3` | Manager 全局允许同时进行的活跃推演总数 | 超过进入排队；排队满返回 HTTP 429 |
| `max_active_analyses_per_user`| `int` | `1` | 每个独立用户（按用户名划分）允许占用的活跃槽位 | 超过进入排队 |
| `max_pending_queue` | `int` | `16` | 全局等待排队的最大任务容量 | 队列满立即拒绝，HTTP 429 (含 Retry-After) |
| `queue_timeout_sec` | `int` | `15` | 排队等待空闲槽位的最大超时时间 (秒) | 超时自动出队并原子释放，返回 HTTP 429 |
| `analysis_timeout_sec` | `int` | `600` | 单次分析全生命周期硬超时 (秒)，在 Acquire 之前启动 | context 截止，推演终止 |
| `max_scan_cpu` | `int` | `min(4, GOMAXPROCS)` | 结构化扫描单任务流水线允许的最大并发工作协程数 | 自动限制，保障系统核心业务不被饿死 |
| `max_input_bytes` | `int64` | `1073741824` (1 GiB) | 单日志文件最大允许扫描的原始体积 | 超限立即拒绝，返回 HTTP 413 |
| `max_manager_temp_bytes`| `int64`| `2147483648` (2 GiB) | Manager 节点在降级下载时允许占用的临时存储池上限 | 实时动态累加拦截，返回 HTTP 413 |
| `max_result_bytes` | `int64` | `10485760` (10 MiB) | 单次分析生成的推演结果与结构化事件数据上限 | 结果截断与提示，Worker 侧超限返回 413 |
| `completed_job_ttl_sec` | `int` | `86400` (24 小时) | 完成记录/缓存的保留周期 | 后台自动清理 |
| `max_retained_jobs` | `int` | `1000` | 最多保留的历史任务总记录数 | 淘汰旧记录 |

---

## 3. 核心准入控制与生命周期管理

### 3.1 准入控制模型 (SingleFileAdmissionController)
- **严格排队与槽位分配**：当全局并发达到 3 或该用户已有 1 个正在执行的推演时，后续请求以 FIFO（先进先出）方式进入等待队列。
- **原子握手与取消/超时零泄漏 (Zero Slot Leak)**：
  - 调度器在 `mu.Lock()` 保护下赋予等待者租约并关闭 channel；
  - 若客户端在排队阶段触发 Context 取消或 15 秒超时，系统在锁内检查是否已在竞态瞬间被赋予租约。若已赋予，立即原地原子归还配额并调度下一位等待者；若未赋予则安全移出队列。杜绝任何计数器与槽位永久泄漏。
- **预先取消即时拦截**：若请求传入已被取消的 Context，直接返回 `context.Canceled`，不消耗槽位也不入队。
- **释放幂等性 (Once-only Release)**：通过 `sync.Once` 封装 `AdmissionLease.Release()`，确保无论是主动完成、客户端中断还是中途报错，租约槽位均精确释放一次。
- **架构决策：去重推迟至 Phase 3b**：为了避免在同步连接中维护脆弱的跨请求流共享与取消级联，跨请求去重明确推迟至 Phase 3b 后台作业中，由独立 Job Runner 统一管理作业状态与多客户端订阅。

### 3.2 动态临时存储跟踪器 (TempBytesTracker)
- 降级下载远程日志时，系统通过 `TempBytesTracker` 实时统计网络写入字节。
- 天然兼容未知长度（Unknown Content-Length）、分块传输编码（Chunked Transfer-Encoding）或持续追加的文件流，一旦累加写入量超过 2GiB 硬限制，立即终止网络传输并删除未完成的临时文件，返回类型化 `ErrTempExhausted` 并映射为 HTTP 413。

---

## 4. Worker 本地结构化扫描 RPC 规范与安全边界

### 4.1 RPC 接口定义与硬性限制
- **接口路径**: `POST /api/worker/storage/scan-file`
- **鉴权要求**: HTTP Header 必须包含 `X-Cluster-Token`，值必须与集群协商一致。
- **并发与超时控制**: Worker 端具备独立的任务并发上限判定（`activeTask >= MaxActiveGlobal` 时返回 HTTP 429）与独立执行超时 context（默认 600s）。
- **请求体与参数收敛**:
  - 请求体硬上限 10MB（超出返回 HTTP 413）；
  - `MaxEvents` 收敛至最多 300；`MaxScanCPU` 收敛至 `min(4, GOMAXPROCS)`；
  - 严格校验 `ExpectedVersion` 与 `ExpectedSize`，扫描前与扫描后双重对比。若日志在扫描期间被截断、轮转或修改，立即返回 HTTP 409 Conflict。
- **响应大小限制**: Worker 序列化响应体后先检测体积，超出 `MaxResultSizeBytes`（10MB）返回 HTTP 413，绝不向网络写入超限报文。
- **凭证安全约束**:
  - Manager 向 Worker 发送的 `WorkerScanFileRequest` 中，**严禁携带任何大模型 API Key、Token 或 BaseURL**。
  - Worker 仅作为结构化日志特征提取引擎，负责运行 Drain 聚类与误报过滤，不承担任何 LLM 推理。
- **明确响应头标识**: 无论成功与否，只要接口接管即注入 `X-Worker-Scan-Supported: true` 与 `X-File-Version`。

### 4.2 严格降级策略矩阵 (Safe Compatibility Fallback)

当 Manager 向远程 Worker 请求扫描时，遵循以下确定性处理原则，**严禁任何静默降级**：

| Worker 返回状态 / 场景 | Manager 处理行为 | 原因与安全性说明 |
| :--- | :--- | :--- |
| **`200 OK` 且合法 JSON** | **免下载**：直接使用返回的结构化 `Stats` 与 `Events` | 最佳性能模式，零网络文件拷贝，不占用 Manager 磁盘 |
| **`404 Not Found` 且无 `X-Worker-Scan-Supported`** | **安全降级回退**：退回至传统有界下载模式 | 仅此一种情况判定为老版本 Worker 未实现接口，执行安全降级 |
| **`404 Not Found` 但有 `X-Worker-Scan-Supported`** | **直接返回 HTTP 404**，绝不降级回退 | Worker 已支持扫描，表明文件本身不存在，杜绝无限回退下载 |
| **网络中断 / 连接失败** | **直接返回 HTTP 502 Bad Gateway**，绝不降级 | 节点通信故障，重试下载同样不可达 |
| **返回损坏 / 截断 JSON** | **直接返回 HTTP 502 Bad Gateway**，绝不降级 | 响应数据损坏，严禁静默转为全量 GET |
| **`401 Unauthorized`** | **直接返回 HTTP 401**，绝不降级 | 集群通信凭证无效或未授权 |
| **`403 Forbidden`** | **直接返回 HTTP 403**，绝不降级 | 存在越权或目录穿越风险 |
| **`409 Conflict`** | **直接返回 HTTP 409**，绝不降级 | 日志文件在扫描前/后发生轮转变异或版本不一致 |
| **`413 Payload Too Large`** | **直接返回 HTTP 413**，绝不降级 | 文件超出输入上限或响应超限 |
| **`429 Too Many Requests`** | **直接返回 HTTP 429**，绝不降级 | Worker 节点并发已满 |
| **`500 Internal Error`** | **直接返回 HTTP 500**，绝不降级 | Worker 本地逻辑报错，如实暴露错误 |

---

## 5. 内存与统计有界保障

1. **Bottom-k Priority Sampling 蓄水池采样 (ParamAccumulator)**:
   - 彻底废除基于伪模运算的置换算法，采用 **Bottom-k Priority Sampling（A-Res 算法）**。
   - 每个被观测指标基于 64 位哈希赋予独立均匀随机优先级，蓄水池容量严格限制为 256，优先保留优先级最小的 256 项。
   - **多分块合并与近似分位数**：跨分块合并时，在多池并集中取优先级最小的 256 项。由于各分块基于局部 clusterKey 独立派生 PRNG 种子，多分块合并与单分块相比，**`Count`、`Sum`、`Min`、`Max` 与 `SpikeCount` 保持绝对精确等价**；而 P95 分位数计算基于蓄水池有限抽样，属于统计置信区间内的等价近似估计（在预期统计容差内波动，不保证浮点数值的逐位相同）。
   - **精确统计与近似标志**：精确维护 `Count`、`Min`、`Max`、`Avg`、`Sum` 与 `SpikeCount`（$\ge 1000$ms）。当样本总数大于 256 时，显式输出 `IsP95Approx: true`，并在 AI 提示词与前端标注 `P95(近似估计)`。
2. **Drain 前缀树索引内存彻底淘汰与样本截断修正**:
   - 默认聚类上限为 1000（`SetMaxClusters(1000)`）。
   - **树索引同步重构**：淘汰低频低危簇时，调用 `rebuildTreeLocked()` 在锁内彻底重建前缀树 `root`，前缀树驻留聚类指针数 `TreeClusterCount()` 严格保持 $\le 1000$，根除树节点悬挂指针导致的内存泄漏与已淘汰模式误命中。
   - **截断偏移修正**：单行样本超过 4096 字节截断时，不仅截断文本，同时将 `SampleEndByte` 严格修正为 `startByte + 4096`，标记 `IsSampleTruncated = true`，防止省略后缀被误作为真实有效行引用。
   - **淘汰簇参数彻底丢弃**：跨分块 ID 重映射 `RemapAndMerge` 时，凡不在有效全局映射表中的局部簇坚决丢弃，绝不剥离前缀死灰复燃，累加器总数上限设为 1500。
3. **远程 Agent 跨节点推演约束**:
   - 远程 Worker 模式下，Manager 本地严禁使用巧合路径伪造归档解压目录。
   - 若检测到归档存储于远端 Worker 节点，跨节点多跳工具下钻自动跳过，显式将分析状态标记为 `status = "partial"`，并添加警告说明缺少全集群归档本地挂载，绝不伪造已完成跨节点日志探索。

---

## 6. 后台作业生命周期管理与 Web UI 迁移 (Phase 3b)

### 6.1 统一执行 Seam (Single File Analysis Execution Seam)
- **底层执行与上层协议解耦**：无论是同步 HTTP 流 (`/api/reports/ai-stream-file`) 还是异步后台作业 (`SingleFileRunManager`)，底层均通过 `executeSingleFileAnalysisSeam(...)` 驱动。
- **全链路回调抽象**：通过 `SingleFileExecutionCallbacks` 抽象出 `OnStart`、`OnStageChange`、`OnStats`、`OnEvents`、`OnLLMToken`、`OnAgentTrace`、`OnPeerEvidence`、`OnWarning` 回调。
- **资源确定性回收**：统一由 Seam 内部的 deferred cleanup 保障在任何常规或异常退出（包括 context 提前取消）下确定性释放临时降级文件。
- **显式执行完成信号 (`executionDone`)**：每个后台作业维护专用 `executionDone` 通道，在执行逻辑的最终 `defer` 中释放租约并 `close(executionDone)`。优雅停机 (`Shutdown`) 有界等待该信号，超时报告非协作 Worker，绝不强行提前释放活跃工作租约。

### 6.2 后台作业 API 规范 (`/api/reports/ai-single-file/runs`)
- **创建或去重任务**: `POST /api/reports/ai-single-file/runs`
  - **前置准入预留 (Owned AdmissionReservation)**：在任何网络探测与存储事务前原子预留即时槽位或排队槽位，杜绝突发并发穿透；若入参校验失败或数据库落盘异常，立即幂等释放预留；并发调用 `Wait` 幂等返回同一租约句柄；
  - **总生命周期 Deadline 提前启动**：`jobCtx` 超时在任务创建入口即刻启动并贯穿探测、准入等待、DB持久化与推演全流程；
  - **分离稳定幂等指纹与动态源去重**：`IdemFingerprint` 仅由请求参数决定，未知数据源同一 `Idempotency-Key` 重试安全复用原任务，参数变更报 409 Conflict；源已知时使用 `CapturedIdentity` 参与活跃去重；
  - **捕获推演身份执行前强校验 (Captured Identity Enforcement)**：创建时捕获完整推演环境与数据源指纹（不含敏感密钥）；任务从排队唤醒后、在发起扫描与大模型调用前复测数据源与生效配置；若排队期间日志被追加、模型/配置/规则被修改，直接安全拒绝执行并置为 Failed（Conflict: 环境或源数据变更），绝不盲目调用上游大模型；
  - **入参独立强校验**：`start_time` 与 `end_time` 独立校验格式与先后顺序，非法入参直接返回 HTTP 400，不占预留与存储。
- **查询任务列表与详情**: `GET /api/reports/ai-single-file/runs` 与 `GET /api/reports/ai-single-file/runs/:id`
  - 严格的用户数据隔离：普通用户仅能查询归属自己的推演任务；
  - 统一 TTL 评估：基于 `CompletedAt`（若为零回退 `CreatedAt`）客观判定过期淘汰，杜绝运行中任务误删；
  - 深度拷贝防篡改：`Snapshot()` 对所有嵌套结果、指标、诊断建议、证据链执行深度克隆，切断调用方并发读写别名竞态。
- **订阅 SSE 事件流**: `GET /api/reports/ai-single-file/runs/:id/events`
  - 仅支持 `Authorization: Bearer <token>` 请求头鉴权，彻底移除 URL 中的明文 token 查询参数；
  - 单向 SSE 帧结构：`id: <monotonic_seq>\nevent: <name>\ndata: <json>\n\n`；
  - 客户端携带 `Last-Event-ID: <id>` 请求头支持重连断点续传；若断开时间过长超出内存滑动窗口，服务端主动下发 `event: reset` 快照以确保客户端状态同步；
  - **并发订阅硬上限与 429**：单个任务最多支持 32 个并发订阅者，超过直接返回 HTTP 429，绝不开启静默死流；
  - **超大事件显式引用与权威恢复 (snapshot_reference)**：内存驻留事件池严格限制为最多 500 条或 2MB；单条事件载荷超过 512KB 时下发显式 `snapshot_reference` 事件（携带 `run_id`, `current_cursor`, `status`），前端收到后携带 Auth 头主动拉取服务端权威完整快照恢复报告正文与真实终态（completed/partial/cancelled/failed），绝不下发丢弃诊断字段的伪 `done` 帧；
  - 为防止慢客户端拖垮服务端，订阅者 channel（缓冲 64）发生满载积压时直接丢弃连接。
- **主动取消推演**: `POST /api/reports/ai-single-file/runs/:id/cancel`
  - 用户或管理员可主动终止排队中或执行中的任务；
  - 终态与产物完整性：取消时完整保留执行器已产生的实际 Usage、已完成的诊断正文、Agent 思考追踪与对端证据，终态事件与 `done` 仅发布一次。

### 6.3 持久化存储与停机恢复
- **BoltDB 独立 Bucket**: 持久化存储在 `bucketSingleAIRuns` (`single_ai_runs`)。
- **真实内存预算与配额记账声明**：
  - 系统对终态任务对象的内存驻留采用**序列化快照有效载荷预算 (Serialized Payload Budget)** 进行计量（包含 Result 完整报告正文、Events、Stats、Usage 及留存事件字节）。该预算为软上限，Go 运行时实际堆占用（GC 开销、对象头等）会有常数级倍数波动，此为正常现象；
  - 内存与存储配额动态联动（`MaxCompletedJobs`, `CompletedJobTTLSec`），每次淘汰循环准确递减剩余数量与字节计数，绝不因静态切片长度导致全删；执行协程未退出前（`executionDone` 未关闭）受生命周期保护绝不被淘汰。
- **持久化错误可见性**：所有落盘路径均显式校验错误并记录日志与 `CoverageWarnings`，杜绝静默吞错。
- **服务停机保护 (`Shutdown`)**: 服务平滑停机时在锁外执行终态转换与持久化，避免广域互斥锁内执行磁盘 I/O；停机中断状态客观分类为 `interrupted` 而非 `cancelled`。
- **服务启动恢复 (`RecoverInterruptedSingleFileRuns`)**: 服务冷启动时，扫描数据库将遗留的非终态（`queued`, `running`）任务客观标记为 `interrupted`，绝不造成死锁悬挂。
- **自动 TTL 淘汰 (`PruneExpiredSingleFileRuns`)**: 统一使用 `CompletedAt` 计算超期。

### 6.4 Web 前端迁移与会话恢复
- **无 URL Token 安全凭证**: 前端发起作业创建与 SSE 订阅均使用 `Authorization: Bearer <token>` 请求头，从不拼接在 URL 中。
- **SessionStorage 状态保持与恢复**:
  - 本地会话按当前用户隔离存储 key：`single_file_ai_run_${currentUser.username}_${archiveID}_${filePath}`；
  - 打开弹窗时自动检测并恢复进行中或已完成的任务，无需重新发起或丢失结果；退出登录时统一清理本地暂存。
- **窗口关闭与取消解耦**: 关闭分析弹窗仅断开前端 SSE 流，**绝不主动调用后台取消接口**，作业继续在后台安全运行；仅当用户在弹窗中显式点击“停止推演”时才调用 `POST /cancel`。
- **前端重复帧抑制与原子游标同步**：前端维护 `maxSeenEventID`，对重复推送或重连重播的 chunk 帧进行有效抑制；收到 `reset` 帧时原子对齐最新快照并清理落后旧 buffer；终态 `done` 到达时立即触发 flush 渲染全部残余增量。
- **snapshot_reference 回源拉取与终态闭环**：前端解析到 `snapshot_reference` 帧时，异步请求 `/api/reports/ai-single-file/runs/:id`，应用权威快照，在终态时终止长连接。
- **批量渲染防抖**: 针对大模型 token 密集吐字与事件流，引入 ~100ms 批量渲染节流（RAF/Timer），保障浏览器页面流畅不卡顿。

---

## 7. 生产可观测性指标与 Prometheus 监控 (Phase 3c)

系统通过标准受权 `/metrics` 端点（遵循 Prometheus Text 0.0.4 规范）导出低基数运行指标，杜绝高基数维度注入，支持毫秒级时序监控与精准容量预警。

### 7.1 指标全景矩阵 (Metrics Catalog)

所有单文件 AI 指标统一以 `dist_log_single_file_` 为命名空间：

| 指标全名 | 类型 | 标签 (低基数集合) | 业务与运维含义 |
| :--- | :--- | :--- | :--- |
| `dist_log_single_file_admission_requests_total` | Counter | `status`: `accepted` \| `rejected` | 准入控制器的总决策次数，rejected 激增表明系统过载 |
| `dist_log_single_file_admission_active_slots` | Gauge | 无 | 当前全局正在执行的推演槽位实时占用数 ($\le 3$) |
| `dist_log_single_file_admission_reserved_slots` | Gauge | 无 | 当前已被预留但尚未消费转正的槽位数 |
| `dist_log_single_file_admission_pending_queue` | Gauge | 无 | 当前正在 FIFO 队列中排队等待的任务数量 |
| `dist_log_single_file_api_requests_total` | Counter | `action`: `create_new` \| `create_reused` \| `get` \| `events` \| `cancel` | 单文件 API 各操作访问频次，清晰反映作业创建去重复用率 |
| `dist_log_single_file_runs_terminal_total` | Counter | `status`: `completed` \| `partial` \| `failed` \| `cancelled` \| `interrupted` | 后台作业终态累计数（严格单次执行仅统计一次） |
| `dist_log_single_file_stage_duration_seconds` | Histogram | `stage`: `queuewait` \| `transfer` \| `scan` \| `first_token` \| `total` | 各流水线阶段耗时直方图（桶涵盖 5ms 至 600s，保证单调且包含 `+Inf`） |
| `dist_log_single_file_cache_lookups_total` | Counter | `tier`: `inference_l1` \| `inference_l2` \| `scan_l1`<br>`status`: `hit` \| `miss` | 多级缓存（内存 L1、持久化 L2、扫描制品 L1）查询分布与命中率 |
| `dist_log_single_file_input_bytes_total` | Counter | `kind`: `scanned` \| `transfer` | 输入体量度量：`scanned` 表示经由本地或 Worker 本地初筛扫描过的原始日志文件大小；`transfer` 严格表示线缆实际网络传输字节数（Worker 扫描 RPC 返回的轻量 JSON 响应体体积，或老版本降级全量下载时的日志体积） |
| `dist_log_single_file_temp_bytes` | Gauge | 无 | 当前 Manager 节点追踪到的临时解压与下载存储字节数 |
| `dist_log_single_file_tokens_total` | Counter | `kind`: `actual` \| `estimated` | 大模型 Token 开销累计值（命中推演缓存时不重复计费；支持真实 API 返回与估算兜底） |
| `dist_log_single_file_continuations_total` | Counter | 无 | 多轮追问、长文本续写与 Agent 跨文件探测迭代总轮数（由模型 length continuation 与 ReAct 每轮真实续写精准累加） |

> [!NOTE]
> **网络传输量 vs 日志扫描量**:
> 在远程 Worker 架构下，`scanned` 反映 Worker 端读取磁盘的真实日志体量（例如 500MB），而 `transfer` 仅反映 Manager 与 Worker 之间网络 RPC 往返传输的线缆数据量（通常仅为几十 KB 的结构化 JSON）。两者语义严格分离，杜绝混淆。

> [!IMPORTANT]
> **低基数硬性原则与结构化运维日志安全脱敏**：
> 严禁将 `run_id`、`archive_id`、`file_path`、`prompt`、`error_message` 等任意高基数或动态字符串注入 Prometheus 标签。如需追溯特定作业执行明细，请查阅结构化服务日志 `[SingleFileRun]`。
> 运维日志 `[SingleFileRun]` 彻底剔除了自由格式的 `StatusMessage` 或动态错误文本，仅输出固定的安全枚举 `error_class`（如 `none`, `cancelled`, `interrupted`, `rate_limit_429`, `service_unavailable_503`, `auth_401`, `forbidden_403`, `not_found_404`, `conflict_409`, `payload_too_large_413`, `timeout`, `queue_rejection`, `context_window_exceeded`, `internal_error`），杜绝任何上游凭据、鉴权 Token、敏感日志片段或提示词被结构化日志泄露。
>
> **阶段与吞吐指标确定性语义**：
> - `first_token` 阶段耗时仅在外部 Provider 底层 SSE 解析器接收到首个真实 upstream token 或 reasoning 片段时由 native observer 原生触发；缓存命中或 Agent 本地 fallback 回退路径严禁记录首字样本（样本数增量严格为 0）。
> - `scan` 阶段耗时通过 defer 确保在成功、失败与任务取消时均如实记录；失败或取消时不虚构 `scanned` 输入字节（字节增量为 0）；Worker 远程扫描时记录扫描源文件体积（不宣称为底层磁盘物理 I/O）；缓存复用时新扫描耗时与新增 `scanned` 字节严格为 0。

### 7.2 生产环境建议告警规则 (Prometheus Alert Rules)

以下阈值仅作为初始配置建议，应结合本环境基线调整，不代表已测得的 SLO。

```yaml
groups:
  - name: dist_log_single_file_ai_alerts
    rules:
      - alert: SingleFileAIHighAdmissionRejectionRate
        expr: rate(dist_log_single_file_admission_requests_total{status="rejected"}[5m]) > 0.5
        for: 2m
        labels:
          severity: warning
        annotations:
          summary: "单文件 AI 推演排队溢出率偏高"
          description: "最近 5 分钟内准入控制器拒绝速率 > 0.5/s，排队队列持续打满 (HTTP 429)，建议扩容 max_active_analyses_global 或检查异常突发调用。"

      - alert: SingleFileAILongQueueWait
        expr: histogram_quantile(0.95, rate(dist_log_single_file_stage_duration_seconds_bucket{stage="queuewait"}[5m])) > 10
        for: 3m
        labels:
          severity: warning
        annotations:
          summary: "单文件 AI 排队等待时间过长 (P95 > 10s)"
          description: "任务排队等待槽位耗时严重恶化，接近 15s 强制超时阈值。"

      - alert: SingleFileAIFailureSpike
        expr: sum(rate(dist_log_single_file_runs_terminal_total{status="failed"}[5m])) / clamp_min(sum(rate(dist_log_single_file_runs_terminal_total[5m])), 0.1) > 0.2
        for: 2m
        labels:
          severity: critical
        annotations:
          summary: "单文件 AI 推演失败率激增 (> 20%)"
          description: "后台推演失败比例超过 20%，可能遭遇模型上游 429/503、凭据过期或底层存储只读故障。"

      - alert: SingleFileAITempDiskUsageHigh
        expr: dist_log_single_file_temp_bytes > 1610612736 # 1.5 GiB
        for: 1m
        labels:
          severity: warning
        annotations:
          summary: "Manager 临时下载存储池接近 2GiB 硬配额上限"
          description: "降级传输正在消耗大量磁盘空间，请核对 Worker 扫描 RPC 是否发生网络异常导致全量回退。"
```

---

## 8. 离线黄金评测基准与回归套件 (Phase 3c Golden Evals)

为了防止在迭代演化过程中发生特征初筛漏报、样本截断漂移或行号出处校验退化，系统引入了**离线确定性黄金评测套件**。

### 8.1 评测基准覆盖场景 (Golden Test Cases)

测试数据位于 `testdata/evals/single_file/`，包含 8 大标准典型故障模式：

1. **`case_01_disk_io` (慢盘写入延迟)**: 验证底层 I/O 延迟突增与超时日志精准保留，物理跨度覆盖率 100%。
2. **`case_02_quorum_network` (多数派心跳丢失)**: 验证网络分区连环超时与重新选主错误链完整捕获。
3. **`case_03_benign_noise` (高频良性探针与洗盘)**: 验证白名单消噪机制彻底滤除无害高频日志，正向保留零污染。
4. **`case_04_sparse_evidence` (稀疏致命异常)**: 验证海量正常日志中单行稀疏致命故障（Fatal panic）检出率 100%。
5. **`case_05_same_basename_nodes` (跨节点同名路径防漂移)**: 跨节点多文件同名时，严格拒绝仅以 basename 模糊引用，强制规范路径或唯一节点定位。
6. **`case_06_late_fatal_after_capacity` (容量预警晚期 OOM)**: 验证早期容量预警不冲刷晚期致命终结事件，端到端跨度精准锁定。
7. **`case_07_preincident_info` (前序 INFO 关键诱因溯源)**: 验证前序配置变更与池删除等低级别诱因事件被准确提取作为根因证据。
8. **`case_08_tail_sampling` (尾部采样关键退出错误)**: 验证长日志尾部截断区间内，进程崩溃终结日志被 100% 完整截获。

### 8.2 评测工具运行指引

项目提供了开箱即用的评测命令行工具：

```bash
# 1. 默认离线模式运行全量评测 (无网络、无外部模型依赖，毫秒级快速回归)
go run ./tools/single_file_ai_eval -cases=testdata/evals/single_file/cases.json

# 2. 静默模式输出标准 JSON 报告至文件 (可供 CI/CD 流水线解析)
go run ./tools/single_file_ai_eval -cases=testdata/evals/single_file/cases.json -quiet -out=eval_report.json

# 3. 在线外部模型评测说明
# 当前评测套件聚焦于 100% 确定性与物理防退化的离线基准；--live 标志当前显式未实现 (直接返回 NOTIMPLEMENTED 错误退出，严禁发生任何外部真实网络模型调用)
go run ./tools/single_file_ai_eval -cases=testdata/evals/single_file/cases.json -live  # 将返回错误退出
```

### 8.3 自动化集成测试与防退化

离线黄金评测基准已被深度整合至常规 Go 测试套件：
- `internal/ai/single_file_eval_test.go`: 每次执行 `go test ./...` 自动运行全量 8 大黄金用例，对特征召回率、跨度物理覆盖度与负向引证拦截进行全维度断言。
- `internal/manager/api_ai_metrics_and_faults_test.go`: 覆盖 Prometheus 格式合法性、单调性校验、429/503 限流失败恢复、客户端 EOF 丢失 terminal 权威恢复、Cancel 执行前后配额归零释放、BoltDB 故障降级及模型停机时就绪探针（`/readyz`）健康存活测试。

---

## 9. 真实性与测试套件基线说明 (Testing Baseline Transparency)

- **关于 RCA 语义准确性的客观界定**：
  确定性离线黄金评测严格专注于**日志特征保留召回率、时空跨度捕获与引证物理定位真实性**。本评测指标不构成对端到端通用根因诊断 (RCA) 语义推演真实性的背书；生产实际复杂根因需由领域专家多维度复核确认。
- **关于独立测试基线 (Deployer Base Cases)**：
  本次会话多次观察到既有 `internal/manager/manager_extra_test.go` 中 `TestDeployer_DetectRemoteDisksAndDeploySafety` 波动，末次全仓检查在第 1851 行失败：预期系统挂载安全拦截，实际返回 nil。尚未定位该波动的根因，不将其解释为必须依赖真实物理集群，也不为消除失败修改部署器。全仓命令遇到该失败应标为失败；本次单文件 AI 专项、指标故障注入、离线评估和相关竞态检查独立通过。
