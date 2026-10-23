# WSL / Windows agy 多 Agent 诊断验收

2026-10-23，使用独立的本机验收实例，未操作生产集群或物理磁盘。

## 环境与输入

- WSL Ubuntu：Manager `127.0.0.1:18080`，Worker `127.0.0.1:18081`。
- Windows：原生 `agent-cli.exe` daemon，两个执行槽，通过 Node.js `agy_bridge.cjs` 调用实际安装的 `agy.exe`。未修改 agy 登录或权限设置。
- 客户端完成无 Token 注册、管理员批准、凭据自动写回配置文件和后续认证。
- 专家为 storage、network 和 SRE，组件分别只允许 `storage/*.log`、`network/*.log`，SRE 使用参与组件范围的并集。
- 构造的 tar.gz 包含 3 个日志文件、11 行：存储日志先出现 `nvme0n1 media_error`，随后 `req-e2e-042` 写入报 `errno=5 Input/output error`；网络日志显示链路正常、零丢包与重传、RTT 0.4ms，同时记录存储后端延迟引起的超时；客户端日志记录同一请求写入超时。

## 实际浏览器与模型验收

浏览器登录、上传、解包、文件浏览、填写时间窗及启动诊断均通过实际 UI 操作完成。Windows 客户端领取任务，按组件权限下载日志，并通过真实 agy 模型输出平台工具请求与结构化结论，未使用模拟模型替代本次端到端诊断。

最终任务：`dia-e4b6abe2a4597137f83acc0e8622e235`。

- 6 个 Issue 全部 `done`：根任务、2 个组件分析、2 个双向互证、SRE 汇总。
- 组件分析均在互证回复后按原 Issue 续跑；storage 结论 `supported`，network 结论 `refuted`。
- SRE 最终结论 `supported`，`root_cause_component=storage`，与合成日志预设故障一致。
- 4 条证据全部 `verified=true`；结果中所有正向与反向引用均属于已登记证据。
- 无调度问题、无未核验 Issue，所有 Run 成功。

验收脚本分别检查上述结构化状态、最终判断、根因组件、证据引用、互证存在性与成功的执行记录。浏览器还检查了任务树、证据标签及最终报告。单一合成场景不用于推断真实故障集上的准确率。

## 本批修复

1. 增加 agy 流式协议桥接：通过 stdin 传入角色和任务，提取成功的最终响应，并在任务工作目录内重放增量上下文，避免 Windows 长参数及无人值守原生工具权限问题。
2. 允许被反驳的假设仅引用合法反证；事实观察仍需正向证据，未知或越权证据仍被拒绝。
3. 为远程结果校验错误保留有界、脱敏详情，并在同一租约内最多纠正两次，保留原有工具预算及组件权限；租约冲突不重试。
4. 将平台实际读取的日志证据标为已核验；匹配新读取内容的历史记录升级标记并保留证据 ID。

## 检查结果

通过：

- `go test -p 1 ./...`
- `go test ./internal/diagnosisclient ./internal/diagnosis ./internal/manager ./cmd/agent-cli ./internal/agentcli`
- 诊断引擎、客户端与 Manager 的相关 race 检查，包括反证、证据来源、结果纠正及注册流程。
- `node --test tools/agy_bridge.test.cjs`：5 项协议测试，包括大体积 Unicode 输入、上下文重放及失败响应。
- `node tools/js_linter/check_js.js --strict`：13 个前端脚本通过；Windows UNC 路径下通过模块加载方式运行相同检查器。
- Linux Manager / Worker 二进制构建及 Windows amd64 客户端交叉编译。
- `agent-cli test` 经实际 Windows agy 返回 `AGY_BRIDGE_READY`。
- `git diff --check`。

首次并行 `go test ./...` 曾触发已有 Worker 性能门槛：iostat 为 217.82 MB/s，阈值 280 MB/s；PUMP 冷解析为 876ms，阈值 850ms。单独复测 PUMP 通过，iostat 当时仍未达标。最终串行完整套件全部通过，未调整性能阈值或修改这些解析器；该差异表明测试结果受运行条件影响，不能将其报告成解析性能优化。
