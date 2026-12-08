const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");

// 1. HTML / CSS / 快捷键结构检查
assert(html.includes('id="btn-viewer-nav-top"'), "should have #btn-viewer-nav-top");
assert(html.includes('id="btn-viewer-nav-bottom"'), "should have #btn-viewer-nav-bottom");
assert(html.includes('id="btn-viewer-nav-return"'), "should have #btn-viewer-nav-return");
assert(css.includes(".v-sentinel.v-sentinel-top"), "CSS should define .v-sentinel.v-sentinel-top");
assert(css.includes(".v-float-btn.v-float-return"), "CSS should define .v-float-btn.v-float-return");
assert(coreSrc.includes('e.key === "Home"') && coreSrc.includes("this.scrollViewerToTop"), "core.js should bind Ctrl/Cmd+Home");
assert(coreSrc.includes('e.key === "End"') && coreSrc.includes("this.scrollViewerToBottom"), "core.js should bind Ctrl/Cmd+End");

function makeFakeElement(id, initialDisplay = "") {
  const classes = new Set();
  return {
    id,
    value: "",
    innerText: "",
    innerHTML: "",
    title: "",
    disabled: false,
    scrollTop: 0,
    scrollHeight: 1200,
    clientHeight: 400,
    offsetHeight: 22,
    children: [],
    dataset: {},
    style: { display: initialDisplay },
    firstElementChild: null,
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c); else classes.add(c);
        } else if (force) classes.add(c); else classes.delete(c);
      },
      contains(c) { return classes.has(c); }
    },
    appendChild(child) {
      if (child && child._children) {
        this.children.push(...child._children);
      } else if (child) {
        this.children.push(child);
      }
      this.firstElementChild = this.children[0] || null;
    },
    scrollTo(opts) {
      this._lastScrollTo = opts;
      if (opts && typeof opts.top === "number") this.scrollTop = opts.top;
    },
    scrollIntoView() {}
  };
}

// 2. 提取核心方法到 VM 中进行行为测试
const loadMatch = viewerSrc.match(/(async loadFileContent\([\s\S]*?\n  \},)/);
assert(loadMatch, "should locate loadFileContent");
const loadSrc = loadMatch[1];

const statusMatch = viewerSrc.match(/(updateViewerStatusUI\(\)\s*\{[\s\S]*?\n  \},)/);
assert(statusMatch, "should locate updateViewerStatusUI");

const navMatch = viewerSrc.match(/(scrollViewerToTop\(\)[\s\S]*?async jumpToTimestamp\(\)\s*\{[\s\S]*?\n  \},)/);
assert(navMatch, "should locate viewer navigation methods");

(async () => {
  // 场景 A & B: 测试 <4MB 文件 (totalLines=0, hasMore=true) 与已在尾部 (hasMore=false) 以及过滤模式 & 返回跳前位置
  const btnTop = makeFakeElement("btn-viewer-nav-top");
  const btnBottom = makeFakeElement("btn-viewer-nav-bottom");
  const btnReturn = makeFakeElement("btn-viewer-nav-return", "none");
  const viewerEl = makeFakeElement("viewer-content");
  viewerEl.scrollTop = 1000;
  viewerEl.scrollHeight = 5000;
  viewerEl.clientHeight = 400;

  let loadCalls = [];
  let filterJumps = [];
  let resolvePendingLoad;

  const ctxNav = {
    document: {
      getElementById: (id) => {
        if (id === "viewer-content") return viewerEl;
        if (id === "btn-viewer-nav-top") return btnTop;
        if (id === "btn-viewer-nav-bottom") return btnBottom;
        if (id === "btn-viewer-nav-return") return btnReturn;
        return null;
      },
      querySelector: () => null,
      querySelectorAll: () => []
    },
    Promise,
    app: {
      viewerIsFilterMode: false,
      currentViewingFile: { archiveID: "a1", relPath: "small.log", size: 120000 },
      viewerStream: {
        baseStartLine: 1,
        renderedStartIdx: 0,
        topSpacerHeight: 0,
        rowHeight: 22,
        hasMore: true,
        totalLines: 0, // < 4MB 文件未生成稀疏索引时为 0
        batchSize: 500,
        loadedLines: Array.from({ length: 500 }, (_, i) => `line ${i + 1}`)
      },
      loadFileContent(a, p, s, targetLine, kw, startLine, limit) {
        loadCalls.push({ a, p, s, targetLine, kw, startLine, limit });
        return new Promise((resolve) => {
          resolvePendingLoad = resolve;
        });
      },
      jumpToFilteredIndex(idx) { filterJumps.push(idx); }
    }
  };

  vm.runInNewContext(`Object.assign(app, { ${navMatch[1]} });`, ctxNav);

  // 点击尾部按钮：即使 totalLines === 0，只要 hasMore === true 也应触发负数 startLine=-500
  ctxNav.app.scrollViewerToBottom();
  assert.strictEqual(loadCalls.length, 1);
  assert.strictEqual(loadCalls[0].targetLine, 0);
  assert.strictEqual(loadCalls[0].startLine, -500);
  assert.strictEqual(loadCalls[0].limit, 500);
  assert.strictEqual(btnBottom.disabled, true, "loading tail should disable button");
  assert(btnBottom.innerText.includes("加载尾部"), "loading tail should show spinner text");
  assert.strictEqual(ctxNav.app.viewerJumpReturnLine, 46, "should record visible line before jump");
  assert.strictEqual(btnReturn.style.display, "inline-flex", "should reveal return button");

  // 防重入：加载未完成时再次点击不重复发起请求
  ctxNav.app.scrollViewerToBottom();
  assert.strictEqual(loadCalls.length, 1, "should guard against concurrent tail clicks");

  resolvePendingLoad();
  await new Promise(r => setImmediate(r));
  assert.strictEqual(btnBottom.disabled, false, "should re-enable tail button after completion");
  assert.strictEqual(btnBottom.innerText, "↓ 尾部");

  // 点击返回跳前位置按钮
  ctxNav.app.returnToPreviousViewerLine();
  assert.strictEqual(btnReturn.style.display, "none", "return button should hide after jump back");
  assert.strictEqual(loadCalls.length, 2);
  assert.strictEqual(loadCalls[1].targetLine, 46);

  // 已在真实文件尾 (hasMore: false)：直接滚到底部，不再发请求
  ctxNav.app.viewerStream.hasMore = false;
  viewerEl.scrollTop = 100;
  ctxNav.app.scrollViewerToBottom();
  assert.strictEqual(loadCalls.length, 2, "should not reload when already at tail");
  assert.strictEqual(viewerEl._lastScrollTo.top, 5000);

  // 过滤模式：尾部跳最后一条命中，顶部跳第一条命中
  ctxNav.app.viewerIsFilterMode = true;
  ctxNav.app.viewerSearchTotalHits = 42;
  ctxNav.app.scrollViewerToBottom();
  ctxNav.app.scrollViewerToTop();
  assert.deepStrictEqual(filterJumps, [41, 0]);
  assert.strictEqual(loadCalls.length, 2, "filter mode should not reload raw file");

  // 场景 C & D: 完整验证 loadFileContent(startLine=-500) 对服务端返回的处理、顶部/底部哨兵及全量态区别
  const els = {
    "viewer-content": makeFakeElement("viewer-content"),
    "viewer-filepath": makeFakeElement("viewer-filepath"),
    "viewer-meta": makeFakeElement("viewer-meta"),
    "viewer-scroll-status": makeFakeElement("viewer-scroll-status"),
    "btn-toggle-csv-view": makeFakeElement("btn-toggle-csv-view"),
    "csv-viewer-wrapper": makeFakeElement("csv-viewer-wrapper"),
    "viewer-panes-container": makeFakeElement("viewer-panes-container"),
    "viewer-search-bar": makeFakeElement("viewer-search-bar"),
    "file-viewer-header": makeFakeElement("file-viewer-header"),
    "viewer-search-view": makeFakeElement("viewer-search-view"),
    "viewer-floating-nav": makeFakeElement("viewer-floating-nav"),
    "btn-viewer-split": makeFakeElement("btn-viewer-split"),
    "btn-viewer-nav-top": makeFakeElement("btn-viewer-nav-top"),
    "btn-viewer-nav-bottom": makeFakeElement("btn-viewer-nav-bottom"),
    "btn-viewer-nav-return": makeFakeElement("btn-viewer-nav-return", "none"),
    "v-lines-container": null,
    "v-top-sentinel": null,
    "v-bottom-sentinel": null
  };
  els["viewer-content"].scrollHeight = 8800;

  let currentResponse = {
    start_line: 1501,
    total_lines: 2000,
    has_more: false,
    lines: Array.from({ length: 500 }, (_, i) => `tail line ${1501 + i}`)
  };

  let containerEl = null;
  let topSentinelEl = null;
  let bottomSentinelEl = null;

  const ctxLoad = {
    document: {
      getElementById: (id) => {
        if (id === "v-lines-container") return containerEl;
        if (id === "v-top-sentinel") return topSentinelEl;
        if (id === "v-bottom-sentinel") return bottomSentinelEl;
        return els[id] || null;
      },
      querySelectorAll: () => [],
      createDocumentFragment: () => {
        const frag = { _children: [], appendChild(c) { this._children.push(c); } };
        return frag;
      }
    },
    requestAnimationFrame: () => {},
    setTimeout: () => {},
    clearTimeout: () => {},
    app: {
      escape: (s) => String(s),
      csvState: { active: false, rows: [] },
      browserFiles: [{ relative_path: "osd.log", size: 204800, line_count: 0 }],
      renderViewerTabs() {},
      checkFileChartRule() {},
      createLineElement(lineNo, text) {
        return { id: `v-line-${lineNo}`, lineNo, text, offsetHeight: 22 };
      },
      api: async () => ({
        ok: true,
        json: async () => currentResponse
      })
    }
  };

  // 当 loadFileContent 重置 viewer.innerHTML 后挂接子哨兵模拟 DOM
  Object.defineProperty(els["viewer-content"], "innerHTML", {
    set() {
      topSentinelEl = makeFakeElement("v-top-sentinel", "none");
      containerEl = makeFakeElement("v-lines-container");
      bottomSentinelEl = makeFakeElement("v-bottom-sentinel");
    },
    get() { return ""; }
  });

  vm.runInNewContext(`Object.assign(app, { ${loadSrc} ${statusMatch[1]} });`, ctxLoad);

  await ctxLoad.app.loadFileContent("a1", "osd.log", 204800, 0, "", -500, 500);
  assert.strictEqual(ctxLoad.app.viewerStream.baseStartLine, 1501);
  assert.strictEqual(ctxLoad.app.viewerStream.totalLines, 2000);
  assert.strictEqual(els["viewer-content"].scrollTop, 8800, "tail load should scroll to exact bottom");
  assert.strictEqual(els["viewer-scroll-status"].innerText, "已定位至文件尾部");
  assert.strictEqual(topSentinelEl.style.display, "flex", "top sentinel should show remaining earlier lines");
  assert(topSentinelEl.innerHTML.includes("1,500"), "top sentinel should indicate 1,500 earlier lines");
  assert(els["viewer-meta"].innerText.includes("100%"), "meta should show 100% progress at tail");
  assert(bottomSentinelEl.innerHTML.includes("已到达文件尾部"), "bottom sentinel should clarify file tail reached");

  // 场景 D: 小文件从第 1 行全文加载完毕
  currentResponse = {
    start_line: 1,
    total_lines: 30,
    has_more: false,
    lines: Array.from({ length: 30 }, (_, i) => `short line ${i + 1}`)
  };
  await ctxLoad.app.loadFileContent("a1", "tiny.log", 1024, 0, "", 1, 500);
  assert.strictEqual(els["viewer-scroll-status"].innerText, "已加载全部内容");
  assert.strictEqual(topSentinelEl.style.display, "none", "top sentinel should hide when starting at line 1");
  assert(bottomSentinelEl.innerHTML.includes("全部日志已就绪"));

  console.log("✔ test_viewer_true_tail.js passed");
})();
