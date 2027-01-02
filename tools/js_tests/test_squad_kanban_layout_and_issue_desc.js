const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/index.html'), 'utf8');
const styleCss = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/css/style.css'), 'utf8');
const maCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');

// 1. 验证 index.html 移除内联 max-height: 480px 限制，释放屏幕下方空间
const issuesBodyLine = indexHtml.split('\n').find(l => l.includes('id="ma-issues-body"')) || '';
assert.ok(issuesBodyLine.length > 0, 'index.html must contain #ma-issues-body');
assert.ok(!issuesBodyLine.includes('max-height: 480px'), '#ma-issues-body must not have inline max-height: 480px');

// 2. 验证 style.css 自适应看板列宽与满屏高度规则
assert.ok(styleCss.includes('.ma-kanban-column.is-empty-col'), 'CSS must define .ma-kanban-column.is-empty-col');
assert.ok(styleCss.includes('.ma-issue-desc-text'), 'CSS must define .ma-issue-desc-text');
assert.ok(styleCss.includes('.ma-issue-desc-toggle'), 'CSS must define .ma-issue-desc-toggle');
assert.ok(styleCss.includes('.ma-canvas-grid.ma-canvas-kanban-mode #ma-issues-body'), 'CSS must remove height cap in kanban mode');
const issueCardCss = styleCss.slice(styleCss.indexOf('.ma-issue-card {'), styleCss.indexOf('.ma-issue-card:hover'));
assert.ok(issueCardCss.includes('flex-shrink: 0'), '.ma-issue-card must set flex-shrink: 0 so flex column never squashes card height');
assert.ok(!issueCardCss.includes('overflow: hidden'), '.ma-issue-card must not clip vertical overflow');
const kanbanListCss = styleCss.slice(styleCss.indexOf('.ma-kanban-list {'), styleCss.indexOf('/* 6. Multica Inspector'));
assert.ok(kanbanListCss.includes('min-height: 0'), '.ma-kanban-list must set min-height: 0 for proper flex scrolling');
assert.ok(indexHtml.includes('class="ma-inspector-edge-rail"'), 'index.html must include left-edge quick return rail');
assert.ok(styleCss.includes('width: calc(100% - 44px)'), 'inspector panel must default to near-full width calc(100% - 44px)');

// 3. 验证 multi_agent.js 渲染 issue 描述、支持长描述展开/收起及空列自适应标记
assert.ok(maCode.includes('ma-issue-desc-wrap'), 'multi_agent.js must render issue description wrapper');
assert.ok(maCode.includes('is-empty-col'), 'multi_agent.js must tag empty kanban columns with is-empty-col');

function makeNode(tag = 'div') {
  const classes = new Set();
  const children = [];
  return {
    tagName: tag.toUpperCase(),
    _className: '',
    get className() { return Array.from(classes).join(' '); },
    set className(v) {
      classes.clear();
      String(v || '').split(/\s+/).filter(Boolean).forEach(c => classes.add(c));
      this._className = v;
    },
    classList: {
      add(...cs) { cs.forEach(c => classes.add(c)); },
      remove(...cs) { cs.forEach(c => classes.delete(c)); },
      toggle(c, force) {
        if (force === true) { classes.add(c); return true; }
        if (force === false) { classes.delete(c); return false; }
        if (classes.has(c)) { classes.delete(c); return false; }
        classes.add(c);
        return true;
      },
      contains(c) { return classes.has(c); },
    },
    style: {},
    dataset: {},
    children,
    textContent: '',
    innerHTML: '',
    title: '',
    append(...nodes) { children.push(...nodes); },
    replaceChildren(...nodes) { children.length = 0; children.push(...nodes); },
    querySelectorAll() { return []; },
    querySelector() { return null; },
  };
}

const issuesContainer = makeNode('div');
const canvasGrid = makeNode('div');
const elements = {
  'ma-issues': issuesContainer,
  'ma-canvas-grid': canvasGrid,
  'ma-view': { value: 'board' },
  'ma-issue-count-badge': makeNode('span'),
};

const app = {
  multiAgentJob: null,
  multiAgentDetailID: null,
  escape(s) { return String(s || ''); },
  formatTaskDuration() { return { text: '-', rawText: '-', isRunning: false, ms: 0 }; },
  getAgentAvatar() { return '🤖'; },
  getDiagnosisContextStatus() { return ''; },
  setMultiAgentWorkbenchMode() {},
  updateMultiAgentJobControls() {},
  updateMultiAgentCurrentJobBar() {},
  setMultiAgentMessage() {},
  renderMultiAgentFinalDiagnosis() {},
  applyWorkbenchViewMode() {},
  renderMultiAgentSquadRibbon() {},
  renderMultiAgentMetricsRibbon() {},
  renderMultiAgentLogData() {},
  renderMultiAgentProblems() {},
  renderMultiAgentFiles() {},
  renderSquadAcceptance() {},
  initWorkbenchSplitResizer() {},
  initWorkbenchKeyboardShortcuts() {},
  updateMultiAgentDAGRibbonActive() {},
  renderMultiAgentDAGRibbon() {},
  renderMultiAgentDetail() {},
  renderMultiAgentFinalReport() {},
  renderMultiAgentBlackboard() {},
  syncMultiAgentViewButtons() {},
  updateMultiAgentTopbar() {},
  renderSquadStatusStrip() {},
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) {
      if (!elements[id]) elements[id] = makeNode('div');
      return elements[id];
    },
    querySelector(sel) { return sel === '.ma-canvas-grid' ? canvasGrid : null; },
    querySelectorAll() { return []; },
    createElement(tag) { return makeNode(tag); },
    createTextNode(t) { return { textContent: t }; },
  },
  console,
  Date,
  Set,
  Map,
};

vm.createContext(sandbox);
vm.runInContext(maCode, sandbox);

const longQuestion = '深入排查 Ceph OSD 12 在 08:40~08:45 期间出现连续 slow request 与心跳超时的根本原因，并核对网络丢包、磁盘 IO 延迟及 PG 状态切换记录。'.repeat(2);

app.multiAgentJob = {
  id: 'job_1',
  kind: 'squad',
  status: 'running',
  config: { agents: [{ id: 'sre', name: 'SRE' }] },
  issues: [
    {
      id: 'iss_1',
      kind: 'stage',
      title: 'OSD 慢请求排查',
      question: longQuestion,
      agent_id: 'sre',
      status: 'in_progress',
      attempts: 1,
    },
  ],
  runs: [],
  blackboard: { events: [], hypotheses: [] },
};

app.renderMultiAgentJob();

assert.strictEqual(issuesContainer.className, 'ma-kanban-board');
assert.strictEqual(issuesContainer.children.length, 4);
const emptyCols = issuesContainer.children.filter(c => c.classList.contains('is-empty-col'));
const activeCols = issuesContainer.children.filter(c => !c.classList.contains('is-empty-col'));
assert.strictEqual(emptyCols.length, 3, '3 empty columns should have is-empty-col');
assert.strictEqual(activeCols.length, 1, '1 active column should not have is-empty-col');

const listEl = activeCols[0].children[1];
const cardEl = listEl.children[0];
const descWrap = cardEl.children.find(c => c.classList && c.classList.contains('ma-issue-desc-wrap'));
assert.ok(descWrap, 'issue card must render ma-issue-desc-wrap for issue.question');
const descTextEl = descWrap.children[0];
const toggleBtn = descWrap.children[1];
assert.ok(descTextEl.classList.contains('is-clamped'), 'long description should start clamped');
assert.strictEqual(descTextEl.textContent, longQuestion);
assert.ok(toggleBtn && toggleBtn.textContent.includes('展开全文'), 'long description must show expand toggle');

// 点击展开全文应取消 is-clamped
toggleBtn.onclick({ stopPropagation() {} });
assert.strictEqual(descTextEl.classList.contains('is-clamped'), false, 'clicking expand must unclamp description');
assert.ok(toggleBtn.textContent.includes('收起'), 'button text must change to collapse');

console.log('PASS: test_squad_kanban_layout_and_issue_desc.js');
