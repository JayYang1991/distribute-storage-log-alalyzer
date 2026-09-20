# 分布式系统日志分析系统 - 自定义时序解析脚本开发指南与接口规范

本文档全面介绍**分布式系统日志分析系统**中的**自定义时序解析脚本引擎（Custom Chart Script Engine）**，详细阐述脚本输入/输出接口规范、数据协议、前后端交互架构、前端交互特性以及生产级开发规范与最佳实践。

---

## 目录
1. [功能概述与核心架构](#1-功能概述与核心架构)
2. [端到端交互原理与执行生命周期](#2-端到端交互原理与执行生命周期)
3. [脚本输入接口规范 (Input Contract)](#3-脚本输入接口规范-input-contract)
4. [脚本输出 JSON 数据协议规范 (Output Contract)](#4-脚本输出-json-数据协议规范-output-contract)
   - [4.1 通信纯净性原则](#41-通信纯净性原则)
   - [4.2 完整 JSON Schema 定义](#42-完整-json-schema-定义)
   - [4.3 协议字段规范明细表](#43-协议字段规范明细表)
   - [4.4 物理行号双层对齐规范（穿透日志关键）](#44-物理行号双层对齐规范穿透日志关键)
   - [4.5 二维矩阵热力图扩展协议 (Heatmap)](#45-二维矩阵热力图扩展协议-heatmap)
   - [4.6 框架对缺省字段的自愈兜底机制](#46-框架对缺省字段的自愈兜底机制)
5. [前端交互与可视化体验规范](#5-前端交互与可视化体验规范)
   - [5.1 指标悬浮气泡深度交互 (Tooltip Hover & Click-to-Pin)](#51-指标悬浮气泡深度交互-tooltip-hover--click-to-pin)
   - [5.2 物理行号直达与日志阅读器穿透](#52-物理行号直达与日志阅读器穿透)
   - [5.3 多核 CPU 热力图与单核折线图双向下钻](#53-多核-cpu-热力图与单核折线图双向下钻)
   - [5.4 业务维度隔离与设备筛选联动](#54-业务维度隔离与设备筛选联动)
6. [脚本开发生产级最佳实践指南 (Ten Best Practices)](#6-脚本开发生产级最佳实践指南-ten-best-practices)
7. [生产级多场景开发范例库](#7-生产级多场景开发范例库)
   - [范例一：Linux iostat 全盘多维度性能解析脚本 (Python，带设备级物理行号)](#范例一linux-iostat-全盘多维度性能解析脚本-python带设备级物理行号)
   - [范例二：Linux vmstat CPU与内存负载时序分析 (Python，带跨午夜校准)](#范例二linux-vmstat-cpu与内存负载时序分析-python带跨午夜校准)
   - [范例三：极简 Shell/Awk 零依赖解析脚本 (Bash)](#范例三极简-shellawk-零依赖解析脚本-bash)
   - [范例四：Linux mpstat 多核 CPU 热力图与单核下钻脚本 (Python)](#范例四linux-mpstat-多核-cpu-热力图与单核下钻脚本-python)
   - [范例五：超大日志 Go 原生高性能解析引擎扩展 (`NativeChartParser`)](#范例五超大日志-go-原生高性能解析引擎扩展-nativechartparser)
8. [常见问题与排错指南 (FAQ)](#8-常见问题与排错指南-faq)

---

## 1. 功能概述与核心架构

在分布式存储系统（如 Ceph、GlusterFS、NVMe-oF）与大规模 Linux 集群运维排障中，性能抖动（如磁盘 I/O 夯死、网络丢包突发、内存碎片化、内核锁争用、单核软中断倾斜）具有**高频采样、点位密集、瞬态突变**等特征。常见的系统性能日志（如 `iostat`、`vmstat`、`sar`、`mpstat`、`/proc/buddyinfo`、`/proc/meminfo`、`ipcs`、`/proc/interrupts` 等）采样快照常常达到数万至数十万行。

### 1.1 系统核心能力
1. **双轨解析架构（Dual-Track Parsing Engine）**：
   - **用户自定义脚本引擎**：支持使用 Python、Shell/Bash、Awk 或系统已安装的任意解释器编写自定义解析脚本，热插拔运行，无需重新编译系统主程序；
   - **Go 原生内置高性能微内核插件**：针对系统高频日志，内置 8 大纯 Go 多核并发解析引擎，吞吐量突破 **> 500MB/s**，并提取了标准化的多核自适应分块与时钟校准公共层。
2. **端到端加速与两级缓存体系**：
   - **指纹缓存（Fingerprint Cache）**：基于目标文件物理特征（文件路径 + 大小 + mtime + 规则ID + 时间视口 + 目标分组 + 目标实体）计算 SHA-256 指纹，二次打开响应时间 `< 1ms`；
   - **全维度切片缓存与 0ms 快速换组**：首次执行后在服务端缓存多维全量数据，前端切换不同指标分组 Tab 时无需重复拉起外部进程，由服务端内存即时切片秒开；
   - **计算下推（Push-Down）与原地剪枝**：框架通过环境变量向脚本注入局部时间视口、目标分组与聚焦实体，支持脚本在数据源头执行**行剪枝**、**提前退出**、**列投影**与**单实体下钻提取**。
3. **极值保真降采样（Peak-Preserving Downsampling）**：
   - 后端内置 Min-Max 极值保留降采样算法，将数万采样点自适应压缩至前端渲染的最佳点数（默认 1200~1500 点），**100% 完整保留瞬态尖峰与深坑波谷**。
4. **日志与指标全链路双向穿透**：
   - 支持**时间戳级**与**设备指标级**精确物理行号（`line_numbers`），图表上的任意数据点、悬停气泡中的各个设备、突变异常报警均可一键直达日志阅读器，荧光居中高亮展示原始记录。
5. **多维折线图与二维热力图双视角**：
   - 针对超多核心（如 64 核、128 核、256 核）CPU 或多实体场景，支持直接输出二维热力图矩阵与全核分位数带（Quantiles），并支持热力图单元格点击瞬间下钻至单核高精折线图。

---

## 2. 端到端交互原理与执行生命周期

从用户在浏览器点击图表到最终渲染的全链路交互时序如下：

```mermaid
sequenceDiagram
    autonumber
    actor User as 用户 / 浏览器
    participant Web as 前端 UI (Canvas 引擎)
    participant Mgr as Manager 服务 (API 网关)
    participant Store as SQLite / 元数据引擎
    participant Wkr as Worker 执行节点 (沙箱)
    participant Script as 自定义脚本子进程 (Python/Shell)

    User->>Web: 浏览解包日志文件，点击「📈 运行图表」
    Web->>Mgr: POST /api/archives/{id}/chart-execute
    Note over Web,Mgr: Payload: {file_path, script_rule_id, start_time, end_time, target_group, target, max_points}
    Mgr->>Store: 查询归档包解压路径与图表脚本规则
    Store-->>Mgr: 返回规则配置 (解释器、脚本正文、超时参数)
    Mgr->>Wkr: 派发图表执行任务 RPC / HTTP
    Wkr->>Wkr: 校验缓存指纹；若命中缓存则直接返回
    Wkr->>Wkr: 写入受控临时脚本文件 (0700 权限)
    Wkr->>Script: 注入环境变量并执行: interpreter tmp_script target_log_file
    Note over Wkr,Script: 注入 CHART_START_TIME, CHART_END_TIME, CHART_TARGET_GROUP, CHART_TARGET, CHART_MAX_POINTS
    Script->>Script: 逐行流式解析日志，维护绝对物理行号，执行原地剪枝
    Script-->>Wkr: 标准输出 (stdout) 输出单一纯净合法 JSON
    Wkr->>Wkr: 校验输出体积，反序列化 JSON；超出点数限制触发 Min-Max 极值降采样
    Wkr->>Wkr: 写入本地 Gob 二级缓存，清理临时脚本
    Wkr-->>Mgr: 返回标准化 ChartDataResponse JSON
    Mgr-->>Web: HTTP 200 OK
    Web->>Web: Canvas 渲染：折线面积渐变 / CPU 128核热力图矩阵 + 突变圆环
    Web->>User: 呈现多维交互图表 (支持悬停气泡、搜索过滤、锁定、框选缩放)
    User->>Web: 选中气泡中的特定设备或异常点，点击「📄」
    Web->>Web: 唤起日志阅读器 openViewerAndJump(archiveID, filePath, line_number)
    Web->>User: 精确滚动至日志目标行并荧光高亮显示
```

---

## 3. 脚本输入接口规范 (Input Contract)

自定义脚本执行时，Worker 节点会为其准备标准的运行环境并注入命令行参数与计算下推环境变量。

### 3.1 命令行参数 (Command-Line Arguments)
- **参数 1 (`sys.argv[1]` / `$1`)**：**待解析目标日志文件的宿主机本地绝对路径**。
- **说明**：系统在归档包上传入库时已在本地完成解压，脚本接收到的始终是**未压缩的本地文件绝对路径**，无需自行实现 tar/gz/zip 解包逻辑。
- **参数示例**：
  - Python：`log_file_path = sys.argv[1]`
  - Bash：`LOG_FILE="$1"`

### 3.2 计算下推环境变量 (Push-Down Environment Variables)
Worker 在启动脚本进程时，会自动向其注入以下上下文环境变量。编写脚本时**强烈建议读取并据此实施原地优化**：

| 环境变量名 | 类型 | 示例值 | 作用说明与脚本优化指引 |
| :--- | :--- | :--- | :--- |
| `CHART_START_TIME` | string | `2026-09-16 10:00:00` 或 `10:00:00` | **时间窗口起始点**。当前端框选局部时间段进行放大分析时传入。脚本应实施**行剪枝（Row Pruning）**：未到达该时间的行直接 `continue` 跳过文本切分与转换。 |
| `CHART_END_TIME` | string | `2026-09-16 10:30:00` 或 `10:30:00` | **时间窗口结束点**。脚本应实施**提前终止（Early Exit）**：当前行时间戳一旦超过该值，直接 `break` 结束文件扫描，避免扫描后续数十 GB 无用内容。 |
| `CHART_TARGET_GROUP`| string | `时延指标 (ms)` 或 `latency` | **用户聚焦的目标分组**。当前端切换指标分组 Tab 时传入。脚本应实施**列投影剪枝（Column Projection）**：仅提取属于该组的目标指标，跳过其余列的数值计算与哈希分配。 |
| `CHART_TARGET` | string | `cpu37` 或 `sda` | **目标监控实体/下钻对象**。当前端从热力图或设备列表中点击单核/单设备下钻时传入。脚本可直接仅提取该特定目标实体的数据系列，大幅提升下钻性能。 |
| `CHART_MAX_POINTS` | integer | `1500` | **前端最佳渲染点数建议**。对于采样极度密集（如 100Hz）的海量日志，建议脚本在内存中粗粒度分桶抽样，使输出点数稳定在此规模，极大削减序列化与传输耗时。 |

### 3.3 系统安全与资源沙箱参数
系统在运行时提供以下全局环境变量保护节点不被异常脚本拖垮：
- `CHART_SCRIPT_TIMEOUT_SEC`：单次脚本执行超时阈值，**系统默认设置为 120 秒**。超时会自动向子进程发送 `SIGKILL` 强行终止；
- `CHART_SCRIPT_MAX_OUTPUT_MB`：脚本 `stdout` 输出大小上限，**系统默认设置为 100MB**。超过该阈值会直接拦截并提示优化。

---

## 4. 脚本输出 JSON 数据协议规范 (Output Contract)

脚本必须且只能通过**标准输出 (`stdout`)** 打印一份**合法的 JSON 字典对象**。

### 4.1 通信纯净性原则
> [!CAUTION]
> **严禁向标准输出 (`stdout`) 打印任何调试信息、临时日志或警告文本！**
> 任何类似 `print("DEBUG: processing line 100")` 的非 JSON 文本都会导致 Worker 解析 JSON 失败，前端报错 `Unexpected token ... in JSON at position 0`。
> **所有调试信息请一律显式输出至标准错误 (`stderr`)**：
> - Python：`import sys; sys.stderr.write("DEBUG info\n")`
> - Bash：`echo "DEBUG info" >&2`

### 4.2 完整 JSON Schema 定义

```json
{
  "title": "Linux iostat 磁盘性能与时延多维时序分析",
  "description": "监控各磁盘在时延、队列深度、吞吐量与饱和度四维分组下的性能表现",
  "time_format": "24h",
  "view_mode": "line",
  "x_axis": {
    "label": "采样时间",
    "type": "time",
    "data": [
      "2026-09-16 10:00:01",
      "2026-09-16 10:00:02",
      "2026-09-16 10:00:03"
    ],
    "line_numbers": [100, 150, 200]
  },
  "groups": [
    {
      "id": "latency",
      "name": "时延指标 (ms)",
      "unit": "ms",
      "description": "读写服务时延与排队耗时",
      "view_mode": "line"
    },
    {
      "id": "saturation",
      "name": "利用率与饱和度 (%)",
      "unit": "%",
      "description": "磁盘利用率百分比",
      "view_mode": "line"
    }
  ],
  "series": [
    {
      "name": "sda 读时延 (r_await)",
      "group": "时延指标 (ms)",
      "target": "sda",
      "metric": "r_await",
      "unit": "ms",
      "chart_type": "line",
      "tags": {
        "device": "sda",
        "type": "read"
      },
      "data": [1.25, 45.8, 1.30],
      "line_numbers": [102, 152, 202]
    },
    {
      "name": "sda 磁盘利用率 (%util)",
      "group": "利用率与饱和度 (%)",
      "target": "sda",
      "metric": "%util",
      "unit": "%",
      "chart_type": "line",
      "tags": {
        "device": "sda"
      },
      "data": [12.5, 98.6, 23.1],
      "line_numbers": [102, 152, 202]
    }
  ],
  "anomalies": [
    {
      "time": "2026-09-16 10:00:02",
      "index": 1,
      "metric": "sda 磁盘利用率 (%util)",
      "value": 98.6,
      "severity": "CRITICAL",
      "reason": "设备 sda 磁盘利用率突增至 98.6%，存在严重堵塞",
      "line_number": 152,
      "diff": 86.1
    }
  ]
}
```

### 4.3 协议字段规范明细表

| 字段路径 | 类型 | 必填 | 规范与业务语义 |
| :--- | :--- | :---: | :--- |
| **`title`** | string | **是** | 图表主标题，展示在弹窗顶栏。应准确反映数据源与分析主题。 |
| **`description`** | string | 否 | 图表辅助描述说明，展示在弹窗左下角或工具条上。 |
| **`time_format`** | string | 否 | 原始时间制式说明，建议 `"24h"`（默认）或 `"12h"`。 |
| **`view_mode`** | string | 否 | 推荐主展示视图模式：`"line"`（折线面积图，默认）或 `"heatmap"`（多核热力图）。 |
| **`x_axis.label`** | string | 否 | X 轴名称说明（如“采样时间”）。 |
| **`x_axis.type`** | string | 否 | X 轴数据类型，固定为 `"time"` 或 `"category"`，默认 `"time"`。 |
| **`x_axis.data`** | array[string] | **是** | **采样时刻序列数组**。强烈推荐统一采用标准 24 小时制：`YYYY-MM-DD HH:MM:SS`（例如 `2026-09-16 10:00:01`）。若源日志只有时分秒亦可为 `HH:MM:SS`。前端据此对齐横坐标并支持跨午夜追踪。 |
| **`x_axis.line_numbers`** | array[integer] | 否 | **时间戳所在的原始物理行号数组（1-indexed）**。数组长度需与 `x_axis.data` 完全一致。当悬停气泡点击主时间戳穿透时使用。 |
| **`groups`** | array[object] | 否 | **指标多维度业务分组列表**。定义指标在前端 Tab 中的归类划分。未指定时框架会自动按 series 中的 group 进行归类。 |
| `groups[].id` | string | **是** | 分组唯一英文代号（如 `latency`、`throughput`、`saturation`）。 |
| `groups[].name` | string | **是** | 分组展示名称（如 `时延指标 (ms)`），与 `series[].group` 严格对应。 |
| `groups[].unit` | string | **是** | 该分组主要单位（如 `ms`、`MB/s`、`%`、`IOPS`）。 |
| `groups[].description` | string | 否 | 分组详细说明，鼠标悬浮 Tab 时展示。 |
| `groups[].view_mode` | string | 否 | 该分组特定的视图模式：`"line"` 或 `"heatmap"`。 |
| **`series`** | array[object] | **是** | **具体的指标时序系列列表**。每个元素代表图表上的一条折线或柱状系列。 |
| `series[].name` | string | **是** | **指标展示全名**（如 `sda 读时延 (r_await)`）。用于图例、筛选下拉菜单及气泡提示。 |
| `series[].group` | string | **是** | **所属业务分组名称**（如 `时延指标 (ms)`）。必须与 `groups` 中的某项名称完全匹配。 |
| `series[].target` | string | 否 | **所属监控实体/目标设备/核心**（如 `sda`、`eth0`、`cpu0`、`total`）。用于多设备快速筛选、Top 5 过滤以及单实体下钻。 |
| `series[].metric` | string | 否 | **原子指标英文标识**（如 `r_await`、`util`、`rx_kb`）。 |
| `series[].unit` | string | **是** | 指标数值单位（如 `%`、`MB/s`、`ms`、`IOPS`、`blocks`）。 |
| `series[].chart_type` | string | 否 | 图表绘制形式，可选 `"line"`（折线图，默认）、`"area"`（面积图）或 `"bar"`（柱状图）。 |
| `series[].tags` | object | 否 | 键值对元数据标签，如 `{"device": "sda", "direction": "read"}`。 |
| `series[].data` | array[number] | **是** | **时序数值数组**。**其数组长度必须与 `x_axis.data` 严格一致**，空缺值补 `0.0`。 |
| `series[].line_numbers` | array[integer] | 否 | **该指标在该采样时刻对应的设备具体物理行号数组（1-indexed）**。数组长度必须与 `data` 严格一致。前端气泡在展示各设备时，点击该设备右侧的【📄】可直达该设备所在的精确行！ |
| **`anomalies`** | array[object] | 否 | **识别出的突变异常/告警事件列表**（可选，未指定时框架自动执行 3-Sigma 跃变检测）。 |
| `anomalies[].time` | string | **是** | 突变发生的具体时间戳（需与 `x_axis.data` 中的某一项匹配）。 |
| `anomalies[].index` | integer | **是** | **该突变点在 `x_axis.data` 中的下标索引（0-indexed）**。图表引擎据此在曲线波峰上高亮绘制红色警示同心圆。 |
| `anomalies[].metric` | string | **是** | **突变所属的指标全名**，需与对应 `series[].name` 一致以实现视图联动。 |
| `anomalies[].value` | number | **是** | 突变时刻的瞬时数值（如 `98.6`）。 |
| `anomalies[].severity` | string | **是** | 告警严重级别，取值 `"CRITICAL"`（高危，红色圆点）或 `"WARNING"`（预警，橙黄色圆点）。 |
| `anomalies[].reason` | string | 否 | 突变原因描述（如 `sda 磁盘利用率突增至 98.6% (+86.1%)`）。 |
| `anomalies[].line_number` | integer | 否 | **原始日志文件中的绝对物理行号（1-indexed）**。用于前端点击直接穿透定位至原始日志该行。 |
| `anomalies[].diff` | number | 否 | 突变跳变差值，用于排序 Top 变化幅度。 |
| **`heatmap`** | object | 否 | **多核 CPU / 二维实体热力图数据载荷**（详情见 [4.5 二维矩阵热力图扩展协议](#45-二维矩阵热力图扩展协议-heatmap)）。 |

---

### 4.4 物理行号双层对齐规范（穿透日志关键）

在实际日志格式中，**时间戳出现的行**与**具体设备数据出现的行**通常不在同一行。例如典型的 Linux `iostat` 日志：

```text
第 100 行: 2026-09-16 10:00:01               <-- 时间戳行 (对应 x_axis.line_numbers: 100)
第 101 行: Device  r/s  w/s  rkB/s  ... %util <-- 表头行
第 102 行: sda     10   20   100    ... 98.5  <-- sda 数据行 (对应 series["sda"].line_numbers: 102)
第 103 行: sdb      1    2    10    ...  2.1  <-- sdb 数据行 (对应 series["sdb"].line_numbers: 103)
```

为实现**100% 精确的日志穿透定位**，系统支持并推崇**双层行号回传规范**：
1. **时间级行号 (`x_axis.line_numbers`)**：记录时间戳行在文件中的物理行号（如 `100`）；
2. **设备/指标级行号 (`series[].line_numbers`)**：记录该设备具体数据行在文件中的物理行号（如 sda 为 `102`，sdb 为 `103`）；
3. **前端呈现效果**：
   - 鼠标悬停在图表画布时，提示气泡标题栏显示时间戳及其【📄 跳转时刻】按钮（跳转第 100 行）；
   - 提示气泡列表内，每一行设备指标（如 `sda 磁盘利用率 98.5%`）右侧均有独立的【📄】跳转按钮，点击可**直接精准穿透至第 102 行**，极大缩短定位设备上下文的排障耗时！

---

### 4.5 二维矩阵热力图扩展协议 (Heatmap)

当分析大规模多核 CPU（如 64、128 或 256 核）、分布式节点集群等具有密集实体维度的时序数据时，若在同一张折线图上绘制上百条曲线会导致严重的视觉混乱。脚本可输出 `heatmap` 节点：

```json
{
  "title": "Linux mpstat 128核 CPU 负载时序热力图",
  "view_mode": "heatmap",
  "heatmap": {
    "metric": "%util",
    "metric_dimension": "util",
    "cores": ["cpu0", "cpu1", "cpu2", "...", "cpu127"],
    "timestamps": [
      "2026-09-16 10:00:00",
      "2026-09-16 10:00:05",
      "2026-09-16 10:00:10"
    ],
    "matrix": [
      [12.5, 98.2, 15.0],
      [5.0, 6.2, 5.8],
      [80.1, 85.0, 92.4]
    ],
    "quantiles": {
      "max": [80.1, 98.2, 92.4],
      "p95": [60.5, 75.2, 70.8],
      "avg": [25.3, 31.4, 28.6],
      "min": [1.0, 2.1, 1.5]
    },
    "core_summaries": [
      {
        "core": "cpu0",
        "peak_util": 98.2,
        "avg_util": 41.9,
        "dominant_cause": "sys"
      }
    ]
  }
}
```

#### Heatmap 字段规范说明：
- **`heatmap.cores`** (`array[string]`)：Y 轴实体列表，从上到下排列（如 `["cpu0", "cpu1", ..., "cpu127"]`）；
- **`heatmap.timestamps`** (`array[string]`)：X 轴时间分桶数组（如每 5 秒一个时间桶，通常建议在 60~150 个分桶之间）；
- **`heatmap.matrix`** (`array[array[number]]`)：二维浮点数矩阵。**第一维长度与 `cores` 相等，第二维长度与 `timestamps` 相等**。`matrix[core_idx][time_idx]` 取值范围为 `0.0 ~ 100.0`（百分比）；
- **`heatmap.quantiles`** (`object`)：全核整体分位数概览带数据，包含 `max`（峰值）、`p95`（95 分位数）、`avg`（平均值）、`min`（最小值）4 个与 `timestamps` 等长的一维数组，渲染在热力图顶部的时序概览带中；
- **`heatmap.core_summaries`** (`array[object]`)：各核心/实体的峰值与均值汇总，前端据此提供 0ms 即时排序看板（按最高负载排序找出异常核心）。

---

### 4.6 框架对缺省字段的自愈兜底机制
1. **自动突变检测兜底**：若脚本未输出 `anomalies`（或返回空数组），Worker 会自动在原始点位上运行 **一阶差分 3-Sigma 离群跃变检测算法** 与高水位突破检测，自动补全突变点并在波峰打标；
2. **日志行号反查兜底**：若脚本未输出 `line_numbers` 或 `line_number`，前端点击【📄 跳转行】时会自动降级为**时间戳文本特征反查模式**，通过全文检索该时刻的时间文本定位目标行；
3. **自动 Min-Max 极值降采样**：若脚本未在内存中降采样，直接输出了数万个高密采样点，Worker 框架会自动对其执行极值保真降采样，确保前端界面流畅不卡死。

---

## 5. 前端交互与可视化体验规范

合规的脚本不仅能在图表中流畅展示曲线，还能完美激活系统的现代可视化交互特性：

### 5.1 指标悬浮气泡深度交互 (Tooltip Hover & Click-to-Pin)
1. **自由跟随与悬停防抖**：
   - 鼠标在画布上移动时，提示气泡实时随光标跟随，毫秒级响应；
   - 鼠标从画布滑向气泡内部时，前端具备 250ms 防抖安全桥接，气泡不会突兀消失，鼠标移入气泡内部后自动保持停留，支持用户查看细节或划词复制。
2. **单击锁定（Click-to-Pin）与一键解锁**：
   - 用户**在画布任意数据点单击鼠标**，或点击气泡右上角 **`📌 锁定`** 按钮，即可将提示气泡锁定在当前采样时刻；
   - 锁定状态下边框呈现高亮发光态（`.chart-tooltip-pinned`），用户可在页面任意位置滚动查阅，按键盘 **`Esc`** 键或点击 **`✕`** 按钮即可迅速解锁。
3. **渐进式展开与指标微型搜索过滤**：
   - **默认精炼展示 Top 8**：气泡内部默认按数值大小降序排列，优先展示前 8 项（Top 8）最活跃指标/设备，避免遮挡整个屏幕；
   - **一键展开全部**：指标数多于 8 项时，底部呈现操作栏：`🔽 展开更多 (还有 N 项指标/设备)`，点击后平滑展开；
   - **即时快速检索**：当指标数多于 10 项且展开时，气泡顶部自动出现微型搜索输入框 `🔍 快速过滤指标/设备...`，支持输入关键字（如 `nvme`、`eth0`、`read`、`shm`）即时高亮过滤。
4. **视口自适应避让（Viewport Collision Flip）**：
   - 气泡具备自动边界探测能力，当数据点靠近浏览器右侧或底部边缘时，气泡自动反转至左侧或上方展示，彻底杜绝浮层溢出截断。

### 5.2 物理行号直达与日志阅读器穿透
- 当气泡展示指标时，标题栏提供【📄 跳转时刻】直达时间戳行；
- 展开列表中的每个具体设备条目后侧均提供独立的【📄】跳转按钮，点击即调用 `openViewerAndJump(archiveID, filePath, line_number)`，日志阅读器在 100ms 内平滑滚动居中并高亮该行。

### 5.3 多核 CPU 热力图与单核折线图双向下钻
- **进入热力图自由透视**：进入热力图视图时，气泡处于自由跟随状态（非锁定），用户可自由将鼠标滑过 128 核中的任意核与时间桶查看负荷；
- **点击下钻（Drill-Down）**：在热力图上单击任意核心的单元格，或点击 Y 轴的核心标签（如 `cpu37`），图表无缝下钻切换为该单核的高精折线图，同时保留当前时间指针；
- **一键返回**：下钻视图顶栏展示醒目的 `↩ 返回全核热力图` 按钮，点击即可瞬间返回矩阵全景。

### 5.4 业务维度隔离与设备筛选联动
- **多 Tab 分组隔离**：根据脚本返回的 `groups` 列表自动渲染顶部分组 Tab，在“时延”、“吞吐量”、“利用率”之间无缝秒级切换；
- **实体下拉过滤与告警同步**：在右上角下拉框中筛选特定设备（如 `sda`）时，画布曲线、探针气泡以及底栏的 **`🚨 突变告警 (N 处)`** 同步联动，仅过滤展示所选设备的告警条目。

---

## 6. 脚本开发生产级最佳实践指南 (Ten Best Practices)

为保证自定义脚本在处理数百兆乃至数吉字节海量日志时的极致性能与高可靠性，请务必遵循以下十大最佳实践：

### 实践一：流式逐行迭代，严禁一次性加载全文件
```python
# ❌ 危险示范：一次性 readlines() 会将整个文件读入内存，百兆日志消耗数 GB 内存引发 OOM
lines = f.readlines()

# ✅ 正确示范：使用 Python 文件对象生成器流式逐行迭代，内存占用恒定在 < 15MB
with open(log_file_path, "r", encoding="utf-8", errors="ignore") as f:
    for raw_line in f:
        line = raw_line.strip()
        # 流式解析处理...
```

### 实践二：充分利用计算下推（Push-Down）进行原地三步剪枝
```python
import os

start_time = os.environ.get("CHART_START_TIME", "").strip()
end_time = os.environ.get("CHART_END_TIME", "").strip()
target_group = os.environ.get("CHART_TARGET_GROUP", "").strip()
target_device = os.environ.get("CHART_TARGET", "").strip()

for line in f:
    # 1. 快速提取时间戳
    curr_time = line[:19]

    # 2. 行剪枝 (Row Pruning)：未到达起始时间窗口的行直接跳过复杂的文本处理
    if start_time and curr_time < start_time:
        continue

    # 3. 提前终止 (Early Exit)：超出结束时间窗口直接 break 结束循环，跳过后续全部内容
    if end_time and curr_time > end_time:
        break

    # 4. 列投影剪枝 (Column Projection)：若指定了目标分组，仅解析该组关心的字段
    # 5. 实体过滤 (Target Pruning)：若指定了目标设备/核心，直接跳过无关设备行
```

### 实践三：双层维护物理行号，实现 100% 精确的日志跳转闭环
在主循环中维护全局自增物理行号计数器 `line_idx`，在解析时间戳与设备数据时分别记录：
```python
line_idx = 0
time_line_numbers = []
dev_line_numbers = defaultdict(lambda: defaultdict(list))

for raw_line in f:
    line_idx += 1  # 严格物理行号自增 (1-indexed)
    
    # 记录时间戳行号
    if is_time_line:
        time_line_numbers.append(line_idx)
        continue
        
    # 记录设备行号
    if is_device_line:
        dev_line_numbers[dev][metric_name].append(line_idx)
```

### 实践四：多层抗噪过滤（前置快速剔除 + 尾部类型完备校验）
生产日志中常夹杂 Syslog、内核 Call Trace、dmesg 报错、Shell 循环调试打印等杂音文本：
```python
# 阶段 1：前置零分配关键字快速过滤
NOISE_KEYWORDS = ("kernel:", "systemd", "error", "trace", "while true", "sleep ")
if any(kw in line for kw in NOISE_KEYWORDS):
    continue

# 阶段 2：数据行尾部字段数值转换防御
parts = line.split()
if len(parts) >= 6:
    try:
        val1 = float(parts[-2])
        val2 = float(parts[-1])
    except ValueError:
        continue  # 非法文本行，安全跳过
```

### 实践五：时间戳规整为标准 24 小时制，校准跨午夜与 12 小时制
确保输出的时间戳格式统一为 `YYYY-MM-DD HH:MM:SS`。若日志仅包含时分秒，可通过检测小时数从 `23` 跳变到 `0` 自动为日期累加 1 天；若包含 AM/PM 则规范转换为 24 小时制：
```python
# 跨午夜检测
if last_hour >= 0 and hour < last_hour and (last_hour - hour) >= 12:
    curr_date = curr_date + datetime.timedelta(days=1)
last_hour = hour

# 12 小时制转 24 小时制
if ampm == "PM" and hour < 12:
    hour += 12
elif ampm == "AM" and hour == 12:
    hour = 0
```

### 实践六：浮点数保留两位小数，时序数组安全等长对齐
1. 使用 `round(val, 2)` 格式化浮点数，可精简 70% 的 JSON 传输体积；
2. 确保每一个 `series.data` 与 `series.line_numbers` 的长度都与 `x_axis.data` 严格相等。若某时间点设备缺失数据，使用 `0.0` 和对齐行号补齐：
```python
total_points = len(timestamps)
for s in series:
    if len(s["data"]) < total_points:
        s["data"].extend([0.0] * (total_points - len(s["data"])))
    if "line_numbers" in s and len(s["line_numbers"]) < total_points:
        s["line_numbers"].extend([0] * (total_points - len(s["line_numbers"])))
```

### 实践七：针对密集核心生成热力图矩阵与分位数概览
当实体数超过 32 个时，推荐输出 `heatmap` 二维矩阵，并计算 `quantiles`（最大值、P95、平均值、最小值），帮助运维人员一眼洞悉是否有单个异常核心发生负载倾斜。

### 实践八：调试日志显式写入 stderr，保证 stdout 纯净
严禁使用常规 `print()` 输出调试信息，所有排错输出必须显式重定向至 `sys.stderr`：
```python
import sys
sys.stderr.write(f"[DEBUG] 已扫描 {line_idx} 行，当前提取到 {len(timestamps)} 个时间点\n")
```

### 实践九：超大日志的流式性能设计与本地基准自测
在部署脚本至系统前，建议在本地终端使用实际生产日志进行基准性能测试：
```bash
# 测试解析速度与内存消耗（建议耗时 < 5 秒）
time python3 my_script.py /path/to/large_test.log > /dev/null

# 验证输出是否为单一合法 JSON 字典
python3 my_script.py /path/to/large_test.log | jq .title
```

### 实践十：突变异常打标与 Top 跃变排序
在脚本内针对核心瓶颈指标设定合理的突变判断阈值（如利用率超过 90%、或一阶跃变差值超过 50%），输出结构化的 `anomalies` 条目，并填充真实的 `line_number`，赋能一键跳转排障。

---

## 7. 生产级多场景开发范例库

### 范例一：Linux `iostat` 全盘多维度性能解析脚本 (Python，带设备级物理行号)

该脚本完整示范了计算下推剪枝、多维度分组（Groups）、设备级双层物理行号追踪、浮点瘦身与突变打标：

```python
#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
生产级 Linux iostat -xz 1 全盘多维度时序解析脚本
支持计算下推剪枝、时延/队列/吞吐/利用率 4 维分组与穿透行号追踪
"""
import sys
import os
import re
import json
from collections import defaultdict

# 1. 定义四大业务分组
GROUPS = [
    {"id": "latency", "name": "时延指标 (ms)", "unit": "ms", "description": "读写响应耗时与服务时延 (r_await, w_await, await)", "view_mode": "line"},
    {"id": "queue_size", "name": "IO 大小与队列", "unit": "KB", "description": "请求平均尺寸与队列深度积压 (rareq-sz, wareq-sz, aqu-sz)", "view_mode": "line"},
    {"id": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s", "description": "每秒读写操作数与带宽 (r/s, w/s, rkB/s, wkB/s)", "view_mode": "line"},
    {"id": "saturation", "name": "利用率与饱和度 (%)", "unit": "%", "description": "磁盘设备时间占用比与饱和度 (%util)", "view_mode": "line"}
]

METRIC_MAP = {
    "r_await":  ("时延指标 (ms)", "读时延 (r_await)", "ms"),
    "w_await":  ("时延指标 (ms)", "写时延 (w_await)", "ms"),
    "await":    ("时延指标 (ms)", "平均时延 (await)", "ms"),
    "rareq-sz": ("IO 大小与队列", "读请求大小 (rareq-sz)", "KB"),
    "wareq-sz": ("IO 大小与队列", "写请求大小 (wareq-sz)", "KB"),
    "aqu-sz":   ("IO 大小与队列", "队列深度 (aqu-sz)", "ops"),
    "r/s":      ("吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"),
    "w/s":      ("吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"),
    "rkB/s":    ("吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"),
    "wkB/s":    ("吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"),
    "%util":    ("利用率与饱和度 (%)", "磁盘利用率 (%util)", "%")
}

def parse_iostat(log_file_path):
    # 读取下推环境变量
    start_time_env = os.environ.get("CHART_START_TIME", "").strip()
    end_time_env = os.environ.get("CHART_END_TIME", "").strip()
    target_group_env = os.environ.get("CHART_TARGET_GROUP", "").strip()
    target_dev_env = os.environ.get("CHART_TARGET", "").strip()

    timestamps, time_line_numbers = [], []
    seen_ts = set()
    current_time = ""
    current_time_line = 0
    current_headers = []
    
    dev_metrics = defaultdict(lambda: defaultdict(list))
    dev_line_numbers = defaultdict(lambda: defaultdict(list))
    anomalies = []
    line_idx = 0

    re_time = re.compile(r"^(?:Time:\s+)?(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}|\d{2}/\d{2}/\d{2,4}\s+\d{2}:\d{2}:\d{2}|\d{2}:\d{2}:\d{2})")

    with open(log_file_path, "r", encoding="utf-8", errors="ignore") as f:
        for raw_line in f:
            line_idx += 1
            line = raw_line.strip()
            if not line:
                continue

            # 匹配时间戳行
            tm = re_time.match(line)
            if tm:
                current_time = tm.group(1)
                current_time_line = line_idx
                # 行剪枝优化：未到达起始时间的跳过
                if start_time_env and current_time < start_time_env:
                    continue
                # 提前终止优化：超出结束时间直接 break
                if end_time_env and current_time > end_time_env:
                    break

                if current_time not in seen_ts:
                    timestamps.append(current_time)
                    time_line_numbers.append(current_time_line)
                    seen_ts.add(current_time)
                continue

            parts = line.split()
            if not parts:
                continue

            # 匹配表头行 (Device / 设备)
            if parts[0].rstrip(":").lower() in ("device", "设备"):
                current_headers = [p.rstrip(":").lower() for p in parts]
                continue

            # 匹配磁盘数据行
            if len(parts) >= 2 and not parts[0].isdigit() and not parts[0].startswith("avg-cpu"):
                dev = parts[0]
                # 过滤虚拟设备
                if dev.startswith(("loop", "ram", "dm-")):
                    continue
                # 单设备下钻过滤
                if target_dev_env and dev != target_dev_env:
                    continue

                if current_headers and len(current_headers) >= len(parts):
                    for i, val_str in enumerate(parts[1:]):
                        col = current_headers[i + 1]
                        if col in METRIC_MAP:
                            group_name, metric_desc, unit = METRIC_MAP[col]
                            # 列投影剪枝：跳过无关分组的浮点解析
                            if target_group_env and target_group_env not in (group_name, "全部"):
                                continue

                            try:
                                val = round(float(val_str), 2)
                                dev_metrics[dev][col].append(val)
                                dev_line_numbers[dev][col].append(line_idx)
                            except ValueError:
                                pass

                # 识别高危突变并记录设备行物理行号
                if "%util" in dev_metrics[dev] and dev_metrics[dev]["%util"]:
                    util = dev_metrics[dev]["%util"][-1]
                    if util >= 90.0:
                        anomalies.append({
                            "time": current_time or str(line_idx),
                            "index": max(0, len(timestamps) - 1),
                            "metric": f"{dev} 磁盘利用率 (%util)",
                            "value": util,
                            "severity": "CRITICAL" if util >= 95.0 else "WARNING",
                            "reason": f"设备 {dev} 磁盘利用率骤增达到高水位 {util:.1f}%",
                            "line_number": line_idx,  # 设备所在物理行
                            "diff": util - 50.0
                        })

    # 构建标准 Series
    series = []
    total_len = len(timestamps)
    for dev in sorted(dev_metrics.keys()):
        for col, values in dev_metrics[dev].items():
            if col in METRIC_MAP:
                grp_name, metric_desc, unit = METRIC_MAP[col]
                line_nums = dev_line_numbers[dev][col]
                # 安全等长对齐
                if len(values) < total_len:
                    values.extend([0.0] * (total_len - len(values)))
                    line_nums.extend([0] * (total_len - len(line_nums)))
                elif len(values) > total_len:
                    values = values[:total_len]
                    line_nums = line_nums[:total_len]

                series.append({
                    "name": f"{dev} {metric_desc}",
                    "group": grp_name,
                    "target": dev,
                    "metric": col,
                    "unit": unit,
                    "chart_type": "line",
                    "tags": {"device": dev, "col": col},
                    "data": values,
                    "line_numbers": line_nums  # 设备级精准穿透行号
                })

    result = {
        "title": "Linux iostat 全盘多维性能时序分析",
        "description": "监控全量存储盘在时延、队列积压、读写吞吐与饱和度四个核心维度的运行状态",
        "time_format": "24h",
        "view_mode": "line",
        "x_axis": {
            "label": "采样时间",
            "type": "time",
            "data": timestamps,
            "line_numbers": time_line_numbers
        },
        "groups": GROUPS,
        "series": series,
        "anomalies": anomalies
    }

    # 纯净单行输出合法 JSON
    print(json.dumps(result, ensure_ascii=False))

if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(json.dumps({"title": "无目标文件", "x_axis": {"data": []}, "series": []}))
        sys.exit(0)
    parse_iostat(sys.argv[1])
```

---

### 范例二：Linux `vmstat` CPU与内存负载时序分析 (Python，带跨午夜校准)

```python
#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
Linux vmstat 周期性时序分析脚本 (带跨午夜自动校准与 I/O 阻塞打标)
"""
import sys
import re
import json
from datetime import datetime, timedelta

def parse_vmstat(log_file):
    times, time_line_numbers = [], []
    cpu_us, cpu_sy, cpu_wa = [], [], []
    line_us, line_sy, line_wa = [], [], []
    anomalies = []
    line_no = 0
    
    # 尝试从首部提取日期或使用当前日期
    curr_date = datetime.now().date()
    last_hour = -1

    re_time = re.compile(r"(\d{1,2}):(\d{2}):(\d{2})")

    with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
        for raw in f:
            line_no += 1
            line = raw.strip()
            if not line or "procs" in line or "cs" in line or line.startswith(("-", "=")):
                continue

            parts = line.split()
            if len(parts) >= 17:
                try:
                    us = round(float(parts[-5]), 2)  # 用户态 CPU
                    sy = round(float(parts[-4]), 2)  # 内核态 CPU
                    wa = round(float(parts[-2]), 2)  # 等待 I/O (iowait)
                except ValueError:
                    continue

                curr_idx = len(times)
                # 检查尾部是否包含时间戳 (如 vmstat -t)
                t_str = ""
                tm = re_time.search(parts[-1])
                if tm:
                    h, m, s = int(tm.group(1)), int(tm.group(2)), int(tm.group(3))
                    # 跨午夜检测
                    if last_hour >= 0 and h < last_hour and (last_hour - h) >= 12:
                        curr_date += timedelta(days=1)
                    last_hour = h
                    t_str = f"{curr_date.strftime('%Y-%m-%d')} {h:02d}:{m:02d}:{s:02d}"
                else:
                    t_str = f"{curr_date.strftime('%Y-%m-%d')} {curr_idx:06d}"

                times.append(t_str)
                time_line_numbers.append(line_no)
                cpu_us.append(us)
                cpu_sy.append(sy)
                cpu_wa.append(wa)
                line_us.append(line_no)
                line_sy.append(line_no)
                line_wa.append(line_no)

                # 识别 iowait 堵塞突变
                if wa >= 30.0:
                    anomalies.append({
                        "time": t_str,
                        "index": curr_idx,
                        "metric": "等待I/O (wa)",
                        "value": wa,
                        "severity": "CRITICAL" if wa >= 60.0 else "WARNING",
                        "reason": f"系统 I/O 等待率突发过高 ({wa}%)，可能存在存储阻塞",
                        "line_number": line_no
                    })

    result = {
        "title": "Linux 系统 CPU 负载与 I/O 等待分析",
        "description": "实时跟踪 CPU 用户态、内核态与等待 IO 耗时占比",
        "time_format": "24h",
        "view_mode": "line",
        "x_axis": {
            "label": "采样时间",
            "data": times,
            "line_numbers": time_line_numbers
        },
        "groups": [
            {"id": "cpu", "name": "CPU 利用率 (%)", "unit": "%", "view_mode": "line"}
        ],
        "series": [
            {"name": "用户态 (us)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_us, "line_numbers": line_us},
            {"name": "系统态 (sy)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_sy, "line_numbers": line_sy},
            {"name": "等待I/O (wa)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_wa, "line_numbers": line_wa}
        ],
        "anomalies": anomalies
    }
    print(json.dumps(result, ensure_ascii=False))

if __name__ == "__main__":
    if len(sys.argv) > 1:
        parse_vmstat(sys.argv[1])
    else:
        print(json.dumps({"title": "无参数", "x_axis": {"data": []}, "series": []}))
```

---

### 范例三：极简 Shell/Awk 零依赖解析脚本 (Bash)

适用于无 Python 解释器或极简环境：

```bash
#!/bin/bash
LOG_FILE="$1"
if [ ! -f "$LOG_FILE" ]; then
    echo '{"title":"空文件","x_axis":{"data":[]},"series":[]}'
    exit 0
fi

awk '
BEGIN {
    count = 0
}
# 匹配以类似 10:00:00 格式的时间开头行
/^[0-9]{2}:[0-9]{2}:[0-9]{2}/ {
    time_str = $1
    val = $2 + 0.0
    times[count] = time_str
    vals[count] = val
    lines[count] = NR
    if (val >= 90.0) {
        anom[count] = 1
    }
    count++
}
END {
    printf "{\"title\":\"极简实时指标监控\",\"time_format\":\"24h\",\"view_mode\":\"line\","
    printf "\"x_axis\":{\"label\":\"时间\",\"data\":["
    for (i = 0; i < count; i++) {
        printf "\"%s\"%s", times[i], (i == count - 1 ? "" : ",")
    }
    printf "],\"line_numbers\":["
    for (i = 0; i < count; i++) {
        printf "%d%s", lines[i], (i == count - 1 ? "" : ",")
    }
    printf "]},\"series\":[{\"name\":\"核心指标\",\"unit\":\"%%\",\"data\":["
    for (i = 0; i < count; i++) {
        printf "%.2f%s", vals[i], (i == count - 1 ? "" : ",")
    }
    printf "],\"line_numbers\":["
    for (i = 0; i < count; i++) {
        printf "%d%s", lines[i], (i == count - 1 ? "" : ",")
    }
    printf "]}],\"anomalies\":["
    first = 1
    for (i = 0; i < count; i++) {
        if (anom[i] == 1) {
            if (!first) printf ","
            first = 0
            printf "{\"time\":\"%s\",\"index\":%d,\"metric\":\"核心指标\",\"value\":%.2f,\"severity\":\"CRITICAL\",\"reason\":\"突破高水位\",\"line_number\":%d}", times[i], i, vals[i], lines[i]
        }
    }
    printf "]}"
}' "$LOG_FILE"
```

---

### 范例四：Linux `mpstat` 多核 CPU 热力图与单核下钻脚本 (Python)

该脚本展示如何输出 2D 热力图矩阵、全核分位数概览带以及支持通过 `CHART_TARGET` 环境变量进行单核高精下钻：

```python
#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
生产级 Linux mpstat -P ALL 128核 CPU 热力图与单核下钻解析脚本
支持输出 2D 热力图矩阵、分位数时序概览带与按核心下钻折线图
"""
import sys
import os
import re
import json
from collections import defaultdict

def parse_mpstat(log_file):
    target_core = os.environ.get("CHART_TARGET", "").strip()  # 如 "cpu37"
    
    timestamps = []
    time_line_numbers = []
    seen_ts = set()
    current_time = ""
    current_time_line = 0
    
    # core -> timestamp_idx -> util
    core_utils = defaultdict(dict)
    core_lines = defaultdict(dict)
    all_cores = set()
    line_no = 0

    re_time = re.compile(r"(\d{2}:\d{2}:\d{2})")

    with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
        for raw in f:
            line_no += 1
            line = raw.strip()
            if not line or "Average" in line:
                continue

            parts = line.split()
            # 匹配时间戳
            tm = re_time.search(parts[0])
            if tm:
                current_time = tm.group(1)
                current_time_line = line_no
                if current_time not in seen_ts:
                    timestamps.append(current_time)
                    time_line_numbers.append(current_time_line)
                    seen_ts.add(current_time)

            # 匹配 CPU 数据行 (如 "10:00:01  all  ..." 或 "10:00:01  0  ...")
            if len(parts) >= 12 and (parts[1].isdigit() or parts[1] == "all"):
                core_id = parts[1]
                core_name = "cpu_all" if core_id == "all" else f"cpu{core_id}"
                all_cores.add(core_name)
                
                try:
                    idle = float(parts[-1])
                    util = round(max(0.0, min(100.0, 100.0 - idle)), 2)
                    t_idx = len(timestamps) - 1
                    core_utils[core_name][t_idx] = util
                    core_lines[core_name][t_idx] = line_no
                except ValueError:
                    pass

    sorted_cores = sorted(list(all_cores), key=lambda c: int(c.replace("cpu", "")) if c.replace("cpu", "").isdigit() else -1)
    
    # 模式一：单核下钻折线图 (当指定了 CHART_TARGET 时)
    if target_core and target_core in core_utils:
        single_data = [core_utils[target_core].get(i, 0.0) for i in range(len(timestamps))]
        single_lines = [core_lines[target_core].get(i, 0) for i in range(len(timestamps))]
        result = {
            "title": f"CPU {target_core} 核心单核详细性能下钻",
            "view_mode": "line",
            "selected_core": target_core,
            "x_axis": {"label": "采样时间", "data": timestamps, "line_numbers": time_line_numbers},
            "groups": [{"id": "cpu", "name": "CPU 利用率 (%)", "unit": "%"}],
            "series": [{
                "name": f"{target_core} 利用率 (%util)",
                "group": "CPU 利用率 (%)",
                "target": target_core,
                "unit": "%",
                "chart_type": "line",
                "data": single_data,
                "line_numbers": single_lines
            }]
        }
        print(json.dumps(result, ensure_ascii=False))
        return

    # 模式二：多核 2D 热力图矩阵与全核分位数
    num_times = len(timestamps)
    matrix = []
    quantiles_max, quantiles_p95, quantiles_avg, quantiles_min = [], [], [], []
    
    for core in sorted_cores:
        core_row = [core_utils[core].get(i, 0.0) for i in range(num_times)]
        matrix.append(core_row)

    # 计算各时间点的分位数
    for t_idx in range(num_times):
        vals = [matrix[c_idx][t_idx] for c_idx in range(len(sorted_cores)) if sorted_cores[c_idx] != "cpu_all"]
        if vals:
            vals.sort()
            quantiles_max.append(vals[-1])
            p95_idx = int(len(vals) * 0.95)
            quantiles_p95.append(vals[min(p95_idx, len(vals) - 1)])
            quantiles_avg.append(round(sum(vals) / len(vals), 2))
            quantiles_min.append(vals[0])
        else:
            quantiles_max.append(0.0)
            quantiles_p95.append(0.0)
            quantiles_avg.append(0.0)
            quantiles_min.append(0.0)

    # 构造各核心汇总
    core_summaries = []
    for c_idx, core in enumerate(sorted_cores):
        if core == "cpu_all":
            continue
        vals = matrix[c_idx]
        peak = max(vals) if vals else 0.0
        avg = round(sum(vals) / len(vals), 2) if vals else 0.0
        core_summaries.append({
            "core": core,
            "peak_util": peak,
            "avg_util": avg,
            "dominant_cause": "sys" if peak >= 80.0 else "normal"
        })

    result = {
        "title": "Linux mpstat 128核 CPU 负载时序热力图",
        "description": "展示各独立物理/逻辑核心在各个采样分桶内的利用率热力图矩阵与全核分位数带",
        "time_format": "24h",
        "view_mode": "heatmap",
        "x_axis": {"label": "采样时间", "data": timestamps, "line_numbers": time_line_numbers},
        "heatmap": {
            "metric": "%util",
            "metric_dimension": "util",
            "cores": sorted_cores,
            "timestamps": timestamps,
            "matrix": matrix,
            "quantiles": {
                "max": quantiles_max,
                "p95": quantiles_p95,
                "avg": quantiles_avg,
                "min": quantiles_min
            },
            "core_summaries": core_summaries
        }
    }
    print(json.dumps(result, ensure_ascii=False))

if __name__ == "__main__":
    if len(sys.argv) > 1:
        parse_mpstat(sys.argv[1])
    else:
        print(json.dumps({"title": "无参数", "x_axis": {"data": []}, "series": []}))
```

---

### 范例五：超大日志 Go 原生高性能解析引擎扩展 (`NativeChartParser`)

针对日常巡检、文件体积达 **数 GB 至数十 GB** 的特大日志文件，推荐直接在系统后端实现 `NativeChartParser` 接口。系统底层已提供统一的 `parser_common.go` 抽象层。

#### 1. 核心接口定义 (`internal/worker/native_registry.go`)
```go
type NativeChartParser interface {
    // ID 返回引擎唯一代号，如 "native:iostat", "native:sar_dev"
    ID() string
    // Name 返回引擎展示名称
    Name() string
    // Description 返回引擎说明
    Description() string
    // Match 判定是否由当前原生解析器承接
    Match(rule *model.ChartScriptRule, filePath string) bool
    // ParseStream 执行零拷贝多核流式极速解析
    ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error)
}
```

#### 2. 公共公共层工具推荐 (`internal/worker/parser_common.go`)
系统内置提供了如下高度优化的公共工具函数，编写 Go 原生解析器时可直接复用：
- **`PlanFileChunkRanges(filePath, fileSize, minChunkSize, maxWorkers)`**：自动完成多核大文件自适应分块规划，并计算出各块的起始绝对物理行号 `StartLine`；
- **`ParseHeaderOrCommentTimestamp(line, currDate, lastHour, is12Hour)`**：零依赖解析各类注释头（`#`、`//`、`===`、`---`、`[date...]`）与自然语言时间戳；
- **`FastExtractTimestampBytes(lineBytes, currDate, lastHour, is12Hour)`**：零堆分配的时间戳快速提取函数；
- **`FinalizeChartResponse(resp, engineName, numWorkers, maxPoints)`**：统一执行 Min-Max 极值降采样、格式化多核分辨率描述字符串并同步视口起止时间；
- **`IsTimestampInWindow(ts, startTime, endTime)`**：时间窗口开闭区间快速校验。

#### 3. 系统现已内置的 8 大原生引擎矩阵

| 原生引擎代号 | 覆盖命令/文件 | 解析维度与核心特征 |
| :--- | :--- | :--- |
| **`native:iostat`** | `iostat -xz 1` | 涵盖读写 IOPS、时延、吞吐量、利用率等 **9 核心性能维度**；支持新老 Linux 内核字段自适应对齐。 |
| **`native:sar_dev`** | `sar -n DEV` | 涵盖网卡吞吐、报文速率 (PPS)、丢包/错包等 **6 核心网络维度**；自动过滤 Average 汇总行与 Syslog。 |
| **`native:buddyinfo`**| `/proc/buddyinfo` | 涵盖各 NUMA 节点总空闲容量、Order 0~10 各阶连续分页与碎片化比率等 **5 核心维度**。 |
| **`native:vmstat`** | `vmstat -t 1` | 涵盖 CPU 利用率、进程等待队列、系统中断/上下文切换、内存分页、块 I/O 与 Swap 等 **6 核心维度**。 |
| **`native:meminfo`** | `/proc/meminfo` | 涵盖核心物理水位、脏页刷盘、Slab 开销、匿名页、Swap 与巨页等 **6 核心维度**；支持 40~55 列动态表头映射。 |
| **`native:ipcs`** | `ipcs` / `ipcs -u` | 涵盖系统总量、共享内存 (段数/容量/连接)、信号量集与消息队列积压等 **4 核心维度**；具备孤儿段与信号量耗尽预警。 |
| **`native:mpstat`** | `mpstat -P ALL 5` | 涵盖全局及各独立核 CPU 综合利用率 (%util)、用户态、内核态、I/O 等待；支持 **128 核热力图** 与单核下钻。 |
| **`native:interrupts`**| `/proc/interrupts`| 涵盖硬件存储/网卡外设、CPU 核间 IPI、系统架构时钟及各核负载分布等 **4 核心维度**；自动计算每秒速率 (IRQs/s) 与单核偏斜告警。 |

#### 4. 新建原生引擎步骤
1. 在 `internal/worker/` 目录下创建 `parser_xxx.go`，实现 `NativeChartParser` 接口；
2. 在文件中的 `init()` 函数里调用 `RegisterNativeParser(&myParser{})` 进行自注册；
3. 在 `internal/store/store.go` 中注册默认触发规则；
4. 在前端 `internal/web/static/index.html` 的解释器下拉框中补充对应的 `<option value="native:xxx">`。

---

## 8. 常见问题与排错指南 (FAQ)

### Q1: 运行图表报错：“执行图表脚本失败: Unexpected token ... in JSON at position 0”？
- **原因**：脚本的标准输出 (`stdout`) 被非 JSON 内容污染（如开发调试残留的 `print(...)`、第三方库加载警告或 Python 异常 Traceback）。
- **解决办法**：
  1. 确保脚本除了最后通过 `print(json.dumps(...))` 输出最终结果外，无任何其他向 `stdout` 输出的代码；
  2. 调试输出必须重定向至 `stderr`：`sys.stderr.write("debug info\n")`；
  3. 在终端使用 `python3 my_script.py log_file.log | jq .` 验证输出是否为单一合法 JSON。

### Q2: 为什么点击突变告警或气泡中的“【📄】”跳转时，跳到了表头行或上一行？
- **原因**：
  1. 脚本将所有设备的行号粗暴填成了时间戳所在的行号；
  2. 行号计数器不是从 1 开始（0-indexed），或者在空行时未递增计数器。
- **解决办法**：
  - 维护一个从 1 开始计数的物理行号变量 `line_idx`，每扫描一行（无论是否为空行）`line_idx += 1`；
  - 为每个设备的数据行单独记录当前的 `line_idx`，并存入 `series[].line_numbers` 中。

### Q3: 为什么跨午夜时图表横坐标时间倒流或折线来回折叠？
- **原因**：原始日志中只有 `HH:MM:SS` 时间，午夜零点后小时数从 `23:59:59` 跳变到 `00:00:00`，若未拼接日期，字符串排序与前端时间引擎会将 `00:00:00` 识别为比 `23:59:59` 更早的时刻。
- **解决办法**：遵循[实践五](#实践五时间戳规整为标准-24-小时制校准跨午夜与-12-小时制)，检测当 `last_hour - curr_hour >= 12` 时，日期自动加 1 天，并将时间戳拼接为标准的 `YYYY-MM-DD HH:MM:SS` 格式输出。

### Q4: 为什么进入 CPU 热力图无法用鼠标选择位置或出现浮层遮挡？
- **原因**：热力图 tooltip 被错误设置为了固定锁定状态（`isPinned = true`）。
- **解决办法**：前端在最新版本已优化：进入热力图或切换视图模式时会自动重置锁定状态。编写脚本输出 `heatmap` 结构时，确保 `matrix` 维度与 `cores` 和 `timestamps` 完全对齐。

### Q5: 解析几百兆的大日志时提示“脚本执行超时”？
- **原因**：处理时间超过了系统默认的超时保护时间（120 秒）。
- **解决办法**：
  1. 在脚本内读取 `CHART_START_TIME` 和 `CHART_END_TIME`，开启**行剪枝与提前跳出**；
  2. 严禁在 Python 中使用 `f.readlines()`，改用 `for line in f:` 流式迭代器；
  3. 减少耗时的字符串正则表达式匹配，优先采用 `line.startswith()` 或切片操作；
  4. 如日志确实超大，可调大环境变量 `export CHART_SCRIPT_TIMEOUT_SEC=300`，或改用 Go 原生引擎实现。

### Q6: 报错提示“脚本输出数据量过大(...MB)，超过系统上限”？
- **原因**：日志采样过于密集（如每秒采集了上百个磁盘或核心），导致脚本输出的 JSON 文本大小超过了系统保护上限（默认 100MB）。
- **解决办法**：
  1. 在脚本中过滤无意义的虚拟设备（如 `loop*`、`ram*`）；
  2. 对超密集的点位进行局部时间步长抽样（如合并或分桶抽样），使总点数控制在 2,000~5,000 点；
  3. 如需放宽限制，可调整环境变量：`export CHART_SCRIPT_MAX_OUTPUT_MB=200`。
