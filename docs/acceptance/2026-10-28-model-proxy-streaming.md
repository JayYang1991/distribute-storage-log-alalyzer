# 模型代理增量回传验收

日期：2026-10-28。实施起点 4b5bbdf；期间保留了用户并行提交的工作流规范与文档清理变更（1e32189、b29d897）。本批只修改模型代理、增量协议、相关配置说明和回归用例。

## 行为与边界

- 新 API 执行器上报 api_stream=true；Manager 在有流式消费者且执行器能力匹配时协商 ModelRequest.stream=true。本机 API 模型与目标 API 转发均可增量返回，旧客户端与原生命令执行器保持整段返回。
- API 执行器将 SSE 文本片段交给有界 relay；首批立即发送，后续短片段以约 25ms/4KiB 批次提交，经 model-chunk、Manager、AI StreamCallback 到原调用方。上游 SSE chunk 不保证恰好对应一个 tokenizer token。网络延迟及背压不计入 25ms 合并周期保证。
- 增量有 request_id/sequence，最近一批同内容重试幂等，冲突、乱序、其他运行环境、未协商流式和结束后追加拒绝。单批 <=16KiB、整体 <=512KiB，有界队列及 UTF-8 边界保护。
- 最终消息单独提交 final_sequence 和 usage。成功必须与已收片段一致；失败允许最后 ACK 不明确时结束为错误。重复终态在请求仍存在且内容相同时幂等，过期请求不复活。
- 首字回调在第一个实际片段触发一次；成功结束不重复发送整段回答。断流保留部分输出及已知用量，不标记 completed。下游取消/超时释放 Manager 槽位，客户端状态轮询停止上游生成。
- 流式批次不逐条持久化运行环境心跳；最多每 5 秒刷新，避免每批 bbolt 写入。认证、审批、共享并发限制继续生效。

## 自动化证据

- 端到端使用真实 Manager 任务通道与 Client.Run、可控 SSE 服务。上游首片段发送后等待测试 gate；消费者在 gate 放行之前已收到首片段，证明不是等最终完成再回传。
- 正常中文流返回准确拼接文本和真实 usage；上游直接断流返回 partial/error。
- 下游回调停止后 Manager 返回该错误且槽位归零，客户端在状态检测周期内取消真实上游 HTTP 请求。
- 回归覆盖重复/冲突/跳号片段、重复终态、终态内容/序号不符、ACK 不明确后的失败终态、输出预算、非法运行环境及未协商协议。
- Relay 测试模拟首次上传失败，验证重试保留相同序号/内容；后续小片段无需新 token 或 Finish 即定时发送；大段中文分批不破坏 UTF-8。
- AI 适配层覆盖首字回调只触发一次、部分输出/用量、回调失败、deadline，以及原整段 completion 兼容路径。
- 前端沿用已有 Node 行为回归入口，验证 API 执行器展示“流式”/“整段回传”能力。

## 通过的检查

- bash tools/build_agent_cli.sh（Linux/Windows amd64/arm64 四平台产物重新构建）。
- go test ./...（最终源代码门禁全部通过，包括已有 Windows ZIP 守卫；不再沿用此前发布包失败结论）。
- (cd tools/logkb && go test ./...)。
- node tools/js_linter/check_js.js --strict；node tools/js_tests/test_ai_config_inheritance.js。
- go test -race ./internal/ai ./internal/diagnosisclient ./internal/manager -run 'TestExecutionProxy|TestExecutionModel|TestModelStream|TestModelChunkRelay|TestAPIForward|TestModelProxy' -count=1。
- 心跳节流补充后：go test -race ./internal/manager -run 'TestModelChunkHeartbeat|TestExecutionModelIncremental|TestModelStream|TestExecutionModelStreamConsumer' -count=1。
- go vet ./internal/ai ./internal/model ./internal/manager。
- go build -o /tmp/dist-log-analyzer-token-stream ./cmd/analyzer；go build -o /tmp/agent-cli-token-stream ./cmd/agent-cli；git diff --check。

未运行真实模型、真实集群和浏览器视觉验收；未对真实部署自动更新或重启。需要更新 Manager 与 agent-cli、重新注册以宣告流式能力。原生命令执行器暂不逐 token 解码。现有代理仍限 standalone Manager，重启不恢复在途请求。
