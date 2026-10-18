# 时序图表引擎 512MiB 极限性能与资源基准测试报告 (Phase 1 修正基线)

## 1. 测试环境与基准配置

- **CPU**: Intel(R) Core(TM) i7-14700KF @ 28 vCPUs (GOMAXPROCS=28)
- **物理内存**: 30 GiB RAM (空闲 3.4 GiB, 可用 19 GiB, Swap 8 GiB)
- **操作系统与环境**: Linux x86_64, Go go1.26.0 linux/amd64
- **临时存储**: /tmp (tmpfs 16 GiB, 可用 15 GiB)
- **缓存隔离**: 每个看护子进程分配独立专属 `TMPDIR` 临时沙箱，进程内采用 `sync.Map.Range/Delete` 安全重置，杜绝干扰宿主应用全局缓存。
- **SLO 判定门禁**: 后端总耗时 (`ColdParse + JSONEncoding`) <= 1000.0ms，内存安全预算: 2048MB (RSS)，单引擎执行死限: 30s。
- **数据集规格**: 物理字节 >= 512MiB (536,870,912 字节)，内置早/中/晚确定性哨兵 (Sentinels) 与动态后半程目标 (Late Target)。

---

## 2. 十大原生引擎 512MiB 真实基准测试度量表

执行命令：`go run ./tools/chart_perf --size-mib 512 --mem-budget-mb 2048 --timeout-sec 30 --report /tmp/chart-perf-baseline.json`

| 引擎 ID | 最终状态 | 数据大小 | 后端总耗时 | 冷解析(ms) | JSON(ms) | 磁盘缓存 | 内存缓存 | 峰值 RSS | 系列/点位 | 突变数 | 极值保真 | 归因与详情 |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| **iostat** | **TIMEOUT** | 512.0 MB | - | - | - | - | - | 2045.6 MB | 0/0 | 0 | ❌ | 超过 30s 死限终止 (364万行多盘全展开中位数计算) |
| **sar_dev** | **TIMEOUT** | 512.0 MB | - | - | - | - | - | 1324.2 MB | 0/0 | 0 | ❌ | 超过 30s 死限终止 (462万行正则与字符串重度开销) |
| **vmstat** | **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2227.9 MB | 0/0 | 0 | ❌ | RSS 2227.9MB 超出 Supervisor 2048MB 安全预算击杀 |
| **mpstat** | **FAIL_SLO** | 512.0 MB | 17947.7ms | 17944.2ms | 3.5ms | 0.7ms | 0.01ms | 1931.9 MB | 10/1502 | 0 | ✔ | 热力图降采样成功保留哨兵与31核，但 17.9s 严重超标 |
| **meminfo** | **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2048.4 MB | 0/0 | 0 | ❌ | RSS 2048.4MB 超出 Supervisor 2048MB 安全预算击杀 |
| **buddyinfo**| **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2084.2 MB | 0/0 | 0 | ❌ | RSS 2084.2MB 超出 Supervisor 2048MB 安全预算击杀 |
| **ipcs** | **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2054.0 MB | 0/0 | 0 | ❌ | RSS 2054.0MB 超出 Supervisor 2048MB 安全预算击杀 |
| **interrupts**| **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2075.9 MB | 0/0 | 0 | ❌ | RSS 2075.9MB 超出 Supervisor 2048MB 安全预算击杀 |
| **perf** | **SafetyBudgetExceeded** | 512.0 MB | - | - | - | - | - | 2062.0 MB | 0/0 | 0 | ❌ | RSS 2062.0MB 超出 Supervisor 2048MB 安全预算击杀 |
| **pump** | **INVALID** | 512.0 MB | 209.6ms | 206.8ms | 2.7ms | 0.8ms | 0.00ms | 56.1 MB | 54/1500 | 26 | ❌ | 54系列二次降采样丢失中间哨兵 (`OSD_write_lat` max 250.0) |

> **基准结论**：
> - **通过数**: **0 / 10**，未达标/失败: **10 / 10**。
> - 修正测试框架纠正了此前伪 PASS 漏洞：
>   1. `native:pump` 虽具有优秀的流式解析速度 (209.6ms) 与轻量内存 (56.1MB)，但因其架构在流式分桶后又执行了多系列全局 `downsampleMinMax`，跨系列挑选 Top 2 摆幅，导致局部关键极值点 `OSD_write_lat` 丢失，被 Manifest 哨兵校验如实判为 **INVALID**。
>   2. 其余 9 引擎中，6 个引擎因全量原始切片进内存导致内存爆炸触发 `SafetyBudgetExceeded` (vmstat, meminfo, buddyinfo, ipcs, interrupts, perf)；2 个引擎计算超时触发 `TIMEOUT` (iostat, sar_dev)；1 个引擎耗时 17.9s 超出 1.0s SLO 判定为 `FAIL_SLO` (mpstat，未触发内存终结)。
>   3. 严格区分主动看护终止 (`SafetyBudgetExceeded`)、超时终止 (`TIMEOUT`) 与 SLO 门禁超标 (`FAIL_SLO`)。

---

## 3. 已明确的测量差距与局限性 (Measured Gaps)

1. **后端全链路 vs 浏览器端渲染开销**:
   - 本工具已覆盖：`流式解析 + 极值降采样 + 磁盘Gob缓存落盘 + 响应报文 JSON 序列化`，记为 `BackendTotalDurationMs`。
   - 待测量差距 (Pending Browser Gaps)：前端 Chrome / Webview 的网络传输耗时、JSON 反序列化耗时、自定义 Canvas DOM 节点创建与 GPU 重绘帧率尚未纳入自动化度量，标记为 `pending_browser_metric`。
2. **进程看护开销分离**:
   - 子进程启动、Go 运行时加载、pprof 初始化与内存采样开销独立度量为 `ProcessOverheadMs` (通常约 7~20ms)，不计入后端解析核心 SLO。

---

## 4. Phase 2 优化设计指导原则 (Design Principles)

1. **单遍扫描在线突变识别 (Streaming Online Anomaly Detection)**:
   - **严禁仅在降采样后才执行异常突变检测**，否则将丢失瞬态尖峰与原始统计边界；
   - 必须在单遍流式扫描过程中，结合在线 Welford 均值方差或局部滑动窗口实时捕获极值与突变，将突变点作为高保真锚点锁定在时间分桶中，保留极值边界与在线异常溯源（Provenance）。
2. **多系列独立极值分桶下推**:
   - 彻底废除“先全量进内存再统一降采样”机制；各指标系列就地流式更新时间分桶 envelope，彻底消除多系列跨组合并导致的极值挤压失真。
3. **保留 1.0 秒硬性门禁**:
   - 维持 `<=` 1000.0ms 判定标准，无豁免放宽。

---

## 5. 第一批次 (Batch 1) 真实优化与压测验收结果

基于严格字面校验门禁 (`tools/chart_perf/manifest.go`)、全量负向测试 (`harness_test.go`)、流式有界前缀树与多核流式分块并行解析 (`perf native`)、三向切分中位数 (`fast_token.go`) 与 7 大维度独立极值/时间/行号保真追踪 (`pump native`) 完成第一批次实施：

| 引擎规格 | 真实数据大小 | 状态 | 后端总耗时 | 冷解析(ms) | JSON(ms) | 磁盘缓存 | 峰值 RSS | 极值哨兵保真 | 归因说明 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| **pump (512MiB)** | 512.0 MB | **PASS** | **234.8ms** | 231.9ms | 2.9ms | 0.9ms | 123.0 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，7 维度独立极值流式追踪与行号保真 |
| **pump (1024MiB)** | 1024.0 MB | **PASS** | **415.6ms** | 412.7ms | 2.9ms | 0.8ms | 147.0 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，1GB 原生流式极值追踪无抖动 |
| **perf folded (512MiB)** | 512.0 MB | **PASS** | **126.1ms** | 125.9ms | 0.1ms | 0.1ms | 19.2 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，多核流式并行解析与 Trie 零失真合并 |
| **perf folded (1024MiB)** | 1024.0 MB | **PASS** | **213.7ms** | 213.6ms | 0.1ms | 0.1ms | 19.6 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，1GB 数据 213ms 快速响应 |
| **perf script (512MiB)** | 512.0 MB | **PASS** | **353.9ms** | 353.8ms | 0.1ms | 0.1ms | 41.0 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，样本头对齐多核并行与零分配解析 |
| **perf script (1024MiB)** | 1024.0 MB | **PASS** | **639.9ms** | 639.8ms | 0.1ms | 0.1ms | 35.4 MB | **通过注入哨兵验证 (✔)** | 达成 <= 1.0s SLO，1GB 复杂脚本文本 640ms 极速达成 |

> **待第二批次 (Batch 2) 优化引擎**: `iostat`, `sar_dev`, `vmstat`, `mpstat`, `meminfo`, `buddyinfo`, `ipcs`, `interrupts`。

## 6. Codex 第一批独立验收

工具与 Worker 全量测试通过（`go test ./tools/chart_perf ./internal/worker -count=1 -timeout=180s`）；perf、pump、选择算法、降采样与内存缓存的专项竞态检查通过。`git diff --check` 通过。

Codex 重新构建 `/tmp/chart-perf-codex`，逐项串行运行 `--enforce`，每个场景使用新生成的真实有效数据及独立缓存，结果如下。文件生成不计入计时；底层存储为 tmpfs，属于冷应用缓存，不能据此宣称物理磁盘冷读或浏览器端已达标。

| 输入 | 512 MiB 后端总耗时 | 1024 MiB 后端总耗时 | 校验 |
| :--- | ---: | ---: | :--- |
| perf folded | 158.0 ms | 268.5 ms | PASS |
| perf script | 388.5 ms | 704.2 ms | PASS |
| pump | 246.3 ms | 416.2 ms | PASS |

命令模板：`/tmp/chart-perf-codex --engine ENGINE --perf-variant VARIANT --size-mib SIZE --enforce --report /tmp/chart-perf-codex-ENGINE-VARIANT-SIZE.json`。所有场景校验原始样本总数、输出边界、清单中的三个标记与后出现的目标。

本批验收仅覆盖基准工具及 perf/pump 的后端性能修复。剩余八个引擎和浏览器端完整渲染仍待完成；不承诺任意硬件或任意大文件均在一秒内处理完成。

