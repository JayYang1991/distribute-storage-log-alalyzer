const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const multiAgentSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");

// 1. Verify required DOM IDs exist in index.html and built-in Manager option is removed.
for (const id of [
  "ma-skill-design-creator-agent",
  "ma-skill-design-share-mode",
  "ma-skill-design-creator-hint",
  "ma-skill-design-no-remote-actions",
  "ma-skill-design-auto-publish",
  "ma-skill-global-shared",
]) {
  assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
}
assert.ok(!html.includes("系统预置助手（Manager 默认模型）"), "built-in Manager skill creation option must be removed");
const skillModalSection = html.split('id="modal-skill-editor"')[1].split('id="modal-skill-import"')[0];
assert.ok(!skillModalSection.includes("系统预置助手"), "skill modal must not claim 系统预置助手");

function createHarness() {
  const elements = new Map();
  const makeEl = (tag = "div", id = "") => {
    const classes = new Set();
    const e = {
      id,
      tagName: tag.toUpperCase(),
      value: "",
      textContent: "",
      hidden: false,
      disabled: false,
      open: false,
      checked: false,
      selected: false,
      style: {},
      dataset: {},
      attributes: {},
      children: [],
      options: [],
      classList: {
        add: (...c) => c.forEach(x => classes.add(x)),
        remove: (...c) => c.forEach(x => classes.delete(x)),
        toggle: (c, f) => {
          if (f === undefined) {
            if (classes.has(c)) classes.delete(c); else classes.add(c);
          } else if (f) classes.add(c);
          else classes.delete(c);
        },
        contains: c => classes.has(c),
      },
      set className(v) {
        classes.clear();
        String(v || "").split(/\s+/).filter(Boolean).forEach(x => classes.add(x));
      },
      get className() {
        return Array.from(classes).join(" ");
      },
      append(...nodes) {
        for (const n of nodes) {
          this.children.push(n);
          if (this.tagName === "SELECT" && n && n.tagName === "OPTION") this.options.push(n);
        }
      },
      replaceChildren(...nodes) {
        this.children = [];
        if (this.tagName === "SELECT") this.options = [];
        this.append(...nodes);
      },
      get selectedOptions() {
        return this.options.filter(o => o.selected);
      },
      setAttribute(k, v) { this.attributes[k] = String(v); },
      focus() {},
      click() { if (typeof this.onclick === "function") this.onclick(); },
    };
    return e;
  };
  const selectIDs = new Set([
    "ma-skill-agents",
    "ma-skill-design-creator-agent",
    "ma-skill-design-share-mode",
    "ma-skill-design-reviewer-model",
    "ma-skill-design-archive-id",
    "ma-skill-design-temp-mode",
    "ma-skill-status",
    "ma-skill-compatibility",
    "ma-skill-status-filter",
    "ma-skill-compat-filter",
  ]);
  const get = id => {
    if (!elements.has(id)) elements.set(id, makeEl(selectIDs.has(id) ? "select" : "div", id));
    return elements.get(id);
  };

  const sandbox = {
    console,
    AbortController,
    TextDecoder,
    TextEncoder,
    JSON,
    Math,
    Date,
    Set,
    Map,
    Array,
    Object,
    String,
    Boolean,
    Number,
    RegExp,
    Error,
    Promise,
    setTimeout: (fn, ms) => (ms >= 1000 ? 1 : fn()),
    clearTimeout: () => {},
    document: {
      getElementById: get,
      createElement: tag => makeEl(tag),
      querySelectorAll: () => [],
      body: makeEl("body"),
    },
    window: { app: {} },
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(multiAgentSrc, sandbox, { filename: "multi_agent.js" });

  const notifications = [];
  const app = Object.assign(sandbox.window.app, {
    currentUser: { username: "admin", role: "admin" },
    hasPermission: () => true,
    openModal() {},
    closeModal() {},
    showNotification: (msg, kind) => notifications.push({ msg, kind }),
    renderMultiAgentConfig() {},
    publishMultiAgentConfig: async () => { app.multiAgentConfigDirty = false; },
    multiAgentRuntimes: [
      { id: "rt-1", name: "Storage Node", approved: true, model_proxy: true, online: true, groups: ["storage"] },
      { id: "rt-2", name: "Offline Node", approved: true, model_proxy: true, online: false, groups: [] },
    ],
    multiAgentConfig: {
      agents: [
        { id: "osd-expert", name: "OSD 专家", executor: "remote", runtime_ids: ["rt-1"], executor_id: "claude-local", skill_ids: [] },
        { id: "net-expert", name: "网络专家", executor: "builtin", model_group: "fast-group", skill_ids: [] },
        { id: "off-expert", name: "离线专家", executor: "remote", runtime_ids: ["rt-2"], executor_id: "cli", skill_ids: [] },
      ],
      skills: [],
      bindings: [],
      squads: [],
    },
  });
  return { app, get, notifications };
}

(async function run() {
  const { app, get, notifications } = createHarness();

  // 2. Expert list renders quick "创建 Skill" button ONLY for remote experts.
  app.renderMultiAgentExpertList();
  const osdRowText = JSON.stringify(get("ma-agent-list").children[0]);
  const builtinRowText = JSON.stringify(get("ma-agent-list").children[1]);
  assert.ok(osdRowText.includes("创建 Skill"), "remote expert row should include 创建 Skill action");
  assert.ok(!builtinRowText.includes("创建 Skill"), "builtin expert row must NOT include 创建 Skill action");

  // 3. openSkillCreationForAgent selects expert, checks auto-publish, sets share_mode=global, populates ONLY remote executor labels.
  app.openSkillCreationForAgent("osd-expert");
  assert.equal(get("ma-skill-design-creator-agent").options.length, 2, "only 2 remote experts (no builtin, no Manager default)");
  const osdOpt = get("ma-skill-design-creator-agent").options.find(o => o.value === "osd-expert");
  assert.ok(osdOpt.textContent.includes("远程:claude-local") && osdOpt.textContent.includes("在线 1/1"), `unexpected osd opt label: ${osdOpt.textContent}`);
  const offOpt = get("ma-skill-design-creator-agent").options.find(o => o.value === "off-expert");
  assert.ok(offOpt.textContent.includes("当前无可用在线节点"), `unexpected offline opt label: ${offOpt.textContent}`);
  assert.equal(get("ma-skill-design-creator-agent").options.some(o => o.value === "net-expert"), false, "builtin expert must be excluded");
  assert.equal(get("ma-skill-design-creator-agent").value, "osd-expert");
  assert.equal(get("ma-skill-design-auto-publish").checked, true);
  assert.equal(get("ma-skill-design-share-mode").value, "global");
  assert.equal(get("ma-skill-design-share-mode").disabled, false);
  assert.equal(get("ma-skill-design-generate").disabled, false);
  assert.ok(get("ma-skill-design-generate").textContent.includes("由专家生成并发布共享 Skill"));
  assert.ok(get("ma-skill-design-creator-hint").textContent.includes("Storage Node"));
  assert.equal(get("ma-skill-design-no-remote-actions").hidden, true);

  // 4. Payload construction for global and selected share modes.
  let payload = app.collectMultiAgentDesignAdvancedOptions("skill");
  assert.equal(payload.creator_agent_id, "osd-expert");
  assert.equal(payload.auto_publish, true);
  assert.equal(payload.share_mode, "global");

  get("ma-skill-design-share-mode").value = "selected";
  app.renderMultiAgentSkillAgentCheckboxes("");
  get("ma-skill-agents").options[1].selected = true;
  payload = app.collectMultiAgentDesignAdvancedOptions("skill");
  assert.equal(payload.share_mode, "selected");
  assert.deepEqual(Array.from(payload.share_agent_ids), ["net-expert"]);

  // Reset back to global for auto-publish flow.
  get("ma-skill-design-share-mode").value = "global";
  get("ma-skill-design-description").value = "沉淀慢盘通用排查技能";
  get("ma-skill-files").value = "{}";

  // 5. Auto-published response updates shared skill library, KPIs, badges, and form immediately.
  const publishedSkill = {
    id: "slow-disk-shared",
    name: "慢盘通用排查",
    description: "排查磁盘延迟",
    content: "步骤正文",
    files: { "references/check.md": "清单" },
    version: 1,
    status: "published",
    compatibility: "all",
    global_shared: true,
    source: { kind: "agent", agent_id: "osd-expert", agent_name: "OSD 专家", executor_id: "claude-local" },
  };
  let capturedReq = null;
  app.multiAgentRequest = async (ep, method, body) => {
    capturedReq = { ep, method, body };
    return {
      draft: { ...publishedSkill, assumptions: [], missing: [] },
      review: { approved: true, summary: "审核通过", issues: [] },
      rounds: [{ round: 1, review: { approved: true, summary: "审核通过", issues: [] } }],
      stop_reason: "approved",
      creator_agent_id: "osd-expert",
      creator_agent_name: "OSD 专家",
      creator_executor: "remote:Storage Node/claude-local",
      published: true,
      global_shared: true,
      saved_skill: publishedSkill,
      shared_agent_ids: ["osd-expert", "net-expert"],
    };
  };
  await app.generateMultiAgentSkillDraft();
  assert.equal(capturedReq.ep, "config/skill-design");
  assert.equal(capturedReq.body.creator_agent_id, "osd-expert");
  assert.equal(capturedReq.body.auto_publish, true);
  assert.equal(app.multiAgentConfig.skills.length, 1);
  assert.equal(get("ma-skill-id").value, "slow-disk-shared");
  assert.equal(get("ma-skill-id").disabled, true);
  assert.equal(get("ma-skill-global-shared").checked, true);
  assert.equal(get("ma-skill-design-apply").disabled, true, "apply button stays disabled once already published");
  assert.ok(get("ma-skill-design-status").textContent.includes("已由「OSD 专家」生成并发布至共享技能库"));
  assert.equal(notifications.length, 1);
  assert.ok(app.multiAgentConfig.agents.find(a => a.id === "net-expert").skill_ids.includes("slow-disk-shared"));

  // Skill library renders 全员共享 & 专家:OSD 专家/claude-local badges & counts global_shared in coverage.
  get("ma-skill-status-filter").value = "all";
  get("ma-skill-compat-filter").value = "any";
  get("ma-skill-search").value = "";
  app.renderMultiAgentSkills();
  const cardJSON = JSON.stringify(get("ma-skill-list").children[0]);
  assert.ok(cardJSON.includes("全员共享"), "expected 全员共享 badge");
  assert.ok(cardJSON.includes("专家:OSD 专家/claude-local"), "expected expert provenance badge");
  assert.ok(cardJSON.includes("全员默认共享（所有兼容智能体可用）"), "expected global share description");
  assert.equal(get("ma-skill-kpi-coverage").textContent, "1 / 1 项");

  // 6. saveMultiAgentSkill preserves source provenance and global_shared flag.
  get("ma-skill-name").value = "慢盘通用排查（修订）";
  await app.saveMultiAgentSkill();
  const savedAfterEdit = app.multiAgentConfig.skills.find(s => s.id === "slow-disk-shared");
  assert.equal(savedAfterEdit.global_shared, true);
  assert.equal(savedAfterEdit.source.kind, "agent");
  assert.equal(savedAfterEdit.source.agent_id, "osd-expert");

  // 7. Switching to blank editMultiAgentSkill auto-selects online remote expert and resets auto-publish.
  app.editMultiAgentSkill("");
  assert.equal(get("ma-skill-design-creator-agent").value, "osd-expert", "blank create should auto-select first online remote expert");
  assert.equal(get("ma-skill-design-auto-publish").checked, false);
  assert.equal(get("ma-skill-global-shared").checked, false);

  // 8. When only builtin experts exist, selector is disabled, generate button is disabled, and guidance actions are shown.
  app.multiAgentConfig.agents = [
    { id: "net-expert", name: "网络专家", executor: "builtin", model_group: "fast-group", skill_ids: [] },
  ];
  app.editMultiAgentSkill("");
  assert.equal(get("ma-skill-design-creator-agent").value, "");
  assert.equal(get("ma-skill-design-creator-agent").disabled, true);
  assert.equal(get("ma-skill-design-generate").disabled, true);
  assert.equal(get("ma-skill-design-no-remote-actions").hidden, false);
  assert.ok(get("ma-skill-design-creator-hint").textContent.includes("已移除内置 Manager"));

  // Fail-fast guard prevents calling config/skill-design without a remote expert.
  let calledAPI = false;
  app.multiAgentRequest = async () => { calledAPI = true; };
  get("ma-skill-design-description").value = "测试拦截";
  get("ma-skill-files").value = "{}";
  await app.generateMultiAgentSkillDraft();
  assert.equal(calledAPI, false, "must not call config/skill-design when no remote expert is selected");

  console.log("✔ test_expert_skill_creation.js passed");
})();
