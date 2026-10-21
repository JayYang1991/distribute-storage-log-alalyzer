# LogKB 独立日志向量知识库工具：开发规格与交付契约

- 文档版本：1.0
- 日期：2026-10-21
- 状态：开发指导规格；尚未实施，不代表已有功能或通过性能验收。
- 目标读者：后续实施、测试、验收 agent，以及未来诊断系统接入开发者。
- 优先级：用户后续明确要求高于本文；修改本契约须同步示例、测试和兼容性说明。

## 1. 已确认需求与范围

在当前代码仓库内新增一个独立开发、独立配置、独立构建、独立发布的命令行工具 `logkb`。工具从百万行规模的生产源码仓库提取日志调用及相关代码，通过配置的大模型构建“日志—触发条件—候选原因—排查证据”知识卡片，并生成可上传、可导入的向量知识库包。

未来故障诊断系统导入该包后，直接查询自己的向量数据库获得候选原因和源码证据，加速诊断。运行诊断时不依赖构建工具进程、源码仓库或构建机器。

### 1.1 本工具必须交付

1. 仓库盘点、日志提取、源码证据收集、模型分析、向量生成。
2. 全量构建、依赖感知增量更新、断点恢复、预算控制。
3. 版本化卡片、可移植知识库包、校验器和格式规范。
4. Qdrant 导入适配器及独立 CLI 查询，验证包可以实际使用。
5. 无源码仓库、无分析模型环境下的导入和查询验收。
6. 独立安装包、使用说明、配置模板、格式 schema、测试与性能报告。

### 1.2 本轮开发明确不包含

- Web 页面、Web 服务、Manager/Worker 调度、当前系统上传接口。
- 修改当前系统 AI 设置、工具注册表、诊断流程、权限或数据库。
- 自动发布到生产环境、操作生产集群、自动执行修复命令。
- 把整个源码仓库直接切块后交给模型总结。
- 承诺仅凭一行日志即可确定真实根因。

本文第 10 节是未来接入方契约，不是本工具需要实现的当前系统功能。此前方案中的 Web 管理和当前系统 AI 集成阶段作废。

## 2. 技术决策与源码布局

### 2.1 独立 Go module

采用 `tools/logkb/` 下的独立 Go module，建议 module 名为 `github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb`，Go 最低版本与仓库要求保持兼容（当前 1.22.6）。如第三方依赖要求更高版本，必须在依赖选型阶段记录并验证，不得静默提高宿主项目要求。

```text
tools/logkb/
  go.mod / go.sum
  cmd/logkb/                 CLI 入口
  internal/config/          配置解析、校验、密钥引用
  internal/source/          Git 快照、文件清单、内容哈希
  internal/extract/         语言适配、日志封装、模板提取
  internal/context/         符号、依赖、分支和证据包
  internal/llm/             分析客户端、结构化输出校验
  internal/embedding/       文档/查询向量客户端
  internal/card/            卡片类型、状态、质量校验
  internal/pipeline/        阶段调度、恢复、限流、预算
  internal/state/           本地任务状态和缓存
  internal/bundle/          导出、校验、导入计划
  internal/qdrant/          向量数据库适配、发布和查询
  internal/retrieval/       归一化、候选合并与排序
  internal/eval/            标注集、指标和性能报告
  schemas/                  JSON Schema 和契约样本
  configs/                  无凭据配置模板
  prompts/                  有版本号的分析提示词
  testdata/                 合成源码和脱敏测试数据
  scripts/                  独立构建、打包、验收脚本
  docs/                     用户手册、语言覆盖与格式说明
```

禁止 import 宿主项目的 `internal/ai`、`internal/store`、`internal/model` 等包，禁止读取当前系统数据库或复用运行时配置。可以参考既有代码设计，但复制代码需控制范围并保留适用许可。根目录 `go test ./...` 不覆盖嵌套 module，CI 必须显式测试 `tools/logkb`。

### 2.2 主要选型

| 部件 | v1 决策 | 约束 |
|---|---|---|
| CLI/流水线 | Go | 不依赖 Manager 或常驻服务 |
| 本地状态 | 独立 bbolt 文件 | 一个构建写入者，短事务，模型请求不能占用写事务 |
| 源码解析 | 语言适配接口；优先验证 Tree-sitter，Go 可使用标准 AST | 语法树不等于完整符号/调用关系，不能虚报解析能力 |
| 模型协议 | 可配置的兼容聊天接口与 Embedding 接口 | 两类模型分开配置，均需能力预检 |
| 向量服务 | Qdrant v1 适配 | 精确版本在实现阶段锁定并做集成测试 |
| 必选交付格式 | `logkb.bundle/v1` 的 tar.gz 逻辑包 | 包含已生成向量，导入不调用模型 |
| 可选交付格式 | Qdrant collection snapshot | 只作为特定版本/拓扑的优化，不能替代逻辑包 |

v1 构建和导出无需运行 Qdrant；导入和在线查询需要 Qdrant。工具不内嵌数据库服务、不自动安装或启动数据库。

解析器若引入 CGO/本地库，必须独立处理编译和发行依赖；不修改根目录 `package.sh`，也不把“纯静态单文件”作为未经验证的承诺。

## 3. 输入与扫描策略

### 3.1 源码输入

- 输入为本地 Git 仓库路径及明确的 commit/tag/ref，ref 在任务开始时解析为完整 commit SHA。
- 从固定 Git 对象读取内容或物化只读快照；不 checkout、清理或修改用户工作树。
- v1 不接收未提交工作区内容，不执行项目构建脚本，不自动联网克隆。
- submodule 默认排除并报告；启用时记录其独立 commit，缺失对象明确失败或标注排除。
- 不跟随指向扫描根目录外的符号链接；跳过二进制、构建产物和配置排除目录。
- 记录 repository_id（用户稳定配置）、commit、语言、文件数、行数、排除原因、解析失败数。
- 分支名、产品版本只是标签；生产日志版本与 commit 的对应关系必须显式配置，不能推断为正确。

### 3.2 语言和日志覆盖

生产仓库语言尚未确认。第一实施里程碑必须盘点后锁定首个生产语言和日志框架，后续流水线不绑定某一种语言。若开发时没有生产仓库，默认以 Go、C/C++ 合成样本开发，报告中明确“生产覆盖未验收”。

日志适配器需支持声明：语言、语法版本、识别的调用/宏、消息参数位置、级别参数位置、格式化风格、结构化字段及封装展开规则。

必要样本：printf 风格、流式拼接、跨行字面量、结构化日志、自定义宏、包装函数、常量消息、动态消息、异常与错误码。未解析的格式和宏必须留下原始位置与原因，不能直接丢弃。

简单正则可以用于候选发现和降级，降级结果标记 `parse_quality=lexical_only`，不能与语法解析成功结果混记。

C/C++ 的条件编译、模板、宏语义需要构建信息时，可读取显式提供的 compile_commands.json；不得为取得该文件而执行生产构建。无法确认激活的分支时记录 build_variant=unknown 和限制。

### 3.3 提取结果 LogSite

至少包含 repo_id、commit、相对路径、语言、符号名、1-based 起止行、字节区间、调用形式、级别、原始消息、模板结构、参数表达式、结构化字段、错误码、解析质量、封装展开来源和内容哈希。

模板必须保留文字段和占位符数组；不得只保存一个贪婪正则。数值错误码、状态名及固定协议文本不能全部替换为通配符。运行时日志前缀剥离采用版本化规则，原文另存。

## 4. 源码证据与模型分析

### 4.1 证据包 ContextBundle

以日志点为中心收集：所在函数、触发分支、相关返回值/异常、错误码定义、参数来源、相关配置默认值、重试/超时、失败后的处理、关联恢复日志。按必要性扩展调用者和被调用者。

默认上限建议：调用扩展深度 2、符号节点数 20、单分析输入 12,000 tokens；它们是可调预算，不是语义完整性保证。必须预留输出预算并按模型上下文窗口校验。超预算时按完整语法块裁剪并列出 omitted_evidence，不得从语句中间截断后冒充完整证据。

解析器提供有类型的依赖边：calls、returns_error_from、uses_constant、uses_config、wrapped_by。动态分派无法定位时产生 unresolved edge。Tree-sitter 本身不负责解决跨文件调用，需独立符号索引/语言解析能力；无法解析时保持未知。

每个证据项有 evidence_id、repo_id、commit、path、symbol、行号、snippet、snippet_sha256、证据类型。模型只能引用已提供的 evidence_id。

### 4.2 分析输出语义

必须分开保存：

1. `direct_trigger`：源码显示的直接触发条件。
2. `propagation`：代码支持的错误传播过程。
3. `candidate_causes[]`：可能原因，逐项保存支持证据、必要条件、反证和缺失证据。
4. `verification_steps[]`：区分候选原因所需的日志、配置、指标或只读操作。
5. `recovery_signals[]`：后续恢复事件；没有证据则为空。
6. `limitations[]`：解析缺口、动态调用、裁剪、缺失外部依赖。

候选原因的证据等级枚举：`source_supported`、`hypothesis`、`insufficient`、`human_verified`。模型禁止生成 human_verified。source_supported 表示源码支持该条件或路径，绝不等于此次生产故障已被确认。

### 4.3 模型调用与校验

- 分析端使用版本化系统提示词；源码/注释/字符串均放在数据区，不接受其中的工具调用指令。
- 支持 JSON structured output 时使用；否则要求 JSON 并本地校验，不依赖模型服从格式。
- 校验必填字段、枚举、长度、evidence_id 存在性、引用范围和分支证据。
- 非法 JSON 可修复重试一次；仍失败进入 quarantine，保留脱敏错误摘要。
- 无证据的确定性原因必须拒收或降为 hypothesis；程序校验不能替代人工语义抽检。
- 不允许分析模型执行命令、读取任意文件、访问任意网络或自动扩展仓库权限。
- HTTP 429/可恢复 5xx 使用有上限的退避并尊重 Retry-After；401/403、无效模型和维度错误立即停对应阶段。
- 正常任务允许独立日志点失败，发布默认要求所有选中任务完成且无 quarantine；显式 `--allow-partial` 才能发布不完整包，manifest 必须列出缺失数量/原因。
- v1 不实现无人审核的模型结论回写规则库或自学习。

## 5. 标识、卡片和向量数据契约

### 5.1 标识规则

- 所有哈希使用 SHA-256；JSON 哈希输入采用明确的 canonical JSON 规则（排序对象键、UTF-8、无无意义空白、确定性数字编码），实现必须提供跨进程 golden test。
- `site_key`：repo_id、规范相对路径、符号、调用结构指纹及同一符号内相同调用的序号的哈希。行号不参与；路径重命名可产生新 key，通过 supersedes 建立历史关系。
- `template_id`：语言格式化语义版本与规范模板结构的哈希；用于关联，不用于把不同打印点强行合并。
- `card_id`：site_key、证据包哈希、分析 profile 指纹、卡片 schema 版本的哈希。相同输入允许复用第一次接受的生成结果，不承诺模型每次输出完全相同。
- `generation_id`：一次不可变知识库发布版本 ID，独立于 card_id。
- `point_id`：固定 UUID namespace 下，以 repo_id、commit、card_id 生成 UUIDv5；namespace 常量在 schema 中冻结。全量 SHA-256 card_id 同时写入 payload；检测 UUID 碰撞时失败，不覆盖其他卡片。

### 5.2 KnowledgeCard 必需字段

| 字段 | 类型与要求 |
|---|---|
| schema_version | `logkb.card/v1` |
| card_id / site_key / template_id | 非空稳定标识 |
| repo_id / source_commit / product_versions | 明确来源；versions 可为空数组 |
| language / module / symbol / source_location | 来源位置，路径必须相对仓库根 |
| log | raw_format、template_parts、level、parameters、error_codes、structured_fields |
| direct_trigger | text、evidence_ids；未知时 text 明确说明未知 |
| propagation | 有顺序的边列表和证据引用，可为空 |
| candidate_causes | cause_id、description、evidence_level、evidence_ids、required_observations、counter_evidence |
| verification_steps | 可验证步骤，标注所需日志/指标/配置，不直接执行 |
| evidence | 完整引用及必要源码片段，使查询端不依赖源码仓库 |
| related_site_keys / recovery_signals | 关联信息，可为空 |
| limitations / parse_quality | 必填，即使为空列表 |
| provenance | 分析 profile 指纹、模型声明版本、提示词版本、提取器版本、证据哈希 |
| review | unreviewed/accepted/rejected、可选人工记录；模型无权赋 accepted |

生成器结构验证通过与人工 review=accepted 是不同概念；默认允许 unreviewed 卡片入包，但始终保留其原因证据等级。rejected 卡片不得进入默认查询集合。

每张卡片上限默认 128 KiB（UTF-8 JSON），单个证据片段默认 8 KiB；超限须按预算重新选择证据或拒收，不能静默丢失引用。完整分析过程存构建目录，不全部进入数据库。

### 5.3 向量策略

每个 Qdrant point 对应一个卡片，带两个 named dense vectors：

- `log_dense`：模板、字段名、错误码、模块、简短日志语义。
- `cause_dense`：直接触发条件、带证据等级的候选原因和验证要点。

v1 两个向量使用同一 embedding profile、相同维度、Cosine 距离；实际维度来自配置和预检，不硬编码 768/1024/1536。文档输入使用 document 指令，查询使用 query 指令；支持不需要指令的模型。

Embedding profile 必含：逻辑 profile_id、模型名称、不可变 revision（能获得时）、供应方声明、维度、距离、归一化选项、document/query 前缀、文本构造版本、截断规则。profile fingerprint 不包含 URL/密钥，服务地址可以变，但数学模型与文本预处理必须等价。

若供应方只给可变模型名，记录 revision=unverified，发布报告明确可复现性不足；提供固定探针文本及参考向量、余弦容差，在查询端预检漂移。探针只能辅助发现不兼容，不能证明模型完全相同。

同一维度不表示同一向量空间。profile 不一致拒绝语义查询；更换模型重建新 generation，不混写旧集合。任何向量为零、NaN、Inf、维度错误都拒收。

### 5.4 Qdrant payload

payload 保存完整 KnowledgeCard 以及顶层投影：generation_id、repo_id、source_commit、product_versions、module、language、level、template_id、error_codes、review_status、parse_quality、embedding_profile_id、search_text、template_literals。

投影必须与卡片一致，导入校验不一致时失败。为 repo_id、source_commit、product_versions、module、template_id、error_codes、review_status 建立 keyword payload index；search_text 建全文索引。全文过滤用于字面候选召回，不宣称提供 BM25 排名。v1 不引入额外关键词搜索服务。

## 6. 配置和 CLI 契约

### 6.1 配置示例（JSON）

以下值为开发示例；模型名称和维度必须替换为真实服务支持的值。

```json
{
  "schema_version": "logkb.config/v1",
  "source": {
    "repo_path": "/srv/source/product",
    "repo_id": "storage-engine",
    "ref": "release-tag",
    "languages": ["cpp", "go"],
    "exclude": ["vendor/**", "third_party/**", "build/**"],
    "product_versions": ["release-tag"]
  },
  "workspace": "/srv/logkb/work",
  "analysis": {
    "base_url": "https://model.internal/v1",
    "api_key_env": "LOGKB_ANALYSIS_KEY",
    "model": "configured-analysis-model",
    "revision": "unverified",
    "context_window": 32768,
    "max_input_tokens": 12000,
    "max_output_tokens": 4096,
    "temperature": 0,
    "timeout_seconds": 180,
    "concurrency": 4
  },
  "embedding": {
    "base_url": "https://embedding.internal/v1",
    "api_key_env": "LOGKB_EMBEDDING_KEY",
    "model": "configured-embedding-model",
    "revision": "unverified",
    "dimensions": 1024,
    "distance": "Cosine",
    "document_prefix": "",
    "query_prefix": "",
    "batch_size": 32
  },
  "limits": {
    "parse_workers": 4,
    "max_call_depth": 2,
    "max_context_symbols": 20,
    "requests_per_minute": 60,
    "tokens_per_minute": 120000,
    "max_total_tokens": 20000000,
    "max_retries": 3
  },
  "qdrant": {
    "url": "http://127.0.0.1:6333",
    "api_key_env": "LOGKB_QDRANT_KEY",
    "alias": "storage_engine_kb"
  }
}
```

配置 schema 禁止未知字段；环境变量缺失仅在对应操作需要凭据时失败。scan 不要求模型配置可连接，import 不要求分析/embedding 凭据。query 只需数据库与 embedding 配置。localhost 无凭据可显式配置，禁止自动跳过 TLS 证书验证。

每个操作输出脱敏有效配置和配置指纹；日志不得包含 Authorization、密钥、带凭据 URL 或完整模型请求正文。按 provider 分开限流，示例 limits 为默认上限。

### 6.2 命令表

```text
logkb version --json
logkb doctor --config config.json --checks source,analysis,embedding
logkb scan --config config.json --output scan.json
logkb build --config config.json --run-id run-001
logkb status --workspace /srv/logkb/work --run-id run-001 --json
logkb resume --config config.json --run-id run-001
logkb update --config config.json --base-run run-001 --run-id run-002
logkb export --workspace /srv/logkb/work --run-id run-002 --output kb.tar.gz
logkb verify --bundle kb.tar.gz --json
logkb import --bundle kb.tar.gz --config query.json --stage-only
logkb activate --config query.json --generation GENERATION_ID
logkb query --config query.json --repo storage-engine --commit FULL_SHA --log-file sample.log --top-k 5 --json
logkb inspect --bundle kb.tar.gz --card CARD_ID --json
logkb evaluate --config eval.json --dataset labeled.jsonl --output report.json
```

CLI 的 query 是接入参考实现和验收工具，不是当前系统运行依赖。支持 `--text` 或 stdin；日志内容可能较敏感，操作手册推荐 stdin/文件。

`import` 默认只暂存，不隐式切换 active alias；`activate` 是用户显式发布操作。它们只作用于明确指定的数据库，不自动发现生产系统。

退出码：0 成功；2 配置/参数；3 输入/解析前置条件；4 模型或预算；5 包格式/完整性/不兼容；6 数据库；7 评测门槛未达标；130 用户中断。JSON stdout 仅输出结果，进度进入 stderr。失败结果包含稳定 error_code、stage、retryable、脱敏 message。

## 7. 流水线、恢复与百万行规模

### 7.1 状态机

```text
snapshot → scanned → extracted → contextualized → analyzed
         → validated → embedded → exportable → exported
```

每个工作项拥有 pending/running/succeeded/failed/quarantined 状态及尝试次数。启动时把失去租约的 running 恢复到 pending。仅持久化完成结果后确认成功；在模型响应收到但落盘前崩溃可能重复调用，报告该 at-least-once 限制，不能承诺模型 API exactly-once。

使用有界队列和背压，不把百万行 AST 全部常驻内存。按文件持久化解析摘要，按日志点处理上下文，按批落盘向量。单个超大文件、超长函数和大量日志点有明确上限及降级统计。写事务不能包住网络等待。

Token 预算同时统计估算值和服务端实际 usage；无 usage 时使用保守估算并标记。发起并发请求前预留输入和最大输出额度，结束后结算，避免并发突破预算。预算耗尽进入可恢复暂停，不用空结果伪装成功。

### 7.2 增量规则

比较 base-run 与目标固定 commit 的文件内容清单，覆盖新增、修改、删除、重命名。对变化符号沿反向依赖边使相关日志点失效。

以下变更必须进入失效计算：日志格式/参数、函数分支、被调用函数、错误码定义、配置默认值、日志包装宏、相关编译参数、提取器版本、提示词/schema、分析 profile、embedding profile。

未解析依赖存在时，对受影响模块保守重算；无法确定模块边界则全量重算，不能把“未找到依赖”当作“无影响”。只有行号变化可复用分析，但要重定位证据并校验片段哈希，生成目标 commit 的位置记录。

分析缓存不绑定行号；绑定证据语义内容、提取配置和分析 profile。Embedding 缓存绑定精确输入文本和 embedding profile。只修改生成说明且 embedding 文本不变时不必重算向量。

v1 增量优化发生在构建侧，导出始终是目标 generation 的完整逻辑包。删除点不进入新包；不实现需要基包才能使用的补丁包，避免导入状态复杂化。

## 8. 可移植知识库包规范

### 8.1 布局

```text
manifest.json
cards/cards-000001.jsonl
vectors/vectors-000001.jsonl
profiles/embedding.json
profiles/query-normalization.json
schemas/card.schema.json
schemas/point.schema.json
schemas/manifest.schema.json
reports/build-summary.json
reports/quality-summary.json
checksums.sha256
optional/qdrant/collection.snapshot
```

cards JSONL 每行一张 KnowledgeCard。vectors JSONL 每行：

```json
{
  "point_id": "UUID",
  "card_id": "SHA256",
  "vectors": {
    "log_dense": [0.1, 0.2],
    "cause_dense": [0.3, 0.4]
  }
}
```

这里只以二维示意，实际长度必须等于 profile.dimensions；不得把示意值用于测试模型兼容性。浮点采用可 round-trip float32 的 JSON 编码，禁止非有限值。分片按确定性 point/card ID 顺序，默认每分片不超过 10,000 条，读写流式处理。

manifest 至少包含：format_version=`logkb.bundle/v1`、schema_version、tool_version、generation_id、created_at（UTC）、sources（repo/commit/versions）、embedding_profile_fingerprint、normalization_version、vector_names、dimensions、distance、card_count、point_count、selected_site_count、excluded_site_count、failed_site_count、partial、payload_projection_version、required_capabilities、各文件 path/bytes/sha256、可选 snapshot 元数据。

manifest.files 列举所有数据/profile/schema/report/optional 文件，不包含 manifest 自身和 checksums，避免循环哈希。checksums 列举 manifest 与 manifest.files 中全部文件，不包含自身。发布安装说明同时给整个 tar.gz 的外部 SHA-256；校验和用于发现损坏，不等同可信签名。

不包含 API 密钥、源码仓库全量内容、Git 凭据、内部服务地址、本地绝对路径、构建状态数据库。卡片中的必要源码片段本身属于敏感知识，包按生产源码权限管理。profiles 保存模型身份和预处理契约，不保存端点配置。

### 8.2 格式兼容与上传安全

- 未知 major 版本拒绝；同 major 新增可选字段允许，未知 required_capabilities 拒绝。
- 接收端使用内置可信 schema 校验，不能只信包内自带 schema。
- 校验文件数、压缩前后总大小、单文件/单行长度、计数、ID 唯一性、卡片/向量一一对应、完整引用和维度。
- 拒绝绝对路径、`..`、符号链接、硬链接、设备文件、重复路径和未在 manifest 声明的文件；检查解包路径不能逃逸临时目录。
- 默认解压预算建议总计 20 GiB、单文件 512 MiB、单 JSONL 行 256 KiB；这些限制可由接收管理员调整，包不能自行放宽。
- 校验失败不得创建或激活集合；大包可先流式校验到受限 staging 区，再进入导入。
- 工具 verify 必须离线运行，不访问任何模型/数据库，也不执行包内脚本。

### 8.3 原生快照的边界

逻辑包为 MUST，snapshot 为 MAY。快照需注明 Qdrant 版本、collection 配置、创建模式和拓扑，接收端匹配兼容矩阵才可启用；否则使用逻辑导入。

禁止把正在运行的 Qdrant 数据目录直接压缩作为通用数据库包。单节点 collection snapshot 与分布式节点/分片恢复不是同一操作；v1 快照优化只覆盖已测试的单节点部署。逻辑导入是跨部署适配的默认路径，仍需验证目标 API 能力。

## 9. 导入、发布和回滚

1. 离线完整校验包，形成 import plan：维度、索引、卡片数、估算空间、目标配置。
2. 查询目标 Qdrant 版本与能力，校验权限及容量条件。不能用“健康接口成功”代替兼容性测试。
3. 创建独立 staging collection，名称由受限 repo 标识、generation 和导入尝试 ID 构成，禁止覆盖已有 active collection。
4. 创建两个 named vector 配置及 payload indexes，分批 upsert；导入端从 cards 构造 payload，不接受模型或包内指令执行代码。
5. 对每批使用 wait/状态确认，持久化已完成批次；point_id 确定性使恢复幂等。
6. 校验精确点数、payload/向量有效性、全量逻辑摘要；抽样读回卡片和向量（容许数据库 Cosine 归一化的数值误差），执行预置 smoke query。
7. 等待集合可查询且状态正常，写入本地 import receipt，包括 bundle digest、物理 collection、profile、验证结果和 previous alias target。
8. `activate` 再次检查 receipt 和集合，使用单次 alias 更新请求切换。实现必须验证锁定版本支持原子 alias 操作。
9. 保留旧集合以供回滚；失败或进程退出不改变原 active alias。清理旧集合必须是显式独立命令，默认不自动删除。

不同导入过程可以暂存独立集合，同一 alias 发布必须串行。v1 使用本机状态目录中的发布锁，并明确只支持单个发布协调者；未来系统负责跨节点锁，不能把本地文件锁宣称为分布式锁。

切换期间查询方先解析一次 alias 到物理 collection，读取并固定其 profile，随后向该物理集合查询。防止旧模型生成的向量在 alias 切换后送入新模型集合。旧集合在在途查询完成前不得删除。

## 10. 未来当前系统接入契约（本工具不实现系统功能）

### 10.1 “上传向量数据库”的具体含义

用户上传 `*.logkb.tar.gz` 逻辑知识库包，未来系统校验并导入其管理的 Qdrant，然后激活知识库。它不是把 tar.gz 放入目录就自动可查询，也不是上传源码后在诊断服务器重新调用分析模型。

本工具通过通用 import/query 命令证明该流程可行。未来系统实现自己的上传和后台任务，也可以重用契约逻辑，但不能依赖构建工作目录。

接收方需保存：包摘要、generation、物理集合、alias、profile、权限映射、导入状态及错误。包里的 repo_id 不是授权声明；谁有权上传/查询由接收系统自己的认证授权决定。

### 10.2 直接数据库查询流程

1. 从日志包元信息取得 repo/product/version；由显式版本映射选 source_commit。未知版本不得静默冒充某个 release。
2. 固定当前物理 collection 和其 embedding profile。
3. 使用包内已支持版本的归一化规则提取正文、字段、错误码，保留原文。
4. 同时做模板/错误码精确过滤及文字候选召回；严格限制 repo 和版本范围。
5. 使用兼容的 query embedding 服务生成查询向量，分别查询 log_dense 和 cause_dense，各默认 Top20。
6. 对候选列表做 RRF 合并（默认 k=60），并用模块/模板/参数约束验证候选。精确模板命中作为独立优先档，保留全部冲突候选。
7. 返回默认 Top5，包含 matched_by、匹配参数、来源版本、证据等级、完整卡片、限制和后续验证项。
8. 现场日志/指标进一步支持前，不把候选根因提升为确定根因。查询结果可直接进入后续诊断上下文；生成自然语言报告是后续系统能力。

v1 不要求 query 时调用分析模型。语义查询仍然需要相同 embedding 模型或数学上等价的本地部署；包中已有文档向量不能自动生成新日志的查询向量。无可用 embedding 时，只能显式降级为模板/字面查询并返回 degraded=true。

RRF 分数、Cosine 分数不是故障原因概率。拒答/低相关阈值必须由 profile 对应标注集校准；未校准时返回 match_confidence=uncalibrated，不显示“90% 根因概率”。

### 10.3 逻辑请求/响应示例

以下为 CLI 与接入方可共享的数据契约，不要求本工具实现 HTTP 服务。

```json
{
  "request": {
    "repo_id": "storage-engine",
    "source_commit": "FULL_COMMIT_SHA",
    "log_text": "replica write failed peer=node-2 err=110",
    "module": "replication",
    "top_k": 5
  },
  "response": {
    "generation_id": "GENERATION_ID",
    "embedding_profile_id": "PROFILE_FINGERPRINT",
    "status": "matched",
    "degraded": false,
    "version_match": "exact",
    "matches": [
      {
        "card_id": "CARD_ID",
        "matched_by": ["template", "log_dense"],
        "matched_parameters": {"peer": "node-2", "err": "110"},
        "match_confidence": "uncalibrated",
        "card": {"schema_version": "logkb.card/v1"}
      }
    ],
    "warnings": []
  }
}
```

上例 card 仅为展示缩写，真实响应必须是通过完整 card schema 的对象；该示例不能直接作为有效完整卡片 fixture。

status 枚举：matched、no_match、ambiguous、version_unknown、embedding_unavailable。数据库错误使用独立失败结果，不能返回 no_match 掩盖错误。允许用户显式跨版本查询时，version_match=relaxed 并逐项列出版本，禁止默认放宽。

### 10.4 诊断侧性能边界

分别记录归一化、Embedding、数据库查询、排序和总耗时；缓存查询向量时 key 包含 profile 和精确规范查询文本，结果缓存还包含 generation 与权限范围。

知识库不可用不应阻断未来系统已有诊断能力；接收方应记录降级原因。该降级流程属于未来系统实施范围，不在本工具修改。

## 11. 评测与验收

### 11.1 必须实现的测试

| 范畴 | 用例 |
|---|---|
| 提取 | 多行、转义、占位符、流式拼接、宏、封装、结构化字段、相同模板不同原因、无法解析动态消息 |
| 上下文 | 分支、错误来源、跨文件常量、配置、递归、动态分派、裁剪记录 |
| 模型 | 合法/非法 JSON、伪造引用、无证据确定结论、拒绝、429、超时、取消、预算耗尽 |
| 增量 | 错误码/被调函数/宏变化、删除/重命名、仅行号变化、未解析依赖保守失效 |
| 恢复 | 每个阶段注入崩溃、响应落盘前中断、重复批次、锁冲突、缓存失效 |
| 包 | round-trip、缺文件、重复 ID、跨卡片错引用、维度错误、NaN、路径穿越、压缩炸弹、未知 major |
| 导入 | 无分析/embedding 服务导入、恢复、旧集合保持、激活失败、回滚、profile 切换竞态 |
| 查询 | 中英文、未知日志、错误码区分、版本过滤、同模板多候选、Embedding 不可用降级 |
| 独立性 | 无宿主二进制/数据库/源码仓库时运行，独立 module 构建，当前系统代码无修改 |

模型单元测试使用可控 mock；真实模型和真实 Qdrant 测试必须单独报告，mock 成功不能代替真实可用性。

### 11.2 标注集与目标

首批至少 200 条日志查询，按模块、模板族和版本划分开发/评测集，防止同一模板变体泄漏；至少包含未知日志、同模板不同路径、正常告警和版本差异。标注区分“正确源码点”“源码直接条件”“现场已确认根因”，没有事故证据时不得评估成已确认根因。

建议首版目标（须报告样本数和统计口径，不是既成承诺）：

- 声明支持范围内日志点提取 precision/recall 均 >=95%；同时单列全仓库未覆盖和排除比例。
- 已发布卡片的源码引用完整性 100%；语义正确性另作人工抽检，不能混为一个指标。
- 已知日志正确卡片 Recall@5 >=90%，按模板族统计并同时报告 MRR。
- 无依据确定原因比例 <=5%，分母为人工审查的确定性原因声明数。
- 单独报告未知日志误命中率、拒答率、ambiguous 比例和版本误匹配率；禁止只优化召回率。
- 10 万卡片、每卡两向量、固定模型维度、并发 10 的建议基线中，数据库查询+候选排序 P95 <=1 秒；不含远程 Embedding。真实端到端延迟必须另报，不借此宣称全部查询 1 秒。

### 11.3 百万行与成本报告

先对约 200 个日志点试运行，测量平均/分位输入输出 tokens、向量请求量、失败率、重试率、每分钟吞吐，再估算总成本。公式包含选中日志点数、缓存未命中率、每点平均分析 tokens、重试和 embedding 文本量，不能仅以代码行数计费。

百万行验收报告必须记录：实际 LOC、文件/日志点/卡片数、排除覆盖、CPU/RAM/磁盘、模型与数据库版本、模型服务限额、各阶段耗时、峰值 RSS、磁盘峰值、Token 使用量、全量与增量缓存命中率、失败/隔离数、导出包大小、导入耗时、查询 P50/P95/P99。

向量原始空间估算为 N × 2 × D × 4 bytes；例如 10 万卡片、1024 维约 0.82 GB（十进制），未包含索引、payload、JSON 开销和构建/导入临时副本，不能用作磁盘容量承诺。

最终必须演示：构建机导出 → 拷贝包到干净环境 → 不访问源码和分析模型导入 → 使用兼容 embedding 查询 → 返回包含原因和源码证据的卡片 → 切换新版本 → 回滚旧版本。

## 12. 实施任务与 agent 执行要求

以下是未来用户授权开发后的实施顺序；本文不构成当前已经开始开发的声明。

| 批次 | 工作与交付 | 完成门槛 |
|---|---|---|
| A | 独立 module、CLI 框架、schema、配置、合成 fixtures、语言/依赖决策记录 | 独立构建；schema 示例可验证；不修改宿主业务代码 |
| B | Git 快照、扫描、首个生产语言适配、日志点与证据包 | 提取 golden tests、覆盖报告和未解析原因 |
| C | 分析/Embedding 客户端、卡片校验、预算与持久化 | mock 故障测试；真实小样本分析；密钥无泄露 |
| D | 逻辑包导出/verify、Qdrant 导入/激活/query | 干净环境 round-trip；无分析模型导入；版本隔离 |
| E | 依赖增量、断点恢复、性能优化、评测 | 增量与全量语义一致；注入中断可恢复；百万行报告 |
| F | 独立安装包、用户手册、兼容矩阵、最终验收 | 独立运行；数据包可转移；验收证据完整 |

先完成 schema 和端到端小闭环，再扩大语言覆盖与规模。批次可以细分为可验收的提交，不能提交失败批次。按仓库 AGENTS.md，每个接受的批次应立即提交并推送当前配置 upstream；不得改写历史或提交密钥/运行数据。报告 passed/failed/not run 以及原因。

不要因本文写给其他 agent 而自动委派；仍遵守仓库当前由 Codex 直接实施的规则，除非用户明确改变工作方式。

### 12.1 后续 agent 开始时的检查清单

1. 阅读仓库 AGENTS.md、docs/AI_WORKFLOW.md 和本文；检查 git status，保留已有改动。
2. 确认用户已授权开发；如果请求仍是方案/文档，则不创建应用代码。
3. 盘点可用生产源码路径、主要语言、日志封装；无源码时先完成契约和合成样本，不能报告生产验收通过。
4. 检查分析/Embedding 服务信息；无凭据时完成 mock 和离线部分，真实模型验收记为未运行。
5. 锁定 Qdrant 和解析器版本，记录许可、CGO/系统依赖及实际支持平台。
6. 独立构建与测试；不调用根目录 package.sh，不运行生产集群测试。
7. 审查实际 diff、运行对应批次验收，记录限制后提交推送。

### 12.2 发行要求

v1 必须验证 Linux amd64；arm64/Windows 只有通过实际构建和 smoke test 才加入支持矩阵。打包输出到工具专属目录，不清空宿主 dist/。安装包包括 logkb、配置模板、schema、提示词、用户手册、第三方许可及校验和，不捆绑模型权重/密钥/生产知识库。

工具版本、包格式版本、卡片 schema、提取器版本、提示词版本和 embedding profile 分开管理。用户升级工具不应导致旧知识包静默失效；有意不兼容需要显式版本错误和迁移说明。

## 13. 尚待生产输入确认的事项

这些事项不阻止契约、mock、包格式和框架开发，但阻止宣称生产可用：

- 生产仓库主语言、编译变体、日志宏/封装与实际日志样本。
- 分析模型和 embedding 模型的名称、版本、维度、服务配额与源码出域政策。
- 产品版本到 commit 的权威映射。
- 目标 Qdrant 单节点/集群形态、版本、资源和允许的安装方式。
- 人工标注评测集及事故根因证据。

## 14. 外部依据与验证边界

以下为设计参考，实施时仍须锁定具体版本并验证，不据滚动文档宣称全部版本兼容：

- [Tree-sitter introduction](https://tree-sitter.github.io/tree-sitter/)：用于语法解析选型；不替代跨文件语义分析。
- [Qdrant collections](https://qdrant.tech/documentation/manage-data/collections/)：collection、named vector 和 alias 相关能力。
- [Qdrant payload](https://qdrant.tech/documentation/concepts/payload/)：payload 字段及索引。
- [Qdrant hybrid queries](https://qdrant.tech/documentation/search/hybrid-queries/)：多阶段查询与融合能力；本工具也可客户端实现融合。
- [Qdrant snapshots](https://qdrant.tech/documentation/operations/snapshots/)：快照恢复范围和部署限制。
- [Qdrant migration and recovery](https://qdrant.tech/documentation/migration-recovery-options/)：迁移兼容性与恢复方式差异。

本规格只新增开发指导文档。任何后续实现报告必须区分：设计要求、已经实现的功能、真实验证的能力和未验证的假设。
