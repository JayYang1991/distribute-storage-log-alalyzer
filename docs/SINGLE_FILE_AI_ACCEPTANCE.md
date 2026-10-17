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

## 第三阶段 A：容量边界与 Worker 本地扫描

2026-10-17，完成有界准入及取消释放、服务关停联动、扫描 CPU/输入/临时空间/输出限制、数值采样及精确统计、聚类树淘汰、Worker 结构化扫描 RPC 和旧版本兼容下载。协议校验覆盖实际规则指纹、文件版本、响应大小及完整 JSON；远程归档缺少跨节点工具能力时明确返回 partial。原有 2500ms 性能门槛保留。

独立检查：相关包及准入/RPC/采样/聚类竞态专项通过；最后修正后复核 Worker RPC、Manager 远程扫描、准入、原性能门槛及本地源文件/规则冲突专项；构建与 diff 检查通过。全仓 `go test ./... -count=1 -timeout=180s` 只有既有 `TestDeployer_DetectRemoteDisksAndDeploySafety` 在 `manager_extra_test.go:1851` 失败（预期系统挂载安全拦截，实际 nil）；其他包通过。未为消除该失败改动部署器。

数值 P95 是有界采样近似值，精确字段不代表诊断语义正确。共享任务去重将随第三阶段 B 的后台作业统一实现；后台任务/UI、指标和离线评估仍未完成。本记录不代表生产压测或真实模型质量验收。
