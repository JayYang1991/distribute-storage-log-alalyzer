# 外部 AI Agent 集成接口指南 (External Agent Integration API)

本文档介绍如何让外部 AI Agent（如 Claude、Codex、OpenCode、LangGraph、Dify 或自研 SRE 编排器）安全、低 Token 开销地发现并调用本平台的日志分析与多 Agent 诊断能力。

## 1. 协议与端点总览

| 协议 / 能力 | 端点 | 认证要求 | 用途 |
| --- | --- | --- | --- |
| A2A Agent Card | `GET /.well-known/agent.json`、`GET /.well-known/agent-card.json` | 公开基础视图；携带 Bearer Token 时附加可见小队与专家 `skills` | A2A / Agent 自动能力发现 |
| OpenAPI 3.1.0 | `GET /api/agent/openapi.json` | 无需认证 | 生成 SDK / Function Calling 工具定义 |
| MCP Streamable HTTP | `GET/POST /api/mcp`（协议 `2025-03-26`） | 严格 Header `Authorization: Bearer <token>` | 29 个工具、动态资源模板与 3 个 SRE Prompt |
| MCP Stdio 桥接 | `agent-cli mcp --manager-url URL --api-token TOKEN` | Bearer Token（转发至 `/api/mcp`，超时 120s） | 接入仅支持 stdio 的桌面/CLI Agent |
| REST Agent Gateway v1 | `/api/agent/v1/*` | 严格 Header `Authorization: Bearer <token>` | 稳定 JSON 契约、幂等创建、长轮询与 SSE 事件 |

## 2. 认证与 RBAC 权限

- 所有受保护接口使用 `Authorization: Bearer <token>`（支持管理员创建的 `dlat_*` 服务 API Token 或登录会话 Token）。
- **严禁**在 URL Query 中传递 `token` 或 `api_token`（返回 HTTP `400` / `401`）。
- `guest` 访客或禁用用户禁止调用外部 Agent 接口（返回 HTTP `403`）。
- 服务 Token 按细粒度权限放行：
  - `archive:view`：列举/查看归档、文件列表与诊断报告
  - `search:query`：执行日志检索
  - `diff:view`：执行基准差分对比
  - `user:export`：导出系统全量配置备份（导入仅限 `admin`）
  - 专家与小队可见性、A2A 调用策略同样严格生效。

## 3. REST API v1 路径清单

- **能力与健康**
  - `GET /api/agent/v1/capabilities`：协议端点、平台健康摘要及当前凭证可见的 `agents` / `squads` / `skills`
  - `GET /api/agent/v1/health`：版本、HA 角色、在线节点、诊断运行时与活跃任务数
- **全量配置备份与恢复（v2）**
  - `POST /api/agent/v1/config/export`（`masked` / `encrypted`，口令通过 Body 或 `X-Backup-Password` 传递，详见 [AGENT_CONFIG_BACKUP_GUIDE.md](./AGENT_CONFIG_BACKUP_GUIDE.md)）
  - `POST /api/agent/v1/config/import`（仅 `admin`，支持 `dry_run: true` 预检，严格校验 `version: 2`）
- **日志原子工具（直接调用，无需创建异步任务）**
  - `GET /api/agent/v1/archives?tag=&keyword=&status=&limit=&offset=`
  - `POST /api/agent/v1/archives/upload`（`multipart/form-data`，字段 `file`/`files`；未传 `tags` 时自动生成唯一标签）
  - `GET /api/agent/v1/archives/{id}`
  - `GET /api/agent/v1/archives/{id}/files?pattern=&limit=`
  - `GET /api/agent/v1/archives/{id}/report?severity=&limit=`
  - `POST /api/agent/v1/archives/{id}/search`
  - `POST /api/agent/v1/archives/{id}/read-lines`（自动代理远端 Worker 存储，拒绝路径穿越与 `.lidx`/`.bidx` 内部索引文件）
  - `POST /api/agent/v1/archives/{id}/read-by-time`
  - `POST /api/agent/v1/archives/diff`
  - `POST /api/agent/v1/logkb/search`
- **异步任务全生命周期**
  - `GET /api/agent/v1/tasks?q=&status=&kind=&squad_id=&agent_id=&archive_id=&compact=true&limit=&offset=`
  - `POST /api/agent/v1/tasks`（支持 `Idempotency-Key` 请求头或 `idempotency_key` 字段，重复提交返回 HTTP `200` 与 `idempotent_replay: true`）
  - `GET /api/agent/v1/tasks/{id}?compact=true|false`（响应自动脱敏 `callback_secret`）
  - `GET /api/agent/v1/tasks/{id}/result?max_report_chars=16000`（面向 LLM 上下文窗口裁剪的结构化交付物）
  - `POST /api/agent/v1/tasks/{id}/wait`（服务端长轮询 `1..55s`，任务进入 `done`/`failed`/`cancelled`/`blocked` 立即返回）
  - `POST /api/agent/v1/tasks/{id}/turns`（`solo` 追加对话轮次；`squad` 发送评论或携带 `resume: true` / `answers` 回答阻塞问题恢复任务）
  - `POST /api/agent/v1/tasks/{id}/answer`（提交结构化 `answers` 或 `guidance` 恢复 `blocked` 任务）
  - `POST /api/agent/v1/tasks/{id}/comments`（向任务发表评论或人工指导）
  - `POST /api/agent/v1/tasks/{id}/cancel`
  - `POST /api/agent/v1/tasks/{id}/rerun`
  - `GET /api/agent/v1/tasks/{id}/events`（SSE 实时事件流）

> 内部聊天软件群聊桥接（`/api/chat/v1/*` 与 `agent-cli chat-bridge` 可插拔适配层）请参见 [CHAT_BRIDGE_GUIDE.md](./CHAT_BRIDGE_GUIDE.md)。

## 4. MCP 工具与资源（`/api/mcp`）

### 工具列表（共 29 个）
- **任务检索与生命周期（13）**：`search_tasks`、`get_task`、`get_task_result`、`wait_for_task`、`list_task_runs`、`get_run_messages`、`create_squad_task`、`create_solo_task`、`send_solo_turn`、`post_task_comment`、`cancel_task`、`rerun_task`、`answer_blocking_question`
- **平台与日志情报（11）**：`list_agents_and_squads`、`get_system_health`、`list_archives`、`get_archive`、`list_archive_files`、`get_archive_report`、`search_logs`、`read_log_lines`、`read_log_by_time`、`compare_archives`、`search_logkb`
- **配置备份与恢复（2）**：`export_system_config`、`import_system_config`（详见 [AGENT_CONFIG_BACKUP_GUIDE.md](./AGENT_CONFIG_BACKUP_GUIDE.md)）
- **自动化与通知（3）**：`list_autopilots`、`trigger_autopilot`、`list_inbox`

### Resources 与 Resource Templates
- `analyzer://agents`、`analyzer://squads`、`analyzer://skills`、`analyzer://archives`
- 动态模板：
  - `analyzer://archives/{archive_id}/report`
  - `analyzer://tasks/{job_id}/result`

### Built-in Prompts
- `triage_archive`
- `compare_with_baseline`
- `deep_squad_diagnosis`

## 5. Webhook 回调与签名校验

创建任务时可选传入 `callback_url`（仅允许 `http://` 或 `https://`）与 `callback_secret`。当任务进入 `done`、`failed`、`blocked` 或 `cancelled` 状态时，平台将异步发送 JSON POST 请求：

- 请求头：
  - `Content-Type: application/json`
  - `X-Analyzer-Event: job.<status>`
  - `X-Analyzer-Signature: sha256=<hex>`（当配置了 `callback_secret` 时，使用 `HMAC-SHA256(callback_secret, raw_body)` 计算）
- 回调体包含：`event`、`job_id`、`kind`、`status`、`phase`、`title`、`summary`、`verdict`、`root_cause_component`、`archive_id`、`duration_ms`、`timestamp`。
