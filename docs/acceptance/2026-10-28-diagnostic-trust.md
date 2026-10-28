# 批次 1：诊断可信度修正

基准：cbb75a2；日期：2026-10-28。

## 行为

- Trace ID 改为完整 token 匹配，排除前后缀相似 ID；阶段仍为关键词派生。增加阶段分页、失败样本截断标记和时钟因果警示。读取/扫描失败显式报错。
- 时间戳保留纳秒与显式时区，按实际时间排序；缺失时区标记 UTC 排序假定。时间线返回扫描文件/行、内容过滤后无时间戳行、假定时区行统计；错误时间边界拒绝执行，Manager 强制 Job 时间范围。
- 基线空授权列表不再退化为全量可见。不再把组件分类映射为版本、上传/完成时间映射为日志覆盖时间、文件数映射为采集完整度；未核验运行版本、角色、覆盖时间及采集清单时 is_comparable=false。
- 诊断任务增加 execution_capabilities，内置模型明确无 host tools，远端运行时为 executor_dependent；提示词与工具帮助、文档一致。保留现有授权与入口工具目录。

## 检查

- 通过：go test ./internal/diagnosis ./internal/diagnosisclient ./internal/manager。
- 通过：最终修改后 go test ./internal/diagnosis ./internal/manager -run 'TestTraceID|TestTimeline|TestTaskCapabilities|TestBaseline|TestBatchD|TestDiagnosis' -count=1。
- 通过：go test -race ./internal/diagnosis（时间边界校验补充前）；最终补充由普通回归验证。
- 通过：go vet ./internal/diagnosis ./internal/manager；go build -o /tmp/dist-log-analyzer-batch1 ./cmd/analyzer；git diff --check。
- 失败：go test ./...，仅 cmd/agent-cli 的 TestWindowsZipPackageIntegrityGuard 失败，本地 dist/agent-cli Windows ZIP 的 CRLF、多行批处理和卸载脚本不符合要求。其余包通过。在独立 HEAD 归档快照连接相同 dist 后复现，不是本批引入。
- 失败：go vet ./internal/diagnosisclient，executors_test.go:269 和 sessions_test.go:180 的既有锁复制告警，在独立 HEAD 快照复现。
- 未运行：真实模型、真实集群、浏览器验收；本批没有前端改动。

## 边界

本批实现可信度防护，不宣称已完成运行版本/采集清单提取、NTP/PTP 时钟校准或准确 span 重建。当前归档模型缺少真实版本与采集清单，基线会保守地返回待核验；后续需要有来源证据的元数据采集才能自动确认可比。旧 internal/ai 注册表尚未迁移到诊断 Job 目录，新增任务能力声明不等于所有旧 AI 页面获得同等工具。原生 CLI 的工具是否安装/启用仍由实际运行时决定。
