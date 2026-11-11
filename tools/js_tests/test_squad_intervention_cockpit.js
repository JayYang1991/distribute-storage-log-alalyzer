require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.resolve(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 1. 验证 HTML 结构中指挥舱 DOM 节点
  assert.ok(html.includes('id="ma-squad-command-cockpit"'), 'index.html 必须包含 ma-squad-command-cockpit 容器');
  assert.ok(html.includes('id="cockpit-pane-directive"'), 'index.html 必须包含 cockpit-pane-directive 面板');
  assert.ok(html.includes('id="cockpit-pane-inject"'), 'index.html 必须包含 cockpit-pane-inject 面板');
  assert.ok(html.includes('id="cockpit-directives-history"'), 'index.html 必须包含 cockpit-directives-history 指令历史容器');
  assert.ok(html.includes('id="cockpit-require-agents"'), 'index.html 必须包含 cockpit-require-agents 多选框');
  assert.ok(html.includes('id="cockpit-exclude-agents"'), 'index.html 必须包含 cockpit-exclude-agents 多选框');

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

  console.log('✔ [test_squad_intervention_cockpit.js] 全部前端指挥舱与交互用例 100% 通过！');
}

run().catch(err => {
  console.error('❌ 测试失败:', err);
  process.exit(1);
});
