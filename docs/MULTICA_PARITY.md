# Multica 功能对比与补齐说明 (v1.1.6)

本文档汇总本项目与 [Multica](https://github.com/multica-ai/multica)（截至 `v0.17.0`）的核心能力对比，以及 `v1.1.6` 中补齐的六项能力。

## 能力对比矩阵

| 能力维度 | Multica 特性 | 本项目现状 | 说明 |
| --- | --- | --- | --- |
| 共享技能库 (Skills) | 跨 Agent 复用 `SKILL.md` 与附属脚本、渐进式披露、CLI 导入导出 | 已完备 | 独立 bbolt 存储、版本回滚、三层渐进式披露、安全体检、Zip/URL 导入、Runtime 扫描与诊断沉淀（见 `docs/SHARED_SKILLS.md`） |
| 专家小队 (Squads) | 默认队长接单、成员花名册、任务分派、看板与讨论 | 已完备 | 支持 `generic`/`diagnostic` 双模式、DAG 调度、固化验收标准、强指令与插单抢占（见 `docs/AGENT_SQUADS.md`） |
| 本地守护进程 (Daemon / Runtime) | 多 CLI 接入、会话续接、环境变量清洗、尾部 stderr 缓冲、记忆隔离 | **已补齐** | 新增 `64 KiB` 尾部环形 stderr 缓冲区，确保噪声输出后仍保留崩溃堆栈；Codex 默认注入 `-c features.memories=false` 避免跨任务串味 |
| 自动化巡检 (Autopilots) | Cron 定时与 Webhook 事件触发、Runbook、并发上限、执行历史与 CLI | **已补齐** | 支持 5 字段 Cron（含 `@hourly`/`@daily`/`@weekly` 与 IANA 时区）、HMAC/Secret Webhook、一次性密钥、并发限制与 `agent-cli autopilot` |
| 收件箱与通知 (Inbox) | 未读/待确认聚合、默认仅推送终态报告、可选阶段交接、`@mention` 通知 | **已补齐** | 顶部状态栏角标与收件箱子视图；支持 `all`/`unread`/`attention`/`archived` 筛选、`include_stage_handoffs` 开关及讨论 `@username` 提及 |
| 交互式阻塞澄清问答 | 智能体阻塞时向人类发起结构化选择题与补充输入 | **已补齐** | `DiagnosisFinding.blocking_questions` 支持单选/多选/自定义输入，在收件箱与任务预览中一键提交并调用 `/resume` 恢复执行 |
| 用量与效率分析 (Usage & Analytics) | 时间范围过滤、Token 统计、估算成本、按 Agent/小队/Runtime 归因 | **已补齐** | 新增 `/api/diagnosis/analytics`（支持 JSON 与 CSV 导出）及主题自适应 SVG 趋势图 |
| 可见性与权限隔离 (Visibility) | Agent / 小队按私有、指定用户、工作区公开控制 | **已补齐** | 支持 `workspace` / `restricted` / `private`；配置列表自动过滤，任务派发与 Autopilot 触发强校验 `403` |
| 原生 MCP Server (`POST /api/mcp`) | 让 Claude Code / Codex / Cursor 等客户端直连平台工具与资源 | **已补齐（第 2 轮）** | Streamable HTTP JSON-RPC 2.0 端点（14 个工具 + 3 类可见性过滤资源）+ `agent-cli mcp` Stdio 桥接 + Web **🔌 MCP 接入**中心 |
| Agent 间调用治理 (A2A Policy) | 独立 A2A 调用策略与调用方白名单、防自调用死循环 | **已补齐（第 2 轮）** | `DiagnosisAgent.a2a_policy`（`any_agent`/`squad_leaders`/`specific_agents`/`disabled`）+ `allowed_caller_agents`；互证与小队分派强校验并返回 `invocation_not_allowed` |
| 托管 MCP Config 跨执行器注入 | 按 Agent 下发 `mcp_servers` 至 Claude/Codex/OpenCode/Command | **已补齐（第 2 轮）** | 自动物化工作区 `.mcp.json`，为 Claude 注入 `--mcp-config`、Codex 注入 `-c mcp_servers.*`、OpenCode 注入 `OPENCODE_CONFIG_CONTENT`、Command 暴露 `{mcp_config_file}` 与 `TASK_MCP_CONFIG_FILE` |
| 统一任务检索、Runs 与 CLI | `issue search`（紧凑投影）、`runs`、`run-messages`、生命周期操作 | **已补齐（第 2 轮）** | 新增 `/api/diagnosis/tasks/search`（支持 `compact`/`fields` 投影）、`/runs`、`/run-messages` 及 `agent-cli issue` 8 个子命令 |
| 离线 Mermaid 图表与灯箱 | 聊天/报告内联流程图与时序图渲染、全屏缩放查看、Markdown 缓存 | **已补齐（第 2 轮）** | 零外部依赖 SVG 渲染器（`flowchart`/`graph`/`sequenceDiagram`）、`#modal-mermaid-lightbox` 缩放灯箱及 128 项 LRU 渲染缓存 |

## 主要接口概览

- **MCP Server**
  - `GET /api/mcp`（元信息发现）
  - `POST /api/mcp`（Streamable HTTP JSON-RPC 2.0：`initialize`、`ping`、`tools/list`、`tools/call`、`resources/list`、`resources/read`）
- **Tasks Search & Run Diagnostics**
  - `GET /api/diagnosis/tasks/search?q=...&status=...&kind=all|squad|solo|diagnosis&compact=true&fields=id,status,waiting_human&limit=50&offset=0`
  - `GET /api/diagnosis/tasks/{job_id}/runs`
  - `GET /api/diagnosis/tasks/{job_id}/run-messages?issue_id=...&run_id=...&limit=50`

- **Autopilots**
  - `GET/POST /api/diagnosis/autopilots`
  - `GET/PUT/DELETE /api/diagnosis/autopilots/{id}`
  - `POST /api/diagnosis/autopilots/{id}/trigger`
  - `POST /api/diagnosis/autopilots/{id}/toggle`
  - `POST /api/diagnosis/autopilots/{id}/rotate-secret`
  - `GET /api/diagnosis/autopilots/{id}/runs`
  - `POST /api/diagnosis/autopilot-webhooks/{id}`（校验 `X-Autopilot-Secret`、`Authorization: Bearer` 或 `X-Hub-Signature-256`）
- **Inbox**
  - `GET /api/diagnosis/inbox?status=all|unread|attention|archived&limit=100`
  - `GET /api/diagnosis/inbox/summary`
  - `POST /api/diagnosis/inbox/mark-all-read`
  - `PUT /api/diagnosis/inbox/preferences`
  - `POST /api/diagnosis/inbox/{id}/read`
  - `POST /api/diagnosis/inbox/{id}/archive`
  - `DELETE /api/diagnosis/inbox/{id}`
- **Usage & Analytics**
  - `GET /api/diagnosis/analytics?range=1d|7d|30d|90d|365d&scope=all|squad|solo|diagnosis&trigger=all|manual|autopilot&format=json|csv`

## 边界说明

- 估算成本默认采用输入 `$3.0/1M`、输出 `$15.0/1M` tokens 的参考单价，响应中明确标注 `cost_basis: "estimated"`，不代表云厂商实际账单。
- 自动化巡检调度器与现有多 Agent 调度器一致，仅在 `standalone` Manager 模式下启用。
- Webhook 密钥仅在创建启用或执行 `rotate-secret` 时返回明文一次，后续 `GET` 响应均脱敏隐藏。
