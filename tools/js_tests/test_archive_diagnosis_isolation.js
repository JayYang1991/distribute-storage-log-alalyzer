require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function setupTestEnvironment() {
  const elements = new Map();

  class MockElement {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this.className = '';
      this.hidden = false;
      this.disabled = false;
      this.parent = null;
      this.title = '';
      this.classList = {
        _set: new Set(),
        add(cls) { this._set.add(cls); },
        remove(cls) { this._set.delete(cls); },
        toggle(cls, force) {
          if (force === undefined) {
            if (this._set.has(cls)) this._set.delete(cls);
            else this._set.add(cls);
          } else if (force) {
            this._set.add(cls);
          } else {
            this._set.delete(cls);
          }
        },
        contains(cls) { return this._set.has(cls); }
      };
    }

    append(...nodes) {
      nodes.forEach(node => {
        if (typeof node === 'string') {
          const t = new MockElement('#text');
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
      if (this.tag === 'select') {
        this.value = nodes[0]?.value || '';
      }
    }

    querySelectorAll(selector) {
      const match = [];
      const traverse = n => {
        if (selector.startsWith('.') && n.className && n.className.includes(selector.slice(1))) match.push(n);
        if (selector.startsWith('#') && n.id === selector.slice(1)) match.push(n);
        if (n.tag === selector) match.push(n);
        n.children.forEach(traverse);
      };
      traverse(this);
      return match;
    }
  }

  const getOrCreate = id => {
    if (!elements.has(id)) {
      const el = new MockElement();
      el.id = id;
      elements.set(id, el);
    }
    return elements.get(id);
  };

  const requiredIDs = [
    'modal-diagnosis', 'icon-diag-maximize', 'diag-modal-title', 'diag-tab-btn-multi-agent',
    'diag-tab-btn-rules', 'diag-view-multi-agent', 'diag-view-rules', 'diag-rules-report-content',
    'ma-job-select', 'btn-ma-delete-job', 'ma-message', 'ma-issues', 'ma-problems',
    'ma-detail', 'ma-metrics-ribbon', 'ma-final-diagnosis-panel', 'ma-squad-ribbon',
    'ma-history-tbody', 'ma-history-empty', 'ma-history-table', 'ma-history-badge-total',
    'ma-history-badge-running', 'ma-history-badge-done', 'ma-history-badge-squads',
    'ma-nav-history-count', 'wf-ai-symptom-input', 'ma-dispatch-target'
  ];
  requiredIDs.forEach(id => getOrCreate(id));

  const document = {
    getElementById: id => getOrCreate(id),
    createElement: tag => new MockElement(tag),
    createTextNode: text => {
      const t = new MockElement('#text');
      t.textContent = text;
      return t;
    },
    querySelectorAll: () => [],
    addEventListener: () => {},
    removeEventListener: () => {}
  };

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    Date
  });

  // 加载 diagnosis.js 与 multi_agent.js
  const diagnosisCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/diagnosis.js'), 'utf8');
  const multiAgentCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');

  vm.runInContext(diagnosisCode, context);
  vm.runInContext(multiAgentCode, context);

  const app = context.window.app;
  app.currentUser = { username: 'admin', role: 'admin' };
  app.openModal = () => {};
  app.closeModal = () => {};
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });
  app.updateNewDiagnosisArchiveBanner = () => {};
  app.toggleNewDiagnosisForm = (show) => { app.newDiagnosisFormVisible = show; };
  app.updateMultiAgentJobControls = () => {};
  app.switchWorkbenchSubTab = () => {};
  app.renderMultiAgentFinalDiagnosis = (job) => {
    if (job) {
      getOrCreate('ma-final-diagnosis-panel').style.display = 'block';
    }
  };
  app.renderMultiAgentSquadRibbon = () => {};
  app.renderMultiAgentMetricsRibbon = () => {};
  app.renderMultiAgentDAGRibbon = () => {};
  app.renderMultiAgentLogData = () => {};
  app.setMultiAgentWorkbenchMode = () => {};
  app.api = async () => ({ ok: true, json: async () => ({}) });

  return { app, elements, getOrCreate };
}

async function testArchiveSwitchSanitization() {
  const { app, getOrCreate } = setupTestEnvironment();

  // 1. 模拟处于日志包 arc-1，且包含已完成的诊断任务 job-1
  app.currentDiagnosisArchiveID = 'arc-1';
  app.multiAgentJob = {
    id: 'job-1',
    archive_id: 'arc-1',
    status: 'done',
    title: 'Ceph OSD Latency Root Cause'
  };
  const panel = getOrCreate('ma-final-diagnosis-panel');
  panel.style.display = 'block';

  // 2. 用户切换打开日志包 arc-2（全新的未诊断日志包）
  await app.viewDiagnosis('arc-2');

  // 3. 断言 Layer 1 归档入口原子清洗：
  assert.equal(app.currentDiagnosisArchiveID, 'arc-2', '当前归档上下文应切换为 arc-2');
  assert.equal(app.multiAgentJob, null, '旧日志包的任务对象必须在切换归档入口被原子清空');
  assert.equal(panel.style.display, 'none', '最终诊断报告置顶面板必须被立即收起隐藏');
  console.log('✔ 测试 1 通过: 切换日志包时旧归档诊断任务内存状态与报告面板被原子清空');
}

async function testEmptyArchiveNoCrossFallback() {
  const { app, getOrCreate } = setupTestEnvironment();

  // 模拟系统中存在其他归档的任务 (如 arc-other 的任务)
  const otherArchiveJob = {
    id: 'job-other',
    archive_id: 'arc-other',
    status: 'done',
    title: '网络分区诊断报告'
  };

  // Mock 请求：后端返回仅包含全局其他归档的任务，当前归档 arc-empty 没有任何任务
  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs?archive_id=arc-empty')) {
      return [];
    }
    if (path.startsWith('squad-tasks?archive_id=arc-empty')) {
      return [];
    }
    if (path === 'jobs' || path === 'squad-tasks') {
      return [otherArchiveJob];
    }
    return [];
  };

  let selectedJobID = null;
  app.selectMultiAgentJob = async (id) => {
    selectedJobID = id;
  };

  // 调用加载无任务归档 arc-empty 的历史
  await app.loadArchiveMultiAgentHistory('arc-empty');

  // 断言 Layer 2 & Layer 3:
  assert.equal(app.multiAgentJobsList.length, 0, '当前归档任务列表应为 0');
  assert.equal(app.multiAgentJob, null, '当前多 Agent 任务引用必须为 null');
  assert.equal(selectedJobID, null, '严禁调用 selectMultiAgentJob 选取跨归档任务');
  assert.equal(app.newDiagnosisFormVisible, true, '无任务归档必须自动展开“发起新诊断”表单');
  
  const select = getOrCreate('ma-job-select');
  assert.ok(select.children.length >= 1, '下拉列表应存在空提示选项');
  assert.ok(select.children[0].textContent.includes('当前日志包暂无任务记录'), '下拉选单应明确提示当前日志包暂无任务记录');
  console.log('✔ 测试 2 通过: 无任务日志包绝不跨归档兜底偷取其他日志包任务，并正确引导空状态');
}

async function testDropdownAndHistoryListScoping() {
  const { app, getOrCreate } = setupTestEnvironment();

  const jobArc1 = { id: 'job-arc-1', archive_id: 'arc-1', status: 'done', title: '日志包1诊断' };
  const jobArc2 = { id: 'job-arc-2', archive_id: 'arc-2', status: 'done', title: '日志包2诊断' };

  app.multiAgentRequest = async (path) => {
    // 即使接口返回了混合数据，前端 Layer 2 必须实施二次强过滤
    return [jobArc1, jobArc2];
  };

  app.selectMultiAgentJob = async (id) => {
    app.selectedJobInWorkbench = id;
  };

  await app.loadArchiveMultiAgentHistory('arc-1');

  // 断言：
  assert.equal(app.multiAgentJobsList.length, 1, '当前归档任务列表必须仅包含 arc-1 的任务');
  assert.equal(app.multiAgentJobsList[0].id, 'job-arc-1');

  const select = getOrCreate('ma-job-select');
  assert.equal(select.children.length, 1, '下拉列表仅能包含 1 项本归档任务');
  assert.ok(select.children[0].textContent.includes('job-arc-1'), '下拉项必须为 job-arc-1');
  assert.ok(!select.children.some(c => c.textContent.includes('job-arc-2')), '下拉项严禁包含 arc-2 的任务');
  assert.equal(app.selectedJobInWorkbench, 'job-arc-1', '选中的任务必须为 arc-1 的专属任务');
  console.log('✔ 测试 3 通过: 任务下拉选单与任务列表强制按 archive_id 严格隔离');
}

async function testRenderTimeScopeGuard() {
  const { app, getOrCreate } = setupTestEnvironment();

  app.currentDiagnosisArchiveID = 'arc-legit';

  // 模拟请求 job 详情返回了一个属于其他归档 arc-alien 的任务
  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/job-alien')) {
      return {
        id: 'job-alien',
        archive_id: 'arc-alien',
        status: 'done',
        title: '恶意篡改或意外泄露的跨归档任务',
        issues: [{ status: 'done' }]
      };
    }
    return null;
  };

  // 意外触发了非本归档的任务渲染
  await app.selectMultiAgentJob('job-alien');

  // 断言 Layer 4 运行时守卫：
  assert.equal(app.multiAgentJob, null, 'Scope Guard 必须拦截跨归档任务，阻止其挂载到 multiAgentJob');
  const panel = getOrCreate('ma-final-diagnosis-panel');
  assert.equal(panel.style.display, 'none', '最终报告面板必须维持隐藏，严禁破窗渲染');
  console.log('✔ 测试 4 通过: Layer 4 运行时守卫成功拦截非法跨归档任务渲染');
}

async function testStandaloneSquadWorkbenchNotBlockedByStaleArchiveId() {
  const { app } = setupTestEnvironment();

  // 模拟用户在日志查看器浏览过归档 arc-viewer-stale，且之前打开了“新建任务”表单
  app.currentArchiveId = 'arc-viewer-stale';
  app.currentDiagnosisArchiveID = null;
  app.squadWorkbench = true;
  app.newDiagnosisFormVisible = true;
  app.renderMultiAgentJob = () => {};
  app.updateMultiAgentJobControls = () => {};
  app.updateMultiAgentLiveProgress = () => {};
  app.isMultiAgentCenterVisible = () => false;

  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs/squad-job-other')) {
      return {
        id: 'squad-job-other',
        kind: 'squad',
        archive_id: 'arc-other',
        status: 'in_progress',
        title: '来自 AI 任务中心的小队任务',
        issues: [{ id: 'root-1', kind: 'root', status: 'in_progress' }],
        runs: []
      };
    }
    return null;
  };

  await app.selectMultiAgentJob('squad-job-other');

  assert.ok(app.multiAgentJob, '独立小队工作台不得被浏览页残留的 currentArchiveId 误拦');
  assert.equal(app.multiAgentJob.id, 'squad-job-other', '必须成功挂载目标小队任务');
  assert.equal(app.newDiagnosisFormVisible, false, '进入独立小队工作台时必须收起新建任务卡片');
  console.log('✔ 测试 5 通过: 独立小队工作台不受残留 currentArchiveId 误拦并自动收起新建任务表单');
}

async function testStandaloneGenericSquadDoesNotLeakIntoArchiveDiagnosis() {
  const { app, elements } = setupTestEnvironment();

  const modal = elements.get('modal-diagnosis');
  const rulesBtn = elements.get('diag-tab-btn-rules');
  const panel = elements.get('ma-final-diagnosis-panel');

  // 模拟从 AI 任务中心打开了一个无 archive_id 的通用小队任务（且停留在全屏报告模式）
  app.currentDiagnosisArchiveID = null;
  app.currentArchiveId = null;
  app.squadWorkbench = true;
  app.squadTaskID = 'squad-generic-1';
  app.multiAgentWorkbenchView = 'report';
  app.multiAgentPreferredView = 'report';
  app.multiAgentJob = {
    id: 'squad-generic-1',
    kind: 'squad',
    archive_id: '',
    status: 'done',
    title: '上一次通用 AI 小队任务',
    issues: [{ id: 'root-g', kind: 'root', status: 'done' }]
  };
  modal.classList.add('ma-modal-report-mode');
  modal.classList.add('ma-modal-squad-standalone');
  modal.classList.add('ma-modal-squad-workbench');
  rulesBtn.hidden = true;
  panel.style.display = 'block';

  let rulesRenderedFor = null;
  app.renderDiagnosisReport = (rep) => {
    rulesRenderedFor = rep.archive_id;
    elements.get('diag-rules-report-content').innerHTML = `<div class="ok">${rep.archive_id}</div>`;
  };
  app.api = async (url) => {
    if (url === '/api/reports/arc-clean') {
      return { ok: true, json: async () => ({ archive_id: 'arc-clean', health_score: 90, events: [] }) };
    }
    return { ok: false, json: async () => ({}) };
  };
  app.multiAgentRequest = async (path) => {
    if (path.startsWith('jobs?') || path.startsWith('squad-tasks?')) return [];
    return null;
  };
  app.setMultiAgentWorkbenchMode = function (isSquad) {
    this.squadWorkbench = Boolean(isSquad);
    modal.classList.toggle('ma-modal-squad-workbench', Boolean(isSquad));
    modal.classList.toggle('ma-modal-squad-standalone', Boolean(isSquad && !this.currentDiagnosisArchiveID));
    rulesBtn.hidden = Boolean(isSquad && !this.currentDiagnosisArchiveID);
  };

  await app.viewDiagnosis('arc-clean', false);
  await new Promise(resolve => setImmediate(resolve));

  assert.equal(app.currentDiagnosisArchiveID, 'arc-clean', '必须绑定目标日志归档 ID');
  assert.equal(app.squadTaskID, null, '必须清除残留的独立小队 task ID');
  assert.equal(app.multiAgentJob, null, '无任务日志包绝不能残留上一次通用 AI 小队任务');
  assert.equal(app.multiAgentWorkbenchView, 'board', '必须重置残留的 report 视图为 board');
  assert.equal(modal.classList.contains('ma-modal-report-mode'), false, '必须移除残留的 ma-modal-report-mode');
  assert.equal(modal.classList.contains('ma-modal-squad-standalone'), false, '必须移除残留的 ma-modal-squad-standalone');
  assert.equal(modal.classList.contains('ma-modal-squad-workbench'), false, '必须移除残留的 ma-modal-squad-workbench');
  assert.equal(rulesBtn.hidden, false, '必须恢复显示规则特征匹配报告页签按钮');
  assert.equal(panel.style.display, 'none', '必须隐藏上一次小队任务的报告面板');
  assert.equal(app.newDiagnosisFormVisible, true, '无任务日志包进入后必须显示新建任务表单');
  assert.equal(rulesRenderedFor, 'arc-clean', '规则特征匹配报告必须成功渲染而非卡在加载中');
  console.log('✔ 测试 6 通过: 独立通用 AI 小队任务不会泄漏至日志包诊断并恢复规则报告与新建表单');
}

async function testSwitchTabAndScopeGuardRejectGenericTaskInArchiveMode() {
  const { app, elements } = setupTestEnvironment();
  const modal = elements.get('modal-diagnosis');

  app.currentDiagnosisArchiveID = 'arc-bound';
  app.currentArchiveId = 'arc-bound';
  app.squadWorkbench = false;
  app.multiAgentWorkbenchView = 'report';
  app.multiAgentJob = {
    id: 'squad-generic-stale',
    kind: 'squad',
    archive_id: '',
    status: 'done',
    issues: []
  };
  modal.classList.add('ma-modal-report-mode');
  app.loadArchiveMultiAgentHistory = async () => {};

  app.switchDiagnosisTab('multi-agent');
  assert.equal(app.multiAgentJob, null, 'switchDiagnosisTab(multi-agent) 必须清理无 archive_id 的残留通用任务');
  assert.equal(app.multiAgentWorkbenchView, 'board', 'switchDiagnosisTab(multi-agent) 必须退出残留 report 视图');
  assert.equal(modal.classList.contains('ma-modal-report-mode'), false, '必须移除残留 ma-modal-report-mode');

  app.multiAgentRequest = async () => ({
    id: 'squad-generic-stale',
    kind: 'squad',
    archive_id: '',
    status: 'done',
    issues: [{ id: 'root-1', kind: 'root', status: 'done' }],
    runs: []
  });
  await app.selectMultiAgentJob('squad-generic-stale');
  assert.equal(app.multiAgentJob, null, 'Layer 4 守卫必须拦截无 archive_id 的通用任务挂载进归档工作台');
  console.log('✔ 测试 7 通过: switchDiagnosisTab 与 Layer 4 守卫均拦截无 archive_id 通用任务');
}

async function testRulesReportNeverHangsOnEmptyOrMismatchedPayload() {
  const { app, elements } = setupTestEnvironment();
  const container = elements.get('diag-rules-report-content');

  // 场景 A: archiveID 为空
  await app.loadRulesDiagnosisReport('');
  assert.ok(!container.innerHTML.includes('正在加载规则特征匹配诊断报告'), '空 archiveID 不得卡在加载提示');
  assert.ok(container.innerHTML.includes('未绑定具体日志包归档'), '空 archiveID 必须展示清晰空状态提示');

  // 场景 B: 接口返回 200 但 archive_id 不匹配
  app.currentDiagnosisArchiveID = 'arc-expected';
  app.api = async () => ({
    ok: true,
    json: async () => ({ archive_id: 'arc-other', events: [] })
  });
  await app.loadRulesDiagnosisReport('arc-expected');
  assert.ok(!container.innerHTML.includes('正在加载规则特征匹配诊断报告'), '不匹配的报告载荷不得卡在加载提示');
  assert.ok(container.innerHTML.includes('立即执行诊断'), '不匹配的报告载荷应提供重新诊断入口');
  console.log('✔ 测试 8 通过: 规则特征匹配报告对空/不匹配载荷不再永久卡在加载提示');
}

async function testReportModeExposesNewTaskEntryAndExitsReportView() {
  const { app, elements } = setupTestEnvironment();
  const modal = elements.get('modal-diagnosis');
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../../internal/web/static/css/style.css'), 'utf8');

  assert.ok(html.includes('id="btn-ma-topbar-new-task"'), 'index.html 必须在工作台顶栏提供新建任务按钮');
  assert.ok(
    css.includes('#modal-diagnosis.ma-modal-report-mode:not(.ma-modal-squad-standalone):not(.ma-modal-solo-workbench) #btn-ma-topbar-new-task'),
    'style.css 必须在归档绑定的报告模式下显示顶栏新建任务按钮'
  );

  app.currentDiagnosisArchiveID = 'arc-1';
  app.multiAgentWorkbenchView = 'report';
  modal.classList.add('ma-modal-report-mode');
  let switchedTo = null;
  app.switchMultiAgentWorkbenchView = (mode) => {
    switchedTo = mode;
    app.multiAgentWorkbenchView = mode;
    modal.classList.toggle('ma-modal-report-mode', mode === 'report');
  };
  app.switchWorkbenchSubTab = () => {};
  app.populateSquadDispatchOptions = () => {};
  app.detectAndFillArchiveTimeWindow = () => {};

  elements.get('wf-ai-symptom-input').focus = () => {};
  app.switchToNewDiagnosis();
  assert.equal(switchedTo, 'board', '报告模式下点击发起新任务必须先切换回 board 视图');
  assert.equal(modal.classList.contains('ma-modal-report-mode'), false, '切换至新建任务表单后必须移除 ma-modal-report-mode');
  assert.equal(app.newDiagnosisFormVisible, true, '必须展开新建任务表单');
  console.log('✔ 测试 9 通过: 归档报告模式保留发起新任务入口并正确切回表单视图');
}

async function main() {
  console.log('[TestArchiveDiagnosisIsolation] 启动 Agent 协同工作台日志包归档隔离自动化看护测试...');
  await testArchiveSwitchSanitization();
  await testEmptyArchiveNoCrossFallback();
  await testDropdownAndHistoryListScoping();
  await testRenderTimeScopeGuard();
  await testStandaloneSquadWorkbenchNotBlockedByStaleArchiveId();
  await testStandaloneGenericSquadDoesNotLeakIntoArchiveDiagnosis();
  await testSwitchTabAndScopeGuardRejectGenericTaskInArchiveMode();
  await testRulesReportNeverHangsOnEmptyOrMismatchedPayload();
  await testReportModeExposesNewTaskEntryAndExitsReportView();
  console.log('🎉 [TestArchiveDiagnosisIsolation] 全部看护测试用例 100% 通过！');
}

main().catch(err => {
  console.error('❌ 测试未通过:', err);
  process.exit(1);
});
