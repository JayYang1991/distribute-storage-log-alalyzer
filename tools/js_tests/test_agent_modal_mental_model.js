require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构校验：执行底座卡片、三档大脑选择与拓扑透视
  // ========================================================
  assert.ok(html.includes('id="ma-agent-mode-card-builtin"'), 'ma-agent-mode-card-builtin must exist');
  assert.ok(html.includes('id="ma-agent-mode-card-remote"'), 'ma-agent-mode-card-remote must exist');
  assert.ok(html.includes('id="ma-agent-mode-builtin"'), 'ma-agent-mode-builtin radio must exist');
  assert.ok(html.includes('id="ma-agent-mode-remote"'), 'ma-agent-mode-remote radio must exist');
  assert.ok(html.includes('onclick="app.selectMultiAgentExecutorMode(\'builtin\')"'), 'builtin card must hook selectMultiAgentExecutorMode');
  assert.ok(html.includes('onclick="app.selectMultiAgentExecutorMode(\'remote\')"'), 'remote card must hook selectMultiAgentExecutorMode');

  // 三档模型选择
  assert.ok(html.includes('id="ma-builtin-model-mode-global"'), 'ma-builtin-model-mode-global radio must exist');
  assert.ok(html.includes('id="ma-builtin-model-mode-specific"'), 'ma-builtin-model-mode-specific radio must exist');
  assert.ok(html.includes('id="ma-builtin-model-mode-group"'), 'ma-builtin-model-mode-group radio must exist');
  assert.ok(html.includes('onchange="app.onMultiAgentBuiltinModelModeChange()"'), 'model mode radios must hook onMultiAgentBuiltinModelModeChange');

  // 对应展示面板
  assert.ok(html.includes('id="ma-builtin-model-global-panel"'), 'ma-builtin-model-global-panel must exist');
  assert.ok(html.includes('id="ma-builtin-model-specific-panel"'), 'ma-builtin-model-specific-panel must exist');
  assert.ok(html.includes('id="ma-builtin-model-group-panel"'), 'ma-builtin-model-group-panel must exist');
  assert.ok(html.includes('id="ma-agent-specific-model"'), 'ma-agent-specific-model select must exist');
  assert.ok(html.includes('id="ma-agent-model-group"'), 'ma-agent-model-group input must exist');
  assert.ok(html.includes('id="ma-agent-model-group-preview"'), 'ma-agent-model-group-preview must exist');

  // 拓扑透视
  assert.ok(html.includes('id="ma-agent-topology-preview"'), 'ma-agent-topology-preview must exist');
  assert.ok(html.includes('id="ma-agent-topology-flow"'), 'ma-agent-topology-flow must exist');
  assert.ok(html.includes('id="ma-agent-topology-status"'), 'ma-agent-topology-status badge must exist');

  // ========================================================
  // 2. JS 行为与心智模型模拟测试
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  function makeMockElement(id, initial = {}) {
    const classListSet = new Set(initial.classes || []);
    const elem = {
      id,
      value: initial.value !== undefined ? initial.value : '',
      textContent: initial.textContent !== undefined ? initial.textContent : '',
      checked: initial.checked !== undefined ? initial.checked : false,
      style: initial.style || {},
      children: [],
      options: [],
      selectedOptions: [],
      hidden: initial.hidden !== undefined ? initial.hidden : false,
      classList: {
        add: (cls) => classListSet.add(cls),
        remove: (cls) => classListSet.delete(cls),
        contains: (cls) => classListSet.has(cls),
      },
      appendChild: function(node) {
        this.children.push(node);
        if (node.tagName === 'OPTION' || node.value !== undefined) {
          this.options.push(node);
          if (node.selected) this.selectedOptions.push(node);
        }
      },
      append: function(...items) {
        items.forEach(it => {
          this.children.push(it);
          if (it.tagName === 'OPTION' || it.value !== undefined) {
            this.options.push(it);
            if (it.selected) this.selectedOptions.push(it);
          }
        });
      },
      replaceChildren: function(...items) {
        this.children = [];
        this.options = [];
        this.selectedOptions = [];
        items.forEach(it => {
          this.children.push(it);
          if (it.tagName === 'OPTION' || it.value !== undefined) {
            this.options.push(it);
            if (it.selected) this.selectedOptions.push(it);
          }
        });
      },
      querySelectorAll: function() { return []; },
      focus: () => {},
      ...initial
    };
    return elem;
  }

  const elements = {};
  const elementIds = [
    'modal-agent-editor', 'ma-agent-editor', 'ma-agent-editor-title', 'ma-save-agent',
    'ma-agent-editor-message', 'ma-agent-id', 'ma-agent-id-regen', 'ma-agent-name',
    'ma-agent-executor', 'ma-agent-mode-builtin', 'ma-agent-mode-remote',
    'ma-agent-mode-card-builtin', 'ma-agent-mode-card-remote',
    'ma-agent-builtin-fields', 'ma-agent-remote-fields',
    'ma-builtin-model-mode-global', 'ma-builtin-model-mode-specific', 'ma-builtin-model-mode-group',
    'ma-builtin-model-global-panel', 'ma-builtin-model-specific-panel', 'ma-builtin-model-group-panel',
    'ma-agent-global-model-name', 'ma-agent-global-model-badge', 'ma-agent-global-model-desc',
    'ma-agent-specific-model', 'ma-agent-specific-model-hint',
    'ma-agent-model-group', 'ma-agent-model-group-list', 'ma-agent-model-group-preview',
    'ma-remote-mode-group', 'ma-remote-mode-individual',
    'ma-remote-group-panel', 'ma-remote-individual-panel',
    'ma-agent-runtime-group', 'ma-agent-runtime-group-list',
    'ma-agent-runtimes-checkboxes', 'ma-agent-runtimes',
    'ma-agent-max-concurrent', 'ma-agent-local-executor',
    'ma-agent-custom-executor-btn', 'ma-agent-custom-executor-input', 'ma-agent-executor-hint',
    'ma-agent-topology-preview', 'ma-agent-topology-flow', 'ma-agent-topology-status',
    'ma-agent-instructions', 'ma-agent-knowledge', 'ma-agent-skills-checkboxes', 'ma-agent-skills',
    'ma-agent-react-override-details', 'ma-agent-react-max-steps', 'ma-agent-react-soft-deadline',
    'ma-agent-react-max-parallel', 'ma-agent-react-loop-dup', 'ma-agent-react-loop-zero',
    'ma-agent-react-validation-retries', 'ma-agent-design-description', 'ma-agent-design-status',
    'ma-agent-design-preview', 'ma-agent-design-apply', 'ma-agent-design-generate',
    'ma-agent-design-draft', 'ma-agent-design-review', 'ma-agent-design-history', 'ma-agent-design-notes'
  ];

  elementIds.forEach(id => {
    elements[id] = makeMockElement(id);
  });

  // 初始状态
  elements['ma-agent-executor'].value = 'builtin';
  elements['ma-agent-mode-builtin'].checked = true;
  elements['ma-agent-mode-card-builtin'].classList.add('active');
  elements['ma-builtin-model-mode-global'].checked = true;

  const mockApp = {
    multiAgentConfig: {
      sre_agent_id: 'sre-1',
      agents: [],
      skills: [
        { id: 'skill-ceph', name: 'Ceph 诊断技能' },
        { id: 'skill-tcp', name: '网络丢包排查' }
      ]
    },
    multiAgentRuntimes: [
      {
        id: 'rt-1',
        name: 'Node-1-GPU',
        group: 'gpu-workers',
        groups: ['gpu-workers'],
        approved: true,
        agents: [
          { id: 'opencode', name: 'OpenCode CLI', available: true },
          { id: 'codex', name: 'Codex Tool', available: true }
        ]
      },
      {
        id: 'rt-2',
        name: 'Node-2-GPU',
        group: 'gpu-workers',
        groups: ['gpu-workers'],
        approved: true,
        agents: [
          { id: 'opencode', name: 'OpenCode CLI', available: true }
        ]
      }
    ],
    _aiConfigData: {
      active_model_id: 'prof-deepseek-r1',
      models: [
        {
          id: 'prof-deepseek-r1',
          name: 'DeepSeek-R1-671B',
          model: 'deepseek-reasoner',
          provider: 'openai',
          group: 'reasoning-pool',
          context_window: 65536,
          temperature: 0.2,
          enabled: true
        },
        {
          id: 'prof-qwen',
          name: 'Qwen-2.5-72B',
          model: 'qwen2.5:72b',
          provider: 'ollama',
          group: 'fast-pool',
          context_window: 32768,
          temperature: 0.35,
          enabled: true
        }
      ]
    },
    openModal: () => {},
    closeModal: () => {},
    generateMultiAgentExpertID: () => 'agent-test-uuid',
    captureMultiAgentPolicy: () => {},
    resetMultiAgentDesignProcess: () => {}
  };

  const sandbox = {
    window: { app: mockApp },
    app: mockApp,
    document: {
      getElementById: (id) => elements[id] || null,
      querySelector: (selector) => {
        if (selector === "input[name='ma-agent-executor-mode']:checked") {
          return elements['ma-agent-mode-remote'].checked ? elements['ma-agent-mode-remote'] : elements['ma-agent-mode-builtin'];
        }
        if (selector === "input[name='ma-builtin-model-mode']:checked") {
          if (elements['ma-builtin-model-mode-specific'].checked) return elements['ma-builtin-model-mode-specific'];
          if (elements['ma-builtin-model-mode-group'].checked) return elements['ma-builtin-model-mode-group'];
          return elements['ma-builtin-model-mode-global'];
        }
        if (selector === "input[name='ma-remote-target-mode']:checked") {
          return elements['ma-remote-mode-individual'].checked ? elements['ma-remote-mode-individual'] : elements['ma-remote-mode-group'];
        }
        return null;
      },
      querySelectorAll: () => [],
      createElement: (tag) => {
        const el = makeMockElement('mock-' + tag);
        el.tagName = tag.toUpperCase();
        return el;
      }
    },
    el: (id) => elements[id] || null,
    text: (tag, txt) => {
      const el = makeMockElement('mock-' + tag);
      el.tagName = tag.toUpperCase();
      el.textContent = txt;
      return el;
    },
    console,
    setTimeout: (fn) => fn(),
    clearTimeout: () => {},
    Set,
    Array,
    Object,
    Number,
    Boolean,
    String,
    parseInt,
    isNaN
  };

  vm.createContext(sandbox);
  vm.runInContext(multiAgentJs, sandbox);
  const app = sandbox.window.app;

  app.multiAgentConfig = {
    sre_agent_id: 'sre-1',
    agents: [],
    skills: [
      { id: 'skill-ceph', name: 'Ceph 诊断技能' },
      { id: 'skill-tcp', name: '网络丢包排查' }
    ]
  };
  app.multiAgentRuntimes = [
    {
      id: 'rt-1',
      name: 'Node-1-GPU',
      group: 'gpu-workers',
      groups: ['gpu-workers'],
      approved: true,
      agents: [
        { id: 'opencode', name: 'OpenCode CLI', available: true },
        { id: 'codex', name: 'Codex Tool', available: true }
      ]
    },
    {
      id: 'rt-2',
      name: 'Node-2-GPU',
      group: 'gpu-workers',
      groups: ['gpu-workers'],
      approved: true,
      agents: [
        { id: 'opencode', name: 'OpenCode CLI', available: true }
      ]
    }
  ];
  app._aiConfigData = {
    active_model_id: 'prof-deepseek-r1',
    models: [
      {
        id: 'prof-deepseek-r1',
        name: 'DeepSeek-R1-671B',
        model: 'deepseek-reasoner',
        provider: 'openai',
        group: 'reasoning-pool',
        context_window: 65536,
        temperature: 0.2,
        enabled: true
      },
      {
        id: 'prof-qwen',
        name: 'Qwen-2.5-72B',
        model: 'qwen2.5:72b',
        provider: 'ollama',
        group: 'fast-pool',
        context_window: 32768,
        temperature: 0.35,
        enabled: true
      }
    ]
  };
  app.openModal = () => {};
  app.closeModal = () => {};
  app.generateMultiAgentExpertID = () => 'agent-test-uuid';
  app.captureMultiAgentPolicy = () => {};
  app.resetMultiAgentDesignProcess = () => {};
  app.renderMultiAgentConfig = () => {};
  app.publishMultiAgentConfig = async () => {};



  // --------------------------------------------------------
  // 测试用例 1: 执行载体模式切换（内置 vs 远程）
  // --------------------------------------------------------
  console.log('[Test 1] 验证执行载体模式切换与卡片联动...');
  mockApp.selectMultiAgentExecutorMode('remote');
  assert.equal(elements['ma-agent-executor'].value, 'remote');
  assert.equal(elements['ma-agent-mode-remote'].checked, true);
  assert.equal(elements['ma-agent-mode-builtin'].checked, false);
  assert.equal(elements['ma-agent-mode-card-remote'].classList.contains('active'), true);
  assert.equal(elements['ma-agent-mode-card-builtin'].classList.contains('active'), false);
  assert.equal(elements['ma-agent-remote-fields'].hidden, false);
  assert.equal(elements['ma-agent-builtin-fields'].hidden, true);

  // 切换回内置模式
  mockApp.selectMultiAgentExecutorMode('builtin');
  assert.equal(elements['ma-agent-executor'].value, 'builtin');
  assert.equal(elements['ma-agent-mode-builtin'].checked, true);
  assert.equal(elements['ma-agent-mode-remote'].checked, false);
  assert.equal(elements['ma-agent-mode-card-builtin'].classList.contains('active'), true);
  assert.equal(elements['ma-agent-mode-card-remote'].classList.contains('active'), false);
  assert.equal(elements['ma-agent-remote-fields'].hidden, true);
  assert.equal(elements['ma-agent-builtin-fields'].hidden, false);
  console.log('✔ 测试用例 1 通过！');

  // --------------------------------------------------------
  // 测试用例 2: 内置模式三档大脑配置（全局默认、单模型、模型池）
  // --------------------------------------------------------
  console.log('[Test 2] 验证内置模式三档模型配置与数据保存...');
  mockApp.renderMultiAgentModelChoices();

  // (A) 全局默认模式
  elements['ma-builtin-model-mode-global'].checked = true;
  elements['ma-builtin-model-mode-specific'].checked = false;
  elements['ma-builtin-model-mode-group'].checked = false;
  mockApp.onMultiAgentBuiltinModelModeChange();
  assert.equal(elements['ma-builtin-model-global-panel'].hidden, false);
  assert.equal(elements['ma-builtin-model-specific-panel'].hidden, true);
  assert.equal(elements['ma-builtin-model-group-panel'].hidden, true);
  assert.ok(elements['ma-agent-global-model-name'].textContent.includes('DeepSeek-R1-671B'));

  elements['ma-agent-id'].value = 'agent-global';
  elements['ma-agent-name'].value = '全局模型专家';
  elements['ma-agent-instructions'].value = '分析日志';
  await mockApp.saveMultiAgentExpert();
  const savedGlobal = mockApp.multiAgentConfig.agents.find(a => a.id === 'agent-global');
  assert.ok(savedGlobal, 'agent-global must be saved');
  assert.equal(savedGlobal.executor, 'builtin');
  assert.deepEqual(savedGlobal.model_ids, []);
  assert.equal(savedGlobal.model_group, '');

  // (B) 定向指定模型模式
  elements['ma-builtin-model-mode-global'].checked = false;
  elements['ma-builtin-model-mode-specific'].checked = true;
  elements['ma-builtin-model-mode-group'].checked = false;
  mockApp.onMultiAgentBuiltinModelModeChange();
  assert.equal(elements['ma-builtin-model-global-panel'].hidden, true);
  assert.equal(elements['ma-builtin-model-specific-panel'].hidden, false);
  assert.equal(elements['ma-builtin-model-group-panel'].hidden, true);

  elements['ma-agent-specific-model'].value = 'prof-qwen';
  mockApp.onMultiAgentSpecificModelChange();
  assert.ok(elements['ma-agent-specific-model-hint'].textContent.includes('已选专属模型'));

  elements['ma-agent-id'].value = 'agent-specific';
  elements['ma-agent-name'].value = 'Qwen专属专家';
  elements['ma-agent-instructions'].value = '分析日志';
  await mockApp.saveMultiAgentExpert();
  const savedSpec = mockApp.multiAgentConfig.agents.find(a => a.id === 'agent-specific');
  assert.ok(savedSpec, 'agent-specific must be saved');
  assert.equal(savedSpec.executor, 'builtin');
  assert.deepEqual(savedSpec.model_ids, ['prof-qwen']);
  assert.equal(savedSpec.model_group, '');

  // (C) 绑定模型容灾/并发池
  elements['ma-builtin-model-mode-global'].checked = false;
  elements['ma-builtin-model-mode-specific'].checked = false;
  elements['ma-builtin-model-mode-group'].checked = true;
  mockApp.onMultiAgentBuiltinModelModeChange();
  assert.equal(elements['ma-builtin-model-global-panel'].hidden, true);
  assert.equal(elements['ma-builtin-model-specific-panel'].hidden, true);
  assert.equal(elements['ma-builtin-model-group-panel'].hidden, false);

  elements['ma-agent-model-group'].value = 'reasoning-pool';
  mockApp.onMultiAgentModelGroupChange();
  assert.ok(elements['ma-agent-model-group-preview'].children.length > 0);
  assert.ok(elements['ma-agent-model-group-preview'].children[0].textContent.includes('组内就绪端点'));

  elements['ma-agent-id'].value = 'agent-group';
  elements['ma-agent-name'].value = '容灾池专家';
  elements['ma-agent-instructions'].value = '分析日志';
  await mockApp.saveMultiAgentExpert();
  const savedGroup = mockApp.multiAgentConfig.agents.find(a => a.id === 'agent-group');
  assert.ok(savedGroup, 'agent-group must be saved');
  assert.equal(savedGroup.executor, 'builtin');
  assert.deepEqual(savedGroup.model_ids, []);
  assert.equal(savedGroup.model_group, 'reasoning-pool');
  console.log('✔ 测试用例 2 通过！');

  // --------------------------------------------------------
  // 测试用例 3: 远程客户端模式与执行器调度
  // --------------------------------------------------------
  console.log('[Test 3] 验证远程客户端模式、分组调度与能力透视...');
  mockApp.selectMultiAgentExecutorMode('remote');
  elements['ma-remote-mode-group'].checked = true;
  elements['ma-remote-mode-individual'].checked = false;
  mockApp.onMultiAgentRemoteTargetModeChange(false);
  elements['ma-agent-runtime-group'].value = 'gpu-workers';
  mockApp.onMultiAgentRuntimeGroupChange();

  // 执行器选择
  elements['ma-agent-local-executor'].value = 'opencode';
  mockApp.onMultiAgentExecutorChoiceChange();

  elements['ma-agent-id'].value = 'agent-remote';
  elements['ma-agent-name'].value = '远程GPU专家';
  elements['ma-agent-instructions'].value = '执行远端命令';
  await mockApp.saveMultiAgentExpert();
  const savedRemote = mockApp.multiAgentConfig.agents.find(a => a.id === 'agent-remote');
  assert.ok(savedRemote, 'agent-remote must be saved');
  assert.equal(savedRemote.executor, 'remote');
  assert.equal(savedRemote.runtime_group, 'gpu-workers');
  assert.equal(savedRemote.executor_id, 'opencode');
  assert.deepEqual(savedRemote.runtime_ids, []);
  assert.equal(savedRemote.model_group, '');
  assert.deepEqual(savedRemote.model_ids, []);
  console.log('✔ 测试用例 3 通过！');

  // --------------------------------------------------------
  // 测试用例 4: 实时拓扑透视反馈渲染
  // --------------------------------------------------------
  console.log('[Test 4] 验证实时调度拓扑全景透视卡片渲染...');
  mockApp.updateMultiAgentTopologyPreview();
  assert.ok(elements['ma-agent-topology-flow'].children.length >= 3, 'Topology flow should render pills and arrows');
  assert.equal(elements['ma-agent-topology-status'].textContent, '🟢 拓扑就绪');
  console.log('✔ 测试用例 4 通过！');

  // --------------------------------------------------------
  // 测试用例 5: 既有 Agent 数据回填编辑向后兼容性
  // --------------------------------------------------------
  console.log('[Test 5] 验证已有 Agent 编辑回填与模式识别...');
  // (A) 回填带 model_ids 的专家
  mockApp.editMultiAgentExpert('agent-specific');
  assert.equal(elements['ma-agent-executor'].value, 'builtin');
  assert.equal(elements['ma-builtin-model-mode-specific'].checked, true);
  assert.equal(elements['ma-agent-specific-model'].value, 'prof-qwen');

  // (B) 回填带 model_group 的专家
  mockApp.editMultiAgentExpert('agent-group');
  assert.equal(elements['ma-agent-executor'].value, 'builtin');
  assert.equal(elements['ma-builtin-model-mode-group'].checked, true);
  assert.equal(elements['ma-agent-model-group'].value, 'reasoning-pool');

  // (C) 回填全局默认专家
  mockApp.editMultiAgentExpert('agent-global');
  assert.equal(elements['ma-agent-executor'].value, 'builtin');
  assert.equal(elements['ma-builtin-model-mode-global'].checked, true);

  // (D) 回填远程客户端专家
  mockApp.editMultiAgentExpert('agent-remote');
  assert.equal(elements['ma-agent-executor'].value, 'remote');
  assert.equal(elements['ma-agent-mode-remote'].checked, true);
  assert.equal(elements['ma-agent-runtime-group'].value, 'gpu-workers');
  assert.equal(elements['ma-agent-local-executor'].value, 'opencode');
  console.log('✔ 测试用例 5 通过！');

  console.log('🎉 全部 Agent 心智模型重构与前端交互测试用例顺利通过！');
}

run().catch(err => {
  console.error('测试失败:', err);
  process.exit(1);
});
