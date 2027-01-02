require("../../internal/web/static/js/console_timestamp.js");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");

function makeElement(id = "") {
  const classes = new Set();
  const attrs = {};
  return {
    id,
    style: {},
    dataset: {},
    textContent: "",
    innerText: "",
    innerHTML: "",
    disabled: false,
    classList: {
      add: (...ns) => ns.forEach(n => classes.add(n)),
      remove: (...ns) => ns.forEach(n => classes.delete(n)),
      contains: n => classes.has(n),
      toggle: (n, force) => {
        const on = force === undefined ? !classes.has(n) : Boolean(force);
        if (on) classes.add(n);
        else classes.delete(n);
        return on;
      }
    },
    setAttribute: (k, v) => { attrs[k] = String(v); },
    getAttribute: k => attrs[k]
  };
}

function setupVM() {
  const els = new Map();
  const get = id => {
    if (!els.has(id)) els.set(id, makeElement(id));
    return els.get(id);
  };
  const pipelineGroups = ["1", "2", "3"].map(s => {
    const g = makeElement(`pg-${s}`);
    g.dataset.pipelineStage = s;
    return g;
  });
  const ctx = vm.createContext({
    window: {
      app: {},
      location: { origin: "https://analyzer.local" }
    },
    document: {
      addEventListener() {},
      getElementById: get,
      querySelector: () => null,
      querySelectorAll: sel => {
        if (sel === ".rules-pipeline-group[data-pipeline-stage]") return pipelineGroups;
        return [];
      },
      createElement: () => makeElement("")
    },
    localStorage: { getItem: () => null, setItem() {} },
    console,
    setTimeout: () => 0,
    clearTimeout: () => {}
  });
  for (const mod of ["core", "rules", "squads", "audit", "system_logs", "ai"]) {
    vm.runInContext(
      fs.readFileSync(path.join(rootDir, `internal/web/static/js/modules/${mod}.js`), "utf8"),
      ctx
    );
  }
  Object.assign(ctx.window.app, {
    currentUser: { role: "admin", username: "admin" },
    hasPermission: () => true,
    loadNodes: async () => {},
    loadArchives: async () => {},
    loadRules: async () => {},
    loadNoiseRules: async () => {},
    loadPreprocessRules: async () => {},
    loadChartScripts: async () => {},
    loadExtractScripts: async () => {},
    loadVersionRules: async () => {},
    loadTools: async () => {},
    fetchHAStatus: async () => {},
    fetchAlarmSummary: async () => {},
    fetchAlarms: async () => {},
    loadInboxSummary: async () => {},
    loadUsers: async () => {},
    updateDashboardStats: () => {},
    closeMultiAgentCenter: () => {},
    closeSystemLogsTab: () => {},
    loadAuditModules: () => {},
    loadAuditLogs: () => {},
    loadUpgradeLogs: () => {},
    loadIMActionAudits: () => {},
    stopExecutorLogStream: () => {},
    startSystemLogStream: () => {},
    stopSystemLogStream: () => {},
    renderExecutorSourcesPanel: () => {},
    selectExecutorRuntime: () => {},
    loadMultiAgentAdmin: async () => {},
    loadAIKnowledgeInline: async () => {},
    renderCategoriesTable: () => {},
    renderRules: () => {},
    renderNoisePageRules: () => {},
    renderPreprocessRules: () => {},
    renderChartScripts: () => {},
    renderExtractScripts: () => {},
    renderVersionRules: () => {},
    renderTools: () => {},
    populateDiffArchiveSelects: () => {},
    renderAgentSquads: () => {},
    loadAutopilots: () => {},
    loadInbox: () => {},
    loadUsageAnalytics: () => {},
    loadMCPConnectInfo: () => {},
    loadSquadTasks: () => {},
    refreshSkillTelemetry: () => {},
    openSystemLogsTab: () => {}
  });
  return { app: ctx.window.app, get, pipelineGroups };
}

(async function main() {
  // 1. HTML & CSS structure invariants
  assert.ok(html.includes('id="nav-runtimes" data-role="all" title="执行器与环境'), "runtimes nav item should have tooltip");
  const rtMatch = html.match(/id="nav-runtimes"[\s\S]{0,160}/);
  assert.ok(rtMatch && rtMatch[0].includes("💻"), "runtimes nav item must use distinct 💻 icon");
  assert.ok(html.includes('data-tab="nodes" data-role="admin" title="集群节点与安装'), "nodes nav item should have tooltip");
  assert.ok(html.includes('class="sidebar-footer-divider"'), "sidebar footer should group AI config vs account/system icons");
  assert.ok(html.includes('id="page-sub-breadcrumb"'), "top-bar must include #page-sub-breadcrumb");
  assert.ok(html.includes('id="audit-subtab-context-hint"'), "pane-audit must include context hint banner");
  assert.ok(html.includes("全局生效 (小队与独立专家共用)"), "AI governance scope badge must include both Squad and Solo");
  assert.ok(html.includes("执行主体 (小队/专家)"), "AI task table header must say 执行主体 (小队/专家)");
  assert.ok(html.includes("暂无 AI 任务记录"), "AI task empty state must cover Solo and Squad tasks");
  assert.ok(html.includes("← 返回 AI 任务中心"), "diagnosis return button must match AI 任务中心");
  assert.ok(css.includes(".rules-pipeline-group.is-active-stage"), "CSS must highlight active rules pipeline stage");
  assert.ok(css.includes(".page-sub-breadcrumb"), "CSS must style .page-sub-breadcrumb");
  assert.ok(css.includes(".sidebar-footer-divider"), "CSS must style .sidebar-footer-divider");
  assert.ok(css.includes(".ma-scope-note"), "CSS must style .ma-scope-note");

  // 2. Live top-bar breadcrumbs across L1 -> L2 -> L3
  const { app, get, pipelineGroups } = setupVM();
  app.switchTab("dashboard");
  assert.equal(get("page-sub-breadcrumb").style.display, "none", "dashboard should hide sub-breadcrumb");

  app.switchTab("squad-tasks");
  assert.equal(get("page-title").innerText, "AI 任务中心", "page title should match sidebar label AI 任务中心");
  app.switchSquadTasksSubview("analytics");
  assert.equal(get("page-sub-breadcrumb").textContent, "› 用量与分析");
  assert.equal(get("page-sub-breadcrumb").style.display, "inline-flex");

  app.switchTab("rules");
  app.switchRulesSubTab("fault-rules");
  assert.equal(get("page-sub-breadcrumb").textContent, "› ② 清洗与诊断 › 故障匹配特征库");
  assert.equal(get("rules-subtab-btn-fault-rules").getAttribute("aria-selected"), "true");
  assert.equal(pipelineGroups[1].classList.contains("is-active-stage"), true);
  assert.equal(pipelineGroups[0].classList.contains("is-active-stage"), false);

  app.switchTab("ai-center");
  app.switchAICenterSubTab("multi-agent-admin");
  app.activeMultiAgentAdminTab = "bindings";
  app.switchAICenterSubTab("multi-agent-admin");
  assert.equal(get("page-sub-breadcrumb").textContent, "› Agent 与协作 › 全局治理与配额");

  app.switchTab("audit");
  app.switchAuditSubTab("im");
  assert.equal(get("page-sub-breadcrumb").textContent, "› IM 动作审计");
  assert.equal(get("btn-subtab-im-audit").getAttribute("aria-selected"), "true");
  assert.ok(get("audit-subtab-context-hint").textContent.includes("IM 动作审计"));

  app.switchTab("logs");
  app.switchSystemLogsSubTab("executors");
  assert.equal(get("page-sub-breadcrumb").textContent, "› 执行器实时日志流");

  // 3. Alarm filter active visual highlight + aria-pressed
  app.setAlarmFilter("resolved");
  assert.equal(get("btn-alarm-filter-resolved").classList.contains("btn-primary"), true);
  assert.equal(get("btn-alarm-filter-resolved").getAttribute("aria-pressed"), "true");
  assert.equal(get("btn-alarm-filter-active").classList.contains("btn-secondary"), true);
  assert.equal(get("btn-alarm-filter-active").getAttribute("aria-pressed"), "false");

  // 4. Context-aware refreshData() and dirty-config protection
  const calls = [];
  app.refreshCurrentSquadSubview = async () => calls.push("squads");
  app.refreshMultiAgentRuntimes = async () => calls.push("runtimes");
  app.loadSkillsTab = async () => calls.push("skills");
  app.refreshSystemLogSources = async () => calls.push("logs");
  app.loadMultiAgentAdmin = async () => calls.push("ma-admin");

  app.activeTab = "squad-tasks";
  await app.refreshData();
  app.activeTab = "runtimes";
  await app.refreshData();
  app.activeTab = "skills";
  await app.refreshData();
  app.activeTab = "logs";
  await app.refreshData();
  assert.deepEqual(calls, ["squads", "runtimes", "skills", "logs"]);

  calls.length = 0;
  app.activeTab = "ai-center";
  app.activeAICenterSubTab = "multi-agent-admin";
  app.multiAgentConfigDirty = true;
  await app.refreshData();
  assert.deepEqual(calls, [], "refreshData must not overwrite dirty AI config");
  app.multiAgentConfigDirty = false;
  await app.refreshData();
  assert.deepEqual(calls, ["ma-admin"]);

  assert.equal(get("btn-refresh").disabled, false, "refresh button must re-enable after completion");

  // 5. Command palette deep links
  const items = app.getCommandPaletteItems();
  for (const id of ["act-analytics", "nav-ai-center-governance", "nav-audit-upgrade", "nav-audit-im"]) {
    assert.ok(items.some(i => i.id === id), `command palette missing deep link ${id}`);
  }
  const rtItem = items.find(i => i.id === "nav-ai-center-runtimes");
  assert.equal(rtItem.icon, "💻", "command palette runtimes icon must match sidebar");

  console.log("✔ test_ui_mental_model_round3.js passed");
})().catch(err => {
  console.error(err);
  process.exit(1);
});
