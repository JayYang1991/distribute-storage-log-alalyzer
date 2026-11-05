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
      this.className = '';
      this.parent = null;
      this.classList = { toggle() {}, remove() {}, add() {} };
    }
    append(...nodes) {
      nodes.forEach(node => {
        node.parent = this;
        this.children.push(node);
      });
    }
    replaceChildren(...nodes) {
      this.children.forEach(node => { node.parent = null; });
      this.children = [];
      this.append(...nodes);
    }
    focus() { document.activeElement = this; }
    setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; }
    scrollIntoView() { this.scrolled = true; }
    querySelectorAll(selector) {
      const match = node => {
        if (!node) return false;
        if (selector.includes('.')) {
          const [tag, cls] = selector.split('.');
          if (tag && node.tag !== tag) return false;
          return (node.className || '').split(/\s+/).includes(cls);
        }
        return node.tag === selector;
      };
      const results = [];
      const walk = node => {
        if (match(node)) results.push(node);
        node.children.forEach(walk);
      };
      this.children.forEach(walk);
      return results;
    }
    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
    addEventListener() {}
  }

  const find = (node, id) => node.id === id ? node : node.children.map(child => find(child, id)).find(Boolean);
  document.getElementById = id => [...roots.values()].map(root => find(root, id)).find(Boolean) || null;
  document.createElement = tag => new Element(tag);
  document.querySelectorAll = selector => {
    const all = [];
    roots.forEach(root => {
      all.push(...root.querySelectorAll(selector));
    });
    return all;
  };
  document.querySelector = selector => document.querySelectorAll(selector)[0] || null;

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
    requestAnimationFrame: callback => callback()
  });

  for (const name of ['multi_agent', 'squads']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'), context);
  }

  const app = context.window.app;
  app.escape = value => String(value);
  app.getAgentAvatar = () => '🤖';
  for (const name of ['setMultiAgentWorkbenchMode', 'updateMultiAgentCurrentJobBar', 'setMultiAgentMessage', 'renderMultiAgentSquadRibbon', 'renderMultiAgentMetricsRibbon', 'renderMultiAgentDAGRibbon', 'renderMultiAgentLogData']) {
    app[name] = () => {};
  }
  const realUpdateMultiAgentLiveProgress = app.updateMultiAgentLiveProgress;
  app.updateMultiAgentDAGRibbonActive = () => {};
  app.updateMultiAgentLiveProgress = () => {};
  app.showNotification = () => {};

  app.multiAgentJob = {
    id: 'squad-job-1',
    kind: 'squad',
    config: {
      agents: [
        { id: 'leader-agent', name: '总协调架构师' },
        { id: 'worker-agent', name: '存储专职专家' }
      ]
    },
    messages: [],
    evidence: [],
    issues: [
      { id: 'issue-root', kind: 'root', title: '小队根任务：排查 OSD 抖动', status: 'in_progress' },
      { id: 'stage-1', parent_id: 'issue-root', kind: 'squad_leader', agent_id: 'leader-agent', title: '任务规划与标准固化', status: 'done' },
      { id: 'stage-2', parent_id: 'stage-1', kind: 'squad_member', agent_id: 'worker-agent', title: '深度分析 OSD 日志', status: 'in_progress' }
    ],
    runs: [
      { id: 'run-1', issue_id: 'stage-1', status: 'succeeded', started_at: new Date(Date.now() - 60000).toISOString(), output: 'Plan completed' },
      { id: 'run-2', issue_id: 'stage-2', status: 'running', started_at: new Date().toISOString(), output: 'Scanning storage logs...' }
    ]
  };

  return { app, document, get: id => document.getElementById(id), realUpdateMultiAgentLiveProgress };
}

async function run() {
  const { app, get, realUpdateMultiAgentLiveProgress } = fixture();

  // 1. Inspect root issue console
  app.multiAgentDetailID = 'issue-root';
  app.switchMultiAgentInspectorTab('terminal', true);
  app.renderMultiAgentDetail(true);

  const detail = get('ma-detail');
  assert.ok(detail, 'ma-detail element must exist');

  // Check for the banner
  const banner = detail.querySelector('.ma-squad-console-banner');
  assert.ok(banner, 'Global Squad Console Banner must be rendered when viewing squad root issue terminal');
  assert.match(banner.children[0].innerHTML, /小队全局聚合控制台/, 'Banner must contain global aggregate console title');
  assert.match(banner.children[0].innerHTML, /存储专职专家/, 'Banner must indicate active agent name');
  assert.match(banner.children[0].innerHTML, /深度分析 OSD 日志/, 'Banner must indicate active stage title');

  // Check jump button
  const jumpBtn = banner.children.find(c => c.tag === 'button');
  assert.ok(jumpBtn, 'Jump button must exist in banner');
  assert.equal(jumpBtn.textContent, '🔍 查看该子阶段节点');

  // Trigger jump button
  jumpBtn.onclick();
  assert.equal(app.multiAgentDetailID, 'stage-2', 'Clicking jump button must navigate to stage-2');

  // 2. Test round switcher labels
  app.multiAgentDetailID = 'issue-root';
  app.renderMultiAgentDetail(true);
  const switcher = detail.querySelector('.ma-terminal-round-switcher');
  assert.ok(switcher, 'Round switcher must exist');
  const buttons = switcher.children.filter(c => c.tag === 'button');
  assert.equal(buttons.length, 2, 'Must have 2 round buttons');
  assert.match(buttons[0].innerHTML, /队长 · 总协调架构师/, 'Round 1 button must display leader role and agent name');
  assert.match(buttons[1].innerHTML, /队员 · 存储专职专家/, 'Round 2 button must display member role and agent name');

  // 3. Test leader review prompt explanation tag & single generation time support
  app.multiAgentJob.issues.push({
    id: 'stage-3',
    parent_id: 'issue-root',
    kind: 'squad_leader',
    agent_id: 'leader-agent',
    title: '复核阶段结果并决定后续流程',
    dependencies: ['stage-2'],
    status: 'todo'
  });
  app.multiAgentJob.runs.push({
    id: 'run-3',
    issue_id: 'stage-3',
    status: 'running',
    started_at: new Date().toISOString(),
    output: '[2026-10-31T08:00:00.000Z] [DISPATCHED PROMPT / 下发提示词与完整上下文] (生成时间: 2026-10-31 08:00:00 UTC)\nPrompt content with deliverables\n[2026-10-31T08:00:01.000Z] [MODEL OUTPUT START]\nAnalyzing...'
  });
  app.multiAgentDetailID = 'stage-3';
  app.multiAgentSelectedRunID = 'run-3';
  app.renderMultiAgentDetail(true);

  const termBlock = detail.children.find(c => (c.className || '').includes('ma-terminal-block'));
  assert.ok(termBlock, 'Terminal block must exist');
  const promptDetails = termBlock.children.find(c => c.tag === 'details');
  assert.ok(promptDetails, 'Prompt details must exist');
  assert.match(promptDetails.innerHTML, /复核轮次：汇聚下级交付报告/, 'Leader review prompt must display review tag');

  // Verify that prompt content extracted does not include header timestamp or generation time
  const extracted = app.extractDispatchedPrompt(app.multiAgentJob.runs[2].output, app.multiAgentJob.issues[2], app.multiAgentJob);
  assert.equal(extracted, 'Prompt content with deliverables', 'Extracted prompt should be pure content without generation time header');

  // 4. Test retry auto-tracking & no stickiness to older failed runs
  app.multiAgentDetailID = 'stage-2';
  app.multiAgentJob.runs[1].status = 'failed';
  app.multiAgentJob.runs.push({
    id: 'run-retry-stage-2',
    issue_id: 'stage-2',
    status: 'running',
    started_at: new Date().toISOString(),
    output: 'Attempt 2: running new analysis...'
  });
  app.multiAgentUserSelectedRun = false;
  app.renderMultiAgentDetail(true);
  assert.equal(app.multiAgentSelectedRunID, 'run-retry-stage-2', 'Should automatically track newest running retry run, not sticky to old failed run');

  // 5. Test retry actions explicitly reset sticky selection state
  app.multiAgentUserSelectedRun = true;
  app.multiAgentSelectedRunID = 'run-2';
  app.squadTaskID = 'squad-job-1';
  app.multiAgentRequest = async () => ({ ok: true });
  app.loadSquadTasks = async () => {};
  await app.retrySquadStage('stage-2');
  assert.equal(app.multiAgentSelectedRunID, null, 'retrySquadStage must reset multiAgentSelectedRunID');
  assert.equal(app.multiAgentUserSelectedRun, false, 'retrySquadStage must reset multiAgentUserSelectedRun');

  await app.retrySquadTask();
  assert.equal(app.multiAgentSelectedRunID, null, 'retrySquadTask must reset multiAgentSelectedRunID');
  assert.equal(app.multiAgentUserSelectedRun, false, 'retrySquadTask must reset multiAgentUserSelectedRun');

  // 6. Test live progress smooth scroll protection (no auto-scroll hijack when reading earlier history)
  app.multiAgentInspectorTab = 'terminal';
  app.renderMultiAgentDetail(true);
  const termPre = detail.querySelector('.ma-agent-terminal');
  assert.ok(termPre, 'Terminal pre must exist');

  // Case 6A: User scrolled up (e.g. at line 0, 800px away from bottom) -> must NOT jump to bottom
  termPre.scrollTop = 0;
  termPre.clientHeight = 200;
  termPre.scrollHeight = 1000;
  termPre.dataset.rawText = 'Old output';
  app.multiAgentJob.runs[3].output = 'Attempt 2: new stream output received';
  realUpdateMultiAgentLiveProgress.call(app, app.multiAgentJob);
  assert.equal(termPre.scrollTop, 0, 'Scroll position must remain at 0 while user is reading upper content');

  // Case 6B: User was near bottom (e.g. 20px <= 40px away) -> should auto-follow to bottom
  termPre.scrollTop = 790;
  termPre.clientHeight = 200;
  termPre.scrollHeight = 1000;
  termPre.dataset.rawText = 'Earlier output';
  app.multiAgentJob.runs[3].output = 'Attempt 2: streaming even more output';
  realUpdateMultiAgentLiveProgress.call(app, app.multiAgentJob);
  assert.equal(termPre.scrollTop, termPre.scrollHeight, 'Scroll position must follow to bottom when user is near bottom');

  console.log('✔ All squad console clarity regression tests passed!');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
