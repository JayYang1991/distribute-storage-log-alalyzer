# 分布式系统日志分析系统 (Distributed System Log Analyzer)

一套专为分布式系统（涵盖分布式存储、分布式计算、共识协调服务以及通用 Linux 基础设施）设计的高性能日志分析、时序图表定位与多智能体（Multi-Agent）协同诊断平台。

> **首次使用 Web 控制台？** 请阅读[完整用户操作指南（含 73 张交互截图）](docs/USER_GUIDE.md)，按步骤完成日志上传、全文检索、交互式性能图表、AI 根因推演与多 Agent 专家协同排查。

---

## 1、快速开始 (Quick Start)

系统采用纯 Go 语言静态编译（`CGO_ENABLED=0`，目标 `linux/amd64`），Web 前端静态资源通过 `embed.FS` 深度内嵌至单一可执行文件中。**零外部依赖、脱离系统 glibc 限制**，无需预装 Python、Node.js、Java、Docker、Elasticsearch 或外部数据库，在 RHEL / CentOS 7/8/9、Rocky Linux、AlmaLinux、Ubuntu、Debian 等任何主流 Linux 环境下解压即可直接运行。

### 1.1 下载发布包与环境准备

在目标主机上下载最新预编译二进制发布包并校验完整性：

```bash
# 1. 下载最新发布压缩包 (支持指定版本号 release)
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz

# 2. (可选) 下载 SHA256 校验文件并核对
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz.sha256
sha256sum -c dist-log-analyzer-linux-amd64.tar.gz.sha256

# 3. 解压并进入工作目录
tar -zxvf dist-log-analyzer-linux-amd64.tar.gz
cd dist-log-analyzer-linux-amd64
```

---

### 1.2 管理组件 (Manager) 部署

管理组件提供现代化响应式 Web 控制台、多租户 RBAC 权限体系、任务分派调度、故障匹配引擎、多 Agent 协作工作台及客户端目标模型 API 透传。

#### 方案 A：单机极简体验部署 (推荐用于 POC 与本地调试)

```bash
# 默认安装至 /opt/dist-log-analyzer，数据目录位于 /opt/dist-log-analyzer/data
sudo ./install.sh
```

开发调试环境下亦可使用源码直接启动：
```bash
go run ./cmd/analyzer manager --host=0.0.0.0 --port=8080 --data-dir=./data
```

#### 方案 B：独立数据盘部署 (生产环境强烈推荐 ⭐️)

为彻底避免元数据（BoltDB）与海量解压日志将操作系统根分区写满导致主机宕机，系统支持指定独立物理块设备：

```bash
# 指定独立物理盘并自动格式化（自动探测 UUID，解耦 /etc/fstab，开机安全挂载至 /data/dist-log-manager）
sudo ./install.sh --disk=/dev/sdb --format --fstype=ext4 --port=8080
```

#### 方案 C：双机主备高可用 (Active-Standby HA) 部署 (企业级生产环境 ⭐️⭐️)

系统原生支持两台管理节点的主备高可用（1 主 1 备），依托 BoltDB 在线事务快照同步与双重仲裁机制，实现秒级平滑故障转移：

- **主节点 (Node A)**: `192.168.1.10`
- **备节点 (Node B)**: `192.168.1.11`
- **虚拟高可用 IP (VIP)**: `192.168.1.200/24`（可选，供前端与客户端统一访问）

```bash
# 1. 在 Node A 上部署主管理节点 (Primary)
sudo ./install.sh --role=manager \
  --ha-mode=primary \
  --peer-url=http://192.168.1.11:8080 \
  --vip=192.168.1.200/24 \
  --disk=/dev/sdb --format

# 2. 在 Node B 上部署备管理节点 (Backup)
sudo ./install.sh --role=manager \
  --ha-mode=backup \
  --peer-url=http://192.168.1.10:8080 \
  --vip=192.168.1.200/24 \
  --disk=/dev/sdb --format
```

> 🛡️ **高可用安全设计**：
> 1. **双重防脑裂仲裁**：心跳中断时自动结合网关连通性探活与在线 Worker 节点多数派仲裁，网络孤岛节点主动禁止提主，杜绝双主脑裂；
> 2. **Standby 备机登录放行**：备机处于 Standby 状态时放行管理员登录巡检，对所有配置写入操作自动返回 `421 Misdirected Request` 实施严格写保护；
> 3. **解耦 `/etc/fstab`**：坚决不修改宿主机 `/etc/fstab`，底层设备异常离线时不阻塞操作系统开机；基于磁盘稳定 `UUID=` 动态探测就绪状态。

---

### 1.3 业务分析计算节点 (Worker) 部署

Worker 节点负责海量日志解压、全文检索、时序指标流式解析与图表生成。为保障计算与存储安全，Worker **强制要求**使用独立数据盘。

#### 命令行快速安装

```bash
# 单盘部署: 指定一块独立物理数据盘并自动格式化
sudo ./install.sh --role=worker --manager-url=http://192.168.1.200:8080 --disk=/dev/sdb --format

# 多盘隔离部署: 自动为每块盘拉起独立的隔离 Worker 进程实例
sudo ./install.sh --role=worker --manager-url=http://192.168.1.200:8080 --disk=/dev/sdb,/dev/sdc --format
```

#### Web 控制台远程一键推送安装 (免手动登录 Worker)

1. 登录 Manager Web 控制台，进入【集群节点】页面；
2. 点击【➕ 一键安装业务组件 (SSH)】，输入目标服务器 IP、SSH 端口及账号凭据；
3. 点击【开始一键安装并接入】，管理节点将通过内置纯 Go SSH/SFTP 自动下发安装包、启动服务并纳管。

---

### 1.4 跨平台宿主机 Agent 客户端 (`agent-cli`) 接入

`agent-cli` 是独立跨平台（Linux/Windows amd64 & arm64）常驻守护进程。它部署在分析师或运维工程师的工作站/边缘宿主机上，负责本地执行器（OpenCode、Claude Code、Codex CLI、通用命令行或本地/私网模型 API）的注册、按需下载日志片段、执行只读沙箱工具调用并回传诊断结果。

```bash
# 1. 编译或下载 agent-cli 发行包 (产物位于 dist/agent-cli/)
bash tools/build_agent_cli.sh

# 2. 客户端极简初始化 (指向 Manager 地址，无需手动配置 Token)
./agent-cli init --manager-url http://192.168.1.200:8080 --config ./config.json

# 3. 启动守护进程发起接入注册
./agent-cli daemon start --config ./config.json
```

4. **管理员一键批准**：登录 Manager 控制台「规则与引擎中心 → Agent 专家配置 → 执行环境」，在列表中核对并点击【批准】。Manager 自动生成安全 Token 并下发写入客户端 `config.json`，完成自动化鉴权与心跳接入。

---

### 1.5 访问控制台与常规使用

在浏览器打开 Web 控制台：
- **访问地址**: `http://<服务器IP或VIP>:8080`
- **默认管理员账号**: `admin`
- **默认管理员密码**: `admin123`

```
┌────────────────────────────────────────────────────────────────────────┐
│                        Web 控制台常用功能流转                          │
├─────────────────┬──────────────────┬─────────────────┬─────────────────┤
│ 1. 归档日志包   │ 2. 交互式诊断    │ 3. 性能图表     │ 4. 多 Agent     │
│ 拖拽上传压缩包  │ 查看 0-100 健康分│ 查看 iostat/    │ 组建专业小队，  │
│ 自动递归解压    │ 异常模式突变     │ sar 多量纲趋势  │ 任务分诊并下发  │
│ 在线双栏文件树  │ 误报白名单过滤   │ 毫秒级突变穿透  │ 固化标准并验收  │
└─────────────────┴──────────────────┴─────────────────┴─────────────────┘
```

---

## 2、系统架构和关键代码结构

### 2.1 整体系统架构

本项目采用 **Manager–Worker 主从分布式计算 + 跨平台宿主机 Agent 客户端 + 双机高可用 HA** 拓扑，实现管控、高吞吐分析计算与本地大模型执行能力的全面解耦：

```
                           +---------------------------------------------+
                           |           Web 浏览器 / 运维工程师           |
                           +---------------------------------------------+
                                                  │
                                      HTTP/WebSocket / 8080
                                                  │
                                                  ▼
                        +---------------------------------------------------+
                        |         Manager 集群 (Active-Standby HA)          |
                        |  +--------------------+   +--------------------+  |
                        |  | Primary 管理节点   |===| Backup 备用节点    |  |
                        |  | (HTTP API/Web/调度)|   | (只读巡检/421拦截) |  |
                        |  +--------------------+   +--------------------+  |
                        |           ▲                    ▲                  |
                        |           │ 双重防脑裂仲裁机制 │ (bbolt快照同步)  |
                        +-----------┼────────────────────┼------------------+
                                    │                    │
              Heartbeat / 任务分派  │                    │ Heartbeat / 任务分派
                                    ▼                    ▼
+----------------------------------------+   +---------------------------------------+
|        Worker 节点集群 (计算层)        |   |       Agent-CLI 客户端 (执行层)       |
|                                        |   |                                       |
|  * 多层嵌套解压引擎 (内置+定制脚本沙箱)|   |  * 宿主机常驻守护进程 (Linux/Windows) |
|  * 流式时序打点解析 (iostat/vmstat)    |   |  * 外部 CLI: OpenCode / Claude / Codex|
|  * 内存极值降采样 (LTTB/Min-Max)       |   |  * 本地执行器沙箱与进程树生命周期监管 |
|  * 分布式全文/正则高并发检索           |   |  * 按需调用 Manager 只读诊断工具网关  |
|  * 磁盘挂载看门狗 (UUID 动态探测)      |   |  * 支持消息反向代理中转 (Relay 模式)  |
+----------------------------------------+   +---------------------------------------+
```

#### 关键架构特性设计：
1. **控制面与计算面彻底分离**：Manager 仅负责任务状态机、元数据维护、协同编排与控制台响应；高耗 CPU 与 I/O 的解压缩、正则全文搜索由 Worker 水平扩展承载。无 Worker 时 Manager 自动回退为本地引擎自闭环运行。
2. **多租户与数据物理沙箱隔离**：内置细粒度 RBAC 权限体系。每个用户在底层文件系统上拥有独立的数据沙箱目录（`data/users/<username>/archives/` 与 `extracted/`），日志包、解压文件树、检索缓存及诊断结果物理隔离。
3. **安全只读工具网关 (Tool Catalog)**：Agent 在排查过程中只能调用由 Manager 授权的只读诊断工具（如 `search_logs`、`read_log_context`、`list_archive_files` 等），严禁接触宿主机 root 命令，严格实施路径越界与敏感文件拦截。
4. **组件文件白名单契约 (File Access Boundary)**：针对业务日志包定义组件级（如 `osd`、`mon`、`network`）文件访问通配规则（`include` / `exclude`），组件专家与动态小队仅能探查授权范围内的文件，消除越权泄密隐患。

---

### 2.2 关键代码结构与模块职责映射

仓库遵循严谨的 Go 模块化工程布局，核心代码结构如下：

```
.
├── cmd/
│   ├── analyzer/                  # 主程序 CLI 入口 (子命令: manager / worker / version)
│   ├── agent-cli/                 # 跨平台宿主机 Agent 客户端独立 CLI 入口
│   └── agy-bridge/                # 本地环境桥接与兼容层辅助工具
├── internal/
│   ├── manager/                   # 管理节点控制面核心
│   │   ├── api_*.go               # RESTful API 路由实现 (认证, 归档, 规则, 节点, HA, 小队等)
│   │   ├── ha_manager.go          # 双机主备高可用状态机、VIP漂移与在线 bbolt 快照同步
│   │   ├── ha_quorum.go           # 防脑裂双重仲裁引擎 (默认网关探活 + Worker 多数派裁决)
│   │   ├── scheduler.go           # 分布式任务调度器 (FIFO, 优先级, 节点健康评分与负载均衡)
│   │   └── ssh_deployer.go        # 纯 Go 实现的 SSH/SFTP 远程 Worker 一键部署引擎
│   ├── worker/                    # 业务计算节点引擎
│   │   ├── extractor.go           # 多格式压缩包解压与多层递归展开引擎
│   │   ├── custom_extract_runner.go# 定制解压脚本微内核沙箱 (Zip-Slip 防御, 符号链接逃逸审计)
│   │   ├── searcher.go            # 高性能分布式全文与正则检索引擎 (支持上下文行展开)
│   │   ├── parser_*.go            # 系统打点时序解析器 (iostat, vmstat, sar, buddyinfo 等)
│   │   ├── perf_flamegraph.go     # Linux perf 火焰图与冰柱图数据生成转换引擎
│   │   └── disk_watcher.go        # Worker 存储盘空间/只读异常巡检与动态挂载看门狗
│   ├── diagnosis/                 # 多 Agent 协同诊断与专家小队编排核心
│   │   ├── engine.go              # 多 Agent 编排流水线、SRE 自动分诊与阶段状态机
│   │   ├── blackboard.go          # 专家黑板协作系统 (跨角色论证与假说收敛)
│   │   ├── discussion.go          # 持久化讨论流管理与阶段成果交付归档
│   │   ├── evidence_gate.go       # 反幻觉物理证据门禁与因果时序验证契约
│   │   ├── acceptance.go          # 自动生成/固化验收标准与闭环验收审查引擎
│   │   └── squad_scheduler.go     # 小队任务树调度、DAG 依赖图解析与动态分派
│   ├── diagnosisclient/           # 宿主机 Agent-CLI 客户端运行时核心
│   │   ├── client.go              # 客户端轮询、任务领取 (Claim)、租约心跳与结果提交
│   │   ├── process_lifecycle.go   # 跨平台子进程树生命周期监管与孤儿进程看门狗
│   │   ├── executor_opencode.go   # OpenCode CLI 驱动适配器
│   │   ├── executor_claude.go     # Claude Code CLI 驱动适配器
│   │   ├── executor_codex.go      # Codex CLI 驱动适配器
│   │   ├── executor_command.go    # 通用 JSON 命令行进程适配器 (支持会话恢复与宏替换)
│   │   └── forwarder.go           # 客户端反向消息中转代理服务 (Relay Forwarder)
│   ├── diagnostictools/           # 受控只读诊断工具注册目录 (Catalog) 与权限校验
│   ├── ai/                        # AI 智能分析与大模型集成
│   │   ├── client.go              # 大模型统一客户端 (兼容 OpenAI/Claude/Gemini/Ollama)
│   │   ├── context_cache.go       # 会话上下文自动压缩与增量缓存管理器
│   │   ├── single_file_rca.go     # 单文件深度根因推演与故障传播链分析
│   │   └── copilot.go             # 归档级交互式 Copilot 对话引擎
│   ├── agentcli/                  # Agent-CLI 配置管理、系统服务 (Systemd/Windows Service) 封装
│   ├── rules/                     # 故障特征库与正则捕获匹配引擎 (含 Value Mapping 自然语言转换)
│   ├── indexer/                   # 日志时间戳索引与二分快速检索模块
│   ├── logdata/                   # 误报消噪白名单规则引擎 (Noise Shield)
│   ├── store/                     # 基于 bbolt 的嵌入式持久化存储层与用户目录沙箱
│   ├── model/                     # 全局核心数据结构定义 (用户, 任务, 归档, 规则, 小队, 凭据等)
│   ├── config/                    # 系统配置加载与持久化
│   ├── diskutil/                  # 跨平台通用磁盘工具包 (UUID识别, 防呆校验, 安全挂载)
│   ├── console/                   # 带标准 UTC 时间戳的控制台高可靠日志输出组件
│   └── web/                       # 现代化前端静态资源嵌入 (embed.FS) 与测试入口
│       ├── static/                # 单页面应用 (SPA) 资源 (HTML, CSS, 模块化 JavaScript)
│       │   └── js/modules/        # 模块化脚本 (multi_agent.js, squads.js, ai.js, charts.js 等)
│       └── js_syntax_test.go      # 前端 JavaScript 静态语法与交互回归自动化测试挂载入口
├── tools/
│   ├── logkb/                     # 独立 Go 子模块: 日志知识库构建器与向量特征提取引擎
│   ├── js_linter/check_js.js      # 前端 JS 严格语法检查器 (严禁未声明变量与跨文件失效引用)
│   ├── js_tests/                  # 前端核心业务逻辑与交互行为自动化看护测试集
│   ├── build_agent_cli.sh         # 跨平台 (Linux/Win amd64/arm64) agent-cli 构建打包脚本
│   └── build_logkb.sh             # 独立子模块 logkb 构建与测试脚本
├── scripts/                       # 生产运维脚本库 (安装, 卸载, 启停, 服务托管, agent-cli 自启)
├── package.sh                     # 发布包一键静态编译打包脚本
└── docs/                          # 架构设计、特性协议与用户手册维护目录
```

---

## 3、最佳实践介绍 (Best Practices)

为保障多智能体诊断系统具备**高排查精度、低 Token 消耗、强抗幻觉能力且不发生死锁或发散**，平台推行“方法论 (Skill) - 角色专精 (Agent) - 动态编排 (Squad) - 领域底座 (Knowledge Base)”四层解耦最佳实践：

```
┌──────────────────────────────────────────────────────────────────────────────────┐
│ 1. 共享技能层 (Shared Skills)   : 沉淀标准排查流程与判定依据，与具体人员名单解耦 │
├──────────────────────────────────────────────────────────────────────────────────┤
│ 2. 角色专精层 (Agent Roles)     : 专精特定技术栈，遵循受控工具与严格反幻觉证据链 │
├──────────────────────────────────────────────────────────────────────────────────┤
│ 3. 动态小队层 (Squad Leader)    : 依据花名册动态槽位匹配，按故障差异化分派与验收 │
├──────────────────────────────────────────────────────────────────────────────────┤
│ 4. 领域底座层 (Knowledge Base)  : 专有术语词典 + 误报消噪白名单 + LogKB 源码卡片 │
└──────────────────────────────────────────────────────────────────────────────────┘
```

---

### 3.1 Agent 编写最佳实践

#### 设计原则
1. **职责高度聚焦**：单个 Agent 只聚焦单一专业领域（如 Linux 内核、分布式存储、网络通信、共识协调）。切忌将所有领域的排查要求混杂在同一个 Agent 中。
2. **严格反幻觉与物理证据链契约**：严禁凭空臆测或主观假设。Agent 输出的每个诊断事实和结论，必须基于只读工具查询到的**日志文件相对路径、起始行号与原始日志片段**。
3. **禁止伪依赖与违规越权**：平台向 Agent 提供受控的只读诊断工具网关（`search_logs`、`read_log_context` 等）。严禁在 Prompt 中要求 Agent 执行宿主机 `reboot`、`fdisk`、`smartctl` 等非受控破坏性命令。

#### 生产级范例 1：`os-expert` (操作系统与 Linux 内核专家)
```text
你是分布式系统中的顶级操作系统与 Linux 内核专家。

【核心职责】
负责分析宿主机操作系统层面的致命故障，涵盖：Kernel Panic、OOM Killer、CPU 软硬死锁 (Soft/Hard Lockup)、RCU Stalls、内存严重碎片化、硬件 MCE 机器检查异常以及系统级看门狗超时。

【工作规范与证据要求】
1. 重点检索 /var/log/dmesg、/var/log/messages、syslog 以及 sar/vmstat 打点文件；
2. 必须遵循证据链契约，仅通过系统提供的只读工具 (search_logs, read_log_context, list_archive_files) 获取数据；
3. 输出结论必须明确包含：引发故障的进程名称、触发时的系统内存/CPU上下文、精准代码调用栈及对应日志文件的行号；
4. 严禁主观推论，若未找到直接崩溃日志，应如实陈述已排查范围并标记为排除结论。
```

#### 生产级范例 2：`storage-expert` (分布式存储与底层 I/O 专家)
```text
你是分布式存储系统（Ceph、TiKV、RocksDB、本地文件系统）与块设备 I/O 故障排查专家。

【核心职责】
负责诊断存储守护进程崩溃、磁盘 I/O 卡死 (Hang)、SCSI 命令超时重置、文件系统只读 (Read-Only Remount)、物理坏道 ECC 校验错误以及分布式存储慢请求 (Slow Requests)。

【工作规范与证据要求】
1. 重点分析存储引擎日志、内核底层 block/scsi 报错及 iostat 时序打点日志；
2. 必须核验时间因果关系：先有底层硬件 I/O 尖峰/卡死，还是先有存储上层服务心跳断绝；
3. 交付结论中必须明确指出：受损盘符（如 /dev/sdb）、故障 OSD/节点 ID、SCSI 错误代码及对应的日志行号。
```

#### 生产级范例 3：`network-expert` (网络通信与分布式共识专家)
```text
你是分布式集群网络基础设施与共识协议（Raft / Paxos / etcd）专家。

【核心职责】
负责诊断网络丢包震荡、TCP 连接重置/超时、网卡链路协商降速、分布式选主频繁震荡 (Election Thrashing)、网络分区 (Split-Brain) 与 RPC 熔断超时。

【工作规范与证据要求】
1. 重点检索网络服务日志、sar_net 打点、sysctl 网络丢包打点与内核 net 告警；
2. 分析共识组 Heartbeat 超时记录，绘制主节点租约失效的时序因果链；
3. 交付结论必须给出：丢包源/目的 IP、发生网络异常的时间窗、受影响的共识选举 Term 号与日志证据行号。
```

> 💡 **AI 辅助设计与审核机制**：
> 在控制台编辑 Agent 时，可使用内置的 **AI 生成职责与能力**。系统将拉起“Agent 设计专家”与“Agent 审核专家”进行最多 5 轮自洽审查，自动校正职责重叠与伪依赖问题后再回填表单。

---

### 3.2 Skill 编写最佳实践

#### 设计原则
1. **方法论与人员名单解耦**：Skill 是标准化的排查操作指南（SOP）和判定规则，**严禁在 Skill 正文中写死具体 Agent ID 或指派对象**。同一个 Skill 可以被不同的专职 Agent 共同继承复用。
2. **结构化契约与因果反证**：包含明确的“判定分类标准”、“强制排查顺序”与“因果反证步骤”，杜绝泛泛而谈。
3. **客户端自动挂载**：在创建共享 Skill 时，`agent-cli` 会在拉起本地 CLI 时自动将 `SKILL.md` 与附属检查清单注入隔离沙箱目录（`.agents/skills/<id>/`），外部模型可原生读取。

#### 生产级范例 1：`skill-os-crash-triage` (系统崩溃与宕机分诊排查指南)
```markdown
# 技能名称: 系统崩溃与内核故障分诊排查指南 (skill-os-crash-triage)
# 适用场景: 操作系统死机、Kernel Panic、OOM Killer、软死锁 (Soft Lockup)、硬件 MCE 异常

## 1. 故障判定与分类依据
- **Kernel Panic**: 日志明确包含 `Kernel panic - not syncing`、`Call Trace:` 或内核 BUG 宏触发；
- **OOM Killer**: 日志包含 `Out of memory: Kill process`、`invoked oom-killer`、`total-vm:`；
- **CPU 软死锁/挂死**: 日志包含 `watchdog: BUG: soft lockup - CPU#` 或 `rcu_sched detected stalls`。

## 2. 诊断排查必须执行的步骤
1. **初发时间点定位**: 调用 `search_logs` 全局匹配上述核心关键词，记录异常首发的绝对时间戳；
2. **上下文深度还原**: 调用 `read_log_context` 获取首发日志前 50 行与后 100 行，提取完整的寄存器状态 (RIP/RSP)、触发时的当前任务进程名称及 PID；
3. **因果与反证核实**:
   - 若怀疑为硬件致命损坏，核验系统时间线前后是否存在 `mce: [Hardware Error]` 或 PCIe AER 报错；
   - 若怀疑为内存不足，核验 `/proc/meminfo` 或打点日志中可用内存与 Cache 回收趋势。

## 3. 输出报告必须包含的要素
- **精准证据**: 提供崩溃发生的具体日志文件路径、起始行号与原始日志摘录；
- **根因判定**: 明确区分直接诱因（Direct Trigger）与系统深层根因（Root Cause）；
- **参数修复建议**: 明确给出针对性内核调优参数（如 `vm.min_free_kbytes`、`panic_on_oops`）或补丁版本。
```

#### 生产级范例 2：`skill-io-hang-investigation` (存储 I/O 挂死与慢请求排查指南)
```markdown
# 技能名称: 存储 I/O 挂死与慢请求排查指南 (skill-io-hang-investigation)
# 适用场景: 磁盘 I/O 读写卡死、SCSI 命令重置、文件系统只读、分布式慢请求告警

## 1. 判定标准与特征提取
- **SCSI / 块设备重置**: 日志中出现 `task abort: host ...`、`resetting link`、`blk_update_request: I/O error`；
- **文件系统保护性降级**: 日志出现 `Remounting filesystem read-only`、`XFS_FSHUTDOWN`、`EXT4-fs error`；
- **时序突变**: iostat 中目标设备读写时延持续突破 1000ms 且利用率持续逼近 100%。

## 2. 诊断排查执行步骤
1. **受损设备识别**: 使用 `search_logs` 搜索 `I/O error` 或 `timeout`，定位异常盘符（如 `sdX`、`nvmeXn1`）；
2. **时序交叉验证**: 查询系统打点数据，确认高时延出现的起始点与上层存储慢请求日志的开始时间是否重合（容差窗口 ≤ 3 秒）；
3. **排他性反证**: 检查同节点其他磁盘是否存在类似异常；若仅单个磁盘出现，判定为单盘物理亚健康；若全部磁盘同时异常，反向核查 HBA 卡或供电模块日志。

## 3. 输出要求
- 输出受损磁盘物理标识、受影响的时间窗口、关联的存储 OSD 节点号及处置建议（如下线更换、固件升级）。
```

---

### 3.3 小队职责编写 (Squad Instructions) 最佳实践

#### 设计原则
1. **总指挥 (Incident Commander) 定位**：小队队长是调度与质检枢纽，负责分解任务、分派子任务并把控最终交付质量。
2. **与成员花名册解耦（动态能力槽位匹配）**：**严禁在小队 Instructions 中写死成员 Agent ID**！小队运行时会动态注入 `task.squad.members` 花名册，队长根据成员的名称和职责描述，将任务动态映射至对应的**领域能力槽位（Domain Slots）**。
3. **按故障场景差异化分派**：
   - **单点明确故障**：采用“单兵定向唤醒”，仅指派单一领域专家，避免无脑全员拉起耗尽 Token；
   - **复杂疑难故障**：采用两阶段或多阶段 **DAG 依赖拓扑（`depends_on`）** 分步推进。
4. **两阶段收敛与自动验收门禁**：
   - 首次交互必须调用 `workflow_action: plan` 固化验收标准清单（`acceptance_criteria`）；
   - 执行阶段使用 `workflow_action: dispatch` 分派任务；
   - 最终交付时必须使用 `workflow_action: complete`，并逐项填报对固化标准的核验结果（`acceptance_checks`）和证据支撑。

#### 生产级小队调度规则 (Squad Instructions) 模板

在「规则与引擎中心 → Agent 专家配置 → 小队与任务」中编辑小队时填入：

```markdown
你是本诊断小队的总指挥（Incident Commander），负责故障分诊、任务派发与最终验收。
你必须基于当前小队注入的成员花名册（task.squad.members），按故障场景采取差异化动态调度策略：

### 1. 动态能力槽位匹配原则 (Dynamic Capability Matching)
不得硬编码具体 Agent ID，依据 task.squad.members 中的 name 与 instructions 动态提取目标 ID：
- 【系统层槽位】: 匹配名称或职责包含“操作系统/内核/系统资源/OS/Kernel”的专家；
- 【存储层槽位】: 匹配名称或职责包含“存储/文件系统/磁盘/IO/SCSI”的专家；
- 【网络层槽位】: 匹配名称或职责包含“网络/RPC/连接/心跳”的专家。

### 2. 故障场景分诊与指派矩阵 (Dispatch Matrix)
- 【场景 A：明确的系统崩溃与内核宕机 (Crash / Panic / OOM)】
  * 判定依据: 用户描述或日志明确包含死机、Panic、软死锁、OOM Killer。
  * 调度策略: 仅指派单任务给【系统层槽位】专家，严禁唤醒其他无关专家，节约算力并减少噪音。
  * 任务要求: 靶向定位崩溃时刻的调用栈、触发进程与日志行号，提供参数规避建议。

- 【场景 B：底层磁盘与存储 I/O 挂死 (Storage / Disk Hang)】
  * 判定依据: 描述或日志提及写入卡死、I/O 超时、Bad Block、文件系统只读。
  * 调度策略: 仅唤醒【存储层槽位】专家深挖存储链路；若伴随脏页暴涨，可追加依赖系统层专家。

- 【场景 C：复合/未知疑难故障】
  * 判定依据: 现象模糊（如“节点周期性脱机，业务出现长时延但底层原因不明”）。
  * 调度策略: 采用两阶段 DAG 推进。第一阶段并行派发系统层与存储层专家排除硬件与底层故障；若排除，第二阶段在 depends_on 中依赖前序结论，唤醒网络层专家排查通信丢包与脑裂。

### 3. 验收与收敛门禁 (Execution Contract)
1. 首次交互必须调用 workflow_action='plan' 制定明确的验收标准 (acceptance_criteria，包含唯一ID、目标与验证方法)；
2. 专家交付后，队长必须复核其阶段报告是否包含真实有效的日志行号与证据支撑；
3. 确认所有标准均被满足后，填报完整的 acceptance_checks 并调用 workflow_action='complete' 闭环交付父任务。若存在未澄清疑点，返回 workflow_action='blocked' 请求人工指导。
```

#### 模型交互协议返回示例（队长分派 DAG 阶段）：
```json
{
  "result": {
    "summary": "启动复合故障两阶段诊断：首阶段并行排查内核崩溃与底层存储异常",
    "memory": "等待系统专家与存储专家返回排查证据",
    "workflow_action": "dispatch",
    "assignments": [
      {
        "request_id": "os_investigation",
        "agent_id": "os-expert",
        "title": "排查系统日志与内核崩溃调用栈",
        "instructions": "使用 search_logs 检索 dmesg 与 messages，排查是否有 Panic 或 OOM 事件并输出精确行号"
      },
      {
        "request_id": "storage_investigation",
        "agent_id": "storage-expert",
        "title": "排查磁盘 I/O 挂死与 SCSI 超时",
        "instructions": "检索底层存储日志与 iostat 突变点，确认是否有 Bad Block 或慢请求"
      },
      {
        "request_id": "network_correlation",
        "agent_id": "network-expert",
        "title": "关联分析网络心跳与丢包",
        "instructions": "在前序系统与存储排查完毕后，根据其提供的时间窗口核验网络丢包情况",
        "depends_on": ["os_investigation", "storage_investigation"]
      }
    ]
  }
}
```

---

### 3.4 领域知识底座赋能

多 Agent 协同诊断可联动底层三大知识组件，实现领域知识的就近注入与联合检索：

1. **专有术语词典 (Glossary)**：在【AI 知识与模型配置】中录入专有名词（如 `OSD`、`Split-Brain`、`XFS_FSHUTDOWN`）。系统在单文件推演与多 Agent 提示词生成时自动匹配术语，动态注入中英文定义与专家处置建议。
2. **误报消噪白名单 (Noise Shield)**：在【误报消噪白名单】中录入常规健康探针日志、心跳重试等已知良性模式。诊断引擎在预处理与特征匹配阶段自动执行物理过滤，防止噪声日志污染系统健康分。
3. **LogKB 源码级知识卡片 (`logkb.card/v1`)**：使用 `tools/logkb` 静态分析被测系统源码提取日志点，导出为标准知识卡片并放入 Manager 数据目录 `data/logkb/`。多 Agent 在排查中可调用受控工具 `search_diagnostic_knowledge`，实现“日志输出行 ➔ 源码触发条件 ➔ 候选故障诱因 ➔ 恢复建议”的秒级穿透检索。

---

## 4、日志向量知识库 (LogKB) 使用与依赖指南

`logkb`（位于 `tools/logkb`）是系统中完全独立的子模块与命令行工具。它面向大型生产源码仓库（百万行级 C/C++、Go 等），负责静态提取日志调用与分支上下文，借助大模型构建结构化的“日志—触发条件—候选原因—排查证据”知识卡片（`logkb.card/v1`），并打包为高可移植的离线向量知识库包（`logkb.bundle/v1`）。

---

### 4.1 前置依赖与各阶段依赖边界

LogKB 采用阶段化设计，**不同操作阶段对外部组件的依赖严格解耦**：

| 阶段 / 核心命令 | 是否需要 Qdrant 向量库？ | 是否需要 LLM 分析模型？ | 是否需要 Embedding 服务？ | 是否需要源码仓库？ | 适用环境 |
|---|:---:|:---:|:---:|:---:|---|
| **代码日志扫描 (`scan`)** | ❌ 否 | ❌ 否 | ❌ 否 | **✅ 是** | 构建机 / 开发环境 |
| **知识库全量构建 (`build`)** | ❌ 否 | **✅ 是** | **✅ 是** | **✅ 是** | 构建机 / 编译发布集群 |
| **打包导出离线包 (`export`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 构建机 |
| **离线完整性校验 (`verify`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 任意环境 (纯离线) |
| **向量库暂存导入 (`import`)** | **✅ 是** | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **原子切换别名 (`activate`)** | **✅ 是** | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **现场故障日志检索 (`query`)** | **✅ 是** | ❌ 否 | **✅ 是** (仅将查询转向量) | ❌ 否 (卡片自含源码切片) | 现场机 / 诊断服务器 |

> 💡 **依赖核心原则**：
> 1. **构建侧不需要 Qdrant**：在开发和构建机器上扫描、分析与导出时，完全无需安装或启动 Qdrant 数据库；导出的知识库包中已预先计算并包含了全部多维稠密向量。
> 2. **诊断检索侧不需要源码与 LLM 分析大模型**：知识卡片内置了带哈希的代码片段与推演结论，现场只需 Qdrant 和轻量 Embedding 服务（用于查询文本向量化），即可在无源码、无外网的环境下完成毫秒级证据检索。

---

### 4.2 外部依赖服务准备

#### 1. Qdrant 向量数据库（仅导入与查询阶段需要）
- **版本要求**：Qdrant `v1.8.x ~ v1.12.x`
- **Docker 极简启动（推荐）**：
  ```bash
  docker run -d --name qdrant \
    -p 6333:6333 -p 6334:6334 \
    -v $(pwd)/qdrant_storage:/qdrant/storage:z \
    qdrant/qdrant:v1.11.0
  ```
- **验证连通性**：`curl http://127.0.0.1:6333/`，返回版本 JSON 即表示就绪。

#### 2. Embedding 向量服务（构建阶段与现场查询阶段需要）
- 支持任何兼容 OpenAI `/v1/embeddings` 接口的服务（如 OpenAI `text-embedding-3-small`、私网部署的 bge/qwen 等模型）；
- **离线/现场推荐方案：Ollama（纯 CPU 流畅运行）**：
  Embedding 模型仅约数百兆，**纯 CPU 运算单次向量推理仅需 10~30ms，完全无需 GPU 显卡**：
  ```bash
  # 启动 Ollama 并拉取嵌入模型
  ollama run bge-m3:latest
  # 验证接口响应
  curl http://localhost:11434/v1/embeddings \
    -H "Content-Type: application/json" \
    -d '{"model": "bge-m3", "input": "test log"}'
  ```

#### 3. LLM 结构化分析模型（仅构建阶段需要）
- 兼容标准 OpenAI 聊天接口（`/v1/chat/completions`）；
- 推荐使用具备较强代码理解与 JSON 遵循能力的大模型，设置 `temperature: 0`。

---

### 4.3 编译与安装

在仓库根目录下执行构建脚本，一键编译并打包跨平台发布产物：

```bash
bash tools/build_logkb.sh
```

脚本将在 `dist/logkb/` 目录下生成各平台独立二进制及配置样本：
- `dist/logkb/linux-amd64/bin/logkb`
- `dist/logkb/linux-arm64/bin/logkb`
- `dist/logkb/windows-amd64/bin/logkb.exe`

---

### 4.4 全流程使用步骤 (Step-by-Step)

#### 步骤 1：环境与配置文件自检 (`doctor`)
准备构建配置文件 `configs/build.json`（指定目标 Git 仓库路径、分析模型与 Embedding 端点），执行预检：
```bash
./bin/logkb doctor --config configs/build.json
```
系统将检查 Git 提交对象、模型连通性、上下文窗口及 Embedding 向量空间一致性。

#### 步骤 2：源码日志点盘点提取 (`scan`)
快速扫描源码仓库，识别所有符合特征的日志调用并生成统计清单：
```bash
./bin/logkb scan --config configs/build.json
```

#### 步骤 3：构建知识卡片与向量 (`build`)
启动流水线，收集代码上下文分支、驱动模型分析并生成卡片与向量（支持随时中断与断点续跑）：
```bash
# 启动构建流水线 (支持指定并发数)
./bin/logkb build --config configs/build.json --concurrency 4

# 查看当前构建进度与 Token 预算消耗
./bin/logkb status --config configs/build.json

# (可选) 意外中断后恢复构建
./bin/logkb resume --config configs/build.json
```

#### 步骤 4：打包导出可移植知识库 (`export`)
构建完成后，将生成的内容打包为可离线发布的压缩包：
```bash
./bin/logkb export --config configs/build.json --output dist/storage-logkb-v1.tar.gz
```

#### 步骤 5：离线安全校验 (`verify`)
在任意机器（无需源码和模型）上检验知识库包的完整性与 Schema 合规性：
```bash
./bin/logkb verify --bundle dist/storage-logkb-v1.tar.gz
```

#### 步骤 6：导入 Qdrant 暂存集合 (`import`)
将知识库包中的全量卡片和双稠密向量导入诊断环境的 Qdrant 实例：
```bash
./bin/logkb import --config configs/query.json --bundle dist/storage-logkb-v1.tar.gz
```

#### 步骤 7：原子切换生效 (`activate`)
将新导入的知识库版本原子切换为当前生效别名（Active Alias）：
```bash
./bin/logkb activate --config configs/query.json --generation <GENERATION_ID>
```

#### 步骤 8：现场日志检索与根因证据排查 (`query`)
运维人员或诊断系统输入生产环境中的具体报错日志，秒级返回精准匹配的源码位置、直接触发条件及候选根因：
```bash
# 按单行日志检索 Top-3 候选根因
./bin/logkb query --config configs/query.json \
  --text "replica write failed on node storage-02: timeout" \
  --top-k 3 --json

# 或直接读取异常日志文件批量检索
./bin/logkb query --config configs/query.json \
  --log-file /path/to/panic.log --top-k 5
```
