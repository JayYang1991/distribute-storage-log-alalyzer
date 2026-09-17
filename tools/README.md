# 故障匹配特征规则转换工具 (Rule Converter)

本目录提供将各类外部/自定义诊断规则配置（例如 `testdata/test_diagnose_rules.json`）提取并转换为**系统 Web 界面可直接导入的 CSV / JSON 规则库文件**的工具。

---

## 支持的输入格式

支持类似 `testdata/test_diagnose_rules.json` 的标准诊断规则配置，包含：
- `id` / `name`：规则唯一标识与展示名称。
- `patterns`：一个或多个匹配特征模式（支持具名正则捕获如 `(?P<var>\d+)`、大小写忽略等）。
- `conclusion`：诊断结论模板，支持：
  - `{var_raw}`：引用捕获变量的原始文本。
  - `{var}`：自动关联 `mappings` 转换为自然语言语义；若未配置映射则自动作为原始文本替换。
- `severity`：严重级别（自动标准化为 `FATAL` / `CRITICAL` / `WARNING` / `INFO`）。
- `mappings`：多维/单维映射字典，支持精确值映射及 `__default__` 兜底说明。

---

## 快速使用

本工具同时提供 **Python 版本** 与 **Go 语言原生版本**，功能完全对等，任选其一即可：

### 方式一：使用 Python 脚本（推荐）

```bash
# 1. 基础转换（默认输出同名 .csv 文件）
python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -o testdata/test_diagnose_rules.csv

# 2. 指定所属存储组件分类（如 BLOCK / Ceph / MinIO，留空则自动智能推断）
python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -s BLOCK

# 3. 导出为平台可直接导入的 JSON 格式
python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -o testdata/rules.json --format json
```

### 方式二：使用 Go 原生程序（免 Python 环境）

```bash
# 1. 直接通过 go run 运行
go run tools/convert_rules.go -i testdata/test_diagnose_rules.json -o testdata/test_diagnose_rules.csv

# 2. 编译为独立二进制执行
go build -o bin/convert_rules tools/convert_rules.go
./bin/convert_rules -i testdata/test_diagnose_rules.json -s BLOCK
```

---

## 命令行参数一览

| 参数 | 全称 | 说明 | 默认值 |
| :--- | :--- | :--- | :--- |
| `-i` | `--input` | **必填**。待转换的规则 JSON 文件路径 | 无 |
| `-o` | `--output` | 输出目标文件路径 | 输入文件名同路径 `.csv` |
| `-s` | `--storage-type` | 指定适用的存储组件（如 `BLOCK`, `Ceph`, `Generic`） | 自动推断 |
| `-f` | `--file-pattern` | 匹配的目标日志文件路径模式（如 `*` 或 `*.log`） | `*` (全部日志) |
| `--format` | `--format` | 导出文件格式（`csv` 或 `json`） | `csv` |
| `--no-bom` | `--no-bom` | 是否禁用 UTF-8 BOM（默认添加 BOM，保证在 Windows Excel 打开中文不乱码） | 添加 BOM |
| `-v` | `--verbose` | 打印详细调试与样例信息 | 关闭 |

---

## Web 界面导入步骤

1. 打开分布式存储日志分析系统 Web 界面。
2. 在左侧导航栏中点击进入 **【规则管理】**（Fault Rules）。
3. 点击页面右上角的 **【📥 导入规则 (CSV / JSON)】** 按钮。
4. 在弹出的文件选择框中，选中由本工具生成的 `.csv` 或 `.json` 文件。
5. 系统将自动执行：
   - 表头兼容解析与 UTF-8 / GBK 编码自适应。
   - 正则表达式语法有效性校验。
   - 规则去重与增量更新合并。
6. 导入成功后，新规则即刻加入特征匹配库，并在后续上传诊断压缩包时自动生效！
