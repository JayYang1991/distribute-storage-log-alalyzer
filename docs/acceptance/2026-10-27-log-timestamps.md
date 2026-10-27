# 日志及控制台时间补齐（2026-10-27）

## 时间约定

- Go 人工可读日志使用 `[2026-10-27T14:30:00.123+08:00]` 格式，包含日期、毫秒和本机时区；UTC 时区使用 `Z`。
- 浏览器和 Node 控制台使用 ISO 8601 UTC 时间；Shell 使用 UTC 秒级时间，Python 使用 UTC 毫秒级时间。
- Windows 批处理使用运行机器的日期和时间；PowerShell 签名脚本使用带时区的 `Get-Date -Format o`。
- 多 Agent 保存的执行控制台使用 Manager 收到该分块时的时间，不替代原始业务日志的事件时间。分块续写同一行时沿用首块的时间，下一行重新添加时间。

## 覆盖入口

1. Manager、Worker 的启动横幅、帮助与版本信息、参数错误，标准库日志的多行输出。
2. Agent CLI 的人工提示、任务状态、执行器测试实况、参数帮助和异常，以及后台 daemon 日志文件。
3. SSH 部署控制台的流式响应、控制台镜像和持久化安装日志；部署结束提示。
4. 解压流水线及阶段分隔、多 Agent 运行控制台（包括超过保留上限时的截断标记）。
5. 应用模块加载前安装浏览器控制台适配器，覆盖 log/info/warn/error/debug/trace/assert；保留对象引用、格式占位符和原生 console 接收者，不重复安装。
6. 安装、卸载、服务控制、升级、回滚、备份、恢复、构建、打包、发布辅助、Git hook 以及 Windows/Linux 客户端启动脚本的项目自有提示。
7. Go/Python 规则转换、离线评测、火焰图工具、独立 LogKB 的人工输出，以及 JS 检查和验收脚本的日志。

## 数据与兼容性

只在日志/人工输出入口装饰时间，以下输出保留既有格式：

- CLI JSON、模型协议、结构化评测结果、Prometheus 指标、SSE 传输协议及浏览器基准发现标记。
- SSH 磁盘探测等采集结果、原始业务日志、自定义脚本 stdout/stderr 原文；脚本执行记录已有起止时间。
- PID、VERSION、校验和、配置和其他生成文件，以及 Shell 命令替换中的中间值。
- 外部程序和测试框架自有的输出格式不在其源代码中改写；作为平台部署日志或执行日志接收时，由日志入口附接收时间。

全量回归曾发现 SSH 通用 Writer 同时用于采集数据，统一装饰会改变原始采集结果。最终只在 `DeployWorkerViaSSH` 的日志入口加时间，保留 `runRemoteCmd` 的原始并发数据契约，并通过现有输出完整性测试复核。

## 用例及检查

- `internal/console/writer_test.go`：流式分块、多行、中文、32 协程写入、短写错误、重复包装与标准库多行日志。
- `cmd/agent-cli/timestamp_test.go`：命令帮助及版本输出时间；既有 JSON/daemon/日志分析命令用例继续验证协议兼容性。
- `internal/manager/deployer_timestamp_test.go`：部署校验错误和流式日志；既有 SSH 并发 stdout/stderr 原样传输用例。
- `internal/worker/extract_logger_timestamp_test.go`：解压多行与阶段日志逐行带时间和级别。
- `internal/diagnosis/engine_test.go`：分块接收时间和 128 KiB 保留上限截断后的时间。
- `tools/js_tests/test_console_timestamps.js`：格式占位符、对象引用、接收者、assert 和幂等安装。
- `python3 tools/test_console_timestamps.py`：5 项安全脚本检查，覆盖 Bash 语法、多行辅助函数、安装/卸载帮助、Git hook 消息、Python 日志与帮助。该测试不会执行安装、磁盘操作或集群 E2E。

验收：`go test -count=1 ./...` 全量通过（19 个含测试的包）；定向竞态测试、SSH 数据完整性竞态复跑 3 次、独立 LogKB 全量测试、严格 JS 检查及 10 个前端/图表行为脚本、AGY 桥接测试、Shell/Python 检查通过；Windows 批处理时间命令和 PowerShell 语法在本机验证通过。未执行真实安装、升级、签名、发布或集群修改。
