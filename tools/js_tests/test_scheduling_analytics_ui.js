require("../../internal/web/static/js/console_timestamp.js");
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
assert.ok(html.includes('id="ma-analytics-scheduling-grid"'), "分析视图缺少调度健康 KPI 容器");

const elements = new Map();
for (const m of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
  elements.set(m[2], { id: m[2], innerHTML: "", textContent: "", style: {} });
}

const ctx = {
  window: { app: {}, location: { origin: "https://analyzer.local" } },
  document: {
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

ctx.window.app.analyticsData = {
  summary: { total_jobs: 4, done_jobs: 3, failed_jobs: 1, total_runs: 6, total_tokens: 12000, prompt_tokens: 8000, completion_tokens: 4000, success_rate: 75 },
  scheduling: {
    live_queue_depth: 3,
    queue_wait_avg_ms: 1500,
    queue_wait_p50_ms: 1200,
    queue_wait_p95_ms: 4200,
    lease_expirations: 2,
    barrier_wait_avg_ms: 18000,
    barrier_wait_p95_ms: 35000,
    session_resumed_runs: 5
  },
  daily_series: [],
  by_agent: [],
  by_squad: [],
  by_runtime: [],
  by_trigger: []
};
ctx.window.app.renderUsageAnalytics();
const schedHtml = elements.get("ma-analytics-scheduling-grid").innerHTML;
assert.ok(schedHtml.includes("实时排队深度"), "缺少实时排队深度卡片");
assert.ok(schedHtml.includes("排队等待 P50 / P95"), "缺少排队等待 P50/P95 卡片");
assert.ok(schedHtml.includes("租约过期回收"), "缺少租约过期回收卡片");
assert.ok(schedHtml.includes("屏障空等均耗 / P95"), "缺少屏障空等卡片");
assert.ok(schedHtml.includes("会话续接命中"), "缺少会话续接命中卡片");
assert.ok(schedHtml.includes(">3<"), "未渲染实时排队深度数值");
assert.ok(schedHtml.includes(">5<"), "未渲染会话续接命中数值");
console.log("Scheduling analytics UI checks passed!");
