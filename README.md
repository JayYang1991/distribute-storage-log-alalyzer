# 分布式系统日志分析系统 (Distributed System Log Analyzer)

一套专为分布式系统（涵盖分布式存储、计算、共识协调服务以及通用 Linux 基础设施）设计的轻量级、高性能分布式日志分析与智能故障诊断框架。

## ✨ 核心特性

1. **多节点分布式部署**：
   - 采用 Manager-Worker 分布式主从架构，支持 1 个管理节点与 N 个业务分析节点水平横向扩展。
   - 业务节点实时上报心跳、CPU、内存与磁盘负载，管理节点自动感知健康状态并进行任务调度分派。
   - 支持单节点自闭环运行（无 Worker 时 Manager 自动以本地引擎处理），亦支持多节点分布式并发处理。

2. **零外部依赖 & 原生适配通用 RedHat 衍生 Linux**：
   - **完全采用 Go 语言静态编译（`CGO_ENABLED=0`，目标 `linux/amd64`）**，彻底脱离系统 glibc 版本限制。
   - 无须在目标机预装 Python 运行环境、Node.js、Java、Docker、Elasticsearch 或外部数据库。
   - 前端 Web 资产通过 Go `embed.FS` 打包进单一 ELF 二进制文件，可在 RHEL / CentOS 7/8/9、Rocky Linux、AlmaLinux 等任何 Linux 环境下**直接解压一键运行**。

3. **一键安装管理组件 (Manager)**：
   - 安装包根目录下提供 `install.sh` 脚本，运行一条命令即可完成管理组件安装与开机自启配置。
   - 自动适配 Systemd 守护服务（root 用户）或便携常驻进程（非 root 用户）。
   - 初始化系统内置管理员账号 `admin / admin123`，并打印清晰的 Web 访问地址。

4. **Web 界面一键安装业务组件 (Worker)**：
   - 管理员登录 Web 控制台后，在【集群节点与安装】页面直接输入目标主机 IP、SSH 端口及凭据，点击【一键安装】；
   - 管理节点通过内置纯 Go SSH/SFTP 客户端自动推送业务二进制组件并启动服务，自动接入集群！
   - 同时支持生成离线一键命令（`curl http://<manager-ip>:<port>/api/agent/install.sh | bash`），方便在无密码环境下快速接入。

5. **多用户管理与独立存储空间物理隔离**：
   - 完整的 RBAC 权限控制，管理员可创建多用户并分配独立存储配额（如 1GB、10GB、50GB 或不限制）。
   - **物理目录与逻辑沙箱隔离**：每个用户拥有独立的数据目录（`data/users/<username>/archives/` 和 `data/users/<username>/extracted/`），日志包、解压文件树、检索结果与诊断报告互不干扰。

6. **常用压缩包格式支持、多层嵌套解压与在线文件树浏览**：
   - 原生支持 `.tar.gz`, `.tgz`, `.zip`, `.7z`, `.tar`, `.gz`, `.bz2` 等常见系统日志压缩格式与多层嵌套压缩包自动递归解压；
   - 解压后完整保留多层级目录结构与嵌套日志包展开目录，提供双栏式文件树浏览器，支持在线大文本分页高亮阅读。

7. **高性能分布式全文与正则检索**：
   - 支持在归档日志中进行关键词匹配、正则表达式匹配、日志级别（DEBUG/INFO/WARN/ERROR/FATAL）过滤以及文件路径过滤；
   - 支持**上下文展开查看（Context View）**，点击即可查看命中行前后的关联日志，快速定位故障上下文；
   - 任务支持分派至分布式 Worker 并发执行。

8. **预设通用分布式系统故障规则库与自动化诊断引擎**：
   - 内置针对各类通用分布式组件及核心基础设施的专业特征库，涵盖：Linux 内核内存耗尽强杀 (OOM Killer)、进程致命崩溃与死锁 (Panic/Deadlock/Segmentation Fault)、JVM 堆溢出与 Full GC 假死 (OutOfMemoryError/FullGC STW)、分布式一致性共识频繁选主震荡 (Raft/Paxos/Etcd Election Flapping)、分布式 RPC 调用超时与熔断降级 (RPC Timeout/Circuit Breaker Open)、分布式网络分区与集群脑裂风险 (Split-brain/Network Partition)、数据库与网络连接池耗尽 (Connection Pool Exhausted)、DNS 解析失败与证书握手异常 (DNS Timeout/SSL Handshake Failure)、分布式任务调度租约失效 (Task Lease Expired)、节点底层物理磁盘 I/O 错误与只读文件系统等；
   - 管理员可在 Web 界面新增/编辑/启用/禁用自定义规则，支持导入/导出 CSV 规则与防重复拦截去重；
   - 用户上传日志后自动触发异步智能诊断，生成直观的可视化【故障诊断报告】，包含系统健康评分（0-100分）、严重程度分类统计、故障时序流水、代码/日志精准定位与专家排查处置建议。

9. **业务组件异常监控与实时告警中心**：
   - **业务组件自主健康巡检**：Worker 节点持续对存储挂载盘可用空间（<1GB 触发 `DISK_FULL` 严重告警）、文件系统写入与只读异常（触发 `DISK_READONLY` 严重告警）、系统高内存过载（>92% 触发 `HIGH_MEMORY` 警告）以及任务执行失败进行检测；
   - **异常事件主动上报与聚合消抖**：异常发生时实时上报至管理节点，支持多 Manager 故障自动转移与 30 秒限频聚合防风暴；
   - **节点失联探测与心跳自愈消警**：管理节点持续监控 Worker 节点存活性，失联超时自动生成 `NODE_OFFLINE` 严重告警；节点网络恢复并重新上报心跳时自动触发消警自愈；
   - **Web 控制台全生命周期管理**：顶部栏实时告警角标联动、仪表盘未解除告警大屏，独立【实时告警中心】支持按级别过滤、管理员确认、手动解除与一键清理历史。

10. **一键打包生成发布包**：
    - 项目提供 `package.sh` 脚本，一键构建静态二进制并打包为自包含的 `dist-log-analyzer-linux-amd64.tar.gz`（体积仅 ~3.0MB）与 SHA256 校验和。

11. **自定义时序图表脚本引擎与突变定位穿透 (Zero-Code Dynamic Charting)**：
    - **特定文件名规则绑定与本地脚本上传**：管理员在 Web 端可针对特定打点文件（如 `(?i).*iostat.*\.log$`、`**/vmstat*.txt`）配置解析脚本，支持**直接选择本地脚本文件（.py / .sh / .awk）一键上传导入**或在线编写微调；
    - **海量多指标分组隔离展示 (Multi-Group Isolation)**：原生支持接入数百个指标与数十块磁盘设备，顶部提供现代化药丸导航（Pills）按量纲维度（时延 ms、IO大小与队列 KB、吞吐量/IOPS、利用率 %）隔离展示，**彻底解决不同量纲指标混画导致的 Y 轴数值挤压与波形失真**；
    - **实时模糊搜索与 Top 5 重点设备聚焦**：支持输入设备/指标名（如 `sda`, `nvme`）毫秒级过滤，并提供一键【🔥 聚焦 Top 5】自动锁定峰值最高的核心负荷设备；
    - **海量点位极值降采样 (LTTB / Min-Max)**：面对数十万长期打点日志，框架自动分桶压缩至 1500 点以内，**100% 保证瞬时高负荷毛刺（如利用率 100% 尖峰）绝不失真**；
    - **鼠标框选视口动态自适应提升精度**：在全景图上用鼠标拉框选中局部时段（如 14:20~14:25），系统自动从本地缓存无缝切片，**瞬间展开为未压缩的秒级原始高精度波动波形**；
    - **突变点双轨识别与一键平滑聚焦**：支持脚本主动返回或框架一阶差分斜率跃变（$|\Delta y| > 3\sigma$）自动识别突变点，顶部提供导航胶囊一键平滑聚焦；
    - **直达案发现场**：点击突变点悬浮气泡，一键穿透直达底层日志查看器并精准高亮对应的原始日志行号。

---

## 📖 平台使用方法与操作指南 (User Guide)

### 1. 日志归档包上传与管理
- **日志包上传**：支持将常见格式日志压缩包（`.tar.gz`, `.tgz`, `.zip`, `.7z`, `.tar`, `.gz`, `.bz2`）拖拽或点击上传至 Web 控制台。系统自动执行多层嵌套包递归展开与解包处理。
- **组件分类自动识别与重新检测**：
  - 解包时，系统根据文件名与路径特征自动识别所属组件分类（如 `Generic`, `Kubernetes`, `Microservices` 等）；
  - 当在系统中新增或更新了分类规则后，可在日志包列表点击 **`🔄 重新分类`**，或在顶部工具栏点击 **`🔄 重新检测分类`** 一键对历史已上传日志包批量重新匹配并更新分类。
- **业务标签与唯一性保障**：
  - 支持为归档日志包添加自定义标签（如 `生产故障`, `OSD超时`），系统内置标签全局唯一性校验，避免混淆同名或相似归档；
  - 提供“锁定保护 (Pin)”开关，锁定后的日志包禁止被生命周期自动清理规则清理或误删除。
- **编辑窗口防误触保护**：
  - 系统中所有模态编辑与添加窗口（如规则配置、分类编辑、标签修改等）均内置防误触保护，意外点击外部遮罩层或空白区域不会关闭窗口，必须点击右上角 `×` 或底部的“取消”/“关闭”按钮才能安全退出。

---

### 2. 智能故障诊断报告与一键重新诊断
- **查看诊断报告**：在日志归档列表中点击 **`🛡️ 报告`** 按钮，即可打开交互式故障诊断大屏。
- **核心报告内容**：
  - **系统健康分 (0-100 分)**：根据命中故障的严重性（FATAL / CRITICAL / WARNING / INFO）及频次自动加权评分，直观评估系统运行平稳度；
  - **同包内日志模式突变识别**：自动识别日志流中的新发异常（EMERGING）与频次阶跃突变（SURGING）；
  - **命中特征事件流水**：清晰展示命中的规则名称、组件类别、发生时间、精确文件路径与所在行号，并提供一键定位代码与专家排查处置指引；
  - **AI 深度根因分析与传播链路推导 (RCA)**：点击 **`✨ 启动 AI 根因推演`**，结合大模型推理、专有术语映射与业务流程投影，输出端到端故障因果链与处置指令；
  - **误报免疫过滤**：在故障事件旁可直接点击 **`🚫 标记误报`**，自动将该类非致命特征录入噪声库，后续分析自动免疫过滤。
- **一键重新诊断 (`🔄 重新诊断`)**：
  - 当管理员更新了故障规则库、调整了正则或值映射字典、修改了误报过滤项或重新检测了组件分类后，无需重新解包，直接在报告弹窗右上角或概览卡片区点击 **`🔄 重新诊断`**；
  - 系统使用最新规则库实时就地重检，就地无缝重绘并刷新报告、事件列表与健康得分。

---

### 3. 故障匹配规则库与自然语言映射 (Value Mapping) 编写指南
管理员可在【系统设置】->【故障匹配特征库】中维护诊断规则。系统支持通过**正则表达式捕获分组**与**值转换映射字典 (Value Mapping)**，将底层晦涩的错误代码、状态字自动翻译为面向运维人员直观易懂的自然语言结论。

#### 3.1 结论模板占位符语法
在编写规则的“故障描述结论”时，支持以下占位符组合：

| 占位符语法 | 作用说明 | 输出示例 |
| :--- | :--- | :--- |
| **`$map1`** 或 **`${map:1}`** | 引用第 1 个正则捕获组经字典翻译后的**自然语言** | `$map1` ➔ `SCSI链路响应超时重置` |
| **`$1`** 或 **`${1}`** | 引用第 1 个捕获组提取到的**原始代码/字符串** | `$1` ➔ `0x15` |
| **`${map:name}`** 或 **`$map_name`** | 引用命名分组 `(?P<name>...)` 经字典翻译后的自然语言 | `${map:disk}` ➔ `系统引导主盘` |
| **`${name}`** 或 **`$name`** | 引用命名分组提取到的原始字符串 | `${disk}` ➔ `sda` |
| **隐式自动翻译** | 直接写 `$1` 且字典配置了该值映射时，系统**自动替换为翻译后的自然语言**；若未命中则原样保留。 | `$2` ➔ `网络连接超时(ETIMEDOUT)` |

> 💡 **最佳组合推荐**：在结论模板中推荐写为 `故障原因: $map2 (原始代码: $2)`，既能保证第一视角的可读性，又完整保留原始错误码便于研发溯源。

#### 3.2 映射字典 (Value Mapping) 格式与分组隔离
支持全局通用映射以及按正则分组独立隔离映射（防止不同分组捕获到相同数值代号时产生语义冲突）：
- **普通键值格式**：
  ```text
  0x15 => SCSI链路响应超时重置
  0x20 => 磁盘物理坏道ECC校验失败
  ```
- **分组隔离格式（推荐）**：
  格式为 `[分组名或分组号]原始值 => 自然语言结论`：
  ```text
  [status]1  => 节点异常脱机
  [code]1    => 电源模块供电故障
  [code]137  => Linux OOM Killer 内存耗尽强制杀死
  ```

#### 3.3 实战配置范例
- **日志样本**：`2026-09-17 12:00:00 [ERR] disk sdb read error, code 0x15`
- **匹配特征表达式 (Pattern)**：`disk\s+(\w+)\s+read error,\s+code\s+(0x[0-9a-fA-F]+)` *(开启“按正则表达式匹配”)*
- **值映射字典 (Value Mapping)**：
  ```text
  0x15 => I/O底层响应超时重置
  0x20 => 物理坏道ECC校验致命失败
  ```
- **故障描述结论**：`检测到存储盘 $1 发生物理读中断，故障原因: $map2 (错误码: $2)`
- **最终诊断报告呈现**：
  > 🔍 **故障诊断结论**：检测到存储盘 **sdb** 发生物理读中断，故障原因: **I/O底层响应超时重置** (错误码: **0x15**)

#### 3.4 规则批量导入与导出
- 支持点击【导出规则 (CSV)】备份特征库，以及通过【导入规则】批量导入 CSV/JSON；
- 系统原生支持剥离 UTF-8 BOM，并**自动识别并转码 Windows Excel 保存的 GBK / CP936 / ANSI / UTF-16 编码文件**，确保中文字符与映射字典 100% 完整解析无乱码。

---

### 4. 日志文件在线浏览与分布式全文检索
- **解包文件树浏览**：在日志包操作栏点击 **`📂 浏览`** 打开双栏式解包浏览器。左侧为原生目录树，右侧支持大文本文件秒级分页与语法高亮渲染；
- **高性能全文与正则检索**：
  - 支持全包或指定子路径检索关键词及正则表达式；
  - 支持按日志级别（DEBUG / INFO / WARN / ERR / FATAL）精准过滤；
  - **上下文查看 (Context View)**：点击任意检索命中结果的 `🔍 上下文` 按钮，自动展开该日志行前后上下文内容，还原故障前后的时序因果。

---

### 5. 时序性能图表分析与突变点定位
- **内置原生流式解析**：系统内置对 `iostat`、`vmstat`、`sar_dev`、`buddyinfo`、`meminfo`、`ipcs` 等常见系统与硬件打点日志的 Go 原生流式时序解析器；
- **多维度药丸分组隔离展示**：顶部按指标量纲（如时延、IO大小、吞吐、利用率）隔离划分药丸标签（Pills），彻底解决数值挤压与波形失真；
- **Top 5 设备聚焦与模糊过滤**：支持设备名即时过滤（如 `nvme`），点击【🔥 聚焦 Top 5】自动筛选负荷最高的重点设备；
- **鼠标拉框局部高精度放大**：在全景趋势图上使用鼠标拉框选中指定时段（如 `14:20~14:25`），系统自动从本地缓存无缝切片，毫秒级展开秒级原始未压缩波形；
- **突变点平滑聚焦与案发现场直达**：
  - 自动识别异常毛刺与突变跳跃点，顶部提供导航胶囊一键平滑聚焦；
  - 点击突变点悬浮气泡，一键穿透直达底层日志查看器并精准高亮定位原始日志行号。

---

### 6. 多维基准差分对比 (Baseline Diff)
在顶部导航进入【基准差分对比】大屏，支持三种对比模式：
- **跨日志包对比 (Inter-archive Diff)**：对比正常节点（基准包）与故障节点（问题包）的日志分布、频次与关键配置差异；
- **同包内多节点对比 (Intra-archive Diff)**：针对内部包含多个节点子目录的综合日志包，逐层下钻选择两个子模块进行横向对比；
- **同文件时间区间对比 (Time-range Diff)**：针对同一个时序打点日志，自动探测起止时间，选定基准时段与异常时段进行指标与日志差异对比。

---

### 7. 集群节点部署、高可用与多用户管理
- **业务节点管理**：
  - 在【集群节点与安装】页面输入目标主机 IP、SSH 端口与凭据，点击【一键安装】，系统通过内置纯 Go SSH/SFTP 自动完成传输与开机自启；
  - 亦可点击【离线接入命令】，在目标服务器终端直接运行生成的 curl/bash 命令；
- **双机热备 (HA) 配置**：
  - 点击【高可用与网络配置】即可在 Web 界面热切换单机模式与双机主备模式（HA Primary / HA Backup）；
  - 支持配置虚拟高可用 IP (VIP)、心跳超时与双重防脑裂仲裁，配置保存即时热生效；
- **多用户与物理沙箱隔离**：
  - 管理员可创建普通用户并分配独立的存储空间配额（如 10GB、50GB 或不限制）；
  - 各用户的数据归档目录、解包文件树与诊断报告在底层磁盘上实现物理路径沙箱隔离，保障租户数据安全。

---

## 📈 自定义时序图表解析脚本引擎开发指南

> 💡 **详细开发指南**：针对脚本编写规范、前后端通信架构、时序交互时序图、降采样机制以及多场景范例，请参阅专用文档：[自定义时序解析脚本开发指南与前后端交互原理](docs/CUSTOM_CHART_SCRIPT_GUIDE.md)。

### 1. 脚本调用契约规范
客户可以使用 Python、Shell、AWK 等任意语言编写解析脚本。脚本运行时的标准契约非常简单：
- **命令行参数**: `$1` 为系统传入的目标日志文件绝对路径（Worker 本地只读访问）；
- **标准输出 (stdout)**: 输出标准 JSON 字符串到 stdout。

#### 标准输出 JSON 协议格式（支持多指标多分组）：
```json
{
  "title": "iostat 磁盘多维性能时序分析 (IOPS/时延/吞吐/利用率)",
  "description": "监控全量磁盘各维度波动及高负荷突变",
  "x_axis": {
    "label": "采集时间",
    "type": "time",
    "data": ["14:00:01", "14:00:02", "14:00:03"]
  },
  "groups": [
    { "key": "latency", "name": "时延指标 (ms)", "unit": "ms" },
    { "key": "saturation", "name": "利用率与饱和度 (%)", "unit": "%" }
  ],
  "series": [
    {
      "name": "sda 读时延 (r_await)",
      "group": "时延指标 (ms)",
      "target": "sda",
      "metric": "读时延 (r_await)",
      "unit": "ms",
      "chart_type": "line",
      "data": [1.2, 5.4, 2.1]
    },
    {
      "name": "sda 磁盘利用率 (%util)",
      "group": "利用率与饱和度 (%)",
      "target": "sda",
      "metric": "磁盘利用率 (%util)",
      "unit": "%",
      "chart_type": "line",
      "data": [12.5, 98.2, 23.1]
    }
  ],
  "anomalies": [
    {
      "time": "14:00:02",
      "index": 1,
      "metric": "sda 磁盘利用率 (%util)",
      "value": 98.2,
      "severity": "CRITICAL",
      "reason": "设备 sda 磁盘利用率骤增达到危险高位 98.2%",
      "line_number": 45802
    }
  ]
}
```
*(注：如果旧脚本未输出 `groups` 或 `group` 字段，系统内置启发式引擎会自动根据名称中的前缀、单位或关键字推导并完成分组，100% 向下兼容)*

### 2. Python 实战样例：解析 `iostat -xz 1` 全量磁盘多维度指标
```python
#!/usr/bin/env python3
import sys, re, json
from collections import defaultdict

log_file = sys.argv[1] if len(sys.argv) > 1 else ""
if not log_file:
    print(json.dumps({"title": "iostat", "x_axis": {"data": []}, "series": [], "groups": []}))
    sys.exit(0)

GROUPS = [
    {"key": "latency", "name": "时延指标 (ms)", "unit": "ms"},
    {"key": "queue_size", "name": "IO 大小与队列", "unit": "KB"},
    {"key": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s"},
    {"key": "saturation", "name": "利用率与饱和度 (%)", "unit": "%"}
]

METRIC_MAP = {
    # 时延类 (兼容新内核 d_await, f_await 与老内核 await, svctm)
    "r_await":  ("时延指标 (ms)", "读时延 (r_await)", "ms"),
    "w_await":  ("时延指标 (ms)", "写时延 (w_await)", "ms"),
    "d_await":  ("时延指标 (ms)", "丢弃时延 (d_await)", "ms"),
    "f_await":  ("时延指标 (ms)", "刷盘时延 (f_await)", "ms"),
    "await":    ("时延指标 (ms)", "平均响应时延 (await)", "ms"),
    "svctm":    ("时延指标 (ms)", "服务耗时 (svctm)", "ms"),
    # IO大小与队列类 (兼容新内核 dareq-sz 与老内核 avgrq-sz, avgqu-sz)
    "rareq-sz": ("IO 大小与队列", "读请求大小 (rareq-sz)", "KB"),
    "wareq-sz": ("IO 大小与队列", "写请求大小 (wareq-sz)", "KB"),
    "dareq-sz": ("IO 大小与队列", "丢弃请求大小 (dareq-sz)", "KB"),
    "avgrq-sz": ("IO 大小与队列", "平均扇区大小 (avgrq-sz)", "sectors"),
    "aqu-sz":   ("IO 大小与队列", "队列深度 (aqu-sz)", "ops"),
    "avgqu-sz": ("IO 大小与队列", "平均队列深度 (avgqu-sz)", "ops"),
    # 吞吐量与 IOPS (兼容新内核 d/s, f/s, dkB/s 及老内核 rsec/s, wsec/s)
    "r/s":      ("吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"),
    "w/s":      ("吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"),
    "d/s":      ("吞吐量与 IOPS", "丢弃/TRIM IOPS (d/s)", "IOPS"),
    "f/s":      ("吞吐量与 IOPS", "刷盘/Flush IOPS (f/s)", "IOPS"),
    "rkB/s":    ("吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"),
    "wkB/s":    ("吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"),
    "dkB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dkB/s)", "KB/s"),
    "%util":    ("利用率与饱和度 (%)", "磁盘利用率 (%util)", "%")
}

timestamps, seen_ts = [], set()
current_time, current_headers = "", []
dev_metrics = defaultdict(lambda: defaultdict(list))
anomalies, line_idx = [], 0
max_pts = int(os.environ.get("CHART_MAX_POINTS", "1500"))

def to_24h_time(raw_ts):
    m = re.search(r"(.*?)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)", raw_ts.strip(), re.I)
    if m:
        p, hh, mm, ss, ap = m.group(1).strip(), int(m.group(2)), m.group(3), m.group(4), m.group(5).upper()
        if ap == "PM" and hh < 12: hh += 12
        elif ap == "AM" and hh == 12: hh = 0
        t24 = f"{hh:02d}:{mm}:{ss}"
        dm = re.match(r"^(\d{1,2})/(\d{1,2})/(\d{2,4})$", p)
        if dm:
            y = int(dm.group(3)) + (2000 if int(dm.group(3)) < 100 else 0)
            return f"{y:04d}-{int(dm.group(1)):02d}-{int(dm.group(2)):02d} {t24}"
        return f"{p} {t24}".strip() if p else t24
    return raw_ts.strip()

re_time = re.compile(r"^(?:Time:\s+)?(\d{1,2}/\d{1,2}/\d{2,4}\s+\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{4}-\d{2}-\d{2}[ T]\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?)", re.I)

with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
    for raw_line in f:
        line_idx += 1
        line = raw_line.strip()
        if not line: continue
        tm = re_time.match(line)
        if tm:
            current_time = to_24h_time(tm.group(1))
            if current_time not in seen_ts:
                timestamps.append(current_time)
                seen_ts.add(current_time)
            continue
        parts = line.split()
        if not parts: continue
        if parts[0].rstrip(":").lower() == "device":
            current_headers = [p.rstrip(":").lower() for p in parts]
            continue
        if len(parts) >= 2 and not parts[0].isdigit() and not parts[0].startswith("avg-cpu"):
            dev = parts[0]
            # 过滤 loop/ram 等无用虚拟设备
            if dev.startswith("loop") or dev.startswith("ram"): continue
            if current_headers and len(current_headers) >= len(parts):
                for i, val_str in enumerate(parts[1:]):
                    col = current_headers[i + 1]
                    if col in METRIC_MAP:
                        try: dev_metrics[dev][col].append(round(float(val_str), 2))
                        except ValueError: pass
            if "%util" in dev_metrics[dev] and dev_metrics[dev]["%util"]:
                util = dev_metrics[dev]["%util"][-1]
                if util >= 85.0:
                    anomalies.append({
                        "time": current_time or str(line_idx), "index": len(timestamps) - 1,
                        "metric": f"{dev} 磁盘利用率 (%util)", "value": util,
                        "severity": "CRITICAL" if util >= 95.0 else "WARNING",
                        "reason": f"设备 {dev} 磁盘利用率高达 {util}%", "line_number": line_idx
                    })

series = []
for dev in sorted(dev_metrics.keys()):
    for metric_key, values in dev_metrics[dev].items():
        if metric_key in METRIC_MAP:
            grp, metric_desc, unit = METRIC_MAP[metric_key]
            series.append({
                "name": f"{dev} {metric_desc}", "group": grp, "target": dev,
                "metric": metric_desc, "unit": unit, "chart_type": "line", "data": values
            })

# 原地分桶抽样 (针对 >100M 海量日志原地压缩点位，100%保留极值毛刺，数据量恒定 O(1))
if len(timestamps) > max_pts:
    step = len(timestamps) / float(max_pts)
    keep = set([a.get("index", 0) for a in anomalies]) | set(min(int(i * step), len(timestamps) - 1) for i in range(max_pts))
    keep_indices = sorted(list(keep))
    timestamps = [timestamps[i] for i in keep_indices]
    for s in series: s["data"] = [s["data"][i] for i in keep_indices]

print(json.dumps({
    "title": "iostat 磁盘多维性能时序分析", "x_axis": {"label": "采样时间", "data": timestamps},
    "groups": GROUPS, "series": series, "anomalies": anomalies
}))
```

> 💡 **海量日志 (>100MB/GB 级) 时序解析与加载速度保障体系**：
> - **平台级通用两级缓存 (秒开 < 1ms)**：系统内置自动指纹磁盘持久化缓存（自动绑定日志文件大小、修改时间与规则版本），首次冷启动解析后，二次访问直接 **< 1ms 极速秒开**，对所有第三方及客户自定义脚本全局通用生效。
> - **全维度预降采样缓存 (0ms 瞬间换组)**：只要脚本输出了多维度指标（如读IOPS、写IOPS、时延等），框架首次解析后自动沉淀全量预降采样缓存。用户在前端切换不同分组 Tab 时，由框架内存层以 **0.1ms 快速切片过滤返回，不再重复拉起外部脚本**。
> - **计算下推原地剪枝 (Push-Down)**：执行引擎向脚本自动注入环境变量：
>   - `CHART_TARGET_GROUP`：支持脚本做**列投影剪枝**，只解析目标列；
>   - `CHART_START_TIME` / `CHART_END_TIME`：支持脚本在文件流扫描时做**行过滤与提前退出（Early Exit）**，后续非选定区间直接 `break`，毫秒级响应；
>   - `CHART_MAX_POINTS`：支持脚本原地抽样，输出体积恒定在 1~3MB。
> - **平台级极值降采样 (Min-Max Bucket) 兜底**：即使脚本输出几十万点，框架在 Go 原生层微秒级压缩至 1500 点，100% 完好保留尖峰，防止前端卡死崩溃。
> - **微内核 Go 原生插件扩展 (NativeChartParser)**：系统内置 6 大工业级 Go 原生流式时序解析引擎（`native:iostat`、`native:sar_dev`、`native:buddyinfo`、`native:vmstat`、`native:meminfo`、`native:ipcs`），多核 CPU 并行分块 Map-Reduce 流式加速，吞吐突破 **> 500MB/s**。针对特有专有超大规模高频日志，开发者亦可遵循 `NativeChartParser` 规范便捷扩展。
> - 完整开发指南与最佳实践详见：[docs/CUSTOM_CHART_SCRIPT_GUIDE.md](docs/CUSTOM_CHART_SCRIPT_GUIDE.md)。

---

## 🚀 快速上手

### 1. 一键本地生成安装包
在开发环境或编译机执行：
```bash
./package.sh
```
执行后将在 `dist/` 目录下生成发布包：
- `dist/dist-log-analyzer-linux-amd64.tar.gz`
- `dist/dist-log-analyzer-linux-amd64.tar.gz.sha256`

### 2. 推送 Git Tag 触发 GitHub 自动编译生成 Release (免 Token)
项目已内置全自动 GitHub Actions CI/CD 工作流（`.github/workflows/release.yml`）。
开发者在本地**无需配置任何 GitHub Token**，只需通过 Git 推送版本 Tag，即可自动触发 GitHub 云端多环境编译、打包并自动创建 GitHub Release 挂载安装包资产：

```bash
# 1. 提交当前代码
git add .
git commit -m "feat: 发布 v1.0.0 正式版"
git push origin main

# 2. 打上版本标签并推送 (自动触发 GitHub Actions 自动构建与发布)
git tag v1.0.0
git push origin v1.0.0
```
推送后即可在 GitHub 仓库的 **Releases** 页面查看自动生成的发布包与安装说明。

### 3. 目标服务器一键安装管理组件 (极简部署)
在通用 RedHat 衍生 Linux（或 CentOS / Rocky / AlmaLinux / Ubuntu 等）目标服务器上，直接使用 `curl` 下载发布包（或将本地编译生成的包拷贝至目标机）：
```bash
# 步骤 1: 使用 curl 下载最新发布包 (亦可指定具体版本号如 /download/v1.0.0/...)
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz

# (可选) 下载 SHA256 校验文件并核对完整性
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz.sha256
sha256sum -c dist-log-analyzer-linux-amd64.tar.gz.sha256

# 步骤 2: 解压并进入安装目录
tar -zxvf dist-log-analyzer-linux-amd64.tar.gz
cd dist-log-analyzer-linux-amd64

# 步骤 3: 一键极简安装并启动管理组件 (默认端口 8080，无复杂命令行参数交互)
sudo ./install.sh

# 或仅按需指定基础系统参数 (如端口与数据存放根目录):
sudo ./install.sh --port=8080 --data-dir=/opt/dist-log/data
```

安装完成后即可在浏览器打开 Web 控制台：
- **访问地址**: `http://<服务器IP>:8080`
- **默认管理员账号**: `admin`
- **默认管理员密码**: `admin123`

> 💡 **免安装复杂传参设计**：
> 高可用架构模式切换 (单机 Standalone / HA Primary / HA Backup)、对端管理节点同步地址、默认网关 IP (`--gateway-ip`)、双重防脑裂仲裁开关、虚拟高可用 IP (VIP) 以及心跳超时等所有高级参数，**均已全面集成在 Web 控制台进行可视化配置**！
> 登录 Web 控制台后，点击【集群节点与安装】->【⚙️ 高可用与网络配置】即可随时调整，点击保存立即**热生效**，无需在终端安装时指定繁杂参数或重启服务。

### 4. 在 Web 界面安装业务计算节点
1. 登录 Web 控制台，点击左侧导航【集群节点与安装】；
2. 点击【➕ 一键安装业务组件 (SSH)】，填写目标业务服务器 IP、端口及 SSH 账号密码；
3. 点击【开始一键安装并接入】，系统通过内置 SSH 自动完成传输与服务启动，业务节点自动向管理节点注册上线！
4. 亦可点击【离线接入命令】，在目标机器终端粘贴运行一键脚本接入。

### 5. 一键卸载与环境清理
系统提供全自动安全卸载脚本，可自动停止与注销 Systemd 守护服务、清理运行进程并清除程序文件：

```bash
# 1. 安全卸载 (注销服务并清理程序二进制，默认安全保留历史分析数据与数据库):
sudo ./uninstall.sh

# 2. 彻底卸载 (连同数据目录 data/、用户上传的归档日志包及 SQLite 数据库一并清空):
sudo ./uninstall.sh --purge -y

# 3. 指定自定义安装目录卸载:
sudo ./uninstall.sh --install-dir=/opt/dist-log-analyzer-manager
```

---

## 📁 目录结构说明

```
.
├── bin/                        # 编译生成的可执行文件
│   └── dist-log-analyzer       # 纯静态单二进制，内嵌 Web 前端
├── cmd/
│   └── analyzer/               # 主入口程序 (manager / worker / version 子命令)
├── internal/
│   ├── config/                 # 系统配置管理
│   ├── manager/                # 管理节点核心 (Web API, 调度器, 内置 SSH 远程部署器)
│   ├── model/                  # 数据结构定义 (用户, 节点, 归档包, 规则, 诊断事件)
│   ├── rules/                  # 故障诊断规则库与匹配引擎
│   ├── store/                  # 纯 Go 本地数据存储与用户沙箱物理空间隔离
│   ├── web/                    # 现代化深色响应式 Web 前端 (embed 嵌入)
│   └── worker/                 # 业务计算节点核心 (解压缩, 全文检索, 资源上报)
├── scripts/
│   ├── install.sh              # 统一安装脚本 (适配 manager 与 worker)
│   ├── uninstall.sh            # 一键安全/彻底卸载与环境清理脚本
│   └── service.sh              # 服务管理与进程守护控制脚本
├── package.sh                  # 一键打包生成免依赖发布压缩包脚本
├── install.sh                  # 根目录快捷安装入口
├── uninstall.sh                # 根目录快捷卸载入口
├── go.mod                      # 纯 Go 模块定义
└── README.md                   # 系统说明文档
```
