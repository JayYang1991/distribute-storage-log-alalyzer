const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal", "web", "static", "index.html"), "utf8");
const rulesJs = fs.readFileSync(path.join(rootDir, "internal", "web", "static", "js", "modules", "rules.js"), "utf8");
const archivesJs = fs.readFileSync(path.join(rootDir, "internal", "web", "static", "js", "modules", "archives.js"), "utf8");

// 1. Verify HTML anchors exist
assert(html.includes('id="upload-software-version"'), "upload-software-version input should exist in index.html");
assert(html.includes('id="archive-meta-software-version"'), "archive-meta-software-version input should exist in index.html");
assert(html.includes('id="rules-subtab-btn-version-rules"'), "version-rules subtab button should exist in index.html");
assert(html.includes('id="rules-view-version-rules"'), "rules-view-version-rules container should exist in index.html");
assert(html.includes('id="modal-version-rule"'), "modal-version-rule should exist in index.html");
assert(html.includes('id="modal-version-rule-test"'), "modal-version-rule-test should exist in index.html");

// 2. Verify archives.js sends software_version on upload and edit
assert(archivesJs.includes('fd.append("software_version", versionVal)'), "uploadArchive must append software_version");
assert(archivesJs.includes("payload.software_version = softwareVersionVal"), "submitArchiveMeta must send software_version");
assert(archivesJs.includes("/reparse-version"), "archives.js must support reparse-version");

// 3. Evaluate rules.js in lightweight VM sandbox and verify switchRulesSubTab + renderVersionRules
const elements = {};
function makeEl(id) {
  if (!elements[id]) {
    elements[id] = {
      id,
      value: "",
      checked: false,
      innerText: "",
      innerHTML: "",
      style: { display: "" },
      classList: {
        _set: new Set(),
        toggle(cls, force) {
          if (force) this._set.add(cls);
          else this._set.delete(cls);
        },
        contains(cls) { return this._set.has(cls); },
      },
      children: [],
      appendChild(child) { this.children.push(child); },
    };
  }
  return elements[id];
}

const tbodyMock = makeEl("table-version-rules-tbody");
const sandbox = {
  window: { app: {} },
  document: {
    getElementById(id) { return makeEl(id); },
    querySelector(sel) {
      if (sel === "#table-version-rules tbody") return tbodyMock;
      return null;
    },
    querySelectorAll() { return []; },
    createElement(tag) { return makeEl(`${tag}_${Math.random()}`); },
    addEventListener() {},
  },
  console,
  setTimeout,
  clearTimeout,
};
sandbox.window.app = {
  escape(s) { return String(s || ""); },
  hasPermission() { return true; },
  closeMultiAgentCenter() {},
  openModal() {},
  closeModal() {},
  toast() {},
  async api() { return { ok: true, async json() { return []; } }; },
};

vm.runInNewContext(rulesJs, sandbox);
const app = sandbox.window.app;

assert.strictEqual(typeof app.switchRulesSubTab, "function");
assert.strictEqual(typeof app.renderVersionRules, "function");
assert.strictEqual(typeof app.collectVersionRuleFormPayload, "function");

app.versionRules = [
  {
    id: "v1",
    name: "Ceph OSD Version",
    software: "Ceph",
    file_pattern: "*ceph-osd*.log",
    parser_mode: "regex",
    regex_pattern: "ceph version ([0-9.]+)",
    priority: 120,
    enabled: true,
  },
];

app.switchRulesSubTab("version-rules");
assert.strictEqual(app.activeRulesSubTab, "version-rules");
assert.strictEqual(makeEl("rules-view-version-rules").style.display, "block");
assert.strictEqual(tbodyMock.children.length, 1);
assert(tbodyMock.children[0].innerHTML.includes("Ceph OSD Version"));
assert(tbodyMock.children[0].innerHTML.includes("Ceph"));

app.openEditVersionRuleModal("v1");
assert.strictEqual(makeEl("version-rule-id").value, "v1");
assert.strictEqual(makeEl("version-rule-name").value, "Ceph OSD Version");
assert.strictEqual(makeEl("version-rule-mode").value, "regex");

console.log("✔ version rules UI regression checks passed");
