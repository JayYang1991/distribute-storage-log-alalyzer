# AI 多用户并发审计与回归验证（2026-10-27）

## 范围

检查归档包 Copilot、单文件 AI 对话与分析报告、共享模型配置、执行客户端模型代理和多 Agent 诊断调度。使用本地临时数据库、可控模型响应及同步屏障复现请求交错，不依赖真实模型额度。未重新部署环境，未修改发布标签。

## 已复现并修复的问题

| 问题 | 用户影响 | 修复 |
| --- | --- | --- |
| Copilot 读写共享会话、状态和 trace 切片 | 并发读写竞态、外部修改污染记忆 | 返回深拷贝快照；内部锁保护写入 |
| 摘要、状态提取和模型回复迟到写入 | 清空后旧对话恢复、旧任务覆盖新状态 | 使用会话对象与轮次 revision 校验；拒绝旧版本状态 |
| 同一会话的同步请求并行执行 | 上下文顺序不一致 | 按用户、归档包、文件串行；等待可取消，其他用户继续并行 |
| 自定义 SessionID 作为全局运行锁及上下文键 | 不同用户误报忙碌、页面上下文混用 | 运行锁增加用户和归档包命名空间；页面上下文按用户隔离并返回副本 |
| 报告读取共享 Client 的最后一次 Token 用量 | A 用户报告记录 B 请求的用量 | 直接使用本次 StreamChatWithOutcome 返回的用量 |
| 模型配置含共享切片和指针 | 配置快照修改影响缓存客户端及其他请求 | 发布与读取均复制模型列表、温度和可见性指针 |
| 单文件任务先发完成信号，再清理保留记录 | 完成后列表短暂超出保留上限 | 完成信号与清理在同一管理锁下发布 |
| 模型代理无限领取，与诊断分别计数 | 超额占用同一执行客户端 | 两类任务共享原子容量准入；完成或取消后释放 |
| 代理队列随机遍历、始终优先于诊断 | 先入请求被越过、诊断饥饿 | 代理按入队时间排序；两类成功领取交替优先 |

## 回归用例

新增用例覆盖以下场景；其中快照别名、旧版本覆盖、会话忙、用量串账和容量超配等场景均先确认修复前失败，再完成修复：

- `internal/ai/copilot_concurrency_test.go`：会话快照、状态版本、并发读写、清空后的迟到写回、可取消会话锁、单文件真实流调用中的清空及双用户并发隔离。
- `internal/ai/orchestrator_concurrency_test.go`：相同自定义 SessionID 的跨用户/跨归档包隔离，同一作用域仍拒绝重复运行，页面上下文副本隔离。
- `internal/ai/service_concurrency_test.go`：同步屏障控制两个报告交错完成，分别断言 Token 与缓存用量；配置快照及调用方输入的可变字段隔离。
- `internal/manager/execution_model_concurrency_test.go`：24 个领取协程对容量 1 的运行环境只能派发 1 个任务；代理与诊断互相占用同一容量；FIFO、公平调度和取消释放容量。
- 现有 `TestSingleFileAIRun_RealExecutionCompletionSmallCapPruning` 在竞态模式重复 30 次通过。

定向检查记录：

- `go test -race -count=1 ./internal/ai`：通过。
- `go test -race ./internal/manager -run 'TestModelProxy|TestExecutionModel|TestDiagnosisRuntimeCapacity|TestClaimDiagnosis|TestRuntimeTaskFairness|TestCanceledModelClaim' -count=1`：通过。
- Copilot、单文件 AI、配置继承与执行模型相关 Manager 回归：通过。
- 严格 JavaScript 检查与 9 个行为测试脚本：通过。

补充验收结果：

- `go test -count=1 ./...`：全部通过（18 个含测试的包）。
- `go test -race -count=1 ./internal/ai -skip PerformanceGuardian`：通过。
- Manager 全包竞态检查：通过（509.882 秒）；Diagnosis 全包竞态检查：通过（8.672 秒）。
- AI 核心并发场景在竞态检测下重复 20 次：通过。
- Manager 的并行领取、混合容量、FIFO、公平性及取消释放用例在竞态检测下重复 20 次：通过。
- 普通模式单独运行 `TestSingleFileAnalyzer_LargeFileMultiCorePerformanceGuardian -count=3`：通过。
- 初次三模块并行竞态测试中，上述性能用例耗时 2988 ms，超出 2500 ms 门限；未出现数据竞争报告。竞态插桩模式的耗时不能等同于普通性能门限，因此保留原性能门限，分开执行功能竞态检测和普通性能复核。

## 验证边界

竞态检测与确定性并发用例验证数据隔离、调度容量和请求生命周期正确性，不代表生产环境吞吐量或第三方模型服务的稳定性。没有进行真实多租户生产流量压测。模型代理延续现有 standalone 限制。
