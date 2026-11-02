require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构校验
  // ========================================================
  assert.ok(html.includes('id="ma-agent-runtime-group"'), 'ma-agent-runtime-group input must exist');
  assert.ok(html.includes('oninput="app.onMultiAgentRuntimeGroupChange()"'), 'ma-agent-runtime-group must hook oninput for group change');
  assert.ok(html.includes('id="ma-agent-local-executor"'), 'ma-agent-local-executor select must exist');
  assert.ok(html.includes('onchange="app.onMultiAgentExecutorChoiceChange()"'), 'ma-agent-local-executor must hook onchange');
  assert.ok(html.includes('id="ma-agent-executor-hint"'), 'ma-agent-executor-hint must exist');
  assert.ok(html.includes('id="ma-agent-custom-executor-input"'), 'ma-agent-custom-executor-input must exist');
  assert.ok(html.includes('oninput="app.updateMultiAgentExecutorHint()"'), 'custom-executor-input must hook oninput for hint updates');

  // ========================================================
  // 2. JS 行为测试：宿主机执行工具去重聚合与组负载均衡解耦
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  function makeMockElement(id, initial = {}) {
    return {
      id,
      value: initial.value !== undefined ? initial.value : '',
      textContent: initial.textContent !== undefined ? initial.textContent : '',
      checked: initial.checked !== undefined ? initial.checked : false,
      style: {},
      children: [],
      options: [],
      selectedOptions: [],
      hidden: false,
      append: function(...items) {
        items.forEach(it => {
          this.children.push(it);
          this.options.push(it);
          if (it.selected) this.selectedOptions.push(it);
        });
      },
      replaceChildren: function(...items) {
        this.children = [];
        this.options = [];
        this.selectedOptions = [];
        items.forEach(it => {
          this.children.push(it);
          this.options.push(it);
          if (it.selected) this.selectedOptions.push(it);
        });
      },
      querySelectorAll: function() { return []; },
      focus: () => {},
      ...initial
    };
  }

  const maElements = {};
  [
    'ma-agent-id', 'ma-agent-name', 'ma-agent-instructions', 'ma-agent-knowledge',
    'ma-agent-executor', 'ma-agent-local-executor', 'ma-agent-custom-executor-input',
    'ma-agent-custom-executor-btn', 'ma-agent-executor-hint',
    'ma-agent-model-group', 'ma-agent-runtime-group', 'ma-agent-max-concurrent',
    'ma-agent-skills', 'ma-agent-runtimes', 'ma-agent-editor-message',
    'ma-agent-editor', 'ma-agent-editor-title', 'ma-save-agent', 'ma-agent-id-regen',
    'ma-agent-remote-fields', 'ma-agent-builtin-fields', 'ma-agent-skills-checkboxes',
    'ma-agent-runtimes-checkboxes', 'ma-agent-count', 'ma-agent-empty',
    'ma-agent-table', 'ma-agent-list',
    'ma-sre-agent', 'ma-general-agent', 'ma-queue-timeout'
  ].forEach(id => {
    maElements[id] = makeMockElement(id);
  });

  const sandbox = {
    window: { app: {} },
    document: {
      getElementById: (id) => maElements[id] || null,
      createElement: (tag) => {
        const el = {
          tagName: tag.toUpperCase(),
          children: [],
          options: [],
          selectedOptions: [],
          style: {},
          dataset: {},
          value: '',
          textContent: '',
          append: function(...nodes) {
            nodes.forEach(n => {
              this.children.push(n);
              if (this.options) this.options.push(n);
            });
          },
          replaceChildren: function(...nodes) {
            this.children = [];
            if (this.options) this.options = [];
            this.selectedOptions = [];
            nodes.forEach(n => {
              this.children.push(n);
              if (this.options) this.options.push(n);
            });
          }
        };
        return el;
      }
    },
    el: (id) => maElements[id] || null,
    text: (tag, txt) => {
      const el = sandbox.document.createElement(tag);
      el.textContent = txt;
      return el;
    },
    console
  };

  vm.createContext(sandbox);
  vm.runInContext(multiAgentJs, sandbox);
  const app = sandbox.window.app;

  // 构造三台客户端节点样本（模拟生产环境 storage-pool 和 gpu-pool）：
  // rt-1 和 rt-2 在 storage-pool，均安装了 command 工具 "opencode"
  // rt-3 在 gpu-pool，也安装了 command 工具 "opencode"
  // 此外 rt-1 安装了独占工具 "disk-diag"，rt-2 安装了独占工具 "net-trace"
  app.multiAgentRuntimes = [
    {
      id: "rt-1",
      name: "存储节点-01",
      group: "storage-pool",
      approved: true,
      agents: [
        { id: "opencode", name: "OpenCode解释器", kind: "command", available: true },
        { id: "disk-diag", name: "磁盘诊断工具", kind: "command", available: true }
      ]
    },
    {
      id: "rt-2",
      name: "存储节点-02",
      group: "storage-pool",
      approved: true,
      agents: [
        { id: "opencode", name: "OpenCode解释器", kind: "command", available: true },
        { id: "net-trace", name: "网络链路探测", kind: "command", available: true }
      ]
    },
    {
      id: "rt-3",
      name: "计算节点-01",
      group: "gpu-pool",
      approved: true,
      agents: [
        { id: "opencode", name: "OpenCode解释器", kind: "command", available: true }
      ]
    }
  ];

  // 初始化多 Agent 配置
  app.multiAgentConfig = {
    agents: [],
    bindings: [],
    skills: []
  };
  app.publishMultiAgentConfig = async () => {};
  app.closeMultiAgentExpertEditor = () => {};
  app.renderMultiAgentConfig = () => {};

  // ----------------------------------------------------
  // 测试 1：跨节点同名 Capability 在下拉菜单中必须去重聚合
  // ----------------------------------------------------
  maElements['ma-agent-runtime-group'].value = '';
  app.renderMultiAgentExecutorChoices('');

  const executorSelect = maElements['ma-agent-local-executor'];
  // 应该仅有 4 项：默认空项、opencode(聚合)、disk-diag、net-trace
  assert.equal(executorSelect.children.length, 4, '跨节点同名工具必须去重聚合为唯一选项，不得按节点膨胀重复');
  assert.equal(executorSelect.children[0].value, '');
  assert.equal(executorSelect.children[1].value, 'opencode');
  assert.equal(executorSelect.children[2].value, 'disk-diag');
  assert.equal(executorSelect.children[3].value, 'net-trace');

  // 校验全局无分组时的聚合文本展示
  assert.ok(executorSelect.children[1].textContent.includes('3 个节点就绪负载均衡'), 'opencode 应标注 3 个节点就绪负载均衡');
  assert.ok(executorSelect.children[2].textContent.includes('节点 存储节点-01 就绪'), 'disk-diag 应标注独占节点');
  assert.ok(executorSelect.children[3].textContent.includes('节点 存储节点-02 就绪'), 'net-trace 应标注独占节点');

  // ----------------------------------------------------
  // 测试 2：绑定客户端分组时的组作用域智能感知与动态展示
  // ----------------------------------------------------
  maElements['ma-agent-runtime-group'].value = 'storage-pool';
  app.onMultiAgentRuntimeGroupChange();

  const refreshedOptions = maElements['ma-agent-local-executor'].children;
  assert.equal(refreshedOptions.length, 4);
  // storage-pool 组内有 rt-1 和 rt-2 两个节点包含 opencode
  assert.ok(refreshedOptions[1].textContent.includes('[组 storage-pool: 2/2 节点就绪]'), 'opencode 应感知当前绑定的 storage-pool 组并展示 2/2 节点就绪');

  // ----------------------------------------------------
  // 测试 3：选择执行工具时，严禁强行单选绑定单一 node 导致组负载均衡失效
  // ----------------------------------------------------
  // 先初始化 ma-agent-runtimes 原生选项
  const runtimesSelect = maElements['ma-agent-runtimes'];
  runtimesSelect.replaceChildren(
    { value: 'rt-1', selected: false },
    { value: 'rt-2', selected: false },
    { value: 'rt-3', selected: false }
  );

  // 用户选中 opencode 工具
  executorSelect.value = 'opencode';
  app.onMultiAgentExecutorChoiceChange();

  // 校验关键防线：ma-agent-runtimes 中的任何节点不得被擅自选中！
  const anyRuntimeSelected = runtimesSelect.options.some(opt => opt.selected);
  assert.equal(anyRuntimeSelected, false, '选择执行工具严禁篡改 ma-agent-runtimes 单机选择，保持组级负载均衡干净！');

  // 校验提示信息清晰说明组内自动负载均衡
  const hintText = maElements['ma-agent-executor-hint'].textContent;
  assert.ok(hintText.includes('全自动抢占式负载均衡'), '提示文案应明确告知用户组内支持全自动抢占负载均衡');

  // ----------------------------------------------------
  // 测试 4：保存 Agent 时数据契约完整性看护
  // ----------------------------------------------------
  maElements['ma-agent-id'].value = 'storage-diagnoser';
  maElements['ma-agent-name'].value = '存储诊断智能体';
  maElements['ma-agent-instructions'].value = '负责检测存储节点异常';
  maElements['ma-agent-executor'].value = 'remote';
  app.toggleMultiAgentExecutor();

  await app.saveMultiAgentExpert();

  const savedAgent = app.multiAgentConfig.agents.find(a => a.id === 'storage-diagnoser');
  assert.ok(savedAgent, 'Agent 必须成功保存');
  assert.equal(savedAgent.executor, 'remote');
  assert.equal(savedAgent.runtime_group, 'storage-pool', '必须保留客户端分组');
  assert.equal(savedAgent.executor_id, 'opencode', '执行工具 ID 必须为 opencode');
  assert.equal(savedAgent.runtime_ids.length, 0, 'runtime_ids 必须为空数组，确保后端调度按组进行负载均衡抢占！');

  // ----------------------------------------------------
  // 测试 5：自定义执行器切换与提示更新
  // ----------------------------------------------------
  app.toggleMultiAgentCustomExecutorInput();
  assert.equal(maElements['ma-agent-custom-executor-input'].style.display, '');
  maElements['ma-agent-custom-executor-input'].value = 'custom-cli-tool';
  app.updateMultiAgentExecutorHint();
  assert.ok(maElements['ma-agent-executor-hint'].textContent.includes('自定义或离线能力'));

  console.log('✔ 宿主机执行工具去重聚合与组负载均衡前端回归测试 100% 通过！');
}

run().catch(err => {
  console.error('❌ 测试执行失败:', err);
  process.exit(1);
});
