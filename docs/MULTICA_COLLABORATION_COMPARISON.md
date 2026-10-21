# 多 Agent 交互对比与落地优化

核对日期：2026-10-21。依据 Multica 官方 [Squads](https://multica.ai/docs/squads)、[Issues](https://multica.ai/docs/issues)、[Comments](https://multica.ai/docs/comments)。本项目保留“管理员绑定组件专家、SRE 最终汇总”的诊断模式，借鉴其协作调度机制，不复制通用研发工作台。

## 对比结论

| 机制 | Multica 官方描述 | 优化前的问题 | 本次实现 |
| --- | --- | --- | --- |
| 协作者发现 | Leader 取得成员目录、职责和明确标识 | Reports 只有组件结果，缺少专家目录，容易猜目标 | Task 注入 `collaborators`；`list_collaborators` 查询当前组件/SRE 的 Issue ID、专家、角色摘要、执行类型、状态 |
| 分发入口 | Leader 使用结构化 mention 分发成员工作 | 只能在最终结果中附 followups，无法在工具阶段明确委托 | 增加 `request_verification`，与 `result.followups` 共用同一授权与去重逻辑 |
| 回复回流 | 成员回复或子 Issue 阶段结束可重新触发 Leader | 组件发起者不会收到继续分析的机会，验证结果主要交给 SRE | 原发起 Issue 等待子任务、释放 Run；全部依赖就绪后续跑，先修正组件判断再交 SRE |
| 讨论记录 | Issue 保存线程化请求、回复和执行历史 | 只靠子 Issue 和最终摘要拼接，难以查看往返过程 | 持久化 `messages`：request/reply/unavailable，关联线程、来源/接收 Issue、平台确定的专家身份、证据与时间；界面展示对话 |
| 触发去重 | 避免重复触发和自触发循环 | 相同问题即去重，即使带了新证据；组件互证缺乏明确嵌套上限 | 目标＋规范化问题＋排序去重后的证据集合计算指纹；稳定 request_id 防重；有界续跑与嵌套 |
| Issue 与 Run | 一次 Run 结束并不等于 Issue 完成 | 组件提交后直接进入待审状态，无法自然多轮合作 | 等待互证时 Issue 为 todo/waiting_verification，Run 已 succeeded；同一 Issue 后续 Run 保持原生 session 映射 |

Multica 的 Squad 面向路由不确定的工作，可先唤醒 Leader 再选择成员。本项目的业务流组件已由管理员绑定，继续直接并行分析；SRE 在组件及其互证闭环后汇总。平台自动完成诊断 Issue，不引入 Multica 的人工关闭研发任务流程。角色摘要只作为上下文，不赋予权限。

## 协议与执行顺序

1. Manager 给组件 A 的 Task 注入角色、协作者目录、最近 12 条**与该 Issue 相关**的协作消息、已保存 memory 和报告。
2. A 调用 `request_verification` 或在结果填写 followups。只能指向本 Job 的组件 Issue，不能用 Agent 名称或其他 Job 的 ID 取得额外日志权限。
3. Manager 在存储事务内校验当前 Run/Runtime/租约，创建 A 的验证子 Issue C；C 的执行专家和日志范围来自目标组件 B 的现有授权。请求消息由平台生成，模型不能伪造发送者。
4. A 提交阶段结果与 memory，结束当前 Run。A 的 Issue 等待 C；释放 daemon 的唯一执行槽，同一 daemon 可以领取 C。不能保持 Run 忙等 C。
5. C 完成后记录 reply；离线或路由耗尽则记录 unavailable，并保留平台问题。嵌套互证时，C 先消费自己的子任务结果再回复 A。
6. A 的依赖全部就绪后被正常队列再次领取。Issue ID 不变，Codex、Claude Code、OpenCode 继续其已有原生 session；新 Task 携带最新回复、证据和报告。A 修正结果后才进入待 SRE 审阅。
7. SRE 完成综合诊断；任何平台未验证缺口仍强制保留，不能由模型抹掉后宣称确诊。

请求示例（通过既有 `/api/diagnosis/client/tool` 发送）：

```json
{
  "job_id": "dia-...",
  "run_id": "run-...",
  "tool": {
    "name": "request_verification",
    "verification": {
      "request_id": "disk-clock-check-v1",
      "target_issue_id": "issue-component-storage",
      "question": "请核对写入超时是否先于磁盘错误，并说明时钟偏差是否足以改变顺序。",
      "evidence_ids": ["ev-..."]
    }
  }
}
```

返回 `issue_id` 与 `yield_required`。应提交当前阶段 result 让出执行槽，不要循环轮询等待。预算耗尽时 `issue_id` 为空、`budget_exhausted=true`，Manager 已记录未验证缺口。兼容原来的 `result.followups`，无需强制使用新工具。

`list_collaborators` 返回的是任务当前指派目录，**不是 Runtime 在线状态或执行保证**；运行环境可用性仍由调度器、执行器清单和排队超时处理。不同专家可共享同一 Runtime，并不会因此增加并发。

`read_collaboration` 使用 `after_sequence`（默认 0），返回最多 12 条消息、`next_sequence`、`has_more`；持续分页直到 has_more=false。Task 的 `earlier_messages=true` 表示较早对话未注入，应从 0 读取。消息只包含本 Issue 发出或收到的协作记录；通过 thread_id 找子 Issue 报告，通过 read_evidence 读取证据。全 Job 对话受用户既有 Job 访问权限保护。

## 可靠性与限制

- 分发创建子 Issue、依赖、消息、问题在同一存储事务内提交；Manager 重启后继续。终结 Run 迟到的请求返回冲突，不创建任务。
- 同一来源、规范目标、问题与证据集合重复请求复用子 Issue；证据顺序或重复 ID 不影响去重。新证据集合可发起新验证。request_id 在同一来源 Issue 内绑定首次请求内容；更改内容返回冲突。相同内容的不同 request_id 最多登记 16 个别名，避免重试键绕过冲突检测或无限增长。
- 每个 Issue 最多 8 个验证子任务，每次 result 最多 4 个 followups，全 Job 最多 64 个 Issue；最多三层验证嵌套。每 Issue 仍共用三次执行尝试预算（含重试、续跑），不是额外三次续跑。预算耗尽生成问题和 insufficient 缺口，不无限调度。
- A 请求核对 B、B 请求核对 A 时分别创建独立的验证子 Issue，不把两个原组件直接互设依赖，因此没有组件依赖环；同一 Runtime 也可顺序处理。
- 回复在原 Run 运行中到达时，根据该 Run 领取时的消息序号判断需要续跑，不会因完成时序而丢失。工具读取不提前消费消息；失败重试仍可读取已保存回复。完成请求本身继续按结果哈希幂等，避免重复回复/重复唤醒。
- 最后一次执行中才到达的回复若尚需复核，平台记录 `verification_continuation_exhausted`；不能在无续跑预算时悄悄忽略回复并给出确诊结论。
- 发起者失败降级或耗尽执行预算时，未完成的子树转为未验证；取消其中活跃 Run，拒绝其迟到写入，防止遗留子任务悬挂。平台问题及历史对话仍保留。
- 消息回复是有限摘要和证据引用，完整结构化发现保存在子 Issue 结果，不保存模型私有推理。界面按文本显示，日志/回复不能注入 HTML。
- 本次没有通用自由聊天、任意 mention 指派、跨 Job 私信或 CLI 生成中的实时 token 注入。协作发生在工具轮次与 Issue 续跑边界；既有客户端无需新增网络长连接。

## 升级与验收

部署新的 Manager，并升级 agent-cli，确保客户端内置的执行协议说明认识新工具和“提交阶段结果后让出 Run”的约定。配置文件和 DIAGNOSIS_RUNTIME_TOKEN 不变，已有原生 session 映射继续可用；升级无需重置用户登录或删除历史任务。已有记录没有 messages 时按空对话读取，不回填历史上未发生的回复。

自动回归覆盖单 Runtime 闭环、并发迟到回复、失败重试后消息重投、未知/离线目标回流、证据感知去重、重试键冲突、消息分页、嵌套上限、原始文件权限、持久化、HTTP 客户端与原生会话恢复。模型使用可控测试替身；真实故障诊断准确率与生产环境吞吐仍需脱敏故障集及实际运行环境验收。
