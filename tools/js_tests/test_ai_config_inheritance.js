require('../../internal/web/static/js/console_timestamp.js');
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function browser(config) {
  const elements = new Map();
  const getElement = id => {
    if (!elements.has(id)) elements.set(id, {
      querySelectorAll() { return []; }, style: {}, classList: { add() {}, remove() {} }, focus() {}, addEventListener() {}, setAttribute() {}, removeAttribute() {},
      value: "", innerText: "", innerHTML: "", children: [],
      append(...items) { this.children.push(...items); },
      replaceChildren(...items) { this.children = [...items]; },
    });
    return elements.get(id);
  };
  const alerts = [], confirms = [], calls = [];
  const context = {
    window: { app: {} }, document: { getElementById: getElement, createElement: () => ({ value: "", textContent: "", disabled: false }) }, console,
    alert: message => alerts.push(message), confirm: message => { confirms.push(message); return false; }
  };
  vm.createContext(context);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/ai.js"), "utf8"), context);
  const app = context.window.app;
  app.escape = String;
  app.api = async (url, method, body) => {
    calls.push({ url, method, body });
    return { ok: true, json: async () => config, text: async () => "" };
  };
  app.renderCopilotStarterChips = () => {};
  app.initCopilotResizer = () => {};
  return { app, elements, getElement, alerts, confirms, calls };
}

async function run() {
  {
    const b = browser({});
    b.getElement("ai-cfg-platform-json").checked = true;
    b.getElement("ai-cfg-input-price").value = "0";
    b.getElement("ai-cfg-output-price").value = "0";
    const policy = b.app.readAIInferencePolicy({ capabilities: ["vision"] });
    assert.deepEqual(Array.from(policy.capabilities), ["vision", "platform_json"]);
    assert.equal(policy.pricing.input_microusd_per_million, 0);
    b.getElement("ai-cfg-input-price").value = "";
    assert.throws(() => b.app.readAIInferencePolicy(), /同时填写/);
    b.getElement("ai-cfg-output-price").value = "";
    assert.equal(b.app.readAIInferencePolicy().pricing, null);
    b.getElement("ai-cfg-input-price").value = "-1";
    b.getElement("ai-cfg-output-price").value = "1";
    assert.throws(() => b.app.readAIInferencePolicy(), /同时填写/);
  }

  const inherited = { configured: true, is_custom: false, scope: "user", base_url: "", model: "", models: null, max_tokens: 65536 };
  for (let refresh = 0; refresh < 2; refresh++) {
    const b = browser(inherited);
    await b.app.openArchiveCopilot("archive");
    assert.equal(b.confirms.length, 0, "refresh must not prompt inheriting users to configure a model");
    assert.equal(b.getElement("copilot-workbench-panel").style.display, "flex");
    assert(b.getElement("single-ai-model-badge").innerText.includes("系统全局默认"));
    assert.equal(b.app._aiConfigData, null, "loading effective configuration must not overwrite the settings editor");
  }
  {
    const b = browser(inherited);
    const editing = { scope: "system", base_url: "http://system-editor", max_tokens: 8192 };
    b.app._aiConfigData = editing;
    b.app._currentAIScope = "system";
    await b.app.openArchiveCopilot("archive");
    assert.strictEqual(b.app._aiConfigData, editing);
    assert.equal(b.app._effectiveAIConfigData.max_tokens, 65536);
    assert.equal(b.confirms.length, 0);
    assert.equal(b.calls[0].url, "/api/ai/config", "Copilot must use the user's effective configuration regardless of editor scope");
  }
  {
    const b = browser({ ...inherited, configured: false });
    b.app._aiConfigData = { scope: "system", base_url: "http://stale-editor" };
    await b.app.openArchiveCopilot("archive");
    assert.equal(b.confirms.length, 1, "genuinely unconfigured effective state must be reported");
    assert.notEqual(b.getElement("copilot-workbench-panel").style.display, "flex");
  }
  {
    const b = browser(inherited);
    b.app.api = async () => ({ ok: false, text: async () => "HTTP 503" });
    await b.app.openArchiveCopilot("archive");
    assert.equal(b.confirms.length, 0, "configuration fetch failure must not be reported as missing setup");
    assert(b.alerts[0].includes("503"));
  }
  {
    const b = browser(inherited);
    b.app.token = "alice-token";
    let respond;
    b.app.api = () => new Promise(resolve => { respond = resolve; });
    const pending = b.app.loadEffectiveAIConfig();
    b.app.token = "bob-token";
    b.app._aiConfigEpoch = 1;
    respond({ ok: true, json: async () => ({ configured: true, is_custom: true, model: "alice-private" }) });
    await assert.rejects(pending, /登录状态已变化/);
    assert.equal(b.app._effectiveAIConfigData, null, "late responses from a previous account must not repopulate configuration");
  }
  {
    const b = browser(inherited);
    b.app.token = "admin-token";
    b.app.currentUser = { role: "admin" };
    b.app._currentAIScope = "system";
    let respond;
    b.app.api = () => new Promise(resolve => { respond = resolve; });
    const pending = b.app.openAIConfigModal();
    b.app.token = "bob-token";
    b.app._aiConfigEpoch = 1;
    respond({ ok: true, json: async () => ({ scope: "system", base_url: "http://admin-private" }) });
    await pending;
    assert.equal(b.app._aiConfigData, null, "late settings responses must not restore another account's editor configuration");
  }
  {
    const b = browser(inherited);
    b.app.token = "admin-token";
    b.app.currentUser = { role: "admin" };
    let respond;
    let requests = 0;
    b.app.api = () => { requests++; return new Promise(resolve => { respond = resolve; }); };
    const pending = b.app.switchActiveModel("old-private-model", "system");
    b.app.token = "bob-token";
    b.app._aiConfigEpoch = 1;
    respond({ ok: true, json: async () => ({ model: "old-private-model" }) });
    await pending;
    assert.equal(requests, 1, "an old mutation response must not trigger settings requests for the next account");
    assert.equal(b.app._aiConfigData, null);
    assert.equal(b.alerts.length, 0);
  }
  {
    const personal = { configured: true, is_custom: true, scope: "user", base_url: "http://personal", model: "personal-model" };
    const b = browser(personal);
    b.app.currentUser = { role: "admin" };
    b.app._currentAIScope = "system";
    b.app._aiConfigData = { scope: "system", models: [] };
    b.app.renderAIModelProfilesList = () => {};
    await b.app.switchActiveModel("personal-id");
    assert.equal(b.calls[0].body.scope, "user", "quick switch must not inherit the settings editor's system scope");
    assert(b.getElement("single-ai-model-badge").innerText.includes("personal-model"));
  }
  {
    const b = browser(inherited);
    b.app._aiConfigData = { models: [
      { id: "64k", base_url: "http://model", model: "custom", context_window: 65536, context_fallback: true },
      { id: "auto", base_url: "http://other", model: "other", context_window: 0 }
    ] };
    b.app.editAIModelProfile("64k");
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 65536);
    assert.equal(b.getElement("ai-cfg-contextfallback").checked, true);
    b.app.editAIModelProfile("auto");
    assert.equal(b.getElement("ai-cfg-contextfallback").checked, false);
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 0, "switching profiles must clear the previous model's context limit");
    b.app.editAIModelProfile("64k");
    b.app._aiConfigData.active_model_id = "64k";
    b.app.closeModal = () => {};
    await b.app.saveAIConfig();
    const saved = b.calls.find(c => c.method === "POST");
    assert(saved, "configuration was not saved");
    assert.equal(saved.body.context_window, 65536);
    assert.equal(saved.body.models.find(m => m.id === "64k").context_fallback, true);
    assert.equal(saved.body.models.find(m => m.id === "64k").context_window, 65536);
    b.app.addNewAIModelProfile();
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 0, "new profiles must start with automatic discovery");
  }
  {
    const proxyProfile = { id: "proxy", provider: "execution_client", runtime_id: "host", executor_id: "codex", name: "客户端模型", model: "codex" };
    const config = { configured: true, is_custom: true, active_model_id: "proxy", models: [proxyProfile] };
    const b = browser(config);
    b.app.currentUser = { role: "admin" };
    b.app._aiConfigData = config;
    const runtime = { id: "host", name: "执行节点", online: true, model_proxy: true, agents: [{ id: "codex", kind: "codex", available: true }] };
    b.app.api = async (url, method, body) => {
      b.calls.push({ url, method, body });
      return { ok: true, json: async () => url === "/api/ai/execution-runtimes" ? [runtime, { id: "old", name: "旧客户端", model_proxy: false }] : config };
    };
    b.app.editAIModelProfile("proxy");
    await b.app.loadAIExecutionRuntimes();
    assert.equal(b.getElement("ai-cfg-baseurl-group").style.display, "none");
    assert.equal(b.getElement("ai-cfg-apikey-group").style.display, "none");
    assert.equal(b.getElement("ai-cfg-model-group").style.display, "none");
    assert.equal(b.getElement("ai-cfg-runtime").value, "host");
    assert.equal(b.getElement("ai-cfg-executor").value, "codex");
    assert(b.getElement("ai-cfg-runtime").children.find(item => item.value === "old").disabled);
    b.getElement("ai-cfg-baseurl").value = "https://old.invalid";
    b.getElement("ai-cfg-apikey").value = "old-secret";
    b.app.loadEffectiveAIConfig = async () => {};
    b.app.closeModal = () => {};
    await b.app.saveAIConfig();
    const saved = b.calls.find(call => call.method === "POST");
    assert(saved, "proxy configuration must save without an API endpoint");
    assert.equal(saved.body.provider, "execution_client");
    assert.equal(saved.body.runtime_id, "host");
    assert.equal(saved.body.executor_id, "codex");
    assert.equal(saved.body.api_key, "");
    assert.equal(saved.body.base_url, "");
    assert.equal(saved.body.models[0].api_key, "");
    b.getElement("ai-cfg-provider").value = "openai";
    b.app.onAIProviderChange();
    assert.equal(b.getElement("ai-cfg-execution-group").style.display, "none");
    assert.equal(b.getElement("ai-cfg-baseurl-group").style.display, "block");
  }
  for (const scenario of [
    { name: "inherited proxy", allowed: true },
    { name: "new personal proxy", editing: "new", allowed: false },
    { name: "partially selected runtime", runtime: "host", allowed: false },
    { name: "empty system profile", scope: "system", allowed: false },
    { name: "incomplete custom profile", custom: true, allowed: false },
  ]) {
    const b = browser(inherited);
    b.app._effectiveAIConfigData = { configured: true, is_custom: !!scenario.custom, provider: "execution_client" };
    b.app._currentAIScope = scenario.scope || "user";
    b.app._editingModelId = scenario.editing || null;
    b.getElement("ai-cfg-provider").value = "execution_client";
    b.getElement("ai-cfg-runtime").value = scenario.runtime || "";
    b.app.api = async (url, method, body) => {
      b.calls.push({ url, method, body });
      return { ok: true, json: async () => ({ success: true, message: "proxy ready", latency_ms: 1 }) };
    };
    await b.app.testAIConfig();
    if (scenario.allowed) {
      assert.equal(b.alerts.length, 0, scenario.name);
      assert.equal(b.calls.length, 1, scenario.name);
      assert.equal(b.calls[0].url, "/api/ai/config/test?effective=true");
      assert.equal(b.calls[0].body.runtime_id, "");
      assert.equal(b.calls[0].body.api_key, "");
    } else {
      assert.equal(b.calls.length, 0, scenario.name);
      assert(b.alerts[0].includes("请选择执行环境"), scenario.name);
    }
  }
  {
    const b = browser(inherited);
    b.app.currentUser = { role: "admin" };
    const pendingRequests = [];
    b.app.api = () => new Promise(resolve => pendingRequests.push(resolve));
    b.app.loadEffectiveAIConfig = async () => {};
    b.app.openModal = () => {};
    const oldLoad = b.app.openAIConfigModal();
    b.app._currentAIScope = "system";
    const latestLoad = b.app.openAIConfigModal();
    pendingRequests[1]({ ok: true, json: async () => ({ scope: "system", model: "system-latest" }) });
    await latestLoad;
    pendingRequests[0]({ ok: true, json: async () => ({ scope: "user", model: "personal-stale" }) });
    await oldLoad;
    assert.equal(b.app._aiConfigData.model, "system-latest", "earlier scope response must not overwrite the current editor");
    const input = { disabled: false, type: "text" };
    const disabled = { disabled: true, type: "text" };
    const scope = { id: "ai-cfg-scope-select", disabled: false };
    b.getElement("form-ai-config").querySelectorAll = selector => selector === "input, select, button" ? [input, disabled, scope] : [];
    b.app.setAIConfigLoading(true);
    b.app.setAIConfigLoading(true);
    assert(input.disabled, "editing must be blocked until the selected scope has loaded");
    assert(!scope.disabled, "scope switching remains available while loading");
    b.app.setAIConfigLoading(false);
    assert(!input.disabled);
    assert(disabled.disabled, "pre-existing disabled state must be preserved");
  }
  {
    const b = browser(inherited);
    b.getElement("ai-cfg-provider").value = "openai";
    b.getElement("ai-cfg-api-proxy").checked = true;
    b.getElement("ai-cfg-baseurl").value = "http://client-only:8000/v1";
    b.getElement("ai-cfg-model").value = "target-model";
    b.getElement("ai-cfg-apikey").value = "target-key";
    b.getElement("ai-cfg-runtime").value = "host";
    b.getElement("ai-cfg-executor").value = "api";
    b.getElement("ai-cfg-temperature-num").value = "0";
    await b.app.testAIConfig();
    assert.equal(b.calls[0].body.api_proxy, true);
    assert.equal(b.calls[0].body.base_url, "http://client-only:8000/v1");
    assert.equal(b.calls[0].body.model, "target-model");
    assert.equal(b.calls[0].body.api_key, "target-key");
    assert.equal(b.calls[0].body.runtime_id, "host");
    assert.equal(b.calls[0].body.temperature, 0);
    b.app.loadEffectiveAIConfig = async () => {};
    b.app.closeModal = () => {};
    await b.app.saveAIConfig();
    const saved = b.calls.find(call => call.method === "POST" && call.url === "/api/ai/config").body;
    assert.equal(saved.api_proxy, true);
    assert.equal(saved.models[0].api_proxy, true);
    assert.equal(saved.models[0].base_url, "http://client-only:8000/v1");
    assert.equal(saved.models[0].api_key, "target-key");
    b.app._aiExecutionRuntimes = [{ id: "host", model_proxy: true, agents: [
      { id: "old", kind: "api", available: true },
      { id: "cli", kind: "codex", available: true },
      { id: "forward", kind: "api", api_forward: true, api_stream: true, available: false }
    ] }];
    b.app.onAIExecutionRuntimeChange();
    const options = b.getElement("ai-cfg-executor").children;
    assert(options.find(option => option.value === "old").disabled);
    assert(options.find(option => option.value === "cli").disabled);
    assert(!options.find(option => option.value === "forward").disabled);
    assert(options.find(option => option.value === "forward").textContent.includes("流式"));
    assert(options.find(option => option.value === "old").textContent.includes("整段回传"));
  }
  console.log("AI configuration inheritance and execution-client profile frontend tests passed");
}

run().catch(error => { console.error(error); process.exitCode = 1; });
