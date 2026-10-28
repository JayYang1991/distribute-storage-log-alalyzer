# WSL 服务端与 Windows AGY 客户端双模式验收（2026-10-29）

## 环境与安装

- 起点：`6555666d8140cd87fb5e9e5a6161bc0a0f9aad2c`，`main` 工作区干净。使用本机 WSL Ubuntu，补齐发行版提供的 Go 1.26.8、Node 22.22.1、ripgrep 与 libc 开发头文件。
- 服务端通过项目 `install.sh --role=manager --port=19080 --install-dir=/home/jason/distlog-e2e-20261029 --data-dir=/home/jason/distlog-e2e-20261029/data --no-start` 安装，使用独立用户 systemd unit 托管 Manager 与 Worker。Manager `127.0.0.1:19080`，Worker `127.0.0.1:19081`，数据目录独立；没有格式化磁盘，也没有接入生产集群。
- Windows 客户端：`C:\Users\jayya\dist-log-agent-e2e-20261029`，使用 `-trimpath -ldflags='-s -w -X main.Version=v1.1.4'` 构建本机 amd64 客户端。独立配置与 state；原生 AGY 执行器 `agy`，最大并发 2。附带 start/stop/status/run 脚本及文档，由用户会话 daemon 常驻；没有安装以 LocalSystem 运行的 Windows 服务，避免切换 AGY 登录身份。
- 执行环境 `runtime-81434559de01abbf` 经浏览器批准，凭据自动保存至本地配置；凭据未写入仓库。真实 `agent-cli test` 返回 `AGY_READY`，耗时 13525 ms。`agy models` 曾返回未登录提示，但真实 print 调用成功，不将 models 提示视为实际模型不可用。
- 浏览器完成登录、环境批准、两名专家配置、通用与诊断两类小队、组件授权、日志上传、任务发起、运行中讨论、任务树/看板与交付面板切换。两种任务都实际调用 Windows AGY，没有用固定响应执行器替代模型。

## 流程与独立证据

| 模式/轮次 | 任务 ID | 验收结果 |
| --- | --- | --- |
| 通用协作 | `task-c2f1b69d8f5cb2f0650fe84e4c41f64e` | 根任务 done，5/5 标准通过；真实成员分派、队长复核、4 次执行全部回收。无归档，无物理日志证据。 |
| 专业诊断初次 | `task-cb498e06e4b0e481d0632c8ce82c55c3` | 流程门禁 5/5 通过，但独立语义审查未通过：将 node-c committed 当成唯一确认来源，过度确认排他因果。保留原报告，不作为最终语义验收通过依据。 |
| 专业诊断修正后复验 | `task-d2a17b23d8b76f3ee815bedd161a1635` | 根任务 done，3/3 更严格标准通过；6 条真实日志证据；成员及队长均实际读取讨论；4 次执行全部安全回收；独立语义审查通过。 |

专业模式输入为人工合成的 6 行日志，包含请求 `req-e2e-114` 的 WAL fsync I/O 错误、peer commit timeout、node-c WAL committed、quorum ack failed 和 write failed。文件路径限定为 `node-a/storage.log`，没有授予其他文件访问权。

独立复核 Windows 缓存与 WSL 原文件：均为 515 字节，SHA256 为 `0828fea6dc4a4381f8b663e383aabba26579ddcd8949c229c2aca72e47e29c1d`。逐条重读源文件，6 条已登记证据的物理行号、原文、内容 SHA256 与 `verified=true` 全部匹配。逐项重新计算验收引用阶段报告的 SHA256，与 Manager 保存的 `evidence_hashes` 一致。

运行中通过浏览器发送两条讨论：要求纳入 node-c 成功记录，并指出 `received=1` 并未证明该确认来自 node-c，不能将局部 I/O 错误自动等同于完整且排他的根因。第一条指导进入后续成员及队长执行上下文；第二条在队长运行期间记录到该阶段讨论。运行中新增讨论不承诺打断正在进行的模型调用。

初次诊断暴露了模型报告的过度推断。随后将两名专家的配置升级为版本 6，要求区分直接观察、关联、候选原因与未知项，并在最终交付前读取讨论。通过浏览器新建专业模式复验任务，使角色要求与任务验收标准同时明确确认来源、本地确认缺口和非排他根因。

复验最终报告明确：`received=1` 未提供确认来源；node-c committed 不能证明已被计入 quorum 或节点整体健康；node-a 自身确认缺失原因未知；node-b I/O 错误是重要候选原因，尚不能确证唯一根因。独立审阅确认上述边界在成员和队长报告中均保持。解析真实 AGY SUCCESS 返回的工具 envelope，确认成员调用 `search_logs`，成员与队长分别调用 `read_squad_discussion`。本轮通过的是可观察的事实边界与流程，不宣称提示词能从根本上消除所有模型幻觉。

通用模式的核心计算已复核：原始容量 6 TB、三副本理论可用 2 TB、单节点宕机剩余两副本、多数派阈值 2。模型额外给出的生产空间预留比例和有效容量估算没有本环境数据支撑，不作为本次工程容量验收结论。

## 修复与测试看护

发现原生会话测试在 race 模式下误失败：监督进程与假 CLI 都重新执行带 race 插桩的测试二进制，默认各等待 1 秒退出，耗尽 Claude 版本探测的 2 秒预算。单独重复 `TestRemoteClientUsesNativeSessionLoop` 三次均复现，完整竞态套件也暴露了 `TestNativeIssueSessions` 的同一路径。

修复提交 `bef3dea` 只调整这两个测试的子进程 `GORACE` 环境：保留已有选项，追加 `atexit_sleep_ms=0`。不关闭 race 检测，不放宽生产版本探测时限，不修改应用执行协议。原有测试继续完整断言真实子进程的会话创建、恢复、工具参数、记忆检查点、完成提交和清理行为，两个用例在 race 下各重复三次通过。

最终检查：

- `go test -count=1 ./...`：通过。
- `node tools/js_linter/check_js.js --strict`：15 个 JS 文件通过。
- `(cd tools/logkb && go test -count=1 ./...)`：通过。
- `go test -race ./internal/diagnosisclient ./internal/agentcli ./cmd/agent-cli -timeout=5m`：通过；diagnosisclient 77.703 秒。
- `go test -race ./internal/diagnosisclient -run '^(TestNativeIssueSessions|TestRemoteClientUsesNativeSessionLoop)$' -count=3`：通过。
- 主程序与 Windows amd64 agent-cli 静态构建：通过。
- `gofmt` 与 `git diff --check`：通过。

初次普通 Go 测试因缺少 `stdint.h` 而编译失败，安装 libc 开发头文件后全量通过；早期 race 失败已由上述测试修复解决。未降低性能门限，未跳过测试，未绕过 Git Hooks。AGY 的上游流中断按现有客户端重试恢复，错误结果未作为成功响应提交。

## 验证边界

本次覆盖两类小队的真实模型与浏览器闭环、合成日志物化与证据登记、报告引用和目录回收。没有验证真实集群故障恢复、HA、Windows 开机自启或全平台发行包。本地执行目录和只读输入属于进程与目录层隔离，不等同于虚拟机级安全沙箱。证据与验收门禁校验引用、内容和协议约束，不能替代对模型因果推断和报告语义的独立审查。

完整的精简任务、验收、证据与清理记录见 [JSON](2026-10-29-wsl-windows-agy-results.json)。

## 界面证据

![通用模式验收通过](../images/v1.1.4-wsl-windows-agy/generic-passed.jpg)

![专业模式独立复核讨论](../images/v1.1.4-wsl-windows-agy/diagnostic-review-discussion.jpg)

![专业模式验收通过](../images/v1.1.4-wsl-windows-agy/diagnostic-passed.jpg)

![专业复验事实边界](../images/v1.1.4-wsl-windows-agy/diagnostic-fact-boundaries-passed.jpg)
