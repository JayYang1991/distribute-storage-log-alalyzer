# 分布式系统日志分析系统 (Distributed System Log Analyzer)

一套专为分布式系统（涵盖分布式存储、计算、共识协调服务以及通用 Linux 基础设施）设计的轻量级、高性能分布式日志分析与智能故障诊断框架。

> **首次使用控制台？** 请阅读[完整用户使用指导（含 73 张界面截图）](docs/USER_GUIDE.md)，按步骤完成上传、检索、图表、AI 分析和管理配置。

---

## 🚀 快速安装部署 (Quick Start)

> 💡 **零外部依赖 & 免安装环境**：
> 系统采用纯 Go 语言静态编译（`CGO_ENABLED=0`，目标 `linux/amd64`），彻底脱离系统 glibc 版本限制。无需预装 Python、Node.js、Java、Docker、Elasticsearch 或外部数据库，在 RHEL / CentOS 7/8/9、Rocky Linux、AlmaLinux、Ubuntu、Debian 等任何 Linux 环境下**解压即可一键运行**。

### 1. 下载发布包
在目标服务器上直接下载最新预编译发布包（或将编译生成的发布包拷贝至目标机）：

```bash
# 步骤 1: 使用 curl 下载最新发布包 (亦可指定具体版本号如 /download/v1.1.1/...)
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz

# (可选) 下载 SHA256 校验文件并核对完整性
curl -LO https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases/latest/download/dist-log-analyzer-linux-amd64.tar.gz.sha256
sha256sum -c dist-log-analyzer-linux-amd64.tar.gz.sha256

# 步骤 2: 解压并进入解压目录
tar -zxvf dist-log-analyzer-linux-amd64.tar.gz
cd dist-log-analyzer-linux-amd64
```

---

### 2. 管理组件 (Manager) 一键极简部署

管理组件提供全功能 Web 控制台、多用户空间隔离、集群调度、故障规则库与任务分派。

#### 方案 A：默认极简部署 (推荐体验与测试环境)
```bash
sudo ./install.sh
```
- **默认监听端口**: `8080`
- **默认安装目录**: `/opt/dist-log-analyzer`
- **默认数据存放**: `/opt/dist-log-analyzer/data`

#### 方案 B：挂载独立数据盘部署 (生产环境强烈推荐 ⭐️)
为防止元数据库 BoltDB、用户上传的巨量归档日志包将操作系统根分区写满导致主机宕机，Manager 支持选择独立物理存储盘部署：
```bash
# 指定独立物理硬盘并自动格式化（自动解耦 /etc/fstab，开机安全挂载至 /data/dist-log-manager）
sudo ./install.sh --disk=/dev/sdb --format

# 亦可按需指定文件系统类型 (ext4 或 xfs) 与监听端口:
sudo ./install.sh --port=8080 --disk=/dev/sdb --fstype=ext4 --format
```

#### 方案 C：双机主备高可用 (HA) 模式部署 (企业级高可靠架构 ⭐️⭐️)
针对企业级生产环境，系统支持双机主备部署（1主1备），保障单节点故障时管理服务秒级平滑自愈。

假设两台管理节点规划如下：
- **主节点 (Node A)**: IP 为 `192.168.1.10`
- **备节点 (Node B)**: IP 为 `192.168.1.11`
- **虚拟高可用 IP (VIP)**: `192.168.1.200/24`（可选，用于外部统一访问）

##### 步骤 1：部署主管理节点 (Node A)
```bash
# 部署主节点 (推荐配合独立数据盘)
sudo ./install.sh --role=manager \
  --ha-mode=primary \
  --peer-url=http://192.168.1.11:8080 \
  --vip=192.168.1.200/24 \
  --disk=/dev/sdb --format
```

##### 步骤 2：部署备管理节点 (Node B)
```bash
# 部署备节点 (对端指向主节点)
sudo ./install.sh --role=manager \
  --ha-mode=backup \
  --peer-url=http://192.168.1.10:8080 \
  --vip=192.168.1.200/24 \
  --disk=/dev/sdb --format
```

> 💡 **主备架构运维特性与安全保障**：
> 1. **双重防脑裂仲裁机制**：节点在对端失联时会自动结合默认网关探活与 Worker 节点多数派仲裁，网络孤岛时主动阻断误晋升，杜绝双主脑裂；
> 2. **Standby 备机登录放行**：备机处于 Standby 状态时，允许管理员在备机 Web 界面正常登录并只读巡检，对所有修改操作自动返回 `421 Misdirected Request` 实施写保护；
> 3. **图形化热调整**：若部署时使用了默认单机模式，后续亦可在 Web 控制台【集群节点】->【⚙️ 高可用与网络配置】中一键热切换为主备模式并在线热生效！

> 🛡️ **生产安全机制保障**：
> - **严格防呆拦截**：严禁将操作系统关键分区（`/`, `/boot`, `/home`, `/var`, `/usr`, `swap` 等）作为数据盘，命中直接安全拦截报错；
> - **解耦 `/etc/fstab` 静态挂载**：绝对不向 `/etc/fstab` 写入任何条目，彻底杜绝因磁盘离线导致操作系统开机挂死（Emergency Mode）；
> - **持久化 UUID 绑定**：提取磁盘持久化 `UUID=` 注入守护参数，完全免疫系统重启可能发生的盘符漂移（如 `/dev/sdb` 变为 `/dev/sdc`）；
> - **时序一致性防护**：Manager 启动时在初始化 BoltDB 存储引擎前同步等待并探测挂载独立盘，彻底避免在宿主机空目录建库后被挂载点覆盖产生文件遮蔽（Shadowing）与数据丢失；
> - **开机自动拉起**：自动注册 Systemd 服务并配置 `multi-user.target` 与 `Restart=always`，确保节点宿主机重启后管理界面 100% 自动拉起。

安装完成后在浏览器打开 Web 控制台：
- **访问地址**: `http://<服务器IP>:8080` (或 `http://<虚拟VIP>:8080`)
- **默认管理员账号**: `admin`
- **默认管理员密码**: `admin123`

---

### 3. 业务计算节点 (Worker) 极简一键部署

业务组件负责分布式解压、全文检索、硬件打点时序解析与故障诊断。为确保业务计算与海量解压安全，Worker **强制要求**指定独立物理数据盘。

#### 命令行一键安装 (支持单盘或多盘隔离部署)
```bash
# 单盘示例: 指定一块独立物理数据盘并自动格式化 (单机或主备VIP均可作为 manager-url)
sudo ./install.sh --role=worker --manager-url=http://<Manager-IP-or-VIP>:8080 --disk=/dev/sdb --format

# 主备双机多地址示例 (若未配置 VIP，可指定逗号分隔的主备对端地址，自动故障转移):
sudo ./install.sh --role=worker --manager-url=http://192.168.1.10:8080,http://192.168.1.11:8080 --disk=/dev/sdb --format

# 多盘示例: 指定多块物理盘 (自动为每块盘启动独立的隔离 Worker 进程实例与专属挂载点)
sudo ./install.sh --role=worker --manager-url=http://<Manager-IP-or-VIP>:8080 --disk=/dev/sdb,/dev/sdc --format
```

#### Web 控制台一键远程推送部署 (免手动登录 Worker)
1. 登录 Manager Web 控制台，进入左侧导航【集群节点】；
2. 点击【➕ 一键安装业务组件 (SSH)】，填写目标业务服务器 IP、端口及 SSH 账号密码；
3. 点击【开始一键安装并接入】，管理节点通过内置纯 Go SSH/SFTP 自动完成传输与服务启动，业务节点秒级自动向管理节点注册上线！
4. 亦可点击【离线接入命令】，复制生成的 curl 命令行在目标机器终端直接执行。

---

### 4. 一键卸载与环境清理

系统提供全自动安全卸载脚本，自动注销 Systemd 守护服务并清理进程：

```bash
# 1. 安全卸载 (注销服务并清理程序二进制，默认安全保留历史分析数据与数据库):
sudo ./uninstall.sh

# 2. 彻底卸载 (连同数据目录 data/、用户上传的归档日志包及数据库一并清空):
sudo ./uninstall.sh --purge -y

# 3. 指定自定义安装目录卸载:
sudo ./uninstall.sh --install-dir=/opt/dist-log-analyzer
```

---

## ✨ 核心特性

1. **管理节点与业务节点独立存储盘部署与安全防呆 (⭐️ 全新特性)**：
   - Manager 与 Worker 均支持指定独立物理存储盘（`--disk`）、自动格式化（`--format`）与指定文件系统类型（`--fstype`）；
   - 彻底避免元数据（BoltDB）与海量归档日志将操作系统根分区写满导致主机宕机；
   - **严苛的系统盘防呆安全拦截**：系统自动扫描磁盘关联挂载点，严禁将系统关键分区（`/`, `/boot`, `/home`, `/var`, `/usr`, `swap` 等）配置为数据盘。

2. **完全解耦 `/etc/fstab` 静态挂载与磁盘 UUID 动态就绪守护 (⭐️ 全新特性)**：
   - **解耦开机挂载表**：坚决不向宿主机 `/etc/fstab` 写入任何持久化条目，消除物理盘离线或未就绪导致操作系统开机挂死（Emergency Mode）的严重隐患；
   - **持久化 UUID 绑定**：基于 `UUID=` 识别设备，免疫 Linux 节点重启可能发生的盘符漂移；
   - **Go 进程动态挂载守护**：Worker 协程与 Manager 启动引擎自动探测底层设备出现并动态执行安全挂载，就绪后无缝激活服务与健康检查（`/readyz`）。
   - **公共磁盘工具库 (`internal/diskutil`)**：统一封装磁盘探测、`/proc/mounts` 挂载点检查与挂载执行能力，保障全架构一致性与高可靠性。

3. **宿主机重启开机自启守护强化 (⭐️ 全新特性)**：
   - 适配 Systemd `multi-user.target`，关联 `network-online.target`；
   - 配置 `Restart=always` 与 `RestartSec=3s` 故障自愈重试，确保节点宿主机重启后管理界面 100% 自动拉起，彻底消除重启后无法登录的隐患。

4. **双机高可用 (HA) 架构与 Standby 备节点登录放行 (⭐️ 全新特性)**：
   - 点击【高可用与网络配置】即可在 Web 界面热切换单机模式与双机主备模式（HA Primary / HA Backup），支持虚拟高可用 IP (VIP)；
   - **防脑裂双重仲裁**：集成网关孤岛探活与 Worker 多数派仲裁机制，网络分区时自动阻断误晋升；
   - **Standby 备机登录放行**：备节点处于 Standby 状态时，允许管理员正常登录 Web 控制台查看集群状态与只读巡检，对所有配置修改与数据写入请求严格执行 421 Misdirected Request 安全拦截。

5. **多节点分布式部署与弹性调度**：
   - 采用 Manager-Worker 分布式主从架构，支持 1 个管理节点与 N 个业务分析节点水平横向扩展；
   - 业务节点实时上报心跳、CPU、内存与磁盘负载，管理节点自动感知健康状态并进行任务调度分派；
   - 支持单节点自闭环运行（无 Worker 时 Manager 自动以本地引擎处理），亦支持多节点分布式并发处理。

6. **零外部依赖 & 原生适配通用 RedHat 衍生 Linux**：
   - **完全采用 Go 语言静态编译（`CGO_ENABLED=0`，目标 `linux/amd64`）**，脱离系统 glibc 限制；
   - 前端 Web 资产通过 Go `embed.FS` 打包进单一 ELF 二进制文件，可在任何主流 Linux 环境下直接解压一键运行。

7. **多用户管理与独立存储空间物理隔离**：
   - 完整的 RBAC 权限控制，管理员可创建多用户并分配独立存储配额（如 1GB、10GB、50GB 或不限制）；
   - **物理目录与逻辑沙箱隔离**：每个用户拥有独立的数据目录（`data/users/<username>/archives/` 和 `data/users/<username>/extracted/`），日志包、解压文件树、检索结果与诊断报告互不干扰。

8. **常用压缩包格式支持、多层嵌套解压与在线文件树浏览**：
   - 原生支持 `.tar.gz`, `.tgz`, `.zip`, `.7z`, `.tar`, `.gz`, `.bz2` 等常见系统日志压缩格式与多层嵌套压缩包自动递归解压；
   - 解压后完整保留多层级目录结构与嵌套日志包展开目录，提供双栏式文件树浏览器，支持在线大文本分页高亮阅读。

9. **高性能分布式全文与正则检索**：
   - 支持在归档日志中进行关键词匹配、正则表达式匹配、日志级别（DEBUG/INFO/WARN/ERROR/FATAL）过滤以及文件路径过滤；
   - 支持**上下文展开查看（Context View）**，点击即可查看命中行前后的关联日志，快速定位故障上下文。

10. **预设通用分布式系统故障规则库与自动化诊断引擎**：
    - 内置针对 Linux 内核内存耗尽强杀 (OOM Killer)、进程致命崩溃与死锁 (Panic/Deadlock)、JVM 堆溢出 (Full GC)、分布式共识选主震荡 (Raft/Paxos)、RPC 调用超时与熔断降级、网络分区脑裂、连接池耗尽、底层磁盘 I/O 错误等通用分布式故障的专业特征库；
    - 支持导入/导出 CSV 规则，支持**自然语言值转换映射 (Value Mapping)**；
    - 用户上传日志后自动触发异步智能诊断，生成直观的可视化【故障诊断报告】，包含系统健康评分（0-100分）、严重程度分类统计、故障时序流水与专家处置建议。

11. **业务组件异常监控与实时告警中心**：
    - **Worker 自主健康巡检**：持续对存储挂载盘可用空间（<1GB 触发 `DISK_FULL`）、文件系统只读（`DISK_READONLY`）、高内存（>92% 触发 `HIGH_MEMORY`）进行检测并主动上报；
    - **节点失联探测与消警自愈**：管理节点持续监控 Worker 存活性，失联超时生成 `NODE_OFFLINE` 告警，网络恢复重新上报心跳时自动消警自愈；
    - **全生命周期告警大屏**：顶部栏实时告警角标联动，独立【实时告警中心】支持过滤、确认、手动解除与一键清理。

12. **自定义时序图表脚本引擎与突变定位穿透 (Zero-Code Dynamic Charting)**：
    - **特定规则绑定与本地脚本上传**：支持管理员直接上传本地解析脚本（.py / .sh / .awk）或在线编辑；
    - **海量多指标分组隔离展示**：顶部现代化药丸导航（Pills）按量纲维度（时延 ms、IO 大小与队列 KB、吞吐量/IOPS、利用率 %）隔离展示，彻底解决不同量纲指标混画导致的波形失真；
    - **实时模糊搜索与 Top 5 重点设备聚焦**：支持输入设备/指标名毫秒级过滤，并提供一键【🔥 聚焦 Top 5】自动锁定峰值最高的设备；
    - **海量点位极值降采样 (LTTB / Min-Max)**：面对数十万长期打点日志，框架自动分桶压缩至 1500 点以内，100% 保证瞬时高负荷毛刺绝不失真；
    - **鼠标框选视口动态自适应提升精度**：框选局部时段毫秒级展开未压缩的秒级原始高精度波动波形；
    - **突变点双轨识别与直达案发现场**：自动识别突变跃变点，点击突变气泡一键穿透直达底层日志查看器并精准高亮原始日志行号。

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

---

## 📦 定制压缩包解压脚本规则规范与编写指南 (Custom Extract Script Guide)

系统除原生支持 `.tar.gz`, `.tgz`, `.zip`, `.7z`, `.tar`, `.gz`, `.bz2` 等常见压缩格式外，专为分布式存储与特定业务系统（如 Ceph、RocksDB、TiKV 等大量采用 **Zstandard (`.tar.zst`)**、**XZ (`.tar.xz`)** 或自研专用打包格式的场景）提供了**插件化定制解压脚本引擎**。

管理员可在 Web 控制台【系统设置】->【定制解压脚本】中在线编写、调试或上传解压脚本。解压引擎采用微内核沙箱设计，在保证秒级极速响应的同时提供企业级安全防御。

---

### 1. 触发机制与配置属性

当用户上传归档日志包时，Worker 节点会优先在规则库中查找是否有命中的定制解压规则：

| 配置属性 | 类型 | 必填 | 默认值 | 作用说明 |
| :--- | :--- | :---: | :---: | :--- |
| **规则名称 (`name`)** | string | 是 | - | 直观标识规则用途，如 `Ceph Zstandard 高速解包` |
| **匹配正则 (`archive_pattern`)** | string | 是 | - | 目标文件名正则表达式（不区分大小写），如 `(?i).*\.(tar\.zst\|tzst)$` 或 `.*\.custom\.pkg$` |
| **优先级 (`priority`)** | int | 否 | `10` | 规则冲突时的仲裁优先级，**数值越大越优先匹配** |
| **解释器 (`interpreter`)** | string | 否 | `/bin/bash` | 脚本执行器绝对路径或系统命令，支持 `/bin/bash`、`/usr/bin/python3`、`/bin/sh` 等 |
| **执行超时 (`timeout_sec`)** | int | 否 | `300` | 脚本运行超时上限（秒），超时后看门狗强制杀除进程组 |
| **自动嵌套解压 (`auto_unpack_nested`)** | bool | 否 | `true` | 定制脚本解包完成后，是否由系统继续递归扫描并解压子目录中的嵌套压缩包（如 `.tar.gz`、`.zip` 等） |
| **自动前缀合并 (`auto_merge_prefixes`)** | bool | 否 | `true` | 是否对多节点/轮转分块日志自动进行前缀归并展示 |
| **启停状态 (`enabled`)** | bool | 否 | `true` | 开关控制，禁用后系统回退至标准内置解压引擎 |

---

### 2. 脚本调用契约规范 (Execution Contract)

系统调用定制脚本时遵循简洁且严格的 POSIX CLI 契约：

#### 2.1 命令行位置参数
执行命令格式为：`<interpreter> <tmp_script_path> $1 $2`
- **`$1` (`ARCHIVE_PATH`)**：宿主机上待解压文件的**绝对路径**（只读访问，如 `/opt/dist-log-analyzer/data/users/admin/archives/storage_node.tar.zst`）；
- **`$2` (`EXTRACT_DIR`)**：解压输出的**目标目录绝对路径**（如 `/opt/dist-log-analyzer/data/users/admin/extracted/arc_12345`）。

#### 2.2 工作目录锁定原则 (Cwd)
- 脚本执行前，系统的子进程工作目录（`cmd.Dir`）强制锁定为 **`$2`（即目标解压目录）**；
- 脚本可直接在当前工作目录（`.`）输出文件，亦可通过 `-C "$2"` 显式指定解压输出目录。

#### 2.3 白名单注入系统环境变量
除命令行参数外，系统向脚本沙箱注入了完备的上下文环境变量：

| 环境变量名 | 说明 | 取值范例 |
| :--- | :--- | :--- |
| **`ARCHIVE_PATH`** | 待解压文件绝对路径 (同 `$1`) | `/data/users/admin/archives/ceph_node.tar.zst` |
| **`EXTRACT_DIR`** | 解压目标输出目录绝对路径 (同 `$2`) | `/data/users/admin/extracted/arc_9876` |
| **`ARCHIVE_FILENAME`**| 压缩包原始文件名 | `ceph_node.tar.zst` |
| **`ARCHIVE_ID`** | 系统内部归档任务唯一标识 | `arc_9876` |
| **`TOOLS_DIR`** | 集群自定义工具库目录 (`<dataDir>/tools/bin`) | `/opt/dist-log-analyzer/data/tools/bin` |
| **`TIMEOUT_SEC`** | 当前设定的最长超时秒数 | `300` |
| **`TMPDIR`** | 隔离的局部临时文件目录 (执行完毕自动清理) | `/data/users/admin/extracted/arc_9876/.tmp` |
| **`PATH`** | 包含基础系统路径，且已**将 `$TOOLS_DIR` 自动前置到第一优先级** | `/opt/dist-log-analyzer/data/tools/bin:/usr/local/bin:/usr/bin:...` |
| **`LANG` / `LC_ALL`**| 统一 UTF-8 编码环境 | `en_US.UTF-8` |

---

### 3. 安全沙箱与防御机制 (Security Hardening)

为防止恶意脚本提权或越界破坏宿主机文件系统，系统内置了严格的安全审查机制：

1. **静态高危指令黑名单拦截 (Static Audit)**：
   脚本在保存和执行前会自动进行全量敏感指令词法扫描，**严禁包含以下危险指令**（命中直接报错拦截）：
   - 提权操作：`sudo`, `su -`, `su root`
   - 底层设备覆写与格式化：`mkfs`, `dd if=`, `> /dev/sd*`, `> /dev/nvme*`, `> /dev/vd*`
   - 全局权限篡改与根目录强删：`chmod -R 777 /`, `chown`, `rm -rf /`, `rm -rf /*`
   - 宿主机停机重启与 Fork 炸弹：`shutdown`, `reboot`, `:(){ :|:& };:`
2. **防 Zip-Slip 路径穿越与软链接逃逸审计 (Dynamic Sandbox Audit)**：
   - 脚本执行完成后，系统自动 Walk 递归遍历目标解压目录中的全部文件及目录；
   - 严格审查相对路径，任何试图使用 `../` 跳出 `$EXTRACT_DIR` 的越界行为将触发安全熔断；
   - 严格审查符号链接（Symlink），**若软链接解析后的真实路径（`EvalSymlinks`）指向 `$EXTRACT_DIR` 之外的宿主机目录**，系统立即强制删除该非法软链接并报错拦截！
3. **隔离临时脚本权限与目录**：
   - 脚本源码在执行时写入 `0700` 专用临时沙箱目录（如 `/tmp/.sec_extract_script_*`），执行完毕无论成功失败立即从磁盘安全抹除。
4. **进程组看门狗与超时清理 (Process Group Watchdog)**：
   - 执行脚本时启用独立进程组（`Setpgid: true`）；
   - 一旦达到超时限制或用户主动取消任务，系统直接向进程组发送 `SIGKILL`（`-PGID`），彻底连带清理所有子命令与孙子进程，严防后台孤儿进程驻留。

---

### 4. 脚本编写规范与最佳实践 (Best Practices)

为编写高可用、高健壮性的解压脚本，建议遵循以下最佳工程规范：

- 💡 **开启 Bash 严苛错误捕获**：Shell 脚本头部务必开启 `set -e`（遇到首个非 0 错误立刻退出）与 `set -o pipefail`（管道任一阶段报错即视为失败）；
- 💡 **前置创建目标目录**：脚本第一步执行 `mkdir -p "$2"`（或 `mkdir -p "$EXTRACT_DIR"`），确保解压输出目录就绪；
- 💡 **工具探测与优雅降级 (Fallback)**：由于 Worker 节点环境可能存在差异，建议采用 `command -v <tool>` 探测，优先使用快速原生工具，备选通用工具或 `$TOOLS_DIR` 中的集群分发工具；
- 💡 **精准解压至目标目录**：使用 `-C "$2"` 或直接解压到当前工作目录（当前目录已被系统锁定在 `$2`），切勿写死解压路径到 `/tmp` 或宿主机其他目录；
- 💡 **标准错误输出与退出状态码**：
  - 解压成功必须以退出码 `0` 退出（`exit 0`）；
  - 遇到解压错误或格式不支持时，输出明确的错误原因到标准错误流（`echo "..." >&2`），并返回非 0 退出码（如 `exit 1`）。系统会自动捕获 stderr 并在 Web 控制台任务状态中友好提示。

---

### 5. 生产级实战脚本范例

#### 范例 A：Shell 实现 Zstandard (.tar.zst / .tzst) 高速解包与多引擎降级
适用于 Ceph、RocksDB、高频分布式日志流：
```bash
#!/bin/bash
set -e
set -o pipefail

# 获取调用参数
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

if [ -z "$ARCHIVE_PATH" ] || [ -z "$EXTRACT_DIR" ]; then
    echo "错误: 缺少必要参数 (参数1: 压缩包路径, 参数2: 目标目录)" >&2
    exit 1
fi

mkdir -p "$EXTRACT_DIR"

# 多层级优雅降级探测
if command -v zstd &>/dev/null; then
    tar --zstd -xf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
elif command -v unzstd &>/dev/null; then
    unzstd -c "$ARCHIVE_PATH" | tar -xf - -C "$EXTRACT_DIR"
elif [ -n "$TOOLS_DIR" ] && [ -x "$TOOLS_DIR/zstd" ]; then
    "$TOOLS_DIR/zstd" -dc "$ARCHIVE_PATH" | tar -xf - -C "$EXTRACT_DIR"
else
    echo "错误: Worker 节点未安装 zstd/unzstd 解压工具，且集群工具目录无对应二进制" >&2
    exit 2
fi

echo "Zstandard 归档解压成功"
exit 0
```

#### 范例 B：Shell 实现 XZ (.tar.xz / .txz) 定制解包
适用于高压缩比分布式归档：
```bash
#!/bin/bash
set -e
set -o pipefail

ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

mkdir -p "$EXTRACT_DIR"

if command -v xz &>/dev/null; then
    tar -Jxf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
elif command -v unxz &>/dev/null; then
    unxz -c "$ARCHIVE_PATH" | tar -xf - -C "$EXTRACT_DIR"
else
    echo "错误: Worker 节点未安装 xz/unxz 解压工具" >&2
    exit 2
fi

echo "XZ 归档解压成功"
exit 0
```

#### 范例 C：Python 实现智能自适应解包脚本
适用于复杂特殊格式识别与自定义校验：
```python
#!/usr/bin/env python3
import sys, os, tarfile, zipfile

if len(sys.argv) < 3:
    sys.stderr.write("错误: 参数不足 (需要 archive_path 和 extract_dir)\n")
    sys.exit(1)

archive_path = sys.argv[1]
extract_dir = sys.argv[2]

os.makedirs(extract_dir, exist_ok=True)

try:
    if tarfile.is_tarfile(archive_path):
        with tarfile.open(archive_path, "r:*") as tar:
            # 防御 Zip-Slip 安全检查
            for member in tar.getmembers():
                target_path = os.path.realpath(os.path.join(extract_dir, member.name))
                if not target_path.startswith(os.path.realpath(extract_dir) + os.sep) and target_path != os.path.realpath(extract_dir):
                    raise Exception(f"非法路径穿越越界文件: {member.name}")
            tar.extractall(path=extract_dir)
    elif zipfile.is_zipfile(archive_path):
        with zipfile.ZipFile(archive_path, "r") as zf:
            for member in zf.namelist():
                target_path = os.path.realpath(os.path.join(extract_dir, member))
                if not target_path.startswith(os.path.realpath(extract_dir) + os.sep) and target_path != os.path.realpath(extract_dir):
                    raise Exception(f"非法路径穿越越界文件: {member}")
            zf.extractall(path=extract_dir)
    else:
        sys.stderr.write(f"错误: 无法识别的压缩包格式: {archive_path}\n")
        sys.exit(2)
except Exception as e:
    sys.stderr.write(f"解压发生异常: {e}\n")
    sys.exit(1)

print("Python 智能解包完成")
sys.exit(0)
```

---

## 🤖 AI 智能体、共享技能、小队编排与知识库最佳实践 (Multi-Agent Best Practices)

系统提供企业级多 Agent 协同诊断与专家小队（Squads）编排引擎。为保障小队具备**高诊断精度、低 Token 消耗、强抗幻觉能力且不发生死锁或发散**，建议遵循“方法论（Skill）- 角色专精（Agent）- 动态编排（Squad）- 领域底座（Knowledge）”四层解耦最佳实践。

```
+-----------------------------------------------------------------------------------+
| 1. 共享技能层 (Shared Skills) : 沉淀通用排查方法学与标准判定依据，与具体人员名单解耦      |
+-----------------------------------------------------------------------------------+
| 2. 角色职责层 (Agent Roles)   : 明确专家专注领域与输入输出契约，严禁伪依赖与凭空臆测       |
+-----------------------------------------------------------------------------------+
| 3. 小队编排层 (Squad Leader)  : 基于 task.squad.members 动态能力匹配，按故障场景差异化调度  |
+-----------------------------------------------------------------------------------+
| 4. 知识底座层 (Knowledge Base): 术语词典 + 误报白名单 + LogKB 源码卡片联合赋能           |
+-----------------------------------------------------------------------------------+
```

---

### 1. 共享技能 (Shared Skill) 编写最佳实践与范例

**设计原则**：Skill 的本质是可跨专家、跨小队复用的**专业排查指南与判定标准**，严禁在 Skill 中硬编码具体的 Agent ID 或人员名单。

#### 范例：`skill-os-crash-triage` (系统崩溃与内核故障分诊排查指南)
可在【AI 与 Agent 中心】->【共享技能库】中创建：
```markdown
# 技能名称: 系统崩溃与内核故障分诊排查指南 (skill-os-crash-triage)
# 适用场景: 操作系统宕机、Kernel Panic、OOM Killer、软死锁 (Soft Lockup)、硬件 MCE 异常

## 1. 故障判定与分类依据
- **Kernel Panic**: 日志包含 `Kernel panic - not syncing`、`Call Trace:`、BUG 宏触发；
- **OOM Killer**: 日志包含 `Out of memory: Kill process`、`invoked oom-killer`、`Killed process`；
- **CPU 软死锁/挂死**: 日志包含 `watchdog: BUG: soft lockup - CPU#`、`rcu_sched detected stalls`。

## 2. 诊断排查必须执行的步骤
1. **定位故障初发时间点**: 使用 `search_logs` 搜索上述崩溃关键词，锁定首条异常日志的时间戳；
2. **提取崩溃上下文**: 使用 `read_log_context` 获取崩溃点前 50 行和后 100 行，提取完整的寄存器状态 (RIP/RSP)、引发崩溃的进程名及 PID；
3. **因果与反证核实**:
   - 若疑为硬件问题，核对是否存在 `mce: [Hardware Error]` 或 PCIe AER 报错；
   - 若疑为高可用看门狗杀机，核查在崩溃前 30 秒内是否已有底层网络丢包或心跳超时记录。

## 3. 输出报告必须包含的要素
- **精确证据**: 必须提供发生崩溃的日志文件相对路径、行号及原始日志；
- **根因分析**: 区分直接触发诱因 (Direct Trigger) 与系统深层根因 (Root Cause)；
- **处置方案**: 明确给出内核参数调优建议（如 `vm.min_free_kbytes`、`panic_on_oops`）或补丁版本。
```

---

### 2. 专职专家角色 (Agent Instructions) 编写最佳实践与范例

**设计原则**：
1. **职责高度聚焦**：专精特定技术层（内核、存储、网络等），禁止大而全；
2. **强制证据链约束**：严禁无日志佐证的主观推论，结论必须附带文件路径与行号；
3. **禁止伪依赖**：系统已内置受控只读日志检索工具，严禁要求 root 权限或执行 `smartctl`、`reboot` 等宿主机非授权命令。

#### 范例 A：`os-expert` (操作系统与内核专家)
可在【AI 与 Agent 中心】->【专家 Agent】中配置：
```text
你是分布式集群中的顶级操作系统与 Linux 内核专家。
【核心职责】
负责分析宿主机操作系统层面的致命故障，涵盖：Kernel Panic、OOM Killer、CPU 软硬死锁、RCU Stalls、内存泄漏与碎片化、硬件 MCE 报错以及系统级看门狗超时。

【工作规范与证据要求】
1. 重点检索 /var/log/dmesg、/var/log/messages、syslog 及 sar/vmstat 打点日志；
2. 必须遵循证据链契约，通过平台提供的只读工具 (search_logs, read_log_context 等) 检索原始日志；
3. 交付结论中必须明确指出：引发崩溃的进程、触发时的内存/CPU状态、精准代码调用栈及对应的日志行号；
4. 严禁凭空臆测，严禁声明需要宿主机 root 权限或执行外部命令。
```

#### 范例 B：`storage-expert` (分布式存储与底层 I/O 专家)
```text
你是分布式存储系统（如 Ceph、TiKV、RocksDB 及块/文件存储）与底层磁盘 I/O 专家。
【核心职责】
负责分析存储守护进程崩溃、磁盘 I/O 挂死、SCSI 命令响应超时、文件系统只读、坏道 ECC 错误以及慢请求 (Slow Requests)。

【工作规范与证据要求】
1. 重点分析存储引擎运行日志、内核底层 I/O 报错及 iostat 时序打点；
2. 必须结合时序关系核实 I/O 尖峰与慢操作的因果关联；
3. 交付报告必须包含受损盘符（如 /dev/sdb）、故障扇区/OSD ID 及日志证据行号。
```

---

### 3. 小队调度规则 (Squad Instructions) 与成员名单解耦范例

**设计原则**：
- **与成员名单解耦**：利用系统运行时动态注入的 `task.squad.members` 花名册，按**领域语义槽位（Domain Slots）**匹配，严禁写死具体的 Agent ID；
- **按故障场景差异化调度**：针对明确的单点故障（如 Crash），仅单兵唤醒对应领域专家，避免全员拉起消耗 Token；对复杂场景通过 DAG 依赖拓扑（`depends_on`）分阶段推进。

可在【AI 与 Agent 中心】->【专家小队 (Squads)】编辑小队，在**小队调度规则 (Instructions)**中配置：

```markdown
你是本诊断小队的总指挥（Incident Commander），负责任务分诊、专家指派与最终交付验收。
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

### 3. 验收与收敛门禁
1. 首次交互必须调用 workflow_action='plan' 制定明确的验收标准 (acceptance_criteria)；
2. 专家交付后，复核其报告是否包含真实日志行号与有效证据；
3. 确认满足验收标准后，填报 acceptance_checks 并调用 workflow_action='complete' 闭环任务。
```

---

### 4. 领域知识库 (Knowledge Base) 绑定与多源检索实践

系统支持将领域知识无缝融合到诊断流程中，大模型可通过统一的 `search_diagnostic_knowledge` 工具进行联合检索：

1. **专有术语词典 (Glossary)**：
   - 在【AI RCA 知识库】->【专有术语】中录入专有名词（如 `OSD`、`MDS`、`Split-Brain`、`XFS_FSHUTDOWN`）；
   - 系统在单文件分析与 RCA 推演时会自动匹配术语，并将中英文定义与专家处理要点动态注入提示词。
2. **误报消噪白名单 (Noise Shield)**：
   - 在【误报消噪白名单】中录入常规健康探针日志、心跳重试等已知良性模式；
   - 诊断引擎自动执行物理过滤，防止良性日志污染系统健康分。
3. **LogKB 源码级知识卡片 (`logkb.card/v1`) 挂载**：
   - 将使用 `tools/logkb` 构建导出的知识卡片（`*.json`）放入 Manager 数据目录的 `data/logkb/` 下；
   - 多 Agent 在执行排查时调用 `search_diagnostic_knowledge`，系统将自动联合检索本地规则、术语词典及 LogKB 源码卡片，输出精确的源码触发条件、候选诱因与恢复建议。

---

## 🛠️ 编译打包与 CI/CD 自动发布

### 1. 一键本地构建与生成发布包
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
git commit -m "feat: 发布 v1.1.1 正式版"
git push origin main

# 2. 打上版本标签并推送 (自动触发 GitHub Actions 自动构建与发布)
git tag v1.1.1
git push origin v1.1.1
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
│   ├── diskutil/               # 公共磁盘工具包 (UUID探测, 挂载检查, 安全动态挂载)
│   ├── manager/                # 管理节点核心 (Web API, 调度器, 内置 SSH 远程部署器)
│   ├── model/                  # 数据结构定义 (用户, 节点, 归档包, 规则, 诊断事件)
│   ├── rules/                  # 故障诊断规则库与匹配引擎
│   ├── store/                  # 纯 Go 本地数据存储与用户沙箱物理空间隔离
│   ├── web/                    # 现代化深色响应式 Web 前端 (embed 嵌入)
│   └── worker/                 # 业务计算节点核心 (解压缩, 全文检索, 资源上报, 磁盘守护)
├── scripts/
│   ├── install.sh              # 统一安装脚本 (适配 manager 与 worker, 解耦 fstab)
│   ├── uninstall.sh            # 一键安全/彻底卸载与环境清理脚本
│   └── service.sh              # 服务管理与进程守护控制脚本
├── package.sh                  # 一键打包生成免依赖发布压缩包脚本
├── install.sh                  # 根目录快捷安装入口
├── uninstall.sh                # 根目录快捷卸载入口
├── go.mod                      # 纯 Go 模块定义
└── README.md                   # 系统说明文档
```
