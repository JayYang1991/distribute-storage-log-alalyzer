const fs = require("fs");
const path = require("path");
const assert = require("assert");
const vm = require("vm");

const rootDir = path.resolve(__dirname, "..", "..");
const html = fs.readFileSync(path.join(rootDir, "internal/web/static/index.html"), "utf8");
const css = fs.readFileSync(path.join(rootDir, "internal/web/static/css/style.css"), "utf8");
const coreSrc = fs.readFileSync(path.join(rootDir, "internal/web/static/js/modules/core.js"), "utf8");

// 1. CSS Token 与多主题定义检查
assert(css.includes('[data-theme="light"]'), "CSS should define [data-theme=\"light\"]");
assert(css.includes('[data-theme="warm"]'), "CSS should define [data-theme=\"warm\"]");
assert(css.includes('[data-theme="oled"]'), "CSS should define [data-theme=\"oled\"]");
assert(css.includes('[data-log-dark="1"]'), "CSS should define [data-log-dark=\"1\"]");

// 2. HTML 防闪烁脚本与主题选择器检查
assert(html.includes('localStorage.getItem("appTheme")'), "index.html head should include Anti-FOUC script");
assert(html.includes('id="app-theme-select"'), "index.html should have #app-theme-select");
assert(html.includes('id="btn-viewer-log-dark"'), "index.html should have #btn-viewer-log-dark");

// 3. 主题切换行为验证
const themeFnMatch = coreSrc.match(/(resolveEffectiveTheme\(theme\)\s*\{[\s\S]*?getThemeTokens\(\)\s*\{[\s\S]*?\n  \},)/);
assert(themeFnMatch, "should locate theme methods in core.js");

const attrs = {};
const store = {};
const dispatched = [];
const selectEl = { value: "dark" };
const logDarkClasses = new Set();
const logDarkBtn = {
  innerText: "关闭",
  classList: {
    toggle(c, force) {
      if (force) logDarkClasses.add(c);
      else logDarkClasses.delete(c);
    }
  }
};

const ctx = {
  localStorage: {
    getItem: (k) => store[k] || null,
    setItem: (k, v) => { store[k] = v; }
  },
  document: {
    documentElement: {
      style: { colorScheme: "" },
      setAttribute: (k, v) => { attrs[k] = v; },
      removeAttribute: (k) => { delete attrs[k]; },
      getAttribute: (k) => attrs[k] || null
    },
    getElementById: (id) => {
      if (id === "app-theme-select") return selectEl;
      if (id === "btn-viewer-log-dark") return logDarkBtn;
      return null;
    }
  },
  window: {
    matchMedia: () => ({ matches: false }),
    dispatchEvent: (ev) => dispatched.push(ev)
  },
  CustomEvent: function (name, opts) { this.type = name; this.detail = opts.detail; },
  app: { appTheme: "dark", appLogDarkTerminal: false }
};

vm.runInNewContext(`Object.assign(app, { ${themeFnMatch[1]} });`, ctx);

ctx.app.setTheme("light");
assert.strictEqual(attrs["data-theme"], "light");
assert.strictEqual(ctx.document.documentElement.style.colorScheme, "light");
assert.strictEqual(store.appTheme, "light");

ctx.app.setTheme("system");
assert.strictEqual(attrs["data-theme"], "light");

ctx.app.toggleViewerLogDark();
assert.strictEqual(attrs["data-log-dark"], "1");
assert.strictEqual(logDarkBtn.innerText, "开启");
assert(dispatched.some(e => e.type === "app:themechange"), "should dispatch app:themechange");

console.log("✔ test_theme_system_phase1.js passed");
