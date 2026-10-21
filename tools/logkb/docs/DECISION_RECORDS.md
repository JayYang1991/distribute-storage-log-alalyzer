# LogKB 架构决策记录 (ADR)

本文档记录 `logkb` 独立工具的技术决策背景、选型评估与演进边界。

## ADR-001: 独立 Go Module 架构

- **状态**: 已接受 (Accepted)
- **上下文**: 工具需要作为独立命令行工具在构建机、CI 或离线环境运行，不能与诊断服务（Manager/Worker）耦合。
- **决策**:
  - 放置在 `tools/logkb/`，独立 `go.mod`（module 名称：`github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb`）。
  - 禁止引入宿主项目的 `internal/ai`、`internal/store`、`internal/model` 等包。
  - 宿主项目的 `go test ./...` 不覆盖本模块，由专用 CI 步骤测试。

## ADR-002: 源码解析与语法树提取策略

- **状态**: 已接受 (Accepted)
- **上下文**: 生产仓库包含多种语言（如 Go、C/C++），需要提取日志调用点及周围上下文。
- **决策**:
  - 设计可扩展的语言适配接口 `Extractor`。
  - Go 语言：优先使用 Go 官方标准库 `go/parser` 和 `go/ast`，解析质量标为 `full_ast`。
  - C/C++ 语言：首版实现鲁棒的基于语法模式与上下文块的词法/语法解析器，未完整构建环境下降级标为 `lexical_only` 或 `partial_ast`，支持接入 `compile_commands.json` 与 Tree-sitter。
  - 模板提取保留字面量片段和参数占位符，不使用贪婪通配符截断。

## ADR-003: 双命名密集向量 (Named Dense Vectors)

- **状态**: 已接受 (Accepted)
- **上下文**: 诊断日志包含两个维度的特征：字面模板/结构化字段，以及背后的触发机制与候选原因。
- **决策**:
  - 每个 KnowledgeCard 对应一个向量点，包含两个命名向量：
    - `log_dense`: 模板、参数名、错误码、模块、简明日志语义。
    - `cause_dense`: 直接触发条件、候选原因、验证要点。
  - 统一 Embedding Profile，强制校验向量维度与 Cosine 距离，拒绝 NaN/Inf。

## ADR-004: 可移植 Bundle 包格式 (logkb.bundle/v1)

- **状态**: 已接受 (Accepted)
- **上下文**: 生产构建环境与现场诊断环境物理隔离。诊断端无源码仓库、无构建模型访问权。
- **决策**:
  - 必选交付格式为 `.tar.gz` 逻辑包，包含 `manifest.json`、分片 `cards/*.jsonl`、`vectors/*.jsonl`、`profiles/*.json`、`schemas/*.json` 及校验和。
  - 导出包已内含全部向量与源码证据片段，接收端导入时零模型调用。

## ADR-005: 数据库 Staging 与原子 Alias 切换

- **状态**: 已接受 (Accepted)
- **上下文**: 导入新知识库包时不能影响线上正在进行的排查查询。
- **决策**:
  - 导入先写入独立的 staging collection。
  - 校验通过后，使用 Qdrant alias 原子切换更新指向，并保留旧集合用于快速回滚。
