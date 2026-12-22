require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
for (const id of [
  "ma-squad-enable-incremental-review",
  "ma-squad-enable-early-stop",
  "ma-squad-enable-fast-path-solo",
  "ma-squad-enable-template-reuse",
  "ma-squad-max-concurrent-members",
  "ma-squad-max-concurrent-jobs",
  "ma-max-concurrent-autopilot-runs"
]) {
  const occurrences = html.split(`id="${id}"`).length - 1;
  assert.strictEqual(occurrences, 1, `元素 id="${id}" 应在 HTML 中恰好出现 1 次，实际 ${occurrences} 次`);
}

class Element {
  constructor(tag = "div") {
    this.tag = tag;
    this.value = "";
    this.checked = false;
    this.textContent = "";
    this.style = {};
    this.children = [];
    this.selectedOptions = [];
    this.options = [];
    this.hidden = false;
  }
  replaceChildren(...nodes) { this.children = [...nodes]; this.options = [...nodes]; }
  append(...nodes) { this.children.push(...nodes); this.options.push(...nodes); }
  focus() {}
}

const elements = new Map();
for (const m of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
  const e = new Element(m[1]);
  e.id = m[2];
  elements.set(m[2], e);
}
const get = id => elements.get(id) || null;
const ctx = {
  window: { app: {}, location: { origin: "https://analyzer.local" } },
  document: {
    getElementById: get,
    createElement: tag => new Element(tag),
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {}
  },
  console,
  setTimeout,
  clearTimeout
};
vm.createContext(ctx);
vm.runInContext(
  fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/squads.js"), "utf8"),
  ctx
);
const app = ctx.window.app;
app.openModal = () => {};
app.closeAgentSquadEditor = () => {};
app.renderAgentSquads = () => {};
app.publishMultiAgentConfig = async () => { app.multiAgentConfigDirty = false; };
app.multiAgentConfig = {
  agents: [{ id: "lead", name: "Leader", instructions: "lead", executor: "builtin" }],
  squads: [{
    id: "sq1",
    name: "Test Squad",
    leader_agent_id: "lead",
    member_ids: ["lead"],
    scheduling_policy: {
      enable_incremental_review: true,
      enable_early_stop: true,
      enable_fast_path_solo: false,
      enable_template_reuse: true
    },
    max_concurrent_members: 3,
    max_concurrent_jobs: 2
  }]
};

(async () => {
  await app.editAgentSquad("sq1");
  assert.strictEqual(get("ma-squad-enable-incremental-review").checked, true);
  assert.strictEqual(get("ma-squad-enable-early-stop").checked, true);
  assert.strictEqual(get("ma-squad-enable-fast-path-solo").checked, false);
  assert.strictEqual(get("ma-squad-enable-template-reuse").checked, true);
  assert.strictEqual(Number(get("ma-squad-max-concurrent-members").value), 3);
  assert.strictEqual(Number(get("ma-squad-max-concurrent-jobs").value), 2);

  get("ma-squad-enable-fast-path-solo").checked = true;
  get("ma-squad-max-concurrent-members").value = "5";
  get("ma-squad-max-concurrent-jobs").value = "4";
  get("ma-squad-member-picker").selectedOptions = [{ value: "lead" }];
  await app.saveAgentSquad();
  const saved = app.multiAgentConfig.squads[0];
  assert.strictEqual(saved.scheduling_policy.enable_fast_path_solo, true);
  assert.strictEqual(saved.max_concurrent_members, 5);
  assert.strictEqual(saved.max_concurrent_jobs, 4);
  console.log("Scheduling policy UI checks passed!");
})().catch(err => {
  console.error(err);
  process.exit(1);
});
