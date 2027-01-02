const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function makeClassList(el) {
  const set = new Set();
  return {
    add(...cls) { cls.forEach(c => set.add(c)); el._syncClassName(); },
    remove(...cls) { cls.forEach(c => set.delete(c)); el._syncClassName(); },
    toggle(c, force) {
      if (force === undefined) {
        if (set.has(c)) set.delete(c); else set.add(c);
      } else if (force) {
        set.add(c);
      } else {
        set.delete(c);
      }
      el._syncClassName();
      return set.has(c);
    },
    contains(c) { return set.has(c); },
    _set: set,
  };
}

class MockElement {
  constructor(id = '', tagName = 'div') {
    this.id = id;
    this.tagName = tagName.toUpperCase();
    this.children = [];
    this.style = {
      _props: {},
      setProperty(k, v) { this._props[k] = v; },
      removeProperty(k) { delete this._props[k]; },
      getPropertyValue(k) { return this._props[k] || ''; },
    };
    this.dataset = {};
    this.attributes = {};
    this.listeners = {};
    this.value = '';
    this.textContent = '';
    this.innerHTML = '';
    this.hidden = false;
    this.title = '';
    this.classList = makeClassList(this);
    this._className = '';
  }
  _syncClassName() {
    this._className = Array.from(this.classList._set).join(' ');
  }
  get className() { return this._className; }
  set className(val) {
    this._className = String(val || '');
    this.classList._set.clear();
    this._className.split(/\s+/).filter(Boolean).forEach(c => this.classList._set.add(c));
  }
  setAttribute(k, v) { this.attributes[k] = String(v); }
  getAttribute(k) { return this.attributes[k]; }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = [...nodes]; }
  addEventListener(type, fn) {
    if (!this.listeners[type]) this.listeners[type] = [];
    this.listeners[type].push(fn);
  }
  dispatchEvent(type, event = {}) {
    (this.listeners[type] || []).forEach(fn => fn({ preventDefault() {}, ...event }));
  }
  getBoundingClientRect() { return { left: 0, width: 1000, top: 0, height: 600 }; }
  querySelectorAll() { return []; }
  querySelector() { return null; }
}

function buildContext() {
  const elements = new Map();
  const reg = (id, tag = 'div') => {
    const e = new MockElement(id, tag);
    elements.set(id, e);
    return e;
  };

  const modal = reg('modal-diagnosis');
  modal.classList.add('active');
  const canvasGrid = reg('ma-canvas-grid');
  canvasGrid.className = 'ma-canvas-grid ma-canvas-master-detail';
  reg('ma-issues-panel', 'section');
  reg('ma-issues-body');
  reg('ma-issues-toggle-icon', 'span');
  reg('btn-toggle-issues-panel', 'button');
  reg('ma-split-resizer');
  reg('ma-inspector-panel', 'section');
  reg('ma-issues');
  reg('ma-view', 'select').value = 'tree';
  reg('ma-window-start', 'input');
  reg('ma-window-end', 'input');
  reg('ma-window-time-error');
  reg('ma-squad-ribbon');
  reg('ma-squad-members');
  reg('ma-detail');
  reg('ma-history-filter-type', 'select');
  reg('ma-history-filter-status', 'select');
  reg('ma-history-search-input', 'input');
  reg('ma-current-job-status-pill', 'span');
  reg('ma-current-job-desc', 'span');
  reg('ma-current-job-time', 'span');
  reg('wf-ai-symptom-input', 'textarea');
  reg('ma-report-scroll-container', 'div');
  reg('btn-report-scroll-top', 'button').hidden = true;
  reg('btn-ma-prev-issue', 'button');
  reg('btn-ma-next-issue', 'button');
  reg('btn-ma-expand-inspector', 'button');
  reg('ma-inspector-step-counter', 'span');
  reg('ma-issues-filter-input', 'input');
  reg('ma-squad-context-drawer-backdrop').hidden = true;

  const tabBtns = ['thread', 'terminal', 'findings', 'audit'].map(tab => {
    const b = new MockElement(`tab-${tab}`, 'button');
    b.dataset.tab = tab;
    return b;
  });

  const docListeners = {};
  const storage = new Map();
  const localStorage = {
    getItem: k => (storage.has(k) ? storage.get(k) : null),
    setItem: (k, v) => storage.set(k, String(v)),
    removeItem: k => storage.delete(k),
  };

  const ctx = {
    console,
    Date,
    Math,
    Number,
    String,
    Array,
    Object,
    Set,
    Map,
    states: { in_progress: '进行中', done: '已完成', todo: '待处理', failed: '失败', blocked: '阻塞' },
    setInterval: () => 1,
    clearInterval: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage,
    el: id => {
      if (!elements.has(id)) elements.set(id, new MockElement(id));
      return elements.get(id);
    },
    document: {
      getElementById: id => {
        if (!elements.has(id)) elements.set(id, new MockElement(id));
        return elements.get(id);
      },
      createElement: tag => new MockElement('', tag),
      querySelector: sel => {
        if (sel === '.ma-canvas-grid') return canvasGrid;
        return null;
      },
      querySelectorAll: sel => {
        if (sel === '.ma-inspector-tab-btn') return tabBtns;
        return [];
      },
      addEventListener: (type, fn) => {
        if (!docListeners[type]) docListeners[type] = [];
        docListeners[type].push(fn);
      },
      removeEventListener: (type, fn) => {
        if (docListeners[type]) docListeners[type] = docListeners[type].filter(f => f !== fn);
      },
    },
    window: {},
  };
  ctx.window = ctx;
  ctx.app = {
    escape: s => String(s || ''),
    getAgentAvatar: () => '🤖',
    showNotification: () => {},
    renderMultiAgentDetail: () => {},
    renderMultiAgentMetricsRibbon: () => {},
    renderMultiAgentEvents: () => {},
    renderMultiAgentDag: () => {},
    renderMultiAgentBlackboard: () => {},
    renderMultiAgentGuidance: () => {},
    renderMultiAgentLogDataProcess: () => {},
    renderMultiAgentFinalDiagnosis: () => {},
    applyWorkbenchViewMode: () => {},
    setMultiAgentWorkbenchMode: () => {},
    renderSquadAcceptance: () => {},
    renderSquadStatusStrip: () => {},
    formatTaskDuration: () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 }),
  };

  const maCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');
  vm.runInNewContext(maCode, ctx);

  return { app: ctx.app, elements, localStorage, docListeners, tabBtns };
}

function testHTMLAndCSSGuards() {
  const html = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/index.html'), 'utf8');
  const css = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/css/style.css'), 'utf8');

  assert.ok(html.includes('id="ma-split-resizer"'), 'index.html must include #ma-split-resizer');
  assert.ok(html.includes('id="ma-time-presets"'), 'index.html must include #ma-time-presets');
  assert.ok(html.includes('applyDiagnosisTimePreset(15)'), 'index.html must wire 15m preset');
  assert.ok(html.includes('<textarea id="ma-squad-composer-input"'), 'index.html must upgrade composer input to textarea');
  assert.ok(html.includes('id="ma-composer-char-count"'), 'index.html must include #ma-composer-char-count');
  assert.ok(html.includes('id="btn-ma-shortcut-help"'), 'index.html must include #btn-ma-shortcut-help');
  assert.ok(html.includes('quickFilterMultiAgentHistory'), 'index.html must wire quickFilterMultiAgentHistory');
  assert.ok(html.includes('id="btn-print-final-report"'), 'index.html must include #btn-print-final-report');
  assert.ok(html.includes('id="btn-report-scroll-top"'), 'index.html must include #btn-report-scroll-top');
  assert.ok(html.includes('id="ma-symptom-templates"'), 'index.html must include #ma-symptom-templates');
  assert.ok(html.includes('id="ma-inspector-backdrop"'), 'index.html must include #ma-inspector-backdrop');
  assert.ok(html.includes('id="btn-ma-close-inspector"'), 'index.html must include #btn-ma-close-inspector');
  assert.ok(html.includes('id="btn-ma-prev-issue"'), 'index.html must include #btn-ma-prev-issue');
  assert.ok(html.includes('id="btn-ma-next-issue"'), 'index.html must include #btn-ma-next-issue');
  assert.ok(html.includes('id="btn-open-squad-inspector"'), 'index.html must include #btn-open-squad-inspector');
  assert.ok(html.includes('id="ma-view-segmented"'), 'index.html must include #ma-view-segmented');
  assert.ok(html.includes('id="ma-issues-filter-bar"'), 'index.html must include #ma-issues-filter-bar');
  assert.ok(html.includes('id="ma-inspector-step-counter"'), 'index.html must include #ma-inspector-step-counter');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-squad-workbench .sre-workbench-subtabs-bar'), 'style.css must compact subtabs bar');
  assert.ok(css.includes('.ma-split-resizer'), 'style.css must define .ma-split-resizer');
  assert.ok(css.includes('.ma-inspector-backdrop'), 'style.css must define .ma-inspector-backdrop');
  assert.ok(css.includes('.ma-inspector-nav-bar'), 'style.css must define .ma-inspector-nav-bar');
  assert.ok(css.includes('.ma-time-preset-btn'), 'style.css must define .ma-time-preset-btn');
  assert.ok(css.includes('.ma-composer-textarea'), 'style.css must define .ma-composer-textarea');
  assert.ok(css.includes('.is-running-pulse'), 'style.css must define .is-running-pulse');
  assert.ok(css.includes('#ma-history-table thead th'), 'style.css must define sticky history table header');
  assert.ok(css.includes('.ma-symptom-templates'), 'style.css must define .ma-symptom-templates');
  assert.ok(css.includes('.ma-report-scroll-top-btn'), 'style.css must define .ma-report-scroll-top-btn');
  assert.ok(css.includes('.ma-drawer-quote-btn'), 'style.css must define .ma-drawer-quote-btn');
  assert.ok(css.includes('.ma-dag-node.is-running'), 'style.css must define .ma-dag-node.is-running');
  assert.ok(css.includes('.is-inspector-open #ma-inspector-panel'), 'style.css must define Slide-Over inspector panel');
  assert.ok(css.includes('.is-inspector-expanded #ma-inspector-panel'), 'style.css must define expanded inspector state');
  assert.ok(css.includes('.ma-view-segmented'), 'style.css must define .ma-view-segmented');
  assert.ok(css.includes('.ma-issues-filter-pill'), 'style.css must define .ma-issues-filter-pill');
  assert.ok(css.includes('.ma-card-quick-btn'), 'style.css must define .ma-card-quick-btn');
  console.log('✔ testHTMLAndCSSGuards passed');
}

function testCollapseAndKanbanModes() {
  const { app, elements } = buildContext();
  const grid = elements.get('ma-canvas-grid');
  app.toggleIssuesPanel(false);
  assert.equal(grid.classList.contains('is-issues-collapsed'), true, 'Collapsing issues panel adds is-issues-collapsed');
  app.toggleIssuesPanel(true);
  assert.equal(grid.classList.contains('is-issues-collapsed'), false, 'Expanding issues panel removes is-issues-collapsed');

  app.multiAgentJob = {
    id: 'job-1',
    kind: 'squad',
    status: 'in_progress',
    config: { agents: [{ id: 'a1', name: '网络专家' }] },
    issues: [{ id: 'iss-1', title: '排查网络', status: 'in_progress', agent_id: 'a1', kind: 'squad_member' }],
    runs: [],
  };
  elements.get('ma-view').value = 'board';
  app.renderMultiAgentJob();
  assert.equal(grid.classList.contains('ma-canvas-kanban-mode'), true, 'Kanban view adds ma-canvas-kanban-mode');
  elements.get('ma-view').value = 'tree';
  app.renderMultiAgentJob();
  assert.equal(grid.classList.contains('ma-canvas-kanban-mode'), false, 'Tree view removes ma-canvas-kanban-mode');
  console.log('✔ testCollapseAndKanbanModes passed');
}

function testSplitResizerAndTimePresets() {
  const { app, elements, localStorage, docListeners } = buildContext();
  const resizer = elements.get('ma-split-resizer');
  const grid = elements.get('ma-canvas-grid');

  app.initWorkbenchSplitResizer();
  resizer.dispatchEvent('mousedown', { clientX: 420 });
  (docListeners.mousemove || []).forEach(fn => fn({ clientX: 420 }));
  (docListeners.mouseup || []).forEach(fn => fn({}));

  assert.equal(grid.style.getPropertyValue('--ma-split-left-width'), '420px');
  assert.equal(localStorage.getItem('ma_split_left_width'), '420px');

  resizer.dispatchEvent('dblclick');
  assert.equal(grid.style.getPropertyValue('--ma-split-left-width'), '');
  assert.equal(localStorage.getItem('ma_split_left_width'), null);

  app.applyDiagnosisTimePreset(15);
  assert.match(elements.get('ma-window-start').value, /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/);
  assert.match(elements.get('ma-window-end').value, /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/);
  app.applyDiagnosisTimePreset(0);
  assert.equal(elements.get('ma-window-start').value, '');
  assert.equal(elements.get('ma-window-end').value, '');
  console.log('✔ testSplitResizerAndTimePresets passed');
}

function testSquadRibbonLocateAndKeyboardShortcuts() {
  const { app, elements, docListeners } = buildContext();
  app.multiAgentJob = {
    id: 'job-2',
    kind: 'squad',
    status: 'in_progress',
    config: { agents: [{ id: 'a1', name: '网络专家' }, { id: 'a2', name: '存储专家' }] },
    issues: [
      { id: 'iss-1', title: '网络丢包分析', status: 'done', agent_id: 'a1', kind: 'squad_member' },
      { id: 'iss-2', title: 'OSD 延迟排查', status: 'in_progress', agent_id: 'a2', kind: 'squad_member' },
    ],
    runs: [{ id: 'run-2', issue_id: 'iss-2', status: 'running' }],
  };
  app.multiAgentDetailID = 'iss-1';
  app.renderMultiAgentSquadRibbon(app.multiAgentJob);
  const members = elements.get('ma-squad-members').children;
  assert.equal(members.length, 2);
  // Click second agent capsule -> filters and focuses iss-2
  members[1].onclick();
  assert.equal(app.multiAgentFilterAgentID, 'a2');
  assert.equal(app.multiAgentDetailID, 'iss-2');

  app.initWorkbenchKeyboardShortcuts();
  let switchedTab = null;
  app.switchMultiAgentInspectorTab = (t) => { switchedTab = t; };
  app.multiAgentDetailID = 'iss-1';
  (docListeners.keydown || []).forEach(fn => fn({ key: 'j', target: { tagName: 'DIV' }, preventDefault() {} }));
  assert.equal(app.multiAgentDetailID, 'iss-2', 'j key moves to next issue');
  (docListeners.keydown || []).forEach(fn => fn({ key: 'k', target: { tagName: 'DIV' }, preventDefault() {} }));
  assert.equal(app.multiAgentDetailID, 'iss-1', 'k key moves to previous issue');
  (docListeners.keydown || []).forEach(fn => fn({ key: '2', target: { tagName: 'DIV' }, preventDefault() {} }));
  assert.equal(switchedTab, 'terminal', '2 key switches to terminal tab');
  // Inside INPUT should be ignored
  (docListeners.keydown || []).forEach(fn => fn({ key: 'j', target: { tagName: 'INPUT' }, preventDefault() {} }));
  assert.equal(app.multiAgentDetailID, 'iss-1', 'shortcuts ignored when typing in INPUT');
  console.log('✔ testSquadRibbonLocateAndKeyboardShortcuts passed');
}

function testHistoryQuickFilterAndRunningElapsed() {
  const { app, elements } = buildContext();
  elements.get('ma-history-filter-type').value = 'all';
  elements.get('ma-history-filter-status').value = 'all';
  app.multiAgentAllJobsList = [
    { id: 'j1', kind: 'squad', status: 'in_progress', title: '任务1' },
    { id: 'j2', kind: 'diagnosis', status: 'done', title: '任务2' },
  ];
  app.renderMultiAgentHistoryTable = () => {};

  app.quickFilterMultiAgentHistory('status', 'in_progress');
  assert.equal(elements.get('ma-history-filter-status').value, 'in_progress');
  assert.equal(app.multiAgentJobsList.length, 1);
  assert.equal(app.multiAgentJobsList[0].id, 'j1');

  app.quickFilterMultiAgentHistory('reset');
  assert.equal(elements.get('ma-history-filter-status').value, 'all');
  assert.equal(app.multiAgentJobsList.length, 2);

  let notified = '';
  app.showNotification = msg => { notified = msg; };
  app.showWorkbenchShortcutsHelp();
  assert.ok(notified.includes('J / K'), 'showWorkbenchShortcutsHelp must notify shortcut summary');

  const runningJob = {
    id: 'j-run',
    kind: 'squad',
    status: 'in_progress',
    created_at: new Date(Date.now() - 65000).toISOString(),
    issues: [{ id: 'iss-r', status: 'in_progress' }],
  };
  app.multiAgentJob = runningJob;
  app.updateMultiAgentCurrentJobBar(runningJob);
  assert.equal(elements.get('ma-current-job-status-pill').classList.contains('is-running-pulse'), true);
  assert.match(elements.get('ma-current-job-time').textContent, /已运行 \d{2}:\d{2}/);
  app.updateMultiAgentCurrentJobBar(null);
  assert.equal(elements.get('ma-current-job-status-pill').classList.contains('is-running-pulse'), false);
  console.log('✔ testHistoryQuickFilterAndRunningElapsed passed');
}

function testTemplatesPrintAndScrollTop() {
  const { app, elements } = buildContext();
  app.applyDiagnosisSymptomTemplate('disk');
  assert.ok(elements.get('wf-ai-symptom-input').value.includes('磁盘/OSD'), 'disk template populates symptom textarea');

  const scroller = elements.get('ma-report-scroll-container');
  const topBtn = elements.get('btn-report-scroll-top');
  let scrolledTo = null;
  scroller.scrollTo = (opts) => { scrolledTo = opts; };
  app.initReportScrollTopWatcher();
  scroller.scrollTop = 300;
  scroller.dispatchEvent('scroll');
  assert.equal(topBtn.hidden, false, 'scroll-to-top button shows after scrolling down');
  app.scrollReportToTop();
  assert.equal(scrolledTo?.top, 0);
  assert.equal(scrolledTo?.behavior, 'smooth');
  scroller.scrollTop = 40;
  scroller.dispatchEvent('scroll');
  assert.equal(topBtn.hidden, true, 'scroll-to-top button hides near top');
  console.log('✔ testTemplatesPrintAndScrollTop passed');
}

function testSlideOverInspectorFlow() {
  const { app, elements, docListeners } = buildContext();
  const grid = elements.get('ma-canvas-grid');
  app.multiAgentJob = {
    id: 'job-slide',
    kind: 'squad',
    status: 'in_progress',
    issues: [
      { id: 'iss-1', title: '阶段 1' },
      { id: 'iss-2', title: '阶段 2' },
    ],
  };

  app.openMultiAgentInspector('iss-1');
  assert.equal(app.maInspectorOpen, true);
  assert.equal(grid.classList.contains('is-inspector-open'), true);
  assert.equal(elements.get('btn-ma-prev-issue').disabled, true);
  assert.equal(elements.get('btn-ma-next-issue').disabled, false);
  assert.equal(elements.get('ma-inspector-step-counter').textContent, '1 / 2');

  app.stepMultiAgentIssue(1);
  assert.equal(app.multiAgentDetailID, 'iss-2');
  assert.equal(elements.get('btn-ma-prev-issue').disabled, false);
  assert.equal(elements.get('btn-ma-next-issue').disabled, true);
  assert.equal(elements.get('ma-inspector-step-counter').textContent, '2 / 2');

  app.setMultiAgentIssuesView('board');
  assert.equal(elements.get('ma-view').value, 'board');
  app.setIssuesStatusFilter('running');
  assert.equal(app.multiAgentIssuesStatusFilter, 'running');
  elements.get('ma-issues-filter-input').value = '阶段';
  app.onIssuesFilterChange();
  assert.equal(app.multiAgentIssuesKeyword, '阶段');

  app.toggleMultiAgentInspectorExpand();
  assert.equal(grid.classList.contains('is-inspector-expanded'), true);

  app.initWorkbenchKeyboardShortcuts();
  // When drawer is open, Escape must not close inspector
  elements.get('ma-squad-context-drawer-backdrop').hidden = false;
  (docListeners.keydown || []).forEach(fn => fn({ key: 'Escape', target: { tagName: 'DIV' }, preventDefault() {} }));
  assert.equal(app.maInspectorOpen, true);

  // When drawer is closed, Escape closes inspector back to full-screen board
  elements.get('ma-squad-context-drawer-backdrop').hidden = true;
  (docListeners.keydown || []).forEach(fn => fn({ key: 'Escape', target: { tagName: 'DIV' }, preventDefault() {} }));
  assert.equal(app.maInspectorOpen, false);
  assert.equal(grid.classList.contains('is-inspector-open'), false);
  assert.equal(grid.classList.contains('is-inspector-expanded'), false);
  console.log('✔ testSlideOverInspectorFlow passed');
}

testHTMLAndCSSGuards();
testCollapseAndKanbanModes();
testSplitResizerAndTimePresets();
testSquadRibbonLocateAndKeyboardShortcuts();
testHistoryQuickFilterAndRunningElapsed();
testTemplatesPrintAndScrollTop();
testSlideOverInspectorFlow();
console.log('🎉 All workbench UX enhancement tests passed!');
