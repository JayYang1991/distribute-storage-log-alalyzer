require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createMockElement(id = '') {
  return {
    id,
    value: '',
    checked: false,
    type: 'text',
    textContent: '',
    innerHTML: '',
    className: '',
    disabled: false,
    dataset: {},
    style: {},
    classList: {
      add() {},
      remove() {},
      toggle() {},
      contains() { return false; }
    }
  };
}

function setup() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  const requiredIDs = [
    'mc-chat-gateway-card',
    'mc-chat-gw-status-badge',
    'mc-chat-gw-source-badge',
    'mc-chat-gw-endpoint-url',
    'mc-chat-gw-readonly-tip',
    'mc-chat-gw-env-banner',
    'mc-chat-gw-form-wrap',
    'mc-chat-gw-enabled',
    'btn-chat-gw-save',
    'mc-chat-gw-secret',
    'mc-chat-gw-secret-masked',
    'btn-chat-gw-toggle-secret',
    'mc-chat-gw-public-url',
    'mc-chat-gw-effective-url-tip',
    'mc-chat-gw-max-active',
    'mc-chat-gw-draft-ttl',
    'mc-chat-gw-confirm-squad',
    'mc-chat-gw-group-context',
    'mc-chat-gw-context-window',
    'mc-chat-gw-max-upload-mb',
    'mc-chat-gw-precheck-alerts',
    'mc-chat-gw-allowed-groups',
    'mc-chat-gw-routing-mode',
    'mc-chat-gw-llm-section',
    'mc-chat-gw-ai-disabled-tip',
    'mc-chat-gw-model-id',
    'mc-chat-gw-model-group',
    'mc-chat-gw-max-steps',
    'mc-chat-gw-tool-protocol',
    'mc-chat-gw-executor-section',
    'mc-chat-gw-agent-shared-section',
    'mc-chat-gw-executor-runtime-id',
    'mc-chat-gw-executor-runtime-group',
    'mc-chat-gw-executor-id',
    'mc-chat-gw-executor-timeout',
    'mc-chat-gw-executor-fallback',
    'mc-chat-gw-allowed-mcp-tools',
    'mc-chat-gw-custom-prompt',
    'mc-chat-gw-core-prompt-preview',
    'mc-chat-gw-sim-text',
    'btn-chat-gw-simulate',
    'mc-chat-gw-sim-result',
    'mc-chat-gw-save-msg',
    'mc-chat-gw-snippet-bridge',
    'mc-chat-gw-snippet-curl'
  ];
  for (const id of requiredIDs) {
    assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
  }

  const elements = new Map();
  for (const id of requiredIDs) {
    const el = createMockElement(id);
    if (id === 'mc-chat-gw-secret') el.type = 'password';
    elements.set(id, el);
  }

  const calls = [];
  let nextResponse = { ok: true, status: 200, json: async () => ({}) };
  const app = {
    token: 'tok-admin',
    currentUser: { username: 'admin', role: 'admin' },
    notifications: [],
    showNotification(msg, type) {
      this.notifications.push({ msg, type });
    }
  };

  const sandbox = {
    window: {
      app,
      location: { origin: 'https://logs.example.com' }
    },
    document: {
      getElementById: (id) => elements.get(id) || null,
      querySelectorAll: () => [],
      createElement: (tag) => createMockElement(tag)
    },
    navigator: {
      clipboard: { writeText: async () => {} }
    },
    crypto: require('node:crypto').webcrypto,
    fetch: async (url, opts = {}) => {
      calls.push({ url, opts });
      return nextResponse;
    },
    console
  };
  const src = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multica_hub.js'), 'utf8');
  vm.runInNewContext(src, sandbox, { filename: 'multica_hub.js' });

  return {
    app,
    elements,
    calls,
    setNextResponse: (res) => { nextResponse = res; }
  };
}

async function main() {
  const { app, elements, calls, setNextResponse } = setup();

  // 1. Non-admin sees readonly notice and form is hidden.
  app.currentUser = { username: 'alice', role: 'user' };
  await app.loadChatGatewayConfig();
  assert.equal(elements.get('mc-chat-gw-readonly-tip').style.display, 'block');
  assert.equal(elements.get('mc-chat-gw-form-wrap').style.display, 'none');
  assert.equal(calls.length, 0, 'non-admin should not call GET /api/chat/config');

  // 2. Admin loads config with env override banner, masked secret, and executor_mcp settings.
  app.currentUser = { username: 'admin', role: 'admin' };
  setNextResponse({
    ok: true,
    status: 200,
    json: async () => ({
      enabled: true,
      active: true,
      secret_configured: true,
      secret_masked: '••••••••1234',
      secret_source: 'env',
      public_web_url: 'https://logs.example.com',
      effective_public_web_url: 'https://logs.example.com',
      max_active_tasks_per_user: 3,
      require_confirm_for_squad: true,
      draft_ttl_minutes: 20,
      group_context_enabled: false,
      context_window_minutes: 180,
      max_upload_size_mb: 1024,
      auto_push_precheck_alerts: false,
      allowed_groups: ['grp-1', 'grp-2'],
      routing_mode: 'executor_mcp',
      executor_runtime_id: 'rt-im-01',
      executor_runtime_group: 'im-router',
      executor_id: 'opencode',
      executor_timeout_sec: 90,
      executor_fallback_to_builtin: true,
      custom_system_prompt: '优先使用存储小队 sq-1',
      allowed_mcp_tools: ['im_get_context', 'im_list_files'],
      immutable_core_prompt_preview: '不可覆盖的安全内核红线',
      env_secret_override: true,
      env_public_web_url_override: false
    })
  });
  await app.loadChatGatewayConfig();
  assert.equal(elements.get('mc-chat-gw-form-wrap').style.display, 'flex');
  assert.equal(elements.get('mc-chat-gw-status-badge').textContent, '已启用并生效');
  assert.equal(elements.get('mc-chat-gw-env-banner').style.display, 'block');
  assert.ok(elements.get('mc-chat-gw-env-banner').textContent.includes('CHAT_GATEWAY_SECRET'));
  assert.ok(elements.get('mc-chat-gw-secret-masked').textContent.includes('••••••••1234'));
  assert.equal(elements.get('mc-chat-gw-secret').value, '', 'saved secret must not fill input');
  assert.equal(elements.get('mc-chat-gw-max-active').value, '3');
  assert.equal(elements.get('mc-chat-gw-draft-ttl').value, '20');
  assert.equal(elements.get('mc-chat-gw-confirm-squad').checked, true);
  assert.equal(elements.get('mc-chat-gw-group-context').checked, false);
  assert.equal(elements.get('mc-chat-gw-context-window').value, '180');
  assert.equal(elements.get('mc-chat-gw-max-upload-mb').value, '1024');
  assert.equal(elements.get('mc-chat-gw-precheck-alerts').checked, false);
  assert.equal(elements.get('mc-chat-gw-allowed-groups').value, 'grp-1, grp-2');
  assert.equal(elements.get('mc-chat-gw-routing-mode').value, 'executor_mcp');
  assert.equal(elements.get('mc-chat-gw-executor-section').style.display, 'block');
  assert.equal(elements.get('mc-chat-gw-executor-runtime-id').value, 'rt-im-01');
  assert.equal(elements.get('mc-chat-gw-executor-runtime-group').value, 'im-router');
  assert.equal(elements.get('mc-chat-gw-executor-id').value, 'opencode');
  assert.equal(elements.get('mc-chat-gw-executor-timeout').value, '90');
  assert.equal(elements.get('mc-chat-gw-executor-fallback').checked, true);
  assert.equal(elements.get('mc-chat-gw-custom-prompt').value, '优先使用存储小队 sq-1');
  assert.equal(elements.get('mc-chat-gw-allowed-mcp-tools').value, 'im_get_context, im_list_files');
  assert.equal(elements.get('mc-chat-gw-core-prompt-preview').textContent, '不可覆盖的安全内核红线');

  // 2b. Client-side validation rejects executor_mcp without runtime ID or group.
  const callsBeforeInvalid = calls.length;
  elements.get('mc-chat-gw-executor-runtime-id').value = '';
  elements.get('mc-chat-gw-executor-runtime-group').value = '';
  await app.saveChatGatewayConfig();
  assert.equal(calls.length, callsBeforeInvalid, 'must not PUT when executor_mcp lacks runtime ID/group');
  assert.ok(elements.get('mc-chat-gw-save-msg').textContent.includes('executor_mcp'));

  // 3. Save with blank secret omits `secret` and includes all executor_mcp fields.
  setNextResponse({
    ok: true,
    status: 200,
    json: async () => ({
      enabled: true,
      active: true,
      secret_configured: true,
      secret_masked: '••••••••1234',
      secret_source: 'database',
      public_web_url: 'https://logs2.example.com',
      effective_public_web_url: 'https://logs2.example.com',
      max_active_tasks_per_user: 4,
      require_confirm_for_squad: false,
      draft_ttl_minutes: 15,
      group_context_enabled: true,
      context_window_minutes: 90,
      max_upload_size_mb: 512,
      auto_push_precheck_alerts: true,
      allowed_groups: ['grp-ops'],
      routing_mode: 'executor_mcp',
      executor_runtime_id: 'rt-im-02',
      executor_runtime_group: 'im-grp',
      executor_id: 'claude',
      executor_timeout_sec: 120,
      executor_fallback_to_builtin: false,
      custom_system_prompt: '叠加业务提示词',
      allowed_mcp_tools: ['im_get_context', 'im_trigger_upload'],
      immutable_core_prompt_preview: '不可覆盖的安全内核红线',
      env_secret_override: false,
      env_public_web_url_override: false
    })
  });
  elements.get('mc-chat-gw-public-url').value = 'https://logs2.example.com';
  elements.get('mc-chat-gw-max-active').value = '4';
  elements.get('mc-chat-gw-confirm-squad').checked = false;
  elements.get('mc-chat-gw-group-context').checked = true;
  elements.get('mc-chat-gw-context-window').value = '90';
  elements.get('mc-chat-gw-max-upload-mb').value = '512';
  elements.get('mc-chat-gw-precheck-alerts').checked = true;
  elements.get('mc-chat-gw-allowed-groups').value = 'grp-ops, grp-sre';
  elements.get('mc-chat-gw-executor-runtime-id').value = 'rt-im-02';
  elements.get('mc-chat-gw-executor-runtime-group').value = 'im-grp';
  elements.get('mc-chat-gw-executor-id').value = 'claude';
  elements.get('mc-chat-gw-executor-timeout').value = '120';
  elements.get('mc-chat-gw-executor-fallback').checked = false;
  elements.get('mc-chat-gw-custom-prompt').value = '叠加业务提示词';
  elements.get('mc-chat-gw-allowed-mcp-tools').value = 'im_get_context, im_trigger_upload';
  await app.saveChatGatewayConfig();
  const putCall1 = calls[calls.length - 1];
  assert.equal(putCall1.url, '/api/chat/config');
  assert.equal(putCall1.opts.method, 'PUT');
  const putBody1 = JSON.parse(putCall1.opts.body);
  assert.equal('secret' in putBody1, false, 'blank secret input must omit secret field');
  assert.equal(putBody1.max_active_tasks_per_user, 4);
  assert.equal(putBody1.group_context_enabled, true);
  assert.equal(putBody1.context_window_minutes, 90);
  assert.equal(putBody1.max_upload_size_mb, 512);
  assert.equal(putBody1.auto_push_precheck_alerts, true);
  assert.deepEqual(putBody1.allowed_groups, ['grp-ops', 'grp-sre']);
  assert.equal(putBody1.routing_mode, 'executor_mcp');
  assert.equal(putBody1.executor_runtime_id, 'rt-im-02');
  assert.equal(putBody1.executor_runtime_group, 'im-grp');
  assert.equal(putBody1.executor_id, 'claude');
  assert.equal(putBody1.executor_timeout_sec, 120);
  assert.equal(putBody1.executor_fallback_to_builtin, false);
  assert.equal(putBody1.custom_system_prompt, '叠加业务提示词');
  assert.deepEqual(putBody1.allowed_mcp_tools, ['im_get_context', 'im_trigger_upload']);

  // 4. Switching routing_mode back to builtin hides all agent sections.
  elements.get('mc-chat-gw-routing-mode').value = 'builtin';
  app.onChatGatewayRoutingModeChange();
  assert.equal(elements.get('mc-chat-gw-llm-section').style.display, 'none');
  assert.equal(elements.get('mc-chat-gw-executor-section').style.display, 'none');
  assert.equal(elements.get('mc-chat-gw-agent-shared-section').style.display, 'none');

  // 4b. llm_gateway_mcp renders model/group dropdowns, shows AI disabled tip, saves without runtime_id, and simulates safely.
  app.renderChatGatewayConfig({
    enabled: true,
    active: true,
    secret_configured: true,
    routing_mode: 'llm_gateway_mcp',
    gateway_model_id: 'prof-fast-1',
    gateway_model_group: 'im-fast',
    gateway_max_steps: 10,
    gateway_tool_protocol: 'native_tools',
    gateway_ai_enabled: false,
    available_gateway_models: [
      { id: 'prof-fast-1', name: 'Fast <Qwen>', model: 'qwen-plus', group: 'im-fast', enabled: true },
      { id: 'prof-deep-1', name: 'Deep R1', model: 'deepseek-r1', group: 'reasoning', enabled: false }
    ],
    available_gateway_groups: ['im-fast', 'reasoning'],
    immutable_core_prompt_preview: '安全红线'
  });
  assert.equal(elements.get('mc-chat-gw-routing-mode').value, 'llm_gateway_mcp');
  assert.equal(elements.get('mc-chat-gw-llm-section').style.display, 'block');
  assert.equal(elements.get('mc-chat-gw-executor-section').style.display, 'none');
  assert.equal(elements.get('mc-chat-gw-agent-shared-section').style.display, 'block');
  assert.equal(elements.get('mc-chat-gw-ai-disabled-tip').style.display, 'block');
  assert.equal(elements.get('mc-chat-gw-model-id').value, 'prof-fast-1');
  assert.ok(elements.get('mc-chat-gw-model-id').innerHTML.includes('Fast &lt;Qwen&gt;'), 'model label must be HTML-escaped');
  assert.equal(elements.get('mc-chat-gw-model-group').value, 'im-fast');
  assert.equal(elements.get('mc-chat-gw-max-steps').value, '10');
  assert.equal(elements.get('mc-chat-gw-tool-protocol').value, 'native_tools');

  elements.get('mc-chat-gw-executor-runtime-id').value = '';
  elements.get('mc-chat-gw-executor-runtime-group').value = '';
  await app.saveChatGatewayConfig();
  const putLLM = JSON.parse(calls[calls.length - 1].opts.body);
  assert.equal(putLLM.routing_mode, 'llm_gateway_mcp');
  assert.equal(putLLM.gateway_model_id, 'prof-fast-1');
  assert.equal(putLLM.gateway_model_group, 'im-fast');
  assert.equal(putLLM.gateway_max_steps, 10);
  assert.equal(putLLM.gateway_tool_protocol, 'native_tools');

  elements.get('mc-chat-gw-sim-text').value = '@bot 帮我查告警';
  setNextResponse({
    ok: true,
    status: 200,
    json: async () => ({
      ok: true,
      stage: 'l1_llm_gateway_mcp',
      effective_routing_mode: 'llm_gateway_mcp',
      l0_matched: false,
      gateway_ready: true,
      executor_status_detail: '内置大模型网关就绪（兼容 HA）',
      gateway_models: [{ id: 'prof-fast-1', name: 'Fast <Qwen>', model: 'qwen-plus', group: 'im-fast' }],
      allowed_mcp_tools: ['list_archives', 'list_alarms'],
      compiled_system_prompt: 'llm_gateway_mcp',
      compiled_user_prompt: 'ctx',
      simulated_reply: '将由进程内 ReAct Agent 处理'
    })
  });
  await app.simulateChatGatewayRoute();
  const simLLMHTML = elements.get('mc-chat-gw-sim-result').innerHTML;
  assert.ok(simLLMHTML.includes('l1_llm_gateway_mcp'));
  assert.ok(simLLMHTML.includes('大模型网关就绪'));
  assert.ok(simLLMHTML.includes('Fast &lt;Qwen&gt;'), 'gateway_models must be HTML-escaped');

  // 5. Dry-run simulator POSTs unsaved overrides and renders escaped HTML safely.
  elements.get('mc-chat-gw-routing-mode').value = 'executor_mcp';
  elements.get('mc-chat-gw-executor-runtime-id').value = 'rt-im-02';
  elements.get('mc-chat-gw-sim-text').value = '@bot 帮我排查刚才的 <script>alert(1)</script> 慢盘问题';
  setNextResponse({
    ok: true,
    status: 200,
    json: async () => ({
      ok: true,
      stage: 'l1_executor_mcp',
      effective_routing_mode: 'executor_mcp',
      l0_matched: false,
      executor_ready: true,
      executor_status_detail: '在线且支持模型代理',
      allowed_mcp_tools: ['im_get_context', 'im_list_files'],
      compiled_system_prompt: '核心<b>安全</b>红线',
      compiled_user_prompt: '<untrusted_im_content>test</untrusted_im_content>',
      simulated_reply: '将交由绑定执行器处理'
    })
  });
  await app.simulateChatGatewayRoute();
  const simCall = calls[calls.length - 1];
  assert.equal(simCall.url, '/api/chat/simulate');
  assert.equal(simCall.opts.method, 'POST');
  const simBody = JSON.parse(simCall.opts.body);
  assert.equal(simBody.routing_mode, 'executor_mcp');
  assert.equal(simBody.executor_runtime_id, 'rt-im-02');
  const simHTML = elements.get('mc-chat-gw-sim-result').innerHTML;
  assert.ok(simHTML.includes('l1_executor_mcp'));
  assert.ok(simHTML.includes('执行器在线'));
  assert.ok(simHTML.includes('im_get_context, im_list_files'));
  assert.ok(simHTML.includes('&lt;untrusted_im_content&gt;'), 'compiled prompt must be HTML-escaped');

  // 6. Generate secret creates 48-char hex, checks enabled, updates snippet, and clears input after save.
  const gen = app.generateChatGatewaySecret();
  assert.match(gen, /^[0-9a-f]{48}$/);
  assert.equal(elements.get('mc-chat-gw-secret').type, 'text');
  assert.ok(elements.get('mc-chat-gw-snippet-bridge').textContent.includes(gen));
  assert.ok(elements.get('mc-chat-gw-snippet-curl').textContent.includes(gen));

  await app.saveChatGatewayConfig();
  const putCall2 = calls[calls.length - 1];
  const putBody2 = JSON.parse(putCall2.opts.body);
  assert.equal(putBody2.secret, gen);
  assert.equal(elements.get('mc-chat-gw-secret').value, '', 'input must be cleared after save');
  assert.equal(elements.get('mc-chat-gw-secret').type, 'password');

  console.log('✔ test_chat_gateway_ui.js all assertions passed!');
}

main().catch((err) => {
  console.error('❌ test_chat_gateway_ui.js failed:', err);
  process.exit(1);
});
