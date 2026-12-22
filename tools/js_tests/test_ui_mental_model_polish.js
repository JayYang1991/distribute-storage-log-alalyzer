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
      this.attributes = {};
      this._value = "";
      this._textContent = "";
      this._innerHTML = "";
      this.open = false;
      this.disabled = false;
      this.selected = false;
      this.classes = new Set();
      this.classList = {
        add: name => this.classes.add(name),
        remove: name => this.classes.delete(name),
        toggle: (name, force) => {
          const on = force === undefined ? !this.classes.has(name) : Boolean(force);
          if (on) this.classes.add(name);
          else this.classes.delete(name);
        },
        contains: name => this.classes.has(name)
      };
    }
    get value() { return this._value; }
    set value(v) { this._value = String(v ?? ""); }
    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === "string" ? c : c.textContent)).join(" ");
      }
      return this._textContent || "";
    }
    set textContent(v) { this._textContent = String(v ?? ""); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v ?? ""); }
    setAttribute(k, v) { this.attributes[k] = String(v); }
    append(...nodes) { this.children.push(...nodes); }
    appendChild(node) { this.children.push(node); return node; }
    replaceChildren(...nodes) { this.children = [...nodes]; this._textContent = ""; }
    querySelector() { return null; }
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
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: () => [],
      querySelector: () => null,
      body: new Element("body")
    },
    localStorage: { getItem: () => null, setItem() {} },
    navigator: { clipboard: { writeText: async () => {} } },
    fetch: async (url, opts) => {
      const body = JSON.parse(opts?.body || "{}");
      if (body.method === "initialize") {
        return { ok: true, json: async () => ({ result: { protocolVersion: "2025-03-26" } }) };
      }
      return { ok: true, json: async () => ({ result: {} }) };
    },
    console,
    setTimeout,
    clearTimeout
  };
  vm.createContext(ctx);
  for (const mod of ["core", "squads", "multi_agent", "multica_hub"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), "utf8"),
      ctx
    );
  }
  return { app: ctx.window.app, get, html };
}

(async function run() {
  const { app, get, html } = setupApp();

  // 1. Sidebar semantic workflow grouping, distinct AI icons & updated version badge.
  const groupMatches = html.match(/class="nav-group-label"/g) || [];
  assert.strictEqual(groupMatches.length, 3, "expected 3 semantic sidebar workflow groups");
  assert(html.includes('id="app-brand-version"') && html.includes(">v1.1.6</span>"), "expected brand version badge updated to v1.1.6");
  assert(html.includes('data-tab="squad-tasks"') && html.includes("🚀") && html.includes("AI 任务中心"), "expected distinct icon and label for AI Task Center");
  assert(html.includes('data-tab="ai-center"') && html.includes("🧠") && html.includes("AI 配置中心"), "expected distinct icon for AI Config Center");

  // 2. Context-aware subview bar & refresh router.
  app.switchSquadTasksSubview("mcp");
  assert(get("ma-squad-subview-context-hint").textContent.includes("MCP"), "expected context hint updated for mcp");
  app.switchSquadTasksSubview("autopilots");
  assert(get("ma-squad-subview-context-hint").textContent.includes("Cron"), "expected context hint updated for autopilots");
  let refreshed = "";
  app.loadAutopilots = () => { refreshed = "autopilots"; };
  app.loadInbox = () => { refreshed = "inbox"; };
  app.refreshCurrentSquadSubview();
  assert.strictEqual(refreshed, "autopilots", "expected refreshCurrentSquadSubview to dispatch to autopilots");
  app.switchSquadTasksSubview("inbox");
  app.refreshCurrentSquadSubview();
  assert.strictEqual(refreshed, "inbox", "expected refreshCurrentSquadSubview to dispatch to inbox");

  // 3. Waiting-human ("待你确认") pill vs failed pill.
  app.renderSquadTasksTable([
    { id: "job-b", title: "Need clarification", status: "blocked", stage_progress: { done: 0, total: 1 } },
    { id: "job-f", title: "Crash", status: "failed", stage_progress: { done: 0, total: 1 } }
  ]);
  const rowsText = get("ma-squad-tasks").children.map(tr => tr.textContent).join(" | ");
  assert(rowsText.includes("待你确认"), "expected blocked status rendered as 待你确认");
  assert(rowsText.includes("执行失败"), "expected failed status rendered as 执行失败");

  // 4. Visual MCP server builder bidirectional sync with #ma-agent-mcp-servers.
  get("ma-agent-mcp-servers").value = "";
  app.syncAgentMCPFromTextarea();
  assert.strictEqual(get("ma-agent-mcp-count-badge").textContent, "0 个服务");
  app.addAgentMCPServerTemplate("github");
  app.addAgentMCPServerTemplate("http");
  assert.strictEqual(get("ma-agent-mcp-count-badge").textContent, "2 个服务");
  const synced = JSON.parse(get("ma-agent-mcp-servers").value);
  assert.strictEqual(synced.length, 2);
  assert.strictEqual(synced[0].transport, "stdio");
  assert.strictEqual(synced[1].transport, "http");
  app.toggleAgentMCPJSONMode();
  assert.strictEqual(get("ma-agent-mcp-json-wrap").style.display, "");
  assert.strictEqual(get("ma-agent-mcp-visual-list").style.display, "none");
  app.toggleAgentMCPJSONMode();
  assert.strictEqual(get("ma-agent-mcp-json-wrap").style.display, "none");
  assert.strictEqual(get("ma-agent-mcp-visual-list").style.display, "");

  // 5. Command Executor Drawer progressive disclosure (preset summary + auto-collapse/expand).
  assert(app._getCommandPresetSummary("claude").includes("claude_stream"), "expected claude preset summary");
  assert(app._getCommandPresetSummary("").includes("纯自定义"), "expected default custom summary");
  const bodySimple = { children: [], append(...n) { this.children.push(...n); }, replaceChildren(...n) { this.children = [...n]; } };
  const findById = (node, id) => {
    if (!node || typeof node !== "object") return null;
    if (node.id === id) return node;
    for (const c of node.children || []) {
      const hit = findById(c, id);
      if (hit) return hit;
    }
    return null;
  };
  app._executorDrawerState = { showDiffPreview: false, saving: false };
  app._executorEditDraft = app._buildExecutorEditDraft({
    id: "c1", name: "C1", kind: "command", config: { command: "/opt/c1", preset: "claude", remote_config_policy: "full" }
  }, "full");
  app._renderRuntimeExecutorEditForm(bodySimple, { id: "rt1", remote_config_policy: "full" }, { id: "c1", name: "C1", kind: "command", config: { command: "/opt/c1", preset: "claude", remote_config_policy: "full" } }, "full");
  const advSimple = findById(bodySimple, "ma-exec-edit-advanced-details");
  assert(advSimple && !advSimple.open, "expected advanced details collapsed when only preset is set");
  assert(findById(bodySimple, "ma-exec-edit-preset-summary"), "expected live preset summary box");

  const bodyCustom = { children: [], append(...n) { this.children.push(...n); }, replaceChildren(...n) { this.children = [...n]; } };
  const customAgent = { id: "c2", name: "C2", kind: "command", config: { command: "/opt/c2", output_format: "codex_jsonl", remote_config_policy: "full" } };
  app._executorEditDraft = app._buildExecutorEditDraft(customAgent, "full");
  app._renderRuntimeExecutorEditForm(bodyCustom, { id: "rt1", remote_config_policy: "full" }, customAgent, "full");
  const advCustom = findById(bodyCustom, "ma-exec-edit-advanced-details");
  assert(advCustom && advCustom.open, "expected advanced details auto-expanded when custom fields exist");

  // 6. Closed-loop MCP Connect Center: segmented client tabs, token preview substitution, handshake test.
  app.selectMCPClientTab("codex");
  assert.strictEqual(get("mc-mcp-card-codex").style.display, "");
  assert.strictEqual(get("mc-mcp-card-claude").style.display, "none");
  get("mc-mcp-token-preview").value = "pat_demo_12345";
  app.renderMCPConnectSnippets("https://analyzer.local/api/mcp");
  assert(get("mc-mcp-snippet-codex").textContent.includes("pat_demo_12345"), "expected token preview substituted into codex snippet");
  assert(get("mc-mcp-snippet-cli").textContent.includes("pat_demo_12345"), "expected token preview substituted into cli snippet");
  app.mcpTools = [{ name: "search_tasks" }];
  await app.testMCPHandshake();
  assert(get("mc-mcp-handshake-status").textContent.includes("握手成功"), "expected handshake success status");

  console.log("✔ test_ui_mental_model_polish.js passed");
})();
