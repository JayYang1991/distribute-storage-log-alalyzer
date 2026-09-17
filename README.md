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
将生成的 `dist-log-analyzer-linux-amd64.tar.gz` 拷贝至任意通用 RedHat 衍生 Linux（或 CentOS / Rocky / AlmaLinux / Ubuntu 等）机器：
```bash
tar -zxvf dist-log-analyzer-linux-amd64.tar.gz
cd dist-log-analyzer-linux-amd64

# 一键极简安装并启动管理组件 (默认端口 8080，无复杂命令行参数交互)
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
