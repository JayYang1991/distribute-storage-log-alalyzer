const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const root = path.join(__dirname, "..", "..");
const squadsCode = fs.readFileSync(path.join(root, "internal/web/static/js/modules/squads.js"), "utf8");
const hubCode = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multica_hub.js"), "utf8");
const multiAgentCode = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");

function makeElement(id, tag = "div") {
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  return {
    id,
    tagName: tag.toUpperCase(),
    value: "",
    checked: false,
    hidden: false,
    disabled: false,
    textContent: "",
    innerHTML: "",
    style: {},
    dataset: {},
    selectedOptions: [],
    children,
    className: "",
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
      toggle(c, force) {
        const next = force === undefined ? !classes.has(c) : Boolean(force);
        if (next) classes.add(c); else classes.delete(c);
        return next;
      }
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    append(...nodes) { children.push(...nodes); },
    replaceChildren(...nodes) { children.length = 0; children.push(...nodes); },
    addEventListener() {},
    removeEventListener() {},
    focus() {},
    click() { if (typeof this.onclick === "function") this.onclick(); },
    remove() {},
    querySelectorAll() { return []; },
    querySelector() { return null; }
  };
}

function createHarness() {
  const elements = new Map();
  const getEl = id => {
    if (!elements.has(id)) elements.set(id, makeElement(id));
    return elements.get(id);
  };
  const fetchCalls = [];
  let mockFetch = async () => ({ ok: true, status: 200, text: async () => "{}", blob: async () => ({}) });

  const document = {
    getElementById: id => getEl(id),
    createElement: tag => makeElement("", tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    body: { appendChild() {}, style: {} }
  };

  const notifications = [];
  const app = {
    token: "test-token",
    currentUser: { username: "admin", role: "admin" },
    multiAgentConfig: {
      agents: [{ id: "ag1", name: "Expert 1", executor: "builtin", instructions: "help", visibility: "workspace" }],
      squads: [{ id: "sq1", name: "Squad 1", member_ids: ["ag1"], leader_agent_id: "ag1", visibility: "workspace" }],
      bindings: [],
      skills: [],
      sre_agent_id: "ag1"
    },
    multiAgentRuntimes: [],
    archives: [{ id: "arc1", filename: "prod.tar.gz", status: "ready" }],
    openModal() {},
    closeModal() {},
    showNotification(msg, type) { notifications.push({ msg, type }); },
    hasPermission() { return true; },
    publishMultiAgentConfig: async function () { this.multiAgentConfigDirty = false; },
    renderMultiAgentConfig() {},
    renderAgentSquads() {},
    loadSquadTasks() {}
  };

  const windowObj = { app, location: { origin: "http://127.0.0.1:8080" } };
  const context = {
    window: windowObj,
    document,
    app,
    console,
    setTimeout: () => 0,
    clearTimeout() {},
    confirm: () => true,
    prompt: () => "",
    URL: { createObjectURL: () => "blob:test", revokeObjectURL() {} },
    navigator: { clipboard: { writeText: async () => {} } },
    fetch: async (url, opts) => {
      fetchCalls.push({ url, opts: opts || {} });
      return mockFetch(url, opts || {});
    },
    Date,
    Math,
    JSON,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Set,
    Map,
    encodeURIComponent
  };
  vm.createContext(context);
  vm.runInContext(squadsCode, context);
  vm.runInContext(hubCode, context);
  vm.runInContext(multiAgentCode, context);
  return {
    app,
    getEl,
    fetchCalls,
    notifications,
    setMockFetch(fn) { mockFetch = fn; }
  };
}

async function run() {
  const h = createHarness();
  const { app, getEl, fetchCalls, setMockFetch } = h;

  // 1. Subview switching across all 5 views
  const panes = {
    tasks: getEl("ma-squad-subview-tasks"),
    squads: getEl("ma-squad-subview-squads"),
    autopilots: getEl("ma-squad-subview-autopilots"),
    inbox: getEl("ma-squad-subview-inbox"),
    analytics: getEl("ma-squad-subview-analytics")
  };
  setMockFetch(async url => {
    if (url.includes("/autopilots")) {
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify([{
          id: "ap-1",
          name: "Daily Storage Check",
          enabled: true,
          target_kind: "squad",
          squad_id: "sq1",
          schedule_cron: "0 9 * * *",
          timezone: "Asia/Shanghai",
          webhook_enabled: true,
          webhook_path: "/api/diagnosis/autopilot-webhooks/ap-1",
          run_count: 5,
          failure_count: 1,
          last_status: "done"
        }])
      };
    }
    if (url.includes("/inbox?")) {
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({
          items: [{
            id: "inb-1",
            kind: "task_blocked",
            severity: "warning",
            title: "需要人工确认：OSD 抖动",
            summary: "请选择集群",
            job_id: "job-1",
            read: false,
            archived: false,
            blocking_questions: [{ id: "Q1", prompt: "目标集群", options: ["prod-a", "prod-b"], allow_custom: true }],
            created_at: "2026-12-21T00:00:00Z"
          }],
          unread: 1,
          attention: 1,
          preferences: { include_stage_handoffs: true }
        })
      };
    }
    if (url.includes("/inbox/summary")) {
      return { ok: true, status: 200, text: async () => JSON.stringify({ unread: 2, attention: 1 }) };
    }
    if (url.includes("/analytics?")) {
      return {
        ok: true,
        status: 200,
        text: async () => JSON.stringify({
          range: "30d",
          pricing_note: "估算单价",
          summary: { total_jobs: 4, manual_jobs: 2, autopilot_jobs: 2, done_jobs: 3, failed_jobs: 1, blocked_jobs: 0, success_rate: 75, total_tokens: 12500, prompt_tokens: 8000, completion_tokens: 4500, estimated_cost_usd: 0.0915, total_runs: 6, avg_job_duration_ms: 12000 },
          daily_series: [{ date: "2026-12-20", jobs: 2, done: 2, failed: 0, total_tokens: 5000 }, { date: "2026-12-21", jobs: 2, done: 1, failed: 1, total_tokens: 7500 }],
          by_agent: [{ key: "ag1", label: "Expert 1", runs: 6, failed_runs: 1, total_tokens: 12500, avg_duration_ms: 4000, estimated_cost_usd: 0.0915 }],
          by_squad: [{ key: "sq1", label: "Squad 1", runs: 6, failed_runs: 1, total_tokens: 12500, avg_duration_ms: 12000, estimated_cost_usd: 0.0915 }],
          by_runtime: [{ key: "builtin/0", label: "builtin/0", runs: 6, failed_runs: 1, total_tokens: 12500, avg_duration_ms: 4000, estimated_cost_usd: 0.0915 }]
        })
      };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) };
  });

  app.switchSquadTasksSubview("autopilots");
  assert.strictEqual(panes.autopilots.style.display, "");
  assert.strictEqual(panes.tasks.style.display, "none");
  await new Promise(r => setImmediate(r));
  assert.ok(getEl("ma-autopilots-list").innerHTML.includes("Daily Storage Check"), "autopilot card should render");
  assert.strictEqual(getEl("ma-autopilot-count-badge").textContent, "1 条巡检");

  // 2. Autopilot cron preset and save
  app.openAutopilotModal("");
  app.applyAutopilotCronPreset("@daily");
  assert.strictEqual(getEl("ap-cron").value, "@daily");
  getEl("ap-name").value = "New Check";
  getEl("ap-runbook").value = "Scan errors";
  getEl("ap-target-kind").value = "squad";
  getEl("ap-squad-id").value = "sq1";
  getEl("ap-enabled").checked = true;
  await app.saveAutopilot();
  const postCall = fetchCalls.find(c => c.url.endsWith("/api/diagnosis/autopilots") && c.opts.method === "POST");
  assert.ok(postCall, "should POST new autopilot");
  const savedBody = JSON.parse(postCall.opts.body);
  assert.strictEqual(savedBody.name, "New Check");
  assert.strictEqual(savedBody.schedule_cron, "@daily");

  // 3. Inbox view, badges, preference toggle & blocking question submission
  app.switchSquadTasksSubview("inbox");
  await new Promise(r => setImmediate(r));
  assert.strictEqual(getEl("inbox-top-badge").textContent, "1");
  assert.strictEqual(getEl("ma-inbox-unread-badge").textContent, "1 未读");
  assert.strictEqual(getEl("ma-inbox-pref-handoffs").checked, true);
  assert.ok(getEl("ma-inbox-list").innerHTML.includes("需要人工确认：OSD 抖动"));

  await app.toggleInboxStageHandoffs(false);
  const prefCall = fetchCalls.find(c => c.url.endsWith("/inbox/preferences") && c.opts.method === "PUT");
  assert.ok(prefCall && JSON.parse(prefCall.opts.body).include_stage_handoffs === false);

  // Structured blocking question submission
  const mockContainer = {
    querySelectorAll(sel) {
      if (sel === ".mc-bq-item") {
        return [{
          getAttribute(name) { return name === "data-qid" ? "Q1" : "目标集群"; },
          querySelectorAll() { return [{ value: "prod-a" }]; },
          querySelector() { return { value: "优先检查节点 1" }; }
        }];
      }
      return [];
    }
  };
  await app.submitBlockingQuestionAnswers("job-1", mockContainer, "inb-1");
  const resumeCall = fetchCalls.find(c => c.url.endsWith("/squad-tasks/job-1/resume") && c.opts.method === "POST");
  assert.ok(resumeCall, "should POST structured answers to /resume");
  const resumeBody = JSON.parse(resumeCall.opts.body);
  assert.deepStrictEqual(resumeBody.answers, [{ id: "Q1", prompt: "目标集群", values: ["prod-a", "优先检查节点 1"] }]);

  // 4. Analytics view & SVG rendering
  app.switchSquadTasksSubview("analytics");
  await new Promise(r => setImmediate(r));
  assert.ok(getEl("ma-analytics-summary-grid").innerHTML.includes("75.0%"));
  assert.ok(getEl("ma-analytics-summary-grid").innerHTML.includes("12.5K"));
  assert.ok(getEl("ma-analytics-trend-chart").innerHTML.includes("<svg"));
  assert.ok(getEl("ma-analytics-by-agent").innerHTML.includes("Expert 1"));

  // 5. Squad & Agent visibility field serialization
  getEl("ma-squad-name").value = "Restricted Squad";
  getEl("ma-squad-leader").value = "ag1";
  getEl("ma-squad-member-picker").selectedOptions = [{ value: "ag1" }];
  getEl("ma-squad-visibility").value = "restricted";
  getEl("ma-squad-allowed-users").value = "alice, bob";
  app.squadEditingID = null;
  await app.saveAgentSquad();
  const createdSquad = app.multiAgentConfig.squads.find(s => s.name === "Restricted Squad");
  assert.ok(createdSquad, "squad should be saved");
  assert.strictEqual(createdSquad.visibility, "restricted");
  assert.strictEqual(JSON.stringify(createdSquad.allowed_users), JSON.stringify(["alice", "bob"]));

  // 6. Autopilot KPI counts, search/filter, cron preview & template var chips
  app.autopilots = [
    { id: "ap-a", name: "Disk Health", enabled: true, target_kind: "squad", squad_id: "sq1", schedule_cron: "0 9 * * 1-5", timezone: "Asia/Shanghai", webhook_enabled: true, run_count: 10, failure_count: 2, last_status: "failed" },
    { id: "ap-b", name: "Weekly Audit", enabled: false, target_kind: "solo", agent_id: "ag1", schedule_cron: "@weekly", timezone: "UTC", webhook_enabled: false, run_count: 3, failure_count: 0, last_status: "done" }
  ];
  app.setAutopilotFilter("all");
  assert.strictEqual(getEl("ap-kpi-total").textContent, "2");
  assert.strictEqual(getEl("ap-kpi-enabled").textContent, "1");
  assert.strictEqual(getEl("ap-kpi-webhook").textContent, "1");
  assert.strictEqual(getEl("ap-kpi-failed").textContent, "1");
  app.setAutopilotFilter("failed");
  assert.ok(getEl("ma-autopilots-list").innerHTML.includes("Disk Health"));
  assert.ok(!getEl("ma-autopilots-list").innerHTML.includes("Weekly Audit"));
  app.setAutopilotFilter("all");
  getEl("ma-autopilots-search").value = "weekly";
  app.renderAutopilots();
  assert.ok(getEl("ma-autopilots-list").innerHTML.includes("Weekly Audit"));
  assert.ok(!getEl("ma-autopilots-list").innerHTML.includes("Disk Health"));
  getEl("ma-autopilots-search").value = "";

  getEl("ap-cron").value = "0 9 * * 1-5";
  getEl("ap-timezone").value = "Asia/Shanghai";
  app.updateAutopilotCronPreview();
  assert.ok(getEl("ap-cron-preview").textContent.includes("工作日"), "cron preview should describe weekdays");
  getEl("ap-title-template").value = "[巡检]";
  app.insertAutopilotTitleVar("{{date}}");
  assert.strictEqual(getEl("ap-title-template").value, "[巡检] {{date}}");

  // 7. Inbox attention pulse dot & live pill counts
  app.updateInboxBadges(3, 2);
  assert.strictEqual(getEl("inbox-top-pulse").style.display, "inline-block");
  assert.strictEqual(getEl("ma-inbox-count-unread").textContent, "3");
  assert.strictEqual(getEl("ma-inbox-count-attention").textContent, "2");
  app.updateInboxBadges(1, 0);
  assert.strictEqual(getEl("inbox-top-pulse").style.display, "none");

  // 8. Analytics dual chart mode (jobs vs tokens), P95 KPI & share/split bars
  app.analyticsData = {
    range: "30d",
    summary: { total_jobs: 4, manual_jobs: 1, autopilot_jobs: 3, done_jobs: 3, failed_jobs: 1, blocked_jobs: 0, success_rate: 75, total_tokens: 10000, prompt_tokens: 7000, completion_tokens: 3000, estimated_cost_usd: 0.066, total_runs: 5, avg_job_duration_ms: 8000, p95_job_duration_ms: 15000, avg_run_duration_ms: 3000 },
    daily_series: [{ date: "2026-12-21", jobs: 4, done: 3, failed: 1, total_tokens: 10000 }],
    by_agent: [{ key: "ag1", label: "Expert 1", runs: 5, failed_runs: 1, total_tokens: 10000, avg_duration_ms: 3000, estimated_cost_usd: 0.066 }],
    by_squad: [],
    by_runtime: []
  };
  app.renderUsageAnalytics();
  assert.ok(getEl("ma-analytics-summary-grid").innerHTML.includes("P95: 15s"));
  assert.ok(getEl("ma-analytics-trigger-split").innerHTML.includes("手动发起 1 (25%)"));
  assert.ok(getEl("ma-analytics-by-agent").innerHTML.includes("mc-share-bar"));
  app.setAnalyticsChartMode("tokens");
  assert.ok(getEl("ma-analytics-trend-chart").innerHTML.includes("Tokens 10.0K"));
  assert.ok(getEl("ma-analytics-chart-legend").innerHTML.includes("Token 消耗"));

  // 9. Visibility progressive disclosure
  getEl("ma-agent-visibility").value = "workspace";
  app.onVisibilitySelectChange("ma-agent");
  assert.strictEqual(getEl("ma-agent-allowed-users-row").style.display, "none");
  assert.ok(getEl("ma-agent-visibility-hint").textContent.includes("所有已登录"));
  getEl("ma-agent-visibility").value = "restricted";
  app.onVisibilitySelectChange("ma-agent");
  assert.strictEqual(getEl("ma-agent-allowed-users-row").style.display, "");
  assert.ok(getEl("ma-agent-visibility-hint").textContent.includes("指定的用户名"));
  getEl("ma-agent-visibility").value = "private";
  app.onVisibilitySelectChange("ma-agent");
  assert.strictEqual(getEl("ma-agent-allowed-users-row").style.display, "none");
  assert.ok(getEl("ma-agent-visibility-hint").textContent.includes("仅创建者与管理员"));

  // 10. Main workbench blocking questions mount
  app.multiAgentJob = {
    id: "job-wb-1",
    kind: "squad",
    issues: [{
      id: "root-1",
      status: "blocked",
      result: { blocking_questions: [{ id: "Q1", prompt: "确认节点？", options: ["node-1", "node-2"], allow_custom: true }] }
    }]
  };
  app.setMultiAgentWorkbenchMode(true);
  assert.strictEqual(getEl("ma-workbench-blocking-questions").style.display, "block");
  assert.ok(getEl("ma-workbench-blocking-questions").innerHTML.includes("确认节点？"));
  app.multiAgentJob.issues[0].status = "in_progress";
  app.setMultiAgentWorkbenchMode(true);
  assert.strictEqual(getEl("ma-workbench-blocking-questions").style.display, "none");

  console.log("PASS: test_multica_hub.js");
}

run().catch(err => {
  console.error("FAIL:", err);
  process.exit(1);
});
