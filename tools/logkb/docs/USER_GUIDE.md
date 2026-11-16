# LogKB 详细操作指导手册与运维指南

`logkb` 是一个完全独立的命令行工具。它从源码仓库扫描提取日志点，通过大模型构建结构化的“日志—触发条件—候选原因—排查证据”知识卡片，并生成可移植的向量知识库包 (`logkb.bundle/v1`)。

本文档严格按照**业务操作顺序**，详细介绍依赖准备、环境部署、全生命周期操作步骤（构建、增量更新、导出、校验、免库测试、导入、查询、评测）以及卸载与清理。

---

## 目录

1. [前置依赖清单与说明 (Qdrant 什么时候是必须的？)](#1-前置依赖清单与说明)
2. [外部依赖的安装、启动、验证与卸载 (Qdrant & 模型)](#2-外部依赖的安装启动验证与卸载)
3. [各平台工具包安装与环境配置](#3-各平台工具包安装与环境配置)
4. [配置文件详解与配置项说明 (`config.json`)](#4-配置文件详解与配置项说明-configjson)
   - [4.1 配置文件结构与模板说明](#41-配置文件结构与模板说明)
   - [4.2 顶层字段说明](#42-顶层字段说明)
   - [4.3 `source`：源码仓库与扫描范围配置](#43-source源码仓库与扫描范围配置)
   - [4.4 `analysis`：LLM 根因分析模型配置](#44-analysisllm-根因分析模型配置)
   - [4.5 `embedding`：向量化模型与距离度量配置](#45-embedding向量化模型与距离度量配置)
   - [4.6 `limits`：解析、限流与 Token 预算配置](#46-limits解析限流与-token-预算配置)
   - [4.7 `qdrant`：向量数据库与别名配置](#47-qdrant向量数据库与别名配置)
   - [4.8 不同场景快速配置速查](#48-不同场景快速配置速查)
5. [按顺序逐步操作指导 (Step-by-Step)](#5-按顺序逐步操作指导-step-by-step)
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
6. [独立测试知识库是否可用指南 (零外部依赖闭环验证)](#6-独立测试知识库是否可用指南-零外部依赖闭环验证)
7. [离线/内网隔离机房 (Air-Gapped) 操作流程](#7-离线内网隔离机房-air-gapped-操作流程)
8. [退出码规范与排错指南](#8-退出码规范与排错指南)

---

## 1. 前置依赖清单与说明

在开始使用前，请明确各阶段对外部组件的依赖边界：

### 💡 核心问题：Qdrant 向量数据库是不是必须的？

**答案：不是所有阶段都需要 Qdrant。在单机研发自测、CI 门禁与离线验证场景下，完全可以实现 0 外部依赖！**

| 阶段 / 命令 | 是否需要 Qdrant？ | 是否需要 LLM 分析模型？ | 是否需要 Embedding 服务？ | 是否需要源码仓库？ | 适用环境 |
|---|:---:|:---:|:---:|:---:|---|
| **代码扫描 (`scan`)** | ❌ 否 | ❌ 否 | ❌ 否 | **✅ 是** | 构建机 / 开发机 |
| **知识库构建 (`build`)** | ❌ 否 | **✅ 是** (可配置内置 Mock) | **✅ 是** (可配置内置 Mock) | **✅ 是** | 构建机 / CI |
| **增量更新 (`update`)** | ❌ 否 | **✅ 是** (仅分析变动文件) | **✅ 是** (仅变动文件向量化) | **✅ 是** | 构建机 / CI |
| **打包导出 (`export`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 构建机 |
| **离线校验 (`verify`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 任意机器 (纯离线) |
| **卡片抽查 (`inspect`)** | ❌ 否 | ❌ 否 | ❌ 否 | ❌ 否 | 任意机器 (纯离线) |
| **免库直接查询 (`query --bundle`)** | ❌ 否 (自含内存索引与真实余弦排序) | ❌ 否 | 可选 (无服务时自动降级词法匹配) | ❌ 否 (卡片自含代码证据) | 本地研发 / CI / 离线直查 |
| **免库独立评测 (`evaluate --bundle`)** | ❌ 否 (自含内存索引与真实余弦排序) | ❌ 否 | 可选 (内置余弦计算) | ❌ 否 | 本地研发 / CI / 离线验收 |
| **暂存导入 (`import`)** | 可选 (未配 Qdrant 时自动持久化本地副本) | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **切换激活 (`activate`)** | 可选 (未配 Qdrant 时更新本地活跃指针) | ❌ 否 | ❌ 否 | ❌ 否 | 现场机 / 诊断服务器 |
| **线上生产查询 (`query`)** | **✅ 是** (针对生产 Qdrant 别名) | ❌ 否 | **✅ 是** (将告警日志向量化) | ❌ 否 (卡片自含代码证据) | 现场机 / 诊断服务器 |

- **在源码构建侧**：完全不需要启动或安装 Qdrant。导出的知识库包中已经预先计算并包含了全部日志向量和原因向量。
- **在本地验收与独立测试侧**：直接通过 `--bundle <path>` 参数运行 `query` 或 `evaluate`，工具使用自包含的内存向量索引和真实余弦相似度计算，无需外部 Qdrant 即可实现精准验证。
- **在生产常态服务侧**：如果将知识库提供给集中式的分布式分析系统并发访问，可将其导入生产 Qdrant 实例通过 Alias 提供多路 RRF 检索服务。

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

### 2.3 使用 HuggingFace TEI (Text Embeddings Inference) CPU 部署 Embedding 向量服务

除了 Ollama 之外，还可以使用 HuggingFace 官方高性能推理引擎 **TEI (`text-embeddings-inference`) CPU 版** 直接加载标准 HuggingFace 模型目录（`.safetensors` / `pytorch_model.bin` / `.onnx`），并通过 OpenAI 兼容接口 (`/v1/embeddings`) 对接 `logkb`。

> **💡 宿主机前置条件**：
> - **CPU 指令集**：`x86_64 (amd64)` 宿主机需要支持 **AVX2** 指令集（缺少 AVX2 可能触发 `SIGILL` 异常退出）。
> - **可用内存**：建议至少预留 **1GB ~ 2GB+** 可用内存（视所选模型体积而定）。
> - **模型目录要求**：本地离线模型目录内必须包含 `config.json`、分词器文件（`tokenizer.json` / `tokenizer_config.json` / `vocab.txt`）以及权重文件（`model.safetensors` / `pytorch_model.bin` / `*.onnx`）。

---

#### 方式 A：通过主平台 Web 界面托管部署（推荐，支持下发至 Manager 或指定 Worker）

如果你同时部署了本分布式日志分析平台，可以直接在 Web 界面完成模型导入与 TEI 生命周期托管：

1. **准备工作**：
   - 若使用 **Docker 模式**，在目标节点（Manager 或目标 Worker）安装并启动 Docker Daemon；若处于内网离线环境，建议提前在目标节点导入镜像（`docker load -i tei-cpu.tar`），因为默认 `docker run` 仅在本机无镜像时才会尝试联网自动拉取 `ghcr.io/huggingface/text-embeddings-inference:cpu-1.5`。
   - 若使用 **原生二进制兜底模式**（无 Docker），需提前在目标节点准备好 `text-embeddings-router` 可执行文件（见下方方式 C）。
2. **界面操作步骤**：
   - 点击 Web 界面左侧边栏 **`🧬`（Embedding / TEI 部署）** 按钮。
   - 选择 **目标节点**（`manager` 或任意在线 Worker），查看 **宿主机体检** 结果（确认 `AVX2`、可用内存、Docker 或原生二进制状态）。
   - **导入模型**（二选一）：
     - **Web 分片上传**：选择本地 `.zip` / `.tar.gz` / `.tgz` 模型包，系统以 4MB 分片流式上传并安全解压校验（若下发至 Worker 会自动同步并在 SHA256 一致时秒传跳过）。
     - **本地路径注册**：如果模型目录已存放在 Manager 或目标 Worker 服务器磁盘上，直接输入绝对路径完成注册。
   - **部署并启动 TEI**：选择模型、确认运行模式（`auto` 自动优先 Docker，无 Docker 时兜底原生二进制）、监听地址（如跨机调用请填节点 IP 或 `0.0.0.0`）与端口（默认 `8081`），点击部署。
   - **验证与导出配置**：状态变为 `running` 后点击测试确认维度与延迟，随后一键复制生成的 `logkb` 配置片段即可。

---

#### 方式 B：在宿主机直接使用 Docker 容器部署

##### 1. 准备镜像与模型目录
```bash
# 联网环境直接拉取镜像（若离线内网，可在有网机执行 docker save 后拷贝至内网 docker load）
docker pull ghcr.io/huggingface/text-embeddings-inference:cpu-1.5
```
将离线下载好的 HuggingFace 模型目录放置在宿主机（例如 `/opt/models/bge-m3`）。

##### 2. 启动 TEI CPU 容器
```bash
docker run -d --name logkb-tei \
  -p 0.0.0.0:8081:80 \
  -v /opt/models/bge-m3:/data:ro \
  -e HF_HUB_OFFLINE=1 \
  -e OMP_NUM_THREADS=8 \
  ghcr.io/huggingface/text-embeddings-inference:cpu-1.5 \
  --model-id /data \
  --max-concurrent-requests 64 \
  --max-batch-tokens 4096 \
  --max-client-batch-size 16
```
> **说明**：`-e HF_HUB_OFFLINE=1` 强制完全离线加载挂载的 `/data` 目录，不会尝试连接 HuggingFace Hub。

##### 3. 停止与清理
```bash
docker stop logkb-tei && docker rm logkb-tei
```

---

#### 方式 C：直接在宿主机部署原生二进制（免 Docker 环境）

##### 1. 获取 `text-embeddings-router` 二进制
- **途径 1：从官方 Docker 镜像直接提取（无需 Rust 编译环境）**
  在任意有 Docker 的机器上提取二进制并拷贝到目标宿主机：
  ```bash
  docker create --name tei-extract ghcr.io/huggingface/text-embeddings-inference:cpu-1.5
  docker cp tei-extract:/usr/local/bin/text-embeddings-router ./text-embeddings-router
  docker rm tei-extract

  # 拷贝至目标宿主机后安装到标准路径
  sudo install -m 0755 ./text-embeddings-router /usr/local/bin/text-embeddings-router
  text-embeddings-router --version
  ```
- **途径 2：使用 Cargo 源码编译**
  ```bash
  git clone https://github.com/huggingface/text-embeddings-inference.git
  cd text-embeddings-inference
  cargo install --path router -F candle -F mkl --no-default-features
  sudo install -m 0755 ~/.cargo/bin/text-embeddings-router /usr/local/bin/text-embeddings-router
  ```

##### 2. 命令行直接启动或配置 systemd 服务
- **临时前台/调试启动**：
  ```bash
  HF_HUB_OFFLINE=1 OMP_NUM_THREADS=8 \
  /usr/local/bin/text-embeddings-router \
    --model-id /opt/models/bge-m3 \
    --hostname 0.0.0.0 \
    --port 8081 \
    --max-concurrent-requests 64 \
    --max-batch-tokens 4096 \
    --max-client-batch-size 16
  ```
- **注册为 systemd 常驻服务（生产推荐）**：
  创建 `/etc/systemd/system/tei-embedding.service`：
  ```ini
  [Unit]
  Description=HuggingFace TEI CPU Embedding Service
  After=network.target

  [Service]
  Type=simple
  User=root
  Environment="HF_HUB_OFFLINE=1"
  Environment="OMP_NUM_THREADS=8"
  ExecStart=/usr/local/bin/text-embeddings-router --model-id /opt/models/bge-m3 --hostname 0.0.0.0 --port 8081 --max-concurrent-requests 64 --max-batch-tokens 4096 --max-client-batch-size 16
  Restart=always
  RestartSec=5

  [Install]
  WantedBy=multi-user.target
  ```
  启动并设置开机自启：
  ```bash
  sudo systemctl daemon-reload
  sudo systemctl enable --now tei-embedding
  sudo systemctl status tei-embedding
  ```

##### 3. 停止与卸载清理
```bash
sudo systemctl stop tei-embedding
sudo systemctl disable tei-embedding
sudo rm -f /etc/systemd/system/tei-embedding.service
sudo systemctl daemon-reload
sudo rm -f /usr/local/bin/text-embeddings-router
```

---

#### 4. 验证 TEI 服务可用性
```bash
# 1. 健康检查（返回 HTTP 200 即就绪）
curl -i http://127.0.0.1:8081/health

# 2. 向量推理测试
curl http://127.0.0.1:8081/v1/embeddings \
  -H "Content-Type: application/json" \
  -d '{
    "input": "replica write failed peer=node-2 err=110"
  }'
```

---

#### 5. 在 LogKB 中对接 TEI 的配置写法

在 `configs/config.json` 或 `configs/query.json` 中配置 `embedding` 段（注意 `base_url` 需以 `/v1` 结尾，`dimensions` 与模型 `config.json` 中的 `hidden_size` 一致）：

```json
{
  "schema_version": "logkb.config/v1",
  "workspace": "/var/logkb/work",
  "embedding": {
    "base_url": "http://127.0.0.1:8081/v1",
    "api_key_env": "",
    "model": "bge-m3",
    "dimensions": 1024,
    "distance": "Cosine",
    "document_prefix": "",
    "query_prefix": "",
    "batch_size": 32
  }
}
```
> **提示**：如果使用 `BAAI/bge-small-zh-v1.5` 或 `BAAI/bge-large-zh-v1.5` 等 `bge-*` 系列（非 `bge-m3`），建议将 `query_prefix` 设为 `"为这个句子生成表示以用于检索相关文章："`（英文版设为 `"Represent this sentence for searching relevant passages: "`）。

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

## 4. 配置文件详解与配置项说明 (`config.json`)

`logkb` 使用 JSON 格式的配置文件（遵循 `logkb.config/v1` Schema）统一驱动扫描、构建、增量更新、导入激活与检索评测全流程。仓库在 `configs/` 目录下提供了两份模板：
- `configs/config.template.json`：完整全量配置模板，适用于 `doctor`、`scan`、`build`、`update` 等全部命令。
- `configs/query.template.json`：查询侧精简参考模板，突出运行检索时真正需要关注的 `workspace`、`embedding` 与 `qdrant` 字段。

> **⚠️ 配置校验提示**：`logkb` 解析配置文件时启用了严格模式（禁止未知字段 `DisallowUnknownFields`），并且 `LoadConfig` 会校验 `schema_version`、`source.*`、`workspace`、`analysis.base_url/model`、`embedding.base_url/model/dimensions` 与 `qdrant.url/alias` 等必填项。若现场查询环境不涉及源码扫描与 LLM 分析，建议以 `configs/config.template.json` 为基础保留上述字段的占位值（例如 `analysis.base_url` 填 `"mock://llm"`、`source.repo_path` 填 `"."`），仅按需修改 `workspace`、`embedding` 与 `qdrant`。

---

### 4.1 配置文件结构与模板说明

完整配置文件由 2 个顶层字段和 5 个功能配置块组成：

```json
{
  "schema_version": "logkb.config/v1",
  "workspace": "/tmp/logkb-workspace",
  "source": { ... },
  "analysis": { ... },
  "embedding": { ... },
  "limits": { ... },
  "qdrant": { ... }
}
```

---

### 4.2 顶层字段说明

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `schema_version` | `string` | **是** | `"logkb.config/v1"` | 配置文件格式版本标识。加载时严格校验必须为 `"logkb.config/v1"`，不匹配将直接报错并退出（退出码 `2`）。 |
| `workspace` | `string` | **是** | `"/tmp/logkb-workspace"` | 本地工作区根目录。用于持久化构建任务状态（`runs/<run_id>/`，支撑 `status`/`resume`/`update` 断点续建与增量继承）、产物导出源数据，以及未连接在线 Qdrant 时的本地向量快照（`qdrant_store/`）。 |

---

### 4.3 `source`：源码仓库与扫描范围配置

用于指定 `scan`、`build`、`update` 阶段需要分析的源码仓库位置、版本标识与过滤规则。

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `source.repo_path` | `string` | **是** | `"/path/to/source/repo"` | 待扫描的目标源码仓库本地目录路径。`doctor` 会校验该目录是否存在；`scan`、`build`、`update` 会遍历此目录提取日志点与函数上下文。 |
| `source.repo_id` | `string` | **是** | `"storage-engine"` | 仓库的逻辑名称标识。会写入每张知识卡片、归档 Manifest 以及 Qdrant Payload 中，用于多仓库知识隔离及 `query --repo` 过滤检索。 |
| `source.ref` | `string` | **是** | `"main"` | 目标 Git 分支、Tag 或 40 位 Commit SHA。扫描时自动解析为精确 Commit Hash（非 Git 目录或无法解析时基于 `repo_path:ref` 生成确定性指纹），写入卡片 `source_commit` 字段用于代码版本匹配。 |
| `source.languages` | `string[]` | **是** | `["cpp", "go"]` | 需要扫描提取日志点的编程语言列表（至少 1 项）。支持 `"go"`、`"cpp"`、`"python"`、`"java"`、`"rust"` 或 `"all"`，决定哪些扩展名的文件会被纳入扫描范围。 |
| `source.exclude` | `string[]` | 否 | `["vendor/**", "third_party/**", "build/**"]` | 排除扫描的路径模式列表（支持 glob 通配符与 `dir/**` 前缀）。用于跳过第三方依赖、编译产物与测试桩目录，减少无关扫描并节省 LLM Token。（隐藏目录如 `.git` 与符号链接会自动跳过。） |
| `source.product_versions` | `string[]` | 否 | `["1.0.0"]` | 当前源码对应的产品发布版本号列表。会写入生成的知识卡片与 Manifest 元数据中，便于线上按产品版本追踪和排查。 |
| `source.log_rule_mode` | `string` | 否 | `"merge"` | 自定义日志规则与内置规则的结合模式：`"merge"`（默认，用户规则优先，未命中时回退内置规则）或 `"override"`（仅使用 `log_rules`，屏蔽内置规则）。 |
| `source.log_rules` | `object[]` | 否 | `[]` | 自定义日志函数/宏识别规则列表，适配老旧代码库中不同命名与参数顺序（支持 `languages`、`style`、`names`/`name_regex`、`level`、`format.arg_index`/`template_style`、`params_from`）。 |

> **自定义老项目日志规则示例**（当参数顺序与内置规则不同时，如 `TRACE_LOG(MOD_IO, level, file, line, "fmt %d", arg)`）：
> ```json
> "log_rule_mode": "merge",
> "log_rules": [
>   {
>     "id": "cpp-trace",
>     "languages": ["cpp"],
>     "style": "call",
>     "names": ["TRACE_LOG"],
>     "level": { "arg_index": 1, "map": { "3": "ERROR" }, "default": "INFO" },
>     "format": { "arg_index": 4, "template_style": "printf" },
>     "params_from": 5
>   }
> ]
> ```

---

### 4.4 `analysis`：LLM 根因分析模型配置

用于配置 `build`、`update`、`resume` 阶段调用大模型进行日志触发条件与候选原因推演的参数。**`query`、`import`、`activate`、`verify`、`evaluate` 等现场阶段不会调用此模型。**

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `analysis.base_url` | `string` | **是** | `"https://api.openai.com/v1"` | OpenAI 兼容的 Chat Completions API 基础地址。设为 `"mock://llm"`（或非 `http` 开头）时启用内置 Mock LLM，无需网络和密钥即可完成 CI 闭环自测。 |
| `analysis.api_key_env` | `string` | 否 | `"LOGKB_ANALYSIS_KEY"` | 存放 LLM API Key 的**环境变量名**（非明文密钥本身），避免凭据泄露。`doctor` 会检查该环境变量是否非空；本地免鉴权模型可留空 `""`。 |
| `analysis.model` | `string` | **是** | `"gpt-4o"` | 用于分析代码上下文并生成知识卡片的大模型名称。参与计算 `analysis_profile` 指纹，直接影响生成卡片的 `card_id` 唯一标识。 |
| `analysis.revision` | `string` | 否 | `"unverified"` | 模型权重或服务版本修订标识（如 `"2026-01"`）。与 `model`、Prompt 版本共同参与 `analysis_profile` 指纹计算，用于区分同名模型的不同版本。 |
| `analysis.context_window` | `int` | 否 | `32768` | 模型上下文窗口容量上限（Schema 要求 `>= 1`），用于记录和约束模型可用上下文能力。 |
| `analysis.max_input_tokens` | `int` | 否 | `12000` | 单次分析请求允许的输入 Token 上限（Schema 要求 `>= 1`），防止超长上下文触发模型接口截断或报错。 |
| `analysis.max_output_tokens` | `int` | 否 | `4096` | 单次分析请求允许的最大输出 Token 数（Schema 要求 `>= 1`），用于预留结构化 JSON 卡片生成的输出空间。 |
| `analysis.temperature` | `float` | 否 | `0` | 采样温度（范围 `0 ~ 2`）。推荐设为 `0` 或 `0.1`，以保证根因分析结果稳定、可复现且符合结构化 JSON 约束。 |
| `analysis.timeout_seconds` | `int` | 否 | `180` | 单次 LLM HTTP 请求超时时间（秒）。未配置或 `<= 0` 时默认 `180` 秒；内网推理较慢时可适当调大。 |
| `analysis.concurrency` | `int` | 否 | `4` | 构建期并发执行日志点分析的 Worker 协程数量（`<= 0` 时自动降为 `1`）。调大可提升构建吞吐，但需结合服务商并发限制与 `limits` 配额权衡。 |
| `analysis.stream` | `bool` | 否 | `false` | 控制调用大模型 `/chat/completions` 时是否使用 SSE 流式响应。**无论配置为 `true` 还是 `false`，客户端都会在请求体中显式携带 `"stream": true/false`**，以避免不同模型服务/网关默认行为不一致导致解析失败；当内网代理存在首包/空闲超时或模型强制流式时可设为 `true`。 |

---

### 4.5 `embedding`：向量化模型与距离度量配置

用于将知识卡片（`log_dense` 日志向量与 `cause_dense` 原因向量）以及现场告警日志转化为稠密向量。**构建端与查询端必须使用完全一致的 `embedding` 配置（模型、维度、距离、前缀），否则会导致检索精度严重下降或维度校验失败。**

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `embedding.base_url` | `string` | **是** | `"https://api.openai.com/v1"` | OpenAI 兼容的 `/v1/embeddings` 接口基础地址（须以 `/v1` 结尾，如 Ollama 为 `http://127.0.0.1:11434/v1`，TEI 为 `http://127.0.0.1:8081/v1`）。设为 `"mock://embed"` 时启用内置 Mock Embedding。 |
| `embedding.api_key_env` | `string` | 否 | `"LOGKB_EMBEDDING_KEY"` | 存放 Embedding 服务 API Key 的**环境变量名**；使用本地 Ollama / TEI 无鉴权服务时留空 `""`。 |
| `embedding.model` | `string` | **是** | `"text-embedding-3-small"` | Embedding 模型名称（如 `"bge-m3"`、`"nomic-embed-text"`）。参与 `embedding_profile` 指纹计算，用于校验构建与查询侧模型一致性。 |
| `embedding.revision` | `string` | 否 | `"unverified"` | Embedding 模型版本标识，参与 `embedding_profile` 指纹计算。 |
| `embedding.dimensions` | `int` | **是** | `1536` | 模型输出向量维度（正整数）。用于校验接口返回的向量长度、创建 Qdrant 集合的向量空间以及初始化离线内存索引。**必须与模型实际输出维度严格一致**（如 `bge-m3` 为 `1024`，`nomic-embed-text` 为 `768`）。 |
| `embedding.distance` | `string` | **是** | `"Cosine"` | 向量相似度度量方式，支持 `"Cosine"`（余弦，默认且推荐）、`"Dot"`（点积）、`"Euclid"`（欧氏距离）。选择 `"Cosine"` 时会对输入/输出向量执行 L2 归一化校验。 |
| `embedding.document_prefix` | `string` | 否 | `""` | 构建阶段对文档文本向量化时自动拼接的前缀（部分模型如 `e5` 系列要求 `"passage: "`，`bge-m3` 留空即可）。 |
| `embedding.query_prefix` | `string` | 否 | `""` | 查询阶段对告警日志文本向量化时自动拼接的前缀（如 `bge-large-zh-v1.5` 建议设为 `"为这个句子生成表示以用于检索相关文章："`，`bge-m3` 留空即可）。 |
| `embedding.batch_size` | `int` | 否 | `32` | 单次批量调用 `/v1/embeddings` 接口的文本条数（默认 `32`），用于控制构建阶段向量化的请求批次大小。 |

---

### 4.6 `limits`：解析、限流与 Token 预算配置

用于约束源码上下文提取规模与 LLM 调用配额，防止超大仓库或异常循环导致成本失控或触发 API 限流。

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `limits.parse_workers` | `int` | Schema 必填 | `4` | 源码解析阶段的工作协程数配置（`>= 1`），用于控制本地 AST 解析并行度。 |
| `limits.max_call_depth` | `int` | Schema 必填 | `2` | 从日志点所在函数向上/向下追溯调用链上下文的最大深度（`>= 0`）。调大可获取更深层的跨函数证据，但会增加输入 Token 消耗。 |
| `limits.max_context_symbols` | `int` | Schema 必填 | `20` | 单个日志点上下文打包时允许收集的最大关联符号数（`>= 1`），避免庞大函数引入过多无关代码干扰 LLM 判断。 |
| `limits.requests_per_minute` | `int` | Schema 必填 | `60` | `BudgetManager` 滑动窗口内的每分钟最大 LLM 请求数配额（RPM，`>= 1`），用于匹配上游模型服务商速率限制。 |
| `limits.tokens_per_minute` | `int` | Schema 必填 | `120000` | `BudgetManager` 滑动窗口内的每分钟最大 Token 消耗配额（TPM，`>= 1`），防止短时间突发流量触发 429 限流。 |
| `limits.max_total_tokens` | `int` | Schema 必填 | `20000000` | 单次构建任务允许消耗的总 Token 预算上限（`>= 1`）。一旦累计消耗触及上限，后续待处理日志点将被自动标记为 `quarantined`（隔离）并停止扣费。 |
| `limits.max_retries` | `int` | Schema 必填 | `3` | 模型或外部请求失败时的最大重试次数配置（`>= 0`）。 |

---

### 4.7 `qdrant`：向量数据库与别名配置

用于配置生产阶段集中式向量存储与零停机切换机制。

| 配置项 | 类型 | 是否必填 | 默认值 / 示例 | 在项目中的作用 |
|---|---|:---:|---|---|
| `qdrant.url` | `string` | **是** | `"http://127.0.0.1:6333"` | Qdrant HTTP 服务地址。仅做源码构建、`--bundle` 离线免库查询或使用本地 `workspace/qdrant_store` 快照时，可填 `"mock://qdrant"`（不可留空）。 |
| `qdrant.api_key_env` | `string` | 否 | `"LOGKB_QDRANT_KEY"` | 存放 Qdrant 访问密钥的**环境变量名**；未开启鉴权的本地或内网 Qdrant 实例留空 `""`。 |
| `qdrant.alias` | `string` | **是** | `"storage_engine_kb"` | 线上检索使用的 Qdrant 集合别名（Alias）。`import --stage-only` 会将数据导入临时集合 `kb_staging_<generation_id>`，随后 `activate` 将该 `alias` 原子切换至新集合，实现无中断发布与秒级回滚。 |

---

### 4.8 不同场景快速配置速查

| 使用场景 | `source` | `analysis` | `embedding` | `qdrant` |
|---|---|---|---|---|
| **1. 纯离线 / CI 闭环测试** | 指向测试源码目录 | `base_url: "mock://llm"` | `base_url: "mock://embed"`，`dimensions: 128` | `url: "mock://qdrant"` |
| **2. 构建机源码建库 (`build`/`export`)** | 填写真实仓库路径、`languages` 与 `exclude` | 填写真实 LLM 服务地址与 `api_key_env` | 填写与现场一致的模型、`dimensions` 与前缀 | 可填 `"mock://qdrant"`（构建不依赖库） |
| **3. 现场免库直接排查 (`query --bundle`)** | 保留占位配置 | `base_url: "mock://llm"` | 填写与建库一致的本地 Ollama/TEI（无服务时自动词法降级） | `url: "mock://qdrant"` |
| **4. 现场生产 Qdrant 服务 (`import`/`activate`/`query`)** | 保留占位配置 | `base_url: "mock://llm"` | 填写与建库一致的本地 Ollama/TEI 或云端服务 | 填写生产 `http://<ip>:6333` 与目标 `alias` |

---

## 5. 按顺序逐步操作指导 (Step-by-Step)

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

- **Go AST 深度解析**：向上递归回溯语法树，精准提取外层宿主函数符号（包括结构体指针 Receiver，例如 `(*ChunkManager).WriteChunk`）；除了标准库 `log/slog` 之外，全面支持 `uber-go/zap`、`console` 及项目中常见的各种自定义 Logger。
- **C++ 上下文与多行宏还原**：跟踪大括号作用域以推导函数签名；支持跨多行宏参数累加还原与 `LOG(ERROR) << ...` 流式输出的模板拼接还原。
- **解析质量评估**：自动为提取点标记 `full_ast`（完整 AST 符号与行号边界）或 `partial_ast` / `lexical_only`。

---

### 步骤三：执行知识库构建 (`build` / `status` / `resume`)

本阶段以日志点为中心提取外层函数、分支条件证据包，调用大模型分析候选原因，并调用 Embedding 服务生成向量，存入本地工作目录。

#### 1. 启动构建
必须传入 `--run-id`（不可变构建批次标识）：
```bash
logkb build --config configs/config.json --run-id run-20261021-01
```

- **上下文证据收集**：依据 AST 截取完整的函数作用域边界；若日志点位于 `if` 异常保护分支内，自动识别分支条件表达式中被调用的 Callee 函数，生成 `callee_function` 证据项与因果转移边（Edge）。
- **Token 预算与限流保护**：内置 `BudgetManager`，实时统计估算消耗，防止突发流量触发服务商 RPM/TPM 限流或账户预算超支。
- **真实向量生成与元数据持久化**：自动为日志模板以及排查原因生成 `log_dense` 与 `cause_dense` 双向量；构建完成后原子落盘 `metadata.json`（记录全局源文件哈希快照、向量维度与成功计数）。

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

当研发提交了新版本代码时，使用 `--base-run-id` 指定基线运行进行秒级增量比对：
```bash
logkb update --config configs/config.json --base-run-id run-20261021-01 --run-id run-20261021-02
```
- **哈希差异比对**：读取基线运行的 `metadata.json`，比对前后快照中每个文件的 SHA-256 校验和。
- **无损继承复用**：未修改文件的日志点卡片和双向量全部直接继承至新运行批次，无需重复调用 LLM 或 Embedding。
- **局部重算**：仅对新增或变动文件中的日志点重新调用模型分析，构建效率提升 10~50 倍。

---

### 步骤五：打包导出知识库 (`export`)

构建完成后，将所有生成的卡片、双向量数据、校验规范与 Hash 校验和打包为单独的归档文件：

```bash
logkb export \
  --workspace /tmp/logkb-workspace \
  --run-id run-20261021-01 \
  --output /data/kb-storage-engine-v1.0.tar.gz
```
- **纯静态自包含**：读取工作区实际计算生成的向量与卡片数据，打包生成包含 `manifest.json`、`cards/*.jsonl`、`vectors/*.jsonl` 的 `logkb.bundle/v1` 归档。
- 输出的 `kb-storage-engine-v1.0.tar.gz` 是**完全自包含**的逻辑知识包，无需源码即可在离线环境中完成检索与评测。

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

> **前置条件**：现场服务器若已按照 [第 2.1 节](#21-qdrant-向量数据库) 启动 Qdrant 数据库，将自动推送到 Qdrant 集群；若现场未运行 Qdrant，工具也会自动在工作区保存本地快照，确保离线可用。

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
- **双轨暂存机制**：
  1. 若配置了有效的 Qdrant HTTP 服务，数据将写入名为 `kb_staging_<generation_id>` 的隔离临时集合，并创建各元数据字段索引（Payload Indexes）。**不会影响当前正在运行的线上 Alias 别名**。
  2. 同时在 `workspace/qdrant_store/` 目录下生成持久化的本地 JSON 快照副本，以便在断网或数据库重启时快速恢复或免库查询。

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
  "active_alias": "storage_engine_kb",
  "target_collection": "kb_staging_run-20261021-01"
}
```
- **毫秒级原子切换**：Qdrant 的 Alias 会在毫秒级内无缝切向新集合，旧集合保留用于故障快速回滚。
- **本地指针同步**：同步更新 `workspace/qdrant_store/active_alias.json`，确保本地检索与服务端状态完全一致。

---

### 步骤九：故障日志检索与证据排查 (`query`)

生产发生故障或本地排查时，将告警日志输入工具，查询可能的原因和代码级证据。

#### 方式 A：免库离线直接检索 (无需 Qdrant 数据库，研发与 CI 首选)
直接指定 `--bundle` 知识包，利用内置内存向量引擎与真实余弦相似度计算完成匹配：
```bash
logkb query --config configs/query.json \
  --bundle /data/kb-storage-engine-v1.0.tar.gz \
  --text "replica write failed peer=node-2 err=110" \
  --top-k 3
```
> **💡 智能降级保障**：如果在未启动 Embedding 服务的纯静态断网环境中查询，工具会自动触发 `lexical_fallback`（基于日志模板与字符特征的词法降级检索），依然能够稳定召回对应知识卡片与代码证据。

#### 方式 B：连接生产 Qdrant 服务端检索 (集中式平台推荐)
```bash
logkb query --config configs/query.json \
  --repo storage-engine \
  --commit 1234567890abcdef1234567890abcdef12345678 \
  --text "replica write failed peer=node-2 err=110" \
  --top-k 3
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
      "score": 0.892,
      "card": {
        "symbol": "(*ChunkManager).WriteChunk",
        "source_location": {
          "file": "storage/chunk.go",
          "start_line": 142,
          "end_line": 168
        },
        "log": {
          "raw_format": "replica write failed peer=%s err=%d",
          "level": "ERROR"
        },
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
- **无需调用分析大模型**：仅需 Embedding 将输入日志向量化（或降级为模板比对），毫秒级返回排查指引与验证命令。

---

### 步骤十：标注数据集评测 (`evaluate`)

评估当前向量知识库的准确率与 Recall 指标。评测同样支持**免库独立评测**与**基于数据库评测**两种方式：

#### 方式 A：免库独立质量评测 (推荐)
直接通过 `--bundle` 对打包归档进行脱机评测，无需启动 Qdrant 数据库：
```bash
logkb evaluate \
  --config configs/query.json \
  --bundle /data/kb-storage-engine-v1.0.tar.gz \
  --dataset testdata/labeled_dataset.jsonl \
  --output report.json
```

#### 方式 B：针对已导入的 Qdrant 集合评测
```bash
logkb evaluate \
  --config configs/query.json \
  --dataset testdata/labeled_dataset.jsonl \
  --output report.json
```

评测数据集 `labeled_dataset.jsonl` 每行为一个 JSON 对象：
```json
{"log_text": "chunk allocation failure", "expected_card_id": "a1b2c3d4e5f6..."}
{"log_text": "replica write timeout node=node-2", "expected_card_id": "c7d8e9f0..."}
```

输出评测报告：
```json
{
  "total_queries": 200,
  "recall_at_1": 0.88,
  "recall_at_5": 0.94,
  "mrr": 0.902,
  "degraded_rate": 0.0,
  "uncalibrated_rate": 1.0
}
```
- `recall_at_1`：首位推荐即命中目标卡片的比例（首推准确率）。
- `recall_at_5`：Top-5 候选包含目标卡片的比例（候选召回率）。
- `mrr` (Mean Reciprocal Rank)：平均倒数排名，衡量命中结果在推荐列表中的靠前程度。

---

## 6. 独立测试知识库是否可用指南 (零外部依赖闭环验证)

在开发阶段、CI/CD 自动化流水线，或者没有网络访问外网大模型及数据库的隔离测试环境中，你可以按照以下步骤在 **1 分钟内完成知识库全流程的独立闭环验证**。

### 6.1 零外部依赖测试原理解析
1. **Mock 模型支持**：`logkb` 内置了 Mock LLM 与 Mock Embedding 引擎。在配置中设置 `base_url` 为 `mock://llm` 与 `mock://embed`，即可在无需任何 API Key 与网络连接的情况下完成构建。
2. **免库向量计算**：`logkb` 内置了基于单指令优化的纯 Go 余弦相似度计算与内存向量索引。通过 `--bundle` 参数，可以直接加载 `tar.gz` 内的向量并进行 RRF 融合排序与降级词法检索。

### 6.2 独立端到端验证五步法

```bash
# 步骤 1：准备测试配置 test_config.json
cat <<EOF > /tmp/test_config.json
{
  "schema_version": "logkb.config/v1",
  "source": {
    "repo_path": "./test_repo",
    "repo_id": "storage-engine",
    "ref": "main",
    "languages": ["go"],
    "exclude": [],
    "product_versions": ["v1.0.0"]
  },
  "workspace": "/tmp/test_workspace",
  "analysis": {
    "base_url": "mock://llm",
    "model": "mock-model",
    "context_window": 32768,
    "max_input_tokens": 8000,
    "max_output_tokens": 4096,
    "temperature": 0.1,
    "timeout_seconds": 30,
    "concurrency": 2
  },
  "embedding": {
    "base_url": "mock://embed",
    "model": "mock-embed",
    "dimensions": 128,
    "distance": "Cosine",
    "batch_size": 16
  },
  "limits": {
    "parse_workers": 2,
    "max_call_depth": 3,
    "max_context_symbols": 5,
    "requests_per_minute": 60,
    "tokens_per_minute": 100000,
    "max_total_tokens": 1000000,
    "max_retries": 2
  },
  "qdrant": {
    "url": "mock://qdrant",
    "alias": "test_kb"
  }
}
EOF

# 步骤 2：执行知识库构建与状态检查
./bin/logkb build --config /tmp/test_config.json --run-id run-ci-001
./bin/logkb status --workspace /tmp/test_workspace --run-id run-ci-001 --json

# 步骤 3：导出全量知识库归档包
./bin/logkb export --workspace /tmp/test_workspace --run-id run-ci-001 --output /tmp/kb.bundle.tar.gz

# 步骤 4：离线防穿透与格式校验 (断言 verified=true)
./bin/logkb verify --bundle /tmp/kb.bundle.tar.gz --json

# 步骤 5：免库直接检索与精准命中验证
./bin/logkb query --config /tmp/test_config.json --bundle /tmp/kb.bundle.tar.gz --text "chunk allocation failure" --top-k 3
```

---

## 7. 离线/内网隔离机房 (Air-Gapped) 操作流程

针对金融专网、物理隔离涉密机房，建议的操作流转方案：

```text
┌────────────────────────────────────────────────────────┐
│ 1. 外部构建网络 (开发机 / CI 构建机)                   │
│   - 安装 logkb                                         │
│   - 配置代码路径与公网大模型 (GPT-4o / Embedding)       │
│   - 执行 logkb build 与 logkb export                   │
│   - 执行 logkb verify 确保包哈希校验通过               │
│   - 执行 logkb query --bundle 快速自验检索效果          │
│   - 产出: kb-storage-engine-v1.0.tar.gz                │
└──────────────────────────┬─────────────────────────────┘
                           │ 刻录光盘 / 安全隔离单向摆渡
                           ▼
┌────────────────────────────────────────────────────────┐
│ 2. 内部生产隔离网络 (诊断服务器)                        │
│   - 执行 logkb verify 校验物理包完整性与防路径穿越     │
│   - (方案一：免库运行) 直接 logkb query --bundle 检索   │
│   - (方案二：服务化运行) 启动本地 Qdrant 与 Ollama      │
│     * 执行 logkb import 导入本地 Qdrant                │
│     * 执行 logkb activate 激活上线                     │
│     * 故障时秒级排查推演原因与代码证据                 │
└────────────────────────────────────────────────────────┘
```

---

## 8. 退出码规范与排错指南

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
