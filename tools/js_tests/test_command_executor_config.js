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

(function run() {
  const { app, get } = setupApp();
  app.currentUser = { username: "admin", role: "admin" };
  app.clientUpgradeEligible = () => false;
  app.clientUpgradeDescription = () => "v1.1.6";
  app.getRuntimeGroups = rt => rt.groups || [];
  app.formatBytes = b => `${b}B`;
  app.multiAgentRequest = async () => ({});

  const agent = {
    id: "custom-claude",
    name: "Custom Claude Wrapper",
    kind: "command",
    available: true,
    config: {
      command: "/opt/bin/claude-wrap",
      preset: "claude",
      input_mode: "prompt_stdin",
      output_format: "claude_stream",
      result_field: "data.answer",
      trace_format: "claude",
      session_mode: "capture",
      session_id_field: "session_id",
      args: ["-p"],
      resume_args: ["--resume", "{session_id}"],
      stateless_args: ["--no-session-persistence"],
      cleanup_args: ["delete", "{session_id}"],
      version_args: ["--version"],
      skill_dirs: [".claude/skills"],
      fatal_error_patterns: ["usage limit"],
      config_hash: "cmdext001",
      remote_config_policy: "full"
    }
  };

  app.multiAgentRuntimes = [{
    id: "rt-cmd-1",
    name: "node-cmd",
    approved: true,
    online: true,
    remote_config_policy: "full",
    last_seen: new Date().toISOString(),
    agents: [agent]
  }];

  // 1. View mode renders command extension metadata and arg pills.
  app.openRuntimeExecutorDrawer("rt-cmd-1", "custom-claude");
  const viewText = get("ma-executor-drawer-body").textContent;
  for (const token of [
    "claude",
    "claude_stream",
    "data.answer",
    "capture",
    "session_id",
    "--no-session-persistence",
    "delete",
    "--version",
    ".claude/skills",
    "usage limit"
  ]) {
    assert(viewText.includes(token), `expected view mode to render ${token}`);
  }

  // 2. Draft populates all 11 new fields cleanly.
  const draft = app._buildExecutorEditDraft(agent, "full");
  assert.strictEqual(draft.preset, "claude");
  assert.strictEqual(draft.output_format, "claude_stream");
  assert.strictEqual(draft.result_field, "data.answer");
  assert.strictEqual(draft.trace_format, "claude");
  assert.strictEqual(draft.session_mode, "capture");
  assert.strictEqual(draft.session_id_field, "session_id");
  assert.strictEqual(draft.statelessArgsText, "--no-session-persistence");
  assert.strictEqual(draft.cleanupArgsText, "delete\n{session_id}");
  assert.strictEqual(draft.versionArgsText, "--version");
  assert.strictEqual(draft.skillDirsText, ".claude/skills");
  assert.strictEqual(draft.fatalPatternsText, "usage limit");

  // 3. Patch & diffLines emit all 11 modified extension fields.
  draft.preset = "codex";
  draft.input_mode = "agy_stream";
  draft.output_format = "codex_jsonl";
  draft.result_field = "item.text";
  draft.trace_format = "json_lines";
  draft.session_mode = "always";
  draft.session_id_field = "thread_id";
  draft.statelessArgsText = "exec\n--ephemeral";
  draft.cleanupArgsText = "rm\n{session_id}";
  draft.versionArgsText = "-V";
  draft.skillDirsText = ".agents/skills\n.custom/skills";
  draft.fatalPatternsText = "quota exceeded\nrate limit";

  const built = app.buildRuntimeExecutorPatch(agent, draft, "full");
  assert.strictEqual(built.isEmpty, false, "expected non-empty patch");
  assert.strictEqual(built.patch.preset, "codex");
  assert.strictEqual(built.patch.input_mode, "agy_stream");
  assert.strictEqual(built.patch.output_format, "codex_jsonl");
  assert.strictEqual(built.patch.result_field, "item.text");
  assert.strictEqual(built.patch.trace_format, "json_lines");
  assert.strictEqual(built.patch.session_mode, "always");
  assert.strictEqual(built.patch.session_id_field, "thread_id");
  assert.strictEqual(JSON.stringify(built.patch.stateless_args), JSON.stringify(["exec", "--ephemeral"]));
  assert.strictEqual(JSON.stringify(built.patch.cleanup_args), JSON.stringify(["rm", "{session_id}"]));
  assert.strictEqual(JSON.stringify(built.patch.version_args), JSON.stringify(["-V"]));
  assert.strictEqual(JSON.stringify(built.patch.skill_dirs), JSON.stringify([".agents/skills", ".custom/skills"]));
  assert.strictEqual(JSON.stringify(built.patch.fatal_error_patterns), JSON.stringify(["quota exceeded", "rate limit"]));
  assert(built.diffLines.length >= 12, `expected >=12 diff lines, got ${built.diffLines.length}`);

  // 4. Edit form renders inputs/selects for command extension fields.
  app._executorDrawerState.editing = true;
  app._executorEditDraft = app._buildExecutorEditDraft(agent, "full");
  app.renderRuntimeExecutorDrawer();
  const editText = get("ma-executor-drawer-body").textContent;
  assert(editText.includes("agy_stream"), "expected agy_stream option in edit form");
  assert(editText.includes("stdin_prompt_only"), "expected stdin_prompt_only option in edit form");
  assert(editText.includes("codex_jsonl"), "expected codex_jsonl option in edit form");
  assert(editText.includes("json_lines"), "expected json_lines option in edit form");

  // 5. Built-in executor patch omits command-only fields.
  const builtin = { id: "cx", name: "Codex", kind: "codex", available: true, config: { command: "codex" } };
  const builtinDraft = app._buildExecutorEditDraft(builtin, "full");
  builtinDraft.preset = "claude";
  builtinDraft.output_format = "text";
  const builtinBuilt = app.buildRuntimeExecutorPatch(builtin, builtinDraft, "full");
  assert.strictEqual(builtinBuilt.patch.preset, undefined, "non-command must not emit preset patch");
  assert.strictEqual(builtinBuilt.patch.output_format, undefined, "non-command must not emit output_format patch");

  console.log("✔ test_command_executor_config.js passed");
})();
