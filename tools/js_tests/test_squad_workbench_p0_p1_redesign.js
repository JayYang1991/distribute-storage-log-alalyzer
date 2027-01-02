require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createHarness() {
  const roots = new Map();
  const keyListeners = [];
  const document = {
    activeElement: null,
    addEventListener(type, fn) {
      if (type === 'keydown' && typeof fn === 'function') keyListeners.push(fn);
    }
  };

  class Element {
    constructor(tag = 'div', id = '') {
      this.tag = tag;
      this.tagName = tag.toUpperCase();
      this.id = id;
      this.children = [];
      this.style = {
        _props: {},
        display: '',
        setProperty(k, v) { this._props[k] = String(v); },
        getPropertyValue(k) { return this._props[k] || ''; }
      };
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this.title = '';
      this.placeholder = '';
      this.hidden = false;
      this.disabled = false;
      this.parent = null;
      this.attributes = {};
      this.selectedOptions = [];
      this._className = '';
      this._set = new Set();
      this.classList = {
        add: (...cls) => {
          cls.forEach(c => this._set.add(c));
          this._className = Array.from(this._set).join(' ');
        },
        remove: (...cls) => {
          cls.forEach(c => this._set.delete(c));
          this._className = Array.from(this._set).join(' ');
        },
        contains: c => this._set.has(c),
        toggle: (c, force) => {
          const next = force === undefined ? !this._set.has(c) : Boolean(force);
          if (next) this._set.add(c); else this._set.delete(c);
          this._className = Array.from(this._set).join(' ');
          return next;
        }
      };
    }
    set className(val) {
      this._className = val || '';
      this._set.clear();
      (val || '').split(/\s+/).filter(Boolean).forEach(c => this._set.add(c));
    }
    get className() {
      return this._className || '';
    }
    setAttribute(k, v) {
      this.attributes[k] = String(v);
      this[k] = v;
    }
    getAttribute(k) {
      return this.attributes[k];
    }
    append(...nodes) {
      nodes.forEach(n => {
        if (typeof n === 'string') {
          const t = new Element('#text');
          t.textContent = n;
          t.parent = this;
          this.children.push(t);
        } else if (n) {
          n.parent = this;
          this.children.push(n);
        }
      });
    }
    replaceChildren(...nodes) {
      this.children.forEach(c => { if (c) c.parent = null; });
      this.children = [];
      this.append(...nodes);
    }
    focus() { document.activeElement = this; }
    scrollIntoView() { this.scrolled = true; }
    setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
    querySelectorAll(selector) {
      const match = [];
      const walk = n => {
        if (!n) return;
        if (selector.startsWith('#')) {
          if (n.id === selector.slice(1)) match.push(n);
        } else if (selector.startsWith('.')) {
          if (n._set.has(selector.slice(1))) match.push(n);
        } else if (n.tagName === selector.toUpperCase()) {
          match.push(n);
        }
        (n.children || []).forEach(walk);
      };
      walk(this);
      return match;
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  const get = id => {
    if (!roots.has(id)) {
      roots.set(id, new Element('div', id));
    }
    return roots.get(id);
  };

  document.getElementById = id => {
    for (const root of roots.values()) {
      const hit = root.querySelector('#' + id);
      if (hit) return hit;
    }
    return get(id);
  };
  document.createElement = tag => new Element(tag);
  document.createTextNode = txt => {
    const t = new Element('#text');
    t.textContent = txt;
    return t;
  };
  document.querySelectorAll = selector => {
    const out = [];
    for (const root of roots.values()) {
      out.push(...root.querySelectorAll(selector));
    }
    return out;
  };
  document.querySelector = selector => document.querySelectorAll(selector)[0] || null;

  const canvasGrid = get('ma-canvas-grid');
  canvasGrid.className = 'ma-canvas-grid';

  [
    'modal-diagnosis', 'icon-diag-maximize', 'diag-modal-title', 'diag-tab-btn-rules', 'diag-tab-btn-multi-agent',
    'ma-workbench-topbar', 'ma-current-label', 'ma-current-job-status-pill', 'ma-current-job-desc', 'ma-current-job-time', 'ma-job-select',
    'ma-workbench-view-switcher', 'btn-ma-view-report', 'btn-ma-view-board', 'btn-ma-view-console',
    'btn-toggle-report-mode', 'ma-return-squad-tasks', 'ma-cancel', 'btn-ma-delete-job',
    'ma-squad-status-strip', 'ma-squad-ribbon', 'ma-squad-members', 'ma-metrics-ribbon',
    'ma-squad-drawer-triggers', 'btn-quick-acceptance', 'ma-quick-acceptance-text',
    'btn-squad-drawer-logkb', 'ma-drawer-logkb-count', 'btn-squad-drawer-directives', 'ma-drawer-directives-count',
    'btn-toggle-squad-dag',
    'ma-squad-completed-banner', 'ma-squad-completed-verdict', 'ma-squad-completed-summary', 'btn-squad-banner-view-report',
    'ma-final-diagnosis-panel', 'ma-final-diagnosis-body', 'ma-final-verdict-badge', 'ma-report-toc-container', 'ma-report-scroll-container',
    'ma-log-data-process', 'ma-log-data-records',
    'ma-dag-ribbon', 'ma-dag-label', 'ma-dag-flow-summary', 'ma-dag-nodes',
    'ma-issues-panel', 'ma-issues-body', 'ma-issues', 'ma-view', 'ma-issue-count-badge',
    'ma-inspector-panel', 'ma-selected-issue-title', 'ma-selected-issue-badges', 'ma-detail',
    'ma-tab-count-thread', 'ma-tab-count-terminal', 'ma-tab-count-evidence', 'ma-tab-count-audit',
    'ma-squad-unified-composer', 'wb-ma-squad-command-cockpit', 'wb-ma-squad-cockpit-body', 'wb-cockpit-popover-title',
    'wb-cockpit-tabs-bar', 'wb-btn-cockpit-tab-directive', 'wb-btn-cockpit-tab-inject',
    'wb-cockpit-pane-directive', 'wb-cockpit-pane-inject',
    'wb-cockpit-require-agents-group', 'wb-cockpit-exclude-agents-group', 'wb-cockpit-require-agents', 'wb-cockpit-exclude-agents',
    'wb-cockpit-directive-text', 'wb-cockpit-inject-agent', 'wb-cockpit-inject-component', 'wb-cockpit-inject-title', 'wb-cockpit-inject-instructions',
    'wb-ma-squad-directives-badge', 'wb-cockpit-directives-history', 'wb-cockpit-directives-list', 'wb-icon-squad-cockpit-toggle',
    'btn-composer-mode-discuss', 'btn-composer-mode-directive', 'btn-composer-mode-inject',
    'ma-squad-composer-hint', 'ma-squad-composer-input', 'ma-squad-composer-submit',
    'ma-blackboard-card', 'ma-guidance-card', 'ma-guidance-title', 'ma-guidance-description', 'ma-guidance-submit', 'ma-guidance-input', 'ma-guidance-list', 'ma-squad-resume-workbench',
    'ma-squad-context-drawer-backdrop', 'ma-squad-context-drawer', 'btn-close-squad-drawer',
    'btn-drawer-tab-acceptance', 'btn-drawer-tab-logkb', 'btn-drawer-tab-directives',
    'ma-drawer-pane-acceptance', 'ma-drawer-pane-logkb', 'ma-drawer-pane-directives',
    'ma-acceptance-card', 'ma-acceptance-toggle-icon', 'ma-acceptance-status', 'ma-acceptance-summary-stats', 'btn-toggle-acceptance', 'ma-acceptance-body', 'ma-acceptance-items', 'ma-drawer-acceptance-empty',
    'ma-squad-logkb-pretriage-card', 'ma-squad-logkb-pretriage-body', 'ma-drawer-logkb-empty',
    'ma-drawer-directives-list', 'ma-drawer-directives-empty', 'ma-drawer-audit-meta', 'btn-drawer-new-directive',
    'ma-problems', 'ma-message', 'ma-history-button', 'btn-ma-toggle-new'
  ].forEach(id => get(id));

  get('wb-ma-squad-cockpit-body').hidden = true;
  get('ma-squad-context-drawer-backdrop').hidden = true;
  get('ma-squad-completed-banner').hidden = true;
  get('ma-acceptance-body').style.display = 'none';

  const tabFindings = new Element('button');
  tabFindings.className = 'ma-inspector-tab-btn';
  tabFindings.dataset.tab = 'findings';
  const tabEvidence = new Element('button');
  tabEvidence.className = 'ma-inspector-tab-btn';
  tabEvidence.dataset.tab = 'evidence';
  const tabThread = new Element('button');
  tabThread.className = 'ma-inspector-tab-btn';
  tabThread.dataset.tab = 'thread';
  get('ma-inspector-panel').append(tabThread, tabEvidence, tabFindings);

  const notifications = [];
  const localStorageMap = {};
  const context = vm.createContext({
    window: {
      app: {},
      localStorage: {
        getItem: k => localStorageMap[k] || null,
        setItem: (k, v) => { localStorageMap[k] = String(v); }
      }
    },
    document,
    localStorage: {
      getItem: k => localStorageMap[k] || null,
      setItem: (k, v) => { localStorageMap[k] = String(v); }
    },
    console,
    setTimeout: fn => { if (typeof fn === 'function') fn(); return 1; },
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    Date,
    Math
  });

  ['multi_agent.js', 'squads.js', 'logkb.js'].forEach(file => {
    vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules', file), 'utf8'), context);
  });

  const app = context.window.app;
  app.currentUser = { username: 'alice', role: 'admin' };
  app.escape = v => String(v || '');
  app.escapeHtml = v => String(v || '');
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });
  app.formatMarkdown = md => `<p>${md}</p>`;
  app.getAgentAvatar = () => '🤖';
  app.showNotification = (msg, type) => notifications.push({ msg, type });
  app.openModal = id => get(id).classList.add('active');
  app.closeModal = id => get(id).classList.remove('active');
  app.switchDiagnosisTab = () => {};
  app.switchTab = () => {};
  app.switchWorkbenchSubTab = () => {};
  app.updateMultiAgentLiveProgress = () => {};

  return { app, get, notifications, keyListeners };
}

function testStaticHTMLAndCSSGuards() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../../internal/web/static/css/style.css'), 'utf8');

  for (const id of [
    'ma-workbench-topbar', 'ma-squad-status-strip', 'ma-squad-drawer-triggers',
    'ma-squad-completed-banner', 'btn-squad-banner-view-report',
    'ma-squad-context-drawer-backdrop', 'ma-squad-context-drawer',
    'btn-drawer-tab-acceptance', 'btn-drawer-tab-logkb', 'btn-drawer-tab-directives',
    'btn-toggle-squad-dag'
  ]) {
    assert.ok(html.includes(`id="${id}"`), `index.html must include #${id}`);
  }

  // Verify structural containment: wb-cockpit inside composer, acceptance & logkb inside drawer
  const composerIdx = html.indexOf('id="ma-squad-unified-composer"');
  const wbCockpitIdx = html.indexOf('id="wb-ma-squad-command-cockpit"');
  const composerModeIdx = html.indexOf('class="ma-composer-mode-bar"');
  assert.ok(composerIdx > 0 && wbCockpitIdx > composerIdx && wbCockpitIdx < composerModeIdx,
    'wb-ma-squad-command-cockpit must live inside #ma-squad-unified-composer above mode bar');

  const drawerIdx = html.indexOf('id="ma-squad-context-drawer"');
  const acceptanceIdx = html.indexOf('id="ma-acceptance-card"');
  const logkbIdx = html.indexOf('id="ma-squad-logkb-pretriage-card"');
  assert.ok(drawerIdx > 0 && acceptanceIdx > drawerIdx && logkbIdx > drawerIdx,
    'ma-acceptance-card and ma-squad-logkb-pretriage-card must live inside #ma-squad-context-drawer');

  // Ensure #btn-quick-acceptance appears only once (inside status strip)
  assert.equal(html.split('id="btn-quick-acceptance"').length - 1, 1, 'btn-quick-acceptance must have a unique ID');

  for (const rule of [
    '.ma-modal-squad-workbench', '.ma-modal-squad-standalone',
    '.ma-squad-status-strip', '.ma-squad-completed-banner',
    '.wb-composer-cockpit-popover', '.ma-squad-drawer-backdrop', '.ma-squad-drawer'
  ]) {
    assert.ok(css.includes(rule), `style.css must define ${rule}`);
  }

  console.log('✔ testStaticHTMLAndCSSGuards passed');
}

async function testWorkbenchShellAndViewSeparation() {
  const { app, get } = createHarness();

  const completedSquadJob = {
    id: 'squad-done-1',
    kind: 'squad',
    status: 'done',
    archive_id: 'cluster-arc.tar.gz',
    squad: { id: 'sq-diag', name: '存储排查小队', workflow_type: 'diagnostic', leader_agent_id: 'leader', member_ids: ['leader', 'net'] },
    config: { agents: [{ id: 'leader', name: '队长' }, { id: 'net', name: '网络专家' }] },
    issues: [
      { id: 'root', kind: 'root', title: '小队根任务', status: 'done' },
      {
        id: 'stage-leader',
        kind: 'squad_leader',
        agent_id: 'leader',
        title: '终审与验收交付',
        status: 'done',
        result: { verdict: 'root_cause_found', summary: '网卡丢包引起写入超时', report: '### 详细报告\n已确认网卡 drop。' }
      },
      { id: 'stage-net', kind: 'squad_member', agent_id: 'net', title: '网络排查', status: 'done' }
    ],
    runs: [
      { id: 'run-1', issue_id: 'stage-leader', status: 'completed', cleanup_status: 'cleaned' }
    ],
    acceptance: {
      status: 'passed',
      criteria: [{ id: 'C1', description: '检查网卡丢包', verification: 'ethtool' }],
      checks: [{ criterion_id: 'C1', status: 'passed', reason: '已核验' }]
    },
    logkb_pre_triage: [
      { component: 'network', bundle_name: 'Net KB', confidence_score: 0.92, matched_cards: ['c1'], top_triggers: ['rx_dropped'] }
    ],
    squad_directives: [
      { id: 'dir-1', directive: '优先核查丢包', require_agents: ['net'], status: 'applied', author: 'alice', created_at: new Date().toISOString() }
    ]
  };

  app.multiAgentRequest = async url => {
    if (url.startsWith('jobs/')) return completedSquadJob;
    return {};
  };

  // 1. Open in board mode explicitly -> must default tree view, standalone class, hidden report panel, visible completed banner
  await app.openSquadWorkbench('squad-done-1', 'board');
  assert.equal(get('ma-view').value, 'tree', 'openSquadWorkbench must default left panel to compact tree view');
  assert.equal(get('modal-diagnosis').classList.contains('ma-modal-squad-workbench'), true);
  assert.equal(get('modal-diagnosis').classList.contains('ma-modal-squad-standalone'), true);
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'none', 'Full report panel must NOT crowd squad board mode');
  assert.equal(get('ma-squad-completed-banner').hidden, false, 'Compact completion banner must display in squad board mode');
  assert.ok(get('ma-squad-completed-summary').textContent.includes('网卡丢包引起写入超时'));
  assert.equal(get('ma-guidance-card').hidden, true, 'Legacy guidance card must stay hidden in squad mode');
  assert.equal(get('ma-dag-ribbon').style.display, 'none', 'DAG ribbon must default to collapsed in squad mode');

  // 2. Squad metrics ribbon omits redundant 任务状态 and low-frequency 宿主隔离
  const metricText = get('ma-metrics-ribbon').children.map(c => c.innerHTML).join(' ');
  assert.ok(metricText.includes('成员阶段'), 'Squad metrics ribbon keeps stage progress');
  assert.equal(metricText.includes('任务状态'), false, 'Squad metrics ribbon must omit redundant 任务状态');
  assert.equal(metricText.includes('宿主隔离'), false, 'Squad metrics ribbon must move 宿主隔离 into drawer audit');

  // 3. Toggle DAG ribbon on demand
  app.toggleSquadDagRibbon(true);
  assert.equal(get('ma-dag-ribbon').style.display, 'block');
  assert.equal(get('btn-toggle-squad-dag').classList.contains('active'), true);
  app.toggleSquadDagRibbon(false);
  assert.equal(get('ma-dag-ribbon').style.display, 'none');

  // 4. Right slide-out Context Drawer (Option B): Acceptance / LogKB / Directives + Audit
  app.scrollToSquadAcceptance();
  assert.equal(app.squadContextDrawerOpen, true, 'scrollToSquadAcceptance opens the right drawer');
  assert.equal(get('ma-squad-context-drawer-backdrop').hidden, false);
  assert.equal(get('ma-drawer-pane-acceptance').hidden, false);
  assert.equal(get('ma-acceptance-body').style.display, 'block', 'Opening acceptance tab auto-expands criteria');

  assert.equal(get('btn-squad-drawer-logkb').hidden, false);
  assert.equal(get('ma-drawer-logkb-count').textContent, '1');
  app.openSquadContextDrawer('logkb');
  assert.equal(get('ma-drawer-pane-logkb').hidden, false);
  assert.equal(get('ma-drawer-pane-acceptance').hidden, true);
  assert.equal(get('ma-squad-logkb-pretriage-card').hidden, false);

  const readText = node => {
    if (!node) return '';
    return (node.textContent || '') + (node.children || []).map(readText).join(' ');
  };

  assert.equal(get('ma-drawer-directives-count').textContent, '1');
  app.openSquadContextDrawer('directives');
  assert.equal(get('ma-drawer-pane-directives').hidden, false);
  assert.equal(get('ma-drawer-directives-list').children.length, 1);
  assert.ok(readText(get('ma-drawer-audit-meta')).includes('100% 已安全回收'), 'Audit tab in drawer must show host workspace sanitation');

  // 5. Switching to report mode auto-closes drawer & hides banner/strip
  app.switchMultiAgentWorkbenchView('report');
  assert.equal(app.squadContextDrawerOpen, false, 'Switching to report mode closes drawer');
  assert.equal(get('ma-squad-context-drawer-backdrop').hidden, true);
  assert.equal(get('ma-squad-completed-banner').hidden, true);
  assert.equal(get('ma-squad-status-strip').style.display, 'none');
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'block');

  // 6. Switch back to board mode -> restores status strip & banner, keeps report panel hidden
  app.switchMultiAgentWorkbenchView('board');
  assert.equal(get('ma-squad-status-strip').style.display, '');
  assert.equal(get('ma-squad-completed-banner').hidden, false);
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'none');

  console.log('✔ testWorkbenchShellAndViewSeparation passed');
}

async function testUnifiedComposerUpwardPopoverAndDrawerViewerSync() {
  const { app, get, notifications, keyListeners } = createHarness();

  const runningJob = {
    id: 'squad-run-2',
    kind: 'squad',
    status: 'in_progress',
    owner: 'alice',
    can_manage: true,
    squad: { id: 'sq-1', name: '诊断小队', leader_agent_id: 'leader', member_ids: ['leader', 'net'] },
    config: { agents: [{ id: 'leader', name: '队长' }, { id: 'net', name: '网络专家' }] },
    issues: [
      { id: 'root', kind: 'root', title: '根任务', status: 'in_progress' },
      { id: 'stage-1', kind: 'squad_member', agent_id: 'net', title: '网卡诊断', status: 'in_progress' }
    ],
    runs: [{ id: 'r1', issue_id: 'stage-1', status: 'running' }],
    squad_directives: []
  };

  app.multiAgentJob = runningJob;
  app.squadTaskID = runningJob.id;
  app.multiAgentDetailID = 'stage-1';
  app.setMultiAgentWorkbenchMode(true);
  app.renderSquadCockpit(runningJob, 'wb-');

  // 1. Composer starts in discuss mode with popover collapsed
  assert.equal(get('wb-ma-squad-cockpit-body').hidden, true);
  assert.equal(get('wb-ma-squad-command-cockpit').classList.contains('is-collapsed'), true);

  // 2. Toggle directive mode -> expands popover in place; preserve discuss draft
  const input = get('ma-squad-composer-input');
  input.dataset.draftKey = 'squad-run-2:stage-1';
  input.value = '讨论草稿内容';
  app.onSquadComposerInput();

  app.setSquadComposerMode('directive');
  assert.equal(app.squadComposerMode, 'directive');
  assert.equal(get('wb-ma-squad-cockpit-body').hidden, false);
  assert.equal(get('wb-cockpit-pane-directive').hidden, false);
  assert.equal(get('wb-ma-squad-command-cockpit').classList.contains('is-collapsed'), false);
  assert.equal(input.value, '', 'Entering directive mode must not leak discuss draft');

  // Clicking directive again toggles back to discuss & restores draft
  app.setSquadComposerMode('directive');
  assert.equal(app.squadComposerMode, 'discuss');
  assert.equal(get('wb-ma-squad-cockpit-body').hidden, true);
  assert.equal(input.value, '讨论草稿内容', 'Returning to discuss restores stage draft');

  // 3. Submit directive directly via unified composer
  const calls = [];
  app.multiAgentRequest = async (url, method, body) => {
    calls.push({ url, method, body });
    return runningJob;
  };
  app.selectMultiAgentJob = async () => {};
  app.loadSquadTasks = async () => {};

  app.setSquadComposerMode('directive');
  app.toggleCockpitAgent('wb-', 'require', 'net');
  input.value = '优先抓包 eth0';
  await app.submitUnifiedSquadComposer();

  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, 'squad-tasks/squad-run-2/leader-directive');
  assert.deepEqual(Array.from(calls[0].body.require_agents), ['net']);
  assert.equal(calls[0].body.directive, '优先抓包 eth0');
  assert.equal(app.squadComposerMode, 'discuss', 'Successful directive submit collapses back to discuss');
  assert.equal(get('wb-ma-squad-cockpit-body').hidden, true);
  assert.equal(input.value, '讨论草稿内容');

  // 4. Submit inject failure keeps user text & stays in inject mode
  app.setSquadComposerMode('inject');
  get('wb-cockpit-inject-agent').value = 'net';
  get('wb-cockpit-inject-title').value = ''; // missing title triggers warning
  input.value = 'ethtool -S eth0';
  await app.submitUnifiedSquadComposer();
  assert.equal(app.squadComposerMode, 'inject', 'Validation failure keeps inject mode open');
  assert.equal(input.value, 'ethtool -S eth0', 'Validation failure preserves typed instructions');
  assert.ok(notifications.some(n => n.type === 'warning'));

  // Fill title and submit -> succeeds & collapses
  get('wb-cockpit-inject-title').value = '排查网卡丢包';
  await app.submitUnifiedSquadComposer();
  assert.equal(calls.length, 2);
  assert.equal(calls[1].url, 'squad-tasks/squad-run-2/inject-stage');
  assert.equal(calls[1].body.instructions, 'ethtool -S eth0');
  assert.equal(app.squadComposerMode, 'discuss');

  const readText = node => {
    if (!node) return '';
    return (node.textContent || '') + (node.children || []).map(readText).join(' ');
  };

  // 5. Viewer with 0 directives still sees drawer audit metadata and Escape closes drawer
  app.currentUser = { username: 'viewer', role: 'user' };
  runningJob.can_manage = false;
  app.renderSquadCockpit(runningJob, 'wb-');
  assert.ok(readText(get('ma-drawer-audit-meta')).includes('运行轮次'));
  assert.equal(get('btn-composer-mode-directive').hidden, true);
  assert.equal(get('btn-composer-mode-inject').hidden, true);

  app.openSquadContextDrawer('directives');
  assert.equal(app.squadContextDrawerOpen, true);
  keyListeners.forEach(fn => fn({ key: 'Escape' }));
  assert.equal(app.squadContextDrawerOpen, false, 'Escape key must close open context drawer');

  app.openSquadContextDrawer('acceptance');
  app.closeMultiAgentCenter();
  assert.equal(app.squadContextDrawerOpen, false, 'closeMultiAgentCenter must close open context drawer');

  // 6. Non-squad job keeps legacy metrics & guidance visibility
  app.multiAgentJob = {
    id: 'legacy-1',
    kind: 'diagnosis',
    status: 'in_progress',
    config: { agents: [] },
    issues: [{ id: 'root', kind: 'root', status: 'in_progress' }],
    runs: [{ id: 'r-legacy', status: 'running', cleanup_status: 'cleaned' }]
  };
  app.renderMultiAgentJob();
  const legacyMetrics = get('ma-metrics-ribbon').children.map(c => c.innerHTML).join(' ');
  assert.ok(legacyMetrics.includes('诊断状态'), 'Non-squad job preserves 诊断状态 metric');
  assert.ok(legacyMetrics.includes('宿主隔离'), 'Non-squad job preserves 宿主隔离 metric');
  assert.equal(get('ma-guidance-card').style.display, '', 'Non-squad job preserves guidance card');

  console.log('✔ testUnifiedComposerUpwardPopoverAndDrawerViewerSync passed');
}

async function run() {
  testStaticHTMLAndCSSGuards();
  await testWorkbenchShellAndViewSeparation();
  await testUnifiedComposerUpwardPopoverAndDrawerViewerSync();
  console.log('🎉 [test_squad_workbench_p0_p1_redesign.js] all assertions passed!');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
