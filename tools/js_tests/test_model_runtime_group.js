require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构看护
  // ========================================================
  // (1) 模型表单分组与并发权重输入框
  assert.ok(html.includes('id="ai-cfg-profile-group"'), 'ai-cfg-profile-group must exist');
  assert.ok(html.includes('id="ai-cfg-profile-weight"'), 'ai-cfg-profile-weight must exist');
  assert.ok(html.includes('id="ai-cfg-profile-maxconcurrency"'), 'ai-cfg-profile-maxconcurrency must exist');
  assert.ok(html.includes('id="ai-cfg-profile-enabled"'), 'ai-cfg-profile-enabled must exist');
  assert.ok(html.includes('id="ai-cfg-runtime-group"'), 'ai-cfg-runtime-group must exist');

  // (2) Agent 模态框模型组与客户端组配置
  assert.ok(html.includes('id="ma-agent-builtin-fields"'), 'ma-agent-builtin-fields container must exist');
  assert.ok(html.includes('id="ma-agent-model-group"'), 'ma-agent-model-group input must exist');
  assert.ok(html.includes('id="ma-agent-runtime-group"'), 'ma-agent-runtime-group input must exist');
  assert.ok(html.includes('id="ma-agent-max-concurrent"'), 'ma-agent-max-concurrent input must exist');
  assert.ok(html.includes('id="ma-remote-mode-group"'), 'ma-remote-mode-group radio must exist');
  assert.ok(html.includes('id="ma-remote-mode-individual"'), 'ma-remote-mode-individual radio must exist');
  assert.ok(html.includes('id="ma-remote-group-panel"'), 'ma-remote-group-panel container must exist');
  assert.ok(html.includes('id="ma-remote-individual-panel"'), 'ma-remote-individual-panel container must exist');

  // ========================================================
  // 2. JS 行为测试：AI 模块对分组与权重并发的读写与回填
  // ========================================================
  const aiJsPath = path.join(__dirname, '../../internal/web/static/js/modules/ai.js');
  const aiJs = fs.readFileSync(aiJsPath, 'utf8');

  const elements = {};
  function makeMockElement(id, initial = {}) {
    return {
      id,
      value: initial.value !== undefined ? initial.value : '',
      textContent: initial.textContent !== undefined ? initial.textContent : '',
      checked: initial.checked !== undefined ? initial.checked : false,
      style: {},
      setAttribute: () => {},
      removeAttribute: () => {},
      focus: () => {},
      querySelectorAll: () => [],
      replaceChildren: () => {},
      append: () => {},
      ...initial
    };
  }

  [
    'ai-cfg-profile-name', 'ai-cfg-profile-group', 'ai-cfg-profile-weight',
    'ai-cfg-profile-maxconcurrency', 'ai-cfg-profile-enabled', 'ai-cfg-runtime-group',
    'ai-cfg-provider', 'ai-cfg-baseurl', 'ai-cfg-model', 'ai-cfg-apikey',
    'ai-cfg-timeout', 'ai-cfg-maxtokens', 'ai-cfg-contextwindow',
    'ai-cfg-contextfallback', 'ai-cfg-platform-json', 'ai-cfg-input-price',
    'ai-cfg-output-price', 'ai-cfg-temperature-num', 'ai-cfg-api-proxy',
    'ai-cfg-api-proxy-group', 'ai-cfg-execution-group', 'ai-cfg-model-group',
    'ai-cfg-baseurl-group', 'ai-cfg-apikey-group',
    'ai-cfg-test-result', 'ai-cfg-temp-badge', 'ai-cfg-temperature',
    'ai-cfg-enabled', 'ai-cfg-auto-critical', 'ai-cfg-show-archive-copilot',
    'ai-cfg-runtime', 'ai-cfg-executor', 'ai-model-form-title', 'ai-model-form-editing-badge',
    'ai-model-profiles-list', 'ai-cfg-profile-group-list', 'ai-cfg-runtime-group-list',
    'single-ai-model-badge', 'wf-ai-model-badge', 'single-ai-model-select'
  ].forEach(id => {
    elements[id] = makeMockElement(id);
  });

  const domDocument = {
    getElementById: (id) => elements[id] || null,
    querySelectorAll: () => [],
    createElement: (tag) => ({
      tagName: tag,
      style: {},
      classList: { add: () => {}, remove: () => {} },
      appendChild: () => {},
      replaceChildren: () => {},
      innerHTML: ''
    })
  };

  const sandbox = {
    window: { app: {} },
    document: domDocument,
    console: console,
    Number: Number,
    parseInt: parseInt,
    parseFloat: parseFloat,
    Array: Array,
    Object: Object,
    String: String,
    Date: Date,
    Math: Math,
    Set: Set,
    setTimeout: (fn) => { if (typeof fn === 'function') fn(); },
    clearTimeout: () => {}
  };

  vm.createContext(sandbox);
  vm.runInContext(aiJs, sandbox);
  const app = sandbox.window.app;
  app.loadAIExecutionRuntimes = () => {};

  // 模拟初始化数据
  app._aiConfigData = {
    active_model_id: 'm-primary',
    models: [
      {
        id: 'm-primary',
        name: 'DeepSeek Primary',
        group: 'deepseek-cluster',
        weight: 3,
        max_concurrency: 5,
        enabled: true,
        runtime_group: '',
        provider: 'openai',
        base_url: 'https://api.deepseek.com/v1',
        model: 'deepseek-chat'
      },
      {
        id: 'm-secondary',
        name: 'DeepSeek Backup',
        group: 'deepseek-cluster',
        weight: 1,
        max_concurrency: 2,
        enabled: false,
        runtime_group: 'gpu-group-1',
        provider: 'execution_client',
        executor_id: 'codex',
        model: 'codex'
      }
    ]
  };

  // 测试 1: editAIModelProfile 能正确回填组、权重和并发
  app.editAIModelProfile('m-primary');
  assert.equal(elements['ai-cfg-profile-group'].value, 'deepseek-cluster');
  assert.equal(elements['ai-cfg-profile-weight'].value, 3);
  assert.equal(elements['ai-cfg-profile-maxconcurrency'].value, 5);
  assert.equal(elements['ai-cfg-profile-enabled'].checked, true);

  app.editAIModelProfile('m-secondary');
  assert.equal(elements['ai-cfg-profile-group'].value, 'deepseek-cluster');
  assert.equal(elements['ai-cfg-profile-weight'].value, 1);
  assert.equal(elements['ai-cfg-profile-maxconcurrency'].value, 2);
  assert.equal(elements['ai-cfg-profile-enabled'].checked, false);
  assert.equal(elements['ai-cfg-runtime-group'].value, 'gpu-group-1');

  // 测试 2: addNewAIModelProfile 恢复默认值
  app.addNewAIModelProfile();
  assert.equal(elements['ai-cfg-profile-group'].value, '');
  assert.equal(elements['ai-cfg-profile-weight'].value, 1);
  assert.equal(elements['ai-cfg-profile-maxconcurrency'].value, 0);
  assert.equal(elements['ai-cfg-profile-enabled'].checked, true);

  // ========================================================
  // 3. JS 行为测试：Multi-Agent 模块对 Runtime Group 的保存和校验看护
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  const maElements = {};
  [
    'ma-agent-id', 'ma-agent-name', 'ma-agent-instructions', 'ma-agent-knowledge',
    'ma-agent-executor', 'ma-agent-local-executor', 'ma-agent-custom-executor-input',
    'ma-agent-model-group', 'ma-agent-runtime-group', 'ma-agent-max-concurrent',
    'ma-agent-skills', 'ma-agent-runtimes', 'ma-agent-editor-message',
    'ma-agent-editor', 'ma-agent-editor-title', 'ma-save-agent', 'ma-agent-id-regen',
    'ma-agent-remote-fields', 'ma-agent-builtin-fields', 'ma-agent-skills-checkboxes',
    'ma-agent-runtimes-checkboxes', 'ma-agent-count', 'ma-agent-empty',
    'ma-agent-table', 'ma-agent-list',
    'ma-sre-agent', 'ma-general-agent', 'ma-queue-timeout',
    'ma-remote-mode-group', 'ma-remote-mode-individual',
    'ma-remote-group-panel', 'ma-remote-individual-panel',
    'modal-agent-editor',
    'ma-agent-design-process', 'ma-agent-design-process-steps', 'ma-agent-design-process-summary',
    'ma-agent-design-description', 'ma-agent-design-status', 'ma-agent-design-preview',
    'ma-agent-design-apply', 'ma-agent-design-generate'
  ].forEach(id => {
    maElements[id] = makeMockElement(id);
  });
  maElements['ma-remote-mode-group'].checked = true;
  maElements['ma-remote-mode-group'].value = 'group';
  maElements['ma-remote-mode-individual'].checked = false;
  maElements['ma-remote-mode-individual'].value = 'individual';

  // 针对 select options 的 mock
  maElements['ma-agent-skills'].selectedOptions = [];
  maElements['ma-agent-runtimes'].selectedOptions = [];

  const maSandbox = {
    window: { app: {} },
    document: {
      getElementById: (id) => maElements[id] || null,
      querySelector: (selector) => {
        if (selector === "input[name='ma-remote-target-mode']:checked") {
          if (maElements['ma-remote-mode-group'].checked) return maElements['ma-remote-mode-group'];
          if (maElements['ma-remote-mode-individual'].checked) return maElements['ma-remote-mode-individual'];
          return null;
        }
        return null;
      },
      querySelectorAll: () => [],
      createElement: (tag) => ({
        tagName: tag,
        style: {},
        classList: { add: () => {}, remove: () => {} },
        append: () => {},
        replaceChildren: () => {}
      })
    },
    console: console,
    Number: Number,
    parseInt: parseInt,
    parseFloat: parseFloat,
    Array: Array,
    Object: Object,
    String: String,
    Date: Date,
    Math: Math,
    Set: Set,
    setTimeout: (fn) => { if (typeof fn === 'function') fn(); },
    clearTimeout: () => {}
  };

  vm.createContext(maSandbox);
  vm.runInContext(multiAgentJs, maSandbox);
  const maApp = maSandbox.window.app;

  maApp.multiAgentConfig = {
    agents: [],
    bindings: [],
    skills: []
  };
  maApp.multiAgentRuntimes = [];
  maApp.openModal = () => {};
  maApp.publishMultiAgentConfig = async () => {};
  maApp.closeMultiAgentExpertEditor = () => {};
  maApp.renderMultiAgentConfig = () => {};

  // 测试 3: remote Agent 只配置了 RuntimeGroup（未选特定 runtime_ids），校验必须通过！
  maElements['ma-agent-id'].value = 'agent-distributed-gpu';
  maElements['ma-agent-name'].value = '分布式 GPU 专家';
  maElements['ma-agent-instructions'].value = '负责处理高并发深度排查任务';
  maElements['ma-agent-executor'].value = 'remote';
  maElements['ma-agent-runtime-group'].value = 'gpu-workers-cluster';
  maElements['ma-agent-max-concurrent'].value = '4';
  maElements['ma-agent-runtimes'].selectedOptions = []; // 未选特定客户端

  await maApp.saveMultiAgentExpert();

  assert.equal(maElements['ma-agent-editor-message'].textContent, '', '当配置了 runtime_group 时不应报错未选执行环境');
  const savedAgent = maApp.multiAgentConfig.agents.find(a => a.id === 'agent-distributed-gpu');
  assert.ok(savedAgent, 'Agent 应该被成功保存到配置中');
  assert.equal(savedAgent.runtime_group, 'gpu-workers-cluster', 'runtime_group 应该被持久化');
  assert.equal(savedAgent.max_concurrent_runs, 4, 'max_concurrent_runs 应该为 4');

  // 测试 4: builtin Agent 配置了 Model Group
  maElements['ma-agent-id'].value = 'agent-sre-cluster';
  maElements['ma-agent-name'].value = 'SRE 集群分析师';
  maElements['ma-agent-instructions'].value = '负责 SRE 全局分析';
  maElements['ma-agent-executor'].value = 'builtin';
  maElements['ma-agent-model-group'].value = 'deepseek-cluster';

  await maApp.saveMultiAgentExpert();

  const savedBuiltin = maApp.multiAgentConfig.agents.find(a => a.id === 'agent-sre-cluster');
  assert.ok(savedBuiltin, 'Builtin Agent 应该被成功保存');
  assert.equal(savedBuiltin.model_group, 'deepseek-cluster', 'model_group 应该被保存');
  assert.equal(savedBuiltin.runtime_group, '', 'Builtin Agent 的 runtime_group 必须强制被清空');
  assert.equal(savedBuiltin.runtime_ids.length, 0, 'Builtin Agent 的 runtime_ids 必须强制被清空');

  // 测试 5: 严格互斥保存验证 (从 remote 转 builtin 或反之)
  // 当以 remote 保存时，即使 model_group 输入框有旧值，saved 对象中 model_group 也必须被彻底抹除
  maElements['ma-agent-id'].value = 'agent-exclusive-test';
  maElements['ma-agent-name'].value = '互斥测试专家';
  maElements['ma-agent-instructions'].value = '测试互斥性';
  maElements['ma-agent-executor'].value = 'remote';
  maElements['ma-agent-runtime-group'].value = 'storage-cluster-1';
  maElements['ma-agent-model-group'].value = 'lingering-model-group';
  await maApp.saveMultiAgentExpert();
  const savedExclusiveRemote = maApp.multiAgentConfig.agents.find(a => a.id === 'agent-exclusive-test');
  assert.equal(savedExclusiveRemote.model_group, '', 'remote 模式保存时必须清除 model_group');
  assert.equal(savedExclusiveRemote.runtime_group, 'storage-cluster-1');

  // 测试 6: toggleMultiAgentExecutor(true) 切换清空旧值防呆验证
  maElements['ma-agent-executor'].value = 'builtin';
  maElements['ma-agent-runtime-group'].value = 'lingering-runtime-group';
  maApp.toggleMultiAgentExecutor(true);
  assert.equal(maElements['ma-agent-runtime-group'].value, '', '切换至 builtin 时应自动清空 runtime-group 输入框');

  maElements['ma-agent-executor'].value = 'remote';
  maElements['ma-agent-model-group'].value = 'lingering-model-group';
  maApp.toggleMultiAgentExecutor(true);
  assert.equal(maElements['ma-agent-model-group'].value, '', '切换至 remote 时应自动清空 model-group 输入框');

  // 测试 7: 远程客户端调度目标（二选一）模式切换与互斥清空
  maElements['ma-remote-mode-group'].checked = false;
  maElements['ma-remote-mode-individual'].checked = true;
  maElements['ma-agent-runtime-group'].value = 'temporary-group';
  maApp.onMultiAgentRemoteTargetModeChange(true);
  assert.equal(maElements['ma-remote-group-panel'].hidden, true, '切换至 individual 时应隐藏 group panel');
  assert.equal(maElements['ma-remote-individual-panel'].hidden, false, '切换至 individual 时应展示 individual panel');
  assert.equal(maElements['ma-agent-runtime-group'].value, '', '切换至 individual 时应清空 runtime-group 输入');

  // 测试 8: individual 模式下未选任何 runtime 时校验报错
  maElements['ma-agent-id'].value = 'agent-individual-fail';
  maElements['ma-agent-name'].value = '单机节点专家测试';
  maElements['ma-agent-instructions'].value = '测试单机未选报错';
  maElements['ma-agent-executor'].value = 'remote';
  maElements['ma-agent-runtimes'].selectedOptions = [];
  await maApp.saveMultiAgentExpert();
  assert.ok(maElements['ma-agent-editor-message'].textContent.includes('至少一个'), '未勾选节点时应明确提示报错');

  // 测试 9: individual 模式下勾选节点成功保存，runtime_group 必须保持为空
  maElements['ma-agent-id'].value = 'agent-individual-pass';
  maElements['ma-agent-instructions'].value = '测试单机成功保存';
  maElements['ma-agent-runtimes'].selectedOptions = [{ value: 'rt-standalone-01' }];
  await maApp.saveMultiAgentExpert();
  assert.equal(maElements['ma-agent-editor-message'].textContent, '');
  const savedIndividual = maApp.multiAgentConfig.agents.find(a => a.id === 'agent-individual-pass');
  assert.ok(savedIndividual, '单机节点 Agent 应该被保存');
  assert.deepEqual(savedIndividual.runtime_ids, ['rt-standalone-01'], 'runtime_ids 应该正确持久化');
  assert.equal(savedIndividual.runtime_group, '', 'individual 模式下 runtime_group 必须强制为空');

  // 测试 10: editMultiAgentExpert 回显自适应识别模式
  // (1) 编辑带 runtime_group 的 Agent -> 激活 group 单选框
  maApp.editMultiAgentExpert('agent-distributed-gpu');
  assert.equal(maElements['ma-remote-mode-group'].checked, true, '带 runtime_group 的 Agent 应自动激活 group 模式');
  assert.equal(maElements['ma-remote-mode-individual'].checked, false);

  // (2) 编辑仅带 runtime_ids 的 Agent -> 激活 individual 单选框
  maApp.editMultiAgentExpert('agent-individual-pass');
  assert.equal(maElements['ma-remote-mode-individual'].checked, true, '仅带 runtime_ids 的 Agent 应自动激活 individual 模式');
  assert.equal(maElements['ma-remote-mode-group'].checked, false);

  console.log('✔ tools/js_tests/test_model_runtime_group.js: 所有模型与客户端分组负载均衡看护断言全部通过！');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
