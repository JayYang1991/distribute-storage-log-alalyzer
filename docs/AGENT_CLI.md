# Agent CLI：Windows / Linux 常驻执行节点

`agent-cli` 是独立程序，不需要运行 Manager 或 Worker。它负责注册客户端与本机可执行的 Agent、保持后台运行、断线重连、领取诊断 Issue、提供受控日志工具调用并上传结果。

目录浏览、文件查找、全局搜索、行窗口/时间段/目录配置差分已接入相同工具网关，完整参数、分页、权限范围及工具发现机制见 [Agent 工具说明](AGENT_TOOLS.md)。此版本诊断搜索需要同步升级存储 Worker 的精确路径能力。

互证协作支持协作者目录、验证请求工具和持久化请求/回复。Agent 提交阶段结果后释放执行槽，待回复就绪按原 Issue 和 session 续跑；协议、预算与升级要求见 [多 Agent 诊断与权限协议](MULTI_AGENT_DIAGNOSIS.md) 与 [管理员小队与通用任务](AGENT_SQUADS.md)。使用新协作工具时应同时升级 Manager 与 agent-cli，配置文件与注册凭据无需重建。

## 交付文件

运行 `bash tools/build_agent_cli.sh` 生成：

- `dist/agent-cli/windows-amd64/agent-cli.exe`、Windows ARM64 版本及对应 ZIP。
- `dist/agent-cli/linux-amd64/agent-cli`、Linux ARM64 版本及对应 tar.gz。
- 各包内含示例配置、平台服务文件和本说明，顶层 `SHA256SUMS` 用于校验。

二进制使用 `CGO_ENABLED=0`，无需 Go、Node.js 或 Python 运行时。选择外部 Codex/Claude/OpenCode 执行器时，目标机器仍需安装对应工具及其运行依赖并完成登录；API 执行器不依赖这些 CLI。包内 `config.opencode.example.json` 是仅使用 OpenCode 的最小配置，复制为 `config.json` 后修改 Manager 地址即可按下文接入。

Windows 启动前被应用控制策略拦截时，见 [签名与系统信任排查](AGENT_CLI_WINDOWS_TRUST.md)。配置合法、执行环境在线与模型额度可用是独立检查项。

## DIAGNOSIS_RUNTIME_TOKEN 从哪里来

**它是 Manager 签发的运行环境注册凭据。** `DIAGNOSIS_RUNTIME_TOKEN` 存放该凭据（亦可直接写入配置文件 `config.json` 的 `runtime_token` 字段）。CLI 客户端**不需要预先配置或携带 Token**，可直接连接 Manager 发起注册；管理员在 Web 界面批准后，系统自动生成 Token 并下发写入客户端配置文件，完全自动化且向前兼容。

### 客户端直连注册与自动签发（推荐）

1. 客户端机器仅需配置目标 Manager 地址（无需填写 Token）：
   ```bash
   ./agent-cli init --manager-url http://analyzer.example.internal:8080 --config ./config.json
   ```
2. 启动客户端或发起注册：
   ```bash
   ./agent-cli register --config ./config.json
   # 或直接后台启动 daemon：./agent-cli daemon start --config ./config.json
   ```
   客户端会自动连接 Manager 并上报本机发现的执行器能力，状态置为待批准。
3. 管理员在 Manager Web 界面的“多 Agent 诊断任务”→“专家与环境配置”→“远程执行环境”列表中核对该节点，点击【批准】。
4. Manager 批准后会自动生成通信 Token，客户端在收到批准后**自动将 Token 写入本地配置文件 `config.json` (`runtime_token`)**。后续无论重启还是后台运行均自动持久生效，无需人工复制粘贴。

手动创建环境和生成凭据的页面及 API 已移除。管理员通过 `GET /api/diagnosis/runtimes` 查看客户端自动登记的环境，再通过页面或 `PUT /api/diagnosis/runtimes/{id}`、`{"approved":true}` 批准。`POST /api/diagnosis/runtimes` 返回 405。已有客户端保存的凭据继续有效，无需重新注册。

### 生成算法、保存和更换

Manager 在批准后使用 Go `crypto/rand` 生成 **16 字节随机数（128 位）**，转为 32 位十六进制并加 `rt-key-` 前缀，通过客户端注册握手自动下发。客户端将凭据保存至本地配置，后续通过 HTTPS 的 Bearer Header 发送，服务端比对 SHA-256 哈希认证。随机生成代码在 `internal/diagnosis/engine.go` 的 `ID`，签发与认证在 `internal/manager/api_diagnosis.go`。

当前凭据没有自动到期时间，没有原环境内轮换接口。丢失或泄露时，管理员先停用旧环境（`approved=false`），让客户端使用新的独立 `state_dir` 和不带旧凭据的配置重新登记，再批准新环境并更新专家允许的 Runtime ID。停用会禁止后续领取和任务操作；已发送到模型的内容无法撤回。既有任务保存了旧配置快照，不能仅靠更改专家配置迁移，应取消受影响任务并按新配置重建。停用环境仍可登记能力，但不会因此自动重新获得批准。

## 配置文件放在哪里、如何填写

所有命令均支持 `--config <文件路径>`；部署建议统一使用绝对路径。不指定时：Linux 使用 `$XDG_CONFIG_HOME/dist-log-agent/config.json`，未设置 XDG 时为 `~/.config/dist-log-agent/config.json`；Windows 为 `%APPDATA%\dist-log-agent\config.json`。服务运行账号不同，其默认目录也会不同。

`init --manager-url ... --config ...` 创建默认 Codex 配置，已有文件时拒绝覆盖。也可以复制包内示例，只保留实际安装的执行器。文件必须是 **UTF-8 无 BOM 的标准 JSON**，不支持注释、尾逗号、未知字段、多个 JSON 对象或 `${VAR}` 字符串插值。Windows 路径使用 `C:/...`，或者将反斜杠写成 `\\`。PowerShell 5 的 `Out-File -Encoding utf8` 会写 BOM，建议用编辑器保存为无 BOM UTF-8。

| 顶层字段 | 设置方法 |
| --- | --- |
| `manager_url` | 必填，Manager 根地址，例如 `https://analyzer.example.internal`；不要加 `/api/diagnosis`、查询参数或用户名密码。远程连接要求 HTTPS，HTTP 仅允许回环地址调试。 |
| `relay_ip` | 可选，中转客户端 IP 或 IP:端口（如 `192.168.1.100` 或 `192.168.1.100:8090`）。受限网段客户端配置后，所有对 Manager 的请求自动经由中转节点转发。 |
| `enable_forwarding` | 可选，布尔值（默认 `false`）。设为 `true` 时本客户端作为中转节点，启动消息反向转发服务，记录下游路由并转发双向消息。 |
| `forward_port` | 可选，中转转发监听端口（默认 `8090`）。 |
| `forward_listen` | 可选，中转监听绑定地址（默认 `0.0.0.0`）。 |
| `runtime_token` | 管理员批准后由客户端自动保存，新配置无需填写；兼容已有凭据。 |
| `runtime_token_env` | 可选，从环境变量读取凭据的变量名（如 `DIAGNOSIS_RUNTIME_TOKEN`）；若配置了此项且非空，将覆盖 `runtime_token`。 |
| `state_dir` | 默认 `state`；相对路径以**配置文件所在目录**为基准，存放锁、控制状态和轮转日志。账号需要写权限；同一实例使用稳定目录。 |
| `default_executor` | 某个 `executors[].id`；兼容未显式指定执行器的专家。为空时使用数组首项；建议显式指定。 |
| `executors` | 本机执行器数组；使用非空数组。ID 必须唯一，每个 ID 长度 1～80 字节。 |

**凭据优先级：**只要 `runtime_token_env` 非空，就覆盖 `runtime_token`，即使环境变量未设置或为空也不会回退，检查会报 `runtime token required`。`api_key_env` 对 `model.api_key` 遵循相同覆盖规则。修改文件后重启 daemon，运行中的配置不会热加载。

| 执行器字段 | 设置方法 |
| --- | --- |
| `id` / `name` | `id` 是 Manager 绑定所用的执行器 ID，例如 `opencode-storage`；`name` 是展示名称。不要与 Manager 中的专家 ID 或 Runtime ID 混淆。 |
| `kind` | `opencode`、`codex`、`claude`、`api` 或 `command`。 |
| `command` | CLI/command 的原生可执行文件路径；内置 CLI 未填时按 kind 从 PATH 查找。服务推荐使用绝对路径；路径内不能附带命令参数。API 不填。 |
| `input_mode` | 仅 `kind=command` 自定义执行器有效：`stdin`（默认，标准 JSON `{"system","prompt"}` 输入）、`prompt_stdin`（System+Prompt 纯文本输入）、`stdin_prompt_only`（仅任务 Prompt 文本输入）、`raw_prompt`、`arg`（参数传递）或 `agy_stream`（AGY NDJSON stdin 协议）。 |
| `args` | 仅 `kind=command` 可使用的参数数组（用于新建会话或默认单轮执行）。支持动态参数映射宏：`{session_id}`（标准 RFC 4122 UUID 或捕获的原生会话 ID）、`{prompt}`、`{system}`、`{combined_prompt}`、`{prompt_file}`、`{system_file}`、`{combined_prompt_file}`、`{workspace_dir}`、`{inputs_dir}`、`{outputs_dir}`、`{skills_dir}`、`{mcp_config_file}`、`{model}`、`{is_resume}`、`{issue_id}`、`{run_id}`、`{job_id}`。内置 CLI 适配器禁止自定义参数，以固定协议调用。 |
| `resume_args` | 仅 `kind=command` 可选：恢复会话专用参数数组（用于模式 2：显式区分新建与恢复）。同一 Issue 进行第 2 轮及后续多轮交互时生效；恢复时标准输入自动仅传入增量 `prompt`，避免重复消耗 token。未配置时自动回退沿用 `args`。 |
| `preset` | 仅 `kind=command` 可选能力预设：`claude`、`codex`、`opencode`、`agy`、`gemini`、`cursor`。预设仅为**未显式填写**的字段填充默认值，用户显式配置的任何字段优先级更高。 |
| `output_format` | 仅 `kind=command` 可选输出解析协议：`auto`（默认，保持历史兼容）、`text`、`json`、`claude_stream`、`codex_jsonl`、`opencode_json`、`agy_stream`。 |
| `result_field` | 仅 `kind=command` 可选：自定义点分 JSON 字段路径（如 `data.final_answer`），从 NDJSON（优先最后一条命中行）或单个 JSON 对象中提取最终文本；设置后优先于 `output_format`。 |
| `trace_format` | 仅 `kind=command` 可选实时事件流追踪格式：`auto`（默认，按 `output_format` 自动推断；未设置 `output_format` 时不启用追踪以兼容历史行为）、`raw`、`claude`、`codex`、`opencode`、`agy`、`json_lines`。启用后实时更新控制台 `[TRACE]` 与 `CurrentAction`。 |
| `session_mode` | 仅 `kind=command` 可选会话策略：`auto`（默认，检测到 `resume_args` 或 `{session_id}`/`{is_resume}` 时启用）、`always`（强制启用多轮并预生成 UUID）、`capture`（首轮不预填 UUID，从输出捕获原生会话 ID，失败则报错并支持轮换）、`disabled`（禁用跨轮会话）。 |
| `session_id_field` | 仅 `kind=command` 可选：会话 ID 提取点分字段路径（如 `meta.session_id`）。未设置时自动扫描 `session_id`、`thread_id`、`sessionID`。 |
| `stateless_args` | 仅 `kind=command` 可选：无会话（`session == nil`）单次执行专用参数数组（如 Claude `--no-session-persistence`、Codex `--ephemeral`）。 |
| `cleanup_args` | 仅 `kind=command` 可选：会话销毁时执行的子进程参数数组（如 `["session","delete","{session_id}"]`，10 秒超时）。 |
| `version_args` | 仅 `kind=command` 可选：`Discover()` 与 `Doctor()` 探测版本号使用的参数数组（如 `["--version"]` 或 `["-V"]`）。 |
| `skill_dirs` | 仅 `kind=command` 可选：工作区相对技能落盘目录列表（最多 8 项，如 `[".claude/skills"]`）；设为 `["none"]` 时仅通过系统提示词内联注入、不写磁盘。 |
| `fatal_error_patterns` | 仅 `kind=command` 可选：stderr 致命错误子串列表（大小写不敏感，最多 16 项），命中后立即取消子进程树并报错，避免无意义等待超时。 |
| `env` | 仅 `kind=command` 支持的自定义环境变量映射字典（如 `{"MY_MODEL": "{model}", "MY_SESSION": "{session_id}"}`），支持上述全部动态参数映射宏。 |
| `model.model` | CLI 的可选模型名；OpenCode 必须使用 `opencode models` 列出的 `provider/model` 格式。未指定时使用工具本地默认模型。API 类型必填。 |
| `api_key_env` | 仅 API 执行器用于读取模型密钥的环境变量名。OpenCode 使用它自己的登录资料或提供商环境变量。 |
| `model.base_url` | API 类型必填，模型服务端点，例如 `https://model.example.internal/v1`；与 Manager 地址不同。 |
| `model.provider` / `model.enabled` | API 示例使用 `openai` / `true`，适用于 OpenAI 兼容端点。 |
| `model.api_key` | 可选明文模型密钥，仅在受保护配置内使用；优先使用 `api_key_env`。 |
| `model.timeout_sec` | API 请求超时秒数；示例 300。CLI 每轮子进程当前固定最多 3 分钟，不由这个字段控制。 |

### `command` 模式与内置 CLI 适配器能力对比

通过上述扩展配置与预设，`kind="command"` 已可覆盖内置适配器的全部核心能力；当 11 个新字段均留空时，仍保持 100% 历史行为向后兼容。

| 能力维度 | `codex` / `claude` / `opencode` / `agy`（内置） | `command`（默认兼容模式） | `command`（扩展配置 / `preset`） |
| --- | --- | --- | --- |
| 输入协议 | 固定（prompt stdin / AGY NDJSON） | `stdin` JSON / `prompt_stdin` / `arg` | 新增 `stdin_prompt_only`、`agy_stream` 及 6 个目录/合并文本宏 |
| 输出解析 | 专用事件流解析器 | 通用 JSON / 有限流解包 | 支持 `text`、`json`、`claude_stream`、`codex_jsonl`、`opencode_json`、`agy_stream` 与点分 `result_field` |
| 实时追踪（`CurrentAction`） | 自动挂载 `[TRACE]` 事件解析 | 无事件解析 | 支持 `trace_format`（含通用 `json_lines`）或按 `output_format` 自动推断 |
| 会话生命周期 | 自动捕获原生 ID + 轮换 + 清理 | 预生成 UUID（`resume_args` 或宏触发） | 支持 `session_mode`（`auto`/`always`/`capture`/`disabled`）、`session_id_field`、`cleanup_args` |
| 无状态参数 | 内置 `--ephemeral` / `--no-session-persistence` | 复用 `args` | 支持 `stateless_args` |
| 版本探测 | 自动执行 `--version` | 仅检查可执行文件存在 | 支持 `version_args` |
| 技能目录发现 | 写入各自专属目录（AGY 仅内联） | 写入全部 5 个默认目录 | 支持 `skill_dirs` 自定义相对目录或 `["none"]` 纯内联 |
| 致命错误快速失败 | 内置（如 OpenCode 额度耗尽检测） | 等待退出或超时 | 支持 `fatal_error_patterns` 实时匹配 stderr 并取消进程树 |
| 远程配置热更新 | 禁改参数，仅允许模型/名称/环境 | 支持 `args`/`resume_args`（通用 Shell 受 `safe_only` 限制） | 全部 11 个字段接入快照、热更新、CLI 与 Web 抽屉（通用 Shell 全部参数受 `safe_only` 保护） |

#### 常用 `command` 配置示例

```json
{
  "executors": [
    {
      "id": "claude-custom",
      "name": "Claude Custom Flags",
      "kind": "command",
      "preset": "claude",
      "command": "/usr/local/bin/claude",
      "args": ["-p", "--output-format", "stream-json", "--verbose", "--max-turns", "12"]
    },
    {
      "id": "codex-wrapped",
      "name": "Codex Wrapped",
      "kind": "command",
      "preset": "codex",
      "command": "/opt/wrappers/codex-wrap"
    },
    {
      "id": "gemini-cli",
      "name": "Gemini CLI",
      "kind": "command",
      "preset": "gemini",
      "command": "gemini",
      "output_format": "text"
    },
    {
      "id": "cursor-agent",
      "name": "Cursor Agent",
      "kind": "command",
      "preset": "cursor",
      "command": "cursor-agent",
      "output_format": "json",
      "result_field": "result"
    },
    {
      "id": "py-custom-json",
      "name": "Custom Python Wrapper",
      "kind": "command",
      "command": "/usr/bin/python3",
      "args": ["/opt/agents/diagnose.py", "--ws", "{workspace_dir}", "--prompt-file", "{combined_prompt_file}"],
      "input_mode": "arg",
      "output_format": "json",
      "result_field": "data.final_answer",
      "trace_format": "json_lines",
      "session_mode": "capture",
      "session_id_field": "meta.session_id",
      "cleanup_args": ["/opt/agents/diagnose.py", "--delete-session", "{session_id}"],
      "version_args": ["/opt/agents/diagnose.py", "--version"],
      "skill_dirs": [".custom/skills"],
      "fatal_error_patterns": ["quota exceeded", "api key revoked"]
    }
  ]
}
```

### 隔离网段多客户端消息转发与路由 (Relay / Forwarding)

当部分客户端节点位于隔离子网或受限网络，无法直接连通核心网 Manager 时，可以通过一台可双向连通的中转客户端节点进行通信反向代理与多客户端路由转发。

1. **中转客户端配置 (`enable_forwarding`)**：
   在能连通 Manager 的中转节点 `config.json` 中配置：
   ```json
   {
     "manager_url": "https://analyzer.example.internal",
     "enable_forwarding": true,
     "forward_port": 8090,
     "forward_listen": "0.0.0.0"
   }
   ```
   中转客户端启动后，将监听 `8090` 端口并维护动态转发路由表。
   可通过以下命令查看当前所有经由该节点转发的下游客户端路由状态：
   ```bash
   ./agent-cli routes --config ./config.json
   # 或输出 JSON 格式：
   ./agent-cli routes --config ./config.json --json
   ```

2. **隔离网段客户端配置 (`relay_ip`)**：
   在无法直接访问 Manager 的边缘客户端 `config.json` 中配置中转节点的 IP（与端口）：
   ```json
   {
     "relay_ip": "192.168.1.100",
     "manager_url": "https://analyzer.example.internal",
     "default_executor": "codex"
   }
   ```
   配置后，该客户端所有发往 Manager 的请求（注册、领任务、心跳、工具调用、产物上传等）以及 Manager 返回的响应数据（任务分派、工具结果、日志大文件物化下载等）将全自动通过中转节点双向流式转发。中转节点支持同时转发多个下游客户端。

### Windows 接入 agy

`agy` 的流式打印协议与通用 command 执行器的 JSON 协议不同。使用仓库的
`tools/agy_bridge.cjs` 将完整角色和任务通过 stdin 转换成 NDJSON，再提取
`event=result` 中成功的 `response`。桥接器需要 Node.js，保持 agy 原有登录和权限设置。
不要让模型通过原生工具读取 `prompt.txt`，这会在无人值守模式触发工具权限拒绝；
也不要把整个 `{prompt}` 展开到 Windows 命令行。

把 `agy_bridge.cjs` 复制到 Windows 客户端目录后，例如 `C:/Tools/dist-log-agent/`，
使用以下执行器配置。`command` 必须替换为 `Get-Command node` 返回的真实路径，
第二个参数替换为 `Get-Command agy` 返回的真实路径：

```json
{
  "manager_url": "http://127.0.0.1:18080",
  "state_dir": "state",
  "default_executor": "agy",
  "executors": [{
    "id": "agy",
    "name": "Windows agy",
    "kind": "command",
    "command": "C:/Program Files/nodejs/node.exe",
    "input_mode": "stdin",
    "args": [
      "C:/Tools/dist-log-agent/agy_bridge.cjs",
      "C:/Users/your-user/AppData/Local/agy/bin/agy.exe"
    ]
  }]
}
```

先运行 `agent-cli.exe test --config config.json --id agy` 验证真实模型调用，
再启动 daemon、批准 Runtime 并绑定专家。WSL 本机 Manager 可监听
`127.0.0.1:18080`，Windows 客户端通过 localhost 转发连接。

桥接器要求模型通过平台 JSON 工具调用收集证据，不自动批准 agy 原生工具。
每轮使用新 agy 对话，通用 command 的增量上下文会在当前任务工作目录的
`.agy-bridge-history.json` 中重放，随平台工作目录清理；agy 自身保存的对话记录
仍由 agy 管理。桥接器单轮模型时限 120 秒、外层时限 150 秒，输入限制 16 MiB、
模型流输出限制 4 MiB。缺少成功结果、协议错误或子进程失败都会返回非零退出码。
可运行 `node --test tools/agy_bridge.test.cjs` 验证桥接协议。

### OpenCode 最小配置（Linux / Windows 通用）

```json
{
  "manager_url": "https://analyzer.example.internal",
  "state_dir": "state",
  "default_executor": "opencode-storage",
  "executors": [
    {
      "id": "opencode-storage",
      "name": "Storage OpenCode",
      "kind": "opencode",
      "command": "opencode"
    }
  ]
}
```

Linux 可以把 `command` 改为实际路径，例如 `/usr/local/bin/opencode`；Windows 改为实际安装位置，例如 `C:/Tools/OpenCode/opencode.exe` 或自定义包装脚本 `C:/Tools/OpenCode/codeagent.bat`。这些只是路径示例，不表示工具一定安装在此处。可分别通过 `command -v opencode`、`Get-Command opencode.exe` 确认。Windows 支持原生 `.exe` / `.com` 以及 `.bat` / `.cmd` 批处理脚本（编写自定义 `.bat` 时，首行须为 `@echo off` 并使用 `%*` 透传下游参数，保留标准输入输出管道）。

先以将来运行 daemon/服务的同一账号安装 OpenCode，执行 `opencode --version`、`opencode auth login`、`opencode models`。如需固定模型，在执行器中添加 `"model":{"model":"<provider>/<model>"}`，替换成 `opencode models` 的真实输出；也可用下面的 `agents add --model`。检查与发现仅确认本地可执行文件及配置，**不会验证模型余额或真正调用模型**。

OpenCode 的提供商、代理、自定义端点放在它自己的全局 `opencode.json` 或 `OPENCODE_CONFIG` 指向的本地文件中，按 [OpenCode 配置文档](https://opencode.ai/docs/config/) 配置。agent-cli 的 `model.base_url` / `api_key_env` 不会配置 OpenCode。`OPENCODE_CONFIG_CONTENT` 和 `OPENCODE_PERMISSION` 会在诊断子进程中被适配器覆盖，请不要依赖它们传入提供商配置。服务账号也必须能读取 OpenCode 登录资料和提供商环境变量。

Linux 注册并启动：

```bash
cp config.opencode.example.json config.json
# 编辑 config.json，填写实际 Manager 地址和 OpenCode 路径
./agent-cli check --config ./config.json
./agent-cli agents list --config ./config.json
./agent-cli register --config ./config.json
./agent-cli daemon start --config ./config.json
```

Windows PowerShell 注册并启动：

```powershell
Copy-Item .\config.opencode.example.json .\config.json
# 编辑 config.json，填写实际 Manager 地址和 opencode.exe 路径
.\agent-cli.exe check --config .\config.json
.\agent-cli.exe agents list --config .\config.json
.\agent-cli.exe register --config .\config.json
.\agent-cli.exe daemon start --config .\config.json
```

`check` 通过后，`agents list` 应包含 `id=opencode-storage`、`kind=opencode`、`available=true`；之后在 Manager 批准环境并把对应业务专家绑定到该执行器。生成模型内容需要实际诊断任务；初始化和启动不会主动产生模型费用。

组件备用专家、通用兜底专家与排队时限在 **Manager 的“专家与环境配置”** 中设置，不属于 agent-cli 本地 JSON 字段。Manager 按“专用 → 备用 → 通用”分发，默认每级排队 120 秒；无法执行时记录验证缺口，SRE 无法汇总时任务明确失败。问题显示在任务中心、报告和 Manager 日志。完整字段与处理规则见仓库 [MULTI_AGENT_DIAGNOSIS.md](MULTI_AGENT_DIAGNOSIS.md#分发兜底排队期限与问题上报)。为备用/通用专家配置远程执行时，仍需先注册并批准其 Runtime 和执行器，不会由诊断任务自行注册或放宽权限。

## 本地独立测试已配置的 Agent (agent-cli test)

为了在接入集群前排查本地执行器是否能正常启动、登录态是否有效以及参数模式是否匹配，`agent-cli` 提供了完全脱机、不依赖 Manager 连接的本地独立测试指令：

### 1. 常用测试命令

**Linux / macOS:**
```bash
# 测试默认执行器（或配置列表中的首个 Agent）
./agent-cli test --config ./config.json

# 指定测试某个具体的 Agent 执行器（如自定义 command 或 codeagent）
./agent-cli test --config ./config.json --id my-codeagent

# 自定义测试提示词探测输出
./agent-cli test --config ./config.json --id my-codeagent --prompt "你好，请确认能够正常回复"

# 结构化 JSON 格式输出（便于 CI/CD 自动化集成）
./agent-cli test --config ./config.json --id my-codeagent --json

# 也可以使用 agents 子命令格式
./agent-cli agents test --config ./config.json --id my-codeagent
```

**Windows PowerShell:**
```powershell
# 测试默认执行器
.\agent-cli.exe test --config .\config.json

# 指定测试自定义 codeagent
.\agent-cli.exe test --config .\config.json --id codeagent

# 自定义测试提示词
.\agent-cli.exe test --config .\config.json --id codeagent --prompt "请输出当前状态"

# 自动化脚本中通过退出码判断是否健康
.\agent-cli.exe test --config .\config.json --id codeagent
if ($LASTEXITCODE -eq 0) { Write-Host "Agent 测试通过" } else { Write-Host "Agent 测试失败" }
```

### 2. 测试特性与机制

- **完全脱机独立**：无需启动 Manager、无需网络连通集群、无需配置 `runtime_token`，适合在开发或初始装机环境脱机自验。
- **实时控制台流式输出**：测试执行过程中，本地可执行程序或 API 的实时 stdout / stderr 会直接流式打印在当前终端。
- **参数宏动态模拟**：测试运行会自动创建隔离的临时会话目录，并注入 `{prompt_file}`、`{system_file}`、`{session_id}` 等动态宏。
- **退出码标准设计**：测试通过返回退出码 `0`，执行失败返回退出码 `1`，原生支持 Shell 脚本与流水线门禁。

### 3. 各类型 Agent 测试排错与参数推荐

| 适配器类型 | 配置模式 | 常见问题 | 推荐测试方案 |
| --- | --- | --- | --- |
| **自定义命令 (codeagent)** | `"kind": "command"` | 报错 `exit status 1` 且无输出 | 通常是缺少登录态（如需手动执行 `codeagent login`）、缺少启动子命令（如需 `args: ["run", ...]`），或需要交互式 TTY。直接在终端手动运行一次该命令确认其行为。 |
| **Linux root 权限执行器** | `"kind": "command"` | 报错 `--dangerously-skip-permissions cannot be used with root/sudo privileges` | Claude Code / CodeAgent 安全机制禁止在 root/sudo 超级权限下全免密运行。**解决方案**：在对应执行器中配置 `"env": { "IS_SANDBOX": "1" }` 声明沙箱环境放行，或切换为非 root 普通账号运行。 |
| **Windows 批处理 (.cmd/.bat)** | `"command": "codeagent.cmd"` | 提示 `命令行太长` | Windows `cmd.exe` 有 8191 字符上限。**严禁在 args 中使用 `{prompt}`**，改用文件宏：`"args": ["--file", "{prompt_file}"]` 并设 `"input_mode": "arg"`。 |
| **管道输入模式 (stdin)** | `"input_mode": "prompt_stdin"` | 进程卡住或 EOF 直接退出 | 工具不支持 stdin 读取或读完后要求交互。若仅需任务文本，改用 `"input_mode": "stdin_prompt_only"`；若工具仅支持参数传参，改用 `"input_mode": "arg"`。 |
| **大模型 API** | `"kind": "api"` | 401 Unauthorized / 连接超时 | 检查 `model.base_url` 是否通畅，以及环境变量（如 `DIAGNOSIS_AI_API_KEY`）是否在当前终端正确 export。 |
| **Codex / Claude / OpenCode** | 内置 CLI 适配器 | 模型调用报错 | 检查对应 CLI 工具在当前运行用户下的全局登录资料与提供商配置。 |

## 初始化与 Agent 注册

先初始化客户端并配置 Manager 地址，客户端会自动注册；管理员在“执行环境”核对并批准后，凭据自动保存。不要把凭据写入命令参数或提交到仓库。远程 Manager 使用 HTTPS，HTTP 仅用于回环地址调试。

Linux：

```bash
# 支持 http:// 或 https:// 访问远端 Manager
./agent-cli init --manager-url http://analyzer.example.internal:8080 --config ./config.json
./agent-cli agents list --config ./config.json
./agent-cli register --config ./config.json
./agent-cli daemon start --config ./config.json
./agent-cli daemon status --config ./config.json
```

Windows PowerShell：

```powershell
# 支持 http:// 或 https:// 访问远端 Manager
.\agent-cli.exe init --manager-url http://analyzer.example.internal:8080 --config .\config.json
.\agent-cli.exe agents list --config .\config.json
.\agent-cli.exe register --config .\config.json
.\agent-cli.exe daemon start --config .\config.json
.\agent-cli.exe daemon status --config .\config.json
```

`init` 默认添加一个 Codex 执行器配置，不会自动安装、登录或调用模型。`agents list` 检测配置中的可执行文件；Codex/Claude/OpenCode 仅调用 `--version`，不执行诊断。不可用的执行器以 available=false 上报。

客户端启动时自动 register，空闲时约每 30 秒重新检测和上报能力。连接失败采用退避重试；等待管理员批准时保持运行。注册不等于获得执行权限：管理员批准 Runtime 后，还需把业务专家配置为 remote，并选择 Runtime ID 和其中已注册的执行器 ID。

## 添加或删除执行器

```bash
# 已安装并登录的 CLI；可用绝对路径解决服务账号 PATH 不同的问题
./agent-cli agents add --config ./config.json --id codex --kind codex --command /usr/local/bin/codex
./agent-cli agents add --config ./config.json --id claude --kind claude --command /usr/local/bin/claude
./agent-cli agents add --config ./config.json --id opencode-storage --kind opencode --command /usr/local/bin/opencode
# 可追加 --model '<provider>/<model>' 固定 OpenCode 模型（替换为 opencode models 的真实输出）

# 模型 API
./agent-cli agents add --config ./config.json --id storage-api --kind api \
  --base-url https://model.example.internal/v1 --model your-model --key-env STORAGE_MODEL_KEY

# 企业自定义可执行 Agent：stdin/stdout JSON 协议
./agent-cli agents add --config ./config.json --id storage-agent --kind command \
  --command /opt/company/storage-agent --arg diagnostic-json

# 自定义 CLI/CodeAgent 工具（使用参数映射关系宏）：
# 在 config.json 中可直接设置（模式 2：显式区分新建与恢复，支持 env 环境变量注入）：
# {
#   "id": "codeagent",
#   "kind": "command",
#   "command": "codeagent",
#   "input_mode": "prompt_stdin",
#   "args": ["run", "-m", "{model}", "--session-id", "{session_id}"],
#   "resume_args": ["resume", "-m", "{model}", "--session-id", "{session_id}"],
#   "env": {
#     "IS_SANDBOX": "1"
#   }
# }
# 说明：
# - 首次新建会话：执行 args，{session_id} 替换为标准 RFC 4122 UUID，stdin 传入完整 System Prompt + 任务 Prompt；
# - 后续恢复会话：自动切换为 resume_args，{session_id} 保持相同 UUID，stdin 自动仅传入增量 Prompt；
# - 环境变量注入：配置 env 字典为子进程注入环境变量（支持 {model}、{session_id} 等宏），Linux root 或容器中可配 IS_SANDBOX: "1" 放行免密权限。
# 若工具不区分新建与恢复命令，可省略 resume_args。

./agent-cli agents remove --config ./config.json --id claude
./agent-cli check --config ./config.json
./agent-cli daemon restart --config ./config.json
```

Windows 使用相同参数与 `agent-cli.exe`。Windows 内置适配器支持可直接执行的本机程序（`.exe` / `.com`）及 `.bat` / `.cmd` 启动脚本（内部通过 `cmd.exe /c` 桥接，并使用进程树终止与窗口隐藏）；暂不直接支持 `.ps1` 脚本。

修改配置后重启 daemon，再由它上报最新能力。`register` 适合初次接入或停止状态下的单次登记；不要在旧 daemon 仍运行时单独注册一份不同的配置。配置中的 `default_executor` 指定旧版未填写 executor_id 的专家使用哪个执行器；新建远程专家建议显式选择执行器 ID。

注册信息包含 Runtime 身份、系统/架构、客户端版本、执行器 ID、类型、版本和可用性。命令绝对路径、模型密钥与本地登录凭据不上传。Manager 下发的角色和任务不能修改本机可执行路径或命令参数。

## 后台运行与生命周期

```bash
./agent-cli daemon start --config ./config.json
./agent-cli daemon status --config ./config.json
./agent-cli daemon stop --config ./config.json
./agent-cli daemon restart --config ./config.json
./agent-cli run --config ./config.json   # 前台持续运行，供 systemd/调试使用
```

daemon 启动后脱离终端；Windows 隐藏子进程窗口。单实例由操作系统文件锁保证，状态与停止通过只监听 127.0.0.1 的随机端口和本地随机凭据完成，不依赖可能重用的 PID 来终止进程。状态文件及日志位于配置旁的 `state/`，可通过 state_dir 修改。

`agent-cli.log` 每 10 MiB 轮转，保留 3 个旧文件；`launcher.log` 保存后台启动早期错误。运行中连接或模型故障不会要求人工重新启动。

## 一键后台运行与开机自启 (Linux / macOS / Windows)

包内附带了开箱即用的后台启动与开机自启动脚本，**直接运行即可默认配置并激活开机自启**：

### 1. Linux / macOS 脚本
* **启动并开启开机自启**（直接运行，无需复杂参数）：
  ```bash
  ./start.sh
  ```
  脚本会自动根据权限与系统类型适配最优自启方案：
  * **Root / Sudo**：自动向 `/etc/systemd/system/agent-cli.service` 注册系统服务并开启自启（`systemctl enable`）；
  * **普通用户（无 Sudo）**：自动注册至用户级 systemd 服务（`~/.config/systemd/user/`）或 crontab `@reboot`；
  * **macOS**：自动注册至 `~/Library/LaunchAgents/` 并通过 `launchctl load` 保持开机自动常驻。
* **查看运行与自启状态**：
  ```bash
  ./status.sh
  ```
* **停止服务**：
  ```bash
  ./stop.sh
  ```
* **取消开机自启**：
  ```bash
  ./start.sh --disable-autostart
  ```

### 2. Windows 脚本
* **启动并开启开机自启**：
  直接双击 `start.bat`。脚本会自动将后台进程写入当前用户的开机自启注册表（`HKCU Run`），**无需管理员提权即可在开机/登录后自动拉起**。
* **查看运行与自启状态**：
  直接双击 `status.bat`。
* **停止服务**：
  直接双击 `stop.bat`。
* **取消开机自启**：
  在命令行运行 `start.bat --disable-autostart`。

---

## 手动配置系统服务 (高级运维)

### Linux 手动 systemd 配置

包内 `agent-cli.service` 亦可作为手工安装模板。由运维人员调整 User、ExecStart、WorkingDirectory 和 EnvironmentFile：

```bash
# 由运维人员完成目录、账号、文件权限配置后：
sudo cp agent-cli.service /etc/systemd/system/agent-cli.service
sudo systemctl daemon-reload
sudo systemctl enable --now agent-cli
sudo systemctl status agent-cli
```

服务使用前台 `run`，由 systemd 持续管理并在异常退出后重启。不要在 systemd 中运行 `daemon start`，也不要让服务和手工 daemon 共用同一个 state_dir 同时运行。

模板默认读取 `/etc/dist-log-agent/agent-cli.env`，创建文件内容如下（此处是占位符，需替换）：

```ini
DIAGNOSIS_RUNTIME_TOKEN=rt-key-替换为Manager签发的完整凭据
# 使用 API 执行器或 OpenCode 提供商环境认证时，添加对应密钥变量
```

例如由 root 写入并设 `chmod 600 /etc/dist-log-agent/agent-cli.env`，systemd 在切换服务账号前读取环境文件。`config.json` 保留 `runtime_token_env`；OpenCode 登录仍须在服务指定的 User 下完成。修改环境文件后执行 `systemctl restart agent-cli`。不要把 shell 的 `export` 命令写进 EnvironmentFile。

## Windows 服务

以管理员身份打开 PowerShell，运行包内脚本：

```powershell
.\install-windows-service.ps1 -ExecutablePath 'C:\DistLogAgent\agent-cli.exe' -ConfigPath 'C:\DistLogAgent\config.json'
Get-Service DistLogAgentCLI
Stop-Service DistLogAgentCLI
Start-Service DistLogAgentCLI
```

脚本提示选择服务运行账号，创建自动启动服务，并配置失败重启；不会默认为 SYSTEM 账号。该账号需要“作为服务登录”权限、配置/状态目录访问权限，以及对应 CLI 的登录资料。请先用同一账号验证前台 `run`。服务执行入口为 `agent-cli.exe service run --config <绝对路径>`。

交互终端里的临时环境变量不会自动进入系统服务。服务可使用受限 ACL 保护的配置文件保存 runtime_token，并移除 runtime_token_env；或由运维配置服务环境。API 密钥同样须通过服务可访问的环境或受保护配置提供。不要把真实凭据填进包内示例文件。

例如服务专用配置将顶层 `runtime_token_env` 整行删除，增加 `"runtime_token":"rt-key-<Manager签发的32位十六进制字符串>"`，保留其他字段。使用文件“属性 → 安全”限制为服务账号及必要管理员可读，状态目录允许服务账号写入。Go 的 Unix 文件模式不能替代 Windows ACL。此写法不会加密凭据；请使用组织批准的凭据分发方式落盘，不要提交该文件。服务启动后若报 token 缺失，首先检查是否仍保留了 `runtime_token_env`。

本项目不会自动在开发机器安装上述服务；安装和服务账号授权由实际部署人员执行。

## 执行协议与数据边界

- 运行理念：客户端在宿主机直接启动原生 CLI（Codex、Claude、OpenCode 或命令执行器），不提供容器/VM沙箱隔离。Agent 享有宿主账号的标准文件、Shell、Python/JS、本地工具与网络能力，自主编写和迭代脚本；每次执行使用独立目录，执行结束后强制清理。
- API：使用本地模型配置，复用有预算的 JSON 工具循环。
- Codex / Claude / OpenCode：在独立任务工作区（`tasks/<rt>/<job>/<issue>/<instance>/workspace`）直接启动宿主机原生 CLI，增量接入任务 bridge；保持宿主用户已有登录、模型和工具配置，任务结束后整个执行目录无条件删除并上报清理状态。
- command：本机明确配置的可执行程序，通过 stdin/stdout 与任务级 broker 交互。
- 平台数据授权：Manager 提供任务、协作、日志发现与授权下载、证据和结果管理。日志切片或整文件按需下载至本次任务的 `inputs/` 目录，由服务端权威清单独立核验证据。
- 外部进程不继承 DIAGNOSIS_* / AGENT_CLI_* 控制面凭据环境变量；日志工具调用由 agent-cli 使用自己的凭据代理。CLI 自身的登录资料留在本机。模型调用内容仍可能发送给对应提供方，选择执行环境时需符合日志数据策略。

协议、记忆、日志权限和 Issue 生命周期详见仓库 `docs/MULTI_AGENT_DIAGNOSIS.md`。Codex、Claude、OpenCode 适配器的解析有固定协议测试；实际第三方账号连通性需在目标环境验证，不会自动发起付费模型调用。

## 执行实例生命周期与检查点恢复

每个 Run 对应一个独立的执行实例（Execution Instance）。会话身份由 Manager/Runtime、Job ID、Issue ID、Run ID 和随机实例 ID 共同隔离，工作区直接挂载在 `tasks/<rt>/<job>/<issue>/<instance>/workspace`。

1. **单次 Run 独立环境**：首轮创建原生会话与执行目录，输入平台协议、角色职责、任务快照、Manager 保存的 memory 和已有权威证据/报告。执行期间的增量工具调用、日志拉取与本地脚本均在当前实例目录隔离进行。
2. **状态与检查点提交**：每次工具调用与阶段推进时向 Manager 提交 memory/log 检查点；最终诊断结论、证据和产物由 Manager 持久化保存并由服务端权威清单核验。
3. **结束即时强制清理**：在所有退出路径（执行成功、失败、超时、取消、租约失效、让槽等待互证）下，客户端立即终止关联的宿主子进程，并无条件删除本次 Run 的全部目录（`workspace/`、`tmp/`、`inputs/`、`outputs/`）及会话临时状态，向 Manager 上报清理结果。
4. **检查点重建与续跑**：互证续跑、重试或跨机调度时不保留或复用旧本地目录，而是由 Manager 派发新的 Run 并分配全新执行实例，从 Manager 检查点恢复记忆与证据，按需重新物化输入日志。
5. **持久化清理队列**：若清理因文件句柄占用或 Manager 瞬时不可达而未完成，清理任务记录至客户端持久化队列（`cleanup_queue.json`），在守护进程周期扫描和下一次启动时持续重试，确保无孤儿目录残留。

API 与通用 `command` 执行器同样遵循单次 Run 独立工作区与检查点恢复机制，确保同机并发和异常中断下的安全与数据清理。

## 常见接入问题

| 现象 | 检查项 |
| --- | --- |
| `runtime token required` | 检查启动账号的环境变量；若改用文件凭据，删除 `runtime_token_env`。daemon start 继承启动时的环境，服务不会继承当前终端。 |
| 注册返回 401 / invalid runtime credential | 确认使用 Manager 创建响应中的完整 `rt-key-...`，Manager 地址正确，未误用环境 ID 或模型密钥。 |
| 登记成功但等待批准 / 403 | 管理员批准该 Runtime；客户端不能自我批准。 |
| `available=false` | 检查 command 路径、扩展名及服务账号 PATH；Windows 支持 exe/com/bat/cmd，若使用自定义 bat 请确保首行 `@echo off` 并透传 `%*`。模型登录故障未必影响 available。 |
| 运行但一直无任务 | 检查专家为 remote、Runtime 已批准、执行器 ID 正确且可用、组件已绑定、Issue 依赖完成；旧任务保留原配置快照。 |
| OpenCode 执行失败或没有 completed answer | 用服务账号确认 OpenCode 登录、模型名、代理和版本；输出必须支持 JSON 事件和正常结束。平台只返回概括错误，避免泄露提供商响应。 |
| 配置解析失败 | 使用无 BOM UTF-8、标准 JSON；检查路径转义、拼写和尾逗号。修改后运行 check 再重启。 |


## 服务端分发升级与客户端自动回滚

管理员在 **AI 与 Agent 中心 → 执行环境** 中查看每个客户端的实际运行版本、服务器安装包版本和升级结果。版本不一致时显示提示；可以点击单行“分发升级”、勾选后“升级选中客户端”，或“一键分发升级”。批量操作只对已批准、支持自动升级且版本不同的客户端排队；离线客户端保留指令，重连后执行。已有升级任务不会被重复分发覆盖。上传安装包本身不会自动启动升级。

服务器版本取自当前平台安装包内的 `agent-cli-release.json`，不根据 Manager 版本、文件名或修改时间猜测。运行 `AGENT_CLI_VERSION=<唯一版本号> bash tools/build_agent_cli.sh` 生成 Linux/Windows amd64、arm64 安装包，清单包含版本、平台及客户端二进制 SHA-256。经现有“上传安装包”入口上传对应包后即可分发。未包含有效清单的历史包仍可手动下载，但不能用于自动升级；同一版本号不得重复用于不同构建。这里的“服务器版本”指管理员当前发布的包，不进行语义版本大小判断，因此也支持管理员发布较早版本。

首次接入：已部署的旧客户端没有升级协议，必须先手动安装一次支持本功能的客户端。之后使用 `run`、`daemon start` 或原有 Windows Service/systemd 入口启动，均由稳定启动器监管工作进程。无需开放客户端入站端口；客户端沿用已认证的 Manager 连接领取指令并下载固定 SHA-256 的安装包。Manager 当前仍沿用多 Agent 功能的 standalone 模式限制。

升级过程：

1. 收到指令后停止领取新任务，等待已领取的任务完成并提交结果。不会因升级主动中断正在运行的分析或模型代理请求。
2. 服务端为该次指令保留独立安装包快照。客户端核对平台、包大小、包 SHA-256、清单及二进制 SHA-256，只提取客户端二进制，不解压包内任意路径，不覆盖配置、凭据和运行数据。
3. 新版本位于客户端 `state/versions/<包摘要>/` 下；旧版本继续保留。启动前执行版本检查与配置检查，失败时继续运行旧版本并报告失败。
4. 新版启动后暂不领取业务任务。守护进程要求版本正确、Manager 注册通信正常、升级前可用的执行器仍可用，并持续观察至少 60 秒；150 秒内无法达到健康条件即恢复旧版本。升级成功上报后恢复任务领取。
5. 新版启动失败、健康检查失败、进程异常退出时自动切回上一个版本。健康确认后的异常退出也会触发回滚。健康验证期间主机或守护进程中断，下次启动会保守恢复旧版本。显式执行 `daemon stop` 或停止系统服务不会被误判为异常而自动重启。
6. 升级结果和原因持久化在客户端状态目录；网络恢复后随注册重报。已失败或已回滚的同一指令不会自动重试，管理员可以排查后重新分发。

客户端的安装目录可执行文件是稳定启动器，不会覆盖正在运行的 Windows `.exe`。`agent-cli version` 显示该文件的构建版本；升级后的实际工作进程版本以 `agent-cli daemon status --config <配置路径>` 的 `version` 和 Manager 执行环境列表为准。系统服务定义、启动脚本及配置路径保持不变；工作进程和启动器 PID 可在状态中分别查看。不要手动删除正在使用的版本目录或回滚版本。

健康检查覆盖进程启动、注册通信、配置兼容和已注册执行器可用性，不会调用付费模型，也无法自动判断模型回答的业务正确性。网络长时间不可用可能导致新版在观察期内保守回滚。受操作系统应用控制策略拦截的程序会被视为启动失败；应由系统管理员按既有软件发布策略处理，不应关闭或绕过安全策略。升级保留配置格式兼容性，未来涉及不可逆数据迁移的版本须另行设计迁移与回退流程。

## 本地技能扫描与 Skill-as-Code 同步

客户端注册心跳会自动只读扫描本机 `~/.claude/skills`、`~/.agents/skills`、`~/.opencode/skills`、`~/.gemini/skills`、`~/.cursor/skills`（仅上报元数据与内容 `sha256`，不上报正文），管理员可在 Web 界面发起按需拉取或 Re-sync 覆盖更新。命令行也提供以下子命令：

- `agent-cli skill scan [--dir ROOT] [--json]`：扫描本地技能目录并打印 ID、名称、文件数及 SHA-256 摘要。
- `agent-cli skill list [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]`：列出 Manager 共享技能库。
- `agent-cli skill push --dir PATH [--config FILE] [--manager-url URL] [--api-token TOKEN] [--id ID] [--on-conflict skip|overwrite|rename]`：校验本地目录（拒绝符号链接与路径穿越，自动归一化 Windows 分隔符），打包上传至 Manager。
- `agent-cli skill pull --id ID --out DIR [--config FILE] [--manager-url URL] [--api-token TOKEN]`：从 Manager 导出并安全解压指定共享技能包。

### 自动化巡检命令 (`autopilot`)

- `agent-cli autopilot list [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]`：列出当前账号可管理的自动化巡检任务及状态。
- `agent-cli autopilot get --id ID [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]`：查看单条自动化巡检的脱敏配置详情。
- `agent-cli autopilot trigger --id ID [--payload TEXT] [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]`：手动触发一次巡检执行，可选传入上下文载荷文本。
- `agent-cli autopilot runs --id ID [--limit 20] [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]`：查看指定巡检任务的最近触发历史与关联任务 ID。

### 任务检索、执行轨迹与 MCP 桥接 (`issue` / `mcp`)

- `agent-cli issue search [--q TEXT] [--status STATUS] [--kind all|squad|solo|diagnosis] [--squad ID] [--agent ID] [--archive ID] [--compact] [--limit 50] [--json]`：跨小队/独立专家/诊断任务检索，支持紧凑投影与 `[WAITING_HUMAN]` 标识。
- `agent-cli issue get --id JOB_ID [--compact] [--json]`：查看任务详情（`--compact` 剥离大体积事件/消息/配置快照）。
- `agent-cli issue runs --id JOB_ID [--json]`：查看扁平化的全部阶段运行记录。
- `agent-cli issue run-messages --id JOB_ID [--issue ISSUE_ID] [--run RUN_ID] [--limit 50] [--json]`：按时间顺序查看事件、协作讨论与执行输出摘要。
- `agent-cli issue create --title TITLE [--description TEXT] [--squad ID | --agent ID] [--archive ID] [--json]`：创建小队或独立专家任务。
- `agent-cli issue comment --id JOB_ID --body TEXT [--issue ISSUE_ID] [--json]`：向任务提交评论或人工指导（支持 `@username` 提及通知）。
- `agent-cli issue cancel --id JOB_ID [--json]`：停止运行中的任务。
- `agent-cli issue rerun --id JOB_ID [--guidance TEXT] [--json]`：重试或带补充指导恢复任务。
- `agent-cli mcp [--config FILE] [--manager-url URL] [--api-token TOKEN]`：启动 Stdio JSON-RPC 2.0 MCP 桥接器，透传至 Manager `/api/mcp`（可直接接入 Claude Code、Codex CLI、Cursor）。

鉴权 Token 支持通过 `--api-token` 参数或 `DIAGNOSIS_API_TOKEN` 环境变量传入。

### 伴生进程托管 (`managed_processes` / `proc`)

`agent-cli` 内置通用的本地声明式子进程监督器（`ProcessSupervisor`），可用于随 `agent-cli` 开机自启并托管 IM 适配器（如 `chat-bridge`）及其他任意常驻进程，后续新增进程只需在 `config.json` 增加一条配置。

> **安全边界**：`managed_processes` 为**纯本地配置**，严禁通过 Manager 远程配置同步（`OnExecutorsUpdated`）下发或修改，防止远程命令执行风险。

#### 配置示例（`config.json`）

```json
{
  "manager_url": "https://dla.example.com",
  "state_dir": "state",
  "managed_processes": [
    {
      "name": "im-adapter",
      "enabled": true,
      "command": "${SELF_EXE}",
      "args": ["chat-bridge", "--manager-url", "${MANAGER_URL}", "--config", "${CONFIG_DIR}/bridge.json"],
      "work_dir": "${CONFIG_DIR}",
      "env_from": ["DLA_CHAT_GATEWAY_SECRET", "FEISHU_APP_SECRET"],
      "restart_policy": "always",
      "stop_grace_sec": 10,
      "log_file": "${STATE_DIR}/logs/im-adapter.log"
    },
    {
      "name": "custom-exporter",
      "enabled": true,
      "command": "/usr/local/bin/my-exporter",
      "args": ["--listen", "127.0.0.1:9109"],
      "restart_policy": "on_failure",
      "max_restarts": 10,
      "env": {
        "LOG_LEVEL": "info"
      }
    }
  ]
}
```

#### 字段说明

| 字段 | 说明 |
| --- | --- |
| `name` | 唯一名称（仅允许字母、数字、`-`、`_`，最长 64 位，防路径穿越） |
| `enabled` | 是否启用，默认 `true` |
| `command` | 可执行文件路径，支持 `${SELF_EXE}` 复用当前 `agent-cli` 二进制 |
| `args` / `work_dir` | 支持占位符：`${SELF_EXE}`、`${MANAGER_URL}`、`${CONFIG_DIR}`、`${STATE_DIR}` |
| `env` / `env_from` | 普通环境变量写 `env`；敏感密钥推荐通过 `env_from` 按变量名从宿主环境透传，避免明文落盘 |
| `restart_policy` | `on_failure`（默认，非 0 退出重启）、`always`（总是重启）、`never`（仅拉起一次） |
| `max_restarts` | 连续重试上限，`0` 表示不限制（稳定运行满 `60s` 自动重置退避计数与重试次数） |
| `stop_grace_sec` | 优雅停止等待秒数，默认 `10s`；超时强杀整棵进程树（Unix 进程组 `SIGTERM`/`SIGKILL`，Windows `taskkill /T`） |
| `log_file` | 标准输出与错误日志路径，默认 `{state_dir}/logs/{name}.log`（满 `10 MiB` 自动滚动保留 `.1`） |

#### 运行特性与护栏

- **升级试运行防双开**：`agent-cli` 仅在升级健康试运行（`supervised == true` 且环境变量 `DISTLOG_AGENT_UPGRADE_TRIAL_ID` 非空）期间**不会**拉起 `managed_processes`，正常 `daemon start` / `run-worker` 托管模式下会正常拉起并监督全部已启用的伴生进程。
- **指数退避重启**：进程异常退出后按 `1s → 2s → 4s → ... → 60s` 退避拉起。
- **状态可观测**：`agent-cli daemon status` 输出的 JSON 中包含 `managed_processes` 数组（`name`、`state`、`pid`、`restarts`、`last_exit_code`、`last_error`、`log_file`）。

#### 常用控制命令（免重启主守护进程）

- `agent-cli proc list [--config FILE] [--json]`：查看所有托管伴生进程状态。
- `agent-cli proc start <name> [--config FILE] [--json]`：启动指定伴生进程。
- `agent-cli proc stop <name> [--config FILE] [--json]`：优雅停止指定伴生进程。
- `agent-cli proc restart <name> [--config FILE] [--json]`：重启指定伴生进程。
- `agent-cli proc reload [--config FILE] [--json]`：重读 `config.json` 并执行增量 diff（新增启动、删除停止、变更重启，未变更进程保持原 PID 不断流）。
