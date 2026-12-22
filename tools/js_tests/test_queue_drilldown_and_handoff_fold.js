require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function makeNode(tag = "div") {
  const node = {
    tagName: tag.toUpperCase(),
    id: "",
    className: "",
    textContent: "",
    innerHTML: "",
    hidden: false,
    style: {},
    children: [],
    classList: {
      _set: new Set(),
      add(c) { this._set.add(c); },
      remove(c) { this._set.delete(c); },
      contains(c) { return this._set.has(c); }
    },
    append(...nodes) { this.children.push(...nodes); },
    replaceChildren(...nodes) { this.children = [...nodes]; },
    setAttribute() {},
    getAttribute() { return ""; },
    addEventListener() {}
  };
  return node;
}

const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
assert.ok(html.includes('id="ma-analytics-queue-detail"'), "分析视图缺少排队明细下钻容器");

const elements = new Map();
for (const m of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
  const n = makeNode(m[1]);
  n.id = m[2];
  elements.set(m[2], n);
}

const ctx = {
  window: { app: {}, location: { origin: "https://analyzer.local" } },
  document: {
    createElement: tag => makeNode(tag),
    getElementById: id => elements.get(id) || null,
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
  fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/multica_hub.js"), "utf8"),
  ctx
);
vm.runInContext(
  fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/squads.js"), "utf8"),
  ctx
);

const app = ctx.window.app;

// 1. Queue drill-down panel toggles and renders throttle reason badge
app.analyticsData = {
  summary: { total_jobs: 2, done_jobs: 1, failed_jobs: 0, total_runs: 2, total_tokens: 1000 },
  scheduling: {
    live_queue_depth: 2,
    queued_items: [
      { job_id: "j1", job_title: "Ceph hang", issue_id: "i1", issue_title: "OSD check", agent_id: "osd", agent_name: "OSD 专家", runtime_id: "rt-1", wait_ms: 15000, reason: "agent_cap" },
      { job_id: "j2", job_title: "Slow IO", issue_id: "i2", issue_title: "MON check", agent_id: "mon", agent_name: "MON 专家", runtime_id: "", wait_ms: 2000, reason: "waiting_claim" }
    ]
  },
  daily_series: [],
  by_agent: [],
  by_squad: [],
  by_runtime: [],
  by_trigger: []
};
app.renderUsageAnalytics();
const detailPanel = elements.get("ma-analytics-queue-detail");
assert.strictEqual(detailPanel.hidden, true, "默认应折叠排队明细下钻面板");
const schedHtml = elements.get("ma-analytics-scheduling-grid").innerHTML;
assert.ok(schedHtml.includes("toggleAnalyticsQueueDetail"), "实时排队深度卡片应支持点击下钻");

app.toggleAnalyticsQueueDetail();
assert.strictEqual(detailPanel.hidden, false, "点击后应展开排队明细下钻面板");
assert.ok(detailPanel.innerHTML.includes("Agent 并发上限"), "未渲染 agent_cap 徽标");
assert.ok(detailPanel.innerHTML.includes("等待拉取"), "未渲染 waiting_claim 徽标");
assert.ok(detailPanel.innerHTML.includes("OSD 专家"), "未渲染排队项 Agent 名称");

app.toggleAnalyticsQueueDetail();
assert.strictEqual(detailPanel.hidden, true, "再次点击应折叠排队明细面板");

// 2. Squad handoff timeline folding UI
app.isSoloJob = () => false;
app.canManageSquadTask = () => true;
app.formatTaskDuration = () => ({ text: "10s", rawText: "10s", isRunning: false, ms: 10000 });
app.renderSquadCockpit = () => {};
app.renderDetailSquadAcceptance = () => {};

const squadJob = {
  id: "sq-job-1",
  kind: "squad",
  symptom: "Long handoff chain",
  squad: { id: "sq1", name: "Core Squad", leader_agent_id: "leader", member_ids: ["leader", "osd"] },
  config: { revision: 1, agents: [{ id: "leader", name: "队长" }, { id: "osd", name: "OSD 专家" }] },
  issues: [
    { id: "root", kind: "root", status: "in_progress", title: "Root" },
    { id: "s1", kind: "squad_leader", agent_id: "leader", status: "done", title: "Stage 1" },
    { id: "s2", kind: "squad_member", agent_id: "osd", status: "done", title: "Stage 2" },
    { id: "s3", kind: "squad_member", agent_id: "osd", status: "done", title: "Stage 3" },
    { id: "s4", kind: "squad_leader", agent_id: "leader", status: "in_progress", title: "Stage 4" }
  ],
  runs: []
};

app.renderSquadTask(squadJob);
const stages = elements.get("ma-squad-task-stages");
// Default unfolded: 1 fold bar + 4 stage cards = 5 children
assert.strictEqual(stages.children.length, 5, "默认应展示折叠控制条和全部 4 个阶段");
assert.ok(stages.children[0].className.includes("mc-handoff-fold-bar"), "首项应为折叠控制条");

app.toggleSquadHandoffFold();
// Folded: 1 fold bar + Stage 1 + 1 summary placeholder + Stage 4 = 4 children
assert.strictEqual(stages.children.length, 4, "折叠后应仅保留首尾/活跃阶段及折叠汇总占位");
assert.ok(stages.children[2].className.includes("mc-handoff-folded-summary"), "应渲染中间阶段折叠占位");
assert.ok(stages.children[2].textContent.includes("2 个"), "占位应准确显示折叠数量 2");

app.toggleSquadHandoffFold();
assert.strictEqual(stages.children.length, 5, "再次点击应恢复展开全部阶段");

console.log("Queue drill-down and handoff fold UI checks passed!");
