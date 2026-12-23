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
    "ma-skill-design-reviewer-model", "ma-skill-design-temp-mode", "ma-skill-design-archive-id",
    "ma-skill-design-sample-log", "ma-skill-design-dry-run", "ma-skill-design-dryrun", "ma-skill-design-recommended-agents",
    "ma-agent-design-reviewer-model", "ma-agent-design-temp-mode", "ma-agent-design-archive-id",
    "ma-agent-design-sample-log", "ma-agent-design-dry-run", "ma-agent-design-dryrun", "ma-agent-design-suggested-skills",
    "modal-skill-editor", "ma-skill-editor", "ma-skill-editor-title", "ma-skill-message",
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
    app.multiAgentConfig = {
      agents: [{ id: "osd", name: "OSD专家", executor: "remote", runtime_ids: ["rt-1"], executor_id: "opencode" }],
      skills: [],
    };
    app.multiAgentRuntimes = [{ id: "rt-1", name: "Node 1", approved: true, model_proxy: true, online: true }];
    getEl("ma-skill-design-creator-agent").value = "osd";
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
      agents: [{ id: "osd", name: "OSD专家", executor: "remote", runtime_ids: ["rt-1"], executor_id: "opencode" }],
      skills: [{ id: "disk-check", name: "磁盘检查", description: "旧描述", content: "第一行\n旧第二行", files: {} }],
    };
    getEl("ma-skill-design-creator-agent").value = "osd";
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

  // 4. Verify P2: Advanced options payload, Dry-Run rendering, Skill->Agent recommended button, and Agent->Skill linkage
  {
    app._effectiveAIConfigData = {
      models: [{ id: "m-review", name: "强推理审核模型", model: "qwen3-max", enabled: true }],
    };
    app.archives = [{ id: "arc-1", filename: "ceph-cluster.tar.gz" }];
    app.multiAgentConfig = {
      agents: [{ id: "osd", name: "OSD专家", executor: "remote", runtime_ids: ["rt-1"], executor_id: "opencode", skill_ids: [] }],
      skills: [{ id: "existing-skill", name: "已有技能", description: "desc", content: "c" }],
    };

    // Populate advanced options
    app.populateMultiAgentDesignAdvancedOptions("skill");
    assert.equal(getEl("ma-skill-design-reviewer-model").options.length, 2);
    assert.equal(getEl("ma-skill-design-archive-id").options.length, 2);
    getEl("ma-skill-design-reviewer-model").value = "m-review";
    getEl("ma-skill-design-temp-mode").value = "diff";
    getEl("ma-skill-design-archive-id").value = "arc-1";
    getEl("ma-skill-design-sample-log").value = "osd.2 heartbeat timeout";
    getEl("ma-skill-design-dry-run").checked = true;
    getEl("ma-skill-design-description").value = "创建心跳超时 Skill";
    getEl("ma-skill-files").value = "{}";

    let capturedSkillReq;
    app.multiAgentRequest = async (_ep, _m, body) => {
      capturedSkillReq = body;
      return {
        draft: {
          id: "hb-check",
          name: "心跳排查",
          description: "排查心跳超时",
          content: "步骤",
          files: {},
          recommended_agent_ids: ["osd"],
        },
        review: {
          approved: true,
          summary: "通过",
          issues: [],
          dry_run_checks: [{ scenario: "截断日志", verdict: "pass", note: "标记 insufficient" }],
        },
        rounds: [{ round: 1, review: { approved: true, summary: "通过", issues: [] } }],
        stop_reason: "approved",
      };
    };

    // Render agent checkboxes with none pre-selected
    app.renderMultiAgentSkillAgentCheckboxes("");
    await app.generateMultiAgentSkillDraft();
    assert.equal(capturedSkillReq.reviewer_model_id, "m-review");
    assert.equal(capturedSkillReq.designer_temperature, 0.45);
    assert.equal(capturedSkillReq.reviewer_temperature, 0.1);
    assert.equal(capturedSkillReq.archive_id, "arc-1");
    assert.equal(capturedSkillReq.sample_log, "osd.2 heartbeat timeout");
    assert.equal(capturedSkillReq.enable_dry_run, true);
    assert.equal(getEl("ma-skill-design-dryrun").hidden, false);
    assert.equal(getEl("ma-skill-design-recommended-agents").hidden, false);

    // applyMultiAgentSkillDraft preserves pre-selected agents (0) until user clicks one-click recommend
    assert.equal(getEl("ma-skill-agents").selectedOptions.length, 0);
    app.applyRecommendedSkillAgents();
    assert.equal(getEl("ma-skill-agents").selectedOptions.length, 1);
    assert.equal(getEl("ma-skill-agents").selectedOptions[0].value, "osd");

    // Agent -> Skill one-click linkage & auto-bind upon saving skill
    app.renderMultiAgentAgentSkillChoices([]);
    app.launchLinkedSkillDesignFromAgent({ name: "网络丢包排查", goal: "定位 TCP 重传", reason: "现有库缺失" });
    assert.equal(app._pendingSkillLinkForAgent, true);
    assert.equal(getEl("modal-skill-editor").style.zIndex, "1120");
    assert(getEl("ma-skill-design-description").value.includes("网络丢包排查"));

    getEl("ma-skill-id").value = "net-drop-check";
    getEl("ma-skill-name").value = "网络丢包排查";
    getEl("ma-skill-description").value = "定位 TCP 重传";
    getEl("ma-skill-content").value = "排查步骤";
    getEl("ma-skill-files").value = "{}";
    app.multiAgentConfigDirty = false;
    app.publishMultiAgentConfig = async () => { app.multiAgentConfigDirty = false; };
    let updatedChoices = [];
    app.renderMultiAgentAgentSkillChoices = ids => { updatedChoices = ids; };
    await app.saveMultiAgentSkill();
    assert(updatedChoices.includes("net-drop-check"), "newly saved linked skill should auto-bind to underlying Agent form");
    assert.equal(app._pendingSkillLinkForAgent, false);
  }

  console.log("✔ test_ai_design_workbench.js passed");
}

run().catch(err => {
  console.error(err);
  process.exit(1);
});
