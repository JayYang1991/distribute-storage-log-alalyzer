const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

function createMockElement(tag = "div") {
  const classes = new Set();
  const children = [];
  const el = {
    tagName: tag.toUpperCase(),
    id: "",
    type: "",
    value: "",
    textContent: "",
    hidden: false,
    disabled: false,
    open: false,
    checked: false,
    selected: false,
    style: {},
    dataset: {},
    children,
    classList: {
      add: (...c) => c.forEach(x => classes.add(x)),
      remove: (...c) => c.forEach(x => classes.delete(x)),
      toggle: (c, force) => {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c);
          else classes.add(c);
        } else if (force) classes.add(c);
        else classes.delete(c);
      },
      contains: c => classes.has(c),
    },
    set className(val) {
      classes.clear();
      String(val || "").split(/\s+/).filter(Boolean).forEach(c => classes.add(c));
    },
    get className() {
      return Array.from(classes).join(" ");
    },
    get options() {
      return children.filter(c => c.tagName === "OPTION");
    },
    get selectedOptions() {
      return this.options.filter(c => c.selected);
    },
    append(...nodes) {
      children.push(...nodes);
    },
    replaceChildren(...nodes) {
      children.length = 0;
      children.push(...nodes);
    },
    addEventListener() {},
    removeEventListener() {},
    focus() {},
  };
  return el;
}

function loadApp() {
  const rootDir = path.resolve(__dirname, "..", "..");
  const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
  const elements = new Map();
  const getEl = id => {
    if (!elements.has(id)) {
      const node = createMockElement("div");
      node.id = id;
      elements.set(id, node);
    }
    return elements.get(id);
  };
  const registerIDs = [
    "ma-skill-id", "ma-skill-name", "ma-skill-description", "ma-skill-content", "ma-skill-files",
    "ma-skill-agents", "ma-skill-agents-checkboxes", "ma-skill-design-description", "ma-skill-design-status",
    "ma-skill-design-preview", "ma-skill-design-apply", "ma-skill-design-generate", "ma-skill-design-stop",
    "ma-skill-design-live-progress", "ma-skill-design-process", "ma-skill-design-process-steps",
    "ma-skill-design-process-summary", "ma-skill-design-token-badge", "ma-skill-design-preview-tabs",
    "ma-skill-design-tab-overview", "ma-skill-design-tab-files", "ma-skill-design-tab-diff", "ma-skill-design-tab-raw",
    "ma-skill-design-draft", "ma-skill-design-findings", "ma-skill-design-review", "ma-skill-design-history",
    "ma-skill-design-notes", "ma-skill-design-refine-input", "ma-skill-design-force-apply",
    "ma-skill-design-force-confirm", "ma-skill-design-force-confirm-text", "ma-skill-design-conflict-bar",
    "ma-agent-id", "ma-agent-name", "ma-agent-instructions", "ma-agent-knowledge", "ma-agent-executor",
    "ma-agent-skills", "ma-agent-skills-checkboxes", "ma-agent-design-description", "ma-agent-design-status",
    "ma-agent-design-preview", "ma-agent-design-apply", "ma-agent-design-generate", "ma-agent-design-stop",
    "ma-agent-design-live-progress", "ma-agent-design-process", "ma-agent-design-process-steps",
    "ma-agent-design-process-summary", "ma-agent-design-token-badge", "ma-agent-design-preview-tabs",
    "ma-agent-design-tab-overview", "ma-agent-design-tab-diff", "ma-agent-design-tab-raw",
    "ma-agent-design-draft", "ma-agent-design-findings", "ma-agent-design-review", "ma-agent-design-history",
    "ma-agent-design-notes", "ma-agent-design-refine-input", "ma-agent-design-force-apply",
    "ma-agent-design-force-confirm", "ma-agent-design-force-confirm-text", "ma-agent-design-conflict-bar",
  ];
  registerIDs.forEach(id => {
    assert(html.includes(`id="${id}"`), `index.html missing expected element id="${id}"`);
    getEl(id);
  });

  const sandbox = {
    console,
    setTimeout,
    clearTimeout,
    AbortController,
    TextDecoder,
    TextEncoder,
    JSON,
    Math,
    Date,
    document: {
      getElementById: id => getEl(id),
      createElement: tag => createMockElement(tag),
      querySelectorAll: () => [],
    },
    window: {
      app: {},
    },
  };
  sandbox.globalThis = sandbox;
  const src = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/multi_agent.js"), "utf8");
  vm.runInNewContext(src, sandbox, { filename: "multi_agent.js" });
  const app = Object.assign({
    multiAgentConfig: { agents: [], skills: [], bindings: [], squads: [] },
    api: async () => ({ ok: true, json: async () => ({}) }),
    showNotification() {},
    openModal() {},
    closeModal() {},
    renderMultiAgentConfig() {},
    publishMultiAgentConfig: async () => {},
  }, sandbox.window.app);
  return { app, getEl };
}

async function run() {
  const { app, getEl } = loadApp();

  // 1. Verify NDJSON progress event streaming
  {
    const encoder = new TextEncoder();
    const lines = [
      JSON.stringify({ type: "step", data: { id: 1, round: 1, assistant_id: "agent-designer", assistant_name: "Agent 设计专家", status: "running", started_at: "2026-11-29T00:00:00Z" } }) + "\n",
      JSON.stringify({ type: "progress", data: { step_id: 1, round: 1, assistant_name: "Agent 设计专家", chars: 512, elapsed_ms: 1200 } }) + "\n",
      JSON.stringify({ type: "result", data: { stop_reason: "approved", draft: { name: "ok" }, review: { approved: true, summary: "ok", issues: [] } } }) + "\n",
    ];
    let idx = 0;
    app.api = async () => ({
      ok: true,
      body: {
        getReader: () => ({
          read: async () => idx < lines.length ? { done: false, value: encoder.encode(lines[idx++]) } : { done: true },
          cancel: async () => {},
          releaseLock() {},
        }),
      },
    });
    const events = [];
    const progs = [];
    const res = await app.multiAgentRequest("config/agent-design", "POST", {}, {
      onDesignEvent: e => events.push(e),
      onDesignProgress: p => progs.push(p),
    });
    assert.equal(res.stop_reason, "approved");
    assert.equal(events.length, 1);
    assert.equal(progs.length, 1);
    assert.equal(progs[0].chars, 512);
  }

  // 2. Verify Stop button aborts in-flight generation
  {
    getEl("ma-skill-design-description").value = "测试停止";
    let aborted = false;
    app.multiAgentRequest = (_path, _method, _body, opts) => new Promise((_resolve, reject) => {
      opts.signal.addEventListener("abort", () => {
        aborted = true;
        const err = new Error("Aborted");
        err.name = "AbortError";
        reject(err);
      });
    });
    const pending = app.generateMultiAgentSkillDraft();
    assert.equal(getEl("ma-skill-design-stop").hidden, false);
    app.stopMultiAgentSkillDesign();
    await pending;
    assert.equal(aborted, true);
    assert.equal(getEl("ma-skill-design-stop").hidden, true);
    assert(getEl("ma-skill-design-status").textContent.includes("已手动停止"));
  }

  // 3. Verify Rubric pills, Token badge, Diff tab, Force Apply (while standard Apply stays disabled), Conflict resolution, and Refine
  {
    app.multiAgentConfig = {
      agents: [{ id: "osd", name: "OSD专家" }],
      skills: [{ id: "disk-check", name: "磁盘检查", description: "旧描述", content: "第一行\n旧第二行", files: {} }],
    };
    getEl("ma-skill-id").value = "disk-check";
    getEl("ma-skill-name").value = "磁盘检查";
    getEl("ma-skill-description").value = "旧描述";
    getEl("ma-skill-content").value = "第一行\n旧第二行";
    getEl("ma-skill-files").value = "{}";
    getEl("ma-skill-design-description").value = "优化磁盘检查";

    const unapprovedResult = {
      draft: {
        id: "disk-check",
        name: "磁盘检查",
        description: "新描述",
        content: "第一行\n新第二行\n请参考 references/guide.md",
        files: { "references/guide.md": "指南正文" },
        assumptions: [],
        missing: [],
      },
      review: {
        approved: false,
        summary: "仍有阻断项",
        issues: ["补充阈值"],
        findings: [
          { id: "ISS-R1-1", severity: "blocker", issue: "补充阈值", suggestion: "增加 20ms 阈值" },
          { id: "ISS-R1-2", severity: "warning", issue: "正文可更精简" },
        ],
      },
      rounds: [{ round: 1, review: { approved: false, summary: "仍有阻断项", issues: ["补充阈值"] } }],
      stop_reason: "max_rounds",
      preflight_warnings: ["测试告警"],
      token_estimate: { core_bytes: 60, core_tokens: 20, inline_bytes: 120, inline_tokens: 40, remaining_budget_bytes: 90000 },
      repair_count: 1,
    };

    const requests = [];
    app.multiAgentRequest = async (endpoint, method, body) => {
      requests.push({ endpoint, method, body });
      return unapprovedResult;
    };

    await app.generateMultiAgentSkillDraft();
    assert.equal(getEl("ma-skill-design-apply").disabled, true, "standard apply must stay disabled when unapproved");
    assert.equal(getEl("ma-skill-design-force-apply").hidden, false, "force apply button should be visible when unapproved");
    assert.equal(getEl("ma-skill-design-token-badge").hidden, false);
    assert(getEl("ma-skill-design-token-badge").textContent.includes("40 Tokens"));
    assert(getEl("ma-skill-design-token-badge").textContent.includes("静态自愈 1 次"));
    assert.equal(getEl("ma-skill-design-findings").children.length, 2);

    // Check Diff tab contains - 旧第二行 and + 新第二行
    const diffContainer = getEl("ma-skill-design-tab-diff");
    const diffText = diffContainer.children[0].children.map(c => c.textContent).join("\n");
    assert(diffText.includes("- 旧第二行") && diffText.includes("+ 新第二行"), "diff tab should highlight line changes");

    // Check Refine flow sends previous draft + refinement_note
    getEl("ma-skill-design-refine-input").value = "请补充 20ms 阈值";
    await app.refineMultiAgentSkillDraft();
    assert.equal(requests[1].body.refinement_note, "请补充 20ms 阈值");
    assert.equal(requests[1].body.current.description, "新描述");

    // Force apply with conflict detection & resolution (create mode so ID doesn't collide)
    app.multiAgentConfig.skills = [];
    getEl("ma-skill-name").value = "人工改过";
    app.requestForceApplySkillDraft();
    assert.equal(getEl("ma-skill-design-force-confirm").hidden, false);
    app.confirmForceApplySkillDraft();
    assert.equal(getEl("ma-skill-name").value, "人工改过", "conflict must block silent overwrite");
    assert.equal(getEl("ma-skill-design-conflict-bar").hidden, false);

    // Clicking conflict-bar "强制覆盖表单" invokes applyMultiAgentSkillDraft(true)
    app.applyMultiAgentSkillDraft(true);
    assert.equal(getEl("ma-skill-name").value, "磁盘检查");
    assert.equal(getEl("ma-skill-content").value, unapprovedResult.draft.content);
  }

  console.log("✔ test_ai_design_workbench.js passed");
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
