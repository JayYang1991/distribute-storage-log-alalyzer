require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const roots = new Map();
  const document = { activeElement: null };

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this._className = '';
      this.hidden = false;
      this.parent = null;
      this.classList = {
        _set: new Set(),
        toggle(cls, val) {
          if (val === undefined) {
            if (this._set.has(cls)) this._set.delete(cls);
            else this._set.add(cls);
          } else if (val) {
            this._set.add(cls);
          } else {
            this._set.delete(cls);
          }
        },
        remove(cls) { this._set.delete(cls); },
        add(cls) { this._set.add(cls); },
        contains(cls) { return this._set.has(cls); }
      };
    }
    set className(val) {
      this._className = val || '';
      this.classList._set.clear();
      (val || '').split(/\s+/).filter(Boolean).forEach(c => this.classList._set.add(c));
    }
    get className() {
      return this._className || '';
    }
    append(...nodes) {
      nodes.forEach(node => {
        if (typeof node === 'string') {
          const t = new Element('#text');
          t.textContent = node;
          t.parent = this;
          this.children.push(t);
        } else if (node) {
          node.parent = this;
          this.children.push(node);
        }
      });
    }
    replaceChildren(...nodes) {
      this.children.forEach(c => { if (c) c.parent = null; });
      this.children = [];
      this.append(...nodes);
    }
    scrollIntoView() { this.scrolled = true; }
    querySelectorAll(selector) {
      const match = [];
      const traverse = (n) => {
        if (!n) return;
        if (selector.startsWith('#')) {
          if (n.id === selector.slice(1)) match.push(n);
        } else if (selector.startsWith('.')) {
          if (n.className && n.className.split(/\s+/).includes(selector.slice(1))) match.push(n);
        } else if (n.tag === selector) {
          match.push(n);
        }
        (n.children || []).forEach(traverse);
      };
      traverse(this);
      return match;
    }
    querySelector(selector) {
      const res = this.querySelectorAll(selector);
      return res[0] || null;
    }
  }

  const find = (node, id) => {
    if (!node) return null;
    if (node.id === id) return node;
    for (const child of node.children || []) {
      const res = find(child, id);
      if (res) return res;
    }
    return null;
  };

  document.getElementById = id => {
    for (const root of roots.values()) {
      const res = find(root, id);
      if (res) return res;
    }
    return null;
  };
  document.createElement = tag => new Element(tag);
  document.createTextNode = text => {
    const el = new Element('#text');
    el.textContent = text;
    return el;
  };
  document.querySelectorAll = selector => {
    const match = [];
    roots.forEach(root => {
      match.push(...root.querySelectorAll(selector));
    });
    return match;
  };
  document.querySelector = selector => {
    const res = document.querySelectorAll(selector);
    return res[0] || null;
  };

  [
    'ma-workbench-view-switcher', 'btn-ma-view-report', 'btn-ma-view-board', 'btn-ma-view-console',
    'btn-toggle-report-mode', 'ma-final-diagnosis-panel', 'ma-final-diagnosis-body', 'ma-final-verdict-badge',
    'ma-detail', 'ma-selected-issue-title', 'ma-selected-issue-badges',
    'ma-tab-count-thread', 'ma-tab-count-evidence', 'ma-tab-count-audit', 'ma-tab-count-terminal',
    'ma-guidance-input', 'ma-guidance-card', 'ma-issues', 'ma-view', 'ma-cancel', 'btn-ma-delete-job',
    'ma-dag-ribbon', 'ma-dag-nodes', 'ma-dag-flow-summary', 'ma-issues-panel', 'ma-inspector-panel',
    'ma-job-select', 'diag-modal-title', 'ma-current-label', 'ma-dag-label',
    'ma-guidance-title', 'ma-guidance-description', 'ma-guidance-submit', 'ma-guidance-list',
    'ma-squad-resume-workbench', 'ma-blackboard-card', 'ma-acceptance-card',
    'ma-squad-ribbon', 'ma-metrics-ribbon', 'ma-problems', 'ma-issue-count-badge',
    'btn-toggle-terminal-fullscreen', 'pane-squad-tasks', 'ma-squad-tasks', 'ma-squad-task-message'
  ].forEach(id => {
    const node = new Element();
    node.id = id;
    roots.set(id, node);
  });

  const canvasGrid = new Element('div');
  canvasGrid.className = 'ma-canvas-grid';
  roots.set('canvas-grid', canvasGrid);

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    requestAnimationFrame: cb => cb()
  });

  for (const name of ['multi_agent', 'squads']) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'),
      context
    );
  }

  const app = context.window.app;
  app.escape = val => String(val || '');
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });
  app.getAgentAvatar = () => '🤖';
  app.formatMarkdown = text => `<div class="rendered-markdown">${text}</div>`;
  app.showNotification = () => {};
  app.copyToClipboard = async () => true;
  app.openModal = () => {};
  app.closeModal = () => {};
  app.switchDiagnosisTab = () => {};
  app.switchTab = () => {};
  app.setMultiAgentWorkbenchMode = () => {};
  app.updateMultiAgentJobControls = () => {};
  app.updateMultiAgentCurrentJobBar = () => {};
  app.setMultiAgentMessage = () => {};
  app.renderMultiAgentSquadRibbon = () => {};
  app.renderMultiAgentMetricsRibbon = () => {};
  app.renderMultiAgentDAGRibbon = () => {};
  app.renderMultiAgentLogData = () => {};
  app.updateMultiAgentDAGRibbonActive = () => {};
  app.updateMultiAgentLiveProgress = () => {};

  return { app, document, get: id => document.getElementById(id) };
}

async function testReportViewLandingAndThreeModes() {
  const { app, get } = fixture();

  const completedJob = {
    id: 'squad-job-done',
    kind: 'squad',
    status: 'done',
    config: {
      agents: [
        { id: 'leader-1', name: '架构总协调' },
        { id: 'osd-expert', name: '存储专家' }
      ]
    },
    issues: [
      {
        id: 'issue-root',
        kind: 'root',
        title: '小队根任务',
        status: 'done'
      },
      {
        id: 'issue-leader-plan',
        kind: 'squad_leader',
        title: '任务验收标准规划',
        agent_id: 'leader-1',
        status: 'done'
      },
      {
        id: 'issue-leader-review',
        kind: 'squad_leader',
        title: '综合终审与验收交付',
        agent_id: 'leader-1',
        status: 'done',
        dependencies: ['issue-leader-plan'],
        result: {
          verdict: 'root_cause_found',
          root_cause_component: 'dsware_osd',
          summary: '确认为 OSD 缓存池写满导致降级。',
          report: '### 交付报告\n\n1. OSD 核心写瓶颈已被锁定。\n2. 推荐调大 ring buffer。',
          suggested_actions: [
            { title: '调整 Ring Buffer', description: '执行 ring_buf_tune.sh', risk_level: 'low', command: 'sh /opt/tune.sh' }
          ],
          acceptance_checks: [
            { criterion_id: 'C1', status: 'passed', reason: 'IO 延时已恢复正常' }
          ]
        }
      }
    ],
    runs: [
      { id: 'run-plan', issue_id: 'issue-leader-plan', status: 'completed', output: 'Plan done' },
      { id: 'run-review', issue_id: 'issue-leader-review', status: 'completed', output: 'Review done' }
    ],
    evidence: [
      { id: 'ev-101', file: 'osd.log', line_start: 10, line_end: 20, content: 'cache exhausted' }
    ]
  };

  // 1. Simulate opening squad workbench in 'report' mode (or selecting completed job)
  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/')) return completedJob;
    return [];
  };

  await app.openSquadWorkbench('squad-job-done', 'report');

  assert.equal(app.multiAgentWorkbenchView, 'report', 'Preferred view mode should be applied as report');
  assert.equal(get('btn-ma-view-report').classList.contains('active'), true, 'Report view button must be active');
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'block', 'Final report panel must be displayed');
  assert.equal(get('ma-final-diagnosis-panel').classList.contains('ma-final-report-immersive'), true, 'Panel must have immersive report class');
  assert.equal(get('btn-toggle-report-mode').textContent, '🧭 切换至看板', 'Toggle button in header should read 🧭 切换至看板');

  // Verify cited evidence is rendered
  const allButtons = get('ma-final-diagnosis-body').querySelectorAll('button');
  const evButton = allButtons.find(b => (b.innerHTML || '').includes('ev-101'));
  assert.ok(evButton, 'Final report must render cited evidence button for ev-101');

  // 2. Switch to 'board' mode
  app.switchMultiAgentWorkbenchView('board');
  assert.equal(app.multiAgentWorkbenchView, 'board', 'Workbench view should switch to board');
  assert.equal(get('btn-ma-view-board').classList.contains('active'), true, 'Board button must be active');
  assert.equal(get('btn-ma-view-report').classList.contains('active'), false, 'Report button must be inactive');
  assert.equal(get('btn-toggle-report-mode').textContent, '📑 全屏报告', 'Toggle button in header should read 📑 全屏报告');

  // 3. Switch to 'console' mode
  app.switchMultiAgentWorkbenchView('console');
  assert.equal(app.multiAgentWorkbenchView, 'console', 'Workbench view should switch to console');
  assert.equal(get('btn-ma-view-console').classList.contains('active'), true, 'Console button must be active');
  assert.equal(app.multiAgentInspectorTab, 'terminal', 'Inspector tab must switch to terminal in console view mode');

  console.log('✔ testReportViewLandingAndThreeModes passed successfully!');
}

async function testLeaderMultiRoundJourneyAndAttemptSeparation() {
  const { app, get } = fixture();

  const multiRoundJob = {
    id: 'squad-journey-job',
    kind: 'squad',
    status: 'in_progress',
    config: {
      agents: [
        { id: 'leader-1', name: '队长架构师' },
        { id: 'worker-1', name: '存储排障员' }
      ]
    },
    issues: [
      { id: 'issue-root', kind: 'root', title: '小队根任务', status: 'in_progress' },
      { id: 'stage-lead-1', kind: 'squad_leader', agent_id: 'leader-1', title: '任务规划与标准固化', status: 'done' },
      { id: 'stage-work-1', kind: 'squad_member', agent_id: 'worker-1', title: '日志特征提取', status: 'done' },
      { id: 'stage-lead-2', kind: 'squad_leader', agent_id: 'leader-1', title: '复核阶段结果并决定后续流程', status: 'in_progress', dependencies: ['stage-work-1'] }
    ],
    runs: [
      { id: 'run-lead-1', issue_id: 'stage-lead-1', status: 'completed', started_at: '2026-11-04T12:00:00Z', output: 'Stage 1 output' },
      { id: 'run-work-1', issue_id: 'stage-work-1', status: 'completed', started_at: '2026-11-04T12:02:00Z', output: 'Worker output' },
      // Stage 2 has 2 runs: Attempt 1 failed with timeout; Attempt 2 is currently running (Retry)
      { id: 'run-lead-2-att1', issue_id: 'stage-lead-2', status: 'failed', started_at: '2026-11-04T12:04:00Z', output: 'Lease timeout error in attempt 1' },
      { id: 'run-lead-2-att2', issue_id: 'stage-lead-2', status: 'running', started_at: '2026-11-04T12:06:00Z', output: 'Retrying task successfully in attempt 2' }
    ]
  };

  app.multiAgentJob = multiRoundJob;

  // 1. Inspect squad leader stage 2
  app.multiAgentDetailID = 'stage-lead-2';
  app.multiAgentSelectedRunID = 'run-lead-2-att2';
  app.switchMultiAgentInspectorTab('terminal', true);
  app.renderMultiAgentDetail(true);

  const detail = get('ma-detail');
  assert.ok(detail, 'Detail element must exist');

  // Verify Tier 1: Workflow Stepper
  const stepper = detail.querySelector('.ma-round-stepper');
  assert.ok(stepper, 'Tier 1 Workflow stepper must be rendered for multi-stage squad leader');
  const steps = stepper.children.filter(c => c.tag === 'button');
  assert.equal(steps.length, 2, 'Leader should have 2 workflow rounds (Plan & Complete/Review)');
  assert.match(steps[0].innerHTML, /R1: 验收规划/, 'Step 1 should be R1 规划');
  assert.match(steps[1].innerHTML, /R2: 验收交付/, 'Step 2 should be R2 交付');
  assert.match(steps[1].innerHTML, /\(2次尝试\)/, 'Step 2 should badge 2 attempts');
  assert.equal(steps[1].classList.contains('active'), true, 'Step 2 should be active');

  // Verify Tier 2: Execution Attempts Bar (Retries vs Normal runs)
  const attemptBar = detail.querySelector('.ma-attempt-bar');
  assert.ok(attemptBar, 'Tier 2 Execution attempts bar must be rendered when issue has retries');
  const attemptPills = attemptBar.children.filter(c => c.tag === 'button');
  assert.equal(attemptPills.length, 2, 'Must have 2 attempt pills');
  assert.match(attemptPills[0].innerHTML, /首次 Attempt #1/, 'First run must be labeled 首次 Attempt #1');
  assert.match(attemptPills[0].innerHTML, /失败/, 'First run was failed');
  assert.match(attemptPills[1].innerHTML, /重试 Attempt #2/, 'Second run must be labeled 重试 Attempt #2');
  assert.match(attemptPills[1].innerHTML, /运行中/, 'Second run is running');

  // Check terminal output of Attempt 2
  const pre = detail.querySelector('.ma-agent-terminal');
  assert.ok(pre, 'Terminal pre must exist');
  assert.match(pre.textContent, /Retrying task successfully in attempt 2/, 'Terminal should display active attempt 2 output');

  // Click Attempt 1 pill to verify history inspection
  attemptPills[0].onclick();
  assert.equal(app.multiAgentSelectedRunID, 'run-lead-2-att1', 'Selected run ID must switch to attempt 1');
  app.renderMultiAgentDetail(true);

  const updatedPre = detail.querySelector('.ma-agent-terminal');
  assert.match(updatedPre.textContent, /Lease timeout error in attempt 1/, 'Terminal should display attempt 1 error output after clicking pill');

  // 2. Click Round 1 step in Workflow Stepper to navigate back to Stage 1
  steps[0].onclick();
  assert.equal(app.multiAgentDetailID, 'stage-lead-1', 'Clicking Round 1 step must switch detail ID to stage-lead-1');
  app.renderMultiAgentDetail(true);
  const stage1Pre = detail.querySelector('.ma-agent-terminal');
  assert.match(stage1Pre.textContent, /Stage 1 output/, 'Terminal should display stage 1 output');

  console.log('✔ testLeaderMultiRoundJourneyAndAttemptSeparation passed successfully!');
}

async function testTerminalFilterAndFullscreen() {
  const { app, get } = fixture();
  const testJob = {
    id: 'job-filter',
    kind: 'squad',
    status: 'in_progress',
    issues: [{ id: 'iss-1', kind: 'squad_member', title: '过滤测试', status: 'running' }],
    runs: [{
      id: 'run-filter-1',
      issue_id: 'iss-1',
      status: 'running',
      output: 'Line 1: Normal startup\nLine 2: ERROR Disk read timeout\nLine 3: Retry after 1s\nLine 4: ERROR Cache write failed'
    }]
  };
  app.multiAgentJob = testJob;
  app.multiAgentDetailID = 'iss-1';
  app.switchMultiAgentInspectorTab('terminal', true);
  app.renderMultiAgentDetail(true);

  const detail = get('ma-detail');
  const pre = detail.querySelector('.ma-agent-terminal');
  assert.ok(pre, 'Terminal pre must exist');

  // Test filter
  app.multiAgentTerminalFilter = 'error';
  app.applyTerminalFilter(pre, testJob.runs[0].output);
  assert.match(pre.textContent, /已筛选匹配行 \(共 2 \/ 4 行/, 'Filter should match 2 lines');
  assert.match(pre.textContent, /Line 2: ERROR Disk read timeout/, 'Must contain Line 2');
  assert.match(pre.textContent, /Line 4: ERROR Cache write failed/, 'Must contain Line 4');
  assert.equal(pre.textContent.includes('Line 1: Normal startup'), false, 'Non-matching lines should be filtered out');

  // Test fullscreen toggle
  const termBlock = detail.querySelector('.ma-terminal-block');
  const fullBtn = detail.querySelector('#btn-toggle-terminal-fullscreen');
  assert.ok(fullBtn, 'Fullscreen button must exist');
  assert.equal(app.multiAgentTerminalFullscreen, false);

  app.toggleTerminalFullscreen(termBlock, fullBtn);
  assert.equal(app.multiAgentTerminalFullscreen, true, 'Fullscreen state should be true');
  assert.equal(termBlock.classList.contains('fullscreen'), true, 'Terminal block should have fullscreen class');
  assert.equal(fullBtn.textContent, '⛶ 还原', 'Button text should update to ⛶ 还原');

  app.toggleTerminalFullscreen(termBlock, fullBtn);
  assert.equal(app.multiAgentTerminalFullscreen, false, 'Fullscreen state should toggle back to false');
  assert.equal(fullBtn.textContent, '⛶ 最大化', 'Button text should update to ⛶ 最大化');

  console.log('✔ testTerminalFilterAndFullscreen passed successfully!');
}

async function testSquadTasksTableReportButton() {
  const { app, document } = fixture();
  app.currentUser = { username: 'admin' };

  const pane = document.getElementById('pane-squad-tasks');
  pane.style.display = 'block';

  const tbody = document.getElementById('ma-squad-tasks');

  const jobs = [
    { id: 'job-done', status: 'done', title: '已完成排查任务', created_at: new Date().toISOString() },
    { id: 'job-running', status: 'in_progress', title: '执行中排查任务', created_at: new Date().toISOString() }
  ];

  app.multiAgentRequest = async (path) => {
    if (path.startsWith('squad-tasks')) return jobs;
    return [];
  };

  await app.loadSquadTasks();
  clearTimeout(app.squadTaskTimer);

  const rows = tbody.children.filter(c => c.tag === 'tr');
  assert.equal(rows.length, 2, 'Must have 2 table rows');

  // Completed job row has "📑 查看报告" primary button
  const rowDone = rows[0];
  const buttonsDone = rowDone.querySelectorAll('button');
  const btnReport = buttonsDone.find(b => b.textContent.includes('查看报告'));
  assert.ok(btnReport, 'Completed job must display 查看报告 primary button');
  assert.equal(btnReport.className.includes('btn-primary'), true, 'Report button must be primary styled');

  // In-progress job row does NOT have "📑 查看报告" button
  const rowRunning = rows[1];
  const buttonsRunning = rowRunning.querySelectorAll('button');
  const btnReportRunning = buttonsRunning.find(b => b.textContent.includes('查看报告'));
  assert.equal(btnReportRunning, undefined, 'Running job must not show 查看报告 button');

  console.log('✔ testSquadTasksTableReportButton passed successfully!');
}

async function testAutoFallbackAndHighlightConsistency() {
  const { app, document, get } = fixture();

  // 1. In-progress job entering workbench without preferredMode
  const runningJob = {
    id: 'squad-job-running',
    kind: 'squad',
    status: 'in_progress',
    config: {
      agents: [{ id: 'leader-1', name: '队长' }, { id: 'worker-1', name: '排查员' }]
    },
    issues: [
      { id: 'issue-root', kind: 'root', title: '小队根任务', status: 'in_progress' },
      { id: 'issue-step-1', kind: 'squad_member', agent_id: 'worker-1', title: '节点探测', status: 'in_progress' }
    ]
  };

  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/')) return runningJob;
    return [];
  };

  // Jump into in-progress job
  await app.openSquadWorkbench('squad-job-running');
  assert.equal(app.multiAgentWorkbenchView, 'board', 'Running job must default to board view');
  assert.equal(get('btn-ma-view-board').classList.contains('active'), true, 'Board button must be active for running job');
  assert.equal(get('btn-ma-view-report').classList.contains('active'), false, 'Report button must NOT be active when viewing running job');
  assert.equal(get('ma-dag-ribbon').style.display, 'none', 'DAG ribbon defaults to collapsed in squad board view to avoid duplicating left stage tree');
  assert.notEqual(document.querySelector('.ma-canvas-grid').style.display, 'none', 'Master-detail canvas must be visible in board view');
  app.toggleSquadDagRibbon(true);
  assert.equal(get('ma-dag-ribbon').style.display, 'block', 'Toggling DAG ribbon on must reveal it');
  app.toggleSquadDagRibbon(false);

  // 2. Completed job WITHOUT report: must auto-fallback to board and NOT falsely highlight report button
  const doneJobNoReport = {
    id: 'squad-job-done-no-report',
    kind: 'squad',
    status: 'done',
    config: {
      agents: [{ id: 'leader-1', name: '队长' }]
    },
    issues: [
      { id: 'issue-root', kind: 'root', title: '根任务', status: 'done' },
      { id: 'issue-leader', kind: 'squad_leader', agent_id: 'leader-1', title: '协调', status: 'done' }
    ]
  };

  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/')) return doneJobNoReport;
    return [];
  };

  await app.openSquadWorkbench('squad-job-done-no-report');
  assert.equal(app.multiAgentWorkbenchView, 'board', 'Done job without report must auto-fallback to board view');
  assert.equal(get('btn-ma-view-board').classList.contains('active'), true, 'Board button must be active on fallback');
  assert.equal(get('btn-ma-view-report').classList.contains('active'), false, 'Report button must NOT be active when report is missing');

  // 3. Completed job WITH deliverable report: report button active, DAG ribbon strictly hidden
  const doneJobWithReport = {
    id: 'squad-job-done-with-report',
    kind: 'squad',
    status: 'done',
    config: {
      agents: [{ id: 'leader-1', name: '队长' }]
    },
    issues: [
      { id: 'issue-root', kind: 'root', title: '根任务', status: 'done' },
      {
        id: 'issue-leader',
        kind: 'squad_leader',
        agent_id: 'leader-1',
        title: '综合终审与交付',
        status: 'done',
        result: {
          verdict: 'root_cause_found',
          report: '# 交付结论\n系统恢复正常。'
        }
      }
    ]
  };

  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/')) return doneJobWithReport;
    return [];
  };

  await app.openSquadWorkbench('squad-job-done-with-report');
  assert.equal(app.multiAgentWorkbenchView, 'report', 'Completed job with report must resolve to report view');
  assert.equal(get('btn-ma-view-report').classList.contains('active'), true, 'Report button must be active');
  assert.equal(get('btn-ma-view-board').classList.contains('active'), false, 'Board button must not be active');
  assert.equal(get('ma-dag-ribbon').style.display, 'none', 'DAG ribbon must be strictly hidden in report mode');
  assert.equal(get('ma-final-diagnosis-panel').style.display, 'block', 'Final report panel must be displayed');

  console.log('✔ testAutoFallbackAndHighlightConsistency passed successfully!');
}

async function main() {
  await testReportViewLandingAndThreeModes();
  await testLeaderMultiRoundJourneyAndAttemptSeparation();
  await testTerminalFilterAndFullscreen();
  await testSquadTasksTableReportButton();
  await testAutoFallbackAndHighlightConsistency();
  console.log('All squad report view and console journey tests passed successfully!');
  process.exit(0);
}

main().catch(err => {
  console.error(err);
  process.exit(1);
});
