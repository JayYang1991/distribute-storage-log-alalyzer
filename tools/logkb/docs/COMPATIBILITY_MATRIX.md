# LogKB 兼容性矩阵 (Compatibility Matrix)

本文档列出 `logkb` 独立工具与操作系统、运行环境、依赖模型及向量数据库的兼容性支持范围。

## 1. 运行平台支持

| 操作系统 / 架构 | 支持等级 | 编译方式 | 验证状态 |
|---|---|---|---|
| **Linux amd64** | **一级核心支持 (Tier 1)** | 纯 Go 静态编译 | 本机验证通过 |
| **Linux arm64** | 二级支持 (Tier 2) | Go 交叉编译 | 架构支持 |
| **macOS (Darwin) arm64/amd64** | 二级支持 (Tier 2) | Go 原生编译 | 架构支持 |
| **Windows amd64** | 二级支持 (Tier 2) | Go 原生编译 | 路径规范适配通过 |

## 2. 运行时与依赖服务

### 2.1 Go 编译器与运行时
- **最低版本**: `Go 1.22.6`
- **建议版本**: `Go 1.22.6+`
- **CGO 依赖**: 默认不强制依赖 CGO；标准库 AST 解析完全纯 Go。

### 2.2 向量数据库 (Qdrant) 与免库模式
- **支持版本**: `Qdrant v1.8.x ~ v1.12.x`
- **免库离线模式**: 全面支持 `--bundle` 直接检索与离线评测，内置基于纯 Go 的余弦相似度计算与词法降级检索，无需任何 Qdrant 容器即可独立运行。
- **API 接口**: HTTP REST API（兼容 v1 集合、Named Vectors 与原子 Alias 更新）
- **向量空间**: Cosine 距离，双命名密集向量 (`log_dense`, `cause_dense`)
- **部署形态**: 支持本地 Docker 单节点、远程单节点、高可用集群实例以及本地 JSON 存储副本。

### 2.3 大模型与 Embedding 服务
- **分析大模型 (Analysis LLM)**:
  - 协议：OpenAI 兼容 `/v1/chat/completions` REST 规范
  - 兼容供应方：OpenAI (GPT-4o), Azure OpenAI, Ollama, vLLM, DeepSeek, Qwen，以及离线自测 Mock 引擎 (`mock://llm`)
  - 结构化输出支持：原生 JSON 模式或严格系统提示词约束。
- **Embedding 模型**:
  - 协议：OpenAI 兼容 `/v1/embeddings` REST 规范，以及离线自测 Mock 引擎 (`mock://embed`)
  - 推荐维度：1536 (text-embedding-3-small) / 1024 / 768 / 自定义维度
  - 约束：单位模长归一化、拒绝 NaN/Inf 及零向量。

## 3. 语言与源码语法支持

| 语言 | 解析引擎 | 支持语法特征 | 质量等级标记 |
|---|---|---|---|
| **Go** | 官方 `go/parser` & `go/ast` | 提取宿主函数符号（含 Receiver 如 `*Controller.Sync`）、Printf 格式化、`slog`/`zap`/`console`/自定义 Logger、`if err != nil` 分支与 Callee 被调函数追踪、常量与错误码 | `full_ast` |
| **C / C++** | 正则与作用域上下文解析器 | 跟踪大括号深度提取外层函数、多行宏参数聚合还原、`STORAGE_LOG` / `LOG` 宏、`LOG_STREAM <<` 流式输出、错误码返回值 | `partial_ast` / `lexical_only` |
