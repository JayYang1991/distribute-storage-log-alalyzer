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

async function run() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  const requiredIDs = [
    'mc-chat-gw-group-archive-badge',
    'mc-chat-gw-group-archive-mode',
    'mc-chat-gw-group-append-groups-wrap',
    'mc-chat-gw-group-append-groups',
    'mc-chat-gw-direct-require-tag',
    'mc-chat-gw-group-max-size-gb',
    'mc-chat-gw-group-max-appends',
    'mc-chat-gw-allowed-groups',
    'mc-chat-gw-routing-mode',
    'mc-chat-gw-default-upload-pipeline',
    'mc-chat-gw-enabled',
    'btn-chat-gw-save',
    'mc-chat-gw-save-msg'
  ];
  for (const id of requiredIDs) {
    assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
  }

  const elements = new Map();
  for (const id of requiredIDs) {
    const el = createMockElement(id);
    if (id === 'mc-chat-gw-direct-require-tag' || id === 'mc-chat-gw-enabled') el.checked = true;
    elements.set(id, el);
  }

  const calls = [];
  let nextResp = { ok: true, status: 200, json: async () => ({}) };
  const app = {
    token: 'tok-admin',
    currentUser: { username: 'admin', role: 'admin' },
    showNotification() {}
  };

  const sandbox = {
    window: { app, location: { origin: 'http://127.0.0.1:8080' } },
    document: {
      getElementById(id) {
        if (!elements.has(id)) elements.set(id, createMockElement(id));
        return elements.get(id);
      },
      querySelectorAll() { return []; }
    },
    fetch: async (url, opts) => {
      calls.push({ url, opts });
      return nextResp;
    },
    app,
    console,
    setTimeout,
    clearTimeout,
    URLSearchParams
  };
  sandbox.global = sandbox;
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  const src = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multica_hub.js'), 'utf8');
  vm.runInContext(src, sandbox, { filename: 'multica_hub.js' });
  // multica_hub.js resets app.chatGatewayConfig = null during module init.
  app.chatGatewayConfig = { secret_configured: true };

  // Verify default toggle state hides allowlist input for single_append.
  elements.get('mc-chat-gw-group-archive-mode').value = 'single_append';
  app.onChatGatewayGroupArchiveModeChange();
  assert.equal(elements.get('mc-chat-gw-group-append-groups-wrap').style.display, 'none');
  assert.match(elements.get('mc-chat-gw-group-archive-badge').textContent, /全部群默认/);

  // Switching to allowlist_append shows whitelist input.
  elements.get('mc-chat-gw-group-archive-mode').value = 'allowlist_append';
  app.onChatGatewayGroupArchiveModeChange();
  assert.equal(elements.get('mc-chat-gw-group-append-groups-wrap').style.display, 'block');
  assert.match(elements.get('mc-chat-gw-group-archive-badge').textContent, /白名单/);

  // Switching to legacy_per_message hides whitelist input.
  elements.get('mc-chat-gw-group-archive-mode').value = 'legacy_per_message';
  app.onChatGatewayGroupArchiveModeChange();
  assert.equal(elements.get('mc-chat-gw-group-append-groups-wrap').style.display, 'none');

  // Verify saveChatGatewayConfig sends all 5 new fields accurately.
  elements.get('mc-chat-gw-group-archive-mode').value = 'allowlist_append';
  elements.get('mc-chat-gw-group-append-groups').value = 'grp-1, grp-2';
  elements.get('mc-chat-gw-direct-require-tag').checked = true;
  elements.get('mc-chat-gw-group-max-size-gb').value = '8';
  elements.get('mc-chat-gw-group-max-appends').value = '20';
  nextResp = {
    ok: true,
    status: 200,
    json: async () => ({
      enabled: true,
      secret_configured: true,
      group_archive_mode: 'allowlist_append',
      group_append_groups: ['grp-1', 'grp-2'],
      direct_require_tag: true,
      group_archive_max_size_gb: 8,
      group_archive_max_appends: 20
    })
  };
  await app.saveChatGatewayConfig();
  const putCall = calls.find(c => c.url === '/api/chat/config' && c.opts && c.opts.method === 'PUT');
  assert.ok(putCall, 'expected PUT /api/chat/config call');
  const body = JSON.parse(putCall.opts.body);
  assert.equal(body.group_archive_mode, 'allowlist_append');
  assert.deepEqual(body.group_append_groups, ['grp-1', 'grp-2']);
  assert.equal(body.direct_require_tag, true);
  assert.equal(body.group_archive_max_size_gb, 8);
  assert.equal(body.group_archive_max_appends, 20);

  console.log('PASS test_chat_gateway_group_archive_ui.js');
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
