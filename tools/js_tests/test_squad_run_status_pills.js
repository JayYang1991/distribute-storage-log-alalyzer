require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createDOMFixture() {
  const roots = new Map();

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this._textContent = undefined;
      this._innerHTML = '';
      this.title = '';
      this.className = '';
      const classSet = new Set();
      this.classList = {
        add: (c) => classSet.add(c),
        remove: (c) => classSet.delete(c),
        contains: (c) => classSet.has(c) || (this.className && this.className.split(/\s+/).includes(c)),
      };
    }
    get innerHTML() {
      return this._innerHTML;
    }
    set innerHTML(html) {
      this._innerHTML = html;
      this.children = [];
    }
    get textContent() {
      if (this._textContent !== undefined) return this._textContent;
      if (this.children.length === 0) return this._innerHTML.replace(/<[^>]+>/g, '');
      return this.children.map(c => typeof c === 'string' ? c : (c.textContent || '')).join('');
    }
    set textContent(v) {
      this._textContent = v;
      this.children = [];
    }
    append(...nodes) {
      nodes.forEach(n => {
        if (typeof n === 'string') {
          const textNode = new Element('text');
          textNode.textContent = n;
          this.children.push(textNode);
        } else if (n) {
          this.children.push(n);
        }
      });
    }
    replaceChildren(...nodes) {
      this.children = [];
      this.append(...nodes);
    }
    querySelectorAll(selector) {
      const results = [];
      const match = (el) => {
        if (!el || typeof el !== 'object') return false;
        if (selector.startsWith('.')) {
          const cls = selector.slice(1);
          return (el.className && el.className.split(/\s+/).includes(cls)) || (el.classList && el.classList.contains(cls));
        }
        if (selector.startsWith('#')) return el.id === selector.slice(1);
        return el.tag === selector;
      };
      const walk = (node) => {
        if (match(node)) results.push(node);
        if (node.children) node.children.forEach(walk);
      };
      this.children.forEach(walk);
      return results;
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  const document = {
    getElementById: (id) => roots.get(id) || null,
    createElement: (tag) => new Element(tag),
    createTextNode: (txt) => {
      const el = new Element('text');
      el.textContent = txt;
      return el;
    },
    querySelectorAll: (selector) => {
      const all = [];
      roots.forEach(root => all.push(...root.querySelectorAll(selector)));
      return all;
    },
    querySelector: (selector) => document.querySelectorAll(selector)[0] || null,
  };

  ['ma-detail', 'ma-selected-issue-title', 'ma-selected-issue-badges', 'ma-tab-count-thread', 'ma-tab-count-evidence', 'ma-tab-count-audit', 'ma-tab-count-terminal', 'ma-guidance-input', 'ma-guidance-card', 'ma-issues', 'ma-view'].forEach(id => {
    const node = new Element();
    node.id = id;
    roots.set(id, node);
  });

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    requestAnimationFrame: (cb) => cb(),
  });

  for (const name of ['multi_agent', 'squads']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'), context);
  }

  const app = context.window.app;
  app.escape = (v) => String(v);
  app.getAgentAvatar = () => '🤖';
  for (const name of ['setMultiAgentWorkbenchMode', 'updateMultiAgentCurrentJobBar', 'setMultiAgentMessage', 'renderMultiAgentSquadRibbon', 'renderMultiAgentMetricsRibbon', 'renderMultiAgentDAGRibbon', 'renderMultiAgentLogData', 'updateMultiAgentDAGRibbonActive', 'updateMultiAgentLiveProgress', 'showNotification']) {
    app[name] = () => {};
  }

  return { app, roots };
}

function runTests() {
  const { app, roots } = createDOMFixture();

  // Test case: A squad member issue with multiple runs exhibiting failed, timed_out, succeeded, cancelled, running
  const memberIssue = {
    id: 'issue-worker-1',
    parent_id: 'issue-leader',
    kind: 'squad_member',
    agent_id: 'storage-agent',
    title: '分析 OSD 心跳日志与锁竞争',
    status: 'in_progress',
    attempts: 3
  };

  const runs = [
    { id: 'run-1', issue_id: 'issue-worker-1', status: 'failed', started_at: '2026-11-06T08:00:00Z', completed_at: '2026-11-06T08:01:00Z', output: 'Evidence registration failed' },
    { id: 'run-2', issue_id: 'issue-worker-1', status: 'timed_out', started_at: '2026-11-06T08:02:00Z', completed_at: '2026-11-06T08:05:00Z', output: '[EXECUTOR OUTPUT START]\n' },
    { id: 'run-3', issue_id: 'issue-worker-1', status: 'succeeded', started_at: '2026-11-06T08:06:00Z', completed_at: '2026-11-06T08:08:00Z', output: 'Finding finalized' },
    { id: 'run-4', issue_id: 'issue-worker-1', status: 'cancelled', started_at: '2026-11-06T08:09:00Z', completed_at: '2026-11-06T08:10:00Z', output: 'Cancelled by user' },
    { id: 'run-5', issue_id: 'issue-worker-1', status: 'running', started_at: '2026-11-06T08:11:00Z', output: 'Running active step...' },
  ];

  app.multiAgentJob = {
    id: 'job-squad-100',
    kind: 'squad',
    status: 'in_progress',
    config: {
      agents: [
        { id: 'storage-agent', name: '存储专职专家' }
      ]
    },
    messages: [],
    evidence: [],
    issues: [
      { id: 'issue-root', kind: 'root', title: '小队根任务', status: 'in_progress' },
      { id: 'issue-leader', kind: 'squad_leader', title: '任务规划', status: 'done' },
      memberIssue
    ],
    runs
  };

  app.multiAgentDetailID = memberIssue.id;
  app.multiAgentInspectorTab = 'terminal';
  app.multiAgentSelectedRunID = 'run-2'; // Focus on the timed_out run
  app.multiAgentUserSelectedRun = true;

  app.renderMultiAgentDetail(true);

  const detailEl = roots.get('ma-detail');
  assert.ok(detailEl, 'ma-detail container must exist');

  // Verify Attempt Pills
  const pills = detailEl.querySelectorAll('.ma-attempt-pill');
  assert.equal(pills.length, 5, `Expected 5 attempt pills, got ${pills.length}`);

  // Pill 1: failed
  assert.ok(pills[0].className.includes('failed'), `Pill 1 should have 'failed' class: ${pills[0].className}`);
  assert.ok(pills[0].textContent.includes('失败'), `Pill 1 text should indicate 失败: ${pills[0].textContent}`);
  assert.ok(pills[0].textContent.includes('🔴'), `Pill 1 should show red circle icon`);

  // Pill 2: timed_out - CRITICAL ASSERTION: MUST NOT BE 'success' OR '成功'!
  assert.ok(pills[1].className.includes('timed_out'), `Pill 2 MUST have 'timed_out' class: ${pills[1].className}`);
  assert.ok(!pills[1].className.includes('success'), `Pill 2 MUST NOT have 'success' class: ${pills[1].className}`);
  assert.ok(pills[1].textContent.includes('超时'), `Pill 2 text MUST indicate 超时: ${pills[1].textContent}`);
  assert.ok(!pills[1].textContent.includes('成功'), `Pill 2 text MUST NOT claim 成功: ${pills[1].textContent}`);
  assert.ok(pills[1].textContent.includes('⏰'), `Pill 2 should show alarm clock icon: ${pills[1].textContent}`);

  // Pill 3: succeeded
  assert.ok(pills[2].className.includes('success'), `Pill 3 should have 'success' class: ${pills[2].className}`);
  assert.ok(pills[2].textContent.includes('成功'), `Pill 3 text should indicate 成功: ${pills[2].textContent}`);
  assert.ok(pills[2].textContent.includes('🟢'), `Pill 3 should show green circle icon`);

  // Pill 4: cancelled
  assert.ok(pills[3].className.includes('cancelled'), `Pill 4 should have 'cancelled' class: ${pills[3].className}`);
  assert.ok(pills[3].textContent.includes('已取消'), `Pill 4 text should indicate 已取消: ${pills[3].textContent}`);
  assert.ok(pills[3].textContent.includes('⚪'), `Pill 4 should show white/muted circle icon`);

  // Pill 5: running
  assert.ok(pills[4].className.includes('running'), `Pill 5 should have 'running' class: ${pills[4].className}`);
  assert.ok(pills[4].textContent.includes('运行中'), `Pill 5 text should indicate 运行中: ${pills[4].textContent}`);
  assert.ok(pills[4].textContent.includes('🔵'), `Pill 5 should show blue circle icon`);

  // Verify Terminal Summary Text for timed_out run
  const summaryTextEl = detailEl.querySelector('.ma-terminal-summary-text');
  assert.ok(summaryTextEl, 'Terminal summary text should be present');
  assert.ok(summaryTextEl.textContent.includes('⏰ 执行超时'), `Summary text should indicate 执行超时, got: ${summaryTextEl.textContent}`);

  console.log('✔ All run status pill regression assertions passed successfully.');
}

runTests();
