# 共享技能与客户端加载

在「规则与引擎中心 → Agent 专家配置 → 共享技能库」创建技能，填写技能 ID、名称、适用场景和 SKILL.md 正文。可以先创建技能再创建 Agent。

- 技能页可多选 Agent 分享；Agent 编辑器可多选添加技能或取消选择移除。
- 技能库支持编辑与删除；删除会一并移除所有 Agent 绑定。
- 附属文件通过 JSON 路径到文本映射配置，如 `{"references/checklist.md":"检查清单"}`。只支持文本文件，不支持二进制附件或外部 URL 导入。
- 配置由管理员维护，使用现有配置版本冲突检查；保存失败时保留草稿并显示错误。

技能随新诊断的配置快照持久化，已开始的诊断保留原版本。Manager 仅将当前 Agent 选中的技能放入任务；内置模型和 API 执行器均可从任务及系统提示读取技能。

Manager 和 agent-cli 客户端均需更新至包含此功能的版本；旧客户端不会写入技能目录。

客户端在启动执行器之前，向本次隔离任务的 `workspace/.agents/skills/<id>/`、`workspace/.claude/skills/<id>/` 和 `workspace/.opencode/skills/<id>/` 写入 `SKILL.md` 与附属文件。自动生成的 YAML 元数据使用技能 ID 和描述（描述为空时使用名称），界面正文无需重复填写元数据。原生执行器从项目技能目录发现技能；自定义命令同时收到带技能内容的 JSON 提示。附属文件写入权限为 0600，如需执行脚本须通过解释器调用。技能正文及附属文件也包含在模型任务 JSON 中。

预检查日志记录每个技能的名称、ID 和客户端路径，可在「实时控制台」核验。写入失败会终止任务，不会在缺少技能时继续执行。任务目录沿用现有回收流程，不修改客户端用户的全局技能目录。

限制：最多 64 个技能、每个正文/附属文件最多 32000 字节、每技能最多 32 个附属文件、共享库内容总预算 96000 字节；仍受配置接口 256 KiB 请求上限及任务上下文预算约束。拒绝路径越界、保留主文件名、Windows 设备名、大小写冲突和文件/目录冲突。

设计参考：[Multica Skills](https://multica.ai/docs/skills) 的共享技能库和多 Agent 绑定方式。本次未实现 Multica 的本地归档、远程 URL 导入或运行时技能扫描。

## 验证

- `go test ./...`
- `node tools/js_linter/check_js.js --strict`
- `go build -o bin/dist-log-analyzer ./cmd/analyzer`
- `TestTaskSkillExecutorProcess` 启动真实本地子进程，在执行器工作目录中读取 SKILL.md 和附属文件，并检查系统提示。
- 浏览器验收使用独立临时 Manager、客户端和测试归档：创建共享技能，分别从 Agent 编辑器和技能分享页绑定两个 Agent，重新加载验证持久化，发起诊断，在实时控制台核验加载路径与执行器返回的 `SKILL_BROWSER_ACCEPTED` 标记。验收执行器为确定性的本地命令，不调用真实 Codex/Claude/OpenCode 模型服务。
