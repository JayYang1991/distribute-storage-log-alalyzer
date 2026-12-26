require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function setupApp() {
  const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
  class Element {
    constructor(tag = "div") {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.hidden = false;
      this.disabled = false;
      this._value = "";
      this.selected = false;
      this.attributes = {};
      this._textContent = "";
      this.classes = new Set();
      this.title = "";
    }
    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join(" ");
      }
      return this._textContent || "";
    }
    set textContent(v) {
      this._textContent = String(v ?? "");
    }
    get value() {
      if (this.tag === "select" && this.children.length) {
        return (this.children.find(o => o.selected) || this.children[0])?.value || "";
      }
      return this._value;
    }
    set value(v) {
      this._value = String(v ?? "");
      if (this.tag === "select") {
        this.children.forEach(o => { o.selected = o.value === this._value; });
      }
    }
    get className() {
      return [...this.classes].join(" ");
    }
    set className(v) {
      this.classes = new Set(String(v || "").split(/\s+/).filter(Boolean));
    }
    append(...nodes) {
      this.children.push(...nodes);
    }
    appendChild(node) {
      this.children.push(node);
      return node;
    }
    replaceChildren(...nodes) {
      this.children = [...nodes];
      this._textContent = "";
    }
    setAttribute(name, val) {
      this.attributes[name] = val;
    }
  }

  function findById(node, targetId) {
    if (!node) return null;
    if (node.id === targetId) return node;
    if (!Array.isArray(node.children)) return null;
    for (const c of node.children) {
      if (typeof c === "string") continue;
      const found = findById(c, targetId);
      if (found) return found;
    }
    return null;
  }

  const elements = new Map();
  for (const match of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const e = new Element(match[1]);
    e.id = match[2];
    elements.set(match[2], e);
  }
  const get = id => {
    if (elements.has(id)) return elements.get(id);
    for (const root of elements.values()) {
      const found = findById(root, id);
      if (found) return found;
    }
    return null;
  };

  let pendingTimers = [];
  const fakeSetTimeout = (fn, ms) => {
    const token = { fn, ms, cleared: false };
    pendingTimers.push(token);
    return token;
  };
  const fakeClearTimeout = token => {
    if (token) token.cleared = true;
    pendingTimers = pendingTimers.filter(t => t !== token);
  };

  const context = {
    window: { app: {}, location: { origin: "https://manager.test" } },
    localStorage: { getItem: () => null },
    navigator: { clipboard: { writeText: async () => {} } },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: () => [],
      querySelector: () => null,
      body: new Element("body")
    },
    console,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout
  };
  vm.createContext(context);
  for (const module of ["core", "multi_agent"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${module}.js`), "utf8"),
      context
    );
  }
  async function flushNextTimer() {
    const next = pendingTimers.shift();
    if (!next || next.cleared) return false;
    await next.fn();
    return true;
  }
  return { app: context.window.app, get, findById, flushNextTimer, getPendingTimerCount: () => pendingTimers.length };
}

(async function run() {
  const { app, get, findById, flushNextTimer, getPendingTimerCount } = setupApp();
  app.clientUpgradeEligible = () => false;
  app.clientUpgradeDescription = () => "v1.2.0";
  app.getRuntimeGroups = rt => rt.groups || [];
  app.formatBytes = b => `${b}B`;
  app.showNotification = () => {};

  const apiCalls = [];
  let pollQueue = [];

  app.multiAgentRequest = async (endpoint, method, body) => {
    apiCalls.push({ endpoint, method, body: body ? JSON.parse(JSON.stringify(body)) : null });
    if (method === "GET" && endpoint.includes("/test/")) {
      return pollQueue.shift() || { test: { request_id: "exectest-1", status: "passed", response: "ok", duration_ms: 350 } };
    }
    if (method === "GET") {
      const rt = app.multiAgentRuntimes.find(r => endpoint.startsWith(`runtimes/${r.id}/`));
      const execID = endpoint.split("/").pop();
      return {
        id: rt.id,
        name: rt.name,
        online: rt.online,
        remote_config_policy: rt.remote_config_policy || "safe_only",
        supports_executor_test: !(rt.host_capability?.protocol_versions && !rt.host_capability.protocol_versions.includes("executor_test_v1")),
        active_test: null,
        last_test_result: rt.executor_test_results?.[execID] || null,
        executor: rt.agents.find(a => a.id === execID)
      };
    }
    if (method === "POST" && endpoint.endsWith("/cancel")) {
      return {
        status: "canceled",
        test: {
          request_id: "exectest-cancel",
          executor_id: "claude-main",
          status: "canceled",
          error: "测试已被用户手动取消",
          duration_ms: 1200
        }
      };
    }
    if (method === "POST" && endpoint.endsWith("/test")) {
      return {
        status: "queued",
        request_id: "exectest-1",
        test: {
          request_id: "exectest-1",
          executor_id: "claude-main",
          status: "queued",
          prompt: body?.prompt || ""
        }
      };
    }
    return {};
  };

  app.multiAgentRuntimes = [
    {
      id: "rt-1",
      name: "storage-01",
      approved: true,
      online: true,
      remote_config_policy: "safe_only",
      last_seen: new Date().toISOString(),
      host_capability: { protocol_versions: ["host_native/v1", "executor_test_v1"] },
      agents: [
        {
          id: "claude-main",
          name: "Claude Main",
          kind: "claude",
          available: true,
          config: { command: "claude", input_mode: "prompt_stdin", config_hash: "h1", remote_config_policy: "safe_only" }
        },
        {
          id: "api-fwd",
          name: "API Forward",
          kind: "api",
          available: false,
          config: { forward_only: true, config_hash: "h2", remote_config_policy: "safe_only" }
        }
      ]
    },
    {
      id: "rt-legacy",
      name: "legacy-node",
      approved: true,
      online: true,
      last_seen: new Date().toISOString(),
      host_capability: { protocol_versions: ["host_native/v1"] },
      agents: [{ id: "opencode", name: "OpenCode", kind: "opencode", available: true }]
    },
    {
      id: "rt-offline",
      name: "offline-node",
      approved: true,
      online: false,
      last_seen: new Date(Date.now() - 300000).toISOString(),
      host_capability: { protocol_versions: ["executor_test_v1"] },
      agents: [{ id: "codex", name: "Codex", kind: "codex", available: false }]
    }
  ];

  // 1. Read-only user sees panel notice but cannot start test.
  app.currentUser = { username: "viewer", role: "user" };
  app.openRuntimeExecutorDrawer("rt-1", "claude-main");
  await Promise.resolve();
  assert.strictEqual(get("ma-executor-drawer-test-btn"), null, "viewer must not see toolbar test button");
  assert(get("ma-exec-test-panel").textContent.includes("仅管理员可发起在线测试"));

  // 2. Admin opens drawer, expands advanced options, picks preset, starts test, streams running -> passed.
  app.currentUser = { username: "admin", role: "admin" };
  app.openRuntimeExecutorDrawer("rt-1", "claude-main");
  await Promise.resolve();
  assert(get("ma-executor-drawer-test-btn"), "admin should see toolbar test button");
  assert.strictEqual(get("ma-executor-drawer-test-btn").disabled, false, "online capable executor test button should be enabled");

  get("ma-exec-test-adv-toggle").onclick();
  const advBox = get("ma-exec-test-advanced-box");
  assert(advBox, "advanced options box should open");
  app._executorDrawerState.testPrompt = "请回复 ready";
  app._executorDrawerState.testTimeoutSec = 120;

  pollQueue = [
    {
      test: {
        request_id: "exectest-1",
        executor_id: "claude-main",
        status: "running",
        live_output: "Connecting to CLI...",
        duration_ms: 400
      }
    },
    {
      test: {
        request_id: "exectest-1",
        executor_id: "claude-main",
        status: "passed",
        success: true,
        response: "ready!",
        live_output: "Connecting to CLI...\nready!",
        duration_ms: 1420,
        requested_by: "admin"
      },
      executor: {
        id: "claude-main",
        name: "Claude Main",
        kind: "claude",
        available: true,
        version: "2.1.0",
        config: { command: "claude", input_mode: "prompt_stdin", config_hash: "h1", remote_config_policy: "safe_only" }
      }
    }
  ];

  await get("ma-exec-test-start-btn").onclick();
  const startCall = apiCalls.find(c => c.method === "POST" && c.endpoint.endsWith("/test"));
  assert(startCall, "expected POST /test call");
  assert.strictEqual(startCall.body.prompt, "请回复 ready");
  assert.strictEqual(startCall.body.timeout_sec, 120);

  // First poll -> running with live output and stop button.
  await flushNextTimer();
  assert(get("ma-exec-test-output").textContent.includes("Connecting to CLI..."));
  assert(get("ma-exec-test-stop-btn"), "stop button should be visible while running");

  // Second poll -> passed with response, chip badge ✓, and timer cleared.
  await flushNextTimer();
  assert(get("ma-exec-test-status-pill").textContent.includes("通过"));
  assert(get("ma-exec-test-output").textContent.includes("ready!"));
  assert.strictEqual(getPendingTimerCount(), 0, "poll timer must stop after terminal status");
  const tbodyText = get("ma-runtimes").textContent;
  assert(tbodyText.includes("✓"), "runtime executor chip should render passed badge ✓");

  // 3. Failed result displays error, hints, and one-click fix button into edit mode.
  app._executorDrawerState.lastTestResult = {
    request_id: "exectest-fail",
    executor_id: "claude-main",
    status: "failed",
    success: false,
    error: "exit status 1: --dangerously-skip-permissions denied under root",
    hints: ["请切换为非 root 用户运行 agent-cli"],
    duration_ms: 820
  };
  app.renderRuntimeExecutorDrawer();
  assert(get("ma-exec-test-error").textContent.includes("dangerously-skip-permissions"));
  assert(get("ma-exec-test-hints").textContent.includes("请切换为非 root 用户"));
  const fixBtn = get("ma-exec-test-fix-btn");
  assert(fixBtn, "expected quick fix edit button on failed result");
  fixBtn.onclick();
  assert.strictEqual(app._executorDrawerState.editing, true, "clicking quick fix should enter edit mode");

  // 4. Cancel active test invokes POST .../cancel and clears poll timer.
  app._executorDrawerState.editing = false;
  app._executorDrawerState.activeTest = { request_id: "exectest-cancel", executor_id: "claude-main", status: "running", live_output: "working..." };
  app.renderRuntimeExecutorDrawer();
  await get("ma-exec-test-stop-btn").onclick();
  const cancelCall = apiCalls.find(c => c.method === "POST" && c.endpoint.endsWith("/cancel"));
  assert(cancelCall, "expected POST .../cancel call");
  assert(get("ma-exec-test-status-pill").textContent.includes("已取消"));

  // 5. forward_only API executor displays friendly notice.
  app.selectRuntimeExecutorInDrawer("api-fwd");
  await Promise.resolve();
  assert(get("ma-exec-test-panel").textContent.includes("forward_only=true"));

  // 6. Legacy client and offline node disable test button with explicit reason.
  app.openRuntimeExecutorDrawer("rt-legacy", "opencode");
  await Promise.resolve();
  assert.strictEqual(get("ma-executor-drawer-test-btn").disabled, true, "legacy client should disable test button");
  assert(get("ma-executor-drawer-test-btn").title.includes("executor_test_v1"));

  app.openRuntimeExecutorDrawer("rt-offline", "codex");
  await Promise.resolve();
  assert.strictEqual(get("ma-executor-drawer-test-btn").disabled, true, "offline node should disable test button");
  assert(get("ma-executor-drawer-test-btn").title.includes("离线"));

  app.closeRuntimeExecutorDrawer();
  assert.strictEqual(getPendingTimerCount(), 0, "closing drawer must clear all poll timers");
  console.log("✔ runtime_executor_test_ui.js passed");
})();
