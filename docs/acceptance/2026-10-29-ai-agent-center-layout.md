# AI 与 Agent 中心布局验收

日期：2026-10-29

## 问题与调整

- 模型设置入口与术语数量混放在统计卡中：改为独立的模型配置卡，并明确作用于当前账号；词典数量归入词典标题，移除只有一个选项的伪 Tab。
- Agent 专家配置入口包含专家、小队任务、技能和组件分工：更名为“Agent 与协作”，说明各对象的关系；客户端下载统一放到执行环境页。
- 执行环境页的长 JSON 模板遮挡常用环境列表：列表前置，模板放入默认折叠的高级设置。
- 切回 Agent 配置强制返回专家列表：保留当前技能、分工或小队分类；未知分类回退专家列表，避免空白页。顶层导航同步 aria-selected。
- 沿用全站 card、btn、table、颜色变量与分段导航；窄屏操作换行、表格内部横向滚动。

## 自动化与交互验证

扩展 tools/js_tests/test_multi_agent_admin.js，由 internal/web/js_syntax_test.go 的 TestJavaScript_MultiAgentAdmin 继续自动执行。覆盖分类往返、选中状态、无效分类回退、环境列表优先级、模板默认折叠与部署入口归属。现有测试继续验证管理员权限、配置草稿保留、专家与技能保存和异步返回保护。

使用本地 Chromium 加载实际 HTML/CSS 和 rules.js，以无后端请求的页面夹具，在 1440×1000 和 390×1000 下检查三个子页面。窄屏遵循全站 sidebar collapsed 状态。检查分类按钮切换、aria-selected、模板展开/折叠以及中心容器 scrollWidth 不超过 clientWidth；人工检查截图的卡片层次与窄屏表格布局。该检查不替代真实集群端到端验证；未访问或修改真实集群。

全量门禁：go test ./...、node tools/js_linter/check_js.js --strict、tools/logkb 下 go test ./...，全部通过。git diff --check 通过。
