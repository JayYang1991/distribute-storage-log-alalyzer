require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.resolve(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. 验证 HTML 结构中指挥舱 DOM 节点 (主页面 + 协同工作台)
  assert.ok(html.includes('id="ma-squad-command-cockpit"'), 'index.html 必须包含 ma-squad-command-cockpit 容器');
  assert.ok(html.includes('id="cockpit-pane-directive"'), 'index.html 必须包含 cockpit-pane-directive 面板');
  assert.ok(html.includes('id="cockpit-pane-inject"'), 'index.html 必须包含 cockpit-pane-inject 面板');
  assert.ok(html.includes('id="cockpit-directives-history"'), 'index.html 必须包含 cockpit-directives-history 指令历史容器');
  assert.ok(html.includes('id="cockpit-require-agents"'), 'index.html 必须包含 cockpit-require-agents 多选框');
  assert.ok(html.includes('id="cockpit-exclude-agents"'), 'index.html 必须包含 cockpit-exclude-agents 多选框');

  // 工作台指挥舱与验收导航按钮
  assert.ok(html.includes('id="wb-ma-squad-command-cockpit"'), 'index.html 必须包含工作台专用 wb-ma-squad-command-cockpit 容器');
  assert.ok(html.includes('id="wb-cockpit-pane-directive"'), 'index.html 必须包含工作台专用 wb-cockpit-pane-directive 面板');
  assert.ok(html.includes('id="wb-cockpit-pane-inject"'), 'index.html 必须包含工作台专用 wb-cockpit-pane-inject 面板');
  assert.ok(html.includes('id="btn-quick-acceptance"'), 'index.html 必须包含快速跳转验收标准按钮 btn-quick-acceptance');
  assert.ok(html.includes('id="ma-squad-detail-acceptance-card"'), 'index.html 必须包含主页面详情验收卡片 ma-squad-detail-acceptance-card');

  // 2. 模拟 DOM 环境验证 squads.js 交互
  const elements = new Map();
  class MockElement {
    constructor(id) {
      this.id = id;
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this.style = {};
      this.hidden = false;
      this.classes = new Set();
      this.classList = {
        add: (...cls) => cls.forEach(c => this.classes.add(c)),
        remove: (...cls) => cls.forEach(c => this.classes.delete(c)),
        contains: (c) => this.classes.has(c),
      };
      this.children = [];
      this.selectedOptions = [];
    }
    append(...nodes) {
      nodes.forEach(n => this.children.push(n));
    }
    replaceChildren(...nodes) {
      this.children = [...nodes];
    }
  }

  const getEl = (id) => {
    if (!elements.has(id)) {
      elements.set(id, new MockElement(id));
    }
    return elements.get(id);
  };

  const windowMock = {
    app: {},
    location: { origin: 'http://localhost' },
    document: {
      getElementById: (id) => getEl(id),
      createElement: (tag) => new MockElement(tag),
      createTextNode: (txt) => ({ textContent: txt }),
      querySelector: () => null,
      querySelectorAll: () => [],
    }
  };

  const sandbox = {
    window: windowMock,
    document: windowMock.document,
    el: (id) => getEl(id),
    text: (tag, txt) => {
      const e = new MockElement(tag);
      e.textContent = txt;
      return e;
    },
    button: (txt, onclick) => {
      const b = new MockElement('button');
      b.textContent = txt;
      b.onclick = onclick;
      return b;
    },
    escapeHTML: (str) => str,
    states: { in_progress: '进行中', todo: '排队中', done: '已完成', failed: '失败' },
    setTimeout: (fn) => fn(),
    clearTimeout: () => {},
    Date: Date,
    console: console,
    alert: () => {},
    prompt: () => '补充排查命令',
    confirm: () => true,
  };
  vm.createContext(sandbox);

  const squadsJs = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/squads.js'), 'utf8');
  vm.runInContext(squadsJs, sandbox);
  const app = sandbox.window.app;

  // 验证方法导出
  assert.equal(typeof app.toggleSquadCockpit, 'function', 'app 必须导出 toggleSquadCockpit');
  assert.equal(typeof app.switchCockpitTab, 'function', 'app 必须导出 switchCockpitTab');
  assert.equal(typeof app.submitLeaderDirective, 'function', 'app 必须导出 submitLeaderDirective');
  assert.equal(typeof app.submitInjectStage, 'function', 'app 必须导出 submitInjectStage');
  assert.equal(typeof app.promptSteerStage, 'function', 'app 必须导出 promptSteerStage');
  assert.equal(typeof app.renderSquadCockpit, 'function', 'app 必须导出 renderSquadCockpit');

  // 3. 测试 renderSquadCockpit
  const mockJob = {
    id: 'squad-job-1',
    status: 'in_progress',
    squad: { id: 'squad-1', name: 'SRE Squad', leader_agent_id: 'leader', member_ids: ['leader', 'worker_net', 'worker_storage'] },
    config: {
      agents: [
        { id: 'leader', name: 'Leader Agent' },
        { id: 'worker_net', name: 'Network Worker' },
        { id: 'worker_storage', name: 'Storage Worker' }
      ]
    },
    issues: [
      { id: 'root', kind: 'root', status: 'in_progress' },
      { id: 'issue-1', kind: 'squad_member', agent_id: 'worker_net', title: 'Network check', status: 'in_progress', question: 'check eth0', injected_by: 'admin_sre' }
    ],
    squad_directives: [
      { id: 'dir-1', directive: '只看网络', require_agents: ['worker_net'], status: 'pending', author: 'admin', created_at: new Date().toISOString() }
    ]
  };

  const origCanManage = app.canManageSquadTask;
  app.canManageSquadTask = () => true;
  app.renderSquadCockpit(mockJob);

  // 指挥舱应可见
  const cockpit = getEl('ma-squad-command-cockpit');
  assert.equal(cockpit.hidden, false, '进行中小队任务指挥舱应可见');

  // 下拉选项填充测试
  const injSelect = getEl('cockpit-inject-agent');
  assert.equal(injSelect.children.length, 2, '插单专家选项应过滤掉队长，仅保留其余 2 位专家');

  // 4. 测试 switchCockpitTab
  app.switchCockpitTab('inject');
  assert.equal(getEl('cockpit-pane-directive').hidden, true, '切换至插单后 directive 面板应隐藏');
  assert.equal(getEl('cockpit-pane-inject').hidden, false, '切换至插单后 inject 面板应显示');

  app.switchCockpitTab('directive');
  assert.equal(getEl('cockpit-pane-directive').hidden, false, '切换回指令后 directive 面板应显示');
  assert.equal(getEl('cockpit-pane-inject').hidden, true, '切换回指令后 inject 面板应隐藏');

  // 5. 测试 renderSquadTask 阶段卡片渲染
  app.renderSquadTask(mockJob);
  const stagesContainer = getEl('ma-squad-task-stages');
  assert.equal(stagesContainer.children.length, 1, '应渲染 1 个非 root 阶段');

  // 6. 测试协同工作台指挥舱 (wb- 前缀) 渲染
  app.renderSquadCockpit(mockJob, 'wb-');
  const wbCockpit = getEl('wb-ma-squad-command-cockpit');
  assert.equal(wbCockpit.hidden, false, '协同工作台小队指挥舱应可见');
  const wbInjSelect = getEl('wb-cockpit-inject-agent');
  assert.equal(wbInjSelect.children.length, 2, '工作台插单专家选项应正确过滤掉队长');

  // 工作台 tab 切换测试
  app.switchCockpitTab('inject', 'wb-');
  assert.equal(getEl('wb-cockpit-pane-directive').hidden, true, '工作台切换至插单后 directive 面板应隐藏');
  assert.equal(getEl('wb-cockpit-pane-inject').hidden, false, '工作台切换至插单后 inject 面板应显示');

  // 7. 测试验收标准联动渲染
  mockJob.kind = 'squad';
  mockJob.acceptance = {
    version: 1,
    status: 'pending',
    criteria: [
      { id: 'crit-1', description: '验证网络丢包率小于0.1%', verification: '核对 ifconfig 与 netstat' },
      { id: 'crit-2', description: '存储节点 IOPS 恢复基线', verification: '对比 iostat 指标' }
    ],
    checks: [
      { criterion_id: 'crit-1', status: 'passed', reason: '网卡 drop 计数归零' }
    ]
  };

  app.renderSquadAcceptance(mockJob);
  const quickBtn = getEl('btn-quick-acceptance');
  assert.equal(quickBtn.style.display, 'inline-flex', '小队任务验收标准快捷按钮应显示');
  const quickText = getEl('ma-quick-acceptance-text');
  assert.equal(quickText.textContent, '1/2 通过', '验收通过比例应正确计算');

  const detailAcceptanceCard = getEl('ma-squad-detail-acceptance-card');
  assert.equal(detailAcceptanceCard.hidden, false, '主页面详情验收标准卡片应可见');

  // 8. 专项回归：通用小队协作任务 (无 archive_id) 在 todo/running 等状态及不同权限下的指挥舱与按钮可见性
  const genericJob = {
    id: 'generic-task-1',
    kind: 'squad',
    archive_id: '',
    status: 'todo',
    can_manage: true,
    squad: { id: 'squad-generic', name: '通用小队', leader_agent_id: 'leader', member_ids: ['leader', 'worker_1'] },
    config: { agents: [{ id: 'leader', name: '队长' }, { id: 'worker_1', name: '专家1' }] },
    issues: [{ id: 'root', kind: 'root', status: 'todo' }],
    squad_directives: []
  };

  // 8.1 验证 canManageSquadTask: 后端下发 can_manage 时权威判定为 true
  app.canManageSquadTask = origCanManage;
  assert.equal(app.canManageSquadTask(genericJob), true, '当 job.can_manage === true 时，通用小队任务应判定为具备管理权限');

  // 8.2 验证 currentUser 为 null 时不误杀
  app.currentUser = null;
  assert.equal(app.canManageSquadTask(genericJob), true, 'currentUser 为 null 时应放行交由后端校验');

  // 8.3 验证通用任务处于 todo 状态下的指挥舱渲染
  app.renderSquadCockpit(genericJob);
  assert.equal(cockpit.hidden, false, '通用小队任务处于 todo 待执行状态时指挥舱应可见');
  assert.equal(getEl('cockpit-tabs-bar').style.display, 'flex', '通用小队任务的 Tab 栏必须为 flex 可见');
  assert.equal(getEl('cockpit-pane-directive').hidden, false, '干预队长分配面板必须默认可见');

  // 8.4 验证通用任务处于 running 状态下的工作台指挥舱渲染
  genericJob.status = 'running';
  genericJob.issues[0].status = 'running';
  app.renderSquadCockpit(genericJob, 'wb-');
  assert.equal(wbCockpit.hidden, false, '通用小队处于 running 状态时工作台指挥舱应可见');
  assert.equal(getEl('wb-cockpit-tabs-bar').style.display, 'flex', '工作台干预队长与插单按钮栏必须可见');

  // 8.5 验证 openSquadWorkbench 重置 currentDiagnosisArchiveID
  app.currentDiagnosisArchiveID = 'old-archive-123';
  app.openModal = () => {};
  app.switchDiagnosisTab = () => {};
  app.multiAgentRequest = async () => genericJob;
  app.selectMultiAgentJob = async () => {};
  await app.openSquadWorkbench('generic-task-1');
  assert.equal(app.currentDiagnosisArchiveID, null, '打开通用小队任务时必须将 currentDiagnosisArchiveID 清空为 null');

  // 9. 专项回归：小队任务档案点击行其他区域 (无 issues 的精简 job) 绝不崩溃
  const summaryOnlyJob = {
    id: 'task-summary-only',
    title: '精简小队任务摘要',
    symptom: '排查网络丢包',
    status: 'in_progress',
    squad: { id: 'squad-net', name: '网络专家小队' },
    created_at: new Date().toISOString()
  };
  // 必须能够安全渲染而不抛出 TypeError: Cannot read properties of undefined (reading '0')
  assert.doesNotThrow(() => {
    app.renderSquadTask(summaryOnlyJob);
  }, '精简小队任务 (无 issues) 调用 renderSquadTask 时绝不得崩溃');
  assert.equal(getEl('ma-squad-task-detail').hidden, false, '任务详情卡片应正常展示');

  // 验证 selectSquadTask 能够异步拉取并渲染
  let fetchCalled = false;
  app.multiAgentRequest = async (url) => {
    if (url.includes('jobs/task-summary-only')) {
      fetchCalled = true;
      return genericJob;
    }
    return genericJob;
  };
  await app.selectSquadTask('task-summary-only');
  assert.equal(fetchCalled, true, 'selectSquadTask 必须向后端请求完整任务详情');

  console.log('✔ [test_squad_intervention_cockpit.js] 全部前端指挥舱与交互用例 100% 通过！');
}

run().catch(err => {
  console.error('❌ 测试失败:', err);
  process.exit(1);
});
