# 仓库研发与 AI 协作规范 (Repository Guidelines)

## AI 协作与研发工作流

根据用户在 2026-10-19 最后一轮 Gemini 运行结束后的明确要求，**Codex 统一负责本项目的规划、设计、编码实现、缺陷修复、代码审查、测试验证与交付验收**。该流程已全面取代早期的 Codex–Gemini 拆分模式，并适用于所有新任务及恢复的会话。除非用户再次明确要求委派，否则不得调用 Gemini CLI、`agy` 或其他实现代理（详见 `docs/AI_WORKFLOW.md`）。

- **修改前探查与工作区保护**：在编辑代码前，必须先检查需求、相关源码实现以及当前工作区的已有改动；严格保留无关或尚未验收的变更，保持每个实施批次的范围聚焦、边界清晰。
- **直接实现与独立验收**：由当前主代理（Codex）直接完成应用代码、测试用例、前端资源、运维脚本及缺陷修复的编写，随后审查实际 `git diff` 并独立运行验收检查。默认工作流无需编写 Gemini 任务书或等待外部代理进程。
- **缺陷修复强制测试看护（红线要求）**：**所有缺陷修复（Bug Fix）都必须同步新增或补充自动化回归测试用例进行看护**（后端在对应包下补充 `*_test.go` 用例，前端在 `tools/js_tests/` 下补充行为回归测试并接入 `internal/web/js_syntax_test.go`），确保缺陷场景被精准覆盖且后续演进不会回退，严禁无测试用例看护的裸修。
- **推送远端前强制执行全量测试（红线要求）**：**在将代码推送到远端仓库（`git push`）之前，必须执行全量测试用例并确保 100% 通过**（包括 `go test ./...`、`node tools/js_linter/check_js.js --strict` 以及子模块 `(cd tools/logkb && go test ./...)`）。任何测试未通过的批次严禁提交或推送。
- **测试产物禁止提交（红线要求）**：测试、调试、性能评估及验收过程中生成的临时文件和结果一律不得暂存或提交，包括日志、控制台输出、截图/录屏、JSON/CSV/HTML 结果、覆盖率报告、临时验收 Markdown、模型响应与会话记录、运行时配置/数据库、缓存及临时构建产物。不得以“验收证据”或“过程记录”为由提交到 `docs/acceptance/`、`docs/images/` 或其他目录。优先写入系统临时目录；确需放在仓库内时统一使用已忽略的 `.test-artifacts/`。提交前必须检查 `git status --short` 和 `git diff --cached --name-status`，确保暂存区只包含本批源码、自动化测试代码、必要的可复用合成测试夹具与长期维护文档；不得用 `git add -f` 绕过忽略规则加入测试产物。测试命令、通过/失败状态与剩余风险在交付消息中报告，不另行生成入库的测试结果或临时验收报告。正式测试代码和必要夹具不属于临时产物，必须继续保留并维护。
- **新增自定义配置必须同步备份恢复（红线要求）**：凡新增任何持久化用户自定义配置项（包括 `bbolt` bucket/key、用户偏好、规则、模板或环境资产元数据），必须在同一批次同步补齐 `internal/model/config_backup.go`、`internal/manager/api_config_backup.go` 中的导出、摘要统计（`ConfigBackupSummary` / `summarizeFullConfigurations` / `countBackupSummaryItems`）、还原（`applyFullConfigurations`）逻辑，并在 `internal/manager/config_backup_test.go` 中补充回归测试。新增字段须使用 `omitempty` 保持现有 `full_system_config v2` 向后兼容；涉及密钥/哈希/令牌的字段必须在 `masked` 模式下脱敏且回导时保留已有真实值；存在乐观锁 `Revision` 的配置还原前必须对齐目标环境当前 `Revision` 且不得静默吞掉 `Save*` 错误；跨机敏感配置（如节点拓扑/HA）须默认跳过并仅在显式参数下应用。
- **新增平台能力必须同步补齐 MCP 工具与 IM 消息调用通道（红线要求）**：凡新增或扩展面向用户/运维的平台能力（含诊断工作流、报告生成与投递、归档/媒体检索、智能体与小队策略、系统运维配置等），必须在同一批次同步完成以下 4 项对接，禁止只做 Web UI 或只做接口：
  1. 补齐对应的 MCP 工具定义与执行器实现（`internal/manager/api_mcp.go` 或 `internal/manager/api_mcp_platform_tools.go`）；
  2. 同步更新 IM 网关工具路由白名单（`internal/manager/api_chat_gateway_llm.go` 中的 `chatGatewayCoreTools` / `chatGatewayToolDomains`）与非查询类操作审计分类（`internal/manager/api_chat_gateway_audit.go` 中的 `classifyIMNonQueryMCPTool`）；
  3. 同步打通 **IM 消息调用通道**：在 `immutableIMCoreSystemPrompt`（`internal/manager/api_chat_gateway_executor.go`，覆盖 `llm_gateway_mcp` 与 `executor_mcp`）及 `routeChatIntentBuiltin` / `fallbackChatRoute`（`internal/manager/api_chat_gateway.go`，覆盖 `builtin` 模式）中显式说明新工具用途与触发条件，防止模型误用只读查询或口头总结敷衍；高频操作同步补齐确定性斜杠/自然语言快捷入口（`handleNewChatRequest` / `handleBoundJobReply`）并更新 `chatHelpText()`；
  4. 在 `internal/manager/api_mcp_test.go`、`api_mcp_platform_tools_test.go` 或对应测试文件中同步更新工具总数，并补充 MCP 与 IM 消息调用（含自然语言、斜杠/引用回复、RBAC 权限校验、敏感凭据脱敏、乐观锁及现有字段保留）的自动化回归测试。
  若某项改动确为纯前端样式/底层内部重构而无需暴露 MCP 或 IM 调用，须在交付说明中明确说明原因。
- **验收报告与证据准则**：如实报告各项检查的状态（通过、失败或未运行）、具体原因及剩余风险。任何前序执行器的完成报告或单纯的零退出码（exit code 0）本身不能作为验收依据，接收既有改动前必须审查代码差异并独立跑通验证。
- **聚焦提交与即时推送**：每个批次通过代码审查、测试看护与全量测试门禁后，立即创建聚焦的 Git Commit 并推送到当前分支配置的远端/上游（用户已常态化授权该工作流），随后再启动下一批次。仅暂存（stage）已验收的本批次文件，保留无关或未验收的工作区修改。严禁提交失败批次、严禁绕过 Git Hooks（如 `--no-verify`）；除非用户显式要求，否则严禁强制推送（`--force`）或改写提交历史。若提交或推送受阻，必须准确报告阻塞原因，不得声称发布已成功。
- **权限与高危操作边界**：用户已授权的常规研发工作无需额外审批门禁，但必须遵守实际工具权限。涉及生产/真实环境部署、破坏性操作以及真实集群或磁盘格式化操作时，必须遵循相应操作的明确授权要求。

## 项目架构与目录组织

本项目是基于 Go 语言构建的分布式系统日志分析平台，采用 **Manager–Worker 主从分布式架构（支持单节点 Standalone 与主备高可用 Active-Standby HA）+ 跨平台宿主机 Agent 客户端（`agent-cli`）**，并将 Web 前端静态资源内嵌至单一静态编译二进制文件中（`CGO_ENABLED=0`）。

- `cmd/analyzer/`：主程序 CLI 入口，负责启动 Manager 管理节点或 Worker 分析节点。
- `cmd/agent-cli/`：跨平台（Linux/Windows amd64 & arm64）独立 Agent 客户端 CLI 与守护进程入口，支持节点注册、宿主机沙箱执行器调度、日志预检分析与开机自启管理。
- `cmd/agy-bridge/`：本地桥接辅助工具入口。
- `internal/manager/`：Manager 核心服务，涵盖 HTTP API 路由、任务分发调度、RBAC 权限与安全审计、主备高可用（基于 bbolt 在线快照同步与防脑裂双重法定人数仲裁）、多 Agent 与专家小队（Squads）管理、客户端目标模型 API 透传等。
- `internal/worker/`：Worker 核心分析引擎，负责多格式压缩包解压、流式日志解析、全文/正则检索及交互式图表（含 perf 火焰图/冰柱图、PUMP 分组图表）生成。
- `internal/ai/`：AI 智能分析服务，包含大模型客户端、多模型能力适配、执行代理（Execution Proxy）、上下文缓存与单文件深度根因推演。
- `internal/diagnosis/`：多 Agent 协同诊断与专家小队（Squad）编排引擎，负责 SRE 故障分诊、多角色黑板辩论、反幻觉与时间因果门禁、证据链契约校验及技能路由。
- `internal/diagnosisclient/`：宿主机 Agent 客户端运行时，负责任务拉取、子进程树生命周期监管、按需日志下载、本地 CLI 执行器（OpenCode、Claude、Codex、Gemini、AGY 等）调用与模型代理转发。
- `internal/diagnostictools/`：只读诊断工具注册目录（Catalog）与归档文件访问契约校验。
- `internal/agentcli/`：Agent CLI 配置持久化、后台守护进程（Daemon）、跨平台进程信号控制与系统服务（systemd / Windows Service & Registry）管理。
- `internal/indexer/`、`internal/logdata/`、`internal/rules/`：日志时间窗口索引、日志扫描与文件缓存、故障特征匹配引擎及误报消噪白名单（Noise Shield）规则引擎。
- `internal/store/`、`internal/model/`、`internal/config/`、`internal/diskutil/`、`internal/console/`：基于 `bbolt` 的持久化存储、全局共享数据模型、系统配置、磁盘智能探测与防呆格式化工具、带 UTC 时间戳的控制台日志输出封装。
- `internal/web/` 与 `internal/web/static/`：基于 `embed.FS` 内嵌的 Web 前端静态资产（`index.html`、CSS 样式、`js/modules/` 下的 `ai.js`、`multi_agent.js`、`squads.js`、`diagnosis.js`、`charts.js`、`archives.js`、`viewer.js`、`rules.js`、`cluster.js` 等模块）及前端语法与行为回归测试挂载入口（`js_syntax_test.go`）。
- `testdata/`：跨包共享的测试夹具与样本数据；Go 单元测试文件（`*_test.go`）与被测实现文件同目录存放。
- `tools/`、`scripts/`、`docs/`：
  - `tools/js_linter/check_js.js`：前端 JavaScript 静态语法与未声明变量引用严格检查器。
  - `tools/js_tests/`：前端核心逻辑与交互回归看护测试集。
  - `tools/logkb/`：独立的日志向量知识库（LogKB）Go 子模块，支持源码日志点扫描、知识卡片构建与向量包（`logkb.bundle/v1`）导出检索。
  - `tools/chart_perf/`、`tools/single_file_ai_eval/`、`tools/convert_rules.*`、`tools/perf_flamegraph.py`、`tools/build_agent_cli.sh`、`tools/build_logkb.sh`：图表性能基准、AI 评估、规则转换、火焰图生成及跨平台构建脚本。
  - `scripts/`：系统安装、卸载、启停、备份恢复、升级回滚脚本及 `scripts/agent-cli/` 跨平台客户端自启脚本。
  - `docs/`：架构设计文档、用户指南（`USER_GUIDE.md`）、特性规格说明等长期维护文档；测试过程与验收结果不得写入版本库。

## 构建、测试与常用开发命令

要求使用 **Go 1.22.6 及以上版本**，所有命令均在仓库根目录下执行（需安装 Node.js 以避免 Go 测试跳过前端 JavaScript 校验与看护用例）：

- `go build -o bin/dist-log-analyzer ./cmd/analyzer`：本地编译主程序二进制文件。
- `go run ./cmd/analyzer manager --host=127.0.0.1 --port=8080 --data-dir=./data`：在本地启动 Manager 节点。
- `go test ./...`：执行主模块全量 Go 测试套件（同时用于发布 CI 及推送前全量门禁，内含前端静态语法与 `tools/js_tests/` 回归看护）。
- `(cd tools/logkb && go test ./...)`：执行独立子模块 `logkb` 的全量单元测试。
- `go test ./internal/worker -run TestName`：运行指定包下的定向测试用例。
- `go test -race ./internal/diagnosisclient ./internal/agentcli ./cmd/agent-cli -timeout=5m`：运行 Agent 客户端与进程树生命周期的并发竞态（Race）检测。
- `go test -cover ./...`：检查代码测试覆盖率（未配置硬性数值下限，但新功能与缺陷修复须具备有效覆盖）。
- `node tools/js_linter/check_js.js --strict`：严格检查前端 JavaScript 语法及跨文件变量/函数引用完整性。
- `bash tools/install-hooks.sh`：安装并启用 `.githooks/pre-commit` 钩子（提交时自动校验前端 JS 语法与 Windows `.bat` 批处理规范）。
- `bash tools/build_agent_cli.sh`：编译并打包 Linux/Windows（amd64/arm64）`agent-cli` 客户端压缩包至 `dist/agent-cli/`（`cmd/agent-cli` 中的归档完整性测试会校验生成的 Windows zip 包）。
- `bash tools/build_logkb.sh`：运行 `logkb` 单元测试并构建跨平台 `logkb` 发行包至 `dist/logkb/`。
- `bash package.sh`：编译 Linux/amd64 纯静态发布二进制并重新生成 `dist/` 下的安装包归档与 SHA256 校验文件。

## 代码风格与命名规范

- **Go 代码规范**：所有 Go 代码修改必须使用 `gofmt` 格式化；使用 Tab 缩进、全小写包名（package name），导出标识符采用 `PascalCase`，包内私有标识符采用 `camelCase`。文件名沿用描述性的小写下划线命名风格（例如 `config_diff_engine.go`、`execution_model.go`）。
- **前端代码规范**：遵循 `internal/web/static/` 下现有模块化脚本的格式与作用域约定，修改任何前端资源后必须运行 `node tools/js_linter/check_js.js --strict` 以及对应的 `tools/js_tests/` 测试脚本。
- **跨平台脚本规范**：Windows 批处理（`*.bat`）与 PowerShell（`*.ps1`）脚本必须保持 `CRLF` 换行符（受 `.gitattributes` 保护）；`.bat` 脚本严禁使用多行括号块 `( ... )`，必须使用 `goto` 与 `:label` 进行分支跳转。

## 测试与缺陷看护规范

- **基础测试约定**：使用 Go 标准库 `testing` 包，遵循 `*_test.go`、`TestXxx` 与 `BenchmarkXxx` 命名约定。回归测试用例应就近放置在被修改行为所在的包旁，共享测试固件统一保存在 `testdata/`。
- **缺陷修复必加看护用例**：
  1. 每次修复缺陷（Bug Fix）时，必须同步编写覆盖该缺陷触发路径的单元测试或集成测试。
  2. 后端缺陷须在对应 Go 包中新增或增补 `*_test.go` 断言；前端缺陷须在 `tools/js_tests/` 中新增或增补 Node.js 回归测试脚本，并确保由 `internal/web/js_syntax_test.go` 纳入 `go test ./...` 自动执行。
  3. 修复提交中必须同时包含业务修复代码与对应的看护测试代码。
- **推送远端前全量测试门禁**：
  1. 在执行 `git push` 推送远端前，必须运行全量测试套件：`go test ./...`、`node tools/js_linter/check_js.js --strict` 以及 `(cd tools/logkb && go test ./...)`。
  2. 若 `dist/agent-cli/` 下存在历史打包产物且修改了客户端或脚本，需先执行 `bash tools/build_agent_cli.sh` 更新产物，确保 `cmd/agent-cli` 归档守卫测试通过。
  3. 只有当全量测试用例全部通过（PASS）且工作区无遗留语法或格式错误（`git diff --check` 通过）时，才允许推送至远端分支。
- **集群端到端测试**：`python3 test_e2e_cluster.py` 仅允许针对可随时丢弃的本地测试集群运行（该脚本默认连接 8080 端口的 Manager、使用默认管理员凭据并要求至少一个在线 Worker，执行过程会修改集群状态数据）。

## Git 提交与 Pull Request 规范

- 遵循仓库近期提交历史格式：`feat(scope): description`、`fix(scope): description`、`docs(scope): description` 等，常用 `scope` 包括 `ui`、`ai`、`diagnosis`、`agent-cli`、`charts`、`manager`、`worker`、`logkb` 等，描述可使用中文或英文。
- 保持单次提交内容聚焦；缺陷修复提交应包含对应的回归看护测试。
- Pull Request 与交付总结应清晰说明问题背景、行为变化、新增看护用例、全量验证命令与结果以及关联问题；涉及 UI 改动时应在交付消息中提供界面截图或交互验证说明，截图及测试结果不得提交到版本库。

## 安全与配置注意事项

- 严禁将真实密码凭据、API 密钥、集群通信 Token、用户上传的日志归档以及运行时数据库（如 `data/` 目录、`*.db` 文件）提交到 Git 仓库。
- 在将系统暴露至非受控网络或生产环境前，必须替换默认管理员账号密码与默认 `cluster_token`。
- 自动化安装脚本（`install.sh`）与磁盘格式化功能仅限在已明确规划并获得授权的目标服务器环境中使用。
