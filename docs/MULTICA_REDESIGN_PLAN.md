# 基于 Multica 架构的多 Agent 协同诊断界面与任务流重新规划方案

> **设计基准与愿景**：参考 [Multica](https://multica.ai)（开源自主多智能体工程协同工作台）的 Squad、Issue、Comment Thread 与 Workspace 理念，将当前分布式存储日志分析系统的“多 Agent 诊断工作台”从单一扁平的折叠列表，重构成现代、高信息密度、专业级沉浸式的 **SRE Multi-Agent Autonomous Diagnosis Workspace**。

---

## 1. 现状痛点与 Multica 核心理念对标

| 维度 | 当前系统实现痛点 | Multica 核心设计范式 | 本次重构升级目标 |
| :--- | :--- | :--- | :--- |
| **团队认知 (Squad)** | 专家列表隐于配置页，诊断进行时只有文本提示，无法直观感知当前参与诊断的智能体阵列与实时心跳。 | **Squad Cockpit**：常驻智能体小队条，展示 Leader 与专家成员头像、专业领域、执行类型与实时工作负载。 | **顶部小队态势条 (Squad Ribbon)**：展示 SRE Leader 与各组件 Specialist 头像、模型/宿主原生标识、执行状态灯，支持点击快速筛选。 |
| **任务流转 (Taskflow)** | 仅有扁平列表与简易树，以缩进文本区分，状态只有简单文字（todo/in_progress/in_review），层级与流转不直观。 | **Issue-Driven Lifecycle**：严格的任务状态机（Backlog → Analyzing → Peering → Review → Resolved），清晰的父子任务 DAG。 | **多视角协同工作台 (Dual-Mode Canvas)**：支持 **DAG 任务依赖拓扑树** 与 **Multica 看板 (Kanban)** 无缝切换，清晰展现互证子任务派生链路。 |
| **专家互证 (Peering)** | 专家间的互证请求与回复分散在平铺的 `<details>` 块中，呈现形式简陋，缺乏上下文讨论感。 | **Threaded Discussions**：以 Issue 为中心的线程化对话流，类似评论流与结构化辩论，记录请求、回复、分歧与共识。 | **多智能体结构化辩论流 (Collaboration Stream)**：气泡式线程化呈现，标示轮次（Round）、共识/分歧标签、引用的证据卡片。 |
| **终端与审计 (Auditing)** | 终端输出无语法高亮与格式化，清理状态与审计信息混在字符串中，无法快速研判执行安全。 | **Live Console & Audit**：具备微动效的发光状态指示器、代码级终端、安全清理与资源消耗审计仪表。 | **IDE 级沉浸式终端与执行审计 (Terminal & Workspace Audit)**：深色控制台、实时自动滚屏、清理状态徽章（100% Sanitized）与 Token 消耗透明化。 |
| **证据呈现 (Evidence)** | 原始证据以折叠 pre 文本块平铺，无法直观区分权威核验源与未核验上报，缺乏代码行号高亮与快速引用。 | **Evidence & Citations Matrix**：权威证据卡片，带有文件版本、SHA256 哈希、行号窗口与核验凭据。 | **高可信证据矩阵 (Evidence Cards Matrix)**：独立 Tab 集中管理已核验（Verified）与客户端上报证据，支持代码语法着色与上下文穿透。 |
| **全局事实 (Blackboard)** | 故障黑板与专家指导作为底部巨型卡片垂直堆叠，页面过长，需要大量滚动才能查看。 | **Shared Context & Dock**：黑板统一时钟流与假设树作为辅助上下文抽屉或分屏停靠，支持非阻塞人机协作。 | **实时推演黑板与非阻塞指导坞 (Blackboard & HITL Dock)**：支持分屏折叠与底部浮动指导输入，运维随时注入线索无需打断 Agent 推演。 |

---

## 2. 系统界面架构与布局规划 (Layout Blueprint)

全新多 Agent 诊断中心划分为五大专业功能区：

```
┌──────────────────────────────────────────────────────────────────────────────────────────────────┐
│  顶部态势与小队导航栏 (Squad Header & Pipeline Bar)                                               │
│  [📜 诊断任务选择器]  [🚀 发起新诊断]  [🔄 刷新]  [🗑️ 删除]  [⏹️ 取消]  [视图切换: 拓扑树 / 看板]   │
│  ──────────────────────────────────────────────────────────────────────────────────────────────  │
│  [小队阵列] 👑 SRE综合 (DeepSeek)  ⚡ 存储专家 (Codex原生)  ⚡ OS专家 (OpenCode)  🤖 网络 (Claude)     │
│  [核心指标] 状态: 推演中  组件: 2/2 完成  互证: 3/3 达成共识  权威证据: 12条  清理: 100% 已清理        │
└──────────────────────────────────────────────────────────────────────────────────────────────────┘
┌───────────────────────────────────────────────┬──────────────────────────────────────────────────┐
│  左侧：多 Agent 任务工作流看板/树 (Task Flow) │  右侧：智能体沉浸式工作区 (Inspector Workspace)    │
│  (支持 DAG 任务依赖拓扑树 / Multica 看板)       │                                                  │
│  ┌──────────────────────────────────────────┐ │  ┌── 标签栏 ──────────────────────────────────┐  │
│  │ 🔍 过滤: [全部] [活跃] [互证] [已完成]     │ │  │ 💬 协同对话  🖥️ 实时控制台  🔍 权威证据库  │  │
│  │                                          │ │  │ 🧠 诊断结论  📜 执行审计与目录              │  │
│  │ 📌 #iss-root: SRE 根因综合研判           │ │  └── 核心内容区 ──────────────────────────────┘  │
│  │    ├── 🟣 #iss-c1: 存储服务超时 (Analyzing)│ │  [根据当前选中的 Issue 动态渲染专业视图]         │
│  │    │      └── 🤝 #iss-v1: 磁盘I/O排查 (Done)│ │                                                  │
│  │    └── 🟢 #iss-c2: 网络心跳排查 (Resolved) │ │                                                  │
│  │                                          │ │                                                  │
│  │ [点击卡片可在右侧联动展示详细信息]          │ │                                                  │
│  └──────────────────────────────────────────┘ │                                                  │
└───────────────────────────────────────────────┴──────────────────────────────────────────────────┘
┌──────────────────────────────────────────────────────────────────────────────────────────────────┐
│  底部：故障黑板 (Blackboard) 与非阻塞人机协同坞 (HITL Guidance Dock)                              │
│  [⏱️ 统一时钟事件流: 4条]  │  [🌲 实时假设树与置信度: 3项]  │  [🧑‍💻 专家在线指导: 输入线索 [注入]]      │
└──────────────────────────────────────────────────────────────────────────────────────────────────┘
```

---

## 3. 详细模块设计与交互规范

### 3.1 顶部态势与小队导航栏 (Squad Cockpit)
- **智能体小队头像阵列 (Squad Ribbon)**：
  - 每个参与本 Job 的 Agent 以现代立体卡片呈现：
    - **Avatar / 角色图标**：SRE (👑), 存储 (💾), 操作系统 (🐧), 网络 (🌐), 数据库 (🗄️)。
    - **名称与模型**：如 `OS 专家 (Codex 宿主原生)`。
    - **实时状态光晕 (Pulsing Dot)**：
      - 🟢 绿色呼吸光：正在执行任务 (`running`)；
      - 🟣 紫色光圈：等待协作者互证回复 (`waiting_verification`)；
      - ⚪ 灰色：空闲/待命 (`idle` / `done`)；
      - 🔴 红色：遭遇阻断/失败 (`blocked` / `failed`)。
  - **点击联动**：点击某个 Agent 头像，左侧任务列表自动高亮该 Agent 负责的所有 Issue。
- **全局诊断进展仪表 (Diagnostic Pipeline Metrics)**：
  - 采用流光质感的统计药丸（Pill Badges）：
    - `组件诊断进度`：环形微进度条展示 `已提交/总组件数`。
    - `交叉互证共识率`：展示已完成互证数与达成共识比例。
    - `权威核验凭证`：已通过服务端权威清单验证的日志行切片数量。
    - `宿主隔离与清理`：标示 `100% 目录已安全回收`。

---

### 3.2 任务流转核心区 (Dual-Mode Taskflow Canvas)

用户可一键在 **DAG 拓扑树 (Hierarchy Tree)** 与 **Multica 看板 (Kanban Board)** 之间平滑切换：

#### 视角 A：DAG 拓扑树 (Hierarchy Tree)
- **视觉层级连线**：使用优雅的平滑贝塞尔曲线或折线展示父子 Issue 派生关系。
- **Issue 任务卡片设计**：
  - **卡片头部**：Issue 编号（如 `#iss-01`）、类型徽章（`[根因综合]`、`[组件排查]`、`[交叉互证]`）、优先级（`P0 紧急`）。
  - **卡片主体**：任务标题、目标组件、分配的 Agent 角色。
  - **流转状态胶囊**：
    - `待领取`：灰蓝底色，标示本级排队剩余时效；
    - `分析中`：动态渐变蓝底色，显示运行耗时与 Token 消耗；
    - `等待互证`：橙紫底色，标示“正在等待网络专家核对写入延迟”；
    - `已完成`：翠绿底色，显示阶段结论（Supported / Refuted）。
  - **动作按钮**：一键重试（针对 blocked）、查看依赖关系。

#### 视角 B：Multica 泳道看板 (Kanban Board)
- 划分为 4 个标准状态列：
  1. **📋 待调度 (To Do / Backlog)**：尚未被 Runtime 领取的任务。
  2. **⚡ 分析推演中 (Analyzing)**：活跃 Run 正在运行的 Issue。
  3. **🤝 互证/等待中 (Peering / In Review)**：发起者让出执行槽、等待验证子任务回流的状态。
  4. **✅ 已确诊/完成 (Resolved / Done)**：分析完毕并完成证据闭环。
- 支持按组件、按 Agent 筛选过滤。

---

### 3.3 智能体深度工作区 (Inspector Workspace)

当用户在左侧选中任一 Issue 时，右侧展示 5-Tab 深度工作台：

#### Tab 1：💬 协同对话流 (Collaboration Stream)
- **Multica 风格的多 Agent 对话线程**：
  - 将 `job.messages` 按时间线与轮次（Round）渲染成气泡对话：
    - **请求气泡 (Verification Request)**：
      - 发起方头像与名称（如 `存储专家 → 操作系统专家`）；
      - 核心疑问与假设（问题卡片）；
      - 随附的证据切片（点击可查看原始日志行）。
    - **回复气泡 (Verification Reply)**：
      - 响应方判断标签（`✅ 证据支持 (Supported)`、`❌ 证据反驳 (Refuted)`、`⚠️ 无法确证`）；
      - 详细论证过程与反驳证据；
      - **共识状态徽章**：若双方达成共识，展示金色的 `[达成共识 / Agreed]`，若分歧终止展示 `[收敛终止]`。

#### Tab 2：🖥️ 沉浸式终端控制台 (Live Terminal & Console)
- **IDE 级深色终端体验**：
  - 顶栏展示：`Active Run ID`、`执行实例 (Instance ID)`、`宿主机环境 (Runtime ID)`、`Token 消耗`。
  - 终端主体：
    - 黑色背景（`#121826`）与精细字体（`JetBrains Mono` / `Consolas`）；
    - 针对 `[TOOL CALL]`、`[TOOL RESULT]`、`[ERROR]`、`[WARN]` 自动着色；
    - 右下角常驻“自动滚动到底部”、“一键复制控制台日志”浮动按钮。
  - **目录清理状态栏**：
    - 底部展示绿色徽章 `🧹 宿主机任务目录已于 10:24:18 安全回收 (无残留)`。

#### Tab 3：🔍 权威证据库 (Evidence & Citations Matrix)
- 过滤选项：`[全部证据]`、`[权威核验 (Verified)]`、`[待核验/客户端上报]`。
- **证据卡片 (Evidence Card)**：
  - 顶部状态条：
    - `✅ 已核验权威来源`：展示计算出的 SHA256 指纹与不可篡改的文件版本号；
    - `文件与行号`：如 `storage/osd.0.log (L1420 - L1455)`，点击可快速复制定位；
  - 内容区：
    - 带行号的代码级对比框，突出显示错误堆栈或异常关键字；
    - 标明引用该证据的具体假设或事实。

#### Tab 4：🧠 诊断结论与记忆 (Findings & Memory)
- **结构化发现矩阵**：
  - 结论概述（Markdown 优雅渲染，字体字号层级规范）；
  - 事实观察表（Observations）：每条观察明确附带引用的证据标签，悬浮预览；
  - 假设树（Hypotheses）：列出该 Agent 提出的推测及验证结果；
  - 记忆持久化快照（Scratchpad Memory）：折叠展示持久化存储的分析上下文。

#### Tab 5：📜 执行审计与目录生命周期 (Runs & Security Audit)
- 列表展示当前 Issue 经历的历次执行（Attempts / Runs）：
  - 每次 Run 的执行实例标识符（Execution Instance ID）；
  - 隔离目录路径（`tasks/<rt>/<job>/<issue>/<instance>`）；
  - 宿主进程退出码、耗时、Token 分布；
  - 目录清理验证结果（Cleaned / Cleaning / Failed）与耗时。

---

### 3.4 实时推演黑板与非阻塞指导坞 (Blackboard & HITL Dock)

- **统一时钟事件流 (Chronological Event Stream)**：
  - 将多节点日志中通过 `post_blackboard_event` 提取的事件按绝对时间排成时间轴，以时间点、来源节点、事件摘要呈现。
- **实时假设树 (Live Hypothesis Tree)**：
  - 树状卡片展示全局假设、置信度进度条（如 `85% 置信度`）、支撑证据数与驳回证据数。
- **非阻塞人机协同坞 (HITL Guidance Dock)**：
  - 悬浮于工作区底部或可折叠抽屉：
  - 运维专家可随时输入排查建议或排查重点（例如：“*重点关注 10:15 节点 10.0.1.25 的磁盘超时，网络已经核实正常*”）；
  - 注入后系统即刻广播至黑板并注入后续 Agent 轮次上下文，不阻塞、不挂起当前后台进程。

---

## 4. 设计系统与视觉规范 (Design Tokens)

采用符合 Web Application Development 指南的现代高端深浅自适应设计语言：

### 4.1 颜色系统 (Color Palette)
- **品牌与核心操作色**：
  - Primary Accent: `#6366f1` (Indigo), 渐变延伸至 `#0ea5e9` (Sky Blue)；
  - SRE Orchestrator: `#8b5cf6` (Purple 灵动推演)；
  - Host-Native Execution: `#f59e0b` (Amber 闪电速度)；
- **状态语义色**：
  - Running / Active: `#10b981` (Emerald Green 呼吸光)；
  - Waiting / Peering: `#8b5cf6` (Purple 深度协作)；
  - Blocked / Failed: `#ef4444` (Rose Red 明确警示)；
  - Verified Evidence: `#059669` (Teal 权威核验)；
- **背景与表面色**：
  - Surface Glass: `rgba(255, 255, 255, 0.75)` (Light) / `rgba(30, 41, 59, 0.7)` (Dark)；
  - Backdrop Blur: `backdrop-filter: blur(12px)`；
  - Card Border: `1px solid rgba(226, 232, 240, 0.8)` (Light) / `1px solid rgba(51, 65, 85, 0.6)` (Dark)。

### 4.2 字体与动效 (Typography & Micro-Animations)
- **字体族**：
  - 界面正文：`Inter, system-ui, -apple-system, sans-serif`；
  - 代码与终端：`"JetBrains Mono", Consolas, Menlo, monospace`；
- **微交互与动效**：
  - 状态呼吸灯：`@keyframes pulse-glow`；
  - 卡片悬停提升：`transform: translateY(-2px)`，带平滑阴影过渡（`box-shadow: 0 10px 25px -5px rgba(0,0,0,0.1)`）；
  - 视图切换平滑渐变：`transition: opacity 0.2s ease, transform 0.2s ease`。

---

## 5. 实施路线图 (Implementation Roadmap)

```mermaid
graph TD
    A["阶段 1: 视觉设计系统与样式规范 (CSS Tokens)"] --> B["阶段 2: 顶部小队态势栏与仪表盘 (Squad Ribbon)"]
    B --> C["阶段 3: 多视角任务流画布 (DAG 拓扑树与看板)"]
    C --> D["阶段 4: Multica 深度工作台 (协同流/终端/证据/审计)"]
    D --> E["阶段 5: 黑板与非阻塞指导坞 (Blackboard & HITL)"]
    E --> F["阶段 6: 联调测试与代码规范验收 (Strict JS Lint & Tests)"]
```

### 实施批次划分：
1. **Batch 1 · 视觉规范与骨架重构 (`style.css` & `index.html`)**：
   - 引入 Multica 视觉变量系统（颜色、阴影、毛玻璃、Badge、Avatar 规范）；
   - 重构 `diag-view-multi-agent` 布局骨架为左侧任务流、右侧深度工作区、底部黑板坞的现代化三栏响应式网格。
2. **Batch 2 · 智能体小队条与态势流水线 (`multi_agent.js`)**：
   - 提取并渲染智能体小队头像阵列（Squad Ribbon），动态显示在线状态与执行引擎；
   - 重构诊断进度与核心指标药丸徽章。
3. **Batch 3 · 任务流看板与拓扑树 (`multi_agent.js`)**：
   - 实现 DAG 拓扑树连线与现代化卡片，展现父子 Issue、互证派生关系；
   - 完善 Multica 4 列看板视图，支持即时响应式切换。
4. **Batch 4 · 深度工作台 Inspector (`multi_agent.js`)**：
   - 实现 5-Tab 深度工作台，将互证对话重构成 Multica 气泡聊天流；
   - 实现深色终端控制台美化与自动滚屏；
   - 实现带权威核验标记（Verified / Client-reported）的证据卡片矩阵。
5. **Batch 5 · 验收检查与提交发布**：
   - 运行严格 JS 语法检查与 Go 测试套件，保证前端与控制面平滑兼容。
