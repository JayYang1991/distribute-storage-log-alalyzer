const assert = require("assert");
const fs = require("fs");
const path = require("path");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "internal/web/static/index.html"), "utf8");
const maJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");
const sqJS = fs.readFileSync(path.join(root, "internal/web/static/js/modules/squads.js"), "utf8");

// HTML anchors
assert(html.includes('id="ma-rp-solo-delivery-mount"'), "missing solo delivery mount");
assert(html.includes('id="ma-rp-squad-delivery-mount"'), "missing squad global delivery mount");
assert(html.includes('id="ma-squad-report-delivery-mode"'), "missing 3-state squad delivery selector");
assert(html.includes('id="ma-squad-delivery-custom-mount"'), "missing squad custom delivery mount");
assert(html.includes('id="btn-apply-reporter-preset"'), "missing reporter preset button");
assert(html.includes('id="modal-report-html-preview"'), "missing sandboxed HTML preview modal");
assert(html.includes('sandbox=""'), "HTML preview iframe must be strictly sandboxed");
assert(html.includes('id="ma-squad-task-rerun-reporter"'), "missing squad detail rerun reporter button");
assert(html.includes('id="btn-ma-rerun-reporter"'), "missing workbench topbar rerun reporter button");

// JS methods & integrations
for (const fn of ["getReporterAgentUsage", "applyReporterAgentPreset", "renderReportDeliveryPanel", "updateReportDeliveryHints", "readReportDeliveryPanel", "reRenderJobReport", "rerunJobReporter", "rerunCurrentWorkbenchReporter", "previewReportArtifactHTML"]) {
  assert(maJS.includes(fn), `multi_agent.js missing ${fn}`);
}
assert(maJS.includes("solo_delivery") && maJS.includes("squad_delivery"), "multi_agent.js must serialize global delivery policies");
assert(maJS.includes("重新渲染报告"), "multi_agent.js must include 重新渲染报告 button");
assert(maJS.includes("重新生成报告"), "multi_agent.js must include 重新生成报告 button");
assert(sqJS.includes("onSquadReportDeliveryModeChange"), "squads.js missing onSquadReportDeliveryModeChange");
assert(sqJS.includes("rerunSquadTaskReporter"), "squads.js missing rerunSquadTaskReporter");
assert(sqJS.includes("report_delivery_mode") && sqJS.includes("report_delivery"), "squads.js must save squad delivery fields");
assert(sqJS.includes("📝 报告员"), "squads.js must render reporter pill & timeline label");

// Behavioral test of getReporterAgentUsage & readReportDeliveryPanel
const vm = require("vm");
const mUsage = maJS.match(/getReporterAgentUsage\s*\([^)]*\)\s*\{[\s\S]*?\n    \},/);
assert(mUsage, "could not extract getReporterAgentUsage");
const usageMod = {};
vm.runInNewContext(`Object.assign(usageMod, { ${mUsage[0].replace(/,\s*$/, "")} })`, { usageMod });
const uses = usageMod.getReporterAgentUsage("ag-rep", {
  report_policy: {
    solo_delivery: { enabled: true, reporter_agent_id: "ag-rep" },
    squad_delivery: { enabled: false, reporter_agent_id: "ag-rep" },
  },
  squads: [
    { id: "sq1", name: "OSD Squad", report_delivery_mode: "custom", report_delivery: { enabled: true, reporter_agent_id: "ag-rep" } },
    { id: "sq2", name: "Disabled Squad", report_delivery_mode: "disabled", report_delivery: { enabled: true, reporter_agent_id: "ag-rep" } },
  ],
});
assert.deepStrictEqual(Array.from(uses), ["独立专家默认", "小队:OSD Squad"]);

// Behavioral tests for rerunJobReporter & reRenderJobReport (Fetch Response handling)
const mRerender = maJS.match(/async reRenderJobReport\s*\([^)]*\)\s*\{[\s\S]*?\n    \},/);
const mRerun = maJS.match(/async rerunJobReporter\s*\([^)]*\)\s*\{[\s\S]*?\n    \},/);
assert(mRerender && mRerun, "could not extract reRenderJobReport / rerunJobReporter");

(async () => {
  const calls = [];
  const toasts = [];
  const ctxObj = {
    multiAgentJob: { id: "task-ui-1" },
    async api(url, method, body) {
      calls.push({ url, method, body });
      if (url.includes("task-fail")) {
        return { ok: false, status: 502, async text() { return "LLM failed"; } };
      }
      return { ok: true, status: 200, async json() { return { ok: true, reporter_agent_name: "RepBot", artifacts: [{ id: "a1" }, { id: "a2" }] }; } };
    },
    toastSuccess(msg) { toasts.push(["success", msg]); },
    toastError(msg) { toasts.push(["error", msg]); },
    showToast(msg, type) { toasts.push([type, msg]); },
    async selectMultiAgentJob() {},
  };
  vm.runInNewContext(
    `Object.assign(ctxObj, { ${mRerender[0]} ${mRerun[0].replace(/,\s*$/, "")} })`,
    { ctxObj, Set, encodeURIComponent }
  );

  const btn = { disabled: false, textContent: "📝 重新生成报告" };
  await ctxObj.rerunJobReporter("task-ui-1", "docx", btn);
  assert.strictEqual(btn.disabled, false);
  assert.strictEqual(btn.textContent, "📝 重新生成报告");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls[0])), {
    url: "/api/diagnosis/task-ui-1/report/render",
    method: "POST",
    body: { rerun_reporter: true, format: "docx" },
  });
  assert(toasts.some(([t, m]) => t === "success" && m.includes("RepBot") && m.includes("2 个文件")), "expected success toast with reporter name and file count");

  toasts.length = 0;
  await ctxObj.rerunJobReporter("task-fail", "", btn);
  assert(toasts.some(([t, m]) => t === "error" && m.includes("LLM failed")), "expected error toast on 502");

  toasts.length = 0;
  await ctxObj.reRenderJobReport("task-fail", "");
  assert(toasts.some(([t, m]) => t === "error" && m.includes("LLM failed")), "reRenderJobReport must surface non-2xx errors");

  // Behavioral test: renderTaskArtifactsCard renders empty-artifact card for historical done jobs
  const mCard = maJS.match(/renderTaskArtifactsCard\s*\([^)]*\)\s*\{[\s\S]*?\n      const itemsWrap/);
  assert(mCard, "could not extract renderTaskArtifactsCard head");
  const makeEl = (tag) => ({
    tag,
    className: "",
    textContent: "",
    style: {},
    children: [],
    hidden: false,
    setAttribute() {},
    append(...nodes) { this.children.push(...nodes); },
    replaceChildren(...nodes) { this.children = nodes; },
  });
  const cardCtx = {
    canManageMultiAgentJob: () => true,
    rerunJobReporter: () => {},
    reRenderJobReport: () => {},
  };
  const cardFnSrc = mCard[0].replace(/\n      const itemsWrap$/, "\n      return true;\n    }");
  vm.runInNewContext(`Object.assign(cardCtx, { ${cardFnSrc} })`, {
    cardCtx,
    document: { createElement: makeEl },
  });

  const cDone = makeEl("div");
  const shown = cardCtx.renderTaskArtifactsCard(cDone, { id: "task-old", artifacts: [], issues: [{ status: "done" }] });
  assert.strictEqual(shown, true, "done job with empty artifacts must show report card");
  assert.strictEqual(cDone.hidden, false);
  const btnTexts = cDone.children[0].children[0].children[1].children.map(x => x.textContent);
  assert(btnTexts.some(t => t.includes("重新生成报告")), "expected 重新生成报告 button in empty-artifact card");
  assert(btnTexts.some(t => t.includes("重新渲染报告")), "expected 重新渲染报告 button in empty-artifact card");

  const cRun = makeEl("div");
  const hiddenRun = cardCtx.renderTaskArtifactsCard(cRun, { id: "task-run", artifacts: [], issues: [{ status: "in_progress" }] });
  assert.strictEqual(hiddenRun, false, "in_progress job with empty artifacts must stay hidden");
  assert.strictEqual(cRun.hidden, true);

  console.log("report delivery UI regression checks passed");
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
