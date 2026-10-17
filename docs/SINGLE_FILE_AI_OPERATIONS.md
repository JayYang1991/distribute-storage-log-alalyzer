# 单日志文件 AI 深度分析运维与容量保护指南 (Single File AI Operations)

> **当前阶段说明 (Phase 3a)**:  
> 本文档记录已实现的 **Phase 3a: 容量准入保护、有界统计与 Worker 本地结构化扫描**。  
> ⚠️ **架构调整说明 (Codex Review)**：活跃推演跨请求去重（Active Shared-run De-duplication）与广播订阅者机制已明确移交至 **Phase 3b** 的独立后台作业生命周期（Background Job Runs）中实现。在当前批次中，移除了不安全的同步流共享代码，采用严格的每请求独立槽位准入与 FIFO 排队控制；后台任务化管理路由（`/api/reports/ai-single-file/runs`）、Web 前端作业流迁移（Phase 3b）以及 Prometheus 监控指标扩充与离线黄金评测基准（Phase 3c）将在后续批次交付。当前所有分析通过流式端点（`/api/reports/ai-stream-file`）对外提供服务，并完全接入了底层容量准入、前缀树内存有界、蓄水池采样数学无偏与 Worker 就地扫描安全保护。

---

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

## 6. 后续演进阶段计划 (Next Batches)

- **Phase 3b**:
  - 实现标准后台作业路由：`POST /api/reports/ai-single-file/runs`（创建异步任务并支持任务级去重）、`GET /api/reports/ai-single-file/runs/:id`（查询任务状态）、`GET /api/reports/ai-single-file/runs/:id/events`（断点续传 SSE 事件流）、`POST /api/reports/ai-single-file/runs/:id/cancel`（主动中止作业）。
  - Web UI 迁移至异步作业轮询与 SSE 挂载机制，支持页面刷新恢复进度与手动中止。
- **Phase 3c**:
  - 在 `/metrics` 中扩充单文件分析并发、排队时延、缓存命中率（L1/L2/Scan）、输入字节与 Token 开销的低基数 Prometheus 监控指标。
  - 引入离线黄金评测套件与自动化验证基准。
