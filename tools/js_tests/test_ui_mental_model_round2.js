require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function setupApp() {
  const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
  const css = fs.readFileSync(path.join(__dirname, "../../internal/web/static/css/style.css"), "utf8");

  class Element {
    constructor(tag = "div") {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.attributes = {};
      this._value = "";
      this._textContent = "";
      this._innerText = "";
      this._innerHTML = "";
      this.focused = false;
      this.classes = new Set();
      this.classList = {
        add: name => this.classes.add(name),
        remove: name => this.classes.delete(name),
        toggle: (name, force) => {
          const on = force === undefined ? !this.classes.has(name) : Boolean(force);
          if (on) this.classes.add(name);
          else this.classes.delete(name);
        },
        contains: name => this.classes.has(name)
      };
    }
    get value() { return this._value; }
    set value(v) { this._value = String(v ?? ""); }
    get textContent() { return this._textContent; }
    set textContent(v) { this._textContent = String(v ?? ""); }
    get innerText() { return this._innerText; }
    set innerText(v) { this._innerText = String(v ?? ""); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v ?? ""); }
    setAttribute(k, v) { this.attributes[k] = String(v); }
    getAttribute(k) { return this.attributes[k]; }
    focus() { this.focused = true; }
    appendChild(node) { this.children.push(node); return node; }
    querySelector() { return null; }
  }

  const elements = new Map();
  for (const m of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const e = new Element(m[1]);
    e.id = m[2];
    const styleMatch = m[0].match(/\bstyle="([^"]*)"/);
    if (styleMatch && /display\s*:\s*none/i.test(styleMatch[1])) {
      e.style.display = "none";
    }
    elements.set(m[2], e);
  }
  const get = id => elements.get(id) || null;
  const ctx = {
    window: { app: {}, location: { origin: "https://analyzer.local" }, addEventListener() {} },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: () => [],
      querySelector: () => null,
      body: new Element("body")
    },
    localStorage: { getItem: () => null, setItem() {} },
    alert: () => {},
    console,
    setTimeout,
    clearTimeout
  };
  vm.createContext(ctx);
  for (const mod of ["core", "archives", "rules"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), "utf8"),
      ctx
    );
  }
  return { app: ctx.window.app, get, html, css };
}

(async function main() {
  const { app, get, html, css } = setupApp();

  // 1. HTML & CSS 结构契约检查
  assert.ok(html.includes('id="btn-command-palette"'), "顶部栏缺少快速跳转命令面板入口");
  assert.ok(html.includes('id="modal-command-palette"'), "缺少全局命令面板模态框");
  assert.ok(html.includes('id="cmd-palette-input"'), "缺少命令面板搜索框");
  assert.ok(html.includes('id="cmd-palette-list"'), "缺少命令面板结果列表");

  assert.ok(html.includes('id="archive-upload-card"'), "归档页缺少可折叠上传卡片 id");
  assert.ok(html.includes('id="btn-toggle-archive-upload" aria-expanded="false"'), "上传折叠按钮默认应为折叠状态");
  assert.ok(html.includes('id="archive-upload-card-body" style="display: none;"'), "上传面板主体默认应折叠以列表优先");
  for (const id of [
    "upload-target-node",
    "upload-tags",
    "upload-remark",
    "upload-software-version",
    "archive-dropzone",
    "file-input",
    "upload-progress-box"
  ]) {
    assert.ok(html.includes(`id="${id}"`), `归档上传区遗漏既有元素 id="${id}"`);
  }

  // 规则中心 3 阶段流水线顺序验证
  const stageLabels = ["① 接入与识别", "② 清洗与诊断", "③ 可视化与工具"];
  let prevPos = -1;
  for (const label of stageLabels) {
    const pos = html.indexOf(label);
    assert.ok(pos > prevPos, `规则流水线阶段顺序异常: ${label}`);
    prevPos = pos;
  }
  const orderedRuleBtns = [
    "rules-subtab-btn-extract-scripts",
    "rules-subtab-btn-service-categories",
    "rules-subtab-btn-version-rules",
    "rules-subtab-btn-preprocess",
    "rules-subtab-btn-fault-rules",
    "rules-subtab-btn-noise-shield",
    "rules-subtab-btn-chart-scripts",
    "rules-subtab-btn-tools"
  ];
  let prevBtnPos = -1;
  for (const btnId of orderedRuleBtns) {
    const pos = html.indexOf(`id="${btnId}"`);
    assert.ok(pos > prevBtnPos, `规则按钮未按流水线顺序排列: ${btnId}`);
    prevBtnPos = pos;
  }
  assert.ok(html.includes('id="rules-pipeline-hint"'), "缺少规则流水线阶段说明条");

  // AI 配置中心三大支柱
  assert.ok(html.includes('class="ai-foundation-grid"'), "AI 配置中心缺少三支柱网格");
  const aiKnowledgeStart = html.indexOf('id="rules-view-ai-knowledge"');
  const aiKnowledgeEnd = html.indexOf('id="badge-know-count-glossary"');
  const aiKnowledgeHead = html.slice(aiKnowledgeStart, aiKnowledgeEnd);
  assert.ok(aiKnowledgeHead.includes("app.openAIConfigModal()"), "AI 三支柱缺少推理模型入口");
  assert.ok(aiKnowledgeHead.includes("app.openEmbeddingTEIModal()"), "AI 三支柱缺少 TEI Embedding 入口");
  assert.ok(aiKnowledgeHead.includes("app.openLogKBModal()"), "AI 三支柱缺少 LogKB 知识库入口");

  // 仪表盘可下钻 KPI 与快捷操作分流
  const dashStart = html.indexOf('id="pane-dashboard"');
  const dashEnd = html.indexOf('id="table-recent-archives"');
  const dashHtml = html.slice(dashStart, dashEnd);
  const clickableMatches = dashHtml.match(/class="stat-card is-clickable"/g) || [];
  assert.strictEqual(clickableMatches.length, 5, "仪表盘全部 5 个 KPI 卡片应支持点击下钻");
  assert.ok(dashHtml.includes("日常排障"), "仪表盘快捷工作台应区分日常排障");
  assert.ok(dashHtml.includes("集群运维"), "仪表盘快捷工作台应区分集群运维");

  // 基准差分对比场景化卡片
  assert.ok(html.includes('class="diff-mode-card-grid"'), "基准差分对比缺少模式卡片网格");
  for (const modeId of ["diff-mode-inter", "diff-mode-intra", "diff-mode-timerange"]) {
    assert.ok(html.includes(`id="${modeId}"`), `基准差分对比遗漏单选 id="${modeId}"`);
  }
  assert.ok(html.includes('onchange="app.onDiffModeChange()"'), "基准差分对比遗漏 onchange 绑定");

  for (const cls of [
    ".cmd-palette-modal",
    ".archive-upload-card",
    ".rules-pipeline-bar",
    ".ai-foundation-grid",
    ".stat-card.is-clickable",
    ".diff-mode-card"
  ]) {
    assert.ok(css.includes(cls), `style.css 缺少样式定义: ${cls}`);
  }

  // 2. 全局命令面板行为回归
  app.currentUser = { username: "viewer", role: "user" };
  const userItems = app.getCommandPaletteItems();
  assert.ok(!userItems.some(i => i.id === "nav-nodes"), "普通用户命令面板不应暴露管理员集群节点项");
  assert.ok(userItems.some(i => i.id === "act-mcp-connect"), "普通用户命令面板应包含 MCP 接入中心");

  app.currentUser = { username: "admin", role: "admin" };
  const adminItems = app.getCommandPaletteItems();
  assert.ok(adminItems.some(i => i.id === "nav-nodes"), "管理员命令面板应包含集群节点入口");
  assert.ok(adminItems.length >= 25, `命令面板条目数量不足: ${adminItems.length}`);

  let switchedTab = "";
  let switchedRulesSub = "";
  let viewerSearchCalled = 0;
  app.switchTab = t => { switchedTab = t; };
  app.switchRulesSubTab = t => { switchedRulesSub = t; };
  app.switchToArchiveSearchTab = () => { viewerSearchCalled += 1; };

  // Ctrl+K 在普通页面唤起命令面板
  let prevented = false;
  app.handleGlobalKeyDown({
    key: "k",
    ctrlKey: true,
    target: { tagName: "BODY" },
    preventDefault() { prevented = true; }
  });
  assert.ok(prevented, "Ctrl+K 应阻止浏览器默认行为");
  assert.ok(get("modal-command-palette").classList.contains("active"), "Ctrl+K 应打开全局命令面板");

  // 过滤 + 方向键 + 回车执行
  get("cmd-palette-input").value = "解压";
  app.filterCommandPalette();
  assert.ok(get("cmd-palette-list").innerHTML.includes("定制解压脚本"), "按“解压”过滤应命中对应命令");
  app.onCommandPaletteKeydown({ key: "Enter", preventDefault() {} });
  assert.ok(!get("modal-command-palette").classList.contains("active"), "执行命令后应自动关闭命令面板");
  assert.strictEqual(switchedTab, "rules");
  assert.strictEqual(switchedRulesSub, "extract-scripts");

  // 未命中空态提示
  app.openCommandPalette();
  get("cmd-palette-input").value = "zzzz_no_match";
  app.filterCommandPalette();
  assert.ok(get("cmd-palette-list").innerHTML.includes("未找到匹配"), "无匹配结果时应显示空态引导");

  // Escape 直接关闭命令面板
  app.handleGlobalKeyDown({ key: "Escape", target: { tagName: "INPUT", id: "cmd-palette-input" } });
  assert.ok(!get("modal-command-palette").classList.contains("active"), "Escape 应关闭命令面板");

  // Ctrl+K 在命令面板输入框内可再次关闭
  app.openCommandPalette();
  app.handleGlobalKeyDown({
    key: "K",
    metaKey: true,
    target: { tagName: "INPUT", id: "cmd-palette-input" },
    preventDefault() {}
  });
  assert.ok(!get("modal-command-palette").classList.contains("active"), "命令面板内再按 Cmd+K 应关闭面板");

  // 日志查看器激活时 Ctrl+K 保留全包检索逻辑
  get("modal-file-browser").classList.add("active");
  app.handleGlobalKeyDown({
    key: "k",
    ctrlKey: true,
    target: { tagName: "BODY" },
    preventDefault() {}
  });
  assert.strictEqual(viewerSearchCalled, 1, "日志查看器激活时 Ctrl+K 应继续切换全包检索");
  assert.ok(!get("modal-command-palette").classList.contains("active"), "日志查看器内不应弹出全局命令面板");

  // 3. 归档上传区折叠与自动展开回归
  app.archives = [{ id: "a1", filename: "node1.tar.gz", status: "ready", size: 1024, upload_time: new Date().toISOString() }];
  app._archiveUploadManualState = undefined;
  app.renderArchives();
  assert.strictEqual(get("archive-upload-card-body").style.display, "none", "已有归档时默认应保持折叠");
  assert.strictEqual(get("btn-toggle-archive-upload").getAttribute("aria-expanded"), "false");

  // 空列表时自动展开
  app.archives = [];
  app._archiveUploadManualState = undefined;
  app.renderArchives();
  assert.strictEqual(get("archive-upload-card-body").style.display, "block", "无归档时应自动展开上传区");
  assert.strictEqual(get("btn-toggle-archive-upload").getAttribute("aria-expanded"), "true");

  // 用户手动折叠后，空列表刷新不再强行弹开
  app.toggleArchiveUploadPanel(false);
  app.renderArchives();
  assert.strictEqual(get("archive-upload-card-body").style.display, "none", "用户手动折叠后不应被自动覆盖");

  // uploadFiles 触发时自动展开以便展示校验提示或进度条
  app.nodes = [];
  await app.uploadFiles([{ name: "test.tar.gz" }]);
  assert.strictEqual(get("archive-upload-card-body").style.display, "block", "触发上传时应自动展开上传区");

  // 4. 规则流水线说明条动态联动
  app.closeMultiAgentCenter = () => {};
  const rulesApp = setupApp();
  rulesApp.app.closeMultiAgentCenter = () => {};
  rulesApp.app.categories = [{ id: "c1" }];
  for (const [tab, expected] of [
    ["extract-scripts", "阶段 ①"],
    ["service-categories", "阶段 ①"],
    ["version-rules", "阶段 ①"],
    ["preprocess", "阶段 ②"],
    ["fault-rules", "阶段 ②"],
    ["noise-shield", "阶段 ②"],
    ["chart-scripts", "阶段 ③"],
    ["tools", "阶段 ③"]
  ]) {
    rulesApp.app.switchRulesSubTab(tab);
    assert.ok(
      rulesApp.get("rules-pipeline-hint").innerText.includes(expected),
      `切换至 ${tab} 时阶段说明条应包含 ${expected}`
    );
  }

  console.log("Round 2 UI mental-model regression checks passed!");
})().catch(err => {
  console.error(err);
  process.exit(1);
});
