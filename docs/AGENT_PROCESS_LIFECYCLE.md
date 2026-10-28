# Agent CLI 进程生命周期

客户端通过统一的监督路径启动执行器（包括能力探测、诊断、模型代理、
本地测试和原生会话清理命令）。每次调用使用独立的监督进程，继承该次
调用已经过滤的环境、工作目录和标准输入输出；不调用真实智能体作为监督器。

## 正常停机

收到取消信号后，客户端停止领取任务并等待已领取任务结束，包括执行器
退出、工作目录清理和清理结果上报，然后才关闭本地控制服务。
因此停止命令可能等待清理请求超时；不能把控制接口消失当作提前完成清理的捷径。

## 异常退出与后台子进程

- Linux：客户端独占存活管道的写端。客户端崩溃或被 SIGKILL 后，独立监督
  进程收到 EOF，终止执行器进程组。监督进程同时启用 child subreaper，
  接管并回收 double-fork、setsid 等脱离原进程组的后代。
- Windows：客户端持有启用 KILL_ON_JOB_CLOSE 的 Job Object。监督进程
  必须先加入 Job，关闭自己继承的句柄，再启动执行器；执行器及后代自动
  归属该 Job。客户端退出或取消任务会关闭最后的句柄并回收整个 Job。
  Job 创建、配置或加入失败时停止执行，不降级为无保护启动。
- 执行器正常返回时也会回收后代，后台任务不能跨越该次调用的生命周期。
- 其他 Unix 平台仅保留进程组回收，尚未验证脱离进程组的后代清理。

此机制不依赖客户端退出时仍能执行 defer，也不在重启后根据旧 PID 猜测
进程归属。升级前已经残留的进程不会被自动识别或终止。
Linux 监督进程本身被外部单独强杀、内核无法终止的进程，以及由独立系统服务
代为创建的进程不属于这套用户态监督机制能够保证回收的范围。

## 清理失败

如果进程停止返回错误，保留任务目录并上报 cleanup_failed。持久化队列中的
process_stop_error 不会因目录重试而被覆盖为 cleaned；需核实进程状态后处理。
普通的目录删除和上报失败仍按原有队列重试。

## 回归验证

- `go test ./...`
- `GORACE=atexit_sleep_ms=0 go test -race ./internal/diagnosisclient ./internal/agentcli ./cmd/agent-cli`
  （保留 race 检测，仅取消每个测试辅助进程退出时默认的 1 秒等待，避免
  两层测试进程超出 2 秒版本探测时限。）
- Linux 和 Windows 原生运行 `TestExecutorLifecycle`：取消、超时、正常返回、
  客户端强杀/直接退出、脱离进程组的后台后代，以及继承输出句柄的情况。
- `TestClientRunWaitsForExecutors` 用可控阻塞验证客户端不会早于任务清理返回。
- `TestCleanupPreservesProcessStopFailure` 验证失败持久化和重试状态不误报。

测试只启动测试程序自己的辅助进程，不访问真实智能体、模型或集群。
GitHub Actions 的 `agent-lifecycle.yml` 在相关代码变更时运行 Linux/Windows
原生生命周期回归，并在 Linux 运行 race 检查。
