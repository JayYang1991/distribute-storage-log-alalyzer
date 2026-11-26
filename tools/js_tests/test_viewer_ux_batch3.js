const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const viewerSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/viewer.js"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");

// 1. CSS 检查
assert(css.includes(".v-line-hover-actions"), "CSS should define .v-line-hover-actions");
assert(css.includes(".v-inline-ctx-block"), "CSS should define .v-inline-ctx-block");
assert(css.includes(".v-json-preview-box"), "CSS should define .v-json-preview-box");
assert(css.includes(".v-line.v-line-selected"), "CSS should define .v-line.v-line-selected");

// 2. JSON 提取与格式化测试
const jsonMatch = viewerSrc.match(/(extractFormattedJson\(text\)\s*\{[\s\S]*?\n  \},)/);
assert(jsonMatch, "should locate extractFormattedJson");

const lineClickMatch = coreSrc.match(/(onLineNumberClick\(event,\s*lineNo\)\s*\{[\s\S]*?\n  \},)/);
assert(lineClickMatch, "should locate onLineNumberClick");

let copiedText = "";
const selectedLines = new Set();
const makeLineEl = (ln) => ({
  id: `v-line-${ln}`,
  classList: {
    add(c) { if (c === "v-line-selected") selectedLines.add(ln); },
    remove(c) { if (c === "v-line-selected") selectedLines.delete(ln); }
  },
  querySelector() { return { innerText: `line-${ln}` }; }
});

const ctx = {
  navigator: {
    clipboard: {
      writeText: (txt) => { copiedText = txt; return Promise.resolve(); }
    }
  },
  document: {
    getElementById: (id) => {
      const m = id.match(/^v-line-(\d+)$/);
      return m ? makeLineEl(parseInt(m[1], 10)) : null;
    },
    querySelectorAll: () => []
  },
  app: {
    viewerStream: {
      baseStartLine: 10,
      loadedLines: ["line-10", "line-11", "line-12", "line-13"]
    },
    viewerSelectionAnchorLine: 0,
    toastSuccess() {},
    toastInfo() {}
  }
};

vm.runInNewContext(`Object.assign(app, { ${jsonMatch[1]} ${lineClickMatch[1]} });`, ctx);

const formatted = ctx.app.extractFormattedJson('2026-11-26 [INFO] payload={"osd":12,"status":"down"}');
assert(formatted && formatted.includes('"osd": 12') && formatted.includes('"status": "down"'), "should extract and pretty-print JSON");
assert.strictEqual(ctx.app.extractFormattedJson("plain text without json"), null);

// 3. Shift + 点击行号多行连选复制测试
ctx.app.onLineNumberClick({}, 11);
assert.strictEqual(ctx.app.viewerSelectionAnchorLine, 11);
assert.strictEqual(copiedText, "line-11");

ctx.app.onLineNumberClick({ shiftKey: true }, 13);
assert.strictEqual(copiedText, "line-11\nline-12\nline-13");
assert(selectedLines.has(11) && selectedLines.has(12) && selectedLines.has(13), "should mark range as selected");

console.log("✔ test_viewer_ux_batch3.js passed");
