const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const maCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');

function makeNode() {
  return {
    textContent: '',
    innerHTML: '',
    style: {},
    classList: {
      add() {},
      remove() {},
      toggle() {},
      contains() { return false; },
    },
    replaceChildren() {},
    append() {},
    querySelectorAll() { return []; },
    querySelector() { return null; },
  };
}

const statusNode = makeNode();
const elements = {
  'ma-executor-drawer-status': statusNode,
};

let pendingTimerFn = null;
const app = {
  _executorDrawerState: { runtimeId: 'rt_1', executorId: 'opencode', editing: false },
  multiAgentRuntimes: [{ id: 'rt_1', agents: [{ id: 'opencode', config: { config_hash: 'hash_old' } }] }],
  renderRuntimeExecutorDrawer() {},
  async loadMultiAgentRuntimes() {},
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) {
      if (!elements[id]) elements[id] = makeNode();
      return elements[id];
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
  },
  setTimeout(fn) {
    pendingTimerFn = fn;
    return 1;
  },
  clearTimeout() {
    pendingTimerFn = null;
  },
  encodeURIComponent,
  console,
};

vm.createContext(sandbox);
vm.runInContext(maCode, sandbox);
app.loadMultiAgentRuntimes = async () => {};

(async () => {
  // 1. 超过旧版 12 次（18 秒）限制后仍继续轮询，并在第 15 次收到 applied 时正确更新为成功
  let pollCount = 0;
  app.multiAgentRequest = async () => {
    pollCount += 1;
    if (pollCount < 15) {
      return { config_update_request: { request_id: 'req_1', executor_id: 'opencode' } };
    }
    return {
      config_update_request: null,
      config_update_result: { request_id: 'req_1', executor_id: 'opencode', status: 'applied', message: 'ok' },
    };
  };

  app._setExecutorDrawerStatus('⏳ 已下发修改请求 req_1，正在等待客户端热更新...', 'warning');
  app.pollRuntimeExecutorUpdate('rt_1', 'opencode', 'req_1', 0, 'hash_old');
  for (let i = 0; i < 15; i++) {
    assert.ok(pendingTimerFn, `timer should still be scheduled at attempt ${i}`);
    const fn = pendingTimerFn;
    pendingTimerFn = null;
    await fn();
  }
  assert.strictEqual(pollCount, 15);
  assert.ok(statusNode.textContent.includes('✅ 配置已热更新并写入客户端'), 'status must update to applied after >12 attempts');

  // 2. 兜底判定：即使 config_update_result.request_id 不匹配，只要请求已清空且 config_hash 已变更也应判定成功
  app._setExecutorDrawerStatus('⏳ 已下发修改请求 req_2，正在等待客户端热更新...', 'warning');
  app.multiAgentRequest = async () => ({
    config_update_request: null,
    config_update_result: null,
    executor: { id: 'opencode', config: { config_hash: 'hash_new' } },
  });
  app.pollRuntimeExecutorUpdate('rt_1', 'opencode', 'req_2', 0, 'hash_old');
  await pendingTimerFn();
  assert.ok(statusNode.textContent.includes('✅ 检测到客户端配置已同步更新'), 'hash change fallback must mark success');

  // 3. 达到 80 次（2 分钟）上限时，不再静默卡死，必须提示超时并引导刷新
  app._setExecutorDrawerStatus('⏳ 已下发修改请求 req_3，正在等待客户端热更新...', 'warning');
  pendingTimerFn = null;
  app.pollRuntimeExecutorUpdate('rt_1', 'opencode', 'req_3', 80, 'hash_old');
  assert.strictEqual(pendingTimerFn, null, 'must stop polling at 80 attempts (2 minutes)');
  assert.ok(statusNode.textContent.includes('超时（2 分钟）'), 'must show explicit 2-minute timeout message');

  // 4. refreshRuntimeExecutorDrawer 收到 applied 时自动清理残留等待/超时文案
  app._setExecutorDrawerStatus('⏳ 已下发修改请求 req_4，正在等待客户端热更新...', 'warning');
  app.multiAgentRequest = async () => ({
    online: true,
    config_update_request: null,
    config_update_result: { request_id: 'req_4', executor_id: 'opencode', status: 'applied', message: 'done' },
  });
  await app.refreshRuntimeExecutorDrawer();
  assert.ok(statusNode.textContent.includes('✅ 配置已热更新并写入客户端'), 'refresh must clear stale pending status when applied');

  // 5. 控制台渲染自动剥离 ANSI 颜色与光标转义序列，避免显示乱码
  const preNode = { textContent: '' };
  app.multiAgentTerminalFilter = '';
  app.applyTerminalFilter(preNode, '\x1b[31merror: unknown option --foo\x1b[0m\n\x1b[2Knormal line');
  assert.strictEqual(preNode.textContent, 'error: unknown option --foo\nnormal line');

  console.log('PASS: test_executor_config_poll_timeout_and_sync.js');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
