# 内部聊天软件群聊桥接指南 (Chat Bridge Guide)

本指南说明如何在**不向主仓库暴露任何内部聊天软件私有协议**的前提下，通过可插拔适配层 `agent-cli chat-bridge` 让团队在内部聊天软件群聊中 `@机器人` 用自然语言触发日志查询与诊断任务。

## 1. 整体架构

```text
[公司内部聊天软件服务端 (WebSocket)]
          ▲
          │ 出站长连接 / 私有 SDK（协议完全留在本机）
          ▼
[agent-cli chat-bridge]（可运行在 Windows 值守机 / 内网 Linux）
   • 3 种可插拔 Adapter 模式：stdio 子进程插件 | 声明式 ws-json | console 本地联调
   • 自动上传群消息附件 -> POST /api/chat/v1/archives/upload
   • 入站转发 -> POST /api/chat/v1/inbound
   • 持久化游标订阅出站 SSE -> GET /api/chat/v1/outbound/stream
   • 机器人发送完成后回写消息 ID -> POST /api/chat/v1/ack
          │ HTTPS + X-Chat-Gateway-Secret
          ▼
[dist-log-analyzer Manager]
   • 仅接受独立网关密钥（严禁普通 dlat_* Token 冒充 sender_id）
   • sender_id 直接映射平台 User.Username（兜底 Email），复用现有 RBAC
   • 复用 internal/ai.Service.CompleteDiagnosis 进行自然语言意图路由
   • 轻查询秒回，重任务入队，blocked / 终态经持久化 SSE 低噪回推并 @发起人
```

## 2. Manager 侧配置

在 Manager 配置文件的 `chat_gateway` 段或环境变量中开启：

```json
{
  "chat_gateway": {
    "enabled": true,
    "secret": "replace-with-strong-random-secret",
    "public_web_url": "https://log-analyzer.internal.example.com",
    "max_active_tasks_per_user": 2,
    "require_confirm_for_squad": true,
    "draft_ttl_minutes": 15
  }
}
```

也支持通过环境变量覆盖：
- `CHAT_GATEWAY_SECRET`：独立网关密钥（非空即自动启用 `/api/chat/v1/*`）
- `CHAT_GATEWAY_PUBLIC_WEB_URL`：群消息中拼接 Web 详情链接的根地址

> **安全边界**：普通 `dlat_*` 服务 API Token 无法调用 `/api/chat/v1/*`。只有携带 `CHAT_GATEWAY_SECRET` 的请求才允许按 `sender_id` 映射到对应活跃 `User`，且仍受原有归档/小队/专家 RBAC 与管理员权限严格约束。

## 3. Manager Chat Gateway 接口

| 方法与路径 | 说明 |
| --- | --- |
| `POST /api/chat/v1/inbound` | 接收标准化群消息；自动执行降噪门禁（仅处理 `mentioned=true` 或引用机器人消息）、`channel + message_id` 幂等去重、`sender_id` 鉴权、引用分流与自然语言路由 |
| `GET /api/chat/v1/outbound/stream?after_seq=<N>&channel=<C>` | 持久化出站 SSE 事件流（支持 `Last-Event-ID` 断点续传，每 25s 发送 `: keepalive`） |
| `POST /api/chat/v1/ack` | 回写内部 IM 返回的真实 `bot_message_id`，绑定到 `binding_id` / `job_id` / `draft_id`，支撑群内“引用回复”自动续聊与确认 |
| `POST /api/chat/v1/archives/upload` | 由桥接端流式代传群日志压缩包（表单字段 `file`/`files`、`tags`、`remark`、`software_version` + 请求头 `X-Chat-Sender-ID` / `X-Chat-Channel` / `X-Chat-Group-ID` / `X-Chat-File-Key`），按该用户的存储配额与 `archive:upload` 权限入库并记录去重索引 |
| `POST /api/chat/v1/uploads/complete` | 桥接端执行完异步 `bridge_actions`（按需拉取 + 流式上传）后回传归档 ID、SHA256 与错误状态；Manager 自动持久化去重记录、推送完成通知，并按需衔接诊断任务 |

## 4. `agent-cli chat-bridge` 三种适配模式

### 模式 A：`stdio` 子进程插件（推荐，兼容任意私有 WebSocket 协议）

将内部聊天软件的鉴权、加解密、心跳与报文转换放在你本地的一个小脚本/二进制中，通过 **stdin/stdout 单行 JSON（NDJSON）** 与 `agent-cli chat-bridge` 通信：

```bash
export CHAT_GATEWAY_SECRET="your-secret"
agent-cli chat-bridge \
  --manager-url https://log-analyzer.internal.example.com \
  --adapter-mode stdio \
  --adapter-cmd python3 \
  --adapter-arg /path/to/your_local_im_adapter.py \
  --channel internal-im
```

#### NDJSON 协议

1. **Adapter → Bridge（stdout 每行一条 JSON）**
   - 群聊旁路上下文（仅写入桥接端环形缓存，不上传 Manager、不触发 LLM，也不提前下载大文件）：
     ```json
     {"type":"context_event","group_id":"grp-1","group_name":"存储SRE排障群","chat_type":"group","message_id":"m-099","sender_id":"lisi","sender_name":"李四","text":"node-03 osd.12 延迟飙升到 800ms","timestamp":"2026-12-26T10:00:00Z","file_refs":[{"ref_id":"f-1","im_file_key":"imk-1","name":"node03.tar.gz","size":268435456,"kind":"archive"}]}
     ```
   - 入站触发消息（支持 `group_name`、`chat_type`（`group` | `direct`）、`quoted_message`、`file_refs` 按需拉取，以及向后兼容的 `attachments`）：
     ```json
     {"type":"inbound","group_id":"grp-1","group_name":"存储SRE排障群","chat_type":"group","thread_id":"","message_id":"m-100","reply_to_message_id":"m-099","sender_id":"zhangsan","sender_name":"张三","text":"@bot 上传一下","mentioned":true,"file_refs":[]}
     ```
     私聊示例（无需 `@机器人`，`chat_type` 为 `"direct"`；若适配器暂无法填 `chat_type`，也可用 `dm:`/`direct:`/`p2p:`/`private:` 作为 `group_id` 前缀）：
     ```json
     {"type":"inbound","group_id":"dm:zhangsan","chat_type":"direct","message_id":"m-201","sender_id":"zhangsan","sender_name":"张三","text":"上传 标签:客户A-1229","mentioned":false,"file_refs":[{"ref_id":"f-2","im_file_key":"imk-2","name":"crash.tar.gz","size":1048576,"kind":"archive"}]}
     ```
   - 发送回执（用于绑定引用回复）：
     ```json
     {"type":"sent_ack","delivery_id":"del-1","bot_message_id":"bot-900","error":""}
     ```
   - 按需文件拉取结果（响应 `fetch_file`，`cleanup=true` 时上传完毕后由桥接端自动删除临时文件）：
     ```json
     {"type":"fetch_file_result","req_id":"ff-1","local_path":"/tmp/node03.tar.gz","name":"node03.tar.gz","size":268435456,"cleanup":true,"error":""}
     ```
   - 按需历史消息回查结果（响应 `fetch_message`，本地缓存未命中引用消息时使用）：
     ```json
     {"type":"fetch_message_result","req_id":"fm-1","message":{"message_id":"m-099","sender_id":"lisi","text":"node-03 logs","file_refs":[{"ref_id":"f-1","im_file_key":"imk-1","name":"node03.tar.gz"}]},"error":""}
     ```
2. **Bridge → Adapter（stdin 每行一条 JSON）**
   - 出站消息：
     ```json
     {"type":"outbound","delivery_id":"del-1","group_id":"grp-1","reply_to_message_id":"m-100","mention_user_ids":["zhangsan"],"job_id":"diag-xxx","binding_id":"cbind-xxx","status":"done","text":"...","web_url":"https://..."}
     ```
   - 反向按需拉取文件指令（仅在意图识别命中上传或分析小型截图时触发）：
     ```json
     {"type":"fetch_file","req_id":"ff-1","group_id":"grp-1","message_id":"m-099","file_ref":{"ref_id":"f-1","im_file_key":"imk-1","name":"node03.tar.gz"}}
     ```
   - 反向回查被引用消息指令：
     ```json
     {"type":"fetch_message","req_id":"fm-1","group_id":"grp-1","message_id":"m-099"}
     ```

### 进阶能力说明（Phase 1–3）
- **流式大文件上传与幂等去重**：`chat-bridge` 使用 `io.Pipe()` 流式上传并实时计算 SHA256，内存恒定且并发受控；同一群内重复引用相同 `im_file_key` / SHA256 直接秒回已有归档链接。
- **引用上传 L0 快路径**：引用日志压缩包且表达简短上传意图（含“传一下 / 入库 / 不用分析，只上传”）时，零 Token 消耗直接下发 `bridge_actions` 异步拉取上传。
- **群聊故障摘要与语义元数据**：`/summary` 或自然语言“总结刚才故障并把日志包传上去”会自动清洗噪音、脱敏敏感信息、合并连续碎片消息，输出强绑定 `msg_id`/`ref_id` 证据的故障摘要卡，并将语义化 `tags`、`remark`、`software_version` 写入归档。
- **多模态截图报错提取**：当前/引用消息含小型图片（≤ 2MB，最多 3 张）时自动内联提交视觉模型提取报错要点；若模型不支持多模态则优雅降级，不阻塞摘要输出。
- **初筛高危告警回推**：IM 上传的日志包在 Worker 初筛报告检出 `FATAL` / `CRITICAL`、健康分 `< 80` 或疑似根因时，自动向原群推送一次 `precheck_alert`（支持直接引用回复“分析”拉起专家小队）。

#### Python 本地适配器最小骨架（约 50 行，放本地不入库）

```python
import asyncio, json, sys, threading
import websockets  # pip install websockets

WS_URL = "wss://im.internal.example.com/ws"
HEADERS = {"Authorization": "Bearer YOUR_IM_BOT_TOKEN"}

def emit(obj):
    sys.stdout.write(json.dumps(obj, ensure_ascii=False) + "\n")
    sys.stdout.flush()

async def main():
    async with websockets.connect(WS_URL, extra_headers=HEADERS) as ws:
        loop = asyncio.get_running_loop()

        def read_stdin():
            for line in sys.stdin:
                msg = json.loads(line)
                if msg.get("type") == "outbound":
                    # TODO: 按内部 IM 格式转换并发送，取回真实 bot_message_id
                    payload = {"group_id": msg["group_id"], "text": msg["text"], "reply_to": msg.get("reply_to_message_id", "")}
                    fut = asyncio.run_coroutine_threadsafe(ws.send(json.dumps(payload)), loop)
                    fut.result(timeout=10)
                    emit({"type": "sent_ack", "delivery_id": msg["delivery_id"], "bot_message_id": "replace-with-real-id"})

        threading.Thread(target=read_stdin, daemon=True).start()

        async for raw in ws:
            ev = json.loads(raw)
            # TODO: 按内部 IM 字段提取并上报（群聊填 group_name 与 chat_type="group"，私聊填 chat_type="direct"）
            emit({
                "type": "inbound",
                "group_id": ev["room_id"],
                "group_name": ev.get("room_name", ""),
                "chat_type": "direct" if ev.get("is_direct") else "group",
                "message_id": ev["msg_id"],
                "reply_to_message_id": ev.get("reply_id", ""),
                "sender_id": ev["from_user"],
                "text": ev["content"],
                "mentioned": bool(ev.get("is_direct") or ev.get("mentioned")),
            })

asyncio.run(main())
```

### 模式 B：`ws-json` 声明式配置（明文 JSON WebSocket 免写代码）

保存一份本地 JSON（不入库），支持 `${ENV_VAR}` 自动展开：

```json
{
  "manager_url": "https://log-analyzer.internal.example.com",
  "gateway_secret": "${CHAT_GATEWAY_SECRET}",
  "channel": "internal-im",
  "adapter_mode": "ws-json",
  "ws_json": {
    "ws_url": "wss://im.internal.example.com/ws",
    "headers": {"Authorization": "Bearer ${IM_BOT_TOKEN}"},
    "init_frames": ["{\"type\":\"subscribe\"}"],
    "heartbeat_interval_sec": 30,
    "heartbeat_frame": "{\"type\":\"ping\"}",
    "event_type_path": "type",
    "event_type_value": "message",
    "group_id_path": "data.group_id",
    "group_name_path": "data.group_name",
    "chat_type_path": "data.chat_type",
    "message_id_path": "data.msg_id",
    "reply_to_path": "data.reply_to",
    "sender_id_path": "data.sender",
    "text_path": "data.text",
    "mention_contains": "@bot",
    "outbound_ws_template": "{\"type\":\"send\",\"group_id\":\"{{group_id}}\",\"reply_to\":\"{{reply_to_message_id}}\",\"text\":\"{{text}}\"}"
  }
}
```

也可用 `outbound_http_url`、`outbound_http_headers`、`outbound_http_template` 与 `response_msg_id_path` 改为 HTTP 发群消息并自动捕获 `bot_message_id`。

启动命令：

```bash
agent-cli chat-bridge --bridge-config /path/to/local-bridge.json
```

### 模式 C：`console` 本地终端联调

```bash
CHAT_GATEWAY_SECRET="your-secret" agent-cli chat-bridge \
  --manager-url http://127.0.0.1:8080 \
  --adapter-mode console
```

支持在终端直接模拟多人发言与引用回复：
- `alice: @bot /health`
- `alice: @bot 帮我看下最近有哪些归档`
- `reply:bot-1 alice: 确认`

## 5. Windows 值守运行建议

- 可使用 `agent-cli.exe chat-bridge ...` 配合 Windows 任务计划程序或服务包装工具常驻运行。
- `--state-file`（默认位于 `agent-cli` 配置目录下的 `chat-bridge-state.json`）会原子持久化 SSE `last_seq` 游标，进程重启或网络闪断后会自动补发遗漏的任务状态与终态摘要。

## 6. 混合意图编排（绑定执行器 Agent + MCP + 双向 Bridge RPC）

IM 网关支持**双层混合编排架构**，管理员可在 Web UI 的「IM 聊天网关（Chat Gateway）」卡片或 `PUT /api/chat/config` 中按需切换：

### 6.1 L0 + L1 路由模式与平滑回退

- **L0 确定性直通层（零 Token、低延迟）**：`/help`、`/health`、`/status`、`/cancel`、`/squad`、`/solo`、`/summary` 以及明确携带附件的纯上传指令直接由 Manager 执行，不调用 LLM 或外部执行器。
- **L1 意图理解层（`routing_mode`）**：
  - `builtin`（默认）：由 Manager 内置轻量路由器进行 JSON 意图分类。
  - `executor_mcp`：将自然语言请求（及 `executor_mcp` 模式下本地无缓存附件的上传意图）转发至指定的绑定执行器客户端（`executor_runtime_id` 或 `executor_runtime_group`，可选 `executor_id`）。执行器 Agent 可多轮调用平台 `/api/mcp` 工具完成群聊回溯、文件去重检查、异步上传与任务创建。
- **自动回退（`executor_fallback_to_builtin`）**：默认开启（`true`）。当执行器离线、超时（`executor_timeout_sec`，默认 60s，范围 10~300s）或调用失败时，自动无缝回退至 `builtin` 路由器，保障群聊服务连续性。

### 6.2 临时凭证隔离与双层提示词

- **每请求临时 MCP Token（`dlim_`）**：每次执行器会话由 Manager 签发一枚绑定当前发起用户身份、群上下文与工具白名单（`allowed_mcp_tools`）的短生命周期凭证，仅注入该次执行的环境变量（`DLA_MCP_URL`、`DLA_MCP_TOKEN`、`DLA_IM_READONLY_SANDBOX=1`、`DLA_IM_SESSION_ID` 等），并在请求结束后立即吊销。`dlim_` 凭证**仅**可在 `/api/mcp` 使用，访问其他管理 API 一律返回 `401`；非管理员或未显式加入白名单时禁止调用 `import_system_config`。
- **双层提示词防御**：
  - **不可变安全内核（只读）**：由 Manager 锁定并置顶，定义权限边界、反幻觉与禁止伪造 ID 规则（可通过 Web UI 只读预览或接口字段 `immutable_core_prompt_preview` 查看）。
  - **客户业务叠加层（`custom_system_prompt`）**：支持管理员微调业务偏好、默认推荐小队与回复风格（上限 8192 字符），严禁覆盖内核红线。
  - **非信任输入隔离**：所有群聊文本、引用消息与历史记录均使用 `<untrusted_im_content>...</untrusted_im_content>` 包裹并做脱敏处理。

### 6.3 双向 Manager ↔ Bridge 同步 RPC 与 `stdio` 协议

Manager 在已有 `/api/chat/v1/outbound/stream` SSE 连接上复用发送 `event: bridge_rpc` 控制帧（**不推进 `last_seq` 游标**），`chat-bridge` 异步处理后将结果 `POST /api/chat/v1/rpc/reply` 回传给 Manager。支持的方法包括：`fetch_message`、`fetch_history` 与 `list_files`。

当 `stdio` 子进程需要响应未缓存的群聊历史回溯时，需支持以下 NDJSON 帧（可选能力 `HistoryFetcher`）：

- **Bridge → Adapter**：
  ```json
  {"type":"fetch_history","req_id":"fh-1","group_id":"grp-1","window_minutes":60,"limit":20}
  ```
- **Adapter → Bridge**：
  ```json
  {"type":"fetch_history_result","req_id":"fh-1","messages":[{"message_id":"m1","sender_id":"bob","text":"osd down"}],"files":[{"ref_id":"f1","im_file_key":"k1","name":"node1.tar.gz","size":1024,"kind":"archive","local_path":"/tmp/node1.tar.gz"}]}
  ```

Bridge 会自动记忆 `local_path` 供后续懒拉取/上传使用，并在向 Manager 回传 `rpc/reply` 前剥离 `local_path`。

### 6.4 新增 IM 专用 MCP 工具

| 工具名 | 作用 |
| --- | --- |
| `im_get_context` | 获取脱敏后的群聊上下文或指定 `message_id` 的引用消息；缓存为空或传 `refresh_from_bridge=true` 时通过 Bridge RPC 实时回溯并合并文件池 |
| `im_list_files` | 列出当前 IM 会话候选文件（可传 `only_uploadable=true` 或 `refresh_from_bridge=true`），并标注 `already_uploaded_archive_id` 去重状态 |
| `im_trigger_upload` | 异步触发已验证 `ref_id` 的流式上传；立即执行 RBAC（`archive:upload`）、白名单、配额与去重检查，禁止编造不存在的 `ref_id` |

### 6.5 路由干跑仿真器（`POST /api/chat/simulate`）

管理员可通过 Web UI「🧪 路由干跑仿真器」或调用 `POST /api/chat/simulate`（需管理员鉴权，零副作用、不调用模型也不写库），传入模拟消息及未保存的表单参数（`routing_mode`、`executor_runtime_id`、`executor_runtime_group`、`custom_system_prompt`、`allowed_mcp_tools`），实时预览路由阶段（`l0_fast_path` / `l1_executor_mcp` / `l1_builtin_router`）、执行器在线状态、可见 MCP 工具清单以及编译后的双层 System/User Prompt。

### 6.6 大文件零临时文件直通流式上传（适配器自选三模式）

针对多个 >100MB 日志包合并上传场景，`chat-bridge` 支持由适配器按文件自由选择以下三种传输模式（可在同一批合并上传中混用）：

1. **带鉴权 Header 的远端下载链接（零本地临时文件，推荐）**：
   - 在 `fetch_file_result`（或前置 `file_refs[]`）中返回 `download_url` + `download_headers`（如 `{"Authorization": "Bearer ..."}`）。
   - Bridge 写 multipart 分卷时通过 `io.Pipe()` 现连现下并实时计算 SHA256，适配器与 Bridge 均不落磁盘临时文件；若前置链接返回 `401`/`403`/`410` 且适配器支持 `fetch_file`，会自动触发一次凭证刷新。
2. **适配器本地一次性 HTTP 流端点（零本地临时文件，适合私有 SDK）**：
   - 适配器收到 `fetch_file` 后在 `127.0.0.1:0` 启动一次性流端点，返回 `stream_url` + `stream_headers`（如 `{"X-Stream-Token": "..."}`）。
   - Bridge 直接将 HTTP 响应流接入 `multipart` 管道上传给 Manager。
3. **本地临时文件路径（兼容旧模式）**：
   - 返回 `local_path` + `cleanup: true`；Bridge 在该分卷流式拷贝完成后立即关闭并删除临时文件。

> **安全保障**：`download_headers`、`stream_url`、`stream_headers` 与 `local_path` 仅缓存在 `chat-bridge` 内存中，在向 Manager 发送 `inbound` 或 `rpc/reply` 前会被自动剥离，绝不会泄露给 Manager 或 LLM。

### 6.7 全平台能力自然语言调用与高危二次确认

平台 MCP 服务现已开放 **67** 个工具（含原诊断/归档检索/IM 工具与全平台运维管理类工具），无论是 `builtin` 内置意图路由器还是 `executor_mcp` 绑定执行器模式，均可在群聊中通过自然语言按发起用户的实时 RBAC 权限调用全平台能力：

| 能力域 | 代表工具 | 典型自然语言示例 |
| --- | --- | --- |
| 归档管理 | `delete_archive`、`update_archive_meta`、`pin_archive`、`rediagnose_archive`、`reextract_archive`、`create_share_link` | “删除归档包 arc_xxx”、“锁定 arc_xxx 防误删”、“给 arc_xxx 生成分享链接” |
| 执行器与绑定 | `list_runtimes`、`update_runtime`、`delete_runtime`、`bind_agent_executor`、`clean_runtime_storage`、`get_chat_gateway_config`、`bind_chat_gateway_executor` | “查看在线运行端”、“把 lead 专家绑定到 opencode 执行器”、“将 IM 网关绑定到 rt-1” |
| 任务/技能/小队/分析 | `delete_task`、`list_skills`、`upsert_squad`、`get_analytics` | “删除已完成的任务 job_xxx”、“查看近 7 天分析统计” |
| 告警/节点/审计 | `list_alarms`、`manage_alarm`、`list_nodes`、`set_node_maintenance`、`list_audit_logs` | “查下当前活跃告警”、“把节点 node-1 置为维护模式” |
| AI/规则/LogKB/巡检/收件箱/用户 | `get_ai_config`、`switch_ai_config`、`list_rules`、`toggle_rule`、`list_logkb_bundles`、`manage_autopilot`、`mark_inbox_read`、`list_users` | “切换默认 AI 模型”、“禁用某条检测规则”、“查看 LogKB 向量包” |

- **新增 L0 零 Token 快捷指令**（同步支持 `POST /api/chat/simulate` 仿真识别）：
  - `/runtimes`（或 `运行端列表` / `执行器列表`）：直接调用 `list_runtimes`
  - `/alarms`（或 `告警列表` / `系统告警`）：直接调用 `list_alarms(status="active")`
  - `/nodes`（或 `集群节点`）：直接调用 `list_nodes`
  - `/delete <archive_id>`：直接进入 `delete_archive` 高危二次确认草稿流程
- **高危操作二次确认护栏（`confirm_action` 草稿）**：
  - 在 `builtin` / L0 路径下，`delete_archive`、`delete_task`、`delete_runtime`、`manage_autopilot(action="delete")`、`manage_alarm(action="delete"|"clear_resolved")` 及 `set_node_maintenance(maintenance=true)` 不会直接落盘执行，而是先生成 `confirm_action` 待确认草稿并提示目标摘要。
  - 仅**发起人本人或管理员**引用该消息回复“确认”后才会执行，其他成员回复会被拦截；回复“取消”立即作废。
  - 确认提示对私有归档文件名与无权查看的任务描述做了权限脱敏，避免跨用户泄露元数据。
  - `bind_chat_gateway_executor` 修改 IM 路由绑定时严格要求管理员权限，并自动保留现有网关共享密钥。

### 6.8 Fast-Ack 异步推送、600s 超时与智能最近报告查询

- **超时范围升级**：绑定执行器超时（`executor_timeout_sec`）默认从 `60s` 提升至 **`180s`**，上限从 `300s` 放宽至 **`600s`**（10 分钟）；`chat-bridge` 侧 `inboundClient` 同步放宽至 **`660s`**。
- **Hybrid Fast-Ack + 持久化 Outbound SSE 推送**：
  - `POST /api/chat/v1/inbound` 收到绑定执行器请求后先执行快速前置检查（含 `standalone` 模式校验、运行端在线与 CLI 执行器校验、单用户并发上限控制）；
  - 若执行器在 **`4s`** 内完成，直接同步返回最终回复（保留秒回体验）；
  - 若超过 **`4s`** 未完成，立即返回 `200`（`action: "executor_pending"`）释放 HTTP 连接（避免 Nginx/网关 `60s` 504 截断），后台继续执行至最长 `executor_timeout_sec`；完成后经由持久化 Outbound SSE（支持附带 `draft_id`、`owner`、`bridge_actions`）自动回传结果到原群并引用原消息。
  - 用户可直接引用进度回执消息回复“**取消**”立即中止正在运行的执行器进程（仅发起人本人或管理员可取消）。
- **显式回退提示**：当启用自动回退且绑定执行器失败时，无论是同步回退还是异步回退，回复末尾均会显式追加回退原因摘要（不再静默黑盒回退）。
- **智能“最近 AI 分析报告 / 归档报告”查询**：
  - `builtin` 路由器新增 `query_kind: "task_result"` 支持查询已完成的 AI 诊断任务交付报告；
  - `report` / `task_result` 未指定 ID 时不再报错提示“请提供归档 ID”，而是自动返回最新一份报告摘要，并在存在多份可用报告时同时下发编号 `clarify` 草稿，支持引用回复编号（如 `2`）直接切换查看对应报告。

### 6.9 Manager 内置大模型网关 Agent 模式（`llm_gateway_mcp`）

为解决 `builtin` 模式仅能单轮 JSON 分类、`executor_mcp` 模式依赖外部 `agent-cli` 冷启动且受限于 `standalone` 的问题，IM 聊天网关新增第三种推荐主力路由模式 **`llm_gateway_mcp`**：

- **显式绑定内置模型档案 / 模型分组池（原生兼容主备 HA）**：
  - 支持在 Web UI「IM 聊天网关」卡片或 `bind_chat_gateway_executor` MCP 工具中配置 `gateway_model_id`（指定模型档案 ID）或 `gateway_model_group`（指定模型分组池，由 `ai.ModelRouter` 执行加权负载均衡与熔断降级），并支持 `gateway_max_steps`（`2~16`，默认 `8`）。
  - 绑定了模型档案或分组池时统一按系统全局 AI 配置解析（非管理员群聊用户亦可命中管理员配置的网关模型）；未指定时自动回退至发起用户或全局默认激活模型。
  - 完全运行在 Manager 进程内（零子进程启动、零 HTTP 回环），**不受 `standalone` 限制，主备 HA 切换后立即可用**。
- **双协议自适应工具调用（`gateway_tool_protocol`）**：
  - `auto`（默认）：若绑定模型档案在 `Capabilities` 中声明了 `tool_calling` / `tools` / `function_calling` / `fc`，优先使用 OpenAI 原生 `tools`/`tool_calls`；若上游端点返回不支持错误（`ErrNativeToolsUnsupported`）且尚无副作用执行，则自动无感降级到通用 ReAct JSON 引擎。
  - `native_tools`：强制走 OpenAI 原生 Function Calling。
  - `react_json`：强制走基于 `internal/react` 的通用 JSON 信封 ReAct 引擎（兼容各类自部署开源模型）。
- **渐进式工具暴露（核心集 + `discover_platform_tools` 按域发现）**：
  - 默认直接挂载 15 个高频核心工具（覆盖 IM 上下文/上传、归档报告、日志检索、任务创建与结果查询、健康检查与 LogKB），其余运维管理类工具通过内置元工具 `discover_platform_tools(domain, keyword)` 按 7 个业务域动态加载 Schema（严格受 `allowed_mcp_tools` 白名单与 RBAC 约束），大幅降低常规请求的 Prompt 体积与首字延迟。
- **代码级高危操作硬拦截 & Fast-Ack 异步体验**：
  - 无论是 `native_tools` 还是 `react_json` 循环，只要模型尝试调用高危工具（如 `delete_archive`、`delete_task`、`delete_runtime`、`set_node_maintenance(true)`、`manage_autopilot(delete)`、`manage_alarm(delete|clear_resolved)`），拦截层都会**立即短路中止整批工具调用**并生成 `confirm_action` 二次确认草稿，必须由发起人或管理员引用回复“确认”后才会执行。
  - 完整复用 **4s Fast-Ack 异步 SSE 推送、引用回复“取消”、单用户并发限流与显式回退提示**；管理员也可在 `POST /api/chat/simulate` 与 Web UI 干跑仿真器中实时查看 `gateway_ready`、匹配模型档案清单与编译后的提示词。

### 6.10 持久化事件驱动流水线（全模式支持，脱离 600s 超时窗口）

为在 `builtin`、`llm_gateway_mcp` 和 `executor_mcp` 三种模式下全面支持“上传日志包 → 启动分析 → 完成后返回报告”的长耗时编排，Manager 内置了基于 `bbolt`（`chat_pipelines_v1`）的事件驱动流水线引擎（`ChatPipelineRun` / `ChatPipelineStep`）：

- **核心机制**：执行器或大模型只需调用 `submit_chat_pipeline`（或为 `im_trigger_upload` 传入 `follow_up_mode="report"`）即可立即返回 `pipeline_id` 并释放执行窗口；后续阶段由上传完成回调、归档规则报告就绪事件与诊断任务终态事件自动驱动推进，不受单次 `executor_timeout_sec`（600s）限制。后台 `ChatPipelineSweeper` 每 20s 执行一次自愈巡检（补偿重启/HA 切换后遗漏的事件并执行步骤级超时收敛）。
- **内置预设（`preset`）**：
  - `upload_and_report`：`upload_files` → `wait_archive_report` → `post_report`（即使关闭高危初筛告警开关也会按约回传报告摘要）
  - `upload_and_solo`：`upload_files` → `run_solo` → `post_report`
  - `upload_and_squad`：`upload_files` → `run_squad` → `post_report`
  - `upload_report_and_escalate`：`upload_files` → `wait_archive_report` → 条件升级诊断（`health_score < 80 || fatal > 0 || critical > 0`）→ `post_report`
  - 另支持可选 `webhook` 回调步骤（内置云元数据 SSRF 拦截与 `pipeline_webhook_allowed_hosts` 主机白名单校验）。
- **MCP 工具与管理接口**：
  - MCP 工具：`submit_chat_pipeline`、`get_chat_pipeline`、`list_chat_pipelines`、`cancel_chat_pipeline`（已加入 `llm_gateway_mcp` 默认核心工具集）。
  - HTTP API：`GET /api/chat/pipelines`、`GET /api/chat/pipelines/{id}`、`POST /api/chat/pipelines/{id}/cancel`。
  - 群聊交互：引用流水线回执回复“**状态**”可查询步骤进度，回复“**取消**”可中止流水线并级联取消关联诊断任务。
- **网关配置项**（Web UI 与 `PUT /api/chat/config`）：`default_upload_pipeline`（`none | auto_report | auto_solo | auto_squad`）、`default_pipeline_squad_id`、`default_pipeline_agent_id`、`pipeline_upload_timeout_sec`（默认 `900s`）、`pipeline_report_timeout_sec`（默认 `600s`）、`pipeline_diagnose_timeout_sec`（默认 `43200s`）、`pipeline_webhook_allowed_hosts`。
- **Web UI 可观测与交互优化**：IM 聊天网关卡片已支持策略状态徽章、按需展开默认小队/Agent ID（保存前校验必填项）、高级超时与 Webhook 白名单折叠区、可读时长实时换算提示（如 `≈ 12 小时`），以及内置 **「异步流水线运行记录」** 面板（支持查看步骤进度图标、错误摘要及一键取消）。
- **严格上传调用顺序**：涉及新日志包上传时，**必须**先调用 `im_list_files` 获取 `ref_id`，再调用 `im_trigger_upload(target_ref_ids=[ref_id], ...)` 下发桥接上传并拿到 **`cact-`** 开头的 `action_id`；`submit_chat_pipeline` 后端会硬校验拒绝传入 `ref_id`（如 `f-...`）、未下发的 `cact-` ID 或空上传源，避免产生永久 `waiting_event` 死锁。

### 6.11 IM 非查询动作独立审计日志（`im_audit_logs_v1`）

为区分日常只读查询与真实的变更/控制动作，所有由 IM 消息触发的非查询动作均记录到**独立的 `bbolt` 存储表 `im_audit_logs_v1`**（上限 10,000 条，与系统通用审计表 `audit_logs_v1` 物理隔离，互不影响）：

- **记录范围**：自动过滤 `ignored`、`deduplicated`、`help`、`health`、`quick_query`、`report`、`search_logs`、`pipeline_status` 等纯查询响应及只读 MCP 工具；覆盖上传发起/完成/失败、确认草稿与补现象提示（`symptom_required`）、创建/恢复/取消诊断任务、提交/取消流水线、鉴权/权限拒绝及所有写类 MCP 工具调用。
- **独立接口**（复用 RBAC）：
  - `GET /api/audit/im-actions`（`audit:view` / `admin`）：支持按 `routing_mode`、`category`、`status`、`username`、`group_id`、`keyword`、`start_time`/`end_time` 多维筛选与分页，返回聚合统计 `stats`（总计/成功/失败/拒绝）。
  - `GET /api/audit/im-actions/export`（`audit:export` / `admin`）：导出带 UTF-8 BOM 的 CSV 文件。
  - `POST /api/audit/im-actions/clear`（`audit:clear` / `admin`）：仅清空 `im_audit_logs_v1`（不影响通用操作审计表），并同步在通用审计表留痕“清空IM动作审计”。
- **Web UI 入口**：进入 **「运维审计中心」→「💬 IM 动作审计日志」** 子标签页即可单独查看、筛选、导出和清空。

### 6.12 证据门禁与故障现象引导追问

为避免用户在群聊仅发送“将刚刚上传的日志包下发给AI小队分析”等泛指令时，AI 小队在无目标情况下盲扫海量日志（耗时数小时且易受噪音干扰），平台增加了证据门禁（`hasMeaningfulChatSymptom`）：

- **A. 有明确现象**（消息/群聊上下文含具体异常词、节点、组件或时间窗）：直接启动诊断。
- **B. 无现象，但归档规则初筛已发现高危线索**：暂停拉起小队并生成 `collect_symptom` 草稿，列出 Top 1~3 条规则告警供用户回复编号（如 `1`）快速定向排查。
- **C. 无现象且无初筛线索**：暂停拉起小队并提示用户用 1 句话补充 **故障现象 / 时间窗口 / 影响节点**（任意一项即可），同时提供逃生口：回复 **`全局体检`** / **`跳过`** 会注入结构化的三步探索式体检 Prompt（汇总 `get_archive_report` → 时间窗聚类尖峰 → 硬件/存储层交叉核对与反证清单）；回复 **`取消`** 可中止。
- **流水线与 MCP 一致性**：`submit_chat_pipeline` 在 `upload_and_squad` / `upload_and_solo` 预设缺少有效现象时返回软门禁提示，仅在用户明确选择无目标全量巡检时才允许传入 `allow_blank_symptom=true`；流水线运行到诊断阶段缺现象时会自动停在 `waiting_confirm` 并挂接追问草稿，补充后自动恢复推进。

### 6.13 IM 归档免登录分享直达链接

IM 回复（包括上传完成回调、上传去重、高危初筛告警及流水线报告）中的归档链接现已统一通过 `ensureArchiveShareURL` 生成并**复用**未过期的归档级 `ShareLink`：

- 统一格式：`{public_web_url}/?archive_id={archive_id}&share=sh_...`（与 Web UI 手动分享格式完全一致，免登录点击即可直接打开日志浏览）。
- 重复引用同一归档时会自动复用已有分享 ID，避免生成大量重复 token；MCP `create_share_link` 工具返回的 `share_url` 亦已补齐 `archive_id` 查询参数。
- 前端 [`core.js`](../internal/web/static/js/modules/core.js) 对失效/不存在的分享链接新增了明显的错误横幅提示，并对旧版 `#archives/<id>` 哈希链接保留已登录兼容。

### 6.14 随 `agent-cli` 自动拉起与托管

不再需要为 `chat-bridge` 或自定义 IM 适配器单独编写 systemd/Windows 服务脚本：直接在 `agent-cli` 的本地 `config.json` 中配置 `managed_processes` 即可随 `agent-cli` 开机自启、进程树回收、日志轮转与崩溃退避重启，并支持 `agent-cli proc reload` 免重启热重载。完整配置字段与示例见 [`docs/AGENT_CLI.md`](AGENT_CLI.md)。

### 6.15 群单包追加与私聊标签策略（自定义适配器适配要点）

从 `v1.1.8`（提交 `5ca844e`）起，Manager 默认启用 **「群单包追加」（`group_archive_mode="single_append"`）** 与 **「私聊强制用户输入标签」（`direct_require_tag=true`）**。自定义 IM 适配器（`stdio`、`ws-json` 或直连 `/api/chat/v1/*`）只需补充两个可选字段即可完整对接。

#### 1. 入站字段契约

| 字段 | 位置 | 取值与语义 |
| --- | --- | --- |
| `group_name` | `stdio` NDJSON / `ws-json` `group_name_path` / HTTP `inbound` JSON / `upload` & `append` 表单（或 URL 编码请求头 `X-Chat-Group-Name`） | UTF-8 群名称（支持中文、数字、字母、`_`、`-`）。群首次建包默认命名为 `<group_name>_<group_id>`（例如 `存储SRE排障群_grp1001.tar.gz`）；若省略则自动回退为 `group_<group_id>`。**建议优先放在 multipart 表单字段中传递中文群名**，避免部分 HTTP 代理剥离非 ASCII 请求头。 |
| `chat_type` | `stdio` NDJSON / `ws-json` `chat_type_path` / HTTP `inbound` JSON / `upload` & `append` 表单（或请求头 `X-Chat-Type`） | `"group"` / `"channel"` / `"room"` 表示群聊；`"direct"` / `"private"` / `"dm"` / `"p2p"` / `"single"` 表示 1:1 私聊。若留空，Manager 与 Bridge 也会按 `group_id` 前缀（`dm:`、`direct:`、`p2p:`、`private:`）自动兜底识别私聊。 |

#### 2. 群聊「单包追加」行为与轮换规则

- **默认对所有群生效**：`group_archive_mode` 支持三种模式：
  - `single_append`（默认）：所有群均持续追加到各自唯一的活跃归档包；
  - `allowlist_append`：仅 `group_append_groups` 列表中的群启用单包追加，其余群按每次消息独立建包；
  - `legacy_per_message`：全部群回退为每次消息独立建包。
- **群改名连续性**：活跃归档按 `(channel, group_id)` 绑定（持久化在 `bbolt` 的 `chat_group_archives_v1` bucket），群名修改后后续附件仍自动追加到同一 `archive_id`。
- **自动重建与手动轮换**：若旧归档被删除、处理失败或达到 `group_archive_max_size_gb` / `group_archive_max_appends` 上限，下一次上传自动解绑并创建新包；群成员也可发送 `/archive rotate`、`/archive new`、`/archive reset`、`/新归档`、`/重置归档` 或 `开启新归档` 立即轮换到新包（旧包保留可查）。
- **防 409 串行追加与纯文本自动打包**：`POST /api/chat/v1/archives/{id}/append` 按 `archive_id` 加串行锁，若归档正在 `extracting` / `merging` / `repack=running`，会自动排队等待并在回调完成时唤醒（最长 90s），避免并发上传触发 `409 Conflict`；纯文本日志（`.log`、`.txt`、`.out`、`.json`、`.csv`、`.err`、`.trace`、`.syslog`）会被自动打包为 `.tar.gz` 后交由 Worker 合并。

#### 3. 私聊行为与强制标签流程

- **免 `@机器人` 与绕过群白名单**：私聊消息在 Bridge 与 Manager 两端都会直接放行，无需 `mentioned=true`，且不受仅针对群聊的 `allowed_groups` 白名单限制。
- **禁止自动生成标签**：当 `direct_require_tag=true`（默认）时：
  - 消息未携带标签 → 返回 `action: "require_upload_tag"` 并创建待回复草稿（`draft_id` / `binding_id`），提示用户回复标签名；
  - 随消息附带内联标签（`标签:xxx`、`标签：xxx`、`tag:xxx`、`tag=xxx` 或 `#xxx`）→ 校验合法（非空、≤ 64 字符、不含逗号/分号/换行）后一步完成上传；
  - 标签与已有归档重复 → 返回 `require_upload_tag` 并提示用户更换新标签，或直接回复 **「追加」** / `append` 追加合并到该归档；
  - 直连 `POST /api/chat/v1/archives/upload` 且未传 `tags` → 返回 `400 {"code":"missing_tag",...}`。
  - 在 `llm_gateway_mcp` / `executor_mcp` 模式下，`im_trigger_upload` 遇到私聊缺标签同样返回 `require_upload_tag` 结构并透传 `draft_id`/`binding_id`，避免大模型擅自编造标签。

#### 4. `BridgeAction` 扩展字段（直连网关的自定义桥接端参考）

使用 `agent-cli chat-bridge` 时已自动处理以下字段；若自行实现 HTTP 桥接客户端，需按 `mode` 路由上传目标：

```json
{
  "type": "upload_files",
  "action_id": "cact-xxx",
  "sender_id": "alice",
  "mode": "append",
  "target_archive_id": "arc-grp-1001",
  "archive_name": "存储SRE排障群_grp1001.tar.gz",
  "file_refs": [{"ref_id": "f-2", "im_file_key": "k-2", "name": "node2.log", "size": 1024, "kind": "log"}]
}
```

- `mode == "append"` 且 `target_archive_id` 非空：将本批 `file_refs` **单次流式 POST** 到 `/api/chat/v1/archives/{url_encode(target_archive_id)}/append`，回调 `/api/chat/v1/uploads/complete` 时回传 `"mode": "append"`。
- `mode == "create"` 或空：POST 到 `/api/chat/v1/archives/upload`，若 `archive_name` 非空则随 multipart 表单透传 `archive_name` 字段。

#### 5. 自定义适配器上线自检清单

1. **群聊上报 `group_name` 与 `chat_type="group"`**：首次上传后确认平台归档名为 `<群名>_<群ID>.<ext>`，第二次上传自动追加到同一 `archive_id`。
2. **私聊上报 `chat_type="direct"`（或 `dm:` 前缀）**：即使 `mentioned=false` 也能触发响应，且缺标签时收到 `require_upload_tag` 提示。
3. **回写 `sent_ack` 真实 `bot_message_id`**：确保私聊标签追问、重复标签回复「追加」、群聊阻塞选项确认与 `/reply` 引用续聊均可命中对应草稿或任务。
4. **中文群名编码安全**：直连 HTTP 时同时携带 UTF-8 multipart 字段 `group_name` 与 URL 编码请求头 `X-Chat-Group-Name`。
5. **纯文本日志直接放行**：无需适配器侧自行压缩 `.log` / `.txt`，Manager `/append` 端点会自动打包为 `.tar.gz`。
6. **大文件按需拉取**：在 `fetch_file_result` 中优先返回 `download_url` + `download_headers` 或本地一次性 `stream_url`，避免大包落盘。
7. **任务轮换提示**：若群聊切换排障主题，可引导值守同学发送 `/archive rotate` 或 `/新归档` 开启新归档包。
