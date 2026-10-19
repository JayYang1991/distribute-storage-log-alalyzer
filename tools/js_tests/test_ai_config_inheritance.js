const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function browser(config) {
  const elements = new Map();
  const getElement = id => {
    if (!elements.has(id)) elements.set(id, {
      style: {}, classList: { add() {}, remove() {} }, focus() {}, addEventListener() {}, setAttribute() {}, removeAttribute() {},
      value: "", innerText: "", innerHTML: ""
    });
    return elements.get(id);
  };
  const alerts = [], confirms = [], calls = [];
  const context = {
    window: { app: {} }, document: { getElementById: getElement }, console,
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
      { id: "64k", base_url: "http://model", model: "custom", context_window: 65536 },
      { id: "auto", base_url: "http://other", model: "other", context_window: 0 }
    ] };
    b.app.editAIModelProfile("64k");
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 65536);
    b.app.editAIModelProfile("auto");
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 0, "switching profiles must clear the previous model's context limit");
    b.app.editAIModelProfile("64k");
    b.app._aiConfigData.active_model_id = "64k";
    b.app.closeModal = () => {};
    await b.app.saveAIConfig();
    const saved = b.calls.find(c => c.method === "POST");
    assert(saved, "configuration was not saved");
    assert.equal(saved.body.context_window, 65536);
    assert.equal(saved.body.models.find(m => m.id === "64k").context_window, 65536);
    b.app.addNewAIModelProfile();
    assert.equal(b.getElement("ai-cfg-contextwindow").value, 0, "new profiles must start with automatic discovery");
  }
  console.log("AI configuration inheritance frontend tests passed");
}

run().catch(error => { console.error(error); process.exitCode = 1; });
