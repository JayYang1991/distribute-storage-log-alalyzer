require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createHarness() {
  const nodes = new Map();
  const makeEl = (tag = 'div', id = '') => {
    const obj = {
      tag,
      id,
      children: [],
      options: [],
      value: '',
      checked: false,
      disabled: false,
      hidden: false,
      textContent: '',
      innerHTML: '',
      title: '',
      style: {},
      dataset: {},
      attributes: {},
      selectedOptions: [],
      classList: {
        _set: new Set(),
        add(...cls) { cls.forEach(c => this._set.add(c)); },
        remove(...cls) { cls.forEach(c => this._set.delete(c)); },
        contains(c) { return this._set.has(c); },
        toggle(c, force) {
          const next = force === undefined ? !this._set.has(c) : Boolean(force);
          if (next) this._set.add(c); else this._set.delete(c);
          return next;
        }
      },
      setAttribute(k, v) { this.attributes[k] = String(v); },
      getAttribute(k) { return this.attributes[k]; },
      append(...items) {
        for (const item of items) {
          if (item) {
            this.children.push(item);
            if (tag === 'select' && item.tag === 'option') {
              this.options.push(item);
              if (!this.value) this.value = item.value;
            }
          }
        }
      },
      replaceChildren(...items) {
        this.children = items.filter(Boolean);
        if (tag === 'select') {
          this.options = this.children.filter(c => c.tag === 'option');
          this.value = this.options[0]?.value || '';
        }
      },
      focus() {},
      scrollIntoView() {},
      querySelectorAll() { return []; }
    };
    return obj;
  };
  const getEl = id => {
    if (!nodes.has(id)) {
      const isSelect = id.endsWith('-squad') || id.endsWith('-archive') || id.endsWith('-mode') || id.endsWith('-direct-agent') || id.startsWith('ma-squad-tasks-filter-');
      nodes.set(id, makeEl(isSelect ? 'select' : 'div', id));
    }
    return nodes.get(id);
  };

  [
    'pane-squad-tasks', 'ma-squad-tasks', 'ma-squad-task-table', 'ma-squad-tasks-empty',
    'ma-squad-tasks-badge', 'ma-squad-tasks-prev', 'ma-squad-tasks-next', 'ma-squad-tasks-page',
    'ma-squad-tasks-page-size', 'ma-squad-tasks-pagination', 'ma-squad-tasks-search',
    'ma-squad-tasks-filter-squad', 'ma-squad-tasks-filter-status', 'ma-squad-tasks-filter-mine',
    'ma-squad-task-squad', 'ma-squad-task-squad-hint', 'ma-squad-task-execution-mode',
    'ma-squad-task-direct-agent-group', 'ma-squad-task-direct-agent', 'ma-squad-task-archive',
    'ma-squad-task-archive-req-hint', 'ma-squad-task-title', 'ma-squad-task-description',
    'ma-squad-task-logkb-pretriage', 'ma-squad-task-window-start', 'ma-squad-task-window-end',
    'ma-squad-task-time-advanced', 'ma-squad-task-time-badge-text', 'ma-squad-task-time-adjust-btn',
    'ma-squad-task-message', 'ma-squad-task-submit', 'modal-create-squad-task',
    'ma-squad-task-detail', 'ma-squad-task-detail-title', 'ma-squad-task-status',
    'ma-squad-task-result', 'ma-squad-task-result-content', 'ma-squad-task-result-mask',
    'btn-toggle-squad-task-expand', 'ma-squad-task-cancel', 'ma-squad-task-retry',
    'ma-squad-task-escalate', 'ma-squad-resume', 'ma-squad-detail-acceptance-card', 'ma-squad-task-stages',
    'ma-squad-list', 'ma-kpi-squads-count', 'ma-squad-count-badge'
  ].forEach(id => getEl(id));

  getEl('pane-squad-tasks').style.display = 'block';
  getEl('ma-squad-task-direct-agent-group').hidden = true;

  const context = vm.createContext({
    window: { app: {} },
    document: {
      getElementById: id => getEl(id),
      createElement: tag => makeEl(tag),
      querySelector: () => null,
      querySelectorAll: () => []
    },
    console,
    localStorage: { getItem: () => '', setItem: () => {}, removeItem: () => {} },
    navigator: { clipboard: { writeText: async () => {} } },
    setTimeout: () => 1,
    clearTimeout: () => {}
  });
  const basePath = path.join(__dirname, '../../internal/web/static/js/modules');
  vm.runInContext(fs.readFileSync(path.join(basePath, 'core.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(basePath, 'squads.js'), 'utf8'), context);
  return { app: context.window.app, getEl };
}

async function run() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  assert.ok(html.includes('id="ma-squad-task-execution-mode"'), 'index.html must include execution mode selector');
  assert.ok(html.includes('id="ma-squad-task-direct-agent"'), 'index.html must include direct agent selector');
  assert.ok(html.includes('id="ma-squad-task-direct-agent-group"'), 'index.html must include direct agent container');
  assert.ok(html.includes('id="ma-squad-task-escalate"'), 'index.html must include escalate button');

  const { app, getEl } = createHarness();
  app.currentUser = { username: 'admin', role: 'admin' };
  app.hasPermission = () => true;
  app.openModal = () => {};
  app.closeModal = () => {};
  app.showNotification = () => {};
  app.api = async () => ({ ok: true, json: async () => ({ list: [{ id: 'arc-1', filename: 'cluster.tar.gz', status: 'ready' }] }) });

  app.multiAgentConfig = {
    agents: [
      { id: 'agent-sre', name: 'SRE 主管', skill_ids: [] },
      { id: 'agent-storage', name: '存储引擎专家', skill_ids: ['ceph-osd'] },
      { id: 'agent-other', name: '未入队专家', skill_ids: [] }
    ],
    bindings: [
      { agent_id: 'agent-storage', component: 'osd' }
    ],
    squads: [
      {
        id: 'squad-1',
        name: '存储诊断小队',
        workflow_type: 'diagnostic',
        leader_agent_id: 'agent-sre',
        member_ids: ['agent-sre', 'agent-storage']
      }
    ]
  };
  app.renderAgentSquads();

  await app.openCreateSquadTaskModal('squad-1');
  assert.equal(getEl('ma-squad-task-execution-mode').value, 'orchestrated');
  assert.equal(getEl('ma-squad-task-direct-agent-group').hidden, true);
  assert.deepEqual(
    getEl('ma-squad-task-direct-agent').options.map(o => o.value),
    ['agent-sre', 'agent-storage'],
    'direct agent selector must list only squad members'
  );
  assert.match(getEl('ma-squad-task-direct-agent').options[1].textContent, /osd.*1项技能/);

  // Switch to direct mode
  getEl('ma-squad-task-execution-mode').value = 'direct';
  app.onSquadTaskExecutionModeChange();
  assert.equal(getEl('ma-squad-task-direct-agent-group').hidden, false);
  assert.match(getEl('ma-squad-task-submit').textContent, /直发专家执行/);

  // Guard: direct mode without agent
  getEl('ma-squad-task-archive').value = 'arc-1';
  getEl('ma-squad-task-title').value = 'Check OSD stall';
  getEl('ma-squad-task-direct-agent').value = '';
  await app.createSquadTask();
  assert.match(getEl('ma-squad-task-message').textContent, /请选择目标专家/);

  // Submit direct mode task
  let postCall = null;
  app.multiAgentRequest = async (reqPath, method, body) => {
    postCall = { reqPath, method, body };
    return { id: 'task-direct-1' };
  };
  app.loadSquadTasks = async () => {};
  app.openSquadWorkbench = async () => {};
  getEl('ma-squad-task-direct-agent').value = 'agent-storage';
  await app.createSquadTask();
  assert.equal(postCall.reqPath, 'squad-tasks');
  assert.equal(postCall.method, 'POST');
  assert.equal(postCall.body.execution_mode, 'direct');
  assert.equal(postCall.body.direct_agent_id, 'agent-storage');

  // Clone preserves execution_mode & direct_agent_id
  await app.cloneSquadTask({
    squad: { id: 'squad-1' },
    archive_id: 'arc-1',
    title: 'Original',
    execution_mode: 'direct',
    direct_agent_id: 'agent-storage'
  });
  assert.equal(getEl('ma-squad-task-execution-mode').value, 'direct');
  assert.equal(getEl('ma-squad-task-direct-agent').value, 'agent-storage');
  assert.equal(getEl('ma-squad-task-direct-agent-group').hidden, false);

  // Render table & detail for direct job
  const directJob = {
    id: 'task-direct-1',
    kind: 'squad',
    title: 'Check OSD stall',
    symptom: 'Check OSD stall',
    execution_mode: 'direct',
    direct_agent_id: 'agent-storage',
    status: 'done',
    owner: 'admin',
    squad: { id: 'squad-1', name: '存储诊断小队', leader_agent_id: 'agent-sre', member_ids: ['agent-sre', 'agent-storage'] },
    config: { revision: 1, agents: app.multiAgentConfig.agents },
    issues: [
      { id: 'issue-root', kind: 'root', status: 'done', result: { summary: 'Done', report: 'Direct report' } },
      { id: 'issue-mem', kind: 'squad_member', agent_id: 'agent-storage', title: 'Check OSD stall', status: 'done', result: { summary: 'Done', report: 'Direct report' } }
    ]
  };
  app.renderSquadTasksTable([directJob]);
  const row = getEl('ma-squad-tasks').children[0];
  assert.match(row.children[2].children.map(c => c.textContent).join(' '), /直达/);
  assert.equal(row.children[4].children[0].textContent, '⚡ 免验收');

  app.renderSquadTask(directJob);
  assert.match(getEl('ma-squad-task-status').textContent, /专家直达\(存储引擎专家\) · 免验收/);
  assert.equal(getEl('ma-squad-detail-acceptance-card').hidden, true);
  assert.equal(getEl('ma-squad-task-escalate').hidden, false, 'escalate button must be visible for direct task');

  // Escalate button triggers POST /escalate and opens escalated workbench
  let escalatedCall = null;
  let openedWorkbenchId = null;
  app.multiAgentRequest = async (reqPath, method, body) => {
    escalatedCall = { reqPath, method, body };
    return { id: 'task-orch-2' };
  };
  app.openSquadWorkbench = async id => { openedWorkbenchId = id; };
  await app.escalateSquadTask('task-direct-1');
  assert.equal(escalatedCall.reqPath, 'squad-tasks/task-direct-1/escalate');
  assert.equal(escalatedCall.method, 'POST');
  assert.equal(openedWorkbenchId, 'task-orch-2');

  // Orchestrated job hides escalate button
  app.renderSquadTask({
    ...directJob,
    id: 'task-orch-2',
    execution_mode: 'orchestrated',
    acceptance: { status: 'planning', criteria: [], checks: [] }
  });
  assert.equal(getEl('ma-squad-task-escalate').hidden, true, 'escalate button must stay hidden for orchestrated task');

  console.log('✔ Direct squad dispatch UI contract tests passed');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
