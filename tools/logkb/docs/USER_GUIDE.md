# LogKB 详细操作指导手册与运维指南

`logkb` 是一个完全独立的命令行工具。它从源码仓库扫描提取日志点，通过大模型构建结构化的“日志—触发条件—候选原因—排查证据”知识卡片，并生成可移植的向量知识库包 (`logkb.bundle/v1`)。

本文档严格按照**业务操作顺序**，详细介绍依赖准备、环境部署、全生命周期操作步骤（构建、导出、校验、导入、查询、评测）以及卸载与清理。

---

## 目录

1. [前置依赖清单与说明 (Qdrant 什么时候是必须的？)](#1-前置依赖清单与说明)
2. [外部依赖的安装、启动、验证与卸载 (Qdrant & 模型)](#2-外部依赖的安装启动验证与卸载)
3. [各平台工具包安装与环境配置](#3-各平台工具包安装与环境配置)
4. [按顺序逐步操作指导 (Step-by-Step)](#4-按顺序逐步操作指导-step-by-step)
   - [步骤一：环境与配置文件自检 (`doctor`)](#步骤一环境与配置文件自检-doctor)
   - [步骤二：源码日志点盘点 (`scan`)](#步骤二源码日志点盘点-scan)
   - [步骤三：执行知识库构建 (`build` / `status` / `resume`)](#步骤三执行知识库构建-build--status--resume)
   - [步骤四：代码变动后的增量更新 (`update`)](#步骤四代码变动后的增量更新-update)
   - [步骤五：打包导出知识库 (`export`)](#步骤五打包导出知识库-export)
   - [步骤六：离线安全校验与卡片审查 (`verify` / `inspect`)](#步骤六离线安全校验与卡片审查-verify--inspect)
   - [步骤七：向量库暂存导入 (`import`)](#步骤七向量库暂存导入-import)
   - [步骤八：原子切换 Alias 激活生效 (`activate`)](#步骤八原子切换-alias-激活生效-activate)
   - [步骤九：故障日志检索与证据排查 (`query`)](#步骤九故障日志检索与证据排查-query)
   - [步骤十：标注数据集评测 (`evaluate`)](#步骤十标注数据集评测-evaluate)
5. [离线/内网隔离机房 (Air-Gapped) 操作流程](#5-离线内网隔离机房-air-gapped-操作流程)
6. [退出码规范与排错指南](#6-退出码规范与排错指南)

---

## 1. 前置依赖清单与说明

在开始使用前，请明确各阶段对外部组件的依赖边界：

### 💡 核心问题：Qdrant 向量数据库是不是必须的？

**答案：不是所有阶段都需要 Qdrant。**

| 阶段 / 命令 | 是否需要 Qdrant？ | 是否需要 LLM 分析模型？ | 是否需要 Embedding 服务？ | 是否需要源码仓库？ | 适用环境 |
|---|:---:|:---:|:---:|:---:|---|
| **代码扫描 (`scan`)** | ❌ 否 | ❌ 否 | ❌ 否 | **✅ 是** | 构建机 / 开发机 |
| **知识库构建 (`build`)** | ❌ 否 | **✅ 是** | **✅ 是** | **✅ 是** | 构建机 / CI |
| **打包导出 (`export`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 构建机 |
| **离线校验 (`verify`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 任意机器 (纯离线) |
| **暂存导入 (`import`)** | **✅ 是** | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **切换激活 (`activate`)** | **✅ 是** | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **故障查询 (`query`)** | **✅ 是** | ❌ 否 | **✅ 是** (用于将查询日志向量化) | ❌ 否 (卡片自含证据) | 现场机 / 诊断服务器 |

- **在源码构建侧**：完全不需要启动或安装 Qdrant。导出的知识库包中已经预先计算并包含了全部日志向量和原因向量。
- **在现场诊断侧**：导入 (`import`) 和故障查询 (`query`) 时必须运行 Qdrant 作为后端存储。

---

## 2. 外部依赖的安装、启动、验证与卸载

### 2.1 Qdrant 向量数据库

Qdrant 是一个开源高性能向量数据库，官方推荐版本为 `v1.8.x ~ v1.12.x`。

#### 方式 A：Docker 容器运行 (推荐，Linux / Windows / macOS 通用)

##### 1. 安装与启动
```bash
# 启动 Qdrant 容器并持久化数据到当前目录的 qdrant_storage
docker run -d --name qdrant \
  -p 6333:6333 \
  -p 6334:6334 \
  -v $(pwd)/qdrant_storage:/qdrant/storage:z \
  qdrant/qdrant:v1.11.0
```

##### 2. 验证连通性
```bash
curl http://127.0.0.1:6333/
```
预期输出：
```json
{"title":"qdrant - vector search engine","version":"1.11.0"}
```

##### 3. 停止与卸载清理
```bash
# 停止并删除容器
docker stop qdrant && docker rm qdrant

# 清理持久化向量数据 (注意：将永久删除已导入的集合)
rm -rf $(pwd)/qdrant_storage
```

---

#### 方式 B：Linux 原生二进制安装 (免 Docker 环境)

##### 1. 下载与解压
```bash
# Linux amd64 下载官方独立二进制
wget https://github.com/qdrant/qdrant/releases/download/v1.11.0/qdrant-x86_64-unknown-linux-gnu.tar.gz
mkdir -p /opt/qdrant
tar -zxvf qdrant-x86_64-unknown-linux-gnu.tar.gz -C /opt/qdrant
chmod +x /opt/qdrant/qdrant
```

##### 2. 注册为 systemd 系统服务 (开机自启)
创建服务文件 `/etc/systemd/system/qdrant.service`：
```ini
[Unit]
Description=Qdrant Vector Database
After=network.target

[Service]
Type=simple
User=root
WorkingDirectory=/opt/qdrant
ExecStart=/opt/qdrant/qdrant
Restart=always
RestartSec=5
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
```
启动服务：
```bash
sudo systemctl daemon-reload
sudo systemctl enable --now qdrant
sudo systemctl status qdrant
```

##### 3. 卸载与清理
```bash
# 停止并禁用系统服务
sudo systemctl stop qdrant
sudo systemctl disable qdrant
sudo rm -f /etc/systemd/system/qdrant.service
sudo systemctl daemon-reload

# 删除二进制程序与持久化存储
sudo rm -rf /opt/qdrant
```

---

### 2.2 使用 Ollama 在 Linux 上部署并运行 Embedding 向量服务

Ollama 是一个极其轻量且易于运维的开源模型运行时工具，内置支持与 OpenAI 兼容的 HTTP REST 接口 (`/v1/embeddings`)。在现场诊断机、离线内网服务器或无外网权限的环境中，它是部署私有化 Embedding 服务的首选方案。

> **💡 显卡要求说明**：
> - **纯 CPU 完全流畅运行**：Embedding 模型体积非常小（仅约 100MB ~ 1GB），纯 CPU 单次向量推理仅需 **10ms ~ 30ms**，不需要 NVIDIA 显卡或 CUDA 驱动。
> - **自动硬件加速**：如果宿主机有显卡，Ollama 会自动利用显卡加速；若无显卡，自动切换为 CPU 矢量指令集（AVX/AVX2）运算。

---

#### 1. 在 Linux 上安装 Ollama

##### 方式 A：联网服务器一键脚本安装
```bash
curl -fsSL https://ollama.com/install.sh | sh
```

##### 方式 B：无外网隔离机房离线安装
在可联网机器下载官方编译好的独立二进制包后拷贝至内网机房：
```bash
# 1. 下载官方 Linux amd64 独立 tar.gz 包
curl -L https://ollama.com/download/ollama-linux-amd64.tgz -o ollama-linux-amd64.tgz

# 2. 在目标 Linux 机器解压并创建软链接
sudo tar -C /usr -xzf ollama-linux-amd64.tgz
sudo chmod +x /usr/bin/ollama
```

---

#### 2. 配置 systemd 系统服务与运行参数 (生产推荐)

在生产环境中，建议将 Ollama 作为守护进程常驻运行，并调整模型存储目录与监听地址。

编辑 `/etc/systemd/system/ollama.service`：
```ini
[Unit]
Description=Ollama Service
After=network-online.target

[Service]
Type=exec
ExecStart=/usr/bin/ollama serve
User=root
Group=root
Restart=always
RestartSec=3

# 环境变量调优配置：
# 1. 允许跨机器访问 (默认仅监听 127.0.0.1，如需内网其他机器调用可配置为 0.0.0.0:11434)
Environment="OLLAMA_HOST=0.0.0.0:11434"
# 2. 自定义模型权重存放路径 (建议挂载到大容量数据盘，如 /data/ollama/models)
Environment="OLLAMA_MODELS=/data/ollama/models"
# 3. 控制并发请求数
Environment="OLLAMA_NUM_PARALLEL=4"

[Install]
WantedBy=default.target
```

应用并启动服务：
```bash
sudo mkdir -p /data/ollama/models
sudo systemctl daemon-reload
sudo systemctl enable --now ollama
sudo systemctl status ollama
```

---

#### 3. 推荐日志向量模型选型与拉取

根据实际语言与日志特征，推荐拉取以下专用的 Embedding 模型：

| 模型名称 | 模型体积 | 向量维度 | 特点与适用场景 | 拉取命令 |
|---|:---:|:---:|---|---|
| **`bge-m3`** *(首推)* | ~1.1 GB | **1024 维** | 多语言（中英混合）、代码与系统技术日志表现最佳，强力推荐 | `ollama pull bge-m3` |
| **`nomic-embed-text`** | ~274 MB | **768 维** | 超轻量级，纯英文与格式化错误码表现极佳，CPU 占用极低 | `ollama pull nomic-embed-text` |
| **`bge-large-zh`** | ~670 MB | **1024 维** | 专注于中文报错、中文异常与排查建议 | `ollama pull bge-large-zh` |

拉取所需模型（以 `bge-m3` 为例）：
```bash
ollama pull bge-m3
```

---

#### 4. 验证 Embedding 服务可用性

使用 `curl` 针对 OpenAI 兼容接口发送测试请求：

```bash
curl http://127.0.0.1:11434/v1/embeddings \
  -H "Content-Type: application/json" \
  -d '{
    "model": "bge-m3",
    "input": "replica write failed peer=node-2 err=110"
  }'
```

预期返回结构（截取部分）：
```json
{
  "object": "list",
  "data": [
    {
      "object": "embedding",
      "index": 0,
      "embedding": [
        -0.0152345,
        0.0423189,
        0.0089124,
        ...
      ]
    }
  ],
  "model": "bge-m3"
}
```
能正常返回浮点数组即代表本地 Embedding 服务就绪。

---

#### 5. 在 LogKB 中对接 Ollama 的配置写法

在 `configs/config.json`（构建配置）或 `configs/query.json`（排查查询配置）中进行如下配置：

```json
{
  "schema_version": "logkb.config/v1",
  "workspace": "/var/logkb/work",
  "embedding": {
    "base_url": "http://127.0.0.1:11434/v1",
    "api_key_env": "",
    "model": "bge-m3",
    "dimensions": 1024,
    "distance": "Cosine",
    "document_prefix": "",
    "query_prefix": "",
    "batch_size": 32
  },
  "qdrant": {
    "url": "http://127.0.0.1:6333",
    "api_key_env": "",
    "alias": "storage_engine_kb"
  }
}
```
> **注意**：
> 1. `base_url` 必须以 `/v1` 结尾。
> 2. `dimensions` 必须与所选模型的实际输出维度严格一致（如 `bge-m3` 为 `1024`，`nomic-embed-text` 为 `768`）。
> 3. Ollama 默认无鉴权，`api_key_env` 留空即可。

---

#### 6. 停止与卸载清理

如需停用并彻底清理 Ollama 服务与已下载的模型文件：
```bash
# 1. 停止并禁用守护进程
sudo systemctl stop ollama
sudo systemctl disable ollama
sudo rm -f /etc/systemd/system/ollama.service
sudo systemctl daemon-reload

# 2. 删除程序二进制文件
sudo rm -f /usr/bin/ollama /usr/local/bin/ollama

# 3. 清理已拉取的模型权重与缓存 (注意：将释放磁盘空间)
sudo rm -rf /data/ollama/models ~/.ollama /usr/share/ollama
```

---

## 3. 各平台工具包安装与环境配置

### 3.1 Linux 平台 (amd64 / arm64)

```bash
# 1. 下载并解压发布包
mkdir -p /opt/logkb
tar -zxvf logkb-linux-amd64.tar.gz -C /opt/logkb --strip-components=1
cd /opt/logkb

# 2. 临时或永久添加至 PATH
export PATH="/opt/logkb/bin:$PATH"

# 3. 检查版本
logkb version --json
```

### 3.2 Windows 平台 (PowerShell 7+ / Windows PowerShell)

```powershell
# 1. 解压安装包
New-Item -ItemType Directory -Path "C:\Tools\logkb" -Force
Expand-Archive -Path "logkb-windows-amd64.zip" -DestinationPath "C:\Tools\logkb" -Force
cd "C:\Tools\logkb\logkb-windows-amd64"

# 2. 将 bin 加入当前会话 PATH
$env:Path += ";C:\Tools\logkb\logkb-windows-amd64\bin"

# 3. 验证运行
.\bin\logkb.exe version --json
```

### 3.3 macOS 平台 (Intel / Apple Silicon)

```bash
tar -zxvf logkb-linux-amd64.tar.gz
# 移除 Gatekeeper 隔离属性
xattr -d com.apple.quarantine bin/logkb 2>/dev/null || true
./bin/logkb version --json
```

---

## 4. 按顺序逐步操作指导 (Step-by-Step)

完整生命周期包含从源码到生产排查的 10 个标准步骤：

```text
[构建侧 (有源码)]
 步骤 1: 自检配置 (doctor)
    ↓
 步骤 2: 源码日志点盘点 (scan)
    ↓
 步骤 3: 知识库分析与构建 (build / resume)
    ↓
 步骤 4: 增量构建更新 (update，可选)
    ↓
 步骤 5: 导出逻辑包 (export -> *.tar.gz)
    ↓
[流转: 拷贝归档包到现场环境]
    ↓
[现场侧 (无源码，运行 Qdrant)]
 步骤 6: 离线安全与校验和验证 (verify / inspect)
    ↓
 步骤 7: 暂存导入 Qdrant (import --stage-only)
    ↓
 步骤 8: 原子生效激活 (activate)
    ↓
 步骤 9: 故障日志排查与根因检索 (query)
    ↓
 步骤 10: 精度与召回评测 (evaluate，可选)
```

---

### 步骤一：环境与配置文件自检 (`doctor`)

在执行构建前，先验证配置文件的语法合规性以及模型服务的网络连通性。

#### 1. 准备配置文件 `configs/config.json`
从模板 `configs/config.template.json` 复制并修改：
```bash
cp configs/config.template.json configs/config.json
```
根据实际环境填写源码路径、模型 Base URL 与环境变量名。

#### 2. 设置凭据环境变量
```bash
export LOGKB_ANALYSIS_KEY="sk-your-llm-api-key"
export LOGKB_EMBEDDING_KEY="sk-your-embedding-api-key"
```

#### 3. 运行自检
```bash
logkb doctor --config configs/config.json
```
预期输出：
```json
{
  "status": "ok",
  "config_valid": true,
  "schema_version": "logkb.config/v1",
  "source_repo_id": "storage-engine",
  "embedding_model": "text-embedding-3-small",
  "analysis_model": "gpt-4o"
}
```

---

### 步骤二：源码日志点盘点 (`scan`)

在不调用大模型、不消耗 Token、不启动数据库的前提下，扫描源码仓库并生成日志点盘点清单。

```bash
logkb scan --config configs/config.json --output /tmp/scanned_sites.json
```

- 该命令提取源码中的所有日志调用位置（函数、行号、Printf 模板、参数与错误码）。
- 查看输出摘要（如扫描到的总日志数、语言分布与解析质量等级 `full_ast` / `partial_ast`）。

---

### 步骤三：执行知识库构建 (`build` / `status` / `resume`)

本阶段以日志点为中心提取外层函数、分支条件证据包，调用大模型分析候选原因，并调用 Embedding 服务生成向量，存入本地工作目录。

#### 1. 启动构建
必须传入 `--run-id`（不可变构建批次标识）：
```bash
logkb build --config configs/config.json --run-id run-20261021-01
```

#### 2. 查询构建进度状态
在另一终端查看当前任务状态：
```bash
logkb status --workspace /tmp/logkb-workspace --run-id run-20261021-01 --json
```
输出示例：
```json
{
  "run_id": "run-20261021-01",
  "total": 1280,
  "succeeded": 950,
  "failed": 2,
  "pending": 328
}
```

#### 3. 中断后断点续建 (`resume`)
如果构建因网络中断、并发超限或人为 `Ctrl+C` 暂停，使用相同的 `--run-id` 执行断点续建：
```bash
logkb resume --config configs/config.json --run-id run-20261021-01
```
> **注意**：工具内置状态机，已成功的卡片直接跳过，未完成的任务自动重置为 `pending` 重新执行，**绝对不重复消耗已完成卡片的 Token**。

---

### 步骤四：代码变动后的增量更新 (`update`)

当研发提交了新版本代码时，使用 `--base-run` 进行增量比对：
```bash
logkb update --config configs/config.json --base-run run-20261021-01 --run-id run-20261021-02
```
- 工具仅扫描两个 Commit 之间变动的文件。
- 仅重算受影响文件的日志卡片，未变动部分直接继承复用。

---

### 步骤五：打包导出知识库 (`export`)

构建完成后，将所有生成的卡片、双向量数据、校验规范与 Hash 校验和打包为单独的归档文件：

```bash
logkb export \
  --workspace /tmp/logkb-workspace \
  --run-id run-20261021-01 \
  --output /data/kb-storage-engine-v1.0.tar.gz
```
- 输出的 `kb-storage-engine-v1.0.tar.gz` 是**完全自包含**的逻辑知识包。
- 此时可将该文件安全传输至离线生产网络或现场诊断机器。

---

### 步骤六：离线安全校验与卡片审查 (`verify` / `inspect`)

在接收端（或进入生产导入前），完全离线验证包的完整性与安全性。

#### 1. 离线安全性校验 (`verify`)
```bash
logkb verify --bundle /data/kb-storage-engine-v1.0.tar.gz --json
```
预期输出：
```json
{
  "verified": true,
  "format": "logkb.bundle/v1",
  "generation_id": "run-20261021-01",
  "card_count": 1280,
  "point_count": 1280
}
```
> **安全防护**：校验器会自动拦截包含绝对路径、`../` 路径穿越攻击以及解包体积超限的文件。

#### 2. 抽查特定卡片内容 (`inspect`)
```bash
logkb inspect --bundle /data/kb-storage-engine-v1.0.tar.gz --card <CARD_ID>
```

---

### 步骤七：向量库暂存导入 (`import`)

在现场服务器上，将数据包导入 Qdrant。

> **前置条件**：现场服务器已按照 [第 2.1 节](#21-qdrant-向量数据库) 启动 Qdrant 数据库。

准备轻量级现场查询配置文件 `configs/query.json`（**无需配置 LLM 分析大模型**）：
```json
{
  "schema_version": "logkb.config/v1",
  "workspace": "/tmp/logkb-runtime",
  "embedding": {
    "base_url": "https://api.openai.com/v1",
    "api_key_env": "LOGKB_EMBEDDING_KEY",
    "model": "text-embedding-3-small",
    "dimensions": 1536,
    "distance": "Cosine",
    "batch_size": 32
  },
  "qdrant": {
    "url": "http://127.0.0.1:6333",
    "api_key_env": "LOGKB_QDRANT_KEY",
    "alias": "storage_engine_kb"
  }
}
```

执行暂存导入：
```bash
logkb import --bundle /data/kb-storage-engine-v1.0.tar.gz --config configs/query.json --stage-only
```
- 数据将写入名为 `kb_staging_<generation_id>` 的隔离临时集合。
- **不会影响当前正在运行的线上 Alias 别名**，避免写入未完成导致线上查询异常。

---

### 步骤八：原子切换 Alias 激活生效 (`activate`)

确认暂存数据导入无误后，原子切换 Alias：

```bash
logkb activate --config configs/query.json --generation run-20261021-01
```
输出：
```json
{
  "status": "activated",
  "generation": "run-20261021-01",
  "active_alias": "storage_engine_kb"
}
```
- Qdrant 的 Alias 会在毫秒级内无缝切向新集合，旧集合保留用于故障快速回滚。

---

### 步骤九：故障日志检索与证据排查 (`query`)

生产发生故障时，将告警日志输入工具，查询可能的原因和代码级证据：

```bash
logkb query --config configs/query.json \
  --repo storage-engine \
  --commit 1234567890abcdef1234567890abcdef12345678 \
  --text "replica write failed peer=node-2 err=110" \
  --top-k 3 --json
```

#### 输出结果解读：
```json
{
  "generation_id": "run-20261021-01",
  "status": "matched",
  "degraded": false,
  "matches": [
    {
      "card_id": "a1b2c3d4e5f6...",
      "matched_by": ["log_dense", "cause_dense"],
      "match_confidence": "uncalibrated",
      "score": 0.032,
      "card": {
        "direct_trigger": {
          "text": "writeToDisk call returned non-nil error"
        },
        "candidate_causes": [
          {
            "cause_id": "cause-1",
            "description": "Payload size exceeded disk quota on target node",
            "evidence_level": "source_supported"
          }
        ],
        "evidence": [
          {
            "evidence_id": "ev-1",
            "snippet": "if len(data) > 1000000 { ... return ErrDiskFull }"
          }
        ],
        "verification_steps": [
          {
            "step_id": "step-1",
            "read_only_action": "df -h /data"
          }
        ]
      }
    }
  ]
}
```
- **无需连接源码仓库**：`evidence` 字段直接携带对应代码上下文片段。
- **无需调用分析大模型**：仅需 Embedding 将输入日志向量化，毫秒级返回排查指引与验证命令。

---

### 步骤十：标注数据集评测 (`evaluate`)

评估当前向量知识库的准确率与 Recall 指标：
```bash
logkb evaluate \
  --config configs/query.json \
  --dataset testdata/labeled_dataset.jsonl \
  --output report.json
```
输出评测报告：
```json
{
  "total_queries": 200,
  "recall_at_1": 0.88,
  "recall_at_5": 0.94,
  "mrr": 0.902,
  "degraded_rate": 0.0
}
```

---

## 5. 离线/内网隔离机房 (Air-Gapped) 操作流程

针对金融专网、物理隔离涉密机房，建议的操作流转方案：

```text
┌────────────────────────────────────────────────────────┐
│ 1. 外部构建网络 (开发机 / CI 构建机)                   │
│   - 安装 logkb                                         │
│   - 配置代码路径与公网大模型 (GPT-4o / Embedding)       │
│   - 执行 logkb build 与 logkb export                   │
│   - 产出: kb-storage-engine-v1.0.tar.gz                │
└──────────────────────────┬─────────────────────────────┘
                           │ 刻录光盘 / 安全隔离单向摆渡
                           ▼
┌────────────────────────────────────────────────────────┐
│ 2. 内部生产隔离网络 (诊断服务器)                        │
│   - 安装运行 Qdrant (Docker 或原生二进制)              │
│   - 配置本地 Embedding (内网部署的 Ollama / vLLM)      │
│   - 执行 logkb verify 校验物理包                       │
│   - 执行 logkb import 导入本地 Qdrant                  │
│   - 执行 logkb activate 激活上线                       │
│   - 发生故障时执行 logkb query 秒级推演原因与证据        │
└────────────────────────────────────────────────────────┘
```

---

## 6. 退出码规范与排错指南

当命令在脚本或 CI/CD 中执行失败时，根据退出码快速定位问题：

| 退出码 | 类别 | 常见原因与解决方法 |
|:---:|---|---|
| **`0`** | 成功 | 执行成功。 |
| **`2`** | 参数/配置错误 | 缺少必填参数（如 `--config`、`--run-id`）或 JSON 配置字段格式不合法。请用 `doctor` 自检。 |
| **`3`** | 输入前置条件错误 | 源码仓库路径 `repo_path` 不存在，或 Git Ref/Commit 无法解析。 |
| **`4`** | 模型/配额超限 | HTTP 401（API Key 错误）、429（超出服务商速率配额）、Token 预算耗尽。请检查环境变量与配额。 |
| **`5`** | 包格式/完整性错误 | 知识包被篡改导致 SHA-256 不符，或包内发现 `../` 路径穿越风险。 |
| **`6`** | 数据库错误 | 目标 Qdrant 服务未启动（`connection refused`）或端口不通。请用 `curl http://127.0.0.1:6333/` 检查。 |
| **`7`** | 评测未达标 | 运行 `evaluate` 时评测指标低于预期门槛。 |
| **`130`**| 用户中断 | 用户通过终端按下 `Ctrl+C` 信号中断执行。 |
