# Codex 与 Gemini CLI 协作流程

本项目默认由 Codex 负责规划、设计、审查和验收，由 Gemini 经用户已配置的 `agy` CLI 入口负责代码、测试、前端资源、脚本的实际实施及返修。规则分别保存在根目录的 `AGENTS.md` 和 `GEMINI.md`，仅适用于当前项目。

这些文件是代理协作约定，不是技术访问控制。用户的明确指示优先；工具权限和沙箱限制仍然生效。

## 工作步骤

1. Codex 检查需求、项目代码和工作区现有改动，形成设计与有明确边界的任务书。简单任务可使用简短任务书，无需额外等待人工批准。
2. Codex 从仓库根目录在沙箱外调用 `agy`（遵循执行权限要求），提供任务书，并明确要求读取 `AGENTS.md` 和 `GEMINI.md`。Gemini 在后台实施；Codex 只等待该进程完成，中间不查询 Git、不读取源代码或 Gemini 日志/会话数据库、不运行测试，也不进行其他独立操作。显式用户中断和必要工具授权除外。
3. Gemini 退出并交付完整报告后，Codex 集中检查实际 diff，对照设计和验收标准审查，独立运行必要的验证命令。不通过工作区轮询判断进度。
4. 发现问题后，Codex 将具体文件、问题、预期行为和验证方式交回 Gemini 修正，重复审查。
5. Codex 根据证据给出验收结论，明确通过、失败、未运行的检查以及剩余限制。返修期间同样只等待 Gemini，不提前审查半成品。
6. 每批验收通过后，Codex 立即将该批已验收改动提交 Git 并推送到当前分支配置的远端/上游，完成后再下发下一批任务。用户已授权此流程，无需逐批重复确认。只暂存已验收文件，保留无关或未验收改动；不通过验收的不提交，不绕过 hooks、不强推、不改写历史。提交或推送受阻时如实报告。

`agy` 执行入口不可用、未登录或被权限阻止时，应报告具体阻塞。Codex 可继续独立规划和审查，不自动接管实现。Gemini 的自述完成或退出码为零不等于验收通过。

## CLI 准备与调用

2026-10-17 已实测：在 Codex 沙箱外调用 `/home/jason/.local/bin/agy --print 'Do not use tools or modify any files. Reply only AUTH_OK.' --output-format text --print-timeout 45s`，返回 `AUTH_OK`，退出码为 0，未要求重新认证。这验证了现有 `agy` 接入链路；未验证实际代码修改能力，也不单独证明当前默认模型的身份。

随后通过 `agy models` 确认可用模型，并显式使用 `--model gemini-3.8-flash-high` 进行同样的只读测试，返回 `GEMINI_OK`，退出码为 0，确认该 Gemini 模型接入可用。以下示例使用此次已验证的模型；用户指定其他 Gemini 模型时遵循其选择。

直接调用 `/usr/bin/gemini` 的测试曾返回 `UNSUPPORTED_CLIENT`，该结果仅适用于那个入口，不代表用户的 `agy` 接入不可用。后续优先复用宿主机 `agy` 的现有配置与登录，不重新配置官方 Gemini CLI 的认证。

Codex 可将任务书保存到临时文件（例如 `/tmp/codex-task.md`），从项目根目录在沙箱外执行：

```bash
agy --model gemini-3.8-flash-high --mode accept-edits --output-format text \
  --print '读取 AGENTS.md、GEMINI.md 和 /tmp/codex-task.md，按任务书实施，完成后向 Codex 报告变更与验证证据。'
```

使用用户已配置的 Gemini 模型，不猜测模型标识。如果需要确认或选择模型，先运行 `agy models` 获取实际标识，再按需使用 `--model <实际标识>`。`accept-edits` 是本机 `agy --help` 列出的执行模式；其他操作仍受工具策略和权限控制。遇到拒绝应报告原因，由 Codex 在已有授权内独立验证，或按实际权限要求处理。不要自动添加 `--dangerously-skip-permissions`。Codex 的沙箱外执行授权与模型服务的登录是两个独立机制。

不要假定 `agy` 自动加载 `GEMINI.md`，应在每次任务提示中明确要求读取。不要把未脱敏日志、凭证或与任务无关的敏感内容放进任务书。

## Codex 任务书模板

```markdown
# 任务：<名称>

## 目标与当前问题
<触发条件、当前行为、预期行为>

## 设计
<实现思路、接口/数据变化、兼容性、边界条件>

## 范围
- 允许修改：<文件或模块，包括必要测试>
- 范围外：<本次不涉及的行为>
- 现有工作区改动：<需要保留的文件与内容>

## 验收标准
- <可验证的行为与回归条件>

## 验证命令
- <与本任务相关的命令>

## 交付
实施后报告文件、行为变化、验证命令及结果、偏差和剩余风险。
Gemini 不提交或推送，交由 Codex 独立验收通过后立即提交并推送。
不要部署，除非本任务明确包含相应用户授权。
```

## Codex 审查与验收模板

```markdown
## 审查
- 范围与设计：<实际 diff 是否符合任务书>
- 正确性与回归：<问题及文件/行号，或无发现>
- 返修任务：<具体修正及验证要求，如有>

## 验证证据
- 通过：<命令与结果>
- 失败：<命令、原因、处理状态>
- 未运行：<命令及原因>

## 验收
<通过 / 未通过 / 阻塞>：<对照验收标准的依据及剩余风险>

## 已通过批次的 Git 交付
- 提交：<commit SHA 与说明>
- 推送：<远端/分支与成功结果；失败则记录具体阻塞>
```

根据实际修改选择检查，沿用 `AGENTS.md` 的要求：Go 行为修改先运行相关测试，必要时运行 `go test ./...` 和 `go build -o bin/dist-log-analyzer ./cmd/analyzer`；前端资源修改运行 `node tools/js_linter/check_js.js --strict`。纯文档修改检查内容和 diff 即可。集群端到端测试仅限明确准备好的可丢弃本地集群，安装和磁盘操作遵循项目原有授权要求。

参考：[Codex 项目指令](https://developers.openai.com/codex/guides/agents-md)、[Gemini CLI 非交互模式](https://geminicli.com/docs/cli/headless/)。
