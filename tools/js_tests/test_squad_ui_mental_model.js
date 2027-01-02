require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createHarness() {
  const nodes = new Map();
  let openDropdownCount = 0;

  const makeEl = (tag = 'div', id = '') => {
    const obj = {
      tag,
      id,
      children: [],
      value: '',
      checked: false,
      disabled: false,
      hidden: false,
      textContent: '',
      innerHTML: '',
      title: '',
      colSpan: 1,
      style: {},
      dataset: {},
      attributes: {},
      selectedOptions: [],
      replaceCount: 0,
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
          if (item) this.children.push(item);
        }
      },
      replaceChildren(...items) {
        this.replaceCount += 1;
        this.children = items.filter(Boolean);
      },
      focus() {},
      scrollIntoView() {},
      querySelectorAll(sel) {
        if (sel === '.squad-dropdown-menu.show') {
          return openDropdownCount > 0 ? [{}] : [];
        }
        return [];
      }
    };
    return obj;
  };

  const getEl = id => {
    if (!nodes.has(id)) nodes.set(id, makeEl('div', id));
    return nodes.get(id);
  };

  const ids = [
    'pane-squad-tasks', 'ma-panel-squads',
    'ma-squad-subview-bar', 'ma-squad-subview-tasks', 'ma-squad-subview-squads',
    'btn-squad-subview-tasks', 'btn-squad-subview-squads',
    'ma-squad-kpi-ribbon', 'ma-kpi-card-running', 'ma-kpi-card-attention',
    'ma-kpi-card-done', 'ma-kpi-card-squads',
    'ma-kpi-tasks-running', 'ma-kpi-tasks-attention', 'ma-kpi-tasks-done', 'ma-kpi-squads-count',
    'ma-squad-tasks-badge', 'ma-squad-count-badge',
    'ma-squad-tasks-search', 'ma-squad-tasks-filter-squad', 'ma-squad-tasks-filter-status', 'ma-squad-tasks-filter-mine',
    'ma-squad-tasks', 'ma-squad-task-table', 'ma-squad-tasks-empty',
    'ma-squad-tasks-prev', 'ma-squad-tasks-next', 'ma-squad-tasks-page', 'ma-squad-tasks-page-size', 'ma-squad-tasks-pagination',
    'ma-squad-task-message', 'ma-squad-task-detail', 'ma-squad-task-detail-title', 'ma-squad-task-status', 'ma-squad-task-result',
    'ma-squad-task-stages', 'ma-squad-resume', 'ma-squad-resume-guidance',
    'ma-squad-task-squad', 'ma-squad-task-archive', 'ma-squad-task-archive-req-hint',
    'ma-squad-task-title', 'ma-squad-task-description', 'ma-squad-task-logkb-pretriage',
    'ma-squad-task-window-start', 'ma-squad-task-window-end', 'ma-squad-task-time-advanced',
    'ma-squad-task-time-badge-text', 'ma-squad-task-time-adjust-btn',
    'ma-squad-list', 'diag-tab-btn-rules', 'diag-tab-btn-multi-agent',
    'ma-history-button', 'btn-ma-toggle-new', 'ma-return-squad-tasks',
    'ma-current-label', 'ma-dag-label', 'ma-guidance-title', 'ma-guidance-description',
    'ma-guidance-submit', 'ma-guidance-input', 'ma-guidance-list', 'ma-squad-resume-workbench',
    'diag-modal-title', 'ma-canvas-grid', 'ma-squad-unified-composer',
    'btn-composer-mode-discuss', 'btn-composer-mode-directive', 'btn-composer-mode-inject',
    'ma-squad-composer-hint', 'ma-squad-composer-input', 'ma-squad-composer-submit',
    'modal-squad-steer-stage', 'ma-steer-stage-modal-title', 'ma-steer-stage-modal-desc',
    'ma-steer-stage-mode-group', 'ma-steer-mode-gentle', 'ma-steer-mode-preempt',
    'ma-steer-stage-guidance', 'ma-steer-stage-submit',
    'wb-ma-squad-command-cockpit', 'wb-ma-squad-cockpit-body', 'wb-cockpit-directive-text',
    'wb-cockpit-inject-instructions', 'wb-cockpit-inject-title'
  ];
  ids.forEach(id => getEl(id));
  getEl('modal-squad-steer-stage').dataset.singleStepSteer = '1';
  getEl('pane-squad-tasks').style.display = 'block';
  getEl('ma-squad-subview-squads').style.display = 'none';
  getEl('ma-squad-task-detail').hidden = true;

  const context = vm.createContext({
    window: { app: {} },
    document: {
      getElementById: id => getEl(id),
      createElement: tag => makeEl(tag),
      querySelector: sel => sel === '.ma-canvas-grid' ? getEl('ma-canvas-grid') : null,
      querySelectorAll: sel => {
        if (sel === '.squad-dropdown-menu.show') return openDropdownCount > 0 ? [{}] : [];
        if (sel === '[data-squad-running-duration]') return [];
        return [];
      }
    },
    console,
    navigator: { clipboard: { writeText: async () => {} } },
    setTimeout: () => 1,
    clearTimeout: () => {}
  });

  vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/squads.js'), 'utf8'), context);
  const app = context.window.app;
  app.currentUser = { username: 'alice', role: 'admin' };
  app.openModal = id => getEl(id).classList.add('active');
  app.closeModal = id => getEl(id).classList.remove('active');
  app.showNotification = () => {};
  app.api = async () => ({ ok: true, json: async () => [] });
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });

  return {
    app,
    getEl,
    setOpenDropdownCount: n => { openDropdownCount = n; }
  };
}

async function run() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  for (const id of [
    'ma-squad-subview-bar', 'ma-squad-subview-tasks', 'ma-squad-subview-squads',
    'ma-kpi-card-attention', 'ma-kpi-tasks-attention', 'ma-squad-tasks-filter-squad',
    'ma-squad-tasks-filter-mine', 'ma-canvas-grid', 'ma-squad-unified-composer',
    'modal-squad-steer-stage', 'ma-steer-stage-guidance'
  ]) {
    assert.ok(html.includes(`id="${id}"`), `index.html must include #${id}`);
  }

  const { app, getEl, setOpenDropdownCount } = createHarness();
  app.multiAgentConfig = {
    agents: [
      { id: 'leader', name: '队长 SRE' },
      { id: 'net', name: '网络专家' }
    ],
    squads: [
      { id: 'sq-diag', name: '存储排障小队', workflow_type: 'diagnostic', leader_agent_id: 'leader', member_ids: ['leader', 'net'] },
      { id: 'sq-gen', name: '通用协作小队', workflow_type: 'generic', leader_agent_id: 'leader', member_ids: ['leader', 'net'] }
    ]
  };

  // 1. Subview switching: tasks <-> squads
  app.switchSquadTasksSubview('squads');
  assert.equal(getEl('ma-squad-subview-tasks').style.display, 'none', 'tasks subview hides when squads subview active');
  assert.equal(getEl('ma-squad-subview-squads').style.display, '', 'squads subview shows when selected');
  assert.equal(getEl('btn-squad-subview-squads').classList.contains('active'), true);

  app.switchSquadTasksSubview('tasks');
  assert.equal(getEl('ma-squad-subview-tasks').style.display, '');
  assert.equal(getEl('ma-squad-subview-squads').style.display, 'none');
  assert.equal(getEl('btn-squad-subview-tasks').classList.contains('active'), true);

  // 2. Load jobs with stage_progress, active_stage_title, acceptance_summary
  const now = Date.now();
  const sampleJobs = [
    {
      id: 'job-run-1',
      title: 'OSD 延迟突增排查',
      description: '重点核查网卡丢包',
      owner: 'alice',
      status: 'in_progress',
      squad: { id: 'sq-diag', name: '存储排障小队' },
      archive_id: 'arc-1',
      created_at: new Date(now - 90 * 1000).toISOString(),
      updated_at: new Date(now - 5 * 1000).toISOString(),
      stage_progress: { total: 4, done: 2, running: 1, failed: 0, blocked: 0 },
      active_stage_title: '网络专家 · 排查链路丢包',
      acceptance_summary: { status: 'pending', passed: 1, failed: 0, total: 3 },
      can_manage: true
    },
    {
      id: 'job-blk-2',
      title: '元数据超时等待人工确认',
      owner: 'bob',
      status: 'blocked',
      squad: { id: 'sq-gen', name: '通用协作小队' },
      created_at: new Date(now - 15 * 60 * 1000).toISOString(),
      updated_at: new Date(now - 10 * 60 * 1000).toISOString(),
      stage_progress: { total: 3, done: 1, running: 0, failed: 0, blocked: 1 },
      active_stage_title: '队长 SRE · 等待补充节点IP',
      acceptance_summary: { status: 'failed', passed: 1, failed: 1, total: 2 },
      can_manage: true
    },
    {
      id: 'job-done-3',
      title: '发布前巡检核验',
      description: '核验全部节点健康',
      owner: 'alice',
      status: 'done',
      squad: { id: 'sq-gen', name: '通用协作小队' },
      window_start: '2026-11-27 10:00:00',
      window_end: '2026-11-27 11:00:00',
      enable_logkb_pre_triage: true,
      created_at: new Date(now - 2 * 3600 * 1000).toISOString(),
      updated_at: new Date(now - 3600 * 1000).toISOString(),
      duration_ms: 45000,
      stage_progress: { total: 2, done: 2, running: 0, failed: 0, blocked: 0 },
      acceptance_summary: { status: 'passed', passed: 2, failed: 0, total: 2 },
      can_manage: true
    }
  ];

  app.multiAgentRequest = async () => sampleJobs;
  await app.loadSquadTasks();

  assert.equal(getEl('ma-kpi-tasks-running').textContent, '1');
  assert.equal(getEl('ma-kpi-tasks-attention').textContent, '1');
  assert.equal(getEl('ma-kpi-tasks-done').textContent, '1');
  assert.equal(getEl('ma-kpi-card-attention').classList.contains('has-alert'), true);

  const tbody = getEl('ma-squad-tasks');
  assert.equal(tbody.children.length, 3);

  const getAllText = node => {
    if (!node) return '';
    return (node.textContent || '') + (node.children || []).map(getAllText).join('');
  };

  // Verify row 0 status pill, progress, acceptance, relative time, and primary CTA
  const row0 = tbody.children[0];
  assert.ok(getAllText(row0.children[0]).includes('进行中'));
  assert.ok(getAllText(row0.children[0]).includes('2/4 阶段'));
  assert.ok(getAllText(row0.children[0]).includes('网络专家 · 排查链路丢包'));
  assert.ok(getAllText(row0.children[4]).includes('⏳ 1/3'));
  assert.equal(row0.children[6].textContent, '1分钟前');
  assert.equal(row0.children[7].children[0].children[0].textContent, '🧭 进入工作台');

  // Verify row 1 blocked attention row CTA & acceptance failed badge
  const row1 = tbody.children[1];
  assert.equal(row1.className, 'squad-row-attention');
  assert.ok(getAllText(row1.children[0]).includes('等待介入'));
  assert.ok(getAllText(row1.children[4]).includes('❌ 1/2'));
  assert.equal(row1.children[7].children[0].children[0].textContent, '⚡ 立即处理');

  // Verify row 2 done CTA & acceptance passed badge
  const row2 = tbody.children[2];
  assert.ok(getAllText(row2.children[4]).includes('✅ 2/2'));
  assert.equal(row2.children[7].children[0].children[0].textContent, '📑 查看报告');

  // 3. Anti-thrash polling: identical fingerprint or open dropdown skips rebuild
  const initialReplaceCount = tbody.replaceCount;
  await app.loadSquadTasks();
  assert.equal(tbody.replaceCount, initialReplaceCount, 'polling with unchanged fingerprint must not rebuild tbody');

  setOpenDropdownCount(1);
  sampleJobs[0].updated_at = new Date().toISOString();
  await app.loadSquadTasks();
  assert.equal(tbody.replaceCount, initialReplaceCount, 'polling while dropdown open must not rebuild tbody');
  setOpenDropdownCount(0);

  // 4. Interactive KPI filter & multi-dim filters (squad + only mine)
  app.toggleSquadKpiFilter('attention');
  assert.equal(getEl('ma-squad-tasks-filter-status').value, 'attention');
  assert.equal(getEl('ma-kpi-card-attention').classList.contains('active'), true);
  assert.equal(tbody.children.length, 1);
  assert.ok(getAllText(tbody.children[0]).includes('元数据超时等待人工确认'));

  // Toggle same KPI again resets to all
  app.toggleSquadKpiFilter('attention');
  assert.equal(getEl('ma-squad-tasks-filter-status').value, 'all');
  assert.equal(tbody.children.length, 3);

  // Filter by squad + mine
  getEl('ma-squad-tasks-filter-squad').value = 'sq-gen';
  getEl('ma-squad-tasks-filter-mine').checked = true;
  app.filterSquadTasksTable();
  assert.equal(tbody.children.length, 1);
  assert.ok(getAllText(tbody.children[0]).includes('发布前巡检核验'));

  // 5. Create modal squad linkage & Clone task pre-fill
  app.renderAgentSquads();
  await app.cloneSquadTask(sampleJobs[2]);
  assert.equal(getEl('ma-squad-task-title').value, '(复用) 发布前巡检核验');
  assert.equal(getEl('ma-squad-task-description').value, '核验全部节点健康');
  assert.equal(getEl('ma-squad-task-logkb-pretriage').checked, true);
  assert.equal(getEl('ma-squad-task-window-start').value, '2026-11-27 10:00:00');
  assert.equal(getEl('ma-squad-task-time-advanced').open, true);

  getEl('ma-squad-task-squad').value = 'sq-diag';
  app.onSquadTaskSquadChange();
  assert.match(getEl('ma-squad-task-archive-req-hint').textContent, /诊断流程小队必选/);

  // 6. Workbench Master-Detail, irrelevant rules tab hidden, unified composer
  app.currentDiagnosisArchiveID = null;
  app.multiAgentJob = {
    id: 'job-blk-2',
    kind: 'squad',
    squad: { id: 'sq-gen', name: '通用协作小队', leader_agent_id: 'leader', member_ids: ['leader', 'net'] },
    config: app.multiAgentConfig,
    issues: [{ id: 'root', kind: 'root', status: 'blocked' }]
  };
  app.setMultiAgentWorkbenchMode(true);
  assert.equal(getEl('ma-canvas-grid').classList.contains('ma-canvas-master-detail'), true);
  assert.equal(getEl('diag-tab-btn-rules').hidden, true, 'rules tab must be hidden in standalone squad workbench');
  assert.equal(getEl('ma-squad-unified-composer').hidden, false);
  assert.equal(getEl('ma-squad-composer-submit').textContent, '恢复执行');

  let resumedPayload = null;
  app.multiAgentRequest = async (url, method, body) => {
    if (url.includes('/resume')) resumedPayload = { url, method, body };
    return app.multiAgentJob;
  };
  app.selectMultiAgentJob = async () => {};
  getEl('ma-squad-composer-input').value = '请检查节点 3 的端口状态';
  await app.submitUnifiedSquadComposer();
  assert.equal(resumedPayload.url, 'squad-tasks/job-blk-2/resume');
  assert.equal(resumedPayload.body.guidance, '请检查节点 3 的端口状态');

  // 7. Single-step steer modal
  app.squadTaskID = 'job-run-1';
  let steered = null;
  app.multiAgentRequest = async (url, method, body) => {
    if (url.includes('/steer')) steered = { url, method, body };
    return app.multiAgentJob;
  };
  await app.promptSteerStage('stage-net', '网络排查', true);
  assert.equal(getEl('modal-squad-steer-stage').classList.contains('active'), true);
  assert.equal(getEl('ma-steer-stage-mode-group').hidden, false);
  getEl('ma-steer-mode-gentle').checked = false;
  getEl('ma-steer-mode-preempt').checked = true;
  getEl('ma-steer-stage-guidance').value = '立即重跑并抓包';
  await app.submitSquadSteerModal();
  assert.equal(steered.url, 'squad-tasks/job-run-1/stages/stage-net/steer');
  assert.equal(steered.body.preempt, true);
  assert.equal(steered.body.guidance, '立即重跑并抓包');

  console.log('✔ [test_squad_ui_mental_model.js] all assertions passed!');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
