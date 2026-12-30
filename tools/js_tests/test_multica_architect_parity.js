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
    get textContent() { return this._textContent; }
    set textContent(v) { this._textContent = String(v ?? ""); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(v) { this._innerHTML = String(v ?? ""); }
    setAttribute(k, v) { this.attributes[k] = String(v); }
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
      if (body.method === "tools/list") {
        return {
          ok: true,
          json: async () => ({
            result: {
              tools: [{ name: "search_tasks", description: "Search tasks", inputSchema: { required: [] } }]
            }
          })
        };
      }
      return {
        ok: true,
        json: async () => ({
          result: {
            resources: [{ uri: "analyzer://agents", name: "Visible Agents" }]
          }
        })
      };
    },
    console,
    setTimeout,
    clearTimeout
  };
  vm.createContext(ctx);
  for (const mod of ["core", "ai", "squads", "multi_agent", "multica_hub"]) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), "utf8"),
      ctx
    );
  }
  return { app: ctx.window.app, get };
}

(async function run() {
  const { app, get } = setupApp();

  // 1. Offline Mermaid flowchart rendering + sequenceDiagram rendering + graceful fallback.
  const flowSvg = app.renderMermaidToSVG("flowchart TD\nA[Start] --> B{Check}\nB -->|ok| C([Done])");
  assert(flowSvg && flowSvg.includes("<svg") && flowSvg.includes("Start") && flowSvg.includes("polygon"), "expected flowchart SVG with diamond");

  const seqSvg = app.renderMermaidToSVG("sequenceDiagram\nUser->>API: request\nAPI-->>User: response");
  assert(seqSvg && seqSvg.includes("<svg") && seqSvg.includes("request") && seqSvg.includes("stroke-dasharray"), "expected sequenceDiagram SVG");

  assert.strictEqual(app.renderMermaidToSVG("pie\n\"A\": 10"), null, "unsupported diagram should return null");

  // 2. renderMarkdown emits mermaid card, caches output, and escapes XSS outside mermaid.
  const md = "Hello <script>alert(1)</script>\n```mermaid\nflowchart LR\nA[One] --> B[Two]\n```";
  const html1 = app.renderMarkdown(md);
  const html2 = app.renderMarkdown(md);
  assert.strictEqual(html1, html2, "memoized markdown should return identical string");
  assert(html1.includes("mc-mermaid-card") && html1.includes("<svg"), "expected mermaid card with SVG");
  assert(!html1.includes("<script>") && html1.includes("&lt;script&gt;"), "XSS script tag must be escaped");

  // 3. Lightbox open/zoom/close.
  app.openMermaidLightbox(encodeURIComponent("flowchart LR\nA --> B"));
  assert(get("mc-mermaid-lightbox-body").innerHTML.includes("<svg"), "lightbox should render SVG");
  app.zoomMermaidLightbox(25);
  assert.strictEqual(get("mc-mermaid-zoom-label").textContent, "125%");

  // 4. MCP Connect subview switches and populates snippets + tools table.
  app.switchSquadTasksSubview("mcp");
  assert.strictEqual(get("ma-squad-subview-mcp").style.display, "");
  await app.loadMCPConnectInfo();
  assert(get("mc-mcp-snippet-claude").textContent.includes("https://analyzer.local/api/mcp"));
  assert(get("mc-mcp-snippet-codex").textContent.includes("mcp_servers.dist_log_analyzer"));
  assert(get("mc-mcp-snippet-cli").textContent.includes("agent-cli"));
  assert(get("mc-mcp-tools-tbody").innerHTML.includes("search_tasks"));
  assert(get("mc-mcp-resources-list").innerHTML.includes("analyzer://agents"));

  // 5. Agent A2A policy toggle progressive disclosure.
  get("ma-agent-a2a-policy").value = "specific_agents";
  app.onAgentA2APolicyChange();
  assert.strictEqual(get("ma-agent-allowed-callers-row").style.display, "");
  get("ma-agent-a2a-policy").value = "disabled";
  app.onAgentA2APolicyChange();
  assert.strictEqual(get("ma-agent-allowed-callers-row").style.display, "none");

  // 6. Compact MCP page uses quick-jump bar, collapsible reference & secondary sections, and inline tips.
  const rootDir = path.resolve(__dirname, "../..");
  const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
  const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
  assert(html.includes('class="mc-mcp-jump-bar"'), "MCP subview must include quick-jump navigation bar");
  assert(html.includes('<details class="mc-mcp-collapsible" id="mc-mcp-reference-details">'), "MCP resources/tools must be collapsible by default");
  assert(html.includes('<details class="mc-mcp-collapsible" id="mc-chat-gw-group-archive-details">'), "Group archive policy must be collapsible");
  assert(html.includes('<details class="mc-mcp-collapsible" id="mc-chat-gw-pipelines-details">'), "Pipeline history must be collapsible");
  assert(html.includes('<details class="mc-mcp-collapsible" id="mc-chat-gw-sim-details">'), "Dry-run simulator must be collapsible");
  assert(html.includes('<details class="mc-mcp-collapsible" id="mc-chat-gw-snippets-details">'), "Bridge snippets must be collapsible");
  assert(html.includes('class="mc-field-tip"'), "MCP & IM gateway fields must include inline configuration tips");
  assert(css.includes(".mc-mcp-jump-bar") && css.includes(".mc-mcp-collapsible") && css.includes(".mc-mcp-tools-scroll") && css.includes(".mc-field-tip"), "style.css must define compact MCP classes");

  console.log("✔ test_multica_architect_parity.js passed");
})();
