# 外部智能体全量配置备份与导入指南（v2）

本文档可直接作为外部 AI Agent（Claude Code、Codex、OpenCode、LangGraph、Dify 或自研运维编排器）的操作手册，用于安全地执行本平台**全量用户定义配置（v2）**的导出、预检与恢复。

> **重要版本约束**：当前仅支持 `version: 2` 且 `backup_type: "full_system_config"` 的备份包，**不兼容旧版 v1**。导入旧版或格式不符的包会直接返回 HTTP `400` / `unsupported_backup_version`。

---

## 1. 认证与权限

- 所有接口仅允许通过请求头传凭证：`Authorization: Bearer <dlat_token_or_session_token>`
- **严禁**通过 URL query 传递 `token`、`api_token` 或 `password`。
- 加密口令推荐通过请求头 `X-Backup-Password` 或 JSON body 的 `password` 字段传递（`encrypted` 模式下长度至少 **6 位**）。

| 操作 | 所需权限 | 越权响应 |
| --- | --- | --- |
| 导出配置（REST / MCP） | `admin` 角色 **或** 持有 `user:export` 权限的 Token | `403 forbidden` |
| 预检导入（`dry_run: true`） | 仅 `admin` | `403 forbidden` |
| 正式导入（`dry_run: false`） | 仅 `admin` | `403 forbidden` |

---

## 2. 备份包覆盖范围（18 项用户定义配置）

| 分类 | JSON 字段 (`configurations.*`) | 说明与脱敏行为 |
| --- | --- | --- |
| 用户与专属 AI | `users` | `masked` 清除 `password_hash` 并掩码个人 AI `api_key` |
| 服务 API Token | `api_tokens` | `masked` 清除 `token_hash` |
| 故障匹配规则 | `rules` | 全部自定义规则 |
| 工具程序 | `tools` | 元数据 + Base64 编码可执行文件/脚本 |
| 文本清洗预处理 | `preprocess_rules` | 预处理规则 |
| 定制解压脚本 | `extract_scripts` | 解压脚本 |
| 图表聚类与量纲 | `chart_scripts` | 图表分析脚本与原生规则 |
| 软件版本识别规则 | `version_rules` | 版本检测正则/脚本规则 |
| 配置对比基线模板 | `config_profiles` | 配置差分模板 |
| 组件分类 | `categories` | 组件分类定义 |
| 误报白名单 | `noise_rules` / `noise_proposals` | 消噪规则与提案 |
| 领域术语词库 | `glossary` | AI 分析术语 |
| 自动化巡检策略 | `autopilots` | `masked` 自动掩码 `webhook_secret` |
| 小队规划模板 | `squad_templates` | 验收标准模板（按 `key` 唯一还原） |
| 全局大模型配置 | `system_ai` | `masked` 自动掩码 `api_key` |
| 诊断与小队配置 | `diagnosis_config` | Agent、小队、绑定关系等 |
| IM 聊天网关 | `chat_gateway` | `masked` 自动掩码 `secret` |

> **不包含在 JSON 备份包中的大体积资产**：业务日志归档、Skills 压缩包、LogKB 向量包、Docker 沙箱镜像。如需整库级物理快照，请使用管理员专用 `GET /api/system/backup`。

---

## 3. REST API v1 调用方式

OpenAPI 3.1.0 发现地址：`GET /api/agent/openapi.json`

### 3.1 导出全量配置：`POST /api/agent/v1/config/export`

- **请求体（脱敏检查，默认模式）**：
  ```json
  { "mode": "masked" }
  ```
- **请求体（口令加密导出，用于迁移/容灾恢复）**：
  ```json
  { "mode": "encrypted", "password": "<>=6位口令>" }
  ```
  > 也可留空 `password`，改为在请求头传递 `X-Backup-Password: <口令>`。

- **curl 示例**：
  ```bash
  # 1) 脱敏导出（安全可读，适合智能体审计/巡检/Diff）
  curl -sS -X POST "https://logs.example.com/api/agent/v1/config/export" \
    -H "Authorization: Bearer $API_TOKEN" \
    -H "Content-Type: application/json" \
    -d '{"mode":"masked"}' > config-v2-masked.json

  # 2) 加密导出（保留密码哈希、Token 哈希及各类密钥，适合灾难恢复）
  curl -sS -X POST "https://logs.example.com/api/agent/v1/config/export" \
    -H "Authorization: Bearer $API_TOKEN" \
    -H "X-Backup-Password: $BACKUP_PASSWORD" \
    -H "Content-Type: application/json" \
    -d '{"mode":"encrypted"}' > config-v2-encrypted.json
  ```

- **响应结构（`encrypted` 示例）**：
  ```json
  {
    "mode": "encrypted",
    "version": 2,
    "envelope": { "magic": "...", "salt": "...", "nonce": "...", "ciphertext": "..." },
    "summary": {
      "users": 3,
      "api_tokens": 2,
      "rules": 45,
      "version_rules": 4,
      "autopilots": 2,
      "squad_templates": 3,
      "system_ai": true,
      "diagnosis_config": true,
      "chat_gateway": true
    }
  }
  ```

### 3.2 预检与导入全量配置：`POST /api/agent/v1/config/import`

- **加密信封预检（强烈建议先执行，`dry_run: true` 不写入任何数据）**：
  ```json
  {
    "envelope": { "...导出响应中的 envelope 对象..." },
    "dry_run": true
  }
  ```
  （同时通过请求头 `X-Backup-Password: <口令>` 或 body `password` 提供解密口令。）

- **明文 v2 包导入（适用于脱敏包确认或非加密受控环境）**：
  ```json
  {
    "backup": { "version": 2, "backup_type": "full_system_config", "configurations": { "...": "..." } },
    "dry_run": false
  }
  ```

- **curl 预检 + 正式导入示例**：
  ```bash
  # 步骤 A：提取 envelope 并发起 dry_run 预检
  jq '{envelope: .envelope, dry_run: true}' config-v2-encrypted.json | \
  curl -sS -X POST "https://logs.example.com/api/agent/v1/config/import" \
    -H "Authorization: Bearer $ADMIN_TOKEN" \
    -H "X-Backup-Password: $BACKUP_PASSWORD" \
    -H "Content-Type: application/json" \
    -d @-

  # 步骤 B：核对 summary 无误后执行正式恢复
  jq '{envelope: .envelope, dry_run: false}' config-v2-encrypted.json | \
  curl -sS -X POST "https://logs.example.com/api/agent/v1/config/import" \
    -H "Authorization: Bearer $ADMIN_TOKEN" \
    -H "X-Backup-Password: $BACKUP_PASSWORD" \
    -H "Content-Type: application/json" \
    -d @-
  ```

---

## 4. MCP 工具调用方式（`/api/mcp`）

通过 Streamable HTTP 或 `agent-cli mcp` 调用以下两个内置工具：

### 4.1 `export_system_config`

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "export_system_config",
    "arguments": {
      "mode": "masked"
    }
  }
}
```

- 加密导出时传 `"mode": "encrypted", "password": "<>=6位口令>"`。
- **注意**：对 LLM 上下文巡检场景默认只使用 `masked`，避免将敏感凭证写入对话历史。

### 4.2 `import_system_config`

```json
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "tools/call",
  "params": {
    "name": "import_system_config",
    "arguments": {
      "envelope": { "...导出响应中的 envelope..." },
      "password": "<解密口令>",
      "dry_run": true
    }
  }
}
```

确认返回的 `summary` 数量符合预期后，再将 `"dry_run": false` 调用一次完成写入。

---

## 5. 推荐标准作业流程（供智能体遵循）

1. **备份/审计任务**：优先调用 `mode: "masked"` 导出并检查 `summary` 与变更差异；仅在需要迁移或容灾存档时调用 `mode: "encrypted"` 并安全保存 `envelope` JSON（不要在回复中回显口令）。
2. **恢复/迁移任务**：
   - 先校验目标端健康状态（`GET /api/agent/v1/health` 或 `get_system_health`）。
   - **必须先执行 `dry_run: true`**，核对 `version === 2` 及 `summary` 中的各项条目数。
   - 确认目标节点是 Active 主节点（Standby 节点只读保护会拦截写入并返回 `421`）。
   - 执行 `dry_run: false` 正式导入，并记录返回值中的 `summary` 与 `message`。
3. **环境变量覆盖提示**：若目标 Manager 设置了 `CHAT_GATEWAY_SECRET` 或 `CHAT_GATEWAY_PUBLIC_WEB_URL` 环境变量，环境变量优先级高于导入至数据库中的 `chat_gateway` 配置。
4. **切勿用脱敏包覆盖生产密钥**：`masked` 包里的 `api_key`、`secret`、`webhook_secret` 均为脱敏值，直接正式导入可能覆盖目标环境的真实凭证；生产级迁移务必使用 `encrypted` 模式。

---

## 6. 常见错误码

| HTTP 状态 | `code` | 原因与处理 |
| --- | --- | --- |
| `400` | `invalid_mode` | `mode` 非 `masked` 或 `encrypted` |
| `400` | `weak_password` | `encrypted` 模式下口令少于 6 位 |
| `400` | `missing_password` | 导入 `envelope` 时未提供解密口令 |
| `400` | `decrypt_failed` | 口令错误或密文损坏 |
| `400` | `missing_payload` | 请求未包含 `backup` 或 `envelope` |
| `400` | `unsupported_backup_version` | 备份包不是 `full_system_config` 或 `version != 2`（拒绝旧版 v1） |
| `401` | `unauthorized` | 缺少或无效的 Bearer Token |
| `403` | `forbidden` | 导出缺少 `user:export`/管理员权限；导入缺少 `admin` 权限 |
| `421` | `standby` | 目标节点为 HA 备机只读状态，请切换至 Active 主节点执行导入 |
