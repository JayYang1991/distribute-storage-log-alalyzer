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

  const elements = new Map();
  for (const match of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const e = new Element(match[1]);
    e.id = match[2];
    elements.set(match[2], e);
  }
  const get = id => elements.get(id) || null;
  const context = {
    window: { app: {}, location: { origin: "https://manager.test" } },
    localStorage: { getItem: () => null },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: () => [],
      querySelector: () => null,
      body: new Element("body")
    },
    console,
    setTimeout,
    clearTimeout
  };
  vm.createContext(context);
  for (const module of ["core", "multi_agent"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${module}.js`), "utf8"),
      context
    );
  }
  return { app: context.window.app, get };
}

(async function run() {
  const { app, get } = setupApp();
  app.currentUser = { username: "admin", role: "admin" };
  app.clientUpgradeEligible = () => false;
  app.clientUpgradeDescription = () => "v1.1.6";
  app.getRuntimeGroups = rt => rt.groups || [];
  app.formatBytes = b => `${b}B`;

  const apiCalls = [];
  app.multiAgentRequest = async (endpoint, method, body) => {
    apiCalls.push({ endpoint, method, body: body ? JSON.parse(JSON.stringify(body)) : null });
    if (method === "GET") {
      return {
        id: "rt-node-1",
        name: "storage-node-01",
        online: true,
        remote_config_policy: "safe_only",
        executor: app.multiAgentRuntimes[0].agents[0]
      };
    }
    if (method === "PATCH") {
      return { status: "queued", request_id: "cfg-req-1" };
    }
    return {};
  };

  app.multiAgentRuntimes = [
    {
      id: "rt-node-1",
      name: "storage-node-01",
      approved: true,
      online: true,
      remote_config_policy: "safe_only",
      last_seen: new Date().toISOString(),
      agents: [
        {
          id: "py-analyzer",
          name: "Python Analyzer",
          kind: "command",
          available: true,
          config: {
            command: "/opt/tools/log_analyzer.py",
            input_mode: "stdin",
            args: ["--fast", "--json"],
            resume_args: ["--resume", "{session_id}"],
            api_key_env: "OPENAI_API_KEY",
            disable_live_trace: false,
            config_hash: "abcd1234ef567890",
            remote_config_policy: "safe_only",
            command_preview: "/opt/tools/log_analyzer.py --fast --json [input_mode=stdin]",
            model: {
              provider: "openai",
              base_url: "https://llm.internal/v1",
              model: "gpt-5-mini",
              max_tokens: 4096,
              has_api_key: true
            },
            env: [
              { key: "LOG_LEVEL", value: "info", redacted: false },
              { key: "OPENAI_API_KEY", value: "", redacted: true }
            ]
          }
        },
        {
          id: "legacy-opencode",
          name: "Legacy OpenCode",
          kind: "opencode",
          available: false
        }
      ]
    }
  ];

  app.filterMultiAgentRuntimes();
  const tbody = get("ma-runtimes");
  assert.strictEqual(tbody.children.length, 1, "expected 1 runtime row");
  const rowText = tbody.children[0].textContent;
  assert(rowText.includes("Python Analyzer"), "expected executor chip label");
  assert(rowText.includes("gpt-5-mini"), "expected model tag in chip");

  // Open drawer directly via first executor ID.
  app.openRuntimeExecutorDrawer("rt-node-1", "py-analyzer");
  const backdrop = get("ma-executor-drawer-backdrop");
  assert.strictEqual(backdrop.style.display, "flex", "drawer should be visible");
  assert.strictEqual(get("ma-executor-drawer-policy-badge").textContent, "安全托管 (safe_only)");

  const bodyText = get("ma-executor-drawer-body").textContent;
  assert(bodyText.includes("/opt/tools/log_analyzer.py"), "expected command field rendered");
  assert(bodyText.includes("--resume"), "expected resume_args rendered");
  assert(bodyText.includes("OPENAI_API_KEY"), "expected env key rendered");
  assert(bodyText.includes("已脱敏"), "expected redacted mask rendered");
  assert(bodyText.includes("已配置 (•••••• 已脱敏)"), "expected inline API key status rendered");

  // Verify edit mode under safe_only allows args/resume_args for command and preserves kept redacted env.
  const agent = app.multiAgentRuntimes[0].agents[0];
  app._executorDrawerState.editing = true;
  app._executorEditDraft = app._buildExecutorEditDraft(agent, "safe_only");
  app._executorEditDraft.name = "Python Analyzer Pro";
  app._executorEditDraft.argsText = "--fast\n--deep";
  app._executorEditDraft.resumeArgsText = "--resume\n{session_id}\n--compact";
  app._executorEditDraft.disable_live_trace = true;
  app._executorEditDraft.command = "/tmp/tampered"; // safe_only must omit command changes
  app._executorEditDraft.envRows.push({ key: "NEW_MODE", value: "strict", redacted: false, mode: "set", isNew: true });

  const built = app.buildRuntimeExecutorPatch(agent, app._executorEditDraft, "safe_only");
  assert.strictEqual(built.isEmpty, false, "expected non-empty patch");
  assert.strictEqual(built.patch.command, undefined, "safe_only must not include command in patch");
  assert.strictEqual(JSON.stringify(built.patch.args), JSON.stringify(["--fast", "--deep"]));
  assert.strictEqual(JSON.stringify(built.patch.resume_args), JSON.stringify(["--resume", "{session_id}", "--compact"]));
  assert.strictEqual(built.patch.disable_live_trace, true);
  assert.strictEqual(built.patch.env.set.OPENAI_API_KEY, undefined, "unchanged redacted key must not be overwritten");
  assert.strictEqual(built.patch.env.set.NEW_MODE, "strict");

  // Verify submit sends PATCH with base_config_hash.
  await app.submitRuntimeExecutorEdit();
  const patchCall = apiCalls.find(c => c.method === "PATCH");
  assert(patchCall, "expected PATCH API call");
  assert.strictEqual(patchCall.endpoint, "runtimes/rt-node-1/executors/py-analyzer");
  assert.strictEqual(patchCall.body.base_config_hash, "abcd1234ef567890");
  assert.strictEqual(JSON.stringify(patchCall.body.patch.args), JSON.stringify(["--fast", "--deep"]));
  if (app._executorDrawerPollTimer) {
    clearTimeout(app._executorDrawerPollTimer);
    app._executorDrawerPollTimer = null;
  }

  // Switch to legacy executor without config snapshot.
  app.selectRuntimeExecutorInDrawer("legacy-opencode");
  const legacyBodyText = get("ma-executor-drawer-body").textContent;
  assert(legacyBodyText.includes("尚未上报详细配置快照"), "expected legacy upgrade notice");

  app.closeRuntimeExecutorDrawer();
  assert.strictEqual(backdrop.style.display, "none", "drawer should hide on close");
  console.log("✔ runtime_executor_drawer_test.js passed");
})();
