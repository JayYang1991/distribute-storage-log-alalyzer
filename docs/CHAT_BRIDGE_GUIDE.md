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
     {"type":"context_event","group_id":"grp-1","message_id":"m-099","sender_id":"lisi","sender_name":"李四","text":"node-03 osd.12 延迟飙升到 800ms","timestamp":"2026-12-26T10:00:00Z","file_refs":[{"ref_id":"f-1","im_file_key":"imk-1","name":"node03.tar.gz","size":268435456,"kind":"archive"}]}
     ```
   - 入站触发消息（支持 `quoted_message`、`file_refs` 按需拉取，以及向后兼容的 `attachments`）：
     ```json
     {"type":"inbound","group_id":"grp-1","thread_id":"","message_id":"m-100","reply_to_message_id":"m-099","sender_id":"zhangsan","sender_name":"张三","text":"@bot 上传一下","mentioned":true,"file_refs":[]}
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
            # TODO: 按内部 IM 字段提取并上报
            emit({
                "type": "inbound",
                "group_id": ev["room_id"],
                "message_id": ev["msg_id"],
                "reply_to_message_id": ev.get("reply_id", ""),
                "sender_id": ev["from_user"],
                "text": ev["content"],
                "mentioned": True,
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
