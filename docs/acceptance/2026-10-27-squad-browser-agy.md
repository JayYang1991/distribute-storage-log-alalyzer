# v1.1.4 小队日志流程：真实浏览器与 Windows AGY 验收

## 环境与安装

- WSL Ubuntu 全新服务端目录：`/home/jayyang/distlog-squad-acceptance-20261027`；空数据库，Manager 19080、Worker 19081。使用项目安装脚本安装 Manager，再由 user systemd 托管两组件。旧实例停止，原数据和 unit 文件保留。
- Windows 新客户端：`C:\Users\jayyang\dist-log-agent-squad-20261027`。独立配置、状态和缓存；执行器 ID `agy`，类型 `agy`，调用本机已登录 AGY。旧的两份 19080 客户端已停止。
- 新客户端通过界面注册批准，Token 自动写回独立配置。真实独立探针返回 `AGY_READY`，耗时 17852 ms。
- 首次未裁剪客户端构建触发 Windows Code Integrity 3077。使用项目 release 脚本同样的 `-trimpath -ldflags="-s -w ..."` 标准构建后正常运行。未修改代码完整性策略、签名信任或系统白名单。
- 本轮仅使用合成日志，不读取生产客户数据。通过浏览器完成登录、客户端批准、上传、专家、小队、组件范围、归档选择、任务提交和讨论操作。

## 场景结果

| 场景 | 任务 | 结果 |
| --- | --- | --- |
| 目录规则、65 MiB、超限、排除及同名路径隔离 | `task-0c4440caf8a44d0057360f19b870610b` | done / acceptance passed；成员与队长均实际调用本地输入清单；65 MiB 完整下载；500 MiB+1 未预下载；排除文件与 node-b 同名文件未进入输入 |
| 精确 500 MiB 边界 | `task-3a403981d90a08da38e3881130e25fd1` | done / acceptance passed；524288000 字节完整自动下载，成员与队长独立核验 |
| 不关联归档的通用任务 | `task-e7e55ffb9cc16208c84184b66590ead2` | done / acceptance passed；工具声明仅有通用协作工具，没有归档权限；正常分派、交付和验收 |
| 执行中的补充讨论 | 第一个任务的成员阶段 | 点击打开正确阶段、自动聚焦；切换实时控制台和协同对话后草稿保留；消息成功发送并在对应阶段显示 |
| 配置快照 | 配置版本 4 → 5 | 为第二个任务改成精确 boundary.log 范围；第一个任务保持版本 4 的范围和结果 |

不是仅依赖模型的“已完成”声明：验收后独立读取 Manager 的任务/验收状态，并在 Windows 缓存与 WSL 原始源文件之间重新计算 SHA256，逐字节大小和哈希均一致：

| 源文件 | 字节 | SHA256 |
| --- | ---: | --- |
| node-a/logs/storage.log | 68157440 | 7753fa7d045b6fd0d07d17f8effd17a708d7c3583b6d4836a08f47fe943a0783 |
| node-a/logs/boundary.log | 524288000 | 9edd9d28505e36c25c0c8efab5c9e79274a95e8225bf9b40962fe3e2bd88421d |

精简的真实任务、阶段、清理状态及清单记录见 [JSON](v1.1.4-squad-browser-results.json)。任务完成后 inputs 按既有策略清理，已校验缓存保留在独立客户端的 `state/log-cache-v2`。

## 实测中处理的问题

- 新登录后侧栏仍显示 HTML 中旧版本占位值：登录响应遗漏 `system_version`，只有 `/auth/me` 提供该字段。补齐登录响应，新增 `TestSystemVersion_LoginContainsCurrentBuild`，确认当前构建版本和密码哈希清理。该修复单独提交。
- AGY 出现一次上游 `streamGenerateContent` EOF；客户端按现有策略重试后成员及整个小队成功闭环。未将带 ERROR 的 AGY 响应冒充成功，不改写模型返回状态。
- 测试期间远端新增归档容错提交，已审阅、合并并运行对应 Worker 回归，保留远端改动。

## 自动回归与边界

- 严格 JS 检查及全部前端行为脚本通过。
- 版本登录回归、归档容错/解压专项通过。
- 普通调度全量 Go 测试：iostat 性能门限失败，208.22 MB/s 低于 280 MB/s；单独重复运行也出现 253.79、260.38 MB/s 未达标。未降低或删除性能门限。
- `GOMAXPROCS=2 taskset -c 0,2 go test -count=1 -p 1 ./...`：19 个含测试的包全部通过（含合并后的 Worker 和登录修复）。这表示受控调度验收通过，不代表消除了普通调度下的性能波动。
- 三条真实 AGY 小队流程全部完成；真实下载证明覆盖 65 MiB、精确 500 MiB、500 MiB+1 拒绝，完整内容均通过独立哈希复核。本轮没有将所有其他历史 AI 功能重新逐项验收。

## 操作截图

新建任务并显式选择归档：

![新建关联归档的小队任务](../images/v1.1.4-squads/new-squad-task.png)

运行中发送补充讨论：

![执行阶段讨论](../images/v1.1.4-squads/discussion-active.png)

65 MiB 与范围隔离验收通过：

![下载与讨论验收通过](../images/v1.1.4-squads/download-discussion-passed.png)

精确 500 MiB 验收通过：

![500 MiB 边界通过](../images/v1.1.4-squads/boundary-500MiB-passed.png)

不关联归档的通用任务通过：

![通用任务通过](../images/v1.1.4-squads/generic-passed.png)
