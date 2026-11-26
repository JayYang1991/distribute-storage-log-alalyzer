const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const archivesSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/archives.js"), "utf8");

// 1. HTML 结构检查
assert(html.includes('id="modal-append-archive"'), "should have #modal-append-archive");
assert(html.includes('id="append-archive-files"'), "should have #append-archive-files");
assert(html.includes('id="append-archive-history-list"'), "should have #append-archive-history-list");
assert(html.includes('id="btn-append-modal-archive"'), "should have #btn-append-modal-archive");

// 2. archives.js 交互与状态检查
assert(archivesSrc.includes("openAppendArchiveModal"), "archives.js should expose openAppendArchiveModal");
assert(archivesSrc.includes("submitAppendArchive"), "archives.js should expose submitAppendArchive");
assert(archivesSrc.includes('a.status === "merging"'), "archives.js should render merging status badge");

const fnMatch = archivesSrc.match(/(openAppendArchiveModal\(archiveID\)\s*\{[\s\S]*?\n  \},)/);
assert(fnMatch, "should locate openAppendArchiveModal");

const elMap = {
  "append-archive-target-id": { value: "" },
  "append-archive-target-name": { innerText: "" },
  "append-archive-revision-badge": { innerText: "" },
  "append-archive-files": { value: "old.tar.gz" },
  "append-archive-progress-wrap": { style: { display: "block" } },
  "append-archive-history-list": { innerHTML: "" }
};

let openedModalId = "";
const ctx = {
  document: { getElementById: (id) => elMap[id] || null },
  app: {
    archives: [
      {
        id: "arc_123",
        filename: "cluster.tar.gz",
        revision: 3,
        merge_history: [
          { append_id: "a1", filename: "node2.tar.gz", added_files: 4, added_lines: 120, operator: "admin", append_time: "2026-11-26T10:00:00Z" }
        ]
      }
    ],
    escape: (s) => String(s),
    openModal: (id) => { openedModalId = id; },
    closeAllArchiveDropdowns() {},
    toastInfo() {}
  }
};

vm.runInNewContext(`Object.assign(app, { ${fnMatch[1]} });`, ctx);
ctx.app.openAppendArchiveModal("arc_123");

assert.strictEqual(openedModalId, "modal-append-archive");
assert.strictEqual(elMap["append-archive-target-id"].value, "arc_123");
assert.strictEqual(elMap["append-archive-target-name"].innerText, "cluster.tar.gz");
assert.strictEqual(elMap["append-archive-revision-badge"].innerText, "v3");
assert(elMap["append-archive-history-list"].innerHTML.includes("node2.tar.gz"), "should render merge history entry");

console.log("✔ test_archive_append_ui.js passed");
