# 共享技能与客户端加载

在「规则与引擎中心 → Agent 专家配置 → 共享技能库」管理共享技能。技能采用独立存储、版本快照、三层渐进式披露、多渠道导入/导出以及从诊断任务复利沉淀的完整架构（参考 [Multica Skills](https://multica.ai/docs/skills) 并适配企业内网离线场景）。

## 存储解耦与版本治理

- **独立 Bucket 存储**：技能定义持久化于 bbolt 的 `diagnosis_skills_v1`，历史版本存于 `diagnosis_skill_revisions_v1`（每技能保留最近 50 个版本），效果统计存于 `diagnosis_skill_telemetry_v1`。旧版内嵌在 `DiagnosisConfig.Skills` 中的记录会在首次写入时自动迁移并保持读写向后兼容。
- **Job Skill Lockfile 与作用域快照**：新建诊断、小队或独立任务时记录 `skill_locks`（`skill_id -> {version, content_sha256}`），并仅将本次任务关联/匹配的技能写入任务快照，避免无关技能导致 bbolt 膨胀；运行中的任务始终保留锁定版本。
- **容量与安全限制**：全库最多 512 个技能 / 总容量 8 MiB；单技能正文与单附属文件最多 65536 字节、最多 64 个附属文件。保留路径越界、Windows 设备名、大小写冲突、文件/目录冲突及非 UTF-8 二进制拦截。
- **生命周期与元数据**：支持 `status`（`published` / `draft` / `deprecated`）、`compatibility`（`all` / `builtin` / `remote`）、`always_apply`、`tags`、`components`、`keywords`、`requires_bins` 与 `requires_tools`。支持在 Agent、小队（`Squad.skill_ids`）、组件绑定（`Binding.skill_ids`）及单次任务（`extra_skill_ids`）层级挂载。
- **独立 REST API**：`GET/POST /api/diagnosis/skills`、`GET/PUT/DELETE /api/diagnosis/skills/{id}`、`GET /api/diagnosis/skills/{id}/revisions`、`POST /api/diagnosis/skills/{id}/rollback`、`POST /api/diagnosis/skills/{id}/check`、`GET /api/diagnosis/skills/telemetry`。

## 三层渐进式披露与按需加载

1. **Layer 1（Catalog 索引常驻）**：System Prompt 默认只注入本次任务适用技能的轻量目录（ID、名称、描述、版本、标签/组件、路径或调用方式与附属文件清单），避免全量正文和附属文件淹没上下文。
2. **Layer 2（按需读取）**：
   - **宿主机 CLI 执行器**：按执行器类型写入独立发现目录（`codex` → `.agents/skills`、`claude` → `.claude/skills`、`opencode` → `.opencode/skills`、`gemini` → `.gemini/skills`、`cursor` → `.cursor/skills`；`command` 等通用命令写入全部发现目录且主路径为 `.agents/skills`；`api`/`agy` 为纯提示词直传模式）。`scripts/` 或以 `#!` 开头的脚本文件以 `0700` 权限写入，其余文本文件为 `0600`。若宿主机存在按内容寻址的 `.skill-cache/<sha256>` 缓存则直接复用。
   - **Builtin / API 模型执行器**：通过新增只读平台工具 `read_skill(skill_id)` 与 `read_skill_file(skill_id, path)` 按需读取正文与附属文件，并记录激活统计（`activated_count`）。
   - 仅当技能显式标记 `always_apply: true`（或无本地目录且无技能工具的兜底模式）时，才将 `SKILL.md` 正文直接内联至 System Prompt。
3. **Layer 3（动态路由与兼容性过滤）**：任务构建时按 `Agent.skill_ids` → `Squad.skill_ids` → 匹配组件 `Binding.skill_ids` → `Job.extra_skill_ids` → `published` 且 `components` 匹配的自动路由技能合并去重；自动过滤执行器不兼容（`remote` vs `builtin`）的技能以及普通用户的 `draft` 技能。

## 静态安全检查、多渠道流转与复利沉淀

- **静态安全与语法体检**：保存、导入及 AI 审核阶段自动执行零执行静态检查，阻断反弹 Shell（`/dev/tcp/`、`nc -e`）、根目录删除（`rm -rf /`）、磁盘格式化（`mkfs`）、凭据外传与敏感路径访问等高危模式；同时对 `.sh`（`bash -n`/`sh -n`）、`.py`（`py_compile`）和 `.json` 做语法检查，并预警 `builtin` 绑定脚本技能或未知 `requires_tools`。
- **可视化文件树工作台**：Web 端编辑弹窗提供左侧目录树与右侧编辑器，与底层 `SKILL.md` 正文及 `#ma-skill-files` JSON 双向同步，支持新建附属文件与上传文本文件。
- **Zip / URL 导入导出**：支持 `.zip` / `.skill` 包导入与导出（`GET /api/diagnosis/skills/{id}/export`、`POST /api/diagnosis/skills/import-zip`），自动归一化 Windows 压缩包的 `\` 路径分隔符，拒绝符号链接、路径穿越与二进制内容，支持 `skip` / `overwrite` / `rename` 冲突策略；URL 导入（`POST /api/diagnosis/skills/import-url`）默认内置 SSRF 防护，阻断内网/回环/保留 IP。
- **Runtime 扫描与双向同步**：`agent-cli` 注册心跳自动扫描本机 `~/.claude/skills`、`~/.agents/skills`、`~/.opencode/skills`、`~/.gemini/skills` 与 `~/.cursor/skills`（仅上报元数据与 `sha256`），Web 端可查看 `新增` / `已同步` / `本地已更新` 状态并一键下发拉取与 Re-sync。
- **从诊断任务沉淀 Skill**：已完结（或失败/受阻）的诊断、小队及独立任务支持 `POST /api/diagnosis/jobs/{id}/distill-skill`（界面「💡 沉淀为 Skill」按钮），自动脱敏 IP、内网主机名与令牌后交给 Skill 创建/审核专家生成可复用草稿。
- **CLI Skill-as-Code**：`agent-cli skill scan|list|push|pull` 支持命令行扫描、列出、打包推送与安全拉取。

## 验证

- `go test ./...`
- `go test -race ./internal/diagnosisclient ./internal/agentcli ./cmd/agent-cli ./internal/store ./internal/diagnosis ./internal/manager -timeout=5m`
- `node tools/js_linter/check_js.js --strict`
- `(cd tools/logkb && go test ./...)`
- `TestTaskSkillExecutorProcess` 验证真实子进程加载隔离工作区技能文件与系统提示。
