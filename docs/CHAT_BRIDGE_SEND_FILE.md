# `chat-bridge` 原生文件发送协议（`send_file`）

本文档说明 `agent-cli chat-bridge` 与外部 IM 适配器（如 `welink_adapter.py`）之间用于原生发送诊断报告文件（`.docx` / `.html` / `.md`）及关键截图的 NDJSON 协议扩展。

## 1. 兼容性与自动降级

- `send_file` 为**可选能力**：未实现该消息类型的旧版适配器仍可正常工作。
- 若适配器返回 `{"type":"send_file_result","req_id":"...","error":"unsupported"}` 或在 **10 秒**内未响应，`chat-bridge` 会缓存 `fileSendUnsupported=true`，后续仅发送报告下载链接，**不会阻塞 SSE `seq` 游标推进**。
- 下载或发送临时错误最多重试 1 次；失败后自动降级为发送下载链接文本提示，并清理本地临时文件。

## 2. 请求帧（`chat-bridge` -> 适配器 stdin）

```json
{
  "type": "send_file",
  "req_id": "sf-1",
  "delivery_id": "ev-42-file-1",
  "group_id": "grp_123",
  "thread_id": "",
  "reply_to_message_id": "msg_999",
  "media_kind": "file",
  "filename": "report_task-abc.docx",
  "local_path": "/tmp/chat-report-12345-report_task-abc.docx",
  "size_bytes": 184320,
  "caption": "📝 [task-abc] 完整诊断报告"
}
```

字段说明：
- `media_kind`：`"file"`（报告文件）或 `"image"`（关键截图）。
- `local_path`：`chat-bridge` 已从 Manager `/api/chat/v1/jobs/{job_id}/artifacts/{artifact_id}`（或 `/media/{image_id}`）下载并完成 SHA256 校验的本地临时路径；适配器在返回 `send_file_result` 后无需自行删除，由 `chat-bridge` 通过 `defer os.Remove` 清理。

## 3. 响应帧（适配器 stdout -> `chat-bridge`）

成功：

```json
{
  "type": "send_file_result",
  "req_id": "sf-1",
  "bot_message_id": "im_msg_888"
}
```

不支持（触发自动降级为下载链接）：

```json
{
  "type": "send_file_result",
  "req_id": "sf-1",
  "error": "unsupported"
}
```

失败（会重试 1 次，仍失败则降级为下载链接）：

```json
{
  "type": "send_file_result",
  "req_id": "sf-1",
  "error": "upload api returned 500"
}
```

## 4. `welink_adapter.py` 参考实现片段

```python
import json
import os
import sys

def emit(obj):
    sys.stdout.write(json.dumps(obj, ensure_ascii=False) + "\n")
    sys.stdout.flush()

def handle_send_file(msg, welink_client):
    req_id = msg.get("req_id", "")
    group_id = msg.get("group_id", "")
    local_path = msg.get("local_path", "")
    filename = msg.get("filename") or os.path.basename(local_path)
    media_kind = msg.get("media_kind", "file")
    reply_to = msg.get("reply_to_message_id", "")
    caption = msg.get("caption", "")

    if not local_path or not os.path.isfile(local_path):
        emit({"type": "send_file_result", "req_id": req_id, "error": "local file not found"})
        return

    try:
        if media_kind == "image" and hasattr(welink_client, "send_group_image"):
            bot_msg_id = welink_client.send_group_image(
                group_id=group_id,
                file_path=local_path,
                filename=filename,
                reply_to=reply_to,
            )
        elif hasattr(welink_client, "send_group_file"):
            bot_msg_id = welink_client.send_group_file(
                group_id=group_id,
                file_path=local_path,
                filename=filename,
                caption=caption,
                reply_to=reply_to,
            )
        else:
            emit({"type": "send_file_result", "req_id": req_id, "error": "unsupported"})
            return

        emit({
            "type": "send_file_result",
            "req_id": req_id,
            "bot_message_id": str(bot_msg_id or ""),
        })
    except NotImplementedError:
        emit({"type": "send_file_result", "req_id": req_id, "error": "unsupported"})
    except Exception as exc:
        emit({"type": "send_file_result", "req_id": req_id, "error": str(exc)})
```

在主循环按 `msg.get("type")` 分发处增加：

```python
elif msg_type == "send_file":
    handle_send_file(msg, welink_client)
```

## 5. `ws-json` 模式

在 `BridgeConfig.ws_json` 中可选配置 `send_file_frame` 模板；未配置时自动返回 `ErrFileSendUnsupported` 并降级为下载链接。
