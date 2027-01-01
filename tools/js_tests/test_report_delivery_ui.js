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

// JS methods & integrations
for (const fn of ["getReporterAgentUsage", "applyReporterAgentPreset", "renderReportDeliveryPanel", "updateReportDeliveryHints", "readReportDeliveryPanel", "reRenderJobReport", "previewReportArtifactHTML"]) {
  assert(maJS.includes(fn), `multi_agent.js missing ${fn}`);
}
assert(maJS.includes("solo_delivery") && maJS.includes("squad_delivery"), "multi_agent.js must serialize global delivery policies");
assert(maJS.includes("重新渲染报告"), "multi_agent.js must include 重新渲染报告 button");
assert(sqJS.includes("onSquadReportDeliveryModeChange"), "squads.js missing onSquadReportDeliveryModeChange");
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

console.log("report delivery UI regression checks passed");
