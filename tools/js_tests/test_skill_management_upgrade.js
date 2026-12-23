const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const multiAgentSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");
const squadsSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/squads.js"), "utf8");

function assertHtmlContains(id) {
  assert.ok(html.includes(`id="${id}"`), `index.html missing #${id}`);
}

// 1. DOM contract check for new Skill Workbench & modals
for (const id of [
  "ma-skill-search",
  "ma-skill-status-filter",
  "ma-skill-status",
  "ma-skill-compatibility",
  "ma-skill-always-apply",
  "ma-skill-tags",
  "ma-skill-components",
  "ma-skill-keywords",
  "ma-skill-requires-bins",
  "ma-skill-file-workbench",
  "ma-skill-file-tree",
  "ma-skill-active-file-editor",
  "ma-skill-files",
  "ma-skill-agents",
  "ma-skill-check-result",
  "modal-skill-revisions",
  "modal-skill-import",
  "modal-runtime-skill-import",
  "btn-distill-skill-from-job",
  "ma-squad-skills-checkboxes",
  "ma-squad-skills",
]) {
  assertHtmlContains(id);
}

function createHarness() {
  const elements = new Map();
  const makeEl = (tag = "div", id = "") => {
    const e = {
      id,
      tagName: tag.toUpperCase(),
      value: "",
      textContent: "",
      hidden: false,
      disabled: false,
      checked: false,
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
    };
    return e;
  };
  const get = id => {
    if (!elements.has(id)) elements.set(id, makeEl(id === "ma-skill-agents" || id === "ma-squad-skills" || id === "ma-runtime-skill-select" ? "select" : "div", id));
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
    URL: { createObjectURL: () => "blob:test" },
    FormData: class FormData {
      constructor() { this.entries = []; }
      append(k, v) { this.entries.push([k, v]); }
    },
    AbortController,
    setTimeout: (fn, ms) => (ms >= 1000 ? 123 : fn()),
    clearTimeout: () => {},
    console,
    JSON,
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
    encodeURIComponent,
  };
  sandbox.window = sandbox;
  sandbox.window.document = sandbox.document;
  vm.createContext(sandbox);
  vm.runInContext(multiAgentSrc, sandbox);
  vm.runInContext(squadsSrc, sandbox);
  app.multiAgentConfig = {
    agents: [
      { id: "sre", name: "SRE", executor: "builtin", skill_ids: ["osd-lat"] },
      { id: "osd", name: "OSD", executor: "remote", skill_ids: [] },
    ],
    skills: [
      {
        id: "osd-lat",
        name: "OSD Latency",
        description: "Slow request triage",
        content: "# Steps\nCheck disk.",
        files: { "references/check.md": "initial ref" },
        version: 2,
        status: "published",
        compatibility: "all",
        always_apply: true,
        tags: ["storage"],
        components: ["osd"],
      },
      {
        id: "net-draft",
        name: "Network Draft",
        description: "Draft net skill",
        content: "Check MTU",
        status: "draft",
        compatibility: "remote",
        tags: ["network"],
        components: ["network"],
      },
    ],
    squads: [],
    bindings: [],
  };
  app.multiAgentSkillTelemetry = {
    "osd-lat": { injected_count: 5, activated_count: 3 },
  };
  return { app, get };
}

(async function run() {
  const { app, get } = createHarness();

  // 2. Filtering & telemetry badges in renderMultiAgentSkills
  get("ma-skill-status-filter").value = "all";
  get("ma-skill-search").value = "";
  app.renderMultiAgentSkills();
  assert.equal(get("ma-skill-list").children.length, 2, "expected 2 skill cards");

  const cardText = JSON.stringify(get("ma-skill-list").children[0]);
  assert.ok(cardText.includes("v2"), "version badge missing");
  assert.ok(cardText.includes("Always Apply"), "always_apply badge missing");
  assert.ok(cardText.includes("下发 5 · 激活 3"), "telemetry badge missing");

  get("ma-skill-status-filter").value = "draft";
  app.renderMultiAgentSkills();
  assert.equal(get("ma-skill-list").children.length, 1, "draft filter should leave 1 card");

  get("ma-skill-status-filter").value = "all";
  get("ma-skill-search").value = "storage";
  app.renderMultiAgentSkills();
  assert.equal(get("ma-skill-list").children.length, 1, "tag search should match osd-lat");

  // 3. Visual File-Tree Workbench bidirectional sync with #ma-skill-files
  app.editMultiAgentSkill("osd-lat");
  assert.equal(get("ma-skill-status").value, "published");
  assert.equal(get("ma-skill-always-apply").checked, true);
  assert.equal(get("ma-skill-tags").value, "storage");
  assert.equal(get("ma-skill-components").value, "osd");
  assert.equal(get("ma-skill-file-tree").children.length, 2, "tree should list SKILL.md + references/check.md");

  await app.addSkillWorkbenchFile("scripts/probe.sh");
  assert.equal(get("ma-skill-file-tree").children.length, 3, "tree should include new script");
  get("ma-skill-active-file-editor").value = "#!/bin/sh\necho hi";
  app.onSkillWorkbenchEditorInput();
  const syncedFiles = JSON.parse(get("ma-skill-files").value);
  assert.equal(syncedFiles["scripts/probe.sh"], "#!/bin/sh\necho hi", "workbench must sync edits back to #ma-skill-files");

  app.deleteSkillWorkbenchFile();
  const afterDelFiles = JSON.parse(get("ma-skill-files").value);
  assert.equal("scripts/probe.sh" in afterDelFiles, false, "delete should remove from #ma-skill-files");

  // 4. Save preserves metadata fields
  app.publishMultiAgentConfig = async () => { app.multiAgentConfigDirty = false; };
  get("ma-skill-compatibility").value = "remote";
  get("ma-skill-keywords").value = "slow op, heartbeat";
  get("ma-skill-requires-bins").value = "python3, jq";
  await app.saveMultiAgentSkill();
  const updated = app.multiAgentConfig.skills.find(s => s.id === "osd-lat");
  assert.equal(updated.compatibility, "remote");
  assert.deepEqual(Array.from(updated.keywords), ["slow op", "heartbeat"]);
  assert.deepEqual(Array.from(updated.requires_bins), ["python3", "jq"]);

  // 5. Revision list & rollback
  let rolledTo = null;
  app.multiAgentRequest = async (ep, method, body) => {
    if (ep === "skills/osd-lat/revisions" && method === "GET") {
      return [
        { version: 2, content_sha256: "bbbbbbbbbbbb", changed_by: "admin", change_note: "v2" },
        { version: 1, content_sha256: "aaaaaaaaaaaa", changed_by: "admin", change_note: "v1" },
      ];
    }
    if (ep === "skills/osd-lat/rollback" && method === "POST") {
      rolledTo = body.version;
      return { skill: { ...updated, version: 3 } };
    }
    if (ep === "runtimes" && method === "GET") {
      return [{ id: "rt-1", name: "Node 1", online: true }];
    }
    if (ep === "runtimes/rt-1/skills" && method === "GET") {
      return { skills: [{ id: "local-sk", name: "Local Sk", source_root: "/home/u/.claude/skills", file_count: 2, content_sha256: "1234567890abcdef", sync_status: "modified" }] };
    }
    if (ep === "runtimes/rt-1/skills/import" && method === "POST") {
      return { message: "queued sync" };
    }
    if (ep === "jobs/job-1/distill-skill" && method === "POST") {
      distillBody = body;
      return {
        draft: { id: "distilled-osd", name: "Distilled OSD", description: "desc", content: "steps", files: {} },
        review: { approved: true, summary: "ok", issues: [] },
        rounds: [{ round: 1, review: { approved: true, summary: "ok", issues: [] } }],
      };
    }
    return {};
  };
  let distillBody = null;

  await app.openSkillRevisionsModal("osd-lat");
  assert.equal(get("ma-skill-revisions-list").children.length, 2);
  await app.rollbackSkillVersion("osd-lat", 1);
  assert.equal(rolledTo, 1);

  // 6. Runtime discovered skill scan & re-sync
  await app.openRuntimeSkillImportModal();
  assert.equal(get("ma-runtime-skill-list").children.length, 1);
  assert.ok(JSON.stringify(get("ma-runtime-skill-list").children[0]).includes("本地已更新"));
  await app.importRuntimeSkill("rt-1", "local-sk", "/home/u/.claude/skills");
  assert.ok(get("ma-runtime-skill-status").textContent.includes("queued sync"));

  // 7. Distillation from job requires a remote expert and sends creator_agent_id
  app.renderSkillDesignPreviewPanels = () => {};
  app.resetMultiAgentDesignProcess = () => {};
  app.renderMultiAgentDesignLiveProgress = () => {};
  app.populateMultiAgentDesignAdvancedOptions = () => {};
  get("ma-skill-design-creator-agent").value = "";
  await app.distillSkillFromJob("job-1");
  assert.equal(distillBody, null, "must not call distill-skill API without remote expert");
  assert.ok(get("ma-skill-design-status").textContent.includes("已移除内置 Manager"));

  app.multiAgentConfig.agents.push({ id: "remote-sre", name: "Remote SRE", executor: "remote", runtime_ids: ["rt-1"], executor_id: "claude-local" });
  get("ma-skill-design-creator-agent").value = "remote-sre";
  app.populateMultiAgentDesignAdvancedOptions = () => {
    get("ma-skill-design-creator-agent").value = "remote-sre";
  };
  await app.distillSkillFromJob("job-1");
  assert.equal(distillBody?.creator_agent_id, "remote-sre", "distill-skill must send creator_agent_id");
  assert.equal(app.multiAgentSkillDesignResult?.draft?.id, "distilled-osd");
  assert.equal(get("ma-skill-design-preview").hidden, false);
  assert.equal(get("ma-skill-design-apply").disabled, false);

  // 8. Squad-level skill_ids editing & save
  await app.editAgentSquad("");
  assert.equal(get("ma-squad-skills").options.length, 2);
  get("ma-squad-skills").options[0].selected = true;
  get("ma-squad-name").value = "Storage Squad";
  get("ma-squad-leader").value = "sre";
  app.renderAgentSquads = () => {};
  await app.saveAgentSquad();
  assert.deepEqual(Array.from(app.multiAgentConfig.squads[0].skill_ids), ["osd-lat"]);

  console.log("PASS: test_skill_management_upgrade.js");
})();
