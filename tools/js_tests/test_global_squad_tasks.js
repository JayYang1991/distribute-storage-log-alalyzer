require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

async function run() {
  const nodes = new Map();
  const element = (tag = 'div') => ({
    tag,
    children: [],
    value: '',
    textContent: '',
    style: {},
    classList: {
      items: new Set(),
      add(c) { this.items.add(c); },
      remove(c) { this.items.delete(c); },
      contains(c) { return this.items.has(c); }
    },
    append(...items) {
      for (const item of items) {
        if (item) this.children.push(item);
      }
    },
    replaceChildren(...items) { this.children = items.filter(Boolean); },
    querySelectorAll() { return []; }
  });

  const ids = [
    'pane-squad-tasks', 'ma-panel-squads',
    'ma-squad-tasks-search', 'ma-squad-tasks-filter-status',
    'ma-squad-tasks', 'ma-squad-task-table',
    'ma-squad-tasks-badge', 'ma-squad-tasks-empty',
    'ma-squad-tasks-prev', 'ma-squad-tasks-next',
    'ma-squad-tasks-page', 'ma-squad-tasks-page-size',
    'ma-squad-tasks-pagination', 'ma-squad-task-message',
    'ma-kpi-tasks-running', 'ma-kpi-tasks-done',
    'ma-squad-task-detail', 'ma-squad-task-detail-title',
    'ma-squad-task-status', 'ma-squad-task-result',
    'ma-squad-task-stages', 'ma-squad-resume', 'ma-squad-resume-guidance',
    'ma-acceptance-card', 'ma-acceptance-status'
  ];
  for (const id of ids) nodes.set(id, element());
  nodes.get('pane-squad-tasks').style.display = 'block';

  let timer, timerCount = 0;
  const context = vm.createContext({
    window: { app: {} },
    document: {
      getElementById: id => nodes.get(id),
      createElement: tag => element(tag),
      querySelectorAll: () => []
    },
    console,
    confirm: () => true,
    setTimeout: fn => { timer = fn; return ++timerCount; },
    clearTimeout: () => {}
  });

  vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/squads.js'), 'utf8'), context);
  const app = context.window.app;
  app.currentUser = { username: 'alice', role: 'user' };
  app.activeTab = 'squad-tasks';
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });

  const jobs = Array.from({ length: 105 }, (_, n) => ({
    id: 'job-' + n,
    title: n === 0 ? '<script>alert(1)</script>' : 'Task ' + n,
    owner: n === 0 ? 'alice' : 'bob',
    status: n % 2 ? 'done' : 'in_progress',
    squad: { name: 'Delivery' },
    can_manage: n === 0
  }));

  app.multiAgentRequest = async () => jobs;
  await app.loadSquadTasks();

  const tbody = nodes.get('ma-squad-tasks');
  assert.equal(tbody.children.length, 25, 'default page must display 25 tasks');

  const getText = node => {
    if (!node) return '';
    let txt = node.textContent || '';
    if (node.children) {
      for (const ch of node.children) txt += getText(ch);
    }
    return txt;
  };

  // Verify Row 0 title text escaping (XSS prevention) and owner badge
  const row0 = tbody.children[0];
  const titleCell = row0.children[1];
  assert.equal(titleCell.children[0].textContent, '<script>alert(1)</script>', 'titles must be rendered safely as textContent');
  assert.ok(getText(titleCell).includes('alice'), 'creator badge must be rendered in task item');

  // Verify Row 0 operations: includes Workbench, Summary, and Dropdown for owner
  const opsCell0 = row0.children[row0.children.length - 1];
  const opsWrap0 = opsCell0.children[0];
  const buttonLabels = wrap => {
    const list = [];
    const collect = node => {
      if (node.tag === 'button') list.push(node.textContent);
      for (const ch of node.children) collect(ch);
    };
    collect(wrap);
    return list;
  };

  assert.deepEqual(buttonLabels(opsWrap0), ['🧭 进入工作台', '⋮', '🧭 协同看板', '📋 阶段摘要', '🔁 复用参数新建', '📋 复制任务 ID', '停止任务', '删除任务'], 'owner can see workbench CTA, dropdown actions, stop and delete');

  // Verify Row 1 operations: non-owner viewer cannot see management items (done task primary CTA is 查看报告)
  const row1 = tbody.children[1];
  const opsCell1 = row1.children[row1.children.length - 1];
  const opsWrap1 = opsCell1.children[0];
  assert.deepEqual(buttonLabels(opsWrap1), ['📑 查看报告', '⋮', '🧭 协同看板', '📋 阶段摘要', '🔁 复用参数新建', '📋 复制任务 ID'], 'non-owner viewer must only see read-only actions');

  // Verify Pagination: change to last page (page 5, delta 4)
  app.changeSquadTasksPage(4);
  assert.equal(tbody.children.length, 5, 'last page must display remaining 5 tasks');
  assert.equal(nodes.get('ma-squad-tasks-prev').disabled, false);
  assert.equal(nodes.get('ma-squad-tasks-next').disabled, true);
  assert.match(nodes.get('ma-squad-tasks-page').textContent, /第 5 \/ 5 页 · 筛选后 105 个任务/);

  // Verify Status filtering: done
  nodes.get('ma-squad-tasks-filter-status').value = 'done';
  app.filterSquadTasksTable();
  assert.equal(app.squadTasksPage, 0, 'filter reset page to 0');
  // Done jobs should NOT have '停止任务' in dropdown
  const filteredRow0 = tbody.children[0];
  const filteredOps = buttonLabels(filteredRow0.children[filteredRow0.children.length - 1]);
  assert.ok(!filteredOps.includes('停止任务'), 'completed tasks must not include stop action');

  // Verify Search filtering
  nodes.get('ma-squad-tasks-search').value = 'missing';
  app.filterSquadTasksTable();
  assert.match(getText(tbody.children[0]), /没有符合当前筛选条件/);

  nodes.get('ma-squad-tasks-search').value = 'alice';
  nodes.get('ma-squad-tasks-filter-status').value = 'all';
  app.filterSquadTasksTable();
  assert.equal(tbody.children.length, 1, 'search by owner alice must return 1 task');

  // Verify Task Management actions
  let request;
  app.multiAgentRequest = async (...args) => { request = args; return jobs; };

  // Unauthorized delete attempt should be prevented
  await app.manageSquadTask(jobs[1], 'delete');
  assert.equal(request, undefined, 'unauthorized user cannot delete another user task');

  // Authorized stop and delete
  const reload = app.loadSquadTasks;
  app.loadSquadTasks = async () => {};
  await app.manageSquadTask(jobs[0], 'stop');
  assert.equal(request[0], 'jobs/job-0/cancel');
  assert.equal(request[1], 'POST');

  await app.manageSquadTask(jobs[0], 'delete');
  assert.equal(request[0], 'jobs/job-0');
  assert.equal(request[1], 'DELETE');
  app.loadSquadTasks = reload;

  // Administrator role verification
  app.currentUser = { username: 'admin', role: 'admin' };
  app.allSquadJobs = jobs.map(job => ({ ...job, can_manage: true }));
  nodes.get('ma-squad-tasks-search').value = '';
  app.filterSquadTasksTable();
  const adminRow1 = tbody.children[1];
  const adminOps1 = buttonLabels(adminRow1.children[adminRow1.children.length - 1]);
  assert.ok(adminOps1.includes('删除任务'), 'admin must be authorized to manage all squad tasks');

  // Session isolation
  let release;
  app.multiAgentRequest = () => new Promise(resolve => { release = resolve; });
  const pending = app.loadSquadTasks();
  app.currentUser = { username: 'new-user', role: 'user' };
  release([]);
  await pending;
  assert.equal(app.allSquadJobs.length, 105, 'stale response must not overwrite a different session');

  // Timer behavior when navigating outside
  nodes.get('pane-squad-tasks').style.display = 'none';
  nodes.get('ma-panel-squads').style.display = 'none';
  app.activeTab = 'archives';
  const previousTimers = timerCount;
  app.multiAgentRequest = async () => [];
  if (timer) await timer();
  assert.equal(timerCount, previousTimers, 'polling stops outside the squad-tasks page');

  // Verify backwards-compatible aliases
  assert.equal(typeof app.loadGlobalSquadTasks, 'function');
  assert.equal(typeof app.changeGlobalSquadPage, 'function');
  assert.equal(typeof app.manageGlobalSquadTask, 'function');

  // Verify HTML structure
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  assert.match(html, /data-tab="squad-tasks"/);
  assert.ok(html.includes('id="pane-squad-tasks"'));
  assert.ok(html.includes('id="ma-squad-tasks-pagination"'));
  assert.ok(!html.includes('id="global-squad-list"'), 'deprecated global-squad-list must be removed');

  console.log('Unified squad task archive and management tests passed cleanly!');
}

run().catch(error => { console.error(error); process.exitCode = 1; });
