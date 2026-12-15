const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");

function createFakeElement(id, initialDisplay = "") {
  return {
    id,
    value: "",
    checked: false,
    placeholder: "",
    innerText: "",
    style: { display: initialDisplay },
    classList: {
      _set: new Set(),
      add(c) { this._set.add(c); },
      remove(c) { this._set.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (this._set.has(c)) this._set.delete(c); else this._set.add(c);
        } else if (force) this._set.add(c); else this._set.delete(c);
      },
      contains(c) { return this._set.has(c); }
    }
  };
}

const pills = [
  createFakeElement("pill-level-all"),
  createFakeElement("pill-level-error"),
  createFakeElement("pill-level-warn"),
  createFakeElement("pill-level-info")
];
pills[0].classList.add("active");

const elements = {
  "viewer-search-filter-mode": createFakeElement("viewer-search-filter-mode"),
  "viewer-filter-input-wrap": createFakeElement("viewer-filter-input-wrap", "none"),
  "viewer-filter-kw": createFakeElement("viewer-filter-kw"),
  "viewer-search-kw": createFakeElement("viewer-search-kw"),
  "viewer-filter-badge": createFakeElement("viewer-filter-badge", "none"),
  "viewer-search-counter": createFakeElement("viewer-search-counter"),
  "viewer-filter-status-banner": createFakeElement("viewer-filter-status-banner", "none"),
  "viewer-filter-status-text": createFakeElement("viewer-filter-status-text"),
  "btn-mode-highlight": createFakeElement("btn-mode-highlight"),
  "btn-mode-filter": createFakeElement("btn-mode-filter"),
  "btn-viewer-nav-top": createFakeElement("btn-viewer-nav-top"),
  "btn-viewer-nav-bottom": createFakeElement("btn-viewer-nav-bottom")
};

const setLevelMatch = coreSrc.match(/(setViewerLevelFilter\(lvl\)\s*\{[\s\S]*?\n  \},)/);
assert(setLevelMatch, "should locate setViewerLevelFilter in core.js");

const bannerMatch = viewerSrc.match(/(updateViewerFilterBanner\(\)\s*\{[\s\S]*?\n  \},)/);
assert(bannerMatch, "should locate updateViewerFilterBanner in viewer.js");

let filterCalls = 0;
let loadCalls = [];
let abortedCount = 0;

const ctx = {
  document: {
    getElementById: (id) => elements[id] || null,
    querySelectorAll: (sel) => (sel === ".v-level-pill" ? pills : [])
  },
  app: {
    currentViewingFile: { archiveID: "arch-1", relPath: "logs/osd.log", size: 2048 },
    viewerLevelFilter: "ALL",
    viewerIsFilterMode: false,
    viewerFileSearchHits: [],
    viewerFileAllHits: [],
    viewerFileSearchIndex: -1,
    viewerFilterAbortCtrl: { abort() { abortedCount++; } },
    executeViewerFileFilter() {
      filterCalls++;
      // 模拟过滤执行后设置过滤徽章与计数
      elements["viewer-filter-badge"].style.display = "inline-block";
      elements["viewer-filter-badge"].innerText = "共 3 行";
      elements["viewer-search-counter"].innerText = "共 3 行";
      this.viewerFileSearchHits = [{ line_number: 10 }, { line_number: 25 }, { line_number: 40 }];
      this.viewerFileAllHits = this.viewerFileSearchHits;
    },
    loadFileContent(archiveID, relPath, size, jumpLine, searchKw) {
      loadCalls.push({ archiveID, relPath, size, jumpLine, searchKw });
    }
  }
};

vm.runInNewContext(`Object.assign(app, { ${setLevelMatch[1]} ${bannerMatch[1]} });`, ctx);

// 1. 点击 ERROR：激活过滤模式并执行过滤
ctx.app.setViewerLevelFilter("ERROR");
assert.strictEqual(ctx.app.viewerLevelFilter, "ERROR");
assert.strictEqual(ctx.app.viewerIsFilterMode, true);
assert.strictEqual(elements["viewer-search-filter-mode"].checked, true);
assert.strictEqual(filterCalls, 1);
assert.strictEqual(loadCalls.length, 0);
assert.strictEqual(pills[1].classList.contains("active"), true);

// 2. 点击回 ALL（无过滤词）：应退出过滤模式并调用 loadFileContent 恢复全部日志显示
ctx.app.setViewerLevelFilter("ALL");
assert.strictEqual(ctx.app.viewerLevelFilter, "ALL");
assert.strictEqual(ctx.app.viewerIsFilterMode, false);
assert.strictEqual(elements["viewer-search-filter-mode"].checked, false);
assert.strictEqual(elements["viewer-filter-input-wrap"].style.display, "none");
assert.strictEqual(elements["viewer-filter-badge"].style.display, "none");
assert.strictEqual(elements["viewer-filter-status-banner"].style.display, "none");
assert.strictEqual(elements["viewer-search-counter"].innerText, "0 / 0");
assert.strictEqual(abortedCount, 1);
assert.strictEqual(filterCalls, 1, "should not re-run executeViewerFileFilter when returning to ALL without filter keyword");
assert.strictEqual(loadCalls.length, 1, "should call loadFileContent to restore full log view");
assert.strictEqual(loadCalls[0].archiveID, "arch-1");
assert.strictEqual(loadCalls[0].relPath, "logs/osd.log");
assert.strictEqual(pills[0].classList.contains("active"), true);
assert.strictEqual(pills[1].classList.contains("active"), false);

// 3. 若过滤输入框有关键字时点击 ERROR 再点击 ALL：应保持过滤模式并按关键字全级别过滤
elements["viewer-filter-kw"].value = "timeout";
ctx.app.setViewerLevelFilter("ERROR");
assert.strictEqual(filterCalls, 2);
ctx.app.setViewerLevelFilter("ALL");
assert.strictEqual(ctx.app.viewerLevelFilter, "ALL");
assert.strictEqual(ctx.app.viewerIsFilterMode, true);
assert.strictEqual(filterCalls, 3, "should stay in filter mode when filter keyword is non-empty");
assert.strictEqual(loadCalls.length, 1, "should not reset to full file view when filter keyword is non-empty");

console.log("✔ test_viewer_level_filter_all.js passed");
