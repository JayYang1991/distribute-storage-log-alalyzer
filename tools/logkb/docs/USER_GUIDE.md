# LogKB 跨平台使用手册与运维指南

`logkb` 是一个用于生产级日志知识提取与检索的独立命令行工具。它从源码仓库扫描提取日志点，通过大模型构建结构化的“日志—触发条件—候选原因—排查证据”知识卡片，并生成可移植的向量知识库包 (`logkb.bundle/v1`)。

本文档包含 **Linux**、**Windows**、**macOS** 以及 **离线/内网气隙隔离环境 (Air-gapped)** 的详细安装、环境配置与实战操作指引。

---

## 1. 发布包下载与校验

从 GitHub Release 下载对应平台的预编译发布包：

| 平台与架构 | 发布包文件名 | 包含内容 |
|---|---|---|
| **Linux (x86_64 / amd64)** | `logkb-linux-amd64.tar.gz` | `bin/logkb`、配置模板、Schemas、Prompt、Docs |
| **Linux (aarch64 / arm64)** | `logkb-linux-arm64.tar.gz` | `bin/logkb`、配置模板、Schemas、Prompt、Docs |
| **Windows (x86_64 / amd64)** | `logkb-windows-amd64.zip` | `bin/logkb.exe`、配置模板、Schemas、Prompt、Docs |

### 校验下载完整性 (以 Linux amd64 为例)
```bash
sha256sum -c SHA256SUMS --ignore-missing
```

---

## 2. Linux 平台使用指南 (RHEL / CentOS / Rocky / Ubuntu / Debian)

### 2.1 安装与目录组织
```bash
# 1. 解压至工作目录或推荐安装路径
mkdir -p /opt/logkb
tar -zxvf logkb-linux-amd64.tar.gz -C /opt/logkb --strip-components=1
cd /opt/logkb

# 2. 赋予执行权限并加入 PATH (可选)
chmod +x bin/logkb
export PATH="/opt/logkb/bin:$PATH"
```

### 2.2 环境变量配置
为保证安全，API 密钥通过环境变量传递，不写入配置文件：
```bash
# 在 ~/.bashrc 或部署脚本中配置：
export LOGKB_ANALYSIS_KEY="sk-your-analysis-llm-key"
export LOGKB_EMBEDDING_KEY="sk-your-embedding-key"
export LOGKB_QDRANT_KEY=""  # 本地无鉴权可留空
```

### 2.3 配置文件准备 (`configs/config.json`)
```json
{
  "schema_version": "logkb.config/v1",
  "source": {
    "repo_path": "/data/git/storage-engine",
    "repo_id": "storage-engine",
    "ref": "v2.4.0",
    "languages": ["cpp", "go"],
    "exclude": ["vendor/**", "third_party/**", "build/**"],
    "product_versions": ["2.4.0"]
  },
  "workspace": "/var/logkb/work",
  "analysis": {
    "base_url": "https://api.openai.com/v1",
    "api_key_env": "LOGKB_ANALYSIS_KEY",
    "model": "gpt-4o",
    "context_window": 32768,
    "max_input_tokens": 12000,
    "max_output_tokens": 4096,
    "temperature": 0,
    "timeout_seconds": 180,
    "concurrency": 4
  },
  "embedding": {
    "base_url": "https://api.openai.com/v1",
    "api_key_env": "LOGKB_EMBEDDING_KEY",
    "model": "text-embedding-3-small",
    "dimensions": 1536,
    "distance": "Cosine",
    "batch_size": 32
  },
  "limits": {
    "parse_workers": 4,
    "max_call_depth": 2,
    "max_context_symbols": 20,
    "requests_per_minute": 60,
    "tokens_per_minute": 120000,
    "max_total_tokens": 20000000,
    "max_retries": 3
  },
  "qdrant": {
    "url": "http://127.0.0.1:6333",
    "api_key_env": "LOGKB_QDRANT_KEY",
    "alias": "storage_engine_kb"
  }
}
```

### 2.4 典型工作流执行

#### ① 自检与日志点盘点 (Scan)
```bash
# 验证配置和连通性
logkb doctor --config configs/config.json

# 仅离线扫描源码仓库，输出所有发现的日志调用点清单 (无需联网调用模型)
logkb scan --config configs/config.json --output /tmp/scanned_sites.json
```

#### ② 知识库构建与断点恢复 (Build & Resume)
```bash
# 启动分析与向量构建流水线
logkb build --config configs/config.json --run-id run-20261021

# 查看当前任务进度
logkb status --workspace /var/logkb/work --run-id run-20261021 --json

# 若执行中因断网或超时中断，使用相同 run-id 断点续建（自动复用已成功卡片）：
logkb resume --config configs/config.json --run-id run-20261021
```

#### ③ 导出与离线校验 (Export & Verify)
```bash
# 导出独立的 *.tar.gz 知识库包
logkb export --workspace /var/logkb/work --run-id run-20261021 --output /data/kb-storage-v2.4.0.tar.gz

# 离线校验完整性（检查文件哈希、防路径穿越校验）：
logkb verify --bundle /data/kb-storage-v2.4.0.tar.gz --json
```

---

## 3. Windows 平台使用指南 (Windows 10 / 11 / Server)

在 Windows 平台推荐使用 **PowerShell 7+** 或系统自带的 Windows PowerShell。

### 3.1 解压与安装 (PowerShell)
```powershell
# 1. 创建目录并解压
New-Item -ItemType Directory -Path "C:\Tools\logkb" -Force
Expand-Archive -Path "logkb-windows-amd64.zip" -DestinationPath "C:\Tools\logkb" -Force
cd "C:\Tools\logkb\logkb-windows-amd64"

# 2. 将 bin 目录加入当前环境 PATH
$env:Path += ";C:\Tools\logkb\logkb-windows-amd64\bin"
```

### 3.2 环境变量配置 (PowerShell)
```powershell
$env:LOGKB_ANALYSIS_KEY = "sk-your-analysis-llm-key"
$env:LOGKB_EMBEDDING_KEY = "sk-your-embedding-key"
$env:LOGKB_QDRANT_KEY = ""

# 若需持久化保存到当前用户：
[System.Environment]::SetEnvironmentVariable('LOGKB_ANALYSIS_KEY', 'sk-your-analysis-llm-key', 'User')
```

### 3.3 配置文件注意事项 (路径格式)
在 Windows 下编写 `configs\config.json` 时，路径使用正斜杠 `/` 或双反斜杠 `\\`：
```json
{
  "source": {
    "repo_path": "C:/Projects/storage-engine",
    "repo_id": "storage-engine",
    "ref": "main"
  },
  "workspace": "C:/Tools/logkb/work"
}
```

### 3.4 执行常用命令 (PowerShell)
```powershell
# 1. 查看版本
.\bin\logkb.exe version --json

# 2. 自检与扫描
.\bin\logkb.exe doctor --config .\configs\config.json
.\bin\logkb.exe scan --config .\configs\config.json --output scan_result.json

# 3. 故障日志排查查询 (Query)
.\bin\logkb.exe query --config .\configs\query.template.json `
  --repo storage-engine `
  --commit 1234567890abcdef1234567890abcdef12345678 `
  --text "replica write failed peer=node-2 err=110" `
  --top-k 5 --json
```

---

## 4. macOS 平台使用指南 (Intel & Apple Silicon)

### 4.1 安装与安全隔离解除 (Gatekeeper)
如果是通过浏览器或非终端工具下载，macOS 会附加隔离属性。解压后需执行：
```bash
# 解压
tar -zxvf logkb-linux-amd64.tar.gz

# 清除隔离属性 (避免提示“无法打开未受信任的开发者”)
xattr -d com.apple.quarantine bin/logkb 2>/dev/null || true
```

### 4.2 配合本地轻量模型 (Ollama)
在 macOS 上可使用本地 Ollama 充当兼容的 Embedding 或 LLM 服务：
```bash
# 启动 Ollama 本地模型服务
ollama run nomic-embed-text
ollama run llama3

# 将 config.json 中的 base_url 指向本地:
# "base_url": "http://127.0.0.1:11434/v1"
```

---

## 5. 离线气隙环境与现场诊断机器操作 (Air-gapped)

在银行、军工或专网数据中心等严密隔离场景下，现场诊断服务器**禁止访问互联网**且**没有源码仓库**。

### 5.1 构建机与现场机分工契约
```text
[构建环境 (可联网/有源码)]                 [现场诊断服务器 (纯内网/无源码/无分析模型)]
1. logkb build (提取源码并调用模型)             │
2. logkb export                               │
       │                                      │
       └──── 拷贝 *.tar.gz 知识包 ───────────► │
                                              3. logkb verify (完全离线校验)
                                              4. logkb import --stage-only
                                              5. logkb activate
                                              6. logkb query (直接向量库查候选原因与证据)
```

### 5.2 现场服务器操作步骤

#### 步骤 1：离线校验导入包
```bash
# 离线验证包的格式版本、JSONL 完整性与 sha256
./bin/logkb verify --bundle /mnt/usb/kb-storage-v2.4.0.tar.gz --json
```

#### 步骤 2：暂存导入到本地 Qdrant (`import`)
现场只需要一份轻量查询配置 `query.json`（仅配置 Qdrant 与 Embedding，**无需** LLM 分析模型配置与密钥）：
```bash
./bin/logkb import --bundle /mnt/usb/kb-storage-v2.4.0.tar.gz --config configs/query.template.json --stage-only
```
输出：
```json
{
  "status": "staged",
  "staging_collection": "kb_staging_run-20261021",
  "generation_id": "run-20261021",
  "card_count": 2840,
  "stage_only": true
}
```

#### 步骤 3：原子切换上线 (`activate`)
```bash
./bin/logkb activate --config configs/query.template.json --generation run-20261021
```

#### 步骤 4：排查线上故障日志 (`query`)
当系统发生告警或异常，直接将错误日志送入知识库：
```bash
./bin/logkb query --config configs/query.template.json \
  --repo storage-engine \
  --commit 1234567890abcdef1234567890abcdef12345678 \
  --text "replica write failed peer=node-2 err=110" \
  --top-k 3 --json
```

现场机将直接输出：
1. 源码中显示的直接触发条件（`direct_trigger`）；
2. 候选根本原因（`candidate_causes`）；
3. 知识包内**自带的源码片段证据**（`evidence`），无需连接原代码仓库；
4. 建议的非破坏性现场排查与验证命令（`verification_steps`）。

---

## 6. 本地 Qdrant 快速启动参考

### Docker 容器单节点启动 (Linux / Windows / macOS)
```bash
docker run -d --name qdrant-kb \
  -p 6333:6333 -p 6334:6334 \
  -v $(pwd)/qdrant_storage:/qdrant/storage:z \
  qdrant/qdrant:v1.11.0
```

---

## 7. CLI 命令与退出码速查表

| 命令 | 核心参数 | 作用说明 |
|---|---|---|
| `version` | `--json` | 输出工具版本与支持的 Schema 版本 |
| `doctor` | `--config <file>` | 自检环境、文件与模型服务连接 |
| `scan` | `--config <file> [--output <file>]` | 仅离线扫描仓库日志点，不调用模型 |
| `build` | `--config <file> --run-id <id>` | 完整构建流水线（提取、分析、向量化） |
| `status` | `--workspace <path> --run-id <id>` | 查询持久化构建进度与失败/完成计数 |
| `resume` | `--config <file> --run-id <id>` | 崩溃或中断后断点续建 |
| `export` | `--workspace <path> --run-id <id> --output <tar.gz>` | 导出标准知识库包 |
| `verify` | `--bundle <tar.gz> [--json]` | 离线安全性与校验和校验 |
| `import` | `--bundle <tar.gz> --config <file> [--stage-only]` | 导入至向量库独立 staging 集合 |
| `activate`| `--config <file> --generation <id>` | 原子切换 Alias 激活知识库版本 |
| `query` | `--config <file> --repo <id> --text <log> [--top-k 5]` | 双向量与多路融合检索候选原因与证据 |
| `inspect` | `--bundle <tar.gz> --card <card_id>` | 提取查看知识包内单张卡片详情 |
| `evaluate`| `--config <file> --dataset <jsonl>` | 基准测试集评测 (Recall@1/5, MRR) |

### 退出码 (Exit Codes)
- **`0`**: 成功
- **`2`**: 命令行参数或配置格式错误
- **`3`**: 源码仓库无法读取或解析前置条件不满足
- **`4`**: 模型 API 鉴权失败、限流退避或 Token 预算耗尽
- **`5`**: 知识包损坏、校验和不符或路径遍历风险
- **`6`**: Qdrant 数据库连接失败或 Alias 切换受阻
- **`7`**: 评测指标未达预设阈值
- **`130`**: 用户中断 (`Ctrl+C`)
