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
      const isSelect = id.endsWith('-squad') || id.endsWith('-archive') || id.endsWith('-mode') || id.endsWith('-agent') || id.startsWith('ma-squad-tasks-filter-');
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
  assert.ok(html.includes('id="btn-open-create-solo-task"'), 'index.html must include standalone solo task button');
  assert.ok(html.includes('id="btn-open-create-squad-task"'), 'index.html must include squad task button');
  assert.ok(html.includes('id="modal-create-solo-task"'), 'index.html must include solo task creation modal');
  assert.ok(html.includes('id="ma-solo-task-agent"'), 'index.html must include solo target agent selector');
  assert.ok(!html.includes('id="ma-squad-task-execution-mode"'), 'squad task modal must no longer contain redundant execution mode selector');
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

  // Open standalone solo task modal: lists all configured agents (even outsiders)
  await app.openCreateSoloTaskModal('');
  assert.deepEqual(
    getEl('ma-solo-task-agent').options.map(o => o.value),
    ['agent-sre', 'agent-storage', 'agent-other'],
    'solo agent selector must list all configured agents'
  );
  assert.match(getEl('ma-solo-task-agent').options[1].textContent, /1项技能/);

  // Guard: solo task without title
  getEl('ma-solo-task-agent').value = 'agent-other';
  getEl('ma-solo-task-title').value = '';
  await app.createSoloTask();
  assert.match(getEl('ma-solo-task-message').textContent, /请选择目标专家并填写任务标题/);

  // Submit standalone solo task
  let postCall = null;
  app.multiAgentRequest = async (reqPath, method, body) => {
    postCall = { reqPath, method, body };
    return { id: 'task-solo-1' };
  };
  app.loadSquadTasks = async () => {};
  app.openSquadWorkbench = async () => {};
  getEl('ma-solo-task-title').value = '生成健康检查脚本';
  getEl('ma-solo-task-description').value = '输出巡检步骤';
  await app.createSoloTask();
  assert.equal(postCall.reqPath, 'squad-tasks');
  assert.equal(postCall.method, 'POST');
  assert.equal(postCall.body.kind, 'solo');
  assert.equal(postCall.body.direct_agent_id, 'agent-other');
  assert.equal(postCall.body.archive_id, undefined);

  // Clone solo job opens solo modal and preserves direct_agent_id
  await app.cloneSquadTask({
    kind: 'solo',
    title: 'Original',
    description: 'Orig desc',
    direct_agent_id: 'agent-storage'
  });
  assert.equal(getEl('ma-solo-task-agent').value, 'agent-storage');
  assert.equal(getEl('ma-solo-task-title').value, '(复用) Original');

  // Render table & detail for solo job
  const soloJob = {
    id: 'task-solo-1',
    kind: 'solo',
    title: '生成健康检查脚本',
    symptom: '生成健康检查脚本',
    direct_agent_id: 'agent-storage',
    status: 'done',
    owner: 'admin',
    config: { revision: 1, agents: app.multiAgentConfig.agents },
    issues: [
      { id: 'issue-root', kind: 'root', status: 'done', result: { summary: 'Done', report: 'Solo report' } },
      { id: 'issue-mem', kind: 'solo_expert', agent_id: 'agent-storage', title: '生成健康检查脚本', status: 'done', result: { summary: 'Done', report: 'Solo report' } }
    ]
  };
  app.renderSquadTasksTable([soloJob]);
  const row = getEl('ma-squad-tasks').children[0];
  assert.match(row.children[2].children[0].textContent, /⚡ 独立专家/);
  assert.equal(row.children[4].children[0].textContent, '⚡ 独立交付');
  assert.equal(row.children[row.children.length - 1].children[0].children[0].textContent, '💬 进入对话');

  // In-progress solo job primary button opens conversational workbench
  app.renderSquadTasksTable([{ ...soloJob, status: 'in_progress' }]);
  const runningRow = getEl('ma-squad-tasks').children[0];
  assert.equal(runningRow.children[runningRow.children.length - 1].children[0].children[0].textContent, '💬 查看对话');

  app.multiAgentJob = soloJob;
  app.setMultiAgentWorkbenchMode(true);
  assert.equal(getEl('diag-tab-btn-multi-agent').textContent, '⚡ 独立专家工作台');
  assert.equal(getEl('ma-squad-drawer-triggers').hidden, true);
  assert.equal(getEl('ma-squad-unified-composer').hidden, true);
  assert.equal(getEl('ma-subtab-btn-history').hidden, true, 'solo workbench must hide history query subtab');
  assert.equal(getEl('ma-workbench-view-switcher').hidden, true, 'solo workbench must hide view/report switcher');

  // Verify multi_agent.js forces conversational studio mode & hides report/history for solo jobs
  const maSrc = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');
  assert.ok(maSrc.includes('this.multiAgentJob?.issues?.[0]?.status === "done"'), 'applyWorkbenchViewMode must check issues[0].status for done');
  assert.ok(maSrc.includes('this.multiAgentWorkbenchView = "console";'), 'renderMultiAgentJob must keep solo workbench in conversational mode');
  assert.ok(maSrc.includes('modal.classList.toggle("ma-modal-solo-workbench", Boolean(isSolo))'), 'applyWorkbenchViewMode must toggle solo studio modal class');

  // Closing modal-diagnosis from squad-tasks tab must refresh the AI task list
  const coreSrc = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/core.js'), 'utf8');
  assert.ok(coreSrc.includes('this.activeTab === "squad-tasks" && typeof this.loadSquadTasks === "function"'), 'closeModal(modal-diagnosis) must trigger loadSquadTasks when on squad-tasks tab');

  app.renderSquadTask(soloJob);
  assert.match(getEl('ma-squad-task-status').textContent, /独立专家\(存储引擎专家\)/);
  assert.equal(getEl('ma-squad-detail-acceptance-card').hidden, true);
  assert.equal(getEl('ma-squad-task-escalate').hidden, false, 'escalate button must be visible for solo task');

  // Escalate button triggers POST /escalate and opens escalated squad workbench
  let escalatedCall = null;
  let openedWorkbenchId = null;
  app.multiAgentRequest = async (reqPath, method, body) => {
    escalatedCall = { reqPath, method, body };
    return { id: 'task-orch-2' };
  };
  app.openSquadWorkbench = async id => { openedWorkbenchId = id; };
  await app.escalateSquadTask('task-solo-1');
  assert.equal(escalatedCall.reqPath, 'squad-tasks/task-solo-1/escalate');
  assert.equal(escalatedCall.method, 'POST');
  assert.equal(openedWorkbenchId, 'task-orch-2');

  // Orchestrated squad job hides escalate button
  app.renderSquadTask({
    ...soloJob,
    id: 'task-orch-2',
    kind: 'squad',
    execution_mode: 'orchestrated',
    squad: { id: 'squad-1', name: '存储诊断小队', leader_agent_id: 'agent-sre', member_ids: ['agent-sre', 'agent-storage'] },
    acceptance: { status: 'planning', criteria: [], checks: [] }
  });
  assert.equal(getEl('ma-squad-task-escalate').hidden, true, 'escalate button must stay hidden for orchestrated task');

  console.log('✔ Standalone solo task & squad task UI contract tests passed');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
