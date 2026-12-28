const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const coreJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/core.js"), "utf8");
const permJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/permissions.js"), "utf8");
const logsJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/system_logs.js"), "utf8");
const css = fs.readFileSync(path.join(root, "internal/web/static/css/style.css"), "utf8");

// 1. Verify top-level navigation menu entry, pane container, and script order in index.html.
assert(html.includes('data-tab="logs" id="nav-logs"'), "sidebar must contain top-level nav-logs item");
assert(html.includes("系统日志中心"), "sidebar must label menu 系统日志中心");
assert(html.includes('id="pane-logs"'), "index.html must include pane-logs section");
assert(html.includes('id="logs-subpane-system"'), "pane-logs must include system log subpane");
assert(html.includes('id="logs-subpane-executors"'), "pane-logs must include executor stream subpane");
assert(html.includes('id="syslogs-terminal-body"'), "system log terminal container required");
assert(html.includes('id="syslogs-exec-terminal"'), "executor log terminal container required");
const auditIdx = html.indexOf("/js/modules/audit.js");
const logsIdx = html.indexOf("/js/modules/system_logs.js");
const appIdx = html.indexOf("/js/app.js");
assert(auditIdx > 0 && logsIdx > auditIdx && appIdx > logsIdx, "system_logs.js must load after audit.js and before app.js");

// 2. Verify core.js tab visibility, permissions, command palette, and SSE teardown wiring.
assert(coreJS.includes('tab === "logs"'), "core.js must check logs tab visibility");
assert(coreJS.includes('if (hasLogsPerm) allowedUserTabs.push("logs")'), "core.js must allow audit:view users to open logs tab");
assert(coreJS.includes('closeSystemLogsTab'), "core.js must stop log SSE streams when leaving logs tab");
assert(coreJS.includes('id: "nav-logs-executors"'), "command palette must expose executor live log stream");
assert(permJS.includes('"/api/logs/clear", "audit:clear"'), "permissions.js must guard /api/logs/clear with audit:clear");
assert(css.includes(".syslogs-exec-grid"), "style.css must include syslogs layout styles");

// 3. Execute system_logs.js in a minimal DOM sandbox to verify rendering, escaping, KPIs, and panel updates.
const elements = {};
function makeEl(id) {
  if (!elements[id]) {
    elements[id] = {
      id,
      innerHTML: "",
      textContent: "",
      value: "",
      style: {},
      scrollTop: 0,
      scrollHeight: 500,
      clientHeight: 200,
      dataset: {},
      classList: {
        _set: new Set(),
        toggle(cls, force) {
          if (force === undefined) {
            if (this._set.has(cls)) this._set.delete(cls);
            else this._set.add(cls);
          } else if (force) this._set.add(cls);
          else this._set.delete(cls);
        },
        contains(cls) { return this._set.has(cls); },
      },
    };
  }
  return elements[id];
}

const sandbox = {
  window: { app: { currentUser: { role: "admin" }, token: "tok-1", hasPermission: () => true } },
  document: {
    getElementById: (id) => makeEl(id),
    querySelectorAll: () => [],
  },
  URLSearchParams,
  AbortController,
  setTimeout,
  clearTimeout,
  setInterval,
  clearInterval,
  console,
  fetch: async () => ({ ok: true, json: async () => ({}) }),
};
vm.createContext(sandbox);
vm.runInContext(logsJS, sandbox);

const app = sandbox.window.app;
assert.strictEqual(app.hasSystemLogsAccess(), true, "admin should access system logs");

// KPI & badge update
app.logsStats = { total: 12, capacity: 5000, error_count: 3, warn_count: 2 };
app.logsSources = {
  runtimes: [
    { id: "builtin", name: "Built-in", online: true, executors: ["builtin"], running_runs: 1, error_logs: 0 },
    { id: "rt-1", name: "Node-A", online: true, executors: ["opencode"], running_runs: 0, error_logs: 2 },
  ],
  runs: [
    { job_id: "job-1", run_id: "run-1234567890", runtime_id: "rt-1", runtime_name: "Node-A", agent_id: "worker", executor: "opencode", status: "running", symptom: "<script>alert(1)</script>", output_bytes: 2048 },
  ],
  components: ["executor", "http"],
  sources: ["manager", "runtime:rt-1"],
};
app.updateSystemLogKPIs();
assert.strictEqual(makeEl("logs-kpi-errors").textContent, "3");
assert.strictEqual(makeEl("logs-kpi-warns").textContent, "2");
assert.strictEqual(makeEl("nav-logs-error-badge").textContent, "3");
assert.strictEqual(makeEl("nav-logs-error-badge").style.display, "inline-flex");
assert.strictEqual(makeEl("logs-kpi-executors").textContent, "2 在线 / 1 运行中");

// XSS escaping in system log entries and job jump chip
app.logsEntries = [
  { seq: 1, timestamp: "2026-12-28T15:00:00Z", level: "ERROR", component: "executor", source: "runtime:rt-1", runtime_id: "rt-1", job_id: "job-1", run_id: "run-1234567890", message: "<img src=x onerror=alert(1)> failed", detail: "<b>stack</b>" },
];
app.renderSystemLogEntries();
const termHtml = makeEl("syslogs-terminal-body").innerHTML;
assert(!termHtml.includes("<img src=x"), "system log message must be HTML escaped");
assert(!termHtml.includes("<b>stack</b>"), "system log detail must be HTML escaped");
assert(termHtml.includes("jumpToExecutorLogFromEntry"), "job-linked log entry must render executor jump chip");

// Executor panel escaping & status
app.renderExecutorSourcesPanel();
const runHtml = makeEl("syslogs-run-list").innerHTML;
assert(!runHtml.includes("<script>"), "executor run symptom must be HTML escaped");
assert(runHtml.includes("2.0 KB"), "executor run size should format cleanly");

// Executor raw line semantic classification
app.logsExecLines = [
  { kind: "error", text: "[ERROR] bad <xml>" },
  { kind: "normal", text: "normal output" },
];
app.logsExecShowOnlyErrors = true;
app.renderExecutorLogStream();
const execHtml = makeEl("syslogs-exec-terminal").innerHTML;
assert(execHtml.includes("is-error") && !execHtml.includes("<xml>") && !execHtml.includes("normal output"), "only-errors filter and escaping must work on executor stream");

console.log("PASS: test_system_logs_ui.js");
