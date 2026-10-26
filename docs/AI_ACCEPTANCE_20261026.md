# AI 功能真实环境验收记录（2026-10-26）

本记录覆盖本次通过模拟浏览器执行的 AI 流程、真实 Windows OpenCode 调用、修复及验收边界。截图为实际界面，不是示意图。完整逐步操作说明另见 [用户使用指导](USER_GUIDE.md)。

## 环境与可复现数据

- 服务地址：`http://127.0.0.1:19080/`。WSL Ubuntu 全新目录 `/home/jayyang/distlog-ai-acceptance-20261026`，空数据库启动，Manager 19080、Worker 19081，均为 systemd 用户服务 `distlog-ai-manager` / `distlog-ai-worker`。
- 原 19080 安装已停止、禁用并移至备份目录 `distlog-fresh-20261025-backup-000624`；未复用其数据库。新安装数据在后续修复部署时保留。未删除其他端口的独立实例。
- Windows 安装目录：`C:/Users/jayyang/dist-log-agent-ai-20261026`。执行环境 `runtime-66566a34e5b8c32c`，执行器 `opencode`，原生 OpenCode 1.19.3，最大并发 4。实际成功验收模型为 `opencode/deepseek-v4.1-flash-free`。
- 系统模型通过执行客户端代理；个人配置继承系统配置。OpenCode 默认数据目录存在旧数据库结构问题，保留原数据，使用独立 `XDG_DATA_HOME` 运行；没有删除用户模型数据或索取密钥。
- 两个合成归档 A/B 分别为 `arc_1792944925327066611`、`arc_1792944925338825303`。两包文件结构相同，用不同会话代号检验隔离；每包含 node-a、node-b 两份同名 `var/log/storage.log`（各 180 行，各 11 ERROR、5 WARN）、iostat、perf 和 CSV。错误物理行 56–66，时间 10:00:55–10:01:05。
- 本轮模拟浏览器上传文件时其渲染器多次崩溃，未据此判定为应用上传缺陷；验收数据改经真实上传 API 导入，后续功能通过浏览器操作。浏览器文件选择器上传这一环节没有获得通过证据。

## 功能验收矩阵

| 功能 | 实际操作及结果 | 结果 |
| --- | --- | --- |
| 执行环境 | 新客户端自动注册、审批、在线；识别 OpenCode 版本；真实模型测试返回 OK | 通过（客户端构建限制见下文） |
| 模型配置 | 系统配置、个人继承、配置探测与保存；切换配置范围期间禁用未就绪表单 | 通过 |
| 归档 Copilot 记忆 | A 记住 ALPHA，B 记住 BETA；关闭重开及服务重启后各自恢复 | 通过 |
| 不同入口隔离 | 智能诊断中心不出现归档 Copilot 会话；A/B 历史分别保存 | 通过 |
| 同名文件选择 | 自然语言查找 storage.log，先返回 node-a/node-b 完整目录供选择 | 通过 |
| perf 导航 | 对话提议 node-a/perf.txt，点击打开真实火焰图，1000 样本 | 通过 |
| iostat 导航 | 明确指定 node-b，打开 node-b/var/log/iostat.log，60 点 | 通过 |
| 定位单文件分析 | Copilot 按指定完整路径打开 NODE-B 分析窗口；仅打开时未自动开始分析 | 通过 |
| 单文件 AI 分析 | 全文件扫描 180 行、16 条 WARN/ERROR、2 聚类，真实模型完成报告 | 通过，保留引用核验警告 |
| 时间窗口 | 限定 10:00:55–10:01:05，扫描 180 行、匹配 11 条、1 聚类；不把扫描量误当命中量 | 通过 |
| 下钻配置 | 默认跨节点下钻开启、最大 2 跳；模型可按需使用工具 | 配置与基础流程通过；本轮未强制产生跨节点下钻 |
| 开始、重试、取消 | Copilot 保持打开时操作单文件模态框；取消显示中性状态 | 通过 |
| 单文件追问记忆 | node-a 提问后保存 1 轮；node-b 同名文件为 0 轮；回 node-a 恢复其内容 | 通过 |
| 单文件复盘导出 | 浏览器下载 Markdown，核验完整路径与本文件对话；修复后不再带入归档评分/RCA | 通过 |
| 归档 AI RCA | 真实模型完成推演；加入有界原始 ERROR/WARN 模式，避免只看规则或 iostat | 通过 |
| 诊断 Copilot | 明确只问 ERROR/WARN 次数，回答 22/10 并标注有界采样，而非重新生成 RCA | 通过 |
| Agent AI 生成与审核 | 字段存在性检查角色生成、独立审核通过、回填并保存第三位专家 | 通过 |
| Skill AI 生成与审核 | 首轮审核提出问题，重写后第二轮通过；回填、保存并共享给存储专家 | 通过 |
| 配置并发保护 | 旧窗口保存收到 409，不覆盖远端专家/Skill；中文提示保留草稿并说明恢复方法 | 通过 |
| 自建多 Agent 小队 | 专家编写、队长审核与交付；5 个任务节点全部完成，7 条验收标准全部通过 | 通过 |
| SRE 多 Agent | 专家取证、SRE 独立复核、综合结论；3 个节点完成、24/24 权威证据 | 通过 |
| 因果黑板与记忆 | 2 条事件、1 项待证假设，持久化执行记忆可查看；未知信息未强行确诊 | 通过 |
| 执行审计与清理 | SRE 2 轮、小队 4 轮均 succeeded/cleaned；界面显示 100% 已安全回收 | 通过 |

“通过”代表上述具体样本及步骤，不代表任意自然语言或模型都能保证给出正确结论。模型引用不符合证据范围时仍明确警告，没有关闭校验来获得通过结果。自由格式的复杂角色设计曾被审核拒绝或超时，最终验收使用了输入、输出与责任边界明确的角色；未将拒绝伪装成审核成功。专家人工线索注入、所有导出格式和所有下钻组合未逐一实测。

## 多 Agent 任务证据

- 自建小队：`squad-mvok86j9-8i1ym6`，任务 `task-b973a2536ec3be603ebb154fa1f43a7a`。存储专家与 SRE 队长通过 Windows OpenCode 执行，完成三项只读排查建议的交付与逐项验收；4 个执行轮次均已清理。
- SRE：`dia-f306613c1f176f5e8975bd9ed2214f85`。组件专家及 SRE 通过平台只读日志工具分别确认两个完整路径各 11 条错误，并引用物理行 56–66。supported 仅表示日志事实成立，磁盘写延迟的根因假设仍缺少指标与设备健康证据。
- 额度耗尽时期旧任务保留失败记录。恢复额度后先真实探测，再重新发起以上任务；未修改旧记录伪造成功。

## 本轮修复

| 提交 | 问题与修复 |
| --- | --- |
| 4e0f6a7 | 配置范围异步加载覆盖当前表单；加入加载序号保护与就绪状态 |
| f38f1f2 | 推理模型缺少 think 开标签、审核 issues 为对象时解析失败；规范化响应并保留拒绝意见，提示实际工具与运行期输入 |
| c621d84 | 诊断 Copilot 当前问题被旧装配内容覆盖；修正实际发送问题/历史，RCA 增补原始异常、跨文件计数及指标来源，取消零规则等同健康的表述 |
| 44e6d09 | Copilot 面板遮住新开的分析窗口；修正模态框层级 |
| 727f035 | 任务预检额外调用模型，额度耗尽时长时间等待；预检改为确定性检查；取消分析改为中性提示 |
| 4063635 | 复核请求错误地指向 SRE/root 综合任务；只允许有资格的组件任务接收复核，缺失输入保留 unknowns |
| 6016061 | 并发配置冲突只显示原始错误；提供不覆盖远端且保留本地草稿的说明 |
| 85c5705 | 单文件复盘错误携带归档健康评分及“确诊”；限定当前文件范围，归档推测注明需要核验 |
| 2876cdd、4a90896 | 修正测试中单 CPU 预算预期及提示词子串误判；未降低性能阈值 |
| c804960 | 增加使用已有受信任证书的 Windows 发布签名脚本及故障定位文档 |

## 自动化检查与运行边界

- 聚焦 AI、诊断、执行客户端、Manager、Web 回归及严格 JavaScript 检查通过；新增导出范围、当前任务解析、配置冲突等回归通过。
- 普通全量测试与 `go test -p 1 ./... -count=1` 在当前机器负载下未通过 iostat 280 MB/s 门槛（串行一次为 247.09 MB/s）。单 CPU 并行全量测试另有一次冷解析 856.98ms，门槛 850ms。没有修改阈值或跳过断言。
- 最终 `taskset -c 0 go test -p 1 ./... -count=1` 全量检查通过（包含新导出回归）。远端火焰图改动合并后另跑其专用回归与 Web 测试通过。该结果不能替代普通调度下性能 SLA 仍有波动的说明。
- 远端同时新增 `add2af0` 火焰图性能修复，已普通合并保留；新增火焰图切换回归、严格 JS 检查与 Web 测试通过。没有强推 main 历史。
- 最新程序已构建并部署到本次全新安装目录，Manager/Worker 均使用该目录二进制。GitHub Actions 发布结果按用户要求不核验。

### Windows 新构建签名限制

新编译客户端被 Windows Code Integrity 事件 3077 拦截：不满足 Enterprise signing level；系统启用 Smart App Control。新旧 EXE 均未签名，且均无 Zone.Identifier，旧构建可运行、新构建受阻，与当前系统对不同二进制的信任判定有关；没有证据表明是客户端 AI 协议故障。系统没有可用受信任代码签名证书。

本轮在全新 Windows 目录安装并实际运行的是此前获系统允许运行、协议兼容的构建（源码版本 2324ee3）。因此：**AI 核心流程通过真实 Windows OpenCode 验证，但最新未签名 Windows 构建的直接运行仍未通过。** 未关闭安全功能、未更改企业策略、未安装自签根证书或绕过拦截。

新增 [Windows 信任与签名说明](AGENT_CLI_WINDOWS_TRUST.md) 和 `tools/sign_agent_cli_windows.ps1`，支持已有受信任 CA 身份签名并更新 ZIP/校验和。脚本 AST 语法检查通过；实际签名未执行（无证书，且 UNC 未签名脚本受执行策略限制）。发布签名仍需组织认可的签名身份或管理员管理的允许策略。

## 浏览器截图

### Copilot 精确图表导航

![perf 导航](images/ai-acceptance-20261026/perf-navigation.jpg)

![iostat 导航](images/ai-acceptance-20261026/iostat-navigation.jpg)

### 单文件分析、独立记忆与导出

![单文件分析结果及引用核验](images/ai-acceptance-20261026/single-file-result.jpg)

![单文件独立记忆](images/ai-acceptance-20261026/single-file-chat.jpg)

![单文件复盘导出](images/ai-acceptance-20261026/single-file-export.jpg)

![取消分析](images/ai-acceptance-20261026/cancelled-neutral.jpg)

### Agent 与 Skill 的真实生成、审核及保存

![Agent 审核通过](images/ai-acceptance-20261026/agent-design-approved.jpg)

![Agent 已保存](images/ai-acceptance-20261026/agent-design-saved.jpg)

![Skill 审核通过](images/ai-acceptance-20261026/skill-design-approved.jpg)

![并发配置保护](images/ai-acceptance-20261026/config-conflict.jpg)

### 小队与 SRE 交付

![小队完成及验收](images/ai-acceptance-20261026/squad-delivered.jpg)

![SRE 完成，24 条权威证据，100% 已安全回收](images/ai-acceptance-20261026/sre-completed.jpg)

![执行审计与安全清理](images/ai-acceptance-20261026/sre-audit-cleaned.jpg)
