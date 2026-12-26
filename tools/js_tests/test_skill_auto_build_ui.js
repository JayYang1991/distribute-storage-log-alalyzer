require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function setupHarness() {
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
      this.checked = false;
      this.attributes = {};
      this._textContent = "";
      this.classes = new Set();
      this.title = "";
      this.classList = {
        add: (...c) => c.forEach(x => this.classes.add(x)),
        remove: (...c) => c.forEach(x => this.classes.delete(x)),
        contains: x => this.classes.has(x),
      };
    }
    get options() {
      return this.children;
    }
    get selectedOptions() {
      return this.children.filter(o => o.selected);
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
    focus() {}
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

  let timers = [];
  const fakeSetTimeout = (fn, ms) => {
    const t = { fn, ms, cleared: false };
    timers.push(t);
    return t;
  };
  const fakeClearTimeout = t => {
    if (t) t.cleared = true;
    timers = timers.filter(x => x !== t);
  };

  const context = {
    window: { app: {}, location: { origin: "https://manager.test" } },
    localStorage: { getItem: () => null },
    navigator: { clipboard: { writeText: async () => {} } },
    AbortController,
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: () => [],
      querySelector: () => null,
      body: new Element("body"),
    },
    console,
    setTimeout: fakeSetTimeout,
    clearTimeout: fakeClearTimeout,
  };
  vm.createContext(context);
  for (const mod of ["core", "multi_agent"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), "utf8"),
      context
    );
  }
  async function flushNextTimer() {
    const idx = timers.findIndex(t => !t.cleared && t.ms >= 500);
    const t = idx >= 0 ? timers.splice(idx, 1)[0] : timers.shift();
    if (!t || t.cleared) return false;
    await t.fn();
    return true;
  }
  return {
    app: context.window.app,
    get,
    flushNextTimer,
    timerCount: () => timers.filter(t => !t.cleared && t.ms >= 500).length,
  };
}

(async function run() {
  const { app, get, flushNextTimer, timerCount } = setupHarness();
  app.currentUser = { username: "admin", role: "admin" };
  app.openModal = () => {};
  app.closeModal = () => {};
  app.showNotification = () => {};
  app.multiAgentRuntimes = [
    {
      id: "rt-1",
      name: "Storage Node",
      approved: true,
      model_proxy: true,
      online: true,
      groups: ["storage"],
      host_capability: { protocol_versions: ["host_native/v1", "skill_build_v1"] },
    },
    {
      id: "rt-legacy",
      name: "Legacy Node",
      approved: true,
      model_proxy: true,
      online: true,
      groups: [],
      host_capability: { protocol_versions: ["host_native/v1"] },
    },
  ];
  app.multiAgentConfig = {
    agents: [
      { id: "osd-expert", name: "OSD 专家", executor: "remote", runtime_ids: ["rt-1"], executor_id: "claude-local", skill_ids: [] },
      { id: "old-expert", name: "旧版专家", executor: "remote", runtime_ids: ["rt-legacy"], executor_id: "cli", skill_ids: [] },
      { id: "builtin-expert", name: "内置专家", executor: "builtin", skill_ids: [] },
    ],
    skills: [
      { id: "existing-skill", name: "已有技能", description: "desc", content: "body", files: {} },
    ],
    bindings: [],
    squads: [],
  };

  const apiCalls = [];
  let pollQueue = [];
  app.multiAgentRequest = async (ep, method, body) => {
    apiCalls.push({ ep, method, body: body ? JSON.parse(JSON.stringify(body)) : null });
    if (method === "POST" && ep === "skills/auto-build") {
      return {
        request_id: "skbuild-100",
        build: { request_id: "skbuild-100", status: "queued", stage: "queued", executor_id: "claude-local" },
      };
    }
    if (method === "GET" && ep.startsWith("skills/auto-build/")) {
      return pollQueue.shift() || { build: { request_id: "skbuild-100", status: "generating" } };
    }
    if (method === "POST" && ep.endsWith("/cancel")) {
      return { status: "canceled", build: { request_id: "skbuild-100", status: "canceled", error: "已取消" } };
    }
    return {};
  };

  // 1. New skill defaults to auto-build mode and auto-selects capable remote expert.
  app.editMultiAgentSkill("");
  assert.strictEqual(get("ma-skill-mode-autobuild").hidden, false, "create mode should show auto-build panel");
  assert.strictEqual(get("ma-skill-mode-manual").hidden, true, "create mode should hide manual panel");
  assert.strictEqual(get("ma-skill-save-btn").hidden, true, "manual save button should hide in auto-build mode");
  assert.strictEqual(get("ma-skill-build-creator-agent").value, "osd-expert");
  assert.strictEqual(get("ma-skill-build-creator-agent").options.length, 2, "builtin expert must be excluded");

  // 2. Editing an existing skill defaults to manual workbench mode.
  app.editMultiAgentSkill("existing-skill");
  assert.strictEqual(get("ma-skill-mode-autobuild").hidden, true);
  assert.strictEqual(get("ma-skill-mode-manual").hidden, false);
  assert.strictEqual(get("ma-skill-save-btn").hidden, false);

  // 3. Switch back to auto-build, fill steps, start -> generating -> published.
  app.editMultiAgentSkill("");
  get("ma-skill-build-steps").value = "1. 扫描慢请求\n2. 生成统计脚本";
  pollQueue = [
    {
      build: {
        request_id: "skbuild-100",
        executor_id: "claude-local",
        status: "generating",
        live_output: "Writing SKILL.md and scripts/analyze.py...\n",
        duration_ms: 1500,
      },
    },
    {
      build: {
        request_id: "skbuild-100",
        executor_id: "claude-local",
        status: "published",
        zip_bytes: 1024,
        zip_sha256: "abcdef0123456789abcdef0123456789",
        duration_ms: 3200,
        files: [
          { path: "SKILL.md", bytes: 420 },
          { path: "scripts/analyze.py", bytes: 604, executable: true },
        ],
        saved_skill: {
          id: "osd-slow-auto",
          name: "OSD 慢盘自动技能",
          description: "自动生成",
          content: "步骤正文",
          files: { "scripts/analyze.py": "print('ok')" },
          version: 1,
          status: "published",
          compatibility: "remote",
          global_shared: true,
        },
      },
    },
  ];

  await app.startSkillAutoBuild();
  const postCall = apiCalls.find(c => c.ep === "skills/auto-build" && c.method === "POST");
  assert(postCall, "expected POST skills/auto-build");
  assert.strictEqual(postCall.body.creator_agent_id, "osd-expert");
  assert.strictEqual(postCall.body.steps, "1. 扫描慢请求\n2. 生成统计脚本");

  // First poll -> generating
  await flushNextTimer();
  assert(get("ma-skill-build-terminal").textContent.includes("Writing SKILL.md"));
  assert.strictEqual(get("ma-skill-build-stop-btn").hidden, false);

  // Second poll -> published
  await flushNextTimer();
  assert(get("ma-skill-build-status").textContent.includes("成功入库"));
  assert(get("ma-skill-build-result").textContent.includes("osd-slow-auto.zip"));
  assert(get("ma-skill-build-result").textContent.includes("scripts/analyze.py"));
  assert(app.multiAgentConfig.skills.some(s => s.id === "osd-slow-auto"), "published skill should update local catalog");
  assert.strictEqual(timerCount(), 0, "poll timer must be cleared upon completion");

  // Clicking "在工作台查看 / 微调" switches to manual workbench with generated skill loaded.
  get("ma-skill-build-open-workbench-btn").onclick();
  assert.strictEqual(get("ma-skill-mode-manual").hidden, false);
  assert.strictEqual(get("ma-skill-id").value, "osd-slow-auto");
  assert.strictEqual(get("ma-skill-id").disabled, true);

  // 4. Security-blocked draft offers one-click load into manual workbench.
  app.switchSkillEditorMode("autobuild");
  app._renderSkillAutoBuildResult({
    status: "blocked_by_security",
    error: "检测到高危命令",
    static_check: {
      passed: false,
      findings: [{ severity: "blocker", path: "scripts/bad.sh", message: "禁止 rm -rf" }],
    },
    files: [{ path: "SKILL.md", bytes: 100 }, { path: "scripts/bad.sh", bytes: 20, executable: true }],
    draft_skill: {
      id: "draft-bad",
      name: "待修订草稿",
      description: "d",
      content: "body",
      files: { "scripts/bad.sh": "#!/bin/sh\nrm -rf /" },
    },
  });
  assert(get("ma-skill-build-result").textContent.includes("安全体检拦截"));
  get("ma-skill-build-load-draft-btn").onclick();
  assert.strictEqual(get("ma-skill-mode-manual").hidden, false);
  assert.strictEqual(get("ma-skill-id").value, "draft-bad");
  assert.strictEqual(get("ma-skill-id").disabled, false, "unsaved draft should allow editing ID");

  // 5. Legacy runtime without skill_build_v1 disables start button with clear message.
  app.switchSkillEditorMode("autobuild");
  get("ma-skill-build-creator-agent").value = "old-expert";
  app.onSkillAutoBuildCreatorChange();
  assert.strictEqual(get("ma-skill-build-start-btn").disabled, true);
  assert(get("ma-skill-build-creator-hint").textContent.includes("skill_build_v1"));

  // 6. Cancel cleans up poll timer and marks canceled.
  app._skillBuildActiveRequestID = "skbuild-100";
  await app.cancelSkillAutoBuild();
  assert(apiCalls.some(c => c.ep === "skills/auto-build/skbuild-100/cancel" && c.method === "POST"));
  assert.strictEqual(timerCount(), 0);

  app.closeMultiAgentSkillEditor();
  console.log("✔ test_skill_auto_build_ui.js passed");
})();
