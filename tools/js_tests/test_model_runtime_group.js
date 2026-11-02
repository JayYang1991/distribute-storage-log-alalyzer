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
    Set: Set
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
    'ma-sre-agent', 'ma-general-agent', 'ma-queue-timeout'
  ].forEach(id => {
    maElements[id] = makeMockElement(id);
  });

  // 针对 select options 的 mock
  maElements['ma-agent-skills'].selectedOptions = [];
  maElements['ma-agent-runtimes'].selectedOptions = [];

  const maSandbox = {
    window: { app: {} },
    document: {
      getElementById: (id) => maElements[id] || null,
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
    Set: Set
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

  console.log('✔ tools/js_tests/test_model_runtime_group.js: 所有模型与客户端分组负载均衡看护断言全部通过！');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
