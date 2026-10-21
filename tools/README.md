# 故障匹配特征规则与误报过滤转换工具 (Rule Converter)

本目录提供将各类外部/自定义诊断规则配置（例如包含 `rules` 的故障特征定义与包含 `settings.unmatched_log_exclude_patterns` 的消噪白名单配置）提取并转换为**系统 Web 界面可直接导入的 CSV / JSON 规则库文件**的工具。

---

## 🌟 核心特性与支持格式

1. **故障诊断规则库转换 (`rules`)**：
   - 支持 `id` / `name`：规则唯一标识与展示名称。
   - 支持 `patterns`：多特征模式与具名正则捕获（如 `(?P<var>\d+)`、大小写忽略等）。
   - 支持 `conclusion` 智能占位符替换：
     - `{var_raw}` -> 转换为 `${var}` 原始捕获文本；
     - `{var}` -> 自动关联 `mappings` 字典转换为 `${map:var}` 自然语言语义。
   - 支持多维/单维映射字典解析与运维排查建议（`suggestion`）自动提炼。
   - 智能推断架构分层（`layer`: 1物理层 ~ 5业务层）与根因/症状角色（`role`: origin / symptom）。

2. **🚫 误报与假告警过滤规则库转换 (`settings.unmatched_log_exclude_patterns`)**：
   - 提取原始 JSON 中 `settings.unmatched_log_exclude_patterns` 列表中的海量良性日志、驱动抑制打印、非故障警告排除模式。
   - **组件智能识别**：自动从 `settings.unmatched_log_filter_pattern`（如 `\[INDEX\]`、`\[BLOCK\]`）中提取所属组件分类。
   - **免检原因提炼**：通过模式前缀函数名（如 `GetGCPlogsFromPriMultiList`）自动生成直观的规则说明：`[INDEX] 过滤已知良性误报与抑制打印日志: GetGCPlogsFromPriMultiList`。
   - 生成符合系统消噪引擎标准的 `AINoiseRule` 格式（`pattern,match_type,file_path_pattern,storage_type,reason,enabled`）。

3. **双目标智能输出**：
   - 当输入文件同时包含诊断规则与误报过滤规则时，默认同时生成主诊断规则文件（如 `rules.csv`）及误报过滤规则文件（如 `rules_noise.csv`）。
   - 支持按需指定仅转换诊断规则（`-t diagnose`）或仅转换误报过滤规则（`-t noise`）。

4. **双语言原生实现**：
   - 提供 **Python 版本 (`tools/convert_rules.py`)** 与 **Go 原生版本 (`tools/convert_rules.go`)**，命令行接口与转换输出 100% 对齐。

---

## 快速使用

### 方式一：使用 Python 脚本（推荐）

```bash
# 1. 基础转换（同时生成 rules.csv 与 rules_noise.csv）
python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -o testdata/rules.csv

# 2. 仅转换误报与假告警过滤规则 (Noise Shield 白名单)
python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -t noise -o testdata/noise_rules.csv

# 3. 指定组件分类与输出格式为 JSON
python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -s INDEX --format json
```

### 方式二：使用 Go 原生程序（免 Python 环境）

```bash
# 1. 直接通过 go run 运行
go run tools/convert_rules.go -i testdata/test_diagnose_and_noise_rules.json -o testdata/rules.csv

# 2. 编译为独立二进制执行
go build -o bin/convert_rules tools/convert_rules.go
./bin/convert_rules -i testdata/test_diagnose_and_noise_rules.json -t noise -o testdata/noise_rules.csv
```

---

## 命令行参数一览

| 参数 | 全称 | 说明 | 默认值 |
| :--- | :--- | :--- | :--- |
| `-i` | `--input` | **必填**。待转换的规则 JSON 文件路径 | 无 |
| `-o` | `--output` | 输出目标文件路径 | 输入文件名同路径 `.csv` |
| `-on` | `--noise-output` | 误报过滤规则专门输出路径 | 自动附加 `_noise` 后缀 |
| `-t` | `--type` | 转换模式：`all` (全部转换), `diagnose` (仅诊断规则), `noise` (仅误报过滤规则) | `all` |
| `-s` | `--storage-type` | 指定适用的组件分类（如 `BLOCK`, `INDEX`, `Generic`，留空自动推断） | 自动推断 |
| `-f` | `--file-pattern` | 匹配的目标日志文件路径通配符（如 `*` 或 `*.log`） | `*` (全部日志) |
| `--noise-match-type` | `--noise-match-type` | 误报规则匹配类型 (`regex`, `exact`, `contains`, `prefix`, `normalized`) | `regex` |
| `--format` | `--format` | 导出文件格式（`csv` 或 `json`） | `csv` |
| `--no-bom` | `--no-bom` | 是否禁用 UTF-8 BOM（默认添加 BOM，保证在 Windows Excel 打开中文不乱码） | 添加 BOM |
| `-v` | `--verbose` | 打印详细调试与样例信息 | 关闭 |

---

## Web 界面导入指南

### 1. 导入故障特征诊断规则
1. 打开系统 Web 界面，点击左侧导航栏中的 **【规则管理】**（Fault Rules）。
2. 点击页面右上角的 **【📥 导入规则 (CSV / JSON)】** 按钮。
3. 选择生成的 `rules.csv`（或 `rules.json`）文件，系统将自动校验正则有效性并增量合并生效。

### 2. 导入误报与假告警过滤规则
1. 打开系统 Web 界面，点击进入 **【🚫 误报与假告警过滤日志库 (Noise Shield 白名单)】** 模块。
2. 点击顶部的 **【📤 批量导入规则】** 按钮。
3. 方式 A（标准导入）：选择生成的 `rules_noise.csv` 文件。
4. 方式 B（原生兼容）：亦可**直接选择上传原始配置 JSON 文件**，系统消噪导入接口已具备原生自适应解析能力，将自动提取 `settings.unmatched_log_exclude_patterns` 并完成入库！
5. 导入成功后，消噪引擎即刻刷新全局白名单索引，后续诊断与单日志文件推演时自动过滤对应的良性日志噪声。

---

# Linux perf 性能分析与调用栈火焰图生成工具 (perf_flamegraph.py)

本目录提供面向 Linux `perf` 工具采样文件的独立解析与交互式火焰图生成工具 [`tools/perf_flamegraph.py`](file:///home/jackwillsion386/distribute-storage-log-alalyzer/tools/perf_flamegraph.py)。

## 🌟 核心特性
- **支持多种格式输入**：
  1. `perf script` 导出的多行采样调用栈文本（自动识别进程名并完成 Root-to-Leaf 调用链逆序重构）；
  2. Brendan Gregg `stackcollapse` 折叠栈文本（格式如 `swapper;start_kernel;default_idle 500`）。
- **支持多种格式输出**：
  1. **标准 JSON 格式**：输出符合系统图表渲染规范的 `FlameGraphNode` 层级树与 Top 20 热点函数；
  2. **自包含交互式 HTML 火焰图**：无需依赖外部网络或第三方库，双击 HTML 即可在浏览器中交互式缩放下钻（Click-to-Zoom）、实时符号搜索过滤、Tooltip 提示以及查看 Top 20 热点函数排行。

## 快速使用示例

```bash
# 1. 导出 Flame Graph JSON 数据
python3 tools/perf_flamegraph.py perf.script -o flamegraph.json

# 2. 生成自包含离线交互式 HTML 火焰图（直接双击浏览器查看）
python3 tools/perf_flamegraph.py perf.script --html -o flamegraph.html

# 3. 将折叠栈转换为交互式 HTML 火焰图
python3 tools/perf_flamegraph.py folded_stacks.txt --html -o flamegraph.html
```

---

# 🧠 LogKB 独立日志向量知识库工具 (`tools/logkb`)

`tools/logkb/` 是一个完全独立的 Go 模块，用于从生产源码中自动扫描提取日志调用点，借助大模型构建结构化的“日志—触发条件—候选原因—排查证据”知识卡片，并生成可移植的向量知识库包 (`logkb.bundle/v1`)。

详细跨平台部署与使用指南参见：
- [LogKB 跨平台使用手册 (Linux / Windows / macOS / 离线环境)](file:///home/jayyang/code/distribute-storage-log-alalyzer/tools/logkb/docs/USER_GUIDE.md)
- [LogKB 兼容性矩阵 (OS, Qdrant, Model API)](file:///home/jayyang/code/distribute-storage-log-alalyzer/tools/logkb/docs/COMPATIBILITY_MATRIX.md)
- [LogKB 开发规格与交付契约](file:///home/jayyang/code/distribute-storage-log-alalyzer/docs/LOGKB_DEVELOPMENT_SPEC.md)

