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
      this.checked = true;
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
      return this._value;
    }
    set value(v) {
      this._value = String(v ?? "");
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

(async function run() {
  const { app, get } = setupApp();
  app.currentUser = { username: "admin", role: "admin" };
  app.clientUpgradeEligible = () => false;
  app.clientUpgradeDescription = () => "v1.1.6";
  app.getRuntimeGroups = rt => rt.groups || [];
  app.formatBytes = b => `${b}B`;

  const opened = [];
  const closed = [];
  app.openModal = id => opened.push(id);
  app.closeModal = id => closed.push(id);

  const calls = [];
  app.multiAgentRequest = async (endpoint, method) => {
    calls.push({ endpoint, method });
    if (endpoint === "runtimes/rt-up-1/upgrade-logs") {
      return {
        id: "rt-up-1",
        name: "storage-node-01",
        online: true,
        client_version: "v1.1.6",
        latest_client_version: "v1.1.7",
        upgrade: {
          id: "upgrade-100",
          status: "succeeded",
          previous_version: "v1.1.5",
          message: "新版健康检查已完成",
          requested_at: "2026-12-01T07:00:00Z",
          release: { version: "v1.1.7" }
        },
        events: [
          { at: "2026-12-01T07:00:00Z", source: "manager", stage: "dispatch_queued", level: "info", message: "管理员 admin 下发升级" },
          { at: "2026-12-01T07:00:05Z", source: "manager", stage: "package_served", level: "info", message: "客户端下载包 248B" },
          { at: "2026-12-01T07:01:10Z", source: "client", stage: "status_changed", level: "info", message: "verifying -> succeeded" }
        ],
        client_log_tail: "[2026-12-01T07:00:04Z] [UpgradeSupervisor] stage=download_start\n[2026-12-01T07:01:09Z] [UpgradeSupervisor] decision=succeeded elapsed=60s"
      };
    }
    return {};
  };

  app.multiAgentRuntimes = [
    {
      id: "rt-up-1",
      name: "storage-node-01",
      approved: true,
      online: true,
      last_seen: new Date().toISOString(),
      agents: [{ id: "opencode", name: "OpenCode", kind: "opencode", available: true }]
    }
  ];

  app.filterMultiAgentRuntimes();
  const tbody = get("ma-runtimes");
  assert(tbody.children[0].textContent.includes("升级日志"), "expected 升级日志 action button in runtime row");

  await app.openRuntimeUpgradeLogsModal("rt-up-1");
  assert(opened.includes("modal-runtime-upgrade-logs"), "expected upgrade logs modal opened");
  assert(calls.some(c => c.endpoint === "runtimes/rt-up-1/upgrade-logs" && c.method === "GET"), "expected GET upgrade-logs API call");

  const summaryText = get("runtime-upgrade-logs-summary").textContent;
  const eventsText = get("runtime-upgrade-logs-events").textContent;
  const tailText = get("runtime-upgrade-logs-tail").textContent;
  assert(summaryText.includes("upgrade-100"), "expected upgrade ID in summary");
  assert(eventsText.includes("package_served"), "expected package_served timeline event");
  assert(tailText.includes("decision=succeeded"), "expected upgrade.log tail rendered");

  // Verify keyword filter narrows both timeline events and log tail.
  get("runtime-upgrade-logs-filter").value = "download_start";
  app.renderRuntimeUpgradeLogsData();
  assert(get("runtime-upgrade-logs-events").textContent.includes("没有匹配"), "expected timeline filtered out for download_start");
  assert(get("runtime-upgrade-logs-tail").textContent.includes("stage=download_start"), "expected matching log tail line retained");
  assert(!get("runtime-upgrade-logs-tail").textContent.includes("decision=succeeded"), "expected non-matching log tail line filtered");

  app.closeRuntimeUpgradeLogsModal();
  assert(closed.includes("modal-runtime-upgrade-logs"), "expected modal closed cleanly");
  console.log("✔ runtime_upgrade_logs_test.js passed");
})();
