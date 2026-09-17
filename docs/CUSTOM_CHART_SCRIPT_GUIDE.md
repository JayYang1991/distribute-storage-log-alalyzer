# 分布式系统日志分析系统 - 自定义时序解析脚本开发指南与接口规范

本文档全面介绍**分布式系统日志分析系统**中的**自定义时序解析脚本引擎（Custom Chart Script Engine）**，详细阐述脚本输入/输出接口规范、数据协议、前后端交互架构、前端交互特性以及生产级最佳实践。

---

## 目录
1. [功能概述与核心架构](#1-功能概述与核心架构)
2. [端到端交互原理与执行生命周期](#2-端到端交互原理与执行生命周期)
3. [脚本输入接口规范 (Input Contract)](#3-脚本输入接口规范-input-contract)
4. [脚本输出 JSON 数据协议规范 (Output Contract)](#4-脚本输出-json-数据协议规范-output-contract)
5. [前端交互与可视化体验规范](#5-前端交互与可视化体验规范)
6. [脚本开发最佳实践指南 (Best Practices)](#6-脚本开发最佳实践指南-best-practices)
7. [生产级多场景开发范例库](#7-生产级多场景开发范例库)
   - [范例一：Linux iostat 全盘多维度性能解析脚本 (Python)](#范例一linux-iostat-全盘多维度性能解析脚本-python)
   - [范例二：Linux vmstat CPU与内存负载时序分析 (Python)](#范例二linux-vmstat-cpu与内存负载时序分析-python)
   - [范例三：极简 Shell/Awk 零依赖解析脚本 (Bash)](#范例三极简-shellawk-零依赖解析脚本-bash)
   - [范例四：超大日志 Go 原生高性能解析引擎扩展 (`NativeChartParser`)](#范例四超大日志-go-原生高性能解析引擎扩展-nativechartparser)
8. [常见问题与排错指南 (FAQ)](#8-常见问题与排错指南-faq)

---

## 1. 功能概述与核心架构

在分布式存储系统（如 Ceph、GlusterFS、NVMe-oF）与大型 Linux 集群运维排障中，性能瓶颈（如磁盘 I/O 堵塞、网卡丢包抖动、内存碎片化、内核锁竞争）往往呈现出**高频瞬态、点位密集**的特征。常见的性能时序日志（如 `iostat`、`vmstat`、`sar`、`/proc/buddyinfo`、`/proc/meminfo`、`ipcs` 等）采样点可达数万至数十万行。

### 1.1 系统核心能力
1. **无限可扩展性（双轨解析架构）**：
   - **用户自定义脚本引擎**：支持使用 Python、Shell/Bash、Awk 或系统已安装的任意解释器编写解析逻辑，无需重新编译系统；
   - **Go 原生内置高性能引擎（微内核插件）**：针对典型高频系统日志（iostat、sar DEV、buddyinfo、vmstat、meminfo、ipcs），内置纯 Go 流式并发解析引擎，吞吐量突破 **> 500MB/s**。
2. **端到端加速与缓存体系**：
   - **两级持久化指纹缓存**：基于文件物理指纹（文件路径 + 大小 + mtime + 规则ID + 视口窗口 + 目标分组）计算 SHA-256，二次打开响应时间 `< 1ms`；
   - **全维度切片缓存与 0ms 瞬间换组**：首次解析后缓存全维度数据，前端切换分组 Tab 无需重复拉起外部脚本，内存即时切片秒开；
   - **计算下推（Push-Down）原地剪枝**：框架通过环境变量向脚本注入时间窗口和目标分组，支持脚本在数据源头进行**行剪枝**、**列投影**和**提前退出**。
3. **极值保真降采样（Peak-Preserving Downsampling）**：
   - 后端内置 Min-Max 极值保留降采样算法，将数万采样点自适应压缩至前端渲染的最佳点数（默认 1200~1500 点），**100% 完整保留异常毛刺与波谷**。
4. **指标与原始日志双向穿透**：
   - 图表上的任意异常突变点均可关联原始物理行号（`line_number`），一键无缝穿透直达日志阅读器高亮居中展示。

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
    Note over Web,Mgr: Payload: {file_path, script_rule_id, start_time, end_time, target_group, max_points}
    Mgr->>Store: 查询归档包解压路径与图表脚本规则
    Store-->>Mgr: 返回规则配置 (解释器、脚本正文、超时参数)
    Mgr->>Wkr: 派发图表执行任务 RPC / HTTP
    Wkr->>Wkr: 校验缓存指纹；若命中缓存则直接返回
    Wkr->>Wkr: 写入受控临时脚本文件 (0700 权限)
    Wkr->>Script: 注入环境变量并执行: interpreter tmp_script target_log_file
    Note over Wkr,Script: 注入 CHART_START_TIME, CHART_END_TIME, CHART_TARGET_GROUP, CHART_MAX_POINTS
    Script->>Script: 逐行流式解析日志，执行剪枝与特征提取
    Script-->>Wkr: 标准输出 (stdout) 输出单一纯净合法 JSON
    Wkr->>Wkr: 校验输出体积，解析 JSON；若超出点数限制触发 Min-Max 降采样
    Wkr->>Wkr: 写入本地二级缓存，清理临时脚本
    Wkr-->>Mgr: 返回标准化 ChartDataResponse JSON
    Mgr-->>Web: HTTP 200 OK
    Web->>Web: Canvas 渲染：面积渐变 + 水位线 + 突变圆环
    Web->>User: 呈现多维交互图表 (支持悬停气泡锁定、展开搜索、框选缩放)
    User->>Web: 选中特定异常点，点击「📄 跳转行」
    Web->>Web: 唤起日志阅读器 openViewerAndJump(archiveID, filePath, line_number)
    Web->>User: 精确滚动至日志目标行并荧光高亮显示
```

---

## 3. 脚本输入接口规范 (Input Contract)

自定义脚本执行时，Worker 节点会为其准备标准的运行环境并注入必要的输入参数与上下文。

### 3.1 命令行参数 (Command-Line Arguments)
- **参数 1 (`sys.argv[1]` / `$1`)**：**待解析目标日志文件的宿主机绝对路径**。
- **说明**：系统在归档包上传入库时已在本地完成解压，脚本接收到的始终是**未压缩的本地文件绝对路径**，无需自行实现 tar/gz/zip 解包逻辑。
- **参数示例**：
  - Python：`log_file_path = sys.argv[1]`
  - Bash：`LOG_FILE="$1"`

### 3.2 计算下推环境变量 (Push-Down Environment Variables)
Worker 在启动脚本进程时，会自动向其注入以下上下文环境变量。编写脚本时**强烈建议读取并据此实施原地优化**：

| 环境变量名 | 类型 | 示例值 | 作用说明与优化建议 |
| :--- | :--- | :--- | :--- |
| `CHART_START_TIME` | string | `2026-09-16 10:00:00` 或 `10:00:00` | **时间窗口起始点**。当前端框选局部时间段进行放大分析时传入。脚本应实施**行剪枝（Row Pruning）**：未到达该时间的行直接 `continue` 跳过复杂的文本切分与转换。 |
| `CHART_END_TIME` | string | `2026-09-16 10:30:00` 或 `10:30:00` | **时间窗口结束点**。脚本应实施**提前终止（Early Exit）**：当前行时间戳一旦超过该值，直接 `break` 结束文件扫描，避免扫描后续数十 GB 无用内容。 |
| `CHART_TARGET_GROUP` | string | `时延指标 (ms)` 或 `latency` | **用户聚焦的目标分组**。当前端用户点击特定指标分组 Tab 时传入。脚本应实施**列投影剪枝（Column Projection）**：仅提取属于该组的目标列，跳过其余数十列的浮点解析和哈希表分配。 |
| `CHART_MAX_POINTS` | integer | `1500` | **前端最佳渲染点数建议**。对于采样极度密集（如 100Hz）的海量日志，建议脚本在内存中按时间步长粗粒度分桶抽样，使输出点数稳定在此规模，极大削减序列化耗时。 |

### 3.3 系统安全与防护参数 (可由管理员全局配置)
系统在运行时提供以下全局环境变量保护节点不被劣质脚本拖垮：
- `CHART_SCRIPT_TIMEOUT_SEC`：单次脚本执行超时阈值，**系统默认设置为 120 秒**。超时会自动向子进程发送 `SIGKILL` 强行终止；
- `CHART_SCRIPT_MAX_OUTPUT_MB`：脚本 `stdout` 输出大小上限，**系统默认设置为 100MB**。超过该阈值会直接拦截并提示优化。

---

## 4. 脚本输出 JSON 数据协议规范 (Output Contract)

脚本必须且只能通过**标准输出 (`stdout`)** 打印一份**合法的 JSON 字符串**。

### 4.1 通信纯净性原则
> [!CAUTION]
> **严禁向标准输出 (`stdout`) 打印任何调试信息、临时日志或警告文本！**
> 任何类似 `print("DEBUG: processing line 100")` 的非 JSON 文本都会导致 Worker 解析 JSON 失败。
> **调试信息请一律输出至标准错误 (`stderr`)**：
> - Python：`import sys; sys.stderr.write("DEBUG info\n")`
> - Bash：`echo "DEBUG info" >&2`

### 4.2 完整 JSON Schema 定义

```json
{
  "title": "Linux iostat 磁盘性能与时延多维时序分析",
  "description": "监控各磁盘在时延、队列深度、吞吐量与饱和度四维分组下的性能表现",
  "x_axis": {
    "label": "采样时间",
    "type": "time",
    "data": [
      "2026-09-16 10:00:01",
      "2026-09-16 10:00:02",
      "2026-09-16 10:00:03"
    ]
  },
  "groups": [
    {
      "id": "latency",
      "name": "时延指标 (ms)",
      "unit": "ms",
      "description": "读写服务时延与排队耗时"
    },
    {
      "id": "saturation",
      "name": "利用率与饱和度 (%)",
      "unit": "%",
      "description": "磁盘利用率百分比"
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
      "data": [1.25, 45.8, 1.30]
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
      "data": [12.5, 98.6, 23.1]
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
      "line_number": 5403,
      "diff": 86.1
    }
  ]
}
```

### 4.3 协议字段规范明细表

| 字段路径 | 类型 | 必填 | 规范与业务语义 |
| :--- | :--- | :---: | :--- |
| **`title`** | string | **是** | 图表主标题，展示在弹窗顶栏。应准确反映数据来源与分析主题。 |
| **`description`** | string | 否 | 图表辅助描述说明，展示在弹窗左下角或工具条上。 |
| **`x_axis.label`** | string | 否 | X 轴名称说明（如“采样时间”）。 |
| **`x_axis.type`** | string | 否 | X 轴数据类型，固定为 `"time"` 或 `"category"`，默认 `"time"`。 |
| **`x_axis.data`** | array[string] | **是** | **时间戳序列数组**。强烈推荐统一采用标准 24 小时制：`YYYY-MM-DD HH:MM:SS`（例如 `2026-09-16 10:00:01`）。若源日志只有时分秒亦可为 `HH:MM:SS`。前端据此对齐横坐标，且原生支持跨午夜多日追踪。 |
| **`groups`** | array[object] | 否 | **指标多维度业务分组列表**。定义指标在前端 Tab 中的归类划分。未指定时框架会自动提取 series 中的 group 进行自适应归类。 |
| `groups[].id` | string | **是** | 分组唯一代号（英文标识，如 `latency`、`throughput`、`saturation`）。 |
| `groups[].name` | string | **是** | 分组展示名称（如 `时延指标 (ms)`），与 `series[].group` 严格对应。 |
| `groups[].unit` | string | **是** | 该分组主要单位（如 `ms`、`MB/s`、`%`、`IOPS`）。 |
| `groups[].description` | string | 否 | 分组详细说明，鼠标悬浮 Tab 时展示。 |
| **`series`** | array[object] | **是** | **具体的指标时序系列列表**。每个元素代表图表上的一条折线或柱状系列。 |
| `series[].name` | string | **是** | **指标展示全名**（如 `sda 读时延 (r_await)`）。用于图例、筛选下拉菜单及气泡提示。 |
| `series[].group` | string | **是** | **所属业务分组名称**（如 `时延指标 (ms)`）。必须与 `groups` 中的某项对应。 |
| `series[].target` | string | 否 | **所属监控实体/目标设备**（如 `sda`、`eth0`、`total`、`root`）。用于前端多设备快速过滤和 Top 5 锁定。 |
| `series[].metric` | string | 否 | **原子指标标识**（如 `r_await`、`util`、`rx_kb`）。 |
| `series[].unit` | string | **是** | 指标数值单位（如 `%`、`MB/s`、`ms`、`IOPS`、`blocks`）。 |
| `series[].chart_type` | string | 否 | 图表绘制形式，可选 `"line"`（折线面积图，默认）或 `"bar"`（柱状图）。 |
| `series[].tags` | object | 否 | 键值对元数据标签，如 `{"device": "sda", "direction": "read"}`。 |
| `series[].data` | array[number] | **是** | **时序数值数组**。**其数组长度必须与 `x_axis.data` 完全一致**，空缺值请补 `0.0` 或相应缺失值。 |
| **`anomalies`** | array[object] | 否 | **识别出的突变异常/告警事件列表**（可选，未指定时框架自动执行 3-Sigma 跃变检测）。 |
| `anomalies[].time` | string | **是** | 突变发生的具体时间戳（需与 `x_axis.data` 中的某一项匹配）。 |
| `anomalies[].index` | integer | **是** | **该突变点在 `x_axis.data` 中的下标索引（0-indexed）**。图表引擎据此在曲线波峰上高亮绘制红色警示同心圆。 |
| `anomalies[].metric` | string | **是** | **突变所属的指标全名**，需与对应 `series[].name` 一致以实现视图联动。 |
| `anomalies[].value` | number | **是** | 突变时刻的瞬时数值（如 `98.6`）。 |
| `anomalies[].severity` | string | **是** | 告警严重级别，取值 `"CRITICAL"`（高危，红色圆点与虚线）或 `"WARNING"`（预警，橙黄色）。 |
| `anomalies[].reason` | string | 否 | 突变原因描述（如 `利用率骤增突破 95%`）。 |
| `anomalies[].line_number` | integer | 否 | **原始日志文件中的绝对物理行号（1-indexed）**。用于前端点击直接穿透定位至原始日志。 |
| `anomalies[].diff` | number | 否 | 突变跳变差值，用于排序 Top 变化幅度。 |

### 4.4 框架对缺省字段的自愈兜底机制
1. **自动突变检测兜底**：若脚本未输出 `anomalies`（或返回空数组），Worker 会自动在原始高精点位上运行 **一阶差分 3-Sigma 离群跃变算法** 与高水位突破检测，自动补全突变点并在波峰打标；
2. **日志行号反查兜底**：若脚本未输出 `line_number`，前端点击【📄 跳转行】时会自动降级为**时间戳特征反查模式**，通过检索该时刻的时间文本定位并高亮目标行。

---

## 5. 前端交互与可视化体验规范

编写合规的脚本不仅能在图表中展示曲线，还能完美解锁系统的先进交互特性：

### 5.1 指标悬浮气泡深度交互（Tooltip Hover & Click-to-Pin）
1. **悬停粘滞与防抖桥接**：
   - 当鼠标滑离画布边缘移向提示气泡时，前端提供 250ms 防抖安全过渡，气泡不会突兀消失；
   - 鼠标滑入气泡内部后自动保持停留，便于用户阅读详细数据或选中文字进行复制。
2. **单击锁定（Click-to-Pin）与一键解锁**：
   - 用户可**在画布上单击任意数据点**或点击气泡右上角 **`📌 锁定`** 按钮，将气泡固定在当前采样时刻；
   - 锁定状态下，边框呈现高亮发光态（`.chart-tooltip-pinned`），用户可在页面任意位置滚动、查阅，按键盘 **`Esc`** 快捷键或点击 **`✕`** 按钮即可快速解除锁定。
3. **渐进式展开与指标搜索过滤**：
   - **默认精炼展示**：气泡内部默认按数值大小降序排列，优先呈现前 8 项（Top 8）最活跃指标，避免过多指标遮挡整个屏幕；
   - **一键展开全部**：指标数超过 8 项时，底部呈现操作栏：`🔽 展开更多 (还有 N 项指标/设备)`，点击后平滑展开并在最大高度 220px 的精致半透明滚动容器内浏览全部指标；
   - **即时快速检索**：当指标数超过 10 项且展开时，气泡顶部自动出现微型搜索输入框 `🔍 快速过滤指标/设备...`，支持输入关键字（如 `nvme`、`eth0`、`read`、`shm`）即时高亮过滤。
4. **智能视口避让（Viewport Flip Collision）**：
   - 气泡具备自动边界探测能力，当数据点靠近浏览器右侧或底部边缘时，气泡自动反转至左侧或上方展示，彻底杜绝浮层溢出截断。

### 5.2 业务维度隔离与视图联动
- **多 Tab 分组隔离**：前端根据脚本返回的 `groups` 元数据自动渲染顶部分组切换 Tab，用户可在“时延”、“吞吐量”、“利用率”之间无缝切换；
- **设备下拉与告警联动**：在右上角下拉框中筛选特定设备（如 `sda`）时，画布曲线、探针气泡以及底栏的 **`🚨 突变告警 (N 处)`** 会同步联动，仅过滤展示所选设备的告警条目。

---

## 6. 脚本开发最佳实践指南 (Best Practices)

为保证自定义脚本在处理数十兆乃至数十吉字节日志时的极致性能与稳定性，请务必遵循以下七大最佳实践：

### 实践一：流式逐行迭代，严禁一次性加载全文件
```python
# ❌ 错误示范：一次性 readlines 会导致百兆日志消耗数 GB 内存，甚至引发 OOM
lines = f.readlines()

# ✅ 正确示范：使用 Python 生成器逐行迭代，内存恒定在 < 15MB
with open(log_file_path, "r", encoding="utf-8", errors="ignore") as f:
    for raw_line in f:
        line = raw_line.strip()
        # 处理逻辑...
```

### 实践二：充分利用计算下推（Push-Down）进行原地三步剪枝
```python
import os

start_time = os.environ.get("CHART_START_TIME", "")
end_time = os.environ.get("CHART_END_TIME", "")
target_group = os.environ.get("CHART_TARGET_GROUP", "")

for line in f:
    # 1. 快速提取时间戳 (假设每行前 19 位为时间戳)
    curr_time = line[:19]

    # 2. 行剪枝 (Row Pruning)：未进入时间窗口的行直接跳过
    if start_time and curr_time < start_time:
        continue

    # 3. 提前终止 (Early Exit)：超出时间窗口直接 break 结束循环
    if end_time and curr_time > end_time:
        break

    # 4. 列投影剪枝 (Column Projection)：若指定了目标分组，只解析该组列
    if target_group and target_group != "全部":
        # 仅处理属于 target_group 的字段，跳过无关列的 float() 转换
        pass
```

### 实践三：维护物理行号，实现 100% 精确的日志跳转闭环
在主循环中维护自增行号 `line_idx`，在识别突变异常时一并输出 `"line_number": line_idx`：
```python
line_idx = 0
for raw_line in f:
    line_idx += 1
    # 识别出异常时：
    anomalies.append({
        "time": curr_time,
        "index": curr_point_idx,
        "metric": "sda 利用率",
        "value": 98.5,
        "severity": "CRITICAL",
        "reason": "利用率超过 95%",
        "line_number": line_idx  # 👈 记录物理行号，支持一键穿透直达
    })
```

### 实践四：多层抗噪过滤（前置过滤 + 尾部数值类型完备校验）
生产环境日志常夹杂 Syslog、内核 Call Trace、dmesg 报错、Shell 循环命令等非结构化文本。推荐采用两阶段过滤：
```python
# 阶段 1：零分配前置快速关键字过滤
NOISE_KEYWORDS = ("kernel:", "systemd", "error", "trace", "while true", "sleep ")
if any(kw in line for kw in NOISE_KEYWORDS):
    continue

# 阶段 2：数据行尾部字段完备校验
parts = line.split()
if len(parts) >= 6:
    try:
        # 确保关键数值列均为有效数字
        val1 = float(parts[-2])
        val2 = float(parts[-1])
    except ValueError:
        continue  # 非法文本行，作为噪声安全跳过
```

### 实践五：时间戳规整为标准 24 小时制，校准跨午夜翻转
确保输出的时间戳格式统一为 `YYYY-MM-DD HH:MM:SS`。若日志仅包含时间，可通过检测小时数从 `23` 跳变到 `0` 自动为日期累加 1 天：
```python
if last_hour >= 0 and hour < last_hour and (last_hour - hour) >= 12:
    # 跨过午夜零点，自然日加 1
    curr_date = curr_date + datetime.timedelta(days=1)
last_hour = hour
```

### 实践六：浮点数保留两位小数，时序数组等长安全对齐
1. 使用 `round(val, 2)` 格式化浮点数，可精简 70% 的 JSON 体积，显著加快网络传输与前端反序列化；
2. 确保每一个 `series.data` 数组的长度都与 `x_axis.data` 严格相等。若某些指标在特定时间点未上报，使用 `0.0` 补齐：
```python
total_points = len(timestamps)
for s in series:
    if len(s["data"]) < total_points:
        s["data"].extend([0.0] * (total_points - len(s["data"])))
```

### 实践七：调试日志重定向至 stderr
严禁使用 `print()` 打印非 JSON 字符串，所有调试输出均显式写入 `sys.stderr`：
```python
import sys
# 正确记录调试日志的方式
sys.stderr.write(f"[DEBUG] 已扫描 {line_idx} 行，当前提取到 {len(timestamps)} 个采样点\n")
```

### 实践八：超大规模日志的极速解析与流式降采样设计
当日志规模达到数百兆或数千万行时，建议遵循以下性能准则：
1. **时空剪枝下推**：充分利用 `CHART_START_TIME` 与 `CHART_END_TIME` 环境变量在读取日志时直接跳过范围外的物理数据块，在读取至超过 `CHART_END_TIME` 时直接 `break` 提前终止。
2. **零堆分配与原地解析**：对于编写 Go 原生插件的开发者，建议复用 `FastSplitFields`、`ParseFloatBytes` 和 `Top2SwingPicker`，消除每行分割与极值排序带来的堆分配与 GC 抖动。
3. **Gob 二进制高能缓存**：平台针对所有脚本执行结果与原生解析结果均会自动采用 `Gob` 二进制序列化做磁盘二级缓存，首次解析完成后后续请求与指标换组均为 0ms 瞬间响应。

---

## 7. 生产级多场景开发范例库

### 范例一：Linux `iostat` 全盘多维度性能解析脚本 (Python)
该脚本完整示范了计算下推剪枝、多维度分组（Groups）、物理行号追踪、浮点瘦身与突变打标：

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
    {"id": "latency", "name": "时延指标 (ms)", "unit": "ms", "description": "读写响应耗时与服务时延 (r_await, w_await, await)"},
    {"id": "queue_size", "name": "IO 大小与队列", "unit": "KB", "description": "请求平均尺寸与队列深度积压 (rareq-sz, wareq-sz, aqu-sz)"},
    {"id": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s", "description": "每秒读写操作数与带宽 (r/s, w/s, rkB/s, wkB/s)"},
    {"id": "saturation", "name": "利用率与饱和度 (%)", "unit": "%", "description": "磁盘设备时间占用比与饱和度 (%util)"}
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

    timestamps, seen_ts = [], set()
    current_time, current_headers = "", []
    dev_metrics = defaultdict(lambda: defaultdict(list))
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
                # 行剪枝优化：若指定了起始时间，未达起始时间的直接跳过
                if start_time_env and current_time < start_time_env:
                    continue
                # 提前终止优化：若超过结束时间直接 break
                if end_time_env and current_time > end_time_env:
                    break

                if current_time not in seen_ts:
                    timestamps.append(current_time)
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

                if current_headers and len(current_headers) >= len(parts):
                    for i, val_str in enumerate(parts[1:]):
                        col = current_headers[i + 1]
                        if col in METRIC_MAP:
                            group_name, metric_desc, unit = METRIC_MAP[col]
                            # 列投影剪枝：若用户聚焦特定分组，跳过无关分组的解析
                            if target_group_env and target_group_env not in (group_name, "全部"):
                                continue

                            try:
                                val = round(float(val_str), 2)
                                dev_metrics[dev][col].append(val)
                            except ValueError:
                                pass

                # 识别利用率高危突变并记录物理行号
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
                            "line_number": line_idx,
                            "diff": util - 50.0
                        })

    # 构建标准 Series
    series = []
    total_len = len(timestamps)
    for dev in sorted(dev_metrics.keys()):
        for col, values in dev_metrics[dev].items():
            if col in METRIC_MAP:
                grp_name, metric_desc, unit = METRIC_MAP[col]
                # 安全等长对齐
                if len(values) < total_len:
                    values.extend([0.0] * (total_len - len(values)))
                elif len(values) > total_len:
                    values = values[:total_len]

                series.append({
                    "name": f"{dev} {metric_desc}",
                    "group": grp_name,
                    "target": dev,
                    "metric": col,
                    "unit": unit,
                    "chart_type": "line",
                    "tags": {"device": dev, "col": col},
                    "data": values
                })

    result = {
        "title": "Linux iostat 全盘多维性能时序分析",
        "description": "监控全量存储盘在时延、队列积压、读写吞吐与饱和度四个核心维度的运行状态",
        "x_axis": {
            "label": "采样时间",
            "type": "time",
            "data": timestamps
        },
        "groups": GROUPS,
        "series": series,
        "anomalies": anomalies
    }

    # 纯净输出 JSON
    print(json.dumps(result, ensure_ascii=False))

if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(json.dumps({"title": "无目标文件", "x_axis": {"data": []}, "series": []}))
        sys.exit(0)
    parse_iostat(sys.argv[1])
```

---

### 范例二：Linux `vmstat` CPU与内存负载时序分析 (Python)

```python
#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
Linux vmstat 周期性时序分析脚本 (带物理行号回传与 I/O 挂起检测)
"""
import sys
import json
from datetime import datetime, timedelta

def parse_vmstat(log_file):
    times, cpu_us, cpu_sy, cpu_wa = [], [], [], []
    anomalies = []
    line_no = 0
    base_time = datetime.now()

    with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
        for raw in f:
            line_no += 1
            line = raw.strip()
            # 过滤表头及注释行
            if not line or "procs" in line or "cs" in line or line.startswith(("-", "=")):
                continue

            parts = line.split()
            # 标准 vmstat 输出通常至少包含 17 列
            if len(parts) >= 17:
                try:
                    us = round(float(parts[-5]), 2)  # 用户态 CPU
                    sy = round(float(parts[-4]), 2)  # 内核态 CPU
                    wa = round(float(parts[-2]), 2)  # 等待 I/O (iowait)
                except ValueError:
                    continue

                curr_idx = len(times)
                # 格式化时间
                t_str = (base_time + timedelta(seconds=curr_idx)).strftime("%H:%M:%S")
                times.append(t_str)
                cpu_us.append(us)
                cpu_sy.append(sy)
                cpu_wa.append(wa)

                # 识别 iowait 堵塞突变
                if wa >= 30.0:
                    anomalies.append({
                        "time": t_str,
                        "index": curr_idx,
                        "metric": "等待I/O (wa)",
                        "value": wa,
                        "severity": "CRITICAL" if wa >= 60.0 else "WARNING",
                        "reason": f"系统 I/O 等待率过高 ({wa}%)，可能存在存储阻塞",
                        "line_number": line_no
                    })

    result = {
        "title": "Linux 系统 CPU 负载与 I/O 等待分析",
        "description": "实时跟踪 CPU 用户态、内核态与等待 IO 耗时占比",
        "x_axis": {"label": "采样时间", "data": times},
        "groups": [
            {"id": "cpu", "name": "CPU 利用率 (%)", "unit": "%"}
        ],
        "series": [
            {"name": "用户态 (us)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_us},
            {"name": "系统态 (sy)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_sy},
            {"name": "等待I/O (wa)", "group": "CPU 利用率 (%)", "unit": "%", "data": cpu_wa}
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

适用于无 Python 运行环境或超轻量解析场景：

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
# 匹配类似 10:00:00 格式的时间开头行
/^[0-9]{2}:[0-9]{2}:[0-9]{2}/ {
    time_str = $1
    val = $2 + 0.0
    times[count] = time_str
    vals[count] = val
    if (val >= 90.0) {
        anom[count] = 1
    }
    count++
}
END {
    printf "{\"title\":\"极简实时指标监控\",\"x_axis\":{\"label\":\"时间\",\"data\":["
    for (i = 0; i < count; i++) {
        printf "\"%s\"%s", times[i], (i == count - 1 ? "" : ",")
    }
    printf "]},\"series\":[{\"name\":\"核心指标\",\"unit\":\"%s\",\"data\":[", "%"
    for (i = 0; i < count; i++) {
        printf "%.2f%s", vals[i], (i == count - 1 ? "" : ",")
    }
    printf "]}],\"anomalies\":["
    first = 1
    for (i = 0; i < count; i++) {
        if (anom[i] == 1) {
            if (!first) printf ","
            first = 0
            printf "{\"time\":\"%s\",\"index\":%d,\"metric\":\"核心指标\",\"value\":%.2f,\"severity\":\"CRITICAL\",\"reason\":\"突破高水位\",\"line_number\":%d}", times[i], i, vals[i], i + 1
        }
    }
    printf "]}"
}' "$LOG_FILE"
```

---

### 范例四：超大日志 Go 原生高性能解析引擎扩展 (`NativeChartParser`)

针对日常巡检、文件体积达 **数 GB 至数十 GB** 的特大日志文件，推荐直接在系统后端实现 `NativeChartParser` 接口。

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
    // ParseStream 执行零拷贝流式极速解析
    ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error)
}
```

#### 2. 系统现已内置的 8 大原生引擎矩阵

| 原生引擎代号 | 覆盖命令/文件 | 解析维度与核心特征 |
| :--- | :--- | :--- |
| **`native:iostat`** | `iostat -xz 1` | 涵盖读写 IOPS、时延、吞吐量、利用率等 **9 核心性能维度**；支持新老 Linux 内核字段自适应对齐。 |
| **`native:sar_dev`** | `sar -n DEV` | 涵盖网卡吞吐、报文速率 (PPS)、丢包/错包等 **6 核心网络维度**；自动过滤 Average 汇总行与 Syslog。 |
| **`native:buddyinfo`**| `/proc/buddyinfo` | 涵盖各 NUMA 节点总空闲容量、Order 0~10 各阶连续分页与碎片化比率等 **5 核心维度**。 |
| **`native:vmstat`** | `vmstat -t 1` | 涵盖 CPU 利用率、进程等待队列、系统中断/上下文切换、内存分页、块 I/O 与 Swap 等 **6 核心维度**。 |
| **`native:meminfo`** | `/proc/meminfo` | 涵盖核心物理水位、脏页刷盘、Slab 开销、匿名页、Swap 与巨页等 **6 核心维度**；支持 40~55 列动态表头映射。 |
| **`native:ipcs`** | `ipcs` / `ipcs -u` | 涵盖系统总量、共享内存 (段数/容量/连接)、信号量集与消息队列积压等 **4 核心维度**；具备孤儿段与信号量耗尽预警。 |
| **`native:mpstat`** | `mpstat -P ALL 5` | 涵盖全局及各独立核在 CPU 综合利用率 (%util)、用户态、内核态、I/O 等待与空闲率等 **5 核心维度**；自动过滤 Average 汇总行与杂乱日志。 |
| **`native:interrupts`**| `/proc/interrupts` | 涵盖硬件存储/网卡外设、CPU 核间 IPI、系统架构时钟及各核负载分布等 **4 核心维度**；自动计算每秒速率 (IRQs/s) 与单核偏斜告警。 |

#### 3. 新建原生引擎步骤
1. 在 `internal/worker/` 目录下创建 `parser_xxx.go`，实现 `NativeChartParser` 接口；
2. 在文件中的 `init()` 函数里调用 `RegisterNativeParser(&myParser{})` 进行自注册；
3. 在 `internal/store/store.go` 中注册默认触发规则；
4. 在前端 `internal/web/static/index.html` 的解释器下拉框中补充对应的 `<option value="native:xxx">`。

---

## 8. 常见问题与排错指南 (FAQ)

### Q1: 运行图表报错：“执行图表脚本失败: Unexpected token ... in JSON at position 0”？
- **原因**：脚本的标准输出 (`stdout`) 被非 JSON 内容污染（如调试 `print()`、第三方库警告或异常调用栈 Traceback）。
- **解决办法**：
  1. 确保脚本除了最后通过 `print(json.dumps(...))` 输出 JSON 之外，没有其它任何向 `stdout` 输出的代码；
  2. 调试输出请重定向至 `stderr`：`sys.stderr.write("debug info\n")`。

### Q2: 为什么点击突变告警中的“【📄 跳转行】”没有反应或提示无行号？
- **原因**：脚本在返回 `anomalies` 数组时，未填充 `line_number` 字段或其值不是正整数。
- **解决办法**：在主循环中维护一个整数计数器 `line_idx += 1`，并在构造异常对象时注入 `"line_number": line_idx`。

### Q3: 为什么下拉框切换到某个设备时，图表空白或底栏提示“当前指标暂无突变告警”？
- **原因**：
  1. 数据系列中的 `series[].target` 未正确填充，导致前端按设备筛选时无法匹配；
  2. 异常对象中的 `anomalies[i].metric` 与 `series[j].name` 名称不一致。
- **解决办法**：确保 `anomalies` 中的 `metric` 名称与要告警的 `series` 的 `name` 保持完全一致。

### Q4: 解析几百兆的大日志时提示“脚本执行超时”？
- **原因**：处理时间超过了系统默认的超时保护时间（120 秒）。
- **解决办法**：
  1. 在脚本内读取 `CHART_START_TIME` 和 `CHART_END_TIME`，开启**行剪枝与提前跳出**；
  2. 避免在 Python 中使用 `f.readlines()`，改用 `for line in f:` 流式生成器；
  3. 如日志确实超大，可调大环境变量 `export CHART_SCRIPT_TIMEOUT_SEC=300`，或改用 Go 原生引擎实现。

### Q5: 报错提示“脚本输出数据量过大(...MB)，超过系统上限”？
- **原因**：日志采样过于密集且包含了数十个设备，导致脚本输出的 JSON 体积超过了系统保护上限（默认 100MB）。
- **解决办法**：
  1. 在脚本中过滤无意义的虚拟设备（如 `loop*`、`ram*`）；
  2. 对超密集的点位进行局部时间步长抽样（如保留每 2 秒或 5 秒一个点），使总点数控制在 2,000~5,000 点；
  3. 如需放宽限制，可调整环境变量：`export CHART_SCRIPT_MAX_OUTPUT_MB=200`。
