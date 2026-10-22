# Agent CLI：Windows / Linux 常驻执行节点

`agent-cli` 是独立程序，不需要运行 Manager 或 Worker。它负责注册客户端与本机可执行的 Agent、保持后台运行、断线重连、领取诊断 Issue、提供受控日志工具调用并上传结果。

目录浏览、文件查找、全局搜索、行窗口/时间段/目录配置差分已接入相同工具网关，完整参数、分页、权限范围及工具发现机制见 [Agent 工具说明](AGENT_TOOLS.md)。此版本诊断搜索需要同步升级存储 Worker 的精确路径能力。

互证协作支持协作者目录、验证请求工具和持久化请求/回复。Agent 提交阶段结果后释放执行槽，待回复就绪按原 Issue 和 session 续跑；协议、预算与升级要求见 [Multica 交互对比与优化](MULTICA_COLLABORATION_COMPARISON.md)。使用新协作工具时应同时升级 Manager 与 agent-cli，配置文件与注册凭据无需重建。

## 交付文件

运行 `bash tools/build_agent_cli.sh` 生成：

- `dist/agent-cli/windows-amd64/agent-cli.exe`、Windows ARM64 版本及对应 ZIP。
- `dist/agent-cli/linux-amd64/agent-cli`、Linux ARM64 版本及对应 tar.gz。
- 各包内含示例配置、平台服务文件和本说明，顶层 `SHA256SUMS` 用于校验。

二进制使用 `CGO_ENABLED=0`，无需 Go、Node.js 或 Python 运行时。选择外部 Codex/Claude/OpenCode 执行器时，目标机器仍需安装对应工具及其运行依赖并完成登录；API 执行器不依赖这些 CLI。包内 `config.opencode.example.json` 是仅使用 OpenCode 的最小配置，复制为 `config.json` 后修改 Manager 地址即可按下文接入。

## DIAGNOSIS_RUNTIME_TOKEN 从哪里来

**它是 Manager 签发的运行环境注册凭据。** `DIAGNOSIS_RUNTIME_TOKEN` 只是默认存放该凭据的环境变量名。不要把 Runtime ID、管理员登录 Token、Manager–Worker 集群 Token 或模型 API Key 填到这个变量中。CLI 的 `init` 和 `register` 都不会生成这个凭据，也不能自行批准运行环境。

### 管理页面生成（推荐）

1. 管理员登录 Manager，进入“多 Agent 诊断任务”面板，打开“专家与环境配置”。
2. 在“执行环境”填写可识别的客户端名称，例如 `storage-opencode-linux-01`，点击“生成注册凭据”。每台机器建议创建独立环境。
3. 立即安全保存页面显示的 **环境 ID** 和 **注册凭据**。注册凭据只在创建响应中显示一次，后续列表无法找回。
4. 将注册凭据设置到目标机器的 `DIAGNOSIS_RUNTIME_TOKEN`，然后运行 `agent-cli register --config ...` 上报执行能力。
5. 管理员核对机器、能力清单后点击批准；再将专家设为 `remote`，选择该 Runtime ID 和可用执行器 ID，保存配置。组件绑定和 SRE 专家也在管理页面配置。

生成时环境默认未批准，允许登记能力，领取 Issue 会被拒绝。CLI 会保持运行等待批准。角色职责、知识、日志权限及组件绑定由 Manager 管理；本地配置只决定这台机器提供什么执行器。

### 通过管理 API 生成

下面 PowerShell 示例假定已通过现有登录流程取得管理员会话 Token，并将其放入当前会话的 `ANALYZER_ADMIN_TOKEN`。这是管理会话凭据，与新签发的运行环境凭据不同；不要把它传给 daemon。

```powershell
$manager = 'https://analyzer.example.internal'
$adminHeaders = @{ Authorization = "Bearer $env:ANALYZER_ADMIN_TOKEN" }
$created = Invoke-RestMethod -Method Post -Uri "$manager/api/diagnosis/runtimes" `
  -Headers $adminHeaders -ContentType 'application/json' `
  -Body '{"name":"storage-opencode-windows-01"}'
# 仅为同一会话中的 CLI 设置注册凭据，不输出到终端
$env:DIAGNOSIS_RUNTIME_TOKEN = $created.token
$runtimeId = $created.runtime.id
.\agent-cli.exe register --config .\config.json
# 管理员核对登记结果后批准；也可在管理页面完成
Invoke-RestMethod -Method Put -Uri "$manager/api/diagnosis/runtimes/$runtimeId" `
  -Headers $adminHeaders -ContentType 'application/json' -Body '{"approved":true}'
```

Linux 也可调用同一接口：`POST /api/diagnosis/runtimes`，Header 为 `Authorization: Bearer <管理员会话Token>`，JSON 为 `{"name":"storage-opencode-linux-01"}`。返回 `201`，结构为 `{"runtime":{"id":"runtime-…","approved":false,...},"token":"rt-key-…"}`。妥善保存创建响应中的 token；只有创建接口返回明文。批准接口为 `PUT /api/diagnosis/runtimes/{id}`，JSON 为 `{"approved":true}`，同样需要管理员会话。

### 生成算法、保存和更换

Manager 使用 Go `crypto/rand` 生成 **16 字节随机数（128 位）**，转为 32 位十六进制并加 `rt-key-` 前缀。数据库只保存该完整字符串的 SHA-256 哈希；客户端通过 HTTPS 的 Bearer Header 传送明文，服务端比对哈希认证。随机生成代码在 `internal/diagnosis/engine.go` 的 `ID`，签发与认证在 `internal/manager/api_diagnosis.go`。

当前凭据没有自动到期时间，没有明文找回或原环境内轮换接口。丢失或泄露时，管理员先停用旧环境（`approved=false`），创建新环境和新凭据，更新目标机器配置，重启并登记，批准新环境，更新专家允许的 Runtime ID。停用会禁止后续领取和任务操作；已发送到模型的内容无法撤回。既有任务保存了旧配置快照，不能仅靠更改专家配置迁移，应取消受影响任务并按新配置重建。停用环境仍可登记能力，但不会因此自动重新获得批准。

## 配置文件放在哪里、如何填写

所有命令均支持 `--config <文件路径>`；部署建议统一使用绝对路径。不指定时：Linux 使用 `$XDG_CONFIG_HOME/dist-log-agent/config.json`，未设置 XDG 时为 `~/.config/dist-log-agent/config.json`；Windows 为 `%APPDATA%\dist-log-agent\config.json`。服务运行账号不同，其默认目录也会不同。

`init --manager-url ... --config ...` 创建默认 Codex 配置，已有文件时拒绝覆盖。也可以复制包内示例，只保留实际安装的执行器。文件必须是 **UTF-8 无 BOM 的标准 JSON**，不支持注释、尾逗号、未知字段、多个 JSON 对象或 `${VAR}` 字符串插值。Windows 路径使用 `C:/...`，或者将反斜杠写成 `\\`。PowerShell 5 的 `Out-File -Encoding utf8` 会写 BOM，建议用编辑器保存为无 BOM UTF-8。

| 顶层字段 | 设置方法 |
| --- | --- |
| `manager_url` | 必填，Manager 根地址，例如 `https://analyzer.example.internal`；不要加 `/api/diagnosis`、查询参数或用户名密码。远程连接要求 HTTPS，HTTP 仅允许回环地址调试。 |
| `runtime_token` | 直接在配置文件中保存注册凭据（推荐方式，所有配置统一放入配置文件，开箱即用）。 |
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
| `input_mode` | 仅 `kind=command` 自定义执行器有效：`stdin`（默认，标准 JSON `{"system","prompt"}` 输入）、`prompt_stdin`（纯文本 Prompt 输入）或 `arg`（参数传递）。 |
| `args` | 仅 `kind=command` 可使用的参数数组（用于新建会话或默认单轮执行）。支持动态参数映射宏：`{session_id}`（标准 RFC 4122 UUID 格式，如 `b2ad64a6-5120-6a57-af89-dde2ab7bbc51`）、`{prompt}`、`{system}`、`{model}`、`{is_resume}`、`{issue_id}`、`{run_id}`、`{job_id}`。内置 CLI 适配器禁止自定义参数，以固定协议调用。 |
| `resume_args` | 仅 `kind=command` 可选：恢复会话专用参数数组（用于模式 2：显式区分新建与恢复）。同一 Issue 进行第 2 轮及后续多轮交互时生效；恢复时标准输入自动仅传入增量 `prompt`，避免重复消耗 token。未配置时自动回退沿用 `args`。 |
| `env` | 仅 `kind=command` 支持的自定义环境变量映射字典（如 `{"MY_MODEL": "{model}", "MY_SESSION": "{session_id}"}`），支持动态参数映射宏。 |
| `model.model` | CLI 的可选模型名；OpenCode 必须使用 `opencode models` 列出的 `provider/model` 格式。未指定时使用工具本地默认模型。API 类型必填。 |
| `api_key_env` | 仅 API 执行器用于读取模型密钥的环境变量名。OpenCode 使用它自己的登录资料或提供商环境变量。 |
| `model.base_url` | API 类型必填，模型服务端点，例如 `https://model.example.internal/v1`；与 Manager 地址不同。 |
| `model.provider` / `model.enabled` | API 示例使用 `openai` / `true`，适用于 OpenAI 兼容端点。 |
| `model.api_key` | 可选明文模型密钥，仅在受保护配置内使用；优先使用 `api_key_env`。 |
| `model.timeout_sec` | API 请求超时秒数；示例 300。CLI 每轮子进程当前固定最多 3 分钟，不由这个字段控制。 |

### OpenCode 最小配置（Linux / Windows 通用）

```json
{
  "manager_url": "https://analyzer.example.internal",
  "runtime_token": "<Manager签发的注册凭据>",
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
read -r -s -p 'Manager 签发的注册凭据: ' DIAGNOSIS_RUNTIME_TOKEN
echo
export DIAGNOSIS_RUNTIME_TOKEN
./agent-cli check --config ./config.json
./agent-cli agents list --config ./config.json
./agent-cli register --config ./config.json
./agent-cli daemon start --config ./config.json
```

Windows PowerShell 注册并启动（凭据输入示例仅在当前终端有效）：

```powershell
Copy-Item .\config.opencode.example.json .\config.json
# 编辑 config.json，填写实际 Manager 地址和 opencode.exe 路径
$credential = Get-Credential -UserName 'runtime' -Message '密码栏填 Manager 签发的注册凭据'
$env:DIAGNOSIS_RUNTIME_TOKEN = $credential.GetNetworkCredential().Password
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
| **Windows 批处理 (.cmd/.bat)** | `"command": "codeagent.cmd"` | 提示 `命令行太长` | Windows `cmd.exe` 有 8191 字符上限。**严禁在 args 中使用 `{prompt}`**，改用文件宏：`"args": ["--file", "{prompt_file}"]` 并设 `"input_mode": "arg"`。 |
| **管道输入模式 (stdin)** | `"input_mode": "prompt_stdin"` | 进程卡住或 EOF 直接退出 | 工具不支持 stdin 读取或读完后要求交互。若仅需任务文本，改用 `"input_mode": "stdin_prompt_only"`；若工具仅支持参数传参，改用 `"input_mode": "arg"`。 |
| **大模型 API** | `"kind": "api"` | 401 Unauthorized / 连接超时 | 检查 `model.base_url` 是否通畅，以及环境变量（如 `DIAGNOSIS_AI_API_KEY`）是否在当前终端正确 export。 |
| **Codex / Claude / OpenCode** | 内置 CLI 适配器 | 模型调用报错 | 检查对应 CLI 工具在当前运行用户下的全局登录资料与提供商配置。 |

## 初始化与 Agent 注册

先在 Manager 的“诊断专家与执行环境”页面创建运行环境，获得注册凭据。不要把凭据写入命令参数或提交到仓库。`--manager-url` 支持 `http://` 和 `https://` 协议（支持内网或远端 HTTP/HTTPS Manager）。

Linux：

```bash
# 支持 http:// 或 https:// 访问远端 Manager
./agent-cli init --manager-url http://analyzer.example.internal:8080 --config ./config.json
export DIAGNOSIS_RUNTIME_TOKEN='<运行环境注册凭据>'
./agent-cli agents list --config ./config.json
./agent-cli register --config ./config.json
./agent-cli daemon start --config ./config.json
./agent-cli daemon status --config ./config.json
```

Windows PowerShell：

```powershell
# 支持 http:// 或 https:// 访问远端 Manager
.\agent-cli.exe init --manager-url http://analyzer.example.internal:8080 --config .\config.json
$env:DIAGNOSIS_RUNTIME_TOKEN = '<运行环境注册凭据>'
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
# 在 config.json 中可直接设置（模式 2：显式区分新建与恢复）：
# {
#   "id": "codeagent",
#   "kind": "command",
#   "command": "codeagent",
#   "input_mode": "prompt_stdin",
#   "args": ["run", "-m", "{model}", "--session-id", "{session_id}"],
#   "resume_args": ["resume", "-m", "{model}", "--session-id", "{session_id}"]
# }
# 说明：
# - 首次新建会话：执行 args，{session_id} 替换为标准 RFC 4122 UUID，stdin 传入完整 System Prompt + 任务 Prompt；
# - 后续恢复会话：自动切换为 resume_args，{session_id} 保持相同 UUID，stdin 自动仅传入增量 Prompt。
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

`agent-cli.log` 每 10 MiB 轮转，保留 3 个旧文件；`launcher.log` 保存后台启动早期错误。运行中连接或模型故障不会要求人工重新启动。`daemon start` 不安装开机启动项；需要机器重启恢复和进程崩溃自动拉起时使用下面的系统服务。

## Linux systemd

包内 `agent-cli.service` 为安装模板。由运维人员调整 User、ExecStart、WorkingDirectory 和 EnvironmentFile，确保使用拥有 Agent 登录资料的账号。凭据环境文件需仅允许服务账号读取。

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

- API：使用本地模型配置，复用有预算的 JSON 工具循环。
- Codex：首次 `codex exec`，后续 `codex exec … resume <thread_id> -`；不使用 `--ephemeral`，通过 stdin 输入新一轮内容，保持 read-only sandbox、Issue 专用工作目录和 JSONL 结果解析；忽略用户 config.toml，避免默认加载其中的 MCP 配置，不使用绕过审批或 sandbox 的参数。需要支持 `--ignore-user-config` 和 `exec resume` 的 CLI 版本；认证仍由原来的 `CODEX_HOME` 管理，自定义 provider 需要企业 JSON wrapper 接入。协议参照 [OpenAI Docs：非交互会话恢复](https://developers.openai.com/codex/noninteractive/)。
- Claude Code：print JSON 模式，首轮读取 `session_id`，后续 `--resume <session_id>`；移除 `--no-session-persistence`，禁用原生工具并使用空的严格 MCP 配置。原来的 `CLAUDE_CONFIG_DIR` 保持不变，Issue 专用项目名由 `CLAUDE_CODE_PROJECT_DIR_NAME` 指定，以便隔离与清理会话。**需要 Claude Code v2.1.234 或更新版本**；此变量的支持范围和恢复参数见 [官方会话文档](https://code.claude.com/docs/en/sessions)及 [CLI 参数](https://code.claude.com/docs/en/cli-reference)。
- OpenCode：首次 `opencode run --format json --agent dist-log-diagnosis`，从事件读取 `sessionID`，后续追加 `--session <sessionID>`；解析完成的 text 事件，拒绝 error、截断或未正常结束的输出。专用 primary Agent 和全局权限设为 deny，禁用分享、自动升级及默认插件，使用 Issue 专用工作目录。原生日志/文件/shell/MCP 工具不能代替平台授权日志工具。提供商认证仍由 OpenCode 管理；自定义全局插件及本机程序属于可信部署配置，需使用专用服务账号审查，不提供操作系统级隔离。实现核对了 [官方 run 源码 v1.2.27](https://github.com/anomalyco/opencode/blob/v1.2.27/packages/opencode/src/cli/cmd/run.ts)、[CLI 参数](https://opencode.ai/docs/cli/)和[权限配置](https://opencode.ai/docs/permissions/)；目标安装须支持这些参数及 JSON 事件协议。
- command：本机明确配置的可执行程序接收 `{"system":"...","prompt":"..."}`，返回与平台工具循环一致的 JSON envelope。该程序属于受信任的本地插件，不提供任意程序的操作系统级隔离保证。

外部进程不继承 DIAGNOSIS_* / AGENT_CLI_* 控制面凭据环境变量；日志工具调用由 agent-cli 使用自己的凭据代理。CLI 自身的登录资料留在本机。模型调用内容仍可能发送给对应提供方，选择执行环境时需符合日志数据策略。

协议、记忆、日志权限和 Issue 生命周期详见仓库 `docs/MULTI_AGENT_DIAGNOSIS.md`。Codex、Claude、OpenCode 适配器的解析有固定协议测试；实际第三方账号连通性需在目标环境验证，不会自动发起付费模型调用。

## 同一 Issue 的 session 与记忆生命周期

三个内置 CLI 都默认复用原生会话，无需新增配置字段。会话身份由 Manager/Runtime、Job ID、Issue ID、专家 ID 和本地执行器配置共同隔离，始终使用明确的 session ID，不使用 `--last` 或“继续最近会话”。同一执行器处理不同 Issue 时不会共用会话；同一 Issue 的专家或执行器配置改变时使用新的会话。

1. 首轮创建原生会话，输入平台协议、角色职责、任务快照、Manager 保存的 memory 和已有证据/报告。
2. 后续工具轮次恢复同一 session，只传新工具结果；JSON 格式修正也作为新一轮输入，不再重复拼接历史。原生 CLI 保留此前输入和输出，并按自身策略压缩上下文。
3. 每次工具调用前仍提交 Manager memory 检查点；最终诊断结论、证据和最终 memory 仍由 Manager 保存。平台预算、租约、记忆版本和结果验证继续生效。
4. 本地 session 映射原子写入 `state_dir/sessions/<运行环境摘要>/<Issue配置摘要>/session.json`，固定工作目录为其旁的 `work/`。daemon 重启、任务再次领取或 SRE 等待互证后再次执行，使用保存的明确 ID 恢复，并补发最新任务快照；同一轮内仍只传增量工具结果。
5. 原生调用失败时标记该会话不可继续。下一次平台允许的重试创建新会话，从 Manager 最近检查点恢复；旧 ID 保留到最终清理。不会在不确定的失败后立即隐式重复调用模型。跨机器调度时不迁移原生 session 文件，依赖 Manager 检查点重建。

**何时销毁：**`in_review`、`todo` 和等待互证不是结束状态，session 会保留。客户端执行后及周期性登记时查询 `POST /api/diagnosis/client/session-status`（`job_id`、`issue_id`）；该接口只允许 Runtime 查询自己曾执行过的 Issue。Issue 或整个 Job 变为 `done` / `cancelled` / `failed` 后清理本地会话，通常在下一次检查时完成；daemon 停止时保留，重新启动后继续检查。

- OpenCode 调用官方 `opencode session delete <id>`，确认成功或该 ID 已不存在后删除映射和专用工作目录。
- Claude Code 删除本工具命名的专用 `projects/diagnosis-…` 目录中的 transcript、相关项目状态及本地映射，不触碰账号登录资料及其他项目。
- Codex 只删除 session ID 匹配且首行元数据中的 ID、工作目录均属于当前 Issue 的 rollout 文件，再删除本地映射。原生数据库索引、工具自身运行日志和提供商侧记录不在此清理范围；不直接修改第三方 SQLite 内部表。

Manager 失联、权限撤销、第三方工具不可用或清理失败时，保留会话等待核实/重试，避免误删仍需继续的 Issue。更换 Runtime 凭据、服务账号、CLI 数据目录或移除执行器前，应先完成/取消相关 Issue 并让旧客户端完成清理，否则旧作用域缓存可能需要运维按记录的 session ID 清理。会话文件可能包含诊断日志内容，服务账号和 state_dir 仍需适当文件权限；删除本地会话不等于删除 Manager 的诊断结果。

API 与通用 `command` 执行器继续使用上下文重放；通用命令尚未约定原生 session 创建/恢复/删除协议，不会擅自传入第三方 CLI 参数。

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
