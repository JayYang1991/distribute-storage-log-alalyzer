# 单文件 AI 分批验收记录

## 第一、二阶段：扫描正确性、可信引用与缓存

2026-10-17，由 Gemini 经 agy 实施，Codex 检查实际改动并多轮返修后验收。

已实现：归档权限检查；参数校验；聚类风险排序与去重；提示词预算及每次模型请求前的预算拦截；原始行号与字节定位；前序 INFO 证据；扫描与推理两级缓存及用户、模型配置、规则、知识版本隔离；远程 Worker HEAD 缓存预检与下载版本校验；严格引用位置核验；部分完成、取消和失败的终态及输出保留；请求级用量与估算标记。

独立验证通过：

- `go test ./internal/ai ./internal/indexer ./internal/worker ./internal/store -count=1 -timeout=120s`
- `go test ./internal/manager -run 'TestAI.*|TestSingleFile.*' -count=1 -timeout=90s`
- `go test -race ./internal/ai ./internal/store -count=1 -timeout=120s`（最后两项修复前）；最后修改后另行复查 Agent、预算、缓存相关竞态测试。
- `go build -o /tmp/single-ai-accepted-analyzer ./cmd/analyzer`
- `node tools/js_linter/check_js.js --strict`
- `git diff --check`

限制：Manager 全量测试存在此前已观察到的部署安全测试波动，不能宣称全仓测试通过。引用校验只验证证据位置与捕获范围，不验证语义或根因正确率。未运行真实模型质量评估或生产负载测试。

尚待后续批次实现：容量准入、扫描资源边界、Worker 本地扫描、后台任务及重连 UI、运行指标、离线评估和运维文档。此前两阶段通过不表示全部优化完成。
