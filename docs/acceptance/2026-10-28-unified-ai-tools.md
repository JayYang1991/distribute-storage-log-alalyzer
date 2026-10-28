# AI 入口工具统一验收

日期：2026-10-28；基准提交：ca130e0。

## 实现

- 工具目录、参数、严格 JSON 解码抽到无运行时依赖的 internal/diagnostictools；diagnosis 类型别名兼容现有 CLI 和 API。
- 共享 16 个通用只读工具。归档 Copilot、报告聊天、单文件聊天、单文件 Agent 下钻通过 Manager ArchiveInvestigator 使用与 Job 相同的搜索、读取、统计、差分、结构化探查实现。
- 每次执行校验账号状态、归档访问权限、文件范围、差分权限。单文件只允许当前文件，禁止借 file_b/global/目录扩大范围。网关发现失败不回退本机文件读取。
- 异步归档与单文件任务保留认证主体权限快照；受限 API Token 与账号当前权限取交集，不能因相同管理员用户名获得 diff:view。
- 聊天目录不下载日志；工具执行才取精确文件目录。原远端搜索测试补充真实目录协议，保留搜索次数、集群认证和证据事件断言。原单文件缓存下载次数测试保持通过。
- 聊天有 30 次工具预算和 60 秒调用超时；继续受原模型探索轮数限制。原文返回可追溯响应锚点，归档 Copilot 继续广播 evidence.added；不创建隐藏 Job，不冒充持久化 Job 证据。
- search_diagnostic_knowledge 的版本字段明确为 software_version，避免与黑板整数 version 字段冲突。

## 通过

- go test ./internal/ai ./internal/diagnosis ./internal/diagnosisclient ./internal/diagnostictools ./internal/manager
- 最终异步主体透传补充后：go test ./internal/manager -run 'TestAISingleFileRun|TestSharedInvestigation|TestSharedArchiveInvestigation|TestCopilotRun' -count=1
- go test -race ./internal/ai ./internal/diagnosis ./internal/diagnostictools
- 最终权限透传后：go test -race ./internal/ai -run 'TestInvestigation|TestSingleFileChatUsesShared' -count=1
- go test -race ./internal/manager -run 'TestSharedInvestigation|TestSharedArchiveInvestigation|TestCopilotSearchWorkerArchive|TestCopilotWorkerChartsAndTopology' -count=1
- go vet ./internal/ai ./internal/diagnosis ./internal/diagnostictools ./internal/manager
- go build -o /tmp/dist-log-analyzer-unified ./cmd/analyzer
- git diff --check

新增回归验证参数同源、跨入口搜索分页语义一致、单文件与 file_b 隔离、权限撤销、Token 不提权、网关失败不回退、调用预算、聊天不创建 Job，以及无本机归档时模拟模型经真实单文件聊天链路调用共享工具并取得原文。模型使用可控 HTTP fixture，无付费模型或真实集群操作。

## 全量检查失败

go test ./... 只有 cmd/agent-cli 的 TestWindowsZipPackageIntegrityGuard 失败：本机已有 dist/agent-cli Windows ZIP 存在 CRLF、多行批处理和卸载脚本问题。其余包通过。本问题已在上一批独立基准快照复现，见 2026-10-28-diagnostic-trust.md；本批未修改这些发布产物。

## 范围与限制

- 黑板、专家互证、补采登记、完整分析记录仍依赖显式 Job；原生物化与宿主机工具由原生执行器提供。统一通用契约不赋予聊天 Job 管理或宿主机权限。
- 聊天对远端 Worker 暂不公布依赖 Manager 本地输入的指标、实体、时间线和 Trace 解析工具；其余通用能力沿用 Worker 路由，旧 Worker 缺少精确路径检索时拒绝执行。
- 老注册表保留归档图表、节点、文件、报告和业务导航扩展；未挂载 Manager 网关的独立测试/嵌入式 AI 服务保持原实现。生产 Manager 创建服务时统一挂载。
- 未运行浏览器或真实模型验收；本批没有前端资产改动。
