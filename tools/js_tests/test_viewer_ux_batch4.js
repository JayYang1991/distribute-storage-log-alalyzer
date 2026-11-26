const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");

// 1. HTML 与 CSS 检查
assert(html.includes('id="btn-viewer-split"'), "should have #btn-viewer-split");
assert(html.includes('id="viewer-split-pane"'), "should have #viewer-split-pane");
assert(html.includes('id="viewer-split-file-select"'), "should have #viewer-split-file-select");
assert(html.includes('id="viewer-split-sync-scroll"'), "should have #viewer-split-sync-scroll");
assert(css.includes(".viewer-panes-container"), "CSS should define .viewer-panes-container");
assert(css.includes(".viewer-split-pane"), "CSS should define .viewer-split-pane");

// 2. 分屏切换与候选文件填充逻辑检查
const splitMatch = viewerSrc.match(/(toggleViewerSplitMode\(forceState\)\s*\{[\s\S]*?initSplitSyncScroll\(\)\s*\{[\s\S]*?\n  \},)/);
assert(splitMatch, "should locate split view methods");

const splitPane = { style: { display: "none" } };
const splitBtnClasses = new Set();
const splitBtn = {
  classList: {
    _s: splitBtnClasses,
    toggle(c, force) {
      if (force) splitBtnClasses.add(c);
      else splitBtnClasses.delete(c);
    }
  }
};
const splitSelect = { innerHTML: "", value: "" };
let loadedSpec = "";

const ctx = {
  document: {
    getElementById: (id) => {
      if (id === "viewer-split-pane") return splitPane;
      if (id === "btn-viewer-split") return splitBtn;
      if (id === "viewer-split-file-select") return splitSelect;
      if (id === "viewer-content") return { dataset: {}, addEventListener() {} };
      if (id === "viewer-split-content") return { dataset: {}, addEventListener() {} };
      return null;
    }
  },
  app: {
    viewerSplitActive: false,
    currentViewingArchiveID: "arch-1",
    currentViewingFile: { archiveID: "arch-1", relPath: "osd.0.log" },
    openedTabs: [
      { archiveID: "arch-1", relPath: "osd.0.log" },
      { archiveID: "arch-1", relPath: "osd.1.log" }
    ],
    browserFiles: [],
    escape: (s) => String(s),
    loadSplitPaneFile(spec) { loadedSpec = spec; }
  }
};

// Replace loadSplitPaneFile only after evaluating splitMatch so we test toggle + populate
const toggleAndPopulateMatch = viewerSrc.match(/(toggleViewerSplitMode\(forceState\)\s*\{[\s\S]*?populateSplitFileOptions\(\)\s*\{[\s\S]*?\n  \},)/);
assert(toggleAndPopulateMatch, "should locate toggleViewerSplitMode and populateSplitFileOptions");

vm.runInNewContext(`Object.assign(app, { ${toggleAndPopulateMatch[1]} initSplitSyncScroll() {} });`, ctx);

ctx.app.toggleViewerSplitMode(true);
assert.strictEqual(ctx.app.viewerSplitActive, true);
assert.strictEqual(splitPane.style.display, "flex");
assert.strictEqual(loadedSpec, "arch-1::osd.1.log");

ctx.app.toggleViewerSplitMode(false);
assert.strictEqual(ctx.app.viewerSplitActive, false);
assert.strictEqual(splitPane.style.display, "none");

console.log("✔ test_viewer_ux_batch4.js passed");
