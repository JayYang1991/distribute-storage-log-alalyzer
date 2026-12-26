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

  // 2. Admin loads config with env override banner and masked secret.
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

  // 3. Save with blank secret omits `secret` so server preserves it.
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

  // 4. Generate secret creates 48-char hex, checks enabled, updates snippet, and clears input after save.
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
