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
assert(html.includes('id="modal-archive-version"'), "modal-archive-version should exist in index.html");
assert(html.includes('id="form-archive-version"'), "form-archive-version should exist in index.html");
assert(html.includes('id="archive-version-input"'), "archive-version-input should exist in index.html");
assert(html.includes('id="btn-reparse-archive-version"'), "btn-reparse-archive-version should exist in index.html");
assert(html.includes('id="rules-subtab-btn-version-rules"'), "version-rules subtab button should exist in index.html");
assert(html.includes('id="rules-view-version-rules"'), "rules-view-version-rules container should exist in index.html");
assert(html.includes('id="modal-version-rule"'), "modal-version-rule should exist in index.html");
assert(html.includes('id="modal-version-rule-test"'), "modal-version-rule-test should exist in index.html");
assert(html.includes('<select class="form-control" id="version-rule-software" required>'), "version-rule-software must be a required select dropdown");
assert(html.includes('<th>服务名称</th>'), "version rules table header must display 服务名称");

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

app.categories = [
  { id: "cat_generic", name: "Generic", remark: "通用 Linux" },
  { id: "cat_ceph", name: "Ceph", remark: "Ceph 分布式存储" },
];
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
assert.strictEqual(makeEl("version-rule-software").value, "Ceph");
assert(makeEl("version-rule-software").innerHTML.includes('value="Generic"'), "service dropdown must include defined Generic service");
assert(makeEl("version-rule-software").innerHTML.includes('value="Ceph"'), "service dropdown must include defined Ceph service");
assert.strictEqual(makeEl("version-rule-mode").value, "regex");

app.openCreateVersionRuleModal();
assert.strictEqual(makeEl("version-rule-software").value, "");
assert(makeEl("version-rule-software").innerHTML.includes('value="Ceph"'), "create modal must populate defined services");

// 4. Evaluate archives.js in lightweight VM sandbox and verify post-upload manual version editing & skip behavior
const archiveEls = {};
function makeArchiveEl(id) {
  if (!archiveEls[id]) {
    archiveEls[id] = {
      id,
      value: "",
      disabled: false,
      innerText: "",
      innerHTML: "",
      title: "",
      style: { display: "" },
      classList: {
        _set: new Set(),
        add(c) { this._set.add(c); },
        remove(c) { this._set.delete(c); },
        toggle(c, f) { if (f) this._set.add(c); else this._set.delete(c); },
        contains(c) { return this._set.has(c); },
      },
      children: [],
      appendChild(child) { this.children.push(child); },
      focus() {},
      addEventListener() {},
    };
  }
  return archiveEls[id];
}

const allArchivesTbody = makeArchiveEl("table-all-archives-tbody");
const recentArchivesTbody = makeArchiveEl("table-recent-archives-tbody");
const apiCalls = [];
const toastCalls = [];

const archiveSandbox = {
  window: { app: {}, addEventListener() {} },
  document: {
    getElementById(id) { return makeArchiveEl(id); },
    querySelector(sel) {
      if (sel === "#table-all-archives tbody") return allArchivesTbody;
      if (sel === "#table-recent-archives tbody") return recentArchivesTbody;
      return null;
    },
    querySelectorAll() { return []; },
    createElement(tag) { return makeArchiveEl(`${tag}_${Math.random()}`); },
    addEventListener() {},
  },
  console,
  setTimeout,
  clearTimeout,
};

let openedModalId = "";
let closedModalId = "";
archiveSandbox.window.app = {
  escape(s) { return String(s || ""); },
  currentUser: { username: "admin", role: "admin" },
  archiveScope: "all",
  archiveFilterText: "",
  archiveSortCol: "",
  archiveSortDir: "desc",
  archives: [
    {
      id: "arc_no_ver",
      filename: "cluster-a.tar.gz",
      username: "admin",
      size: 1048576,
      status: "ready",
      tags: ["tag-a"],
      upload_time: "2026-12-01T10:00:00Z",
      software_version: "",
      software_version_source: "",
    },
    {
      id: "arc_manual_ver",
      filename: "cluster-b.tar.gz",
      username: "admin",
      size: 2097152,
      status: "ready",
      tags: ["tag-b"],
      upload_time: "2026-12-02T10:00:00Z",
      software_version: "Ceph 18.2.2",
      software_version_source: "manual",
    },
  ],
  openModal(id) { openedModalId = id; },
  closeModal(id) { closedModalId = id; },
  toastSuccess(msg) { toastCalls.push({ type: "success", msg }); },
  toastInfo(msg) { toastCalls.push({ type: "info", msg }); },
  toastError(msg) { toastCalls.push({ type: "error", msg }); },
  loadArchives() {},
  async api(url, method = "GET", body = null) {
    apiCalls.push({ url, method, body });
    if (url.endsWith("/reparse-version")) {
      return {
        ok: true,
        async json() {
          return {
            status: "skipped",
            skipped: true,
            message: "已手动设置软件版本号，已跳过版本检测脚本",
            software_version: "Ceph 18.2.2",
            software_version_source: "manual",
          };
        },
      };
    }
    return { ok: true, async json() { return {}; } };
  },
};

vm.runInNewContext(archivesJs, archiveSandbox);
const archiveApp = archiveSandbox.window.app;
archiveApp.renderArchives();

assert.strictEqual(allArchivesTbody.children.length, 2);
assert.strictEqual(recentArchivesTbody.children.length, 2);
const allHtml = allArchivesTbody.children.map(c => c.innerHTML).join("\n");
const recentHtml = recentArchivesTbody.children.map(c => c.innerHTML).join("\n");
assert(allHtml.includes("openEditArchiveVersionModal('arc_no_ver')"), "all-archives table must allow setting version on archive without version");
assert(allHtml.includes("openEditArchiveVersionModal('arc_manual_ver')"), "all-archives table must allow editing existing version");
assert(allHtml.includes("✏️ 编辑软件版本"), "all-archives dropdown must include 编辑软件版本");
assert(recentHtml.includes("openEditArchiveVersionModal('arc_no_ver')"), "recent-archives table must render clickable version pill");
assert(recentHtml.includes("✏️ 编辑软件版本"), "recent-archives dropdown must include 编辑软件版本");

archiveApp.openEditArchiveVersionModal("arc_no_ver");
assert.strictEqual(openedModalId, "modal-archive-version");
assert.strictEqual(makeArchiveEl("archive-version-id").value, "arc_no_ver");
makeArchiveEl("archive-version-input").value = "StorX 3.5.0";

(async () => {
  await archiveApp.submitArchiveVersion();
  assert.strictEqual(closedModalId, "modal-archive-version");
  const putCall = apiCalls.find(c => c.url === "/api/archives/arc_no_ver" && c.method === "PUT");
  assert(putCall, "submitArchiveVersion must send PUT /api/archives/{id}");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(putCall.body)), { software_version: "StorX 3.5.0" });

  await archiveApp.reparseArchiveVersion("arc_manual_ver");
  const skippedToast = toastCalls.find(t => t.type === "info" && t.msg.includes("已跳过版本检测脚本"));
  assert(skippedToast, "reparseArchiveVersion must show toastInfo when detection script is skipped");

  console.log("✔ version rules UI regression checks passed");
})().catch(err => {
  console.error(err);
  process.exit(1);
});
