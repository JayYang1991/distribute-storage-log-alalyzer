require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. Verify renaming & top-level promotion: 共享技能库 & 执行器与环境
  assert.ok(html.includes('<span>AI 配置中心</span>'), 'left sidebar must display "AI 配置中心"');
  assert.ok(!html.includes('<span>AI 与 Agent 中心</span>'), 'old "AI 与 Agent 中心" nav item text must be removed');
  assert.ok(html.includes('data-tab="skills"') && html.includes('id="pane-skills"'), 'skills must be promoted to top-level tab');
  assert.ok(html.includes('data-tab="runtimes"') && html.includes('id="pane-runtimes"'), 'runtimes must be promoted to top-level tab');
  assert.ok(html.includes('id="ma-runtime-kpi-ribbon"'), 'runtimes pane must include KPI ribbon');
  assert.ok(html.includes('id="pane-ai-center"'), 'pane-ai-center must exist');
  assert.ok(html.includes('aria-label="AI 配置中心分类"'), 'ai-center subtab bar aria-label must match "AI 配置中心分类"');
  assert.ok(!html.includes('id="ai-subtab-btn-runtimes"'), 'runtimes subtab button must be removed from ai-center');
  assert.ok(html.includes('<strong>“执行器与环境”</strong>'), 'download modal text must reference "执行器与环境"');

  // 2. Verify AI 小队任务 in left sidebar merged with squads workbench
  assert.ok(html.includes('data-tab="squad-tasks"'), 'sidebar must have squad-tasks navigation');
  assert.ok(html.includes('id="pane-squad-tasks"'), 'pane-squad-tasks must exist');

  // pane-squad-tasks must contain full squad workbench elements
  const squadPaneMatch = html.match(/<section class="tab-pane" id="pane-squad-tasks"[\s\S]*?<\/section>\s*<section class="tab-pane"/);
  assert.ok(squadPaneMatch, 'pane-squad-tasks section found');
  const squadPane = squadPaneMatch[0];

  assert.ok(squadPane.includes('id="ma-squad-kpi-ribbon"'), 'squad pane must include KPI ribbon');
  assert.ok(squadPane.includes('id="ma-kpi-squads-count"'), 'squad pane must include squads KPI count');
  assert.ok(squadPane.includes('id="ma-kpi-tasks-running"'), 'squad pane must include running tasks KPI');
  assert.ok(squadPane.includes('id="ma-kpi-tasks-done"'), 'squad pane must include done tasks KPI');
  assert.ok(squadPane.includes('id="ma-squad-list"'), 'squad pane must include squad card grid');
  assert.ok(squadPane.includes('app.editAgentSquad(\'\')'), 'squad pane must include create squad action');
  assert.ok(squadPane.includes('id="ma-squad-task-table"'), 'squad pane must include modern task table');
  assert.ok(squadPane.includes('id="ma-squad-tasks"'), 'squad pane must include task tbody');
  assert.ok(squadPane.includes('id="ma-squad-tasks-search"'), 'squad pane must include search input');
  assert.ok(squadPane.includes('id="ma-squad-tasks-filter-status"'), 'squad pane must include status filter');
  assert.ok(squadPane.includes('app.openCreateSquadTaskModal(\'\')'), 'squad pane must include new squad task action');
  assert.ok(squadPane.includes('id="ma-squad-task-detail"'), 'squad pane must include task detail card');

  // Unified task table pagination & removed deprecated details section
  assert.ok(squadPane.includes('id="ma-squad-tasks-prev"'), 'squad pane must include task prev button');
  assert.ok(squadPane.includes('id="ma-squad-tasks-next"'), 'squad pane must include task next button');
  assert.ok(squadPane.includes('id="ma-squad-tasks-page"'), 'squad pane must include task page indicator');
  assert.ok(squadPane.includes('id="ma-squad-tasks-page-size"'), 'squad pane must include task page size selector');
  assert.ok(!squadPane.includes('id="global-squad-list"'), 'squad pane must remove deprecated global-squad-list details');

  // 3. Verify Agent 与协作 tabs: "共享技能库" & "小队与任务" removed from multi-agent-admin
  const multiAgentAdminMatch = html.match(/<div class="ai-center-subview ma-workbench" id="rules-view-multi-agent-admin"[\s\S]*?<\/section>\s*<!-- 7\. 实时告警中心 Tab -->/);
  assert.ok(multiAgentAdminMatch, 'rules-view-multi-agent-admin found');
  const multiAgentAdminSection = multiAgentAdminMatch[0];

  assert.ok(multiAgentAdminSection.includes('id="ma-tab-agents"'), 'must include Agent 专家 tab');
  assert.ok(!multiAgentAdminSection.includes('id="ma-tab-skills"'), 'must NOT include ma-tab-skills inside Agent 与协作');
  assert.ok(!multiAgentAdminSection.includes('id="ma-panel-skills"'), 'ma-panel-skills must be outside ma-config-fields');
  assert.ok(!multiAgentAdminSection.includes('id="ma-panel-runtimes"'), 'ma-panel-runtimes must be outside ai-center');
  assert.ok(multiAgentAdminSection.includes('id="ma-tab-bindings"') && multiAgentAdminSection.includes('全局治理与配额'), 'must rename ma-tab-bindings to 全局治理与配额');
  assert.ok(!multiAgentAdminSection.includes('id="ma-tab-squads"'), 'must NOT include ma-tab-squads under Agent 与协作');
  assert.ok(!multiAgentAdminSection.includes('id="ma-squad-kpi-ribbon"'), 'squad KPI ribbon must not be duplicated in Agent 与协作');

  // 4. Verify legacy SRE & component binding cards/modals are removed, while Global Governance remains
  assert.ok(!html.includes('id="ma-binding-kpi-ribbon"'), 'binding KPI ribbon must be removed');
  assert.ok(!html.includes('id="ma-kpi-binding-count"'), 'binding count KPI must be removed');
  assert.ok(!html.includes('id="ma-kpi-sre-agent"'), 'SRE agent KPI must be removed');
  assert.ok(!html.includes('id="ma-kpi-fallback-agent"'), 'fallback agent KPI must be removed');
  assert.ok(!html.includes('id="modal-binding-editor"'), 'modal-binding-editor must be removed');
  assert.ok(!html.includes('id="modal-diagnosis-preflight"'), 'modal-diagnosis-preflight must be removed');
  assert.ok(!html.includes('id="ma-binding-table"'), 'ma-binding-table must be removed');
  assert.ok(!html.includes('id="btn-save-sre-policy"'), 'btn-save-sre-policy must be removed');
  assert.ok(!html.includes('🛡️ SRE 诊断专有策略与辩论门禁'), 'SRE specific card must be removed');
  assert.ok(!html.includes('🧩 业务组件与 Agent 责任链分工'), 'component binding card must be removed');
  assert.ok(html.includes('id="ma-kpi-governance-summary"'), 'must include governance summary KPI');
  assert.ok(html.includes('class="ma-sre-policy-grid"'), 'must keep policy grid class for governance card');
  assert.ok(html.includes('⚡ 全平台运行时限与算力配额治理'), 'must include global governance card');
  assert.ok(html.includes('id="btn-save-governance-policy"'), 'must include direct save button for governance policy');
  assert.ok(html.includes('id="ma-unsaved-changes-banner"'), 'must include unsaved changes banner');
  assert.ok(html.includes('id="btn-banner-discard-config"'), 'must include discard button in banner');
  assert.ok(html.includes('id="btn-banner-sync-config"'), 'must include sync button in banner');
  assert.ok(html.includes('⏱️ 执行时限控制 (Timeouts & SLAs)'), 'must include Timeouts & SLAs group');
  assert.ok(html.includes('💰 算力与成本预算 (Inference Budget)'), 'must include Budgets group');

  // 4.1 Hover tooltip cues and field titles
  assert.ok(html.includes('class="field-help-tip"'), 'must include field-help-tip visual cues');
  assert.ok(html.includes('id="ma-budget-input"'), 'must include ma-budget-input');
  assert.ok(html.includes('全任务所有专家累计消耗的输入 Token 总水表'), 'ma-budget-input must explain cumulative water meter in title');
  assert.ok(html.includes('全任务所有专家累计生成的输出 Token 总水表'), 'ma-budget-output must explain cumulative water meter in title');
  assert.ok(html.includes('整个多 Agent 诊断任务全生命周期的最长保护时限'), 'ma-job-timeout must explain task lifecycle in title');
  assert.ok(html.includes('部署上下文总上限（0 为自动获取，最大支持 1048576）'), 'ai-cfg-contextwindow must explain 0 is auto-detect in title');
  assert.ok(html.includes('单次最大输出 Token 上限（默认 8192）'), 'ai-cfg-maxtokens must explain single-turn limit in title');

  // 5. Functional runtime simulation with VM
  const domNodes = new Map();
  const makeElement = (tag, id = '') => ({
    tagName: tag.toUpperCase(),
    id,
    value: '',
    textContent: '',
    innerText: '',
    innerHTML: '',
    hidden: id === 'ma-agent-editor',
    disabled: false,
    style: {},
    classList: {
      classes: new Set(),
      add(c) { this.classes.add(c); },
      remove(c) { this.classes.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (this.classes.has(c)) this.classes.delete(c); else this.classes.add(c);
        } else if (force) this.classes.add(c);
        else this.classes.delete(c);
      },
      has(c) { return this.classes.has(c); },
      contains(c) { return this.classes.has(c); }
    },
    children: [],
    attributes: {},
    setAttribute(k, v) { this.attributes[k] = String(v); },
    getAttribute(k) { return this.attributes[k]; },
    append(...nodes) { this.children.push(...nodes); },
    appendChild(node) { this.children.push(node); return node; },
    replaceChildren(...nodes) { this.children = nodes; },
    querySelector: () => null,
    querySelectorAll: () => [],
    focus() {}
  });

  const getElementById = id => {
    if (!domNodes.has(id)) domNodes.set(id, makeElement('div', id));
    return domNodes.get(id);
  };

  const context = vm.createContext({
    window: { app: {}, location: { origin: 'https://manager.test' } },
    localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
    document: {
      getElementById,
      querySelector: selector => null,
      querySelectorAll: selector => {
        if (selector === '.tab-pane') {
          return ['dashboard', 'skills', 'runtimes', 'ai-center', 'squad-tasks'].map(name => getElementById('pane-' + name));
        }
        return [];
      },
      addEventListener: () => {},
      createElement: tag => makeElement(tag),
      body: makeElement('body')
    },
    console,
    setTimeout: (fn) => fn(),
    clearTimeout: () => {}
  });

  // Load modules
  const loadModule = name => {
    const code = fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8');
    vm.runInContext(code, context);
  };

  loadModule('core');
  loadModule('rules');
  loadModule('multi_agent');
  loadModule('squads');

  const app = context.window.app;
  app.currentUser = { username: 'admin', role: 'admin' };

  // Test switchTab("ai-center"), switchTab("skills"), switchTab("runtimes") page titles
  app.switchTab('ai-center');
  assert.equal(getElementById('page-title').innerText, 'AI 配置中心');
  assert.ok(getElementById('page-desc').innerText.includes('AI 配置中心') || getElementById('page-desc').innerText.includes('集中管理'));

  app.loadSkillsTab = () => {};
  app.switchTab('skills');
  assert.equal(getElementById('page-title').innerText, '共享技能库');

  app.refreshMultiAgentRuntimes = () => {};
  app.switchTab('runtimes');
  assert.equal(getElementById('page-title').innerText, '执行器与环境');

  // Verify runtime KPI ribbon calculation
  app.multiAgentRuntimes = [
    { id: 'rt-1', name: 'Node 1', approved: true, online: true, agents: [{ id: 'opencode', available: true }, { id: 'codex', available: false }] },
    { id: 'rt-2', name: 'Node 2', approved: false, online: false, agents: [{ id: 'claude', available: true }] },
  ];
  app.filterMultiAgentRuntimes();
  assert.equal(getElementById('ma-runtime-kpi-total').textContent, '2');
  assert.equal(getElementById('ma-runtime-kpi-online').textContent, '1 / 1');
  assert.equal(getElementById('ma-runtime-kpi-pending').textContent, '1');
  assert.equal(getElementById('ma-runtime-kpi-executors').textContent, '2');

  // Test switchMultiAgentAdminTab("squads" / "skills" / "runtimes") redirect to top-level tabs
  let redirectedTab = null;
  const originalSwitchTab = app.switchTab;
  app.switchTab = tab => { redirectedTab = tab; return originalSwitchTab.call(app, tab); };
  app.switchMultiAgentAdminTab('squads');
  assert.equal(redirectedTab, 'squad-tasks', 'switchMultiAgentAdminTab("squads") must redirect to "squad-tasks"');
  app.switchMultiAgentAdminTab('skills');
  assert.equal(redirectedTab, 'skills', 'switchMultiAgentAdminTab("skills") must redirect to "skills"');
  app.switchMultiAgentAdminTab('runtimes');
  assert.equal(redirectedTab, 'runtimes', 'switchMultiAgentAdminTab("runtimes") must redirect to "runtimes"');

  // Test switchTab("squad-tasks") activates squad loads
  let squadsRendered = false;
  let squadTasksLoaded = false;
  app.renderAgentSquads = () => { squadsRendered = true; };
  app.loadSquadTasks = () => { squadTasksLoaded = true; };
  app.loadGlobalSquadTasks = () => {};
  app.multiAgentConfig = { agents: [{ id: 'a1', name: '专家1' }], squads: [], bindings: [] };
  app.switchTab('squad-tasks');
  assert.equal(squadsRendered, true, 'switching to squad-tasks must trigger renderAgentSquads');
  assert.equal(squadTasksLoaded, true, 'switching to squad-tasks must trigger loadSquadTasks');

  // Test renderMultiAgentConfig updates binding KPI ribbon
  app.multiAgentConfig = {
    revision: 1,
    agents: [
      { id: 'sre-1', name: 'SRE专家' },
      { id: 'fb-1', name: '兜底专家' },
      { id: 'osd-1', name: 'OSD专家' }
    ],
    sre_agent_id: 'sre-1',
    general_agent_id: 'fb-1',
    job_timeout_hours: 16,
    inference_budget: { max_calls: 1024 },
    bindings: [
      { component: 'OSD', agent_id: 'osd-1', fallback_agent_id: 'fb-1', file_access: { mode: 'custom', include: ['**/osd/**'], exclude: [] } }
    ]
  };

  app.renderMultiAgentConfig();
  assert.equal(getElementById('ma-kpi-governance-summary').textContent, '全局 16h · 1024次');

  // Test Scheme A: Dirty state tracking, banner display, discard, and local save buttons
  assert.equal(getElementById('ma-unsaved-changes-banner').style.display, 'none', 'banner must be hidden initially');
  app.markMultiAgentConfigDirty();
  assert.equal(app.multiAgentConfigDirty, true, 'dirty flag must be true');
  assert.equal(getElementById('ma-unsaved-changes-banner').style.display, 'flex', 'banner must show flex when dirty');
  assert.equal(getElementById('btn-save-governance-policy').classList.has('btn-warning'), true, 'save governance button must have btn-warning class');
  assert.equal(getElementById('ma-publish-config').classList.has('btn-warning'), true, 'publish button must have btn-warning class');

  // Test discardMultiAgentConfigChanges
  app.currentUser = { role: 'admin', username: 'admin' };
  app.multiAgentRequest = async (path) => ({
    revision: 1,
    agents: [{ id: 'sre-1', name: 'SRE专家' }],
    sre_agent_id: 'sre-1',
    squads: [],
    bindings: []
  });
  await app.discardMultiAgentConfigChanges();
  assert.equal(app.multiAgentConfigDirty, false, 'dirty flag must be false after discard');
  assert.equal(getElementById('ma-unsaved-changes-banner').style.display, 'none', 'banner must be hidden after discard');
  assert.equal(getElementById('btn-save-governance-policy').classList.has('btn-primary'), true, 'save governance button must restore btn-primary class');

  // Test publishMultiAgentConfig clears dirty banner
  app.markMultiAgentConfigDirty();
  assert.equal(getElementById('ma-unsaved-changes-banner').style.display, 'flex', 'banner must show again when marked dirty');
  app.multiAgentRequest = async (path, method, body) => ({
    ...body,
    revision: 2,
    agents: [{ id: 'sre-1', name: 'SRE专家' }],
    squads: [],
    bindings: []
  });
  await app.publishMultiAgentConfig();
  assert.equal(app.multiAgentConfigDirty, false, 'dirty flag must be false after publish');
  assert.equal(getElementById('ma-unsaved-changes-banner').style.display, 'none', 'banner must be hidden after publish');

  console.log('AI Center, Squad Tasks, and Bindings Layout tests passed cleanly!');
}

run().catch(err => {
  console.error(err);
  process.exitCode = 1;
});
