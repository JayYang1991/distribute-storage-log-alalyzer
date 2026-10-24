# 管理员小队与通用任务

设计参考 [Multica Squads](https://multica.ai/docs/squads) 的默认队长接收、成员名单、队长分派及阶段结果触发机制。

## 使用

进入「规则与引擎中心 → Agent 专家配置 → 小队与任务」：

1. 先配置多个 Agent（内置模型或已批准的远程客户端执行器）。
2. 创建小队，填写用途、选择成员和「默认接收任务的智能体」，可添加队长调度规则。默认接收者自动加入小队，同一 Agent 可参与多个小队。
3. 保存配置，在「交给小队的新任务」中选择小队，填写任务标题、目标、输入和交付要求。
4. 查看流程、各阶段结果和执行日志；阻塞时补充人工说明再交给队长继续处理，也可取消任务。

现有日志归档中的 SRE 诊断入口、组件分工、自动分诊和证据校验保持原有语义。自建小队任务不要求归档、不调用 SRE 诊断预分发，并使用独立的通用任务协议。小队默认接收者可与全局 SRE Agent 不同。

## 流程控制

新任务仅唤醒默认接收者。队长读取名单、任务目标及自定义调度规则，返回下一阶段的分派列表；Manager 校验成员与依赖图后原子创建任务。分派不表示任务交付，父任务保持进行中。

队长分派后释放执行名额。队员按依赖执行，阶段全部结束（包括失败）后重新唤醒队长。队长可继续安排下一阶段、交付最终结果，或请求人工处理。成员不能创建新任务、修改小队名单或结束父流程。依赖失败的成员任务不自动执行，由队长决定如何修复或替换。

任务保存创建时的小队、成员、Agent 和技能快照。后续配置编辑或移除小队不改变既有任务。每个运行使用独立工作目录，任务结束后回收；跨阶段通过 `report` 文本交接，不共享本地文件。初始上下文中的长结果会截断并标记 `truncated`，可用分页工具获取完整结果。当前不提供通用任务附件上传、共享项目目录或跨阶段文件产物传输。

Manager 和 agent-cli 均需更新至支持通用小队协议的版本。仅支持 standalone Manager，沿用现有执行器批准、租约、容量限制和客户端清理机制。内置/API 执行器也使用通用小队协议。

## 模型协议

返回单个 JSON envelope，例如队长分派：

```json
{"result":{"summary":"安排方案编写及复核","memory":"等待本阶段交付","workflow_action":"dispatch","assignments":[{"request_id":"write","agent_id":"writer","title":"编写方案","instructions":"返回完整方案与验收标准"},{"request_id":"check","agent_id":"reviewer","title":"复核方案","instructions":"检查前置阶段交付","depends_on":["write"]}]}}
```

`depends_on` 仅可引用本批分派的 `request_id`，不得重复或成环。队员返回 `workflow_action: complete` 或 `blocked`；只有队长可以返回 `dispatch`。队长返回 `complete` 才交付父任务。`summary`、`memory` 必填，`report` 为交付正文。通用任务无需诊断 verdict 或日志证据。

平台只提供 `list_tools`、`list_squad_members`、`read_squad_tasks`。后者接受 `offset`，每页返回一个阶段的完整说明与交付，返回 `total`、`next_offset` 和 `has_more`。队员仅能读取自己的阶段及前置阶段，队长可读取全流程。加入小队不会授予归档数据、凭据或宿主机额外权限，执行器原有能力与权限继续生效。

上限：64 个小队，每队 1..32 个成员；每阶段最多 16 个分派；每任务最多 96 个流程节点、16 个队长轮次（包含人工恢复）；执行和排队时限沿用 Agent 配置。超过上限须交付、阻塞或新建任务，不会无限循环。

## 接口和验证

管理员配置仍使用版本化的 `GET/PUT /api/diagnosis/config`，新增 `squads` 字段。通用任务入口：

- `GET/POST /api/diagnosis/squad-tasks`：列表或提交（squad_id、title、description、可选 priority），支持 Idempotency-Key。
- `GET /api/diagnosis/jobs/{id}`：查看任务快照、阶段和执行记录。
- `POST /api/diagnosis/jobs/{id}/cancel`：取消。
- `POST /api/diagnosis/squad-tasks/{id}/resume`：携带 guidance 恢复等待人工处理的任务。

仅有效管理员可创建/管理小队、提交和查看小队任务。所有者失去管理员权限后，调度和执行回调被拒绝。诊断历史列表不混入通用任务。

测试覆盖：队长先接收、成员权限边界、阶段 DAG、失败与人工恢复、幂等重放、快照隔离、所有者降权、通用协议及归档工具拒绝。浏览器验收使用独立临时 Manager 与真实 agent-cli 子进程，通过确定性的本地命令执行器验证三名 Agent 的多阶段分派、队长复核、技能加载和最终交付；未调用外部 Codex/Claude/OpenCode 模型服务。
