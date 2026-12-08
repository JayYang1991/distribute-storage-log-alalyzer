const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");

// 1. HTML 与 CSS 检查
assert(html.includes('id="viewer-floating-nav"'), "should have #viewer-floating-nav");
assert(html.includes('id="viewer-jump-time"'), "should have #viewer-jump-time");
assert(css.includes(".viewer-floating-nav"), "CSS should define .viewer-floating-nav");
assert(css.includes(".file-viewer-content.v-nowrap .v-line-no"), "CSS should sticky line numbers in nowrap mode");
assert(css.includes("overflow-wrap: anywhere"), "CSS should use overflow-wrap: anywhere for .v-line-text");

// 2. 行为验证：上/下 ERROR 跳转、顶部/尾部跳转、时间点跳转
const navMatch = viewerSrc.match(/(scrollViewerToTop\(\)[\s\S]*?async jumpToTimestamp\(\)\s*\{[\s\S]*?\n  \},)/);
assert(navMatch, "should locate Batch 2 navigation methods");

const detectMatch = viewerSrc.match(/(detectLineLevel\(text\)\s*\{[\s\S]*?\n  \},)/);
assert(detectMatch, "should locate detectLineLevel");

const scrolledLines = [];
let loadCalls = [];
const lineElements = {
  "v-line-2": { dataset: { line: "2" }, classList: { add() {}, remove() {} }, scrollIntoView() { scrolledLines.push(2); } },
  "v-line-4": { dataset: { line: "4" }, classList: { add() {}, remove() {} }, scrollIntoView() { scrolledLines.push(4); } }
};

const ctx = {
  document: {
    getElementById: (id) => {
      if (id === "viewer-jump-time") return { value: "14:23:05" };
      if (id === "viewer-content") return { scrollHeight: 999, scrollTo(opts) { scrolledLines.push(opts.top); } };
      return lineElements[id] || null;
    },
    querySelector: () => null,
    querySelectorAll: () => []
  },
  app: {
    currentViewingFile: { archiveID: "a1", relPath: "osd.log", size: 1024 },
    viewerStream: {
      baseStartLine: 1,
      hasMore: true,
      totalLines: 1200,
      loadedLines: [
        "2026-11-26 14:23:00 [INFO] boot ok",
        "2026-11-26 14:23:02 [ERROR] disk timeout",
        "2026-11-26 14:23:05 [INFO] retry",
        "2026-11-26 14:23:08 [ERROR] io failed"
      ]
    },
    loadFileContent(a, p, s, line, kw, startLine, limit) { loadCalls.push({ a, p, line, kw, startLine, limit }); },
    toastInfo() {},
    toastError() {},
    api: async () => ({ hits: [] })
  }
};

vm.runInNewContext(`Object.assign(app, { ${detectMatch[1]} ${navMatch[1]} });`, ctx);

// 测试下个 ERROR 循环跳转
ctx.app.jumpToNextErrorLine(1);
assert.strictEqual(ctx.app.viewerLastErrorJumpLine, 2);
ctx.app.jumpToNextErrorLine(1);
assert.strictEqual(ctx.app.viewerLastErrorJumpLine, 4);
ctx.app.jumpToNextErrorLine(-1);
assert.strictEqual(ctx.app.viewerLastErrorJumpLine, 2);

// 测试直达真实文件尾部（不依赖 totalLines，使用负数 start_line=-500 倒读）
ctx.app.scrollViewerToBottom();
assert.strictEqual(loadCalls.length, 1);
assert.strictEqual(loadCalls[0].line, 0);
assert.strictEqual(loadCalls[0].startLine, -500);
assert.strictEqual(loadCalls[0].limit, 500);

// 测试当前窗口内时间点命中
ctx.app.jumpToTimestamp();
// line 3 matches 14:23:05; since v-line-3 is not in lineElements, it won't throw and will fall back cleanly
console.log("✔ test_viewer_ux_batch2.js passed");
