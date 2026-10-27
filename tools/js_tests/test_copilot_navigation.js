require('../../internal/web/static/js/console_timestamp.js');
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");
const path = require("path");

function element() {
  const el = { style: {}, children: [], textContent: "", innerHTML: "", listeners: {},
    classList: { contains: () => false, add() {}, remove() {} },
    appendChild(child) { this.children.push(child); },
    addEventListener(name, handler) { this.listeners[name] = handler; },
    querySelector(selector) { return this.parts?.[selector] || null; } };
  return el;
}
const nodes = new Map();
const document = {
  getElementById(id) { if (!nodes.has(id)) nodes.set(id, element()); return nodes.get(id); },
  createElement() { const el = element(); el.parts = { ".copilot-action-footer": element(), button: element() }; return el; }
};
const app = { escape: String, toastError: (message) => { app.errors.push(message); }, errors: [] };
const ctx = { window: { app }, document, console, setTimeout, clearTimeout, Map, Set, URL, AbortController, TextDecoder };
vm.createContext(ctx);
vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/ai.js"), "utf8"), ctx);
const tick = () => new Promise(resolve => setImmediate(resolve));
let calls = [];
app.openArchiveChartsGallery = async (aid) => { calls.push(["gallery", aid]); };
app.openChartView = async (...args) => calls.push(["chart", ...args]);
app.renderGalleryFamilies = () => calls.push(["families"]);
app.viewFiles = async (...args) => calls.push(["files", ...args]);
app.openSingleFileAIModal = async (...args) => calls.push(["ai", ...args]);
app.galleryState = { charts: [
  { rule_id: "perf", rule_name: "perf flamegraph", file_relative_path: "node-a/perf.data" },
  { rule_id: "io", rule_name: "iostat", file_relative_path: "node-a/iostat.log" },
  { rule_id: "io", rule_name: "iostat", file_relative_path: "node-b/iostat.log" }
], families: [{ rule_id: "io", node_items: [
  {rule_id:"io",file_relative_path:"node-a/iostat.log"}, {rule_id:"io",file_relative_path:"node-b/iostat.log"}
]}] };

(async () => {
  app.executeCopilotAction({type:"open_charts",params:{archive_id:"a",chart_filter:"perf"}}, true);
  await tick();
  assert.deepStrictEqual(calls, [["gallery","a"],["chart","a","node-a/perf.data","perf","",""]]);
  calls = [];
  app.executeCopilotAction({type:"open_charts",params:{archive_id:"a",chart_filter:"iostat"}}, true);
  await tick();
  assert.deepStrictEqual(calls, [["gallery","a"],["families"]], "multiple nodes must remain selectable");
  calls = [];
  app.executeCopilotAction({type:"open_charts",params:{archive_id:"a",chart_filter:"iostat",target_files:["node-b/iostat.log"]}}, true);
  await tick();
  assert.deepStrictEqual(calls[1], ["chart","a","node-b/iostat.log","io","",""]);
  calls = [];
  app.executeCopilotAction({type:"open_single_file_ai",params:{archive_id:"a",file_candidates:["a/messages","b/messages"]}}, true);
  await tick(); assert.strictEqual(calls.length, 0, "ambiguous files must not default to the first file");
  let deleted = 0;
  app.deleteArchive = () => deleted++;
  const destructive = {action_id:"delete-choice",type:"delete_archive",execution_policy:"user_confirm",params:{archive_id:"a"}};
  app.executeCopilotAction(destructive, false);
  await tick(); assert.strictEqual(deleted,0);
  app.executeCopilotAction(destructive, true);
  await tick(); assert.strictEqual(deleted,1);
  const container = element();
  const bubble = {querySelector:() => container};
  app.api = async () => ({ok:true});
  app.renderCopilotActionCard(bubble, {type:"open_single_file_ai",action_id:"choice",execution_policy:"user_confirm",
    params:{archive_id:"a",file_candidates:["node-a/o'brien.log","node-b/o'brien.log"]}});
  const footer = container.children[0].parts[".copilot-action-footer"];
  assert.strictEqual(footer.children.length,2);
  assert.strictEqual(footer.children[1].textContent,"node-b/o'brien.log");
  await footer.children[1].listeners.click(); await tick();
  assert.deepStrictEqual(calls, [["ai","a","node-b/o'brien.log"]]);
  calls = [];
  app.renderCopilotActionCard(bubble, {type:"open_file_viewer",execution_policy:"direct_execute",params:{archive_id:"a",target_files:["node-a/messages"]}}, false);
  await tick(); assert.strictEqual(calls.length,0,"restored history must not replay actions automatically");
  const cleared = [];
  app.copilotWorkbenchState.archiveID="a";
  app.api = async (...args) => { cleared.push(args); return {ok:true}; };
  await app.clearCurrentCopilotMessages();
  assert.strictEqual(cleared[0][1], "DELETE", "clearing must delete server memory");
  console.log("PASS Copilot chart routing, node choice, file choice, mutation guard and memory reset");
})().catch(err => { console.error(err); process.exitCode=1; });

// A Copilot action must not leave its panel above the dialog it just opened.
{
  const panel = { id:"copilot-workbench-panel", style:{zIndex:"10050",display:"flex"} };
  const first = { id:"modal-one", style:{}, classList:{add(){}}, querySelector(){return null;} };
  const second = { id:"modal-two", style:{display:"none"}, classList:{add(){}}, querySelector(){return null;} };
  const modalNodes = {"modal-one":first,"modal-two":second};
  let active = [panel];
  const modalWindow = {getComputedStyle(node){return {zIndex:node.style.zIndex || "1000",display:node.style.display || "flex"};}};
  const modalContext = {window:modalWindow, localStorage:{getItem(){return null;}},document:{getElementById(id){return modalNodes[id];},querySelectorAll(){return active;},body:{style:{}}},setTimeout(){}};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname,"../../internal/web/static/js/modules/core.js"),"utf8"),modalContext);
  modalWindow.app.openModal("modal-one");
  assert(Number(first.style.zIndex)>10050,"new dialog must appear above Copilot");
  active=[panel,first];
  modalWindow.app.openModal("modal-two");
  assert(Number(second.style.zIndex)>Number(first.style.zIndex),"nested dialog must remain above the previous dialog");
  assert.equal(second.style.display,"","inline hidden dialogs must become visible");
}
