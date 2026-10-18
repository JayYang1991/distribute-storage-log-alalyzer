# Linux 原生图表解析引擎审计与验收记录 (全 10 引擎)

> **实现执行**: Gemini CLI  
> **设计与验收责任**: Codex (负责规划、设计、独立审查与最终验收决策)  
> **图表缓存版本**: `v2.9.0-chart-parser-audit-repair-batch2`  
> **代码基线**: Batch 1 (`9d176af`) + Batch 2 (当前分支实现) + Review 修正  
> **状态**: Codex 已完成图表解析变更的独立审查与专项验收。全仓测试未通过：既有部署安全用例失败，详见下文；本次未修改部署器。

---

## 一、审计与格式支持总表

| 引擎标识 | 支持格式与特征 | 主要变更/修复内容 | 客观限制与边界约定 |
| :--- | :--- | :--- | :--- |
| `native:iostat` | sysstat `iostat` 输出 | 物理行切片、设备按 ID 时序对齐、跨午夜时钟校正 | 仅 Linux banner 日期行不足以作为样本时间戳，必须包含实际带时间的样本时间戳标记；不支持无时间戳裸 dump 的行号映射 |
| `native:mpstat` | sysstat `mpstat -P ALL` 输出 | 支持单核 `CPU0` 与非连续 CPU 核心映射、AM/PM 标准化 | 热插拔动态增减核心时未上线时刻填充 0 |
| `native:sar_dev` | sysstat `sar -n DEV` 输出 | 网络接口动态集合对齐与历史填充、长列安全切分 | 仅支持 sysstat/sar 标准英文列输出，不支持自定义列别名 |
| `native:vmstat` | 标准 `vmstat -t` 输出及带有外部时间标记的日志 | 全文件预检时间戳，依赖外部或合成时间的日志顺序解析，修复 AM/PM 与日期更新 | 对无 `-t` 但带有外部时间标记的日志按 1s 步长合成时间序列；不支持纯无时间戳数字 dump 自动推断间隔，不支持任意自定义列布局 |
| `native:meminfo` | 带时间戳扁平表格行（需表头 `timestamp MemTotal MemFree ...`） | 修复 12h/24h 转换与日历校验，`MemAvailable==0` 准确处理，切片继承中间重排表头 | 不支持原始 `/proc/meminfo` 多行 key:value 快照；必须包含表头行与对应时间戳行 |
| `native:buddyinfo` | `/proc/buddyinfo` 时序快照 | 动态扩展支持 11 阶及以上大页统计（`math.Ldexp` 防溢出），后期上线 Zone 历史补齐并对齐行号，严格非负整型校验 | 固定按 4KiB 基础页大小换算；无时间戳或非法行安全跳过 |
| `native:ipcs` | `ipcs -u`, `ipcs -m/-s/-q` 输出中的实际资源利用率指标 | 内部原始字节累加避免微小段精度提前丢失，隔离 summary 与详情行，多工切片支持 | 依赖英文关键字定位段落；无时间戳数据行直接跳过（不伪造单点）；`ipcs -l` 为系统限额而非利用率指标，不作为图表指标支持 |
| `native:interrupts` | `/proc/interrupts` 时序快照 | 支持单核 `CPU0`，保留物理 CPU ID 拓扑，严格递增基准计算差分，热插拔核心 delta 置 0，逐项协调 Grand Total | 重复/倒退时间戳跳过速率计算；首个时间点依赖前置快照作为基线 |
| `native:perf` | `perf script` 标准采样输出 (含前导空格 comm 对齐与 C++ 栈帧) 及 Brendan Gregg 折叠栈 | 严格区分采样 Header 与十六进制地址栈帧，丢弃前置孤儿杂项，首行非法权重不污染后续，折叠权重溢出报错，`PERFILE2` 转换子进程受控取消与 stderr 截断 | 二进制 `perf.data` 转换依赖宿主系统存在 `perf` CLI 工具 |
| `native:pump` | PUMP 监控打点 11 列时序日志 | 逐位公历与小数微秒严格校验（支持至 9999 年与 2101 年，拒绝无数字伪小数与非法日期），切片边界强制保留并防止跨界消费，自适应长行与前导/后置噪声探测 | 严格遵循 11 列时序格式规范 |

---

## 二、测试验证记录

| 阶段 | 验证项 | 执行命令 | 实际结果 | 备注 |
| :--- | :--- | :--- | :--- | :--- |
| **前期运行** | Batch 2 初始回归测试 | `go test -v ./internal/worker -run "TestBatch2_"` | PASS | 涵盖强制小分块多工并发 ParseStream 强一致性比对 |
| **前期运行** | Map 乱序复测 | `go test ./internal/worker -run "TestBatch2_" -count=20` | PASS | 验证 map 迭代随机化下的确定性输出 |
| **本轮修正** | Worker 模块全量测试 | `go test ./internal/worker -count=1` | PASS | Worker 模块全量单元测试与回归测试通过 |
| **本轮修正** | 修正项聚焦竞态测试 | `go test -race ./internal/worker -run "TestPerfParser_|TestPump_|TestBatch2_"` | PASS | 0 race 警告，包含对齐 comm、C++ 栈帧、首行非法权重与 pump 严格日期校验 |
| **本轮修正** | 主程序构建检查 | `go build -o bin/dist-log-analyzer ./cmd/analyzer` | PASS | 编译通过，无警告 |

---

## 三、Codex 独立验收（2026-10-18）

Codex 检查实际差异并将发现的问题交回 Gemini 修正。最终版本的独立检查如下：

| 检查 | 命令 | 结果 |
| :--- | :--- | :--- |
| Worker 全量测试 | `go test ./internal/worker -count=1 -timeout=180s` | PASS，4.211s |
| 两批回归及专项竞态 | `go test -race ./internal/worker -run 'TestRegression\|TestBatch2_\|TestGlobalTimeCalibrator\|TestPerfParser_\|TestPump_' -count=1 -timeout=180s` | PASS，10.094s |
| Manager 图表接口与规则 | `go test ./internal/manager -run 'TestChart\|TestAvailableChart\|TestInitDefaultChart\|TestDefaultChart' -count=1 -timeout=180s` | PASS，0.246s |
| 主程序构建 | `go build -o /tmp/chart-parsers-final-analyzer ./cmd/analyzer` | PASS |
| 差异空白检查 | `git diff --check` | PASS |
| 全仓测试（最后一轮兼容修正前） | `go test ./... -count=1 -timeout=180s` | FAIL：`TestDeployer_DetectRemoteDisksAndDeploySafety`，`manager_extra_test.go:1837`，期望系统盘安全拦截但得到 nil；其他包通过 |

全仓失败日志：`/tmp/chart-parsers-codex-final-full.log`。该部署安全用例此前已有失败记录，本次未改动相关实现或测试。最后一轮仅修改 perf/pump 兼容性及回归测试，随后重新运行上表专项测试与构建；未将全仓结果标记为通过。

验收结论：两批图表解析修复通过审查和专项验收，按批提交推送。全仓部署安全测试失败单独记录，不通过修改无关代码或放宽断言掩盖。
