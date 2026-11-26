const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");

// 1. HTML 结构检查：侧边栏调宽分隔条、分段模式切换、视图设置菜单、过滤状态条
assert(html.includes('id="file-browser-sidebar"'), "should have #file-browser-sidebar");
assert(html.includes('id="file-browser-resizer"'), "should have #file-browser-resizer");
assert(html.includes('id="btn-mode-highlight"') && html.includes('id="btn-mode-filter"'), "should have segmented mode buttons");
assert(html.includes('id="viewer-view-settings-menu"'), "should have #viewer-view-settings-menu");
assert(html.includes('id="viewer-filter-status-banner"'), "should have #viewer-filter-status-banner");
assert(html.includes('id="btn-viewer-wrap"') && html.includes('id="viewer-font-size-label"'), "should preserve wrap and font size controls inside view menu");

// 2. CSS 样式检查
assert(css.includes(".file-browser-resizer"), "CSS should define .file-browser-resizer");
assert(css.includes(".viewer-view-settings-menu"), "CSS should define .viewer-view-settings-menu");
assert(css.includes(".viewer-filter-status-banner"), "CSS should define .viewer-filter-status-banner");

// 3. 行为检查：通过 vm 加载 viewer/core 方法片段验证 Esc 分层与过滤状态条联动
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
    },
    focus() {},
    select() {},
    blur() { this._blurred = true; },
    querySelector() { return null; }
  };
}

const elements = {
  "viewer-search-filter-mode": createFakeElement("viewer-search-filter-mode"),
  "viewer-filter-input-wrap": createFakeElement("viewer-filter-input-wrap", "none"),
  "viewer-search-kw": createFakeElement("viewer-search-kw"),
  "viewer-filter-kw": createFakeElement("viewer-filter-kw"),
  "viewer-filter-status-banner": createFakeElement("viewer-filter-status-banner", "none"),
  "viewer-filter-status-text": createFakeElement("viewer-filter-status-text"),
  "btn-mode-highlight": createFakeElement("btn-mode-highlight"),
  "btn-mode-filter": createFakeElement("btn-mode-filter"),
  "viewer-view-settings-menu": createFakeElement("viewer-view-settings-menu", "none"),
  "tab-list-dropdown": createFakeElement("tab-list-dropdown", "none"),
  "viewer-jump-lineno": createFakeElement("viewer-jump-lineno"),
  "modal-file-browser": createFakeElement("modal-file-browser")
};
elements["modal-file-browser"].classList.add("active");

const viewerMethodsMatch = viewerSrc.match(/(onViewerFilterModeChange\(\)[\s\S]*?updateViewerFilterBanner\(\)\s*\{[\s\S]*?\n  \},)/);
assert(viewerMethodsMatch, "should locate viewer filter mode methods");

const ctx = {
  document: {
    getElementById: (id) => elements[id] || null,
    querySelectorAll: (sel) => {
      if (sel === ".modal-overlay.active") return [elements["modal-file-browser"]];
      return [];
    },
    activeElement: null
  },
  window: { getComputedStyle: () => ({ zIndex: "1000" }) },
  localStorage: { getItem: () => null, setItem: () => {} },
  app: {
    viewerIsFilterMode: false,
    viewerLevelFilter: "ALL",
    currentViewingFile: null,
    executeViewerFileFilter() {},
    loadFileContent() {}
  }
};

vm.runInNewContext(`Object.assign(app, { ${viewerMethodsMatch[1]} });`, ctx);

// 切换至过滤模式
ctx.app.setViewerSearchMode(true);
assert.strictEqual(ctx.app.viewerIsFilterMode, true);
assert.strictEqual(elements["viewer-search-filter-mode"].checked, true);
assert.strictEqual(elements["viewer-filter-status-banner"].style.display, "flex");
assert.strictEqual(elements["btn-mode-filter"].classList.contains("active"), true);
assert.strictEqual(elements["btn-mode-highlight"].classList.contains("active"), false);

// 复位过滤模式
elements["viewer-filter-kw"].value = "timeout";
ctx.app.resetViewerFilterMode();
assert.strictEqual(ctx.app.viewerIsFilterMode, false);
assert.strictEqual(elements["viewer-filter-kw"].value, "");
assert.strictEqual(elements["viewer-filter-status-banner"].style.display, "none");
assert.strictEqual(elements["btn-mode-highlight"].classList.contains("active"), true);

// 验证 core.js 中包含 Ctrl/Cmd+G 跳转和 Esc 分层退出过滤逻辑
assert(coreSrc.includes('e.key === "g" || e.key === "G"'), "core.js should support Ctrl/Cmd+G jump to line");
assert(coreSrc.includes("this.viewerIsFilterMode && this.resetViewerFilterMode"), "core.js Esc should exit filter mode first");

console.log("✔ test_viewer_ux_batch1.js passed");
