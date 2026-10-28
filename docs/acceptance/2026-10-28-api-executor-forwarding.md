# API 执行器代理转发验收

日期：2026-10-28；基准提交：24d991e。

## 用户确认与设计

用户确认采用“保留目标 API 地址、模型名和密钥，另选本地 API 执行器作为网络转发节点”的方案。原 execution_client 模式继续调用客户端本机模型或原生命令；新增 api_proxy 模式保留目标提供商，并通过同一代理任务/并发/取消协议交给指定客户端发起模型请求。

实现范围：AIConfig 与 AIModelProfile 保存 api_proxy、runtime_id、executor_id 及目标配置；ExecutionModelRequest 的可选 target 只传输必要模型 API 配置。仅带 api_forward 能力的 API 执行器可接收 target，原生命令执行器拒绝这类请求。客户端支持 kind=api、forward_only=true 的纯转发执行器，无需本机模型地址。新客户端需重新注册以更新能力。

目标地址从客户端网络解析，Manager 不直连探测目标。配置测试也走代理。转发不跟随 HTTP 重定向，目标错误正文不原样回传；目标密钥不交给原生命令，不覆盖执行器本机模型设置。配置 GET 延续密钥掩码，运行环境切换隔离推理和模型元数据缓存。

## 通过

- go test ./... 除下面既有发布包失败外，其余包全部通过，包括 Manager、agent client、AI、model、web 与 worker。
- 最终模型档案与元数据隔离补充后：go test ./internal/model ./internal/ai -count=1。
- 最终客户端配置校验补充后：go test ./internal/diagnosisclient ./internal/manager -run 'TestAPIForward|TestForwardTarget|TestExecutionModel|TestModelProxy' -count=1。
- go test -race ./internal/ai ./internal/model ./internal/diagnosisclient -run 'TestAPIForward|TestForwardTarget|TestExecutionProxy|TestModelProxy' -count=1。
- go test -race ./internal/manager -run 'TestAPIForward|TestExecutionModel' -count=1。
- go vet ./internal/ai ./internal/model ./internal/manager。
- go build -o /tmp/dist-log-analyzer-api-forward ./cmd/analyzer；go build -o /tmp/agent-cli-api-forward ./cmd/agent-cli。
- node tools/js_tests/test_ai_config_inheritance.js；node tools/js_linter/check_js.js --strict；git diff --check。

端到端 fixture 使用真实 Manager 客户端任务领取链路及 agent-cli Client.Run，客户端没有本机模型，仅有 forward_only 执行器。验证目标 URL、Bearer 密钥、模型、system/user 提示词、温度、回答和真实 token 用量。其他回归覆盖旧客户端与命令执行器拒绝、无目标的仅转发执行器能力、URL 校验、重定向不跟随、错误正文不泄密、档案切换、缓存隔离，以及前端测试/保存请求保留目标和零温度。

## 已有失败与未运行

- go test ./...：cmd/agent-cli 的 TestWindowsZipPackageIntegrityGuard 失败，原因仍为本机已有 dist/agent-cli Windows ZIP 的 CRLF、多行批处理和卸载文件问题；上一批已在独立基准快照复现。本批未修改这些 ZIP。
- go vet ./internal/diagnosisclient：仍有 executors_test.go 与 sessions_test.go 的既有锁复制告警；上一批已复现。本批相关包的构建、测试及针对性 race 检查通过。
- 未运行真实模型、真实集群、发布包重建或浏览器视觉验收；前端逻辑通过 Node 模拟 DOM 回归与严格 JS 检查。

## 限制

沿用现有文本代理协议：客户端消费目标 SSE，完成后回传整段响应，不是逐 token 跨客户端透传；首字时间反映完整响应返回时间。Manager 不从远端执行器拉取模型元数据，目标上下文上限建议显式填写。代理仍限 standalone Manager，重启不恢复在途任务。此实现不是通用 HTTP/CONNECT 代理；支持应用现有的模型文本推理请求。

## 远端并发提交整合

首次推送因远端 main 已有 cad37c3（小队调度 UI 调整）而被拒绝。审查该提交的 index.html 与 multi_agent.js 实际差异后，使用普通 merge 保留双方提交，无强推或历史改写。合并后重新通过严格 JS 检查、模型配置前端回归、test_multi_agent_admin.js、test_squad_archive.js、go test ./internal/web、Manager 构建及差异检查。
