const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const multiAgentSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");
const squadsSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/squads.js"), "utf8");

// 1. HTML structural assertions: distill button MUST be outside #ma-squad-drawer-triggers
const drawerIdx = html.indexOf('id="ma-squad-drawer-triggers"');
const distillIdx = html.indexOf('id="btn-distill-skill-from-job"');
assert.ok(drawerIdx > 0 && distillIdx > 0 && distillIdx < drawerIdx,
  "btn-distill-skill-from-job must sit outside hidden #ma-squad-drawer-triggers so standard/solo jobs display it");

for (const id of [
  "ma-skill-count",
  "ma-skill-kpi-ribbon",
  "ma-skill-kpi-total",
  "ma-skill-kpi-status",
  "ma-skill-kpi-telemetry",
  "ma-skill-kpi-coverage",
  "ma-skill-compat-filter",
  "ma-skill-advanced-meta",
  "ma-skill-requires-tools",
  "ma-skill-raw-fields-wrap",
  "ma-skill-active-file-stats",
  "ma-skill-import-tab-zip",
  "ma-skill-import-tab-url",
  "ma-skill-zip-dropzone",
  "ma-skill-import-check-result",
  "ma-runtime-skill-sync-banner",
  "ma-binding-skills-checkboxes",
  "ma-binding-skills",
  "ma-squad-task-skills-wrap",
  "ma-squad-task-extra-skills",
  "ma-diag-extra-skills",
]) {
  assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
}
assert.ok(/id="ma-skill-raw-fields-wrap"[^>]*hidden/.test(html),
  "#ma-skill-raw-fields-wrap must be hidden by default to prevent duplicate editors");

function createHarness() {
  const elements = new Map();
  const makeEl = (tag = "div", id = "") => ({
    id,
    tagName: tag.toUpperCase(),
    value: "",
    textContent: "",
    hidden: false,
    disabled: false,
    checked: false,
    open: false,
    className: "",
    style: {},
    children: [],
    options: [],
    attributes: {},
    dataset: {},
    classList: {
      _set: new Set(),
      add(c) { this._set.add(c); },
      remove(c) { this._set.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (this._set.has(c)) this._set.delete(c); else this._set.add(c);
        } else if (force) this._set.add(c);
        else this._set.delete(c);
      },
      contains(c) { return this._set.has(c); },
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
    remove() {},
  });
  const selectIDs = new Set([
    "ma-skill-agents", "ma-squad-skills", "ma-runtime-skill-select",
    "ma-binding-skills", "ma-squad-task-extra-skills", "ma-diag-extra-skills",
    "ma-skill-status-filter", "ma-skill-compat-filter", "ma-binding-agent",
    "ma-binding-fallback", "ma-binding-mode", "ma-squad-task-squad", "ma-squad-task-archive",
  ]);
  const get = id => {
    if (!elements.has(id)) elements.set(id, makeEl(selectIDs.has(id) ? "select" : "div", id));
    return elements.get(id);
  };

  const app = {
    currentUser: { username: "admin", role: "admin" },
    hasPermission: () => true,
    openModal: () => {},
    closeModal: () => {},
  };
  const sandbox = {
    app,
    window: {},
    document: {
      getElementById: get,
      createElement: tag => makeEl(tag),
      querySelectorAll: () => [],
      body: makeEl("body"),
    },
    setTimeout: () => 123,
    clearTimeout: () => {},
    console, JSON, Set, Map, Array, Object, String, Boolean, Number, RegExp, Error, Promise, encodeURIComponent,
  };
  sandbox.window = sandbox;
  sandbox.window.document = sandbox.document;
  vm.createContext(sandbox);
  vm.runInContext(multiAgentSrc, sandbox);
  vm.runInContext(squadsSrc, sandbox);

  app.multiAgentConfig = {
    agents: [
      { id: "sre", name: "SRE", executor: "builtin", skill_ids: ["s1"] },
      { id: "osd", name: "OSD", executor: "remote", skill_ids: [] },
    ],
    squads: [
      { id: "sq1", name: "Storage Sq", leader_agent_id: "sre", member_ids: ["sre", "osd"], workflow_type: "generic", skill_ids: ["s2"] },
    ],
    bindings: [
      { component: "osd", agent_id: "osd", file_access: { mode: "legacy", include: [], exclude: [] }, skill_ids: ["s2"] },
    ],
    skills: [
      { id: "s1", name: "Skill 1", description: "d1", content: "line1\nline2", status: "published", compatibility: "builtin", version: 2, requires_tools: ["search_logs"] },
      { id: "s2", name: "Skill 2", description: "d2", content: "body", status: "draft", compatibility: "remote", version: 1 },
      { id: "s3", name: "Skill 3", description: "d3", content: "old", status: "deprecated", compatibility: "all", version: 1 },
    ],
  };
  app.multiAgentSkillTelemetry = {
    s1: { injected_count: 10, activated_count: 4 },
    s2: { injected_count: 2, activated_count: 1 },
  };
  return { app, get };
}

(async function run() {
  const { app, get } = createHarness();

  // 2. KPI ribbon, count badge, compatibility filter & multi-level share summary
  get("ma-skill-status-filter").value = "all";
  get("ma-skill-compat-filter").value = "any";
  app.renderMultiAgentSkills();
  assert.equal(get("ma-skill-count").textContent, "3");
  assert.equal(get("ma-skill-kpi-total").textContent, "3");
  assert.equal(get("ma-skill-kpi-status").textContent, "1 / 1 / 1");
  assert.equal(get("ma-skill-kpi-telemetry").textContent, "12 / 5");
  assert.equal(get("ma-skill-kpi-coverage").textContent, "2 / 3 项");
  const s2Text = JSON.stringify(get("ma-skill-list").children[1]);
  assert.ok(s2Text.includes("小队：Storage Sq") && s2Text.includes("组件：osd"), "skill card must show squad and binding shares");

  get("ma-skill-compat-filter").value = "remote";
  app.renderMultiAgentSkills();
  assert.equal(get("ma-skill-list").children.length, 1, "compat filter remote should leave s2 only");

  // 3. Top-level skills tab load auto-refreshes telemetry; legacy admin tab call forwards to switchTab("skills")
  let telCalled = false;
  let switchedTab = "";
  app.refreshSkillTelemetry = () => { telCalled = true; };
  app.ensureMultiAgentConfig = async () => app.multiAgentConfig;
  app.switchTab = t => { switchedTab = t; };
  app.switchMultiAgentAdminTab("skills");
  assert.equal(switchedTab, "skills", "legacy switchMultiAgentAdminTab('skills') should redirect to top-level skills tab");
  await app.loadSkillsTab();
  assert.equal(telCalled, true, "loading top-level skills tab should refresh telemetry");

  // 4. Editor de-dup, advanced meta auto-open, template files, stats, requires_tools
  app.editMultiAgentSkill("s1");
  assert.equal(get("ma-skill-raw-fields-wrap").hidden, true, "raw fields must stay hidden by default");
  assert.equal(get("ma-skill-advanced-meta").open, true, "advanced meta should auto-open when requires_tools is set");
  assert.equal(get("ma-skill-requires-tools").value, "search_logs");
  assert.ok(get("ma-skill-active-file-stats").textContent.includes("2 行"), "file stats should reflect 2 lines");

  app.toggleSkillRawJSON();
  assert.equal(get("ma-skill-raw-fields-wrap").hidden, false);
  app.toggleSkillRawJSON();
  assert.equal(get("ma-skill-raw-fields-wrap").hidden, true);

  app.addSkillTemplateFile("reference");
  app.addSkillTemplateFile("script");
  const tplFiles = JSON.parse(get("ma-skill-files").value);
  assert.ok("references/checklist.md" in tplFiles && "scripts/analyze.sh" in tplFiles, "template helpers should create starter files");

  app.publishMultiAgentConfig = async () => { app.multiAgentConfigDirty = false; };
  get("ma-skill-requires-tools").value = "search_logs, read_skill";
  await app.saveMultiAgentSkill();
  assert.deepEqual(Array.from(app.multiAgentConfig.skills.find(x => x.id === "s1").requires_tools), ["search_logs", "read_skill"]);

  // 5. Revision inline diff & confirmModal rollback
  let confirmCount = 0;
  app.confirmModal = async () => { confirmCount++; return false; };
  app.multiAgentRequest = async (ep, method) => {
    if (ep === "skills/s1/revisions" && method === "GET") {
      return [
        { version: 2, content_sha256: "bbbbbbbbbbbb", changed_by: "admin", change_note: "v2", skill: { content: "line1\nline2-new" } },
        { version: 1, content_sha256: "aaaaaaaaaaaa", changed_by: "admin", change_note: "v1", skill: { content: "line1\nline2-old" } },
      ];
    }
    if (ep === "runtimes/rt-1/skills" && method === "GET") {
      return {
        skills: [{ id: "local-1", name: "Local 1", source_root: "/r", file_count: 1, content_sha256: "1234567890", sync_status: "new" }],
        sync_req: { skill_id: "local-1" },
      };
    }
    return {};
  };
  await app.openSkillRevisionsModal("s1");
  const oldRevItem = get("ma-skill-revisions-list").children[1];
  const diffBtn = oldRevItem.children[0].children[1].children[0];
  const diffBox = oldRevItem.children[2];
  assert.equal(diffBox.hidden, true);
  diffBtn.click();
  assert.equal(diffBox.hidden, false);
  assert.ok(diffBox.textContent.includes("- line2-old") && diffBox.textContent.includes("+ line2-new"), "inline diff should show line delta");
  await app.rollbackSkillVersion("s1", 1);
  assert.equal(confirmCount, 1, "rollback must ask confirmModal before mutating");

  // 6. Import modal segmented tab switching & dropzone label
  app.openSkillImportModal();
  assert.equal(get("ma-skill-import-pane-zip").hidden, false);
  assert.equal(get("ma-skill-import-pane-url").hidden, true);
  app.switchSkillImportTab("url");
  assert.equal(get("ma-skill-import-pane-zip").hidden, true);
  assert.equal(get("ma-skill-import-pane-url").hidden, false);
  app.onSkillImportFileChange({ files: [{ name: "demo.zip", size: 42 }] });
  assert.ok(get("ma-skill-import-zip-label").textContent.includes("demo.zip"));

  // 7. Runtime sync banner rendering
  get("ma-runtime-skill-select").value = "rt-1";
  await app.loadRuntimeDiscoveredSkills();
  assert.equal(get("ma-runtime-skill-sync-banner").hidden, false);
  assert.ok(get("ma-runtime-skill-sync-banner").textContent.includes("local-1"));

  // 8. Binding editor skill_ids save/load
  app.onMultiAgentBindingModeChange = () => {};
  app.renderMultiAgentConfig = () => {};
  app.editMultiAgentBinding(0);
  assert.equal(get("ma-binding-skills").options.length, 3);
  get("ma-binding-skills").options[0].selected = true;
  get("ma-binding-component").value = "osd";
  get("ma-binding-agent").value = "osd";
  get("ma-binding-fallback").value = "sre";
  get("ma-binding-mode").value = "legacy";
  await app.saveMultiAgentBinding();
  assert.deepEqual(Array.from(app.multiAgentConfig.bindings[0].skill_ids), ["s1", "s2"]);

  // 9. Squad task create sends extra_skill_ids
  let sentBody = null;
  app.multiAgentConfigDirty = false;
  app.populateSquadTaskArchives = async () => {};
  app.onSquadTaskSquadChange = () => {};
  app.onSquadTaskInput = () => {};
  app.loadSquadTasks = async () => {};
  app.openSquadWorkbench = async () => {};
  app.multiAgentRequest = async (_ep, _m, body) => { sentBody = body; return { id: "job-99" }; };
  await app.openCreateSquadTaskModal("sq1");
  get("ma-squad-task-squad").value = "sq1";
  get("ma-squad-task-archive").value = "arc-1";
  get("ma-squad-task-title").value = "Test extra skills";
  get("ma-squad-task-extra-skills").options[0].selected = true;
  await app.createSquadTask();
  assert.deepEqual(Array.from(sentBody.extra_skill_ids), ["s1"]);

  console.log("PASS: test_skill_ui_ux_polish.js");
})();
