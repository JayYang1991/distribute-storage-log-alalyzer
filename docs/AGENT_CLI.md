# Agent CLI：Windows / Linux 常驻执行节点

`agent-cli` 是独立程序，不需要运行 Manager 或 Worker。它负责注册客户端与本机可执行的 Agent、保持后台运行、断线重连、领取诊断 Issue、提供受控日志工具调用并上传结果。

## 交付文件

运行 `bash tools/build_agent_cli.sh` 生成：

- `dist/agent-cli/windows-amd64/agent-cli.exe`、Windows ARM64 版本及对应 ZIP。
- `dist/agent-cli/linux-amd64/agent-cli`、Linux ARM64 版本及对应 tar.gz。
- 各包内含示例配置、平台服务文件和本说明，顶层 `SHA256SUMS` 用于校验。

二进制使用 `CGO_ENABLED=0`，无需 Go、Node.js 或 Python 运行时。选择外部 Codex/Claude 执行器时，目标机器仍需安装对应工具并完成登录；API 执行器不依赖这些 CLI。

## 初始化与 Agent 注册

先在 Manager 的“诊断专家与执行环境”页面创建运行环境，获得注册凭据。不要把凭据写入命令参数或提交到仓库。

Linux：

```bash
./agent-cli init --manager-url https://analyzer.example.internal --config ./config.json
export DIAGNOSIS_RUNTIME_TOKEN='<运行环境注册凭据>'
./agent-cli agents list --config ./config.json
./agent-cli register --config ./config.json
./agent-cli daemon start --config ./config.json
./agent-cli daemon status --config ./config.json
```

Windows PowerShell：

```powershell
.\agent-cli.exe init --manager-url https://analyzer.example.internal --config .\config.json
$env:DIAGNOSIS_RUNTIME_TOKEN = '<运行环境注册凭据>'
.\agent-cli.exe agents list --config .\config.json
.\agent-cli.exe register --config .\config.json
.\agent-cli.exe daemon start --config .\config.json
.\agent-cli.exe daemon status --config .\config.json
```

`init` 默认添加一个 Codex 执行器配置，不会自动安装、登录或调用模型。`agents list` 检测配置中的可执行文件；Codex/Claude 仅调用 `--version`，不执行诊断。不可用的执行器以 available=false 上报。

客户端启动时自动 register，空闲时约每 30 秒重新检测和上报能力。连接失败采用退避重试；等待管理员批准时保持运行。注册不等于获得执行权限：管理员批准 Runtime 后，还需把业务专家配置为 remote，并选择 Runtime ID 和其中已注册的执行器 ID。

## 添加或删除执行器

```bash
# 已安装并登录的 CLI；可用绝对路径解决服务账号 PATH 不同的问题
./agent-cli agents add --config ./config.json --id codex --kind codex --command /usr/local/bin/codex
./agent-cli agents add --config ./config.json --id claude --kind claude --command /usr/local/bin/claude

# 模型 API
./agent-cli agents add --config ./config.json --id storage-api --kind api \
  --base-url https://model.example.internal/v1 --model your-model --key-env STORAGE_MODEL_KEY

# 企业自定义可执行 Agent：stdin/stdout JSON 协议
./agent-cli agents add --config ./config.json --id storage-agent --kind command \
  --command /opt/company/storage-agent --arg diagnostic-json

./agent-cli agents remove --config ./config.json --id claude
./agent-cli check --config ./config.json
./agent-cli daemon restart --config ./config.json
```

Windows 使用相同参数与 `agent-cli.exe`。Windows 内置适配器要求可直接执行的本机程序，建议指定 `.exe` 的绝对路径；不自动通过 shell 执行 `.cmd`、`.bat` 或 PowerShell 脚本。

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

本项目不会自动在开发机器安装上述服务；安装和服务账号授权由实际部署人员执行。

## 执行协议与数据边界

- API：使用本地模型配置，复用有预算的 JSON 工具循环。
- Codex：`codex exec` 非交互模式，通过 stdin 输入角色与任务，使用 read-only sandbox、临时工作目录和 JSONL 输出解析最终消息；忽略用户 config.toml，避免默认加载其中的 MCP 配置，不使用绕过审批或 sandbox 的参数。需要支持 `--ignore-user-config` 的 CLI 版本；认证仍由本机 Codex 管理，自定义 provider 需要企业 JSON wrapper 接入。
- Claude：print JSON 模式，禁用其原生工具并使用空的严格 MCP 配置，由本程序代理日志工具。
- command：本机明确配置的可执行程序接收 `{"system":"...","prompt":"..."}`，返回与平台工具循环一致的 JSON envelope。该程序属于受信任的本地插件，不提供任意程序的操作系统级隔离保证。

外部进程不继承 DIAGNOSIS_* / AGENT_CLI_* 控制面凭据环境变量；日志工具调用由 agent-cli 使用自己的凭据代理。CLI 自身的登录资料留在本机。模型调用内容仍可能发送给对应提供方，选择执行环境时需符合日志数据策略。

协议、记忆、日志权限和 Issue 生命周期详见 `docs/MULTI_AGENT_DIAGNOSIS.md`。Codex、Claude 适配器的解析有固定协议测试；实际第三方账号连通性需在目标环境验证，不会自动发起付费模型调用。
