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
    available: false,
    health_error: "auth expired",
    config: {
      command: "/opt/bin/claude-wrap",
      preset: "claude",
      protocol: "stdio_rpc_v1",
      sandbox_mode: "workspace_ro_inputs",
      input_mode: "prompt_stdin",
      output_format: "claude_stream",
      result_field: "data.answer",
      delta_field: "delta.text",
      usage_input_field: "usage.input_tokens",
      usage_output_field: "usage.output_tokens",
      usage_cache_read_field: "usage.cache_read_input_tokens",
      cost_field: "total_cost_usd",
      trace_format: "claude",
      trace_type_field: "evt.type",
      trace_tool_field: "tool.name",
      trace_text_field: "delta.content",
      session_mode: "capture",
      session_id_field: "session_id",
      mcp_mode: "file_json",
      args: ["-p"],
      resume_args: ["--resume", "{session_id}"],
      stateless_args: ["--no-session-persistence"],
      model_args: ["--model", "{model}"],
      mcp_args: ["--mcp-config", "{mcp_config_file}"],
      system_args: ["--system-file", "{system_file}"],
      live_trace_args: ["--output-format", "stream-json"],
      quiet_args: ["--output-format", "json"],
      cleanup_args: ["delete", "{session_id}"],
      cleanup_ignore_patterns: ["Session not found:"],
      version_args: ["--version"],
      min_version: "2.1.0",
      health_args: ["auth", "status"],
      skill_dirs: [".claude/skills"],
      fatal_error_patterns: ["usage limit"],
      context_exceeded_patterns: ["context window exceeded"],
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

  // 1. View mode renders command extension metadata, health_error alert, and arg pills.
  app.openRuntimeExecutorDrawer("rt-cmd-1", "custom-claude");
  const viewText = get("ma-executor-drawer-body").textContent;
  for (const token of [
    "auth expired",
    "claude",
    "stdio_rpc_v1",
    "workspace_ro_inputs",
    "claude_stream",
    "data.answer",
    "delta.text",
    "usage.input_tokens",
    "total_cost_usd",
    "evt.type",
    "capture",
    "session_id",
    "file_json",
    "2.1.0",
    "status",
    "--no-session-persistence",
    "--mcp-config",
    "--system-file",
    "Session not found:",
    "delete",
    "--version",
    ".claude/skills",
    "usage limit",
    "context window exceeded"
  ]) {
    assert(viewText.includes(token), `expected view mode to render ${token}`);
  }

  // 2. Draft populates all extension fields cleanly.
  const draft = app._buildExecutorEditDraft(agent, "full");
  assert.strictEqual(draft.preset, "claude");
  assert.strictEqual(draft.protocol, "stdio_rpc_v1");
  assert.strictEqual(draft.sandbox_mode, "workspace_ro_inputs");
  assert.strictEqual(draft.output_format, "claude_stream");
  assert.strictEqual(draft.result_field, "data.answer");
  assert.strictEqual(draft.delta_field, "delta.text");
  assert.strictEqual(draft.usage_input_field, "usage.input_tokens");
  assert.strictEqual(draft.usage_output_field, "usage.output_tokens");
  assert.strictEqual(draft.usage_cache_read_field, "usage.cache_read_input_tokens");
  assert.strictEqual(draft.cost_field, "total_cost_usd");
  assert.strictEqual(draft.trace_format, "claude");
  assert.strictEqual(draft.trace_type_field, "evt.type");
  assert.strictEqual(draft.trace_tool_field, "tool.name");
  assert.strictEqual(draft.trace_text_field, "delta.content");
  assert.strictEqual(draft.session_mode, "capture");
  assert.strictEqual(draft.session_id_field, "session_id");
  assert.strictEqual(draft.mcp_mode, "file_json");
  assert.strictEqual(draft.min_version, "2.1.0");
  assert.strictEqual(draft.healthArgsText, "auth\nstatus");
  assert.strictEqual(draft.statelessArgsText, "--no-session-persistence");
  assert.strictEqual(draft.modelArgsText, "--model\n{model}");
  assert.strictEqual(draft.mcpArgsText, "--mcp-config\n{mcp_config_file}");
  assert.strictEqual(draft.systemArgsText, "--system-file\n{system_file}");
  assert.strictEqual(draft.liveTraceArgsText, "--output-format\nstream-json");
  assert.strictEqual(draft.quietArgsText, "--output-format\njson");
  assert.strictEqual(draft.cleanupArgsText, "delete\n{session_id}");
  assert.strictEqual(draft.cleanupIgnorePatternsText, "Session not found:");
  assert.strictEqual(draft.versionArgsText, "--version");
  assert.strictEqual(draft.skillDirsText, ".claude/skills");
  assert.strictEqual(draft.fatalPatternsText, "usage limit");
  assert.strictEqual(draft.contextExceededPatternsText, "context window exceeded");

  // 3. Patch & diffLines emit all modified extension fields.
  draft.preset = "codex";
  draft.protocol = "oneshot";
  draft.sandbox_mode = "workspace_strict";
  draft.input_mode = "agy_stream";
  draft.output_format = "codex_jsonl";
  draft.result_field = "item.text";
  draft.delta_field = "chunk.text";
  draft.usage_input_field = "tok.in";
  draft.usage_output_field = "tok.out";
  draft.usage_cache_read_field = "tok.cache";
  draft.cost_field = "cost";
  draft.trace_format = "json_lines";
  draft.trace_type_field = "t.type";
  draft.trace_tool_field = "t.tool";
  draft.trace_text_field = "t.text";
  draft.session_mode = "always";
  draft.session_id_field = "thread_id";
  draft.mcp_mode = "codex_toml_flags";
  draft.min_version = "3.0.0";
  draft.healthArgsText = "whoami";
  draft.statelessArgsText = "exec\n--ephemeral";
  draft.modelArgsText = "-m\n{model}";
  draft.mcpArgsText = "--mcp\n{mcp_config_file}";
  draft.systemArgsText = "--sys\n{system_file}";
  draft.liveTraceArgsText = "--verbose";
  draft.quietArgsText = "--quiet";
  draft.cleanupArgsText = "rm\n{session_id}";
  draft.cleanupIgnorePatternsText = "already deleted";
  draft.versionArgsText = "-V";
  draft.skillDirsText = ".agents/skills\n.custom/skills";
  draft.fatalPatternsText = "quota exceeded\nrate limit";
  draft.contextExceededPatternsText = "prompt too long";

  const built = app.buildRuntimeExecutorPatch(agent, draft, "full");
  assert.strictEqual(built.isEmpty, false, "expected non-empty patch");
  assert.strictEqual(built.patch.preset, "codex");
  assert.strictEqual(built.patch.protocol, "oneshot");
  assert.strictEqual(built.patch.sandbox_mode, "workspace_strict");
  assert.strictEqual(built.patch.input_mode, "agy_stream");
  assert.strictEqual(built.patch.output_format, "codex_jsonl");
  assert.strictEqual(built.patch.result_field, "item.text");
  assert.strictEqual(built.patch.delta_field, "chunk.text");
  assert.strictEqual(built.patch.usage_input_field, "tok.in");
  assert.strictEqual(built.patch.usage_output_field, "tok.out");
  assert.strictEqual(built.patch.usage_cache_read_field, "tok.cache");
  assert.strictEqual(built.patch.cost_field, "cost");
  assert.strictEqual(built.patch.trace_format, "json_lines");
  assert.strictEqual(built.patch.trace_type_field, "t.type");
  assert.strictEqual(built.patch.trace_tool_field, "t.tool");
  assert.strictEqual(built.patch.trace_text_field, "t.text");
  assert.strictEqual(built.patch.session_mode, "always");
  assert.strictEqual(built.patch.session_id_field, "thread_id");
  assert.strictEqual(built.patch.mcp_mode, "codex_toml_flags");
  assert.strictEqual(built.patch.min_version, "3.0.0");
  assert.strictEqual(JSON.stringify(built.patch.health_args), JSON.stringify(["whoami"]));
  assert.strictEqual(JSON.stringify(built.patch.stateless_args), JSON.stringify(["exec", "--ephemeral"]));
  assert.strictEqual(JSON.stringify(built.patch.model_args), JSON.stringify(["-m", "{model}"]));
  assert.strictEqual(JSON.stringify(built.patch.mcp_args), JSON.stringify(["--mcp", "{mcp_config_file}"]));
  assert.strictEqual(JSON.stringify(built.patch.system_args), JSON.stringify(["--sys", "{system_file}"]));
  assert.strictEqual(JSON.stringify(built.patch.live_trace_args), JSON.stringify(["--verbose"]));
  assert.strictEqual(JSON.stringify(built.patch.quiet_args), JSON.stringify(["--quiet"]));
  assert.strictEqual(JSON.stringify(built.patch.cleanup_args), JSON.stringify(["rm", "{session_id}"]));
  assert.strictEqual(JSON.stringify(built.patch.cleanup_ignore_patterns), JSON.stringify(["already deleted"]));
  assert.strictEqual(JSON.stringify(built.patch.version_args), JSON.stringify(["-V"]));
  assert.strictEqual(JSON.stringify(built.patch.skill_dirs), JSON.stringify([".agents/skills", ".custom/skills"]));
  assert.strictEqual(JSON.stringify(built.patch.fatal_error_patterns), JSON.stringify(["quota exceeded", "rate limit"]));
  assert.strictEqual(JSON.stringify(built.patch.context_exceeded_patterns), JSON.stringify(["prompt too long"]));
  assert(built.diffLines.length >= 30, `expected >=30 diff lines, got ${built.diffLines.length}`);

  // 4. Edit form renders inputs/selects for command extension fields.
  app._executorDrawerState.editing = true;
  app._executorEditDraft = app._buildExecutorEditDraft(agent, "full");
  app.renderRuntimeExecutorDrawer();
  const editText = get("ma-executor-drawer-body").textContent;
  assert(editText.includes("agy_stream"), "expected agy_stream option in edit form");
  assert(editText.includes("stdin_prompt_only"), "expected stdin_prompt_only option in edit form");
  assert(editText.includes("codex_jsonl"), "expected codex_jsonl option in edit form");
  assert(editText.includes("json_lines"), "expected json_lines option in edit form");
  assert(editText.includes("codex_toml_flags"), "expected codex_toml_flags option in edit form");
  assert(editText.includes("opencode_env"), "expected opencode_env option in edit form");
  assert(editText.includes("stdio_rpc_v1"), "expected stdio_rpc_v1 option in edit form");
  assert(editText.includes("workspace_strict"), "expected workspace_strict option in edit form");

  // 5. Built-in executor patch omits command-only fields.
  const builtin = { id: "cx", name: "Codex", kind: "codex", available: true, config: { command: "codex" } };
  const builtinDraft = app._buildExecutorEditDraft(builtin, "full");
  builtinDraft.preset = "claude";
  builtinDraft.protocol = "stdio_rpc_v1";
  builtinDraft.sandbox_mode = "workspace_strict";
  builtinDraft.output_format = "text";
  builtinDraft.mcp_mode = "file_json";
  builtinDraft.delta_field = "d.text";
  const builtinBuilt = app.buildRuntimeExecutorPatch(builtin, builtinDraft, "full");
  assert.strictEqual(builtinBuilt.patch.preset, undefined, "non-command must not emit preset patch");
  assert.strictEqual(builtinBuilt.patch.protocol, undefined, "non-command must not emit protocol patch");
  assert.strictEqual(builtinBuilt.patch.sandbox_mode, undefined, "non-command must not emit sandbox_mode patch");
  assert.strictEqual(builtinBuilt.patch.output_format, undefined, "non-command must not emit output_format patch");
  assert.strictEqual(builtinBuilt.patch.mcp_mode, undefined, "non-command must not emit mcp_mode patch");
  assert.strictEqual(builtinBuilt.patch.delta_field, undefined, "non-command must not emit delta_field patch");

  console.log("✔ test_command_executor_config.js passed");
})();
