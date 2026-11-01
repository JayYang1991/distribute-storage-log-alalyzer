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
      this.open = false;
    }
    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === "string" ? c : (c.textContent || ""))).join(" ");
      }
      return this._textContent || "";
    }
    set textContent(v) { this._textContent = String(v ?? ""); }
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
    replaceChildren(...nodes) { this.children = [...nodes]; this._textContent = ""; }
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
  console.log("🚀 开始前端 ReAct 策略与参数配置回归测试...");
  const { app, get } = createBrowser();

  // 1. 全局配置回填与提取
  app.multiAgentConfig = {
    revision: 1,
    agents: [
      { id: "agent-1", name: "存储专家", executor: "builtin", instructions: "分析存储" }
    ],
    bindings: [],
    react_policy: {
      max_steps_per_slice: 35,
      soft_deadline_warn_steps: 3,
      max_parallel_tools: 6,
      loop_guard_max_duplicates: 3,
      loop_guard_max_zero_hits: 5,
      obs_mask_hot_turns: 4,
      obs_mask_threshold_bytes: 2000,
      compaction_watermark_pct: 85,
      in_loop_validation_retries: 3,
    }
  };

  app.renderMultiAgentConfig();
  assert.strictEqual(get("ma-react-max-steps").value, "35", "全局步数回填失败");
  assert.strictEqual(get("ma-react-soft-deadline").value, "3", "全局软截止期回填失败");
  assert.strictEqual(get("ma-react-max-parallel").value, "6", "全局并行度回填失败");
  assert.strictEqual(get("ma-react-loop-dup").value, "3", "全局参数重复容忍回填失败");
  assert.strictEqual(get("ma-react-loop-zero").value, "5", "全局零命中熔断回填失败");
  assert.strictEqual(get("ma-react-obs-hot").value, "4", "全局热区保留轮次回填失败");
  assert.strictEqual(get("ma-react-obs-threshold").value, "2000", "全局观测折叠阈值回填失败");
  assert.strictEqual(get("ma-react-watermark").value, "85", "全局水线回填失败");
  assert.strictEqual(get("ma-react-validation-retries").value, "3", "全局原位自愈重试次回填失败");
  console.log("✔ 1. 全局 ReAct 策略回填校验通过");

  // 2. 表单修改与 captureMultiAgentPolicy 采集
  get("ma-react-max-steps").value = "45";
  get("ma-react-max-parallel").value = "8";
  app.captureMultiAgentPolicy();
  assert.strictEqual(app.multiAgentConfig.react_policy.max_steps_per_slice, 45, "表单提取步数错误");
  assert.strictEqual(app.multiAgentConfig.react_policy.max_parallel_tools, 8, "表单提取并行度错误");
  console.log("✔ 2. 表单收集 captureMultiAgentPolicy 校验通过");

  // 3. 一键快捷预设模板
  app.applyReActPreset("quick");
  assert.strictEqual(get("ma-react-max-steps").value, "12", "quick 预设步数不匹配");
  assert.strictEqual(get("ma-react-max-parallel").value, "6", "quick 预设并发不匹配");
  assert.strictEqual(get("ma-react-loop-zero").value, "3", "quick 预设零命中不匹配");
  assert.strictEqual(app.multiAgentConfigDirty, true, "预设应用后应标记 dirty");

  app.applyReActPreset("exhaustive");
  assert.strictEqual(get("ma-react-max-steps").value, "40", "exhaustive 预设步数不匹配");
  assert.strictEqual(get("ma-react-obs-hot").value, "5", "exhaustive 预设热区不匹配");
  assert.strictEqual(get("ma-react-obs-threshold").value, "3000", "exhaustive 预设折叠阈值不匹配");

  app.applyReActPreset("balanced");
  assert.strictEqual(get("ma-react-max-steps").value, "20", "balanced 预设步数不匹配");
  assert.strictEqual(get("ma-react-max-parallel").value, "4", "balanced 预设并发不匹配");
  console.log("✔ 3. 三档一键快捷预设模板应用校验通过");

  // 4. Agent 角色专属局部覆盖（回填与展开）
  app.multiAgentConfig.agents.push({
    id: "agent-specialist",
    name: "深潜分析专家",
    instructions: "深度排查内核与慢 I/O",
    executor: "builtin",
    react_policy: {
      max_steps_per_slice: 50,
      soft_deadline_warn_steps: 4,
      max_parallel_tools: 2,
      loop_guard_max_duplicates: 1,
      loop_guard_max_zero_hits: 6,
      in_loop_validation_retries: 4,
    }
  });

  app.editMultiAgentExpert("agent-specialist");
  assert.strictEqual(get("ma-agent-react-max-steps").value, "50", "Agent 局部覆盖步数回填失败");
  assert.strictEqual(get("ma-agent-react-soft-deadline").value, "4", "Agent 软截止期回填失败");
  assert.strictEqual(get("ma-agent-react-max-parallel").value, "2", "Agent 并发度回填失败");
  assert.strictEqual(get("ma-agent-react-loop-dup").value, "1", "Agent 参数重复容忍回填失败");
  assert.strictEqual(get("ma-agent-react-loop-zero").value, "6", "Agent 零命中阈值回填失败");
  assert.strictEqual(get("ma-agent-react-validation-retries").value, "4", "Agent 原位自愈次数回填失败");
  assert.strictEqual(get("ma-agent-react-override-details").open, true, "存在局部覆盖时应自动展开折叠面板");
  console.log("✔ 4. Agent 角色专属 ReAct 覆盖回填与折叠展开校验通过");

  // 5. Agent 编辑保存提取局部覆盖
  get("ma-agent-react-max-steps").value = "60";
  get("ma-agent-react-max-parallel").value = "4";
  app.publishMultiAgentConfig = async () => {};
  app.saveMultiAgentExpert();

  const savedAgent = app.multiAgentConfig.agents.find(a => a.id === "agent-specialist");
  assert.ok(savedAgent, "未找到保存的 Agent");
  assert.ok(savedAgent.react_policy, "未保存 react_policy 局部覆盖");
  assert.strictEqual(savedAgent.react_policy.max_steps_per_slice, 60, "保存局部步数未更新");
  assert.strictEqual(savedAgent.react_policy.max_parallel_tools, 4, "保存局部并行度未更新");
  console.log("✔ 5. Agent 角色专属 ReAct 覆盖保存校验通过");

  console.log("🎉 前端 ReAct 控制参数所有用例 100% 通过！");
}

runTests();
