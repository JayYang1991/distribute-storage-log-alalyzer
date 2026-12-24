require('../../internal/web/static/js/console_timestamp.js');
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function createBrowser() {
  const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
  class Element {
    constructor(tag = "div") {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.hidden = false;
      this.disabled = false;
      this._value = "";
      this.selected = false;
      this.attributes = {};
      this._textContent = "";
      this._innerHTML = "";
    }
    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === "string" ? c : (c.textContent || ""))).join(" ");
      }
      return this._textContent || "";
    }
    set textContent(v) { this._textContent = String(v ?? ""); }
    get innerHTML() { return this._innerHTML || this.textContent; }
    set innerHTML(v) { this._innerHTML = String(v ?? ""); }
    get value() {
      if (this.tag === "select" && this.children.length) {
        return this.children.find(opt => opt.selected)?.value || this.children[0]?.value || "";
      }
      return this._value;
    }
    set value(v) {
      this._value = String(v);
      if (this.tag === "select") {
        this.children.forEach(opt => { opt.selected = opt.value === String(v); });
      }
    }
    get selectedOptions() { return this.children.filter(opt => opt.selected); }
    get options() { return this.children; }
    append(...nodes) { this.children.push(...nodes); }
    replaceChildren(...nodes) { this.children = [...nodes]; this._textContent = ""; this._innerHTML = ""; }
    setAttribute(name, val) { this.attributes[name] = val; }
    getAttribute(name) { return this.attributes[name]; }
    querySelector() { return null; }
    querySelectorAll() { return []; }
    focus() {}
    classes = new Set();
    get className() { return [...this.classes].join(" "); }
    set className(v) { this.classes = new Set(String(v || "").split(/\s+/).filter(Boolean)); }
    classList = {
      add: (...names) => names.forEach(n => this.classes.add(n)),
      remove: (...names) => names.forEach(n => this.classes.delete(n)),
      toggle: (name, enabled) => {
        if (enabled !== undefined) {
          if (enabled) this.classes.add(name); else this.classes.delete(name);
        } else {
          if (this.classes.has(name)) this.classes.delete(name); else this.classes.add(name);
        }
      },
      contains: name => this.classes.has(name),
    };
  }

  const elements = new Map();
  for (const match of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const el = new Element(match[1]);
    el.id = match[2];
    (match[0].match(/class="([^"]+)"/)?.[1] || "").split(/\s+/).forEach(name => el.classes.add(name));
    elements.set(match[2], el);
  }
  const get = id => elements.get(id) || null;
  const context = {
    window: { app: {}, location: { origin: "https://manager.test" } },
    localStorage: { getItem: () => null },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelectorAll: selector => [...elements.values()].filter(el => selector.split(".").filter(Boolean).every(name => el.classes.has(name))),
      body: new Element("body"),
    },
    console,
    setTimeout: (cb) => { cb(); return 0; },
    clearTimeout: () => {},
    requestAnimationFrame: cb => cb(),
    AbortController,
    TextDecoder,
  };
  context.document.querySelector = selector => context.document.querySelectorAll(selector)[0] || null;
  vm.createContext(context);

  for (const mod of ["core", "rules", "multi_agent", "squads"]) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), "utf8"), context);
  }
  const app = context.window.app;
  app.currentUser = { username: "admin", role: "admin" };
  app.showNotification = () => {};
  return { app, get };
}

function runTests() {
  console.log("🚀 开始前端日志物化与下载配额配置回归测试...");
  const { app, get } = createBrowser();

  // 1. 元素存在性检查
  const singleInput = get("ma-log-prefetch-single-file-mb");
  const totalInput = get("ma-log-prefetch-total-mb");
  const hintEl = get("ma-log-prefetch-hint");
  assert.ok(singleInput, "index.html 缺少 ma-log-prefetch-single-file-mb 输入框");
  assert.ok(totalInput, "index.html 缺少 ma-log-prefetch-total-mb 输入框");
  assert.ok(hintEl, "index.html 缺少 ma-log-prefetch-hint 提示元素");
  console.log("✔ 1. DOM 节点完整性校验通过");

  // 2. 配置加载与表单回填
  app.multiAgentConfig = {
    revision: 1,
    agents: [
      { id: "agent-1", name: "存储专家", executor: "builtin", instructions: "分析存储" }
    ],
    bindings: [],
    max_prefetch_single_file_mb: 256,
    max_prefetch_total_mb: 1500
  };

  app.renderMultiAgentConfig();
  assert.strictEqual(singleInput.value, "256", "单文件上限回填失败");
  assert.strictEqual(totalInput.value, "1500", "累计总上限回填失败");
  console.log("✔ 2. 表单回填 renderMultiAgentConfig 校验通过");

  // 3. 表单修改与采集 captureMultiAgentPolicy
  singleInput.value = "180";
  totalInput.value = "900";
  app.captureMultiAgentPolicy();
  assert.strictEqual(app.multiAgentConfig.max_prefetch_single_file_mb, 180, "captureMultiAgentPolicy 单文件提取错误");
  assert.strictEqual(app.multiAgentConfig.max_prefetch_total_mb, 900, "captureMultiAgentPolicy 累计总额提取错误");
  console.log("✔ 3. 表单收集 captureMultiAgentPolicy 校验通过");

  // 4. 一键快捷预设模板应用
  app.applyLogPrefetchPreset("light");
  assert.strictEqual(singleInput.value, "50", "light 预设单文件不匹配");
  assert.strictEqual(totalInput.value, "200", "light 预设累计总额不匹配");
  assert.strictEqual(app.multiAgentConfigDirty, true, "预设应用后应标记 dirty");

  app.applyLogPrefetchPreset("heavy");
  assert.strictEqual(singleInput.value, "256", "heavy 预设单文件不匹配");
  assert.strictEqual(totalInput.value, "1500", "heavy 预设累计总额不匹配");

  app.applyLogPrefetchPreset("standard");
  assert.strictEqual(singleInput.value, "100", "standard 预设单文件不匹配");
  assert.strictEqual(totalInput.value, "500", "standard 预设累计总额不匹配");
  console.log("✔ 4. 三档预设模板快捷应用校验通过");

  // 5. 跨字段防呆与约束校验
  singleInput.value = "600";
  totalInput.value = "500";
  let valid = app.validateLogPrefetchBudgets();
  assert.strictEqual(valid, false, "单文件大于总额时校验应返回 false");
  assert.strictEqual(singleInput.style.borderColor, "#ef4444", "冲突时单文件输入框应标红");
  assert.ok(hintEl.innerHTML.includes("约束冲突"), "提示文案应包含约束冲突警告");

  singleInput.value = "5";
  totalInput.value = "500";
  valid = app.validateLogPrefetchBudgets();
  assert.strictEqual(valid, false, "单文件小于 10 MiB 时应返回 false");

  singleInput.value = "100";
  totalInput.value = "500";
  valid = app.validateLogPrefetchBudgets();
  assert.strictEqual(valid, true, "合法配额应返回 true");
  assert.strictEqual(singleInput.style.borderColor, "", "合法状态下输入框边框应恢复");
  console.log("✔ 5. 跨字段动态校验与约束防呆校验通过");

  // 6. 日志分析模式 (data_access_mode) 三态联动与零下载预设校验
  const modeSelect = get("ma-data-access-mode");
  const modeBadge = get("ma-data-access-mode-badge");
  assert.ok(modeSelect, "index.html 缺少 ma-data-access-mode 选择器");
  assert.ok(modeBadge, "index.html 缺少 ma-data-access-mode-badge 状态徽章");

  app.applyLogPrefetchPreset("zero");
  assert.strictEqual(modeSelect.value, "auto", "zero 预设应切回 auto 模式");
  assert.strictEqual(singleInput.value, "0", "zero 预设单文件应为 0");
  assert.strictEqual(totalInput.value, "0", "zero 预设累计总额应为 0");
  assert.strictEqual(app.validateLogPrefetchBudgets(), true, "auto + 0/0 应合法");
  assert.ok(hintEl.innerHTML.includes("远端沙箱"), "auto + 0/0 提示应说明远端沙箱策略");
  app.captureMultiAgentPolicy();
  assert.strictEqual(app.multiAgentConfig.data_access_mode, "auto");
  assert.strictEqual(app.multiAgentConfig.max_prefetch_single_file_mb, 0, "captureMultiAgentPolicy 不得把 0 强改回 100");
  assert.strictEqual(app.multiAgentConfig.max_prefetch_total_mb, 0, "captureMultiAgentPolicy 不得把 0 强改回 500");

  app.setDataAccessMode("remote_only", true);
  assert.strictEqual(singleInput.disabled, true, "remote_only 模式应禁用单文件输入框");
  assert.strictEqual(totalInput.disabled, true, "remote_only 模式应禁用累计总额输入框");
  assert.strictEqual(app.validateLogPrefetchBudgets(), true, "remote_only 模式始终合法");
  assert.ok(hintEl.innerHTML.includes("强制零日志下载"), "remote_only 提示文案不匹配");
  app.captureMultiAgentPolicy();
  assert.strictEqual(app.multiAgentConfig.data_access_mode, "remote_only");

  singleInput.value = "0";
  totalInput.value = "0";
  app.setDataAccessMode("prefetch", true);
  assert.strictEqual(singleInput.disabled, false, "prefetch 模式应启用单文件输入框");
  assert.strictEqual(singleInput.value, "100", "0/0 切到 prefetch 应自动填充默认单文件 100");
  assert.strictEqual(totalInput.value, "500", "0/0 切到 prefetch 应自动填充默认累计 500");
  console.log("✔ 6. 日志分析模式三态联动与零下载预设校验通过");

  console.log("🎉 前端日志分析模式与下载配额配置所有用例 100% 通过！");
}

runTests();
