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
  assert.ok(html.includes('id="cockpit-require-agents-group"'), 'index.html 必须包含 cockpit-require-agents-group 勾选卡片容器');
  assert.ok(html.includes('id="cockpit-exclude-agents-group"'), 'index.html 必须包含 cockpit-exclude-agents-group 勾选卡片容器');

  // 工作台指挥舱与验收导航按钮
  assert.ok(html.includes('id="wb-ma-squad-command-cockpit"'), 'index.html 必须包含工作台专用 wb-ma-squad-command-cockpit 容器');
  assert.ok(html.includes('id="wb-cockpit-pane-directive"'), 'index.html 必须包含工作台专用 wb-cockpit-pane-directive 面板');
  assert.ok(html.includes('id="wb-cockpit-pane-inject"'), 'index.html 必须包含工作台专用 wb-cockpit-pane-inject 面板');
  assert.ok(html.includes('id="wb-cockpit-require-agents-group"'), 'index.html 必须包含工作台专用 wb-cockpit-require-agents-group 勾选卡片容器');
  assert.ok(html.includes('id="wb-cockpit-exclude-agents-group"'), 'index.html 必须包含工作台专用 wb-cockpit-exclude-agents-group 勾选卡片容器');
  assert.ok(html.includes('id="btn-quick-acceptance"'), 'index.html 必须包含快速跳转验收标准按钮 btn-quick-acceptance');
  assert.ok(html.includes('id="ma-squad-detail-acceptance-card"'), 'index.html 必须包含主页面详情验收卡片 ma-squad-detail-acceptance-card');

  // 1.1 验证 style.css 对任务看板与 HUD 样式的布局防坍塌防护
  const cssPath = path.resolve(__dirname, '../../internal/web/static/css/style.css');
  const css = fs.readFileSync(cssPath, 'utf8');
  assert.ok(css.includes('#ma-issues-body'), 'style.css 必须包含 #ma-issues-body 样式规则');
  assert.ok(css.includes('min-height: 180px'), 'style.css 必须为 #ma-issues-body 设置保底 min-height 避免纵向挤压坍塌');
  assert.ok(css.includes('squad-command-cockpit'), 'style.css 必须定义 squad-command-cockpit HUD 紧凑样式');
  assert.ok(css.includes('cockpit-expert-selector-grid'), 'style.css 必须定义 cockpit-expert-selector-grid 响应式网格样式');
  assert.ok(css.includes('cockpit-chip-group'), 'style.css 必须定义 cockpit-chip-group 自适应流式容器样式');
  assert.ok(css.includes('cockpit-chip'), 'style.css 必须定义 cockpit-chip 勾选卡片样式');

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
      this.dataset = {};
      this._className = '';
      this.classes = new Set();
      this.classList = {
        add: (...cls) => cls.forEach(c => { this.classes.add(c); this._className = Array.from(this.classes).join(' '); }),
        remove: (...cls) => cls.forEach(c => { this.classes.delete(c); this._className = Array.from(this.classes).join(' '); }),
        contains: (c) => this.classes.has(c),
        toggle: (c, force) => {
          const shouldAdd = typeof force === 'boolean' ? force : !this.classes.has(c);
          if (shouldAdd) {
            this.classes.add(c);
          } else {
            this.classes.delete(c);
          }
          this._className = Array.from(this.classes).join(' ');
          return shouldAdd;
        },
      };
      this.children = [];
      this.selectedOptions = [];
      this.attributes = new Map();
    }
    get className() { return this._className; }
    set className(val) {
      this._className = val || '';
      this.classes.clear();
      (this._className).split(/\s+/).filter(Boolean).forEach(c => this.classes.add(c));
    }
    focus() {}
    setAttribute(k, v) {
      this.attributes.set(k, v);
      this[k] = v;
    }
    getAttribute(k) {
      return this.attributes.get(k);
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
  assert.equal(typeof app.activateCockpitAction, 'function', 'app 必须导出 activateCockpitAction');
  assert.equal(typeof app.switchCockpitTab, 'function', 'app 必须导出 switchCockpitTab');
  assert.equal(typeof app.submitLeaderDirective, 'function', 'app 必须导出 submitLeaderDirective');
  assert.equal(typeof app.submitInjectStage, 'function', 'app 必须导出 submitInjectStage');
  assert.equal(typeof app.promptSteerStage, 'function', 'app 必须导出 promptSteerStage');
  assert.equal(typeof app.renderSquadCockpit, 'function', 'app 必须导出 renderSquadCockpit');
  assert.equal(typeof app.refreshCockpitChips, 'function', 'app 必须导出 refreshCockpitChips');
  assert.equal(typeof app.toggleCockpitAgent, 'function', 'app 必须导出 toggleCockpitAgent');
  assert.equal(typeof app.clearCockpitSelections, 'function', 'app 必须导出 clearCockpitSelections');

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

  // 3.1 验证专家勾选卡片矩阵 (Chip Checkboxes) 渲染与互斥联动
  const reqGroup = getEl('cockpit-require-agents-group');
  const excGroup = getEl('cockpit-exclude-agents-group');
  assert.equal(reqGroup.children.length, 3, '强制必须派发专家芯片容器应渲染全部 3 位小队成员');
  assert.equal(excGroup.children.length, 3, '严禁派发专家芯片容器应渲染全部 3 位小队成员');

  // 测试点击必选 worker_net
  app.toggleCockpitAgent('', 'require', 'worker_net');
  assert.equal(app._cockpitSelections[''].require.has('worker_net'), true, 'worker_net 应被加入强制必选集合');
  assert.equal(app._cockpitSelections[''].exclude.has('worker_net'), false, 'worker_net 不应在严禁派发集合中');

  // 检查隐藏 select 同步
  const reqSel = getEl('cockpit-require-agents');
  assert.ok(reqSel.selectedOptions.some(o => o.value === 'worker_net'), '隐藏 reqSelect 必须同步选中 worker_net');

  // 验证右侧严禁派发中 worker_net 的互斥禁用状态
  const excChips = excGroup.children;
  const excNetChip = excChips.find(c => c.getAttribute('data-agent-id') === 'worker_net');
  assert.ok(excNetChip, '严禁派发列表中应包含 worker_net 芯片');
  assert.equal(excNetChip.classList.contains('disabled-by-conflict'), true, '由于已在必选勾选，右侧 worker_net 芯片必须呈现 disabled-by-conflict 禁用态');

  // 测试互斥自愈：如果用户在严禁派发中勾选 worker_net，应自动将其从必选中移除
  app.toggleCockpitAgent('', 'exclude', 'worker_net');
  assert.equal(app._cockpitSelections[''].exclude.has('worker_net'), true, 'worker_net 应转入严禁派发集合');
  assert.equal(app._cockpitSelections[''].require.has('worker_net'), false, 'worker_net 必须从必选集合中互斥移除');
  const reqNetChip = reqGroup.children.find(c => c.getAttribute('data-agent-id') === 'worker_net');
  assert.equal(reqNetChip.classList.contains('disabled-by-conflict'), true, '左侧 worker_net 芯片必须呈现 disabled-by-conflict 禁用态');

  // 验证清空功能
  app.clearCockpitSelections('', 'exclude');
  assert.equal(app._cockpitSelections[''].exclude.has('worker_net'), false, '清空后 exclude 集合应为空');
  const reqNetChipAfterClear = reqGroup.children.find(c => c.getAttribute('data-agent-id') === 'worker_net');
  assert.equal(reqNetChipAfterClear.classList.contains('disabled-by-conflict'), false, '清空冲突项后，左侧禁用态必须自动解除');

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
  assert.equal(getEl('cockpit-tabs-bar').style.display, 'inline-flex', '通用小队任务的 Tab 栏必须为 inline-flex 可见');
  assert.equal(getEl('cockpit-pane-directive').hidden, false, '干预队长分配面板必须默认可见');

  // 8.4 验证通用任务处于 running 状态下的工作台指挥舱渲染
  genericJob.status = 'running';
  genericJob.issues[0].status = 'running';
  app.renderSquadCockpit(genericJob, 'wb-');
  assert.equal(wbCockpit.hidden, false, '通用小队处于 running 状态时工作台指挥舱应可见');
  assert.equal(getEl('wb-cockpit-tabs-bar').style.display, 'inline-flex', '工作台干预队长与插单按钮栏必须可见');

  // 8.5 验证 activateCockpitAction 与单行 HUD 点击展开/切换/再点收起
  const cockpitBody = getEl('ma-squad-cockpit-body');
  cockpitBody.hidden = true; // 初始收起
  app.activateCockpitAction('directive');
  assert.equal(cockpitBody.hidden, false, '点击干预队长按钮后，指挥舱主体应自动展开');
  assert.equal(getEl('cockpit-pane-directive').hidden, false, '干预队长分配面板应展开显示');
  assert.equal(getEl('btn-cockpit-tab-directive').classList.contains('active'), true, '干预队长按钮应置为 active');

  // 再次点击相同 Tab 触发收起
  app.activateCockpitAction('directive');
  assert.equal(cockpitBody.hidden, true, '再次点击当前已激活按钮应自动收起指挥舱主体');

  // 点击插单 Tab 展开并切换
  app.activateCockpitAction('inject');
  assert.equal(cockpitBody.hidden, false, '点击插单按钮后应展开主体');
  assert.equal(getEl('cockpit-pane-inject').hidden, false, '插单面板应展开显示');
  assert.equal(getEl('btn-cockpit-tab-inject').classList.contains('active'), true, '插单按钮应置为 active');

  // 8.6 验证提交指令后自动收起 Body 避免挤压下方看板，并自愈清空已选专家
  app.squadTaskID = 'generic-task-1';
  getEl('cockpit-directive-text').value = '必须先执行网络排查';
  app.toggleCockpitAgent('', 'require', 'worker_1');
  assert.equal(app._cockpitSelections[''].require.has('worker_1'), true, '提交前应已勾选 worker_1');
  let directiveSubmitted = false;
  app.multiAgentRequest = async (url, method, body) => {
    if (url.includes('leader-directive')) {
      directiveSubmitted = true;
      assert.ok(body.require_agents && body.require_agents.includes('worker_1'), '提交 payload 应包含 worker_1');
      return { ok: true };
    }
    return genericJob;
  };
  await app.submitLeaderDirective();
  assert.equal(directiveSubmitted, true, '指令应已通过 API 提交');
  assert.equal(app._cockpitSelections[''].require.has('worker_1'), false, '提交指令成功后，强制必派勾选必须自动清空，杜绝脏状态残留');
  assert.equal(cockpitBody.hidden, true, '下发强指令成功后，指挥舱主体必须自动收起以释放垂直空间');

  // 8.7 验证人工插单提交后也自动收起 Body
  cockpitBody.hidden = false;
  getEl('cockpit-inject-agent').value = 'worker_1';
  getEl('cockpit-inject-title').value = '深度排查网卡 drop';
  getEl('cockpit-inject-instructions').value = '请执行 ethtool -S 和 netstat';
  let injectSubmitted = false;
  app.multiAgentRequest = async (url, method, body) => {
    if (url.includes('inject-stage')) {
      injectSubmitted = true;
      return { ok: true };
    }
    return genericJob;
  };
  await app.submitInjectStage();
  assert.equal(injectSubmitted, true, '人工插单应已通过 API 提交');
  assert.equal(cockpitBody.hidden, true, '人工插单派发成功后，指挥舱主体必须自动收起以释放垂直空间');

  // 8.8 验证 openSquadWorkbench 重置 currentDiagnosisArchiveID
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

  // 10. 专项回归：小队全状态 (done, blocked, failed) 下指挥舱可见性与任务树/看板追问按钮
  // 10.1 验证 renderSquadCockpit 在 done, blocked, failed 下保持可见
  ['done', 'blocked', 'failed'].forEach(status => {
    const jobWithStatus = {
      ...genericJob,
      status: status,
      issues: [{ id: 'root', kind: 'root', status: status }]
    };
    app.renderSquadCockpit(jobWithStatus);
    assert.equal(cockpit.hidden, false, `小队在 ${status} 状态下指挥舱必须可见，允许 SRE 继续插单或干预`);
    assert.equal(getEl('cockpit-tabs-bar').style.display, 'inline-flex', `小队在 ${status} 状态下指挥舱操作栏必须为 inline-flex`);
  });

  // 10.2 验证 renderSquadTask 在 done, blocked, failed 阶段上均渲染 ➕ 追加追问任务
  const jobWithStages = {
    ...genericJob,
    status: 'done',
    issues: [
      { id: 'root', kind: 'root', status: 'done' },
      { id: 'leader-1', kind: 'squad_leader', agent_id: 'leader', title: '首轮总结', status: 'done' },
      { id: 'worker-blocked', kind: 'squad_member', agent_id: 'worker_1', title: '网络排查', status: 'blocked', error: '采集受阻' },
      { id: 'worker-failed', kind: 'squad_member', agent_id: 'worker_1', title: '存储排查', status: 'failed', error: '超时' }
    ]
  };
  app.renderSquadTask(jobWithStages);
  const renderedCards = getEl('ma-squad-task-stages').children;
  assert.equal(renderedCards.length, 3, '应渲染 3 个非 root 阶段卡片');
  renderedCards.forEach(card => {
    const actionRows = card.children.filter(c => c.className === 'ma-actions');
    assert.ok(actionRows.length > 0, '每个阶段卡片应有操作栏');
    const followBtns = actionRows[0].children.filter(b => b.textContent && b.textContent.includes('追加追问任务'));
    assert.ok(followBtns.length > 0, '已完成、受阻或失败的阶段卡片必须包含 ➕ 追加追问任务 按钮');
  });

  // 10.3 验证 multi_agent.js 任务树与看板卡片渲染 ➕ 追问 按钮
  const multiAgentJs = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');
  vm.runInContext(multiAgentJs, sandbox);
  app.multiAgentJob = jobWithStages;

  // 测试看板视图下的卡片
  getEl('ma-view').value = 'board';
  app.renderMultiAgentJob();
  const boardEl = getEl('ma-issues');
  const findButtonsByText = (node, txt) => {
    let res = [];
    if (node && typeof node.textContent === 'string' && node.textContent.includes(txt)) res.push(node);
    (node?.children || []).forEach(child => { res = res.concat(findButtonsByText(child, txt)); });
    return res;
  };
  const boardFollowBtns = findButtonsByText(boardEl, '➕ 追问');
  assert.ok(boardFollowBtns.length >= 3, `看板中处于 done/blocked/failed 的阶段卡片必须展示 ➕ 追问 按钮 (实际找到: ${boardFollowBtns.length})`);

  // 测试任务树视图下的卡片
  getEl('ma-view').value = 'tree';
  app.renderMultiAgentJob();
  const treeEl = getEl('ma-issues');
  const treeFollowBtns = findButtonsByText(treeEl, '➕ 追问');
  assert.ok(treeFollowBtns.length >= 3, `任务树中处于 done/blocked/failed 的阶段卡片必须展示 ➕ 追问 按钮 (实际找到: ${treeFollowBtns.length})`);

  // 10.4 验证检视器头部 ma-selected-issue-badges 渲染 ➕ 追加追问任务
  app.multiAgentDetailID = 'leader-1';
  app.renderMultiAgentDetail(true);
  const inspectorBadges = getEl('ma-selected-issue-badges');
  const detailFollowBtns = findButtonsByText(inspectorBadges, '➕ 追加追问任务');
  assert.ok(detailFollowBtns.length > 0, '已完成阶段在检视器头部必须展示 ➕ 追加追问任务 按钮');

  console.log('✔ [test_squad_intervention_cockpit.js] 全部前端指挥舱与交互用例 100% 通过！');
}

run().catch(err => {
  console.error('❌ 测试失败:', err);
  process.exit(1);
});
