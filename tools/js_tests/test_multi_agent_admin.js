require('../../internal/web/static/js/console_timestamp.js');
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function browser() {
  const html = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
  class Element {
    constructor(tag = "div") { this.tag = tag; this.children = []; this.style = {}; this.dataset = {}; this.hidden = false; this.disabled = false; this._value = ""; this.selected = false; this.attributes = {}; this._textContent = ""; }
    get textContent() {
      if (this.children.length > 0) return this.children.map(c => (typeof c === "string" ? c : (c.textContent || (c.innerHTML ? c.innerHTML.replace(/<[^>]+>/g, " ") : "")))).join(" ");
      return this._textContent || (this.innerHTML ? this.innerHTML.replace(/<[^>]+>/g, " ") : "") || "";
    }
    set textContent(v) { this._textContent = String(v ?? ""); }
    get value() { return this.tag === "select" && this.children.length ? (this.children.find(option => option.selected)?.value || this.children[0]?.value || "") : this._value; }
    set value(value) { this._value = String(value); if (this.tag === "select") this.children.forEach(option => { option.selected = option.value === String(value); }); }
    get selectedOptions() { return this.children.filter(option => option.selected); }
    get options() { return this.children; }
    get firstChild() { return this.children[0]; }
    get childElementCount() { return this.children.length; }
    append(...nodes) { this.children.push(...nodes); }
    appendChild(node) { this.children.push(node); return node; }
    replaceChildren(...nodes) { this.children = [...nodes]; this._textContent = ""; }
    setAttribute(name, value) { this.attributes[name] = value; }
    scrollIntoView() {} focus() {}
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
    const element = new Element(match[1]); element.id = match[2];
    (match[0].match(/class="([^"]+)"/)?.[1] || "").split(/\s+/).forEach(name => element.classes.add(name));
    elements.set(match[2], element);
  }
  const get = id => elements.get(id) || null;
  const timers = new Set();
  const context = { window: { app: {}, location: { origin: "https://manager.test" } }, localStorage: { getItem: () => null }, document: { addEventListener() {}, getElementById: get, createElement: tag => new Element(tag), querySelectorAll: selector => [...elements.values()].filter(element => selector.split(".").filter(Boolean).every(name => element.classes.has(name))) }, console, setTimeout: callback => { timers.add(callback); return callback; }, clearTimeout: timer => timers.delete(timer), requestAnimationFrame: callback => callback() };
  context.document.querySelector = selector => context.document.querySelectorAll(selector)[0] || null;
  context.document.body = new Element("body");
  context.AbortController = AbortController;
  context.TextDecoder = TextDecoder;
  vm.createContext(context);
  for (const module of ["core", "rules", "multi_agent", "squads"]) vm.runInContext(fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${module}.js`), "utf8"), context);
  const app = context.window.app;
  app.currentUser = { username: "admin", role: "admin" };
  const originalOpenModal = app.openModal ? app.openModal.bind(app) : null;
  const originalCloseModal = app.closeModal ? app.closeModal.bind(app) : null;
  app.activeModals = new Set();
  app.openModal = id => {
    app.activeModals.add(id);
    const m = get(id);
    if (m) {
      m.classes.add("active");
      m.style.display = "flex";
      m.hidden = false;
    }
    if (originalOpenModal) originalOpenModal(id);
  };
  app.closeModal = id => {
    app.activeModals.delete(id);
    const m = get(id);
    if (m) {
      m.classes.delete("active");
      m.style.display = "none";
      m.hidden = true;
    }
    if (originalCloseModal) originalCloseModal(id);
  };
  app.showNotification = () => {};
  for (const method of ["loadRules", "loadNoiseRules", "loadPreprocessRules", "loadChartScripts", "loadExtractScripts", "loadTools", "loadAIKnowledgeInline"]) app[method] = () => {};
  let published = { revision: 0, agents: [], bindings: [], sre_agent_id: "", general_agent_id: "" };
  const calls = [];
  const originalRequest = app.multiAgentRequest.bind(app);
  app.multiAgentRequest = async (endpoint, method, body) => {
    calls.push({ endpoint, method, body: body && JSON.parse(JSON.stringify(body)) });
    if (endpoint === "jobs") return [];
    if (endpoint === "runtimes") return [{ id: "runtime-a", name: "分析节点", approved: true, online: true, last_seen: new Date().toISOString(), agents: [{ id: "opencode", kind: "opencode", available: true }] }];
    if (method === "PUT") published = { ...JSON.parse(JSON.stringify(body)), revision: published.revision + 1 };
    return JSON.parse(JSON.stringify(published));
  };
  const add = async (id, name = id) => {
    app.editMultiAgentExpert(""); get("ma-agent-id").value = id; get("ma-agent-name").value = name; get("ma-agent-instructions").value = "核查组件证据"; await app.saveMultiAgentExpert();
  };
  return { app, get, calls, add, timers, html, originalRequest, document: context.document, window: context.window, context };
}

async function run() {
  assert.equal(browser().app.getDiagnosisContextStatus({ phase: "inference_budget_exhausted", status: "blocked" }), "推理预算耗尽，已暂停");
  // Returning from environment/model settings must preserve the user's category.
  const navigation = browser();
  await navigation.app.openMultiAgentAdmin();
  navigation.app.loadSquadTasks = () => {};
  navigation.app.populateSquadTaskArchives = () => {};
  for (const selected of ["bindings"]) {
    navigation.app.switchMultiAgentAdminTab(selected);
    navigation.app.switchAICenterSubTab("ai-knowledge");
    await navigation.app.switchAICenterSubTab("multi-agent-admin");
    assert.equal(navigation.app.activeMultiAgentAdminTab, selected);
    for (const name of ["agents", "bindings"]) {
      assert.equal(navigation.get("ma-panel-" + name).hidden, name !== selected);
      assert.equal(navigation.get("ma-tab-" + name).attributes["aria-selected"], String(name === selected));
    }
    assert.equal(navigation.get("ai-subtab-btn-multi-agent-admin").attributes["aria-selected"], "true");
    assert.equal(navigation.get("ai-subtab-btn-ai-knowledge").attributes["aria-selected"], "false");
  }
  const forwardedTabs = [];
  navigation.app.switchTab = tab => { forwardedTabs.push(tab); };
  navigation.app.switchMultiAgentAdminTab("squads");
  navigation.app.switchMultiAgentAdminTab("skills");
  navigation.app.switchMultiAgentAdminTab("runtimes");
  assert.deepEqual(forwardedTabs, ["squad-tasks", "skills", "runtimes"], "squads/skills/runtimes must forward to top-level tabs");
  navigation.app.switchMultiAgentAdminTab("unknown");
  assert.equal(navigation.get("ma-panel-agents").hidden, false, "invalid category must not leave an empty page");
  assert(navigation.html.indexOf('id="ma-runtimes"') < navigation.html.indexOf('id="agent-cli-template-settings"'), "environment list takes precedence over advanced JSON settings");
  assert.match(navigation.html, /<details[^>]*id="agent-cli-template-settings"[^>]*>\s*<summary>/);
  assert(!navigation.html.match(/<details[^>]*id="agent-cli-template-settings"[^>]*\bopen\b/), "advanced settings are initially collapsed");
  const agentSection = navigation.html.split('id="rules-view-multi-agent-admin"')[1].split('<!-- 7. 实时告警中心 Tab -->')[0];
  assert(!agentSection.includes('openAgentCliDownloadModal'), "client deployment belongs to execution environments");
  assert(!navigation.html.includes('id="btn-know-tab-glossary"'), "a single glossary must not masquerade as a nested navigation tab");
  const upgrades = browser();
  const eligible = { id: "node-a", approved: true, auto_upgrade: true, upgrade_available: true, client_version: "v1", latest_client_version: "v2" };
  assert.equal(upgrades.app.clientUpgradeEligible(eligible), true);
  for (const override of [{approved:false}, {auto_upgrade:false}, {upgrade_available:false}, {upgrade:{status:"queued"}}, {upgrade:{status:"verifying"}}]) {
    assert.equal(upgrades.app.clientUpgradeEligible({...eligible, ...override}), false);
  }
  const rollbackText = upgrades.app.clientUpgradeDescription({...eligible,upgrade:{status:"rolled_back",release:{version:"v2"},message:"startup failed"}});
  assert(rollbackText.includes("版本不一致") && rollbackText.includes("已自动回滚") && rollbackText.includes("startup failed"));
  const requests = [];
  upgrades.app.multiAgentRequest = async (endpoint, method, body) => { requests.push({endpoint,method,body}); return {results:[{id:"node-a",status:"queued"}]}; };
  upgrades.app.loadMultiAgentRuntimes = async () => {};
  await upgrades.app.distributeClientUpgrade(false);
  assert.equal(requests.length, 0, "empty selection must not dispatch to all clients");
  upgrades.app.clientUpgradeSelection = new Set(["node-a"]);
  await upgrades.app.distributeClientUpgrade(false);
  assert.equal(JSON.stringify(requests[0].body), JSON.stringify({runtime_ids:["node-a"]}));
  await upgrades.app.distributeClientUpgrade(true);
  assert.equal(requests[1].body.all, true);
  await upgrades.app.distributeClientUpgrade(false, "node-b");
  assert.equal(requests[2].body.runtime_ids[0], "node-b");
  upgrades.app.multiAgentRequest = async () => { throw new Error("403"); };
  await upgrades.app.distributeClientUpgrade(true);
  assert(upgrades.get("ma-runtime-message").textContent.includes("403"));
  assert.equal(upgrades.app.clientUpgradeDispatching, false);
  const template = browser();
  let savedTemplate = {state_dir: "custom-state", default_executor: "opencode", executors: [{id: "opencode", kind: "opencode", command: "opencode"}]};
  template.app.api = async (url, options) => {
    assert.strictEqual(url, "/api/diagnosis/client-packages/config-template");
    if (options?.method === "PUT") savedTemplate = JSON.parse(options.body);
    return {ok: true, json: async () => savedTemplate};
  };
  await template.app.loadAgentCliConfigSettings();
  assert.strictEqual(template.get("agent-cli-config-save").hidden, false);
  template.get("agent-cli-config-editor").value = JSON.stringify({...savedTemplate, max_concurrency: 9});
  await template.app.saveAgentCliConfigSettings();
  await template.app.renderAgentCliConfigTemplate();
  const downloadConfig = JSON.parse(template.get("agent-cli-config-template").textContent);
  assert.strictEqual(downloadConfig.max_concurrency, 9);
  assert.strictEqual(downloadConfig.state_dir, "custom-state");
  assert.strictEqual(downloadConfig.manager_url, "https://manager.test");
  assert.strictEqual(savedTemplate.manager_url, undefined);

  // loadMultiAgentRuntimes must not wait on a slow/stalled config-template request.
  {
    const fast = browser();
    let resolveTemplate;
    fast.app.loadAgentCliConfigSettings = () => new Promise(resolve => { resolveTemplate = resolve; });
    let runtimeCalls = 0;
    fast.app.multiAgentRequest = async (path) => {
      assert.strictEqual(path, "runtimes");
      runtimeCalls++;
      return [{ id: "rt-fast", name: "Fast Node", platform: "linux/amd64", approved: true, online: true, agents: [{ id: "opencode", name: "OpenCode", kind: "opencode", available: true }] }];
    };
    await fast.app.loadMultiAgentRuntimes();
    assert.strictEqual(runtimeCalls, 1, "runtimes must be fetched without waiting for config-template");
    assert.strictEqual(fast.app.multiAgentRuntimes.length, 1);
    assert.strictEqual(fast.get("ma-runtime-kpi-total").textContent, "1");
    assert.strictEqual(fast.get("ma-runtime-kpi-executors").textContent, "1");
    resolveTemplate({});
  }

  // 验证步骤 3 命令与步骤 2 配置模板保持一致 (默认 opencode)
  assert.ok(template.get("agent-cli-test-cmd-win").textContent.includes("--id opencode"), "win test cmd should default to opencode");
  assert.ok(template.get("agent-cli-test-cmd-linux").textContent.includes("--id opencode"), "linux test cmd should default to opencode");
  assert.strictEqual(template.get("agent-cli-test-target-name").textContent, "opencode");

  // 当步骤 2 模板切换为 codex 时，步骤 3 自动联动同步为 codex
  savedTemplate = {
    state_dir: "custom-state",
    default_executor: "codex",
    executors: [{id: "codex", name: "Local Codex CLI", kind: "codex", command: "codex"}]
  };
  await template.app.renderAgentCliConfigTemplate();
  assert.ok(template.get("agent-cli-test-cmd-win").textContent.includes("--id codex"), "win test cmd should sync to codex");
  assert.ok(template.get("agent-cli-test-cmd-linux").textContent.includes("--id codex"), "linux test cmd should sync to codex");
  assert.strictEqual(template.get("agent-cli-test-target-name").textContent, "Local Codex CLI");

  // 验证复制测试命令功能
  let copiedText = "";
  const mockClipboard = { clipboard: { writeText: async (t) => { copiedText = t; } } };
  template.window.navigator = mockClipboard;
  template.context.navigator = mockClipboard;
  await template.app.copyAgentCliTestCommand("win");
  assert.ok(copiedText.includes(".\\agent-cli.exe test --config .\\config.json --id codex"));
  await template.app.copyAgentCliTestCommand("linux");
  assert.ok(copiedText.includes("./agent-cli test --config ./config.json --id codex"));

  template.app.currentUser.role = "user";
  await template.app.loadAgentCliConfigSettings();
  assert.strictEqual(template.get("agent-cli-config-editor").readOnly, true);
  assert.strictEqual(template.get("agent-cli-config-save").hidden, true);
  template.get("agent-cli-config-editor").value = '{"manager_url":"http://override"}';
  await template.app.saveAgentCliConfigSettings();
  assert(template.get("agent-cli-config-message").textContent.includes("manager_url"));

  const logProcess = browser();
  const logJob = { id: "job-data", log_analyses: [{ id: "analysis-one", file: "node-a/storage.log", execution: "platform", dataset_available: true, result: { scan_complete: true, match_count_exact: true, result_set_complete: true, preview_truncated: true, bytes_scanned: 900, total_bytes: 900, lines_scanned: 100, match_count: 90, unparsed_records: 0, excluded_no_timestamp: 0, duration_ms: 5 } }] };
  logProcess.app.renderMultiAgentLogData(logJob);
  const analysisDetail = logProcess.get("ma-log-data-records").children[0];
  assert(analysisDetail.children[1].textContent.includes("预览已截断；完整匹配集完整"));
  analysisDetail.open = true;
  logJob.log_analyses[0].result.cache_hit = true;
  logProcess.app.renderMultiAgentLogData(logJob);
  assert.equal(logProcess.get("ma-log-data-records").children[0].open, true);
  logProcess.app.renderMultiAgentLogData(null);
  assert.equal(logProcess.get("ma-log-data-process").hidden, true);
  const trace = browser();
  trace.app.resetMultiAgentDesignProcess("agent", true);
  const traceStep = { id: 1, round: 1, assistant_id: "agent-designer", assistant_name: "设计专家", status: "running", started_at: "2026-10-26T10:00:00Z", system_prompt: "<script>alert(1)</script>", user_prompt: "需求" };
  trace.app.renderMultiAgentDesignStep("agent", traceStep);
  const traceDetail = trace.get("ma-agent-design-process-steps").children[0];
  traceDetail.open = true;
  trace.app.renderMultiAgentDesignStep("agent", { ...traceStep, status: "completed", response: "草稿", duration_ms: 12 });
  assert.equal(traceDetail.open, true, "stream updates must preserve folding state");
  assert.equal(traceDetail.children[1].children[1].textContent, traceStep.system_prompt, "render prompt as text, never HTML");
  assert.equal(traceDetail.children[3].children[1].textContent, "草稿");
  assert.equal(trace.get("ma-skill-design-process-steps").children.length, 0, "Agent trace must not populate Skill trace");
  trace.app.resetMultiAgentDesignProcess("agent");
  assert.equal(trace.get("ma-agent-design-process-steps").children.length, 0);
  assert.equal(trace.get("ma-agent-design-process").hidden, true);
  const streamEvents = [{ type: "step", data: traceStep }, { type: "result", data: { stop_reason: "approved" } }];
  const streamBytes = new TextEncoder().encode(streamEvents.map(event => JSON.stringify(event)).join("\n") + "\n");
  let streamPath;
  const responseFor = bytes => ({ ok: true, body: new ReadableStream({ start(controller) { for (let i = 0; i < bytes.length; i += 7) controller.enqueue(bytes.slice(i, i + 7)); controller.close(); } }) });
  trace.app.api = async path => { streamPath = path; return responseFor(streamBytes); };
  const observed = [];
  const streamed = await trace.originalRequest("config/agent-design", "POST", {}, { onDesignEvent: step => observed.push(step) });
  assert.equal(streamPath, "/api/diagnosis/config/agent-design?stream=1");
  assert.equal(observed[0].assistant_name, "设计专家", "split UTF-8 chunks must decode correctly");
  assert.equal(streamed.stop_reason, "approved");
  trace.app.api = async () => responseFor(new TextEncoder().encode(JSON.stringify({ type: "error", data: "审核失败" }) + "\n"));
  await assert.rejects(trace.originalRequest("config/skill-design", "POST", {}, { onDesignEvent() {} }), /审核失败/);
  trace.app.api = async () => responseFor(new Uint8Array());
  await assert.rejects(trace.originalRequest("config/agent-design", "POST", {}, { onDesignEvent() {} }), /未收到最终结果/);
  const b = browser(); const { app, get, add } = b;
  assert.equal(app.getDiagnosisContextStatus({status:"in_progress",phase:"context_compaction"}), "正在整理历史");
  assert.equal(app.getDiagnosisContextStatus({status:"in_progress",phase:"native_context_recovery"}), "正在重建会话");
  assert.equal(app.getDiagnosisContextStatus({status:"done",phase:"native_context_recovery",context_recoveries:1}), "已恢复 1 次 · 整理历史 0 次");
  assert.equal(app.getDiagnosisContextStatus({status:"done"}), "");
  await app.openMultiAgentAdmin();
  assert.equal(app.activeTab, "ai-center");
  assert.equal(app.activeAICenterSubTab, "multi-agent-admin");
  assert.equal(get("rules-view-multi-agent-admin").style.display, "block");
  assert(!b.html.includes('id="modal-multi-agent'), "agent views must be embedded in page tabs");
  assert.equal(get("ma-agent-empty").hidden, false);
  await add("storage", "存储专家"); await add("network", "网络专家"); await add("sre", "SRE 专家");
  assert.equal(app.multiAgentConfig.agents.length, 3, "adding experts must append, not replace a selected one");
  assert.equal(get("ma-agent-list").children.length, 3);
  assert.equal(get("ma-agent-count").textContent, "3");
  assert(get("ma-config-state").textContent.includes("配置版本"));
  await add("storage", "accidental replacement");
  assert.equal(app.multiAgentConfig.agents[0].name, "存储专家");
  assert(get("ma-agent-editor-message").textContent.includes("已存在"));
  app.editMultiAgentExpert("network");
  assert.equal(get("ma-agent-id").disabled, true);
  get("ma-agent-name").value = "网络分析专家"; await app.saveMultiAgentExpert();
  assert.equal(app.multiAgentConfig.agents.length, 3);
  assert.equal(app.multiAgentConfig.agents[1].name, "网络分析专家");
  app.markMultiAgentConfigDirty();
  const getsBefore = b.calls.filter(call => call.endpoint === "config").length;
  await app.openMultiAgentAdmin();
  assert.equal(b.calls.filter(call => call.endpoint === "config").length, getsBefore, "reopening must preserve unpublished multi-agent draft");
  assert.equal(app.multiAgentConfig.agents.length, 3);
  app.editMultiAgentExpert("");
  const autoGeneratedId = get("ma-agent-id").value;
  assert(autoGeneratedId.startsWith("agent-"), "Agent ID must be automatically generated with prefix agent-");
  app.regenerateMultiAgentExpertID();
  const refreshedId = get("ma-agent-id").value;
  assert(refreshedId.startsWith("agent-") && refreshedId !== autoGeneratedId, "Regenerated Agent ID must be distinct");

  get("ma-agent-id").value = "remote"; get("ma-agent-name").value = "OpenCode 专家"; get("ma-agent-instructions").value = "分析存储证据";
  get("ma-agent-executor").value = "remote"; app.toggleMultiAgentExecutor();
  assert.equal(get("ma-agent-remote-fields").hidden, false);
  assert(get("ma-agent-local-executor").children.length >= 2, "Executor dropdown must contain default and registered options");

  // Verify custom executor toggle
  app.toggleMultiAgentCustomExecutorInput();
  assert.equal(get("ma-agent-custom-executor-input").style.display, "");
  app.toggleMultiAgentCustomExecutorInput();
  assert.equal(get("ma-agent-custom-executor-input").style.display, "none");

  await app.saveMultiAgentExpert();
  assert(get("ma-agent-editor-message").textContent.includes("至少一个"));
  get("ma-agent-runtimes").children[0].selected = true; get("ma-agent-local-executor").value = "opencode"; await app.saveMultiAgentExpert();
  assert.equal(app.multiAgentConfig.agents[3].runtime_ids[0], "runtime-a");
  assert.equal(app.multiAgentConfig.agents[3].executor_id, "opencode");
  await app.publishMultiAgentConfig();
  const saved = b.calls.filter(call => call.method === "PUT").pop().body;
  assert.equal(saved.agents.length, 4);
  assert.equal(app.multiAgentConfigDirty, false);
  await app.openMultiAgentAdmin(); assert.equal(app.multiAgentConfig.agents.length, 4, "published experts must survive reload");

  const failure = browser(); await failure.app.openMultiAgentAdmin(); await failure.add("first");
  failure.app.multiAgentRequest = async () => { throw new Error("503"); };
  await failure.app.publishMultiAgentConfig();
  assert.equal(failure.app.multiAgentConfigDirty, true); assert.equal(failure.get("ma-config-fields").disabled, false);
  assert(failure.get("ma-admin-message").textContent.includes("503"));

  const unavailable = browser(); unavailable.app.multiAgentRequest = async (endpoint, method, body) => {
    if (endpoint === "runtimes") throw new Error("offline");
    if (method === "PUT") return { ...JSON.parse(JSON.stringify(body)), revision: 1 };
    return { revision: 0, agents: [], bindings: [] };
  };
  await unavailable.app.openMultiAgentAdmin(); await unavailable.add("builtin"); assert.equal(unavailable.app.multiAgentConfig.agents.length, 1, "runtime lookup failure must not block builtin expert creation");
  const reader = browser(); reader.app.currentUser.role = "user";
  await reader.app.openMultiAgentAdmin();
  assert(reader.calls.some(call => call.endpoint === "config"), "ordinary users can browse Agent configuration");
  await reader.app.switchRulesSubTab("multi-agent-admin");
  assert.equal(reader.app.activeAICenterSubTab, "multi-agent-admin");
  reader.app.loadRules = () => {};
  await reader.app.switchTab("rules"); reader.app.updateUserUI();
  assert.equal(reader.get("ai-subtab-btn-multi-agent-admin").hidden, false);
  assert.equal(reader.get("ai-subtab-btn-ai-knowledge").hidden, false);
  const tabs = browser();
  tabs.app.currentArchiveId = "archive-1";
  tabs.app.viewDiagnosis = () => {
    tabs.get("modal-diagnosis").classes.add("active");
    tabs.app.activeDiagnosisSubTab = "multi-agent";
  };
  await tabs.app.openMultiAgentCenter();
  assert.equal(tabs.get("modal-diagnosis").classes.has("active"), true);
  const job = { id: "job", archive_id: "archive-1", revision: 1, issues: [{ status: "in_progress" }] };
  const option = { value: "job", selected: false }; tabs.get("ma-job-select").append(option);
  tabs.app.multiAgentRequest = async () => job; tabs.app.renderMultiAgentJob = () => {};
  await tabs.app.selectMultiAgentJob("job"); assert.equal(tabs.timers.size, 1);
  tabs.app.activeDiagnosisSubTab = "rules";
  tabs.app.closeMultiAgentCenter(); assert.equal(tabs.timers.size, 0);
  await tabs.app.selectMultiAgentJob("job"); assert.equal(tabs.timers.size, 0, "in-flight refresh must not restart polling after leaving the tab");
  tabs.app.activeDiagnosisSubTab = "multi-agent";
  await tabs.app.selectMultiAgentJob("job"); assert.equal(tabs.timers.size, 1, "returning to tasks resumes progress refresh");
  tabs.app.closeModal("modal-diagnosis"); assert.equal(tabs.timers.size, 0);
  const draft = browser(); await draft.app.openMultiAgentAdmin(); await draft.add("retained");
  await draft.app.openMultiAgentCenter(); await draft.app.openMultiAgentAdmin();
  assert.equal(draft.app.multiAgentConfig.agents[0].id, "retained", "switching page tabs preserves unpublished experts");
  const workflow = browser(); workflow.get("modal-workflow-ai").classes.add("active");
  await workflow.app.openMultiAgentCenter();
  assert.equal(workflow.get("modal-workflow-ai").classList.contains("active"), false, "workflow progress shortcut must release the underlying page");
  const design = browser(); await design.app.openMultiAgentAdmin();
  design.app.editMultiAgentExpert("");
  const designGet = design.get;
  designGet("ma-agent-id").value = "keep-id";
  designGet("ma-agent-executor").value = "remote";
  designGet("ma-agent-design-description").value = "分析磁盘慢";
  const designResult = { draft: { name: "磁盘专家", instructions: "检查证据与反证", knowledge: "", skill_ids: [], assumptions: ["日志可用"], missing: ["设备健康信息"] }, review: { approved: true, summary: "审核通过", issues: [] } };
  designResult.rounds = [
    { round: 1, review: { approved: false, summary: "缺少反证", issues: ["补充反证步骤"] } },
    { round: 2, review: designResult.review },
  ];
  designResult.stop_reason = "approved";
  let designCalls = 0;
  design.app.multiAgentRequest = async endpoint => {
    assert.equal(endpoint, "config/agent-design", "generation must not publish config");
    designCalls++; return designResult;
  };
  await design.app.generateMultiAgentExpertDraft();
  assert(designGet("ma-agent-design-history").textContent.includes("补充反证步骤"));
  assert(designGet("ma-agent-design-history").textContent.includes("第 2 轮 · 通过"));
  assert(designGet("ma-agent-design-status").textContent.includes("共 2 轮"));
  assert.equal(designGet("ma-agent-instructions").value, "", "generation must not overwrite fields before apply");
  designGet("ma-agent-name").value = "手动修改";
  design.app.applyMultiAgentExpertDraft();
  assert.equal(designGet("ma-agent-name").value, "手动修改", "stale draft must not overwrite edits");
  await design.app.generateMultiAgentExpertDraft();
  design.app.applyMultiAgentExpertDraft();
  assert.equal(designGet("ma-agent-instructions").value, designResult.draft.instructions);
  assert.equal(designGet("ma-agent-id").value, "keep-id");
  assert.equal(designGet("ma-agent-executor").value, "remote");
  designResult.review = { approved: false, summary: "缺少步骤", issues: ["补充排查方法"] };
  designResult.stop_reason = "max_rounds";
  await design.app.generateMultiAgentExpertDraft();
  assert.equal(designGet("ma-agent-design-apply").disabled, true);
  assert(designGet("ma-agent-design-status").textContent.includes("达到轮次上限"));
  designGet("ma-agent-instructions").value = "保留原职责";
  design.app.applyMultiAgentExpertDraft();
  assert.equal(designGet("ma-agent-instructions").value, "保留原职责");
  designResult.stop_reason = "timeout";
  await design.app.generateMultiAgentExpertDraft();
  assert.equal(designGet("ma-agent-design-apply").disabled, true);
  assert(designGet("ma-agent-design-status").textContent.includes("已超时"));
  let resolveDesign;
  design.app.multiAgentRequest = () => new Promise(resolve => { resolveDesign = resolve; });
  const pendingDesign = design.app.generateMultiAgentExpertDraft();
  design.app.closeMultiAgentExpertEditor();
  resolveDesign(designResult); await pendingDesign;
  assert.equal(design.app.multiAgentDesignResult, null, "late response after closing must be ignored");
  assert.equal(designGet("ma-agent-design-preview").hidden, true);
  assert.equal(designCalls, 4);
  const skillDesign = browser(); await skillDesign.app.openMultiAgentAdmin();
  await skillDesign.add("skill-owner");
  skillDesign.app.multiAgentConfig.agents[0].executor = "remote";
  skillDesign.app.multiAgentConfig.agents[0].runtime_ids = ["runtime-a"];
  skillDesign.app.multiAgentConfig.agents[0].executor_id = "opencode";
  skillDesign.app.editMultiAgentSkill("");
  const skillGet = skillDesign.get;
  skillGet("ma-skill-agents").children[0].selected = true;
  skillGet("ma-skill-design-description").value = "创建磁盘检查 Skill";
  const skillResult = {
    draft: { id: "disk-check", name: "磁盘检查", description: "磁盘排查", content: "使用 references/check.md 收集证据", files: { "references/check.md": "检查清单" }, assumptions: [], missing: [] },
    review: { approved: true, summary: "通过", issues: [] },
    rounds: [{ round: 1, review: { approved: false, summary: "缺少引用", issues: ["引用检查清单"] } }, { round: 2, review: { approved: true, summary: "通过", issues: [] } }],
    stop_reason: "approved",
  };
  let skillCalls = 0;
  skillDesign.app.multiAgentRequest = async (endpoint, method, body) => {
    assert.equal(endpoint, "config/skill-design", "generation must not save config");
    assert.equal(body.editing_id, "");
    skillCalls++; return skillResult;
  };
  await skillDesign.app.generateMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-content").value, "");
  assert(skillGet("ma-skill-design-history").textContent.includes("引用检查清单"));
  skillGet("ma-skill-name").value = "手动编辑";
  skillDesign.app.applyMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-name").value, "手动编辑", "stale skill draft must not overwrite edits");
  await skillDesign.app.generateMultiAgentSkillDraft();
  skillDesign.app.applyMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-id").value, "disk-check");
  assert.equal(skillGet("ma-skill-content").value, skillResult.draft.content);
  assert.equal(JSON.parse(skillGet("ma-skill-files").value)["references/check.md"], "检查清单");
  assert.equal(skillGet("ma-skill-agents").selectedOptions.length, 1, "AI must preserve sharing selection");
  assert.equal(skillDesign.app.multiAgentConfig.skills?.length || 0, 0, "applying must not publish skill");
  skillResult.review = { approved: false, summary: "仍缺少步骤", issues: ["补充验证"] };
  skillResult.stop_reason = "max_rounds";
  await skillDesign.app.generateMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-design-apply").disabled, true);
  assert(skillGet("ma-skill-design-status").textContent.includes("达到轮次上限"));
  skillDesign.app.applyMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-content").value, skillResult.draft.content);
  skillGet("ma-skill-files").value = "invalid JSON";
  await skillDesign.app.generateMultiAgentSkillDraft();
  assert.equal(skillCalls, 3, "invalid supporting file JSON must not reach API");
  skillGet("ma-skill-files").value = "{}";
  let resolveSkill;
  skillDesign.app.multiAgentRequest = () => new Promise(resolve => { resolveSkill = resolve; });
  const pendingSkill = skillDesign.app.generateMultiAgentSkillDraft();
  skillDesign.app.closeMultiAgentSkillEditor();
  resolveSkill(skillResult); await pendingSkill;
  assert.equal(skillDesign.app.multiAgentSkillDesignResult, null);
  assert.equal(skillGet("ma-skill-design-preview").hidden, true);
  skillDesign.app.multiAgentConfig.skills = [{ ...skillResult.draft }];
  skillDesign.app.editMultiAgentSkill("disk-check");
  skillGet("ma-skill-design-description").value = "改进现有技能";
  skillResult.review = { approved: true, summary: "通过", issues: [] };
  skillDesign.app.multiAgentRequest = async (endpoint, method, body) => { assert.equal(body.editing_id, "disk-check"); return skillResult; };
  await skillDesign.app.generateMultiAgentSkillDraft();
  skillDesign.app.applyMultiAgentSkillDraft();
  assert.equal(skillGet("ma-skill-id").value, "disk-check");
  assert.equal(skillGet("ma-skill-id").disabled, true);
  {
    const stale = browser();
    const draft = {revision: 1, agents: [{id: "unsaved"}]};
    stale.app.multiAgentConfig = draft;
    stale.app.api = async () => ({ok:false,status:409,text:async()=>"diagnosis state conflict"});
    await assert.rejects(stale.originalRequest("config","PUT",draft), error => error.status === 409 && error.message.includes("草稿已保留") && error.message.includes("刷新页面"));
    assert.strictEqual(stale.app.multiAgentConfig,draft,"conflicting saves must preserve the local draft");
  }
  {
    // Regression check: Prompt extraction and structured fallback in renderMultiAgentTerminal
    const instance = browser();
    const app = instance.app;
    const termContainer = instance.document.createElement("div");

    // 1. Manager Builtin output with "[DISPATCHED PROMPT / 下发提示词与完整上下文]"
    const builtinOutput = `
================================================================================
[MANAGER-BUILTIN CALL] 内置模型调用 (第 1 轮推演): Job=job-builtin, Run=run-1
[SESSION ID] session-123
--------------------------------------------------------------------------------
[DISPATCHED PROMPT / 下发提示词与完整上下文]
--- [SYSTEM PROMPT / 角色设定] ---
你是顶级存储专家。

--- [TASK PROMPT / 任务提示词] ---
分析日志：IO报错时间窗口、错误码分布与触发条件
--------------------------------------------------------------------------------
[MODEL OUTPUT START]
================================================================================
{"tool": null, "result": {"summary": "分析中"}}
`;
    const runBuiltin = { id: "run-1", output: builtinOutput, status: "completed" };
    const issueBuiltin = { id: "iss-1", title: "分析任务", component: "存储" };
    const jobBuiltin = { id: "job-builtin", symptom: "IO异常" };
    const extractedBuiltin = app.extractDispatchedPrompt(builtinOutput, issueBuiltin, jobBuiltin);
    assert(extractedBuiltin.includes("你是顶级存储专家。"), "builtin prompt system section must be extracted");
    assert(extractedBuiltin.includes("分析日志：IO报错时间窗口、错误码分布与触发条件"), "builtin prompt task section must be extracted");

    // 2. Agent CLI output with "[DISPATCHED PROMPT / 下发提示词与上下文]"
    const cliOutput = `
================================================================================
[AGENT-CLI CALL] API 模型调用 (第 1 轮推演): Provider=ollama, Model=qwen2.5
--------------------------------------------------------------------------------
[DISPATCHED PROMPT / 下发提示词与上下文]
--- [SYSTEM PROMPT / 角色设定] ---
你是网络路由专家。

--- [TASK PROMPT / 任务提示词] ---
排查网络丢包与重传。
--------------------------------------------------------------------------------
[MODEL OUTPUT START]
{"tool": null, "result": {"summary": "网络正常"}}
`;
    const extractedCli = app.extractDispatchedPrompt(cliOutput, issueBuiltin, jobBuiltin);
    assert(extractedCli.includes("你是网络路由专家。"), "cli prompt system section must be extracted");
    assert(extractedCli.includes("排查网络丢包与重传。"), "cli prompt task section must be extracted");

    // 3. Fallback when output is empty / streaming / missing prompt banner
    const issueRich = {
      id: "iss-3",
      title: "分析日志：IO报错时间窗口、错误码分布与触发条件",
      question: "深入排查底层存储 IO 超时与挂死根因",
      component: "底层存储",
      agent_id: "storage-expert",
      phase: "investigation"
    };
    const jobRich = {
      id: "job-squad",
      kind: "squad",
      symptom: "存储性能严重劣化",
      squad: { id: "sq-1", name: "存储保障小队", leader_agent_id: "squad-leader" },
      acceptance: {
        criteria: [
          { id: "C1", description: "锁定 IO 挂死节点", verification: "查看内核 dmesg 与日志" }
        ]
      }
    };
    const extractedFallback = app.extractDispatchedPrompt("", issueRich, jobRich);
    assert(extractedFallback.includes("存储保障小队"), "fallback must include squad name");
    assert(extractedFallback.includes("深入排查底层存储 IO 超时与挂死根因"), "fallback must include question instructions");
    assert(extractedFallback.includes("底层存储"), "fallback must include component");
    assert(extractedFallback.includes("storage-expert"), "fallback must include agent_id");
    assert(extractedFallback.includes("锁定 IO 挂死节点"), "fallback must include acceptance criteria");

    // 4. Integrated inspector DOM test (terminal tab)
    app.multiAgentJob = { ...jobRich, issues: [issueRich], runs: [{ id: "run-3", issue_id: "iss-3", output: builtinOutput, status: "completed" }] };
    app.multiAgentDetailID = "iss-3";
    app.multiAgentSelectedRunID = "run-3";
    app.multiAgentUserTabSelected = true;
    app.multiAgentInspectorTab = "terminal";
    app.renderMultiAgentDetail(true);
    const detail = instance.get("ma-detail");
    const termBlock = detail.children.find(c => c.tag === "div" && (c.className === "ma-terminal-block" || c.classes.has("ma-terminal-block")));
    const detailsEl = termBlock?.children.find(c => c.tag === "details");
    assert(detailsEl && detailsEl.innerHTML.includes("分析日志：IO报错时间窗口"), "rendered terminal tab must contain details with extracted prompt");
  }
  {
    // Test: Agent collaborative workbench tab title is fixed and current job bar displays archive & flow
    const instance = browser();
    const app = instance.app;
    const tabBtn = instance.get("diag-tab-btn-multi-agent");
    // Test mode switching preserves fixed tab title
    app.setMultiAgentWorkbenchMode(true);
    assert.strictEqual(tabBtn.textContent, "🤖 Agent 协同工作台", "squad mode must keep fixed Agent collaborative workbench title");
    assert.strictEqual(instance.get("ma-dag-label").textContent, "⚡ 小队阶段因果依赖流 (DAG Topology Flow):");

    app.setMultiAgentWorkbenchMode(false);
    assert.strictEqual(tabBtn.textContent, "🤖 Agent 协同工作台", "non-squad mode must keep fixed Agent collaborative workbench title");
    assert.strictEqual(instance.get("ma-dag-label").textContent, "⚡ 小队阶段因果依赖流 (DAG Topology Flow):");

    // Test updateMultiAgentCurrentJobBar with archive-scoped squad job
    const diagSquadJob = {
      id: "job-sq-1",
      kind: "squad",
      archive_id: "ceph-cluster-logs.tar.gz",
      squad: { id: "squad-storage", name: "存储排障保障小队", workflow_type: "diagnostic" },
      symptom: "OSD 延迟突增",
      status: "in_progress",
      created_at: "2026-10-29T10:00:00Z"
    };
    app.updateMultiAgentCurrentJobBar(diagSquadJob);
    const timeEl = instance.get("ma-current-job-time");
    assert(timeEl.textContent.includes("📦 关联归档: ceph-cluster-logs.tar.gz"), "must display archive package name");
    assert(timeEl.textContent.includes("⚡ 流程: 专家诊断小队 (存储排障保障小队)"), "must display diagnostic squad flow name");

    // Test updateMultiAgentCurrentJobBar with global squad job (no archive)
    const globalSquadJob = {
      id: "job-sq-2",
      kind: "squad",
      archive_id: "",
      squad: { id: "squad-delivery", name: "版本交付验收小队", workflow_type: "generic" },
      symptom: "发布上线验收",
      status: "done",
      created_at: "2026-10-29T10:30:00Z"
    };
    app.updateMultiAgentCurrentJobBar(globalSquadJob);
    assert(timeEl.textContent.includes("📦 关联归档: 全局小队任务 (无绑定归档)"), "must display global squad archive placeholder");
    assert(timeEl.textContent.includes("⚡ 流程: 专家协作小队 (版本交付验收小队)"), "must display collaborative squad flow name");

    // Test updateMultiAgentCurrentJobBar with legacy/read-only job
    const legacyJob = {
      id: "job-legacy-1",
      kind: "root",
      archive_id: "legacy-logs.tar.gz",
      symptom: "网络重传",
      status: "done"
    };
    app.updateMultiAgentCurrentJobBar(legacyJob);
    assert(timeEl.textContent.includes("📦 关联归档: legacy-logs.tar.gz"), "must display legacy archive name");
    assert(timeEl.textContent.includes("⚡ 流程: 历史兼容诊断"), "must display legacy compatible flow name");

    // Test 1: renderMultiAgentDAGRibbon displays stage name without #issue-id
    const dagJob = {
      id: "job-dag-test",
      kind: "squad",
      status: "in_progress",
      config: { agents: [{ id: "storage-agent", name: "存储专家" }, { id: "squad-leader", name: "小队长" }] },
      issues: [
        { id: "stage-1", kind: "component", agent_id: "storage-agent", title: "分析存储节点超时原因", status: "in_progress" },
        { id: "stage-2", kind: "squad_leader", agent_id: "squad-leader", title: "复核并汇总小队交付成果", status: "todo", dependencies: ["stage-1"] }
      ]
    };
    app.renderMultiAgentDAGRibbon(dagJob);
    const dagNodes = instance.get("ma-dag-nodes");
    assert(dagNodes.children.length > 0, "DAG nodes must be populated");
    const node1Text = dagNodes.children[0].textContent;
    assert(node1Text.includes("分析存储节点超时原因"), "DAG node must display stage title: " + node1Text);
    assert(!node1Text.includes("stage-1"), "DAG node must NOT include raw issue-id: " + node1Text);
    assert(!node1Text.includes("#"), "DAG node must NOT include # tag: " + node1Text);
    assert(node1Text.includes("存储专家"), "DAG node should include agent role badge: " + node1Text);

    // Test 2: renderMultiAgentFinalDiagnosis when job is completed
    const completedSquadJob = {
      id: "job-sq-done",
      kind: "squad",
      status: "done",
      config: { agents: [{ id: "leader", name: "小队长" }] },
      issues: [
        {
          id: "stage-final",
          kind: "squad_leader",
          agent_id: "leader",
          title: "最终交付与复核",
          status: "done",
          result: {
            summary: "确认为磁盘坏道导致写入超时",
            verdict: "root_cause_found",
            root_cause_component: "osd.3",
            report: "### 最终复核交付报告\n经小队排查，OSD.3 存在底层 I/O 阻塞并引发雪崩。",
            suggested_actions: [
              { title: "隔离坏盘", risk_level: "high", description: "下线 osd.3 节点并触发数据重平衡", command: "ceph osd out 3" }
            ],
            acceptance_checks: [
              { criterion_id: "C1", status: "passed", reason: "成功确认根因" }
            ]
          }
        }
      ]
    };
    app.multiAgentJob = completedSquadJob;
    app.renderMultiAgentFinalDiagnosis(completedSquadJob);
    const finalPanel = instance.get("ma-final-diagnosis-panel");
    const finalBody = instance.get("ma-final-diagnosis-body");
    const finalBadge = instance.get("ma-final-verdict-badge");
    assert.equal(finalPanel.style.display, "block", "final diagnosis panel must be visible when job is done");
    assert(finalBadge.textContent.includes("核心根因已确证"), "must render correct verdict badge");
    assert(finalBody.textContent.includes("确认为磁盘坏道导致写入超时"), "must render summary callout");
    assert(finalBody.textContent.includes("osd.3"), "must render root cause component");
    assert(finalBody.textContent.includes("隔离坏盘"), "must render suggested action title");
    assert(finalBody.textContent.includes("ceph osd out 3"), "must render command");
    assert(finalBody.textContent.includes("C1"), "must render acceptance check");

    // Test 3: renderMultiAgentFinalDiagnosis when job is in_progress without final result
    const runningJob = {
      id: "job-running",
      kind: "squad",
      status: "in_progress",
      issues: [
        { id: "stage-1", kind: "component", status: "in_progress", title: "排查中" }
      ]
    };
    app.renderMultiAgentFinalDiagnosis(runningJob);
    assert.equal(finalPanel.style.display, "none", "final diagnosis panel must stay hidden while running without completion");

    // Test 4: DOM layout order check in index.html
    const indexHtml = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
    const idxFinalPanel = indexHtml.indexOf('id="ma-final-diagnosis-panel"');
    const idxIssuesPanel = indexHtml.indexOf('id="ma-issues-panel"');
    const idxLogDataProcess = indexHtml.indexOf('id="ma-log-data-process"');
    const idxScrollContainer = indexHtml.indexOf('id="ma-report-scroll-container"');
    assert(idxFinalPanel > 0, "final diagnosis panel must exist in index.html");
    assert(idxIssuesPanel > 0, "issues panel must exist in index.html");
    assert(idxFinalPanel < idxIssuesPanel, "final diagnosis panel MUST be placed BEFORE issues panel for top prominence");
    assert(idxScrollContainer > idxFinalPanel, "report scroll container must be inside final diagnosis panel");
    assert(idxLogDataProcess > idxScrollContainer, "log data process MUST be placed inside report scroll container as technical appendix");
  }

  // Squad UI layout, card grid, modal dialog, and data table regression tests
  {
    const instance = browser();
    const app = instance.app;
    const get = instance.get;

    // 1. Verify index.html contains the new structural elements
    const indexHtml = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
    assert(indexHtml.includes('id="ma-squad-kpi-ribbon"'), "must include KPI ribbon");
    assert(indexHtml.includes('id="ma-kpi-squads-count"'), "must include squads KPI count");
    assert(indexHtml.includes('id="ma-kpi-tasks-running"'), "must include running tasks KPI count");
    assert(indexHtml.includes('id="ma-kpi-tasks-done"'), "must include done tasks KPI count");
    assert(indexHtml.includes('id="ma-squad-list"'), "must include squad list grid container");
    assert(indexHtml.includes('id="ma-squad-task-table"'), "must include squad tasks table");
    assert(indexHtml.includes('id="ma-squad-tasks-search"'), "must include tasks search input");
    assert(indexHtml.includes('id="ma-squad-tasks-filter-status"'), "must include status filter");
    assert(indexHtml.includes('id="modal-create-squad-task"'), "must include create squad task modal");
    assert(indexHtml.includes('id="ma-squad-task-squad"'), "must include squad selector");
    assert(indexHtml.includes('id="ma-squad-task-archive"'), "must include archive selector");
    assert(indexHtml.includes('id="ma-squad-task-title"'), "must include title input");
    assert(indexHtml.includes('id="ma-squad-task-description"'), "must include description textarea");
    assert(indexHtml.includes('id="ma-squad-task-submit"'), "must include submit button");

    // 2. Test renderAgentSquads() with multiple squads
    app.multiAgentConfig = {
      agents: [
        { id: "agent-sre", name: "SRE专家" },
        { id: "agent-storage", name: "存储专家" },
        { id: "agent-net", name: "网络专家" }
      ],
      squads: [
        {
          id: "squad-diag",
          name: "存储内核诊断组",
          workflow_type: "diagnostic",
          description: "排查 OSD 异常宕机",
          leader_agent_id: "agent-sre",
          member_ids: ["agent-sre", "agent-storage"]
        },
        {
          id: "squad-net",
          name: "网络与路由协同组",
          workflow_type: "generic",
          description: "排查交换机与网卡丢包",
          leader_agent_id: "agent-net",
          member_ids: ["agent-net", "agent-sre"]
        }
      ]
    };

    app.renderAgentSquads();

    // Verify KPI and badge updates
    assert.equal(get("ma-kpi-squads-count").textContent, "2");
    assert.equal(get("ma-squad-count-badge").textContent, "2 支小队");

    // Verify squad cards rendered in ma-squad-list
    const squadList = get("ma-squad-list");
    assert.equal(squadList.children.length, 2);
    const card0 = squadList.children[0];
    assert.equal(card0.className, "ma-squad-card");
    assert(card0.textContent.includes("存储内核诊断组"));
    assert(card0.textContent.includes("诊断流程"));
    assert(card0.textContent.includes("SRE专家"));
    assert(card0.textContent.includes("存储专家"));
    assert(card0.textContent.includes("排查 OSD 异常宕机"));

    const card1 = squadList.children[1];
    assert.equal(card1.className, "ma-squad-card");
    assert(card1.textContent.includes("网络与路由协同组"));
    assert(card1.textContent.includes("通用协作"));

    // Verify modal squad options populated
    const squadSelect = get("ma-squad-task-squad");
    assert.equal(squadSelect.children.length, 2);
    assert.equal(squadSelect.children[0].value, "squad-diag");
    assert.equal(squadSelect.children[1].value, "squad-net");

    // 3. Test openCreateSquadTaskModal and closeCreateSquadTaskModal
    let openedModalId = null;
    let closedModalId = null;
    const prevOpen = app.openModal.bind(app);
    const prevClose = app.closeModal.bind(app);
    app.openModal = id => { openedModalId = id; prevOpen(id); };
    app.closeModal = id => { closedModalId = id; prevClose(id); };

    app.openCreateSquadTaskModal("squad-net");
    assert.equal(openedModalId, "modal-create-squad-task");
    assert.equal(squadSelect.value, "squad-net");

    app.closeCreateSquadTaskModal();
    assert.equal(closedModalId, "modal-create-squad-task");

    // 4. Test squad tasks loading, KPI counting, and data table rendering
    const mockJobs = [
      {
        id: "task-001",
        title: "分析 OSD 宕机主因",
        description: "检查磁盘 I/O 延迟与心跳超期",
        squad: { id: "squad-diag", name: "存储内核诊断组" },
        archive_id: "cluster-log-20261030.tar.gz",
        status: "in_progress",
        created_at: "2026-10-30T02:00:00Z"
      },
      {
        id: "task-002",
        title: "分析网络波动对集群同步的影响",
        description: "抓包排查网卡重传",
        squad: { id: "squad-net", name: "网络与路由协同组" },
        archive_id: "",
        status: "done",
        created_at: "2026-10-30T01:00:00Z"
      },
      {
        id: "task-003",
        title: "修复日志归档异常",
        description: "处理索引损坏",
        squad: { id: "squad-diag", name: "存储内核诊断组" },
        archive_id: "corrupted.tar.gz",
        status: "failed",
        created_at: "2026-10-30T00:30:00Z"
      }
    ];

    app.multiAgentRequest = async endpoint => {
      if (endpoint === "squad-tasks") return mockJobs;
      return [];
    };

    get("ma-panel-squads").hidden = false;
    await app.loadSquadTasks();

    // Verify task KPIs
    assert.equal(get("ma-kpi-tasks-running").textContent, "1");
    assert.equal(get("ma-kpi-tasks-done").textContent, "1");
    assert.equal(get("ma-squad-tasks-badge").textContent, "3 条任务");

    // Verify table rows in ma-squad-tasks
    const tbody = get("ma-squad-tasks");
    assert.equal(tbody.children.length, 3, "must render 3 table rows");
    const row0 = tbody.children[0];
    assert(row0.textContent.includes("task-001"));
    assert(row0.textContent.includes("分析 OSD 宕机主因"));
    assert(row0.textContent.includes("存储内核诊断组"));
    assert(row0.textContent.includes("cluster-log-202"));
    assert(row0.textContent.includes("进行中"));
    assert(row0.textContent.includes("进入工作台"));
    assert(row0.textContent.includes("协同看板"));
    assert(row0.textContent.includes("阶段摘要"));

    // 5. Test filterSquadTasksTable by status and query
    get("ma-squad-tasks-filter-status").value = "done";
    app.filterSquadTasksTable();
    assert.equal(tbody.children.length, 1);
    assert(tbody.children[0].textContent.includes("task-002"));

    get("ma-squad-tasks-filter-status").value = "all";
    get("ma-squad-tasks-search").value = "OSD";
    app.filterSquadTasksTable();
    assert.equal(tbody.children.length, 1);
    assert(tbody.children[0].textContent.includes("task-001"));

    // Empty search match
    get("ma-squad-tasks-search").value = "nonexistent-query-xyz";
    app.filterSquadTasksTable();
    assert.equal(tbody.children.length, 1);
    assert(tbody.children[0].textContent.includes("没有符合当前筛选条件的小队任务"));

    // 6. Test Modal Dialogs and Checkbox Cards for Squads, Skills, and Agents
    // 6.1 Squad Editor Modal and Checkbox Grid
    app.editAgentSquad("");
    assert(app.activeModals.has("modal-squad-editor"), "opening squad editor must activate modal-squad-editor");
    assert.equal(get("modal-squad-editor").classes.has("active"), true);
    assert.equal(get("ma-squad-editor-title").textContent, "创建专家小队");

    const squadCbContainer = get("ma-squad-members-checkboxes");
    assert.equal(squadCbContainer.children.length, 3, "must render a checkbox card for each configured agent");
    // SRE is the first agent (default leader)
    assert(squadCbContainer.children[0].textContent.includes("👑 队长"));
    assert(squadCbContainer.children[0].classes.has("checked"));

    // Toggle the second agent (存储专家)
    const cardAgentStorage = squadCbContainer.children[1];
    const cbAgentStorage = cardAgentStorage.children[0];
    assert.equal(cbAgentStorage.checked, false);
    cbAgentStorage.checked = true;
    cbAgentStorage.onchange();
    assert(cardAgentStorage.classes.has("checked"));
    const memberPicker = get("ma-squad-member-picker");
    const optStorage = Array.from(memberPicker.options).find(o => o.value === "agent-storage");
    assert.equal(optStorage.selected, true, "toggling checkbox card must sync to hidden select");

    // Close squad editor
    app.closeAgentSquadEditor();
    assert(!app.activeModals.has("modal-squad-editor"), "closing squad editor must deactivate modal");

    // 6.2 Skill Editor Modal and Checkbox Grid
    app.editMultiAgentSkill("");
    assert(app.activeModals.has("modal-skill-editor"), "opening skill editor must activate modal-skill-editor");
    assert.equal(get("modal-skill-editor").classes.has("active"), true);
    assert.equal(get("ma-skill-editor-title").textContent, "创建共享技能");

    const skillCbContainer = get("ma-skill-agents-checkboxes");
    assert.equal(skillCbContainer.children.length, 3, "must render a checkbox card for each agent");
    // Check first agent for skill sharing
    const skillCard0 = skillCbContainer.children[0];
    const skillCb0 = skillCard0.children[0];
    assert.equal(skillCb0.checked, false);
    skillCb0.checked = true;
    skillCb0.onchange();
    assert(skillCard0.classes.has("checked"));
    const skillAgentsSelect = get("ma-skill-agents");
    assert.equal(skillAgentsSelect.children[0].selected, true, "toggling skill checkbox must sync hidden select");

    app.closeMultiAgentSkillEditor();
    assert(!app.activeModals.has("modal-skill-editor"), "closing skill editor must deactivate modal");

    // 6.3 Agent Editor Modal and Checkbox Grid
    app.multiAgentConfig.skills = [
      { id: "skill-osd", name: "OSD排查技能" },
      { id: "skill-net", name: "网络抓包技能" }
    ];
    app.editMultiAgentExpert("");
    assert(app.activeModals.has("modal-agent-editor"), "opening agent editor must activate modal-agent-editor");
    assert.equal(get("modal-agent-editor").classes.has("active"), true);
    assert.equal(get("ma-agent-editor-title").textContent, "新增 Agent");

    const agentSkillsContainer = get("ma-agent-skills-checkboxes");
    assert.equal(agentSkillsContainer.children.length, 2, "must render checkbox card for each configured skill");
    const agentSkillCard0 = agentSkillsContainer.children[0];
    const agentSkillCb0 = agentSkillCard0.children[0];
    agentSkillCb0.checked = true;
    agentSkillCb0.onchange();
    assert(agentSkillCard0.classes.has("checked"));
    assert.equal(get("ma-agent-skills").children[0].selected, true);

    // Runtime checkboxes
    app.multiAgentRuntimes = [
      { id: "rt-node1", name: "存储宿主节点1", approved: true },
      { id: "rt-node2", name: "计算测试节点2", approved: false }
    ];
    app.renderMultiAgentRuntimeChoices(["rt-node1"]);
    const runtimesContainer = get("ma-agent-runtimes-checkboxes");
    assert.equal(runtimesContainer.children.length, 2);
    assert(runtimesContainer.children[0].classes.has("checked"));
    assert(!runtimesContainer.children[1].classes.has("checked"));
    assert(runtimesContainer.children[0].textContent.includes("已批准"));
    assert(runtimesContainer.children[1].textContent.includes("未批准"));

    app.closeMultiAgentExpertEditor();
    assert(!app.activeModals.has("modal-agent-editor"), "closing agent editor must deactivate modal");
  }
  {
    const b = browser(); const panel = b.document.createElement("div");
    const op = { key: "operation-key", issue_id: "stage", tool: "post_squad_message", state: "uncertain", request: '<img src=x onerror="bad()">', resolutions: [] };
    const calls = [];
    b.app.multiAgentRequest = async (path, method, body) => { calls.push({ path, method, body }); if (method === "POST") { op.state = "not_executed"; return { ok: true }; } return { operations: [op] }; };
    b.window.prompt = () => "checked external state"; b.window.confirm = () => true;
    b.app.renderContextOperationVerification(panel, { id: "job", runs: [] }, { id: "stage" });
    await panel.children[0].onclick();
    assert(panel.textContent.includes("执行结果不确定"));
    assert(panel.textContent.includes("<img"), "request must be literal text");
    const walk = node => [node, ...(node.children || []).flatMap(child => typeof child === "string" ? [] : walk(child))];
    const resolve = walk(panel).find(node => node.textContent === "记录未执行，允许重试");
    assert(resolve && !resolve.disabled);
    await resolve.onclick();
    const saved = calls.find(call => call.method === "POST");
    assert.equal(saved.body.outcome, "not_executed"); assert.equal(saved.body.reason, "checked external state");
    const readonly = browser(); readonly.app.currentUser.role = "user";
    readonly.app.multiAgentRequest = async () => ({ operations: [{ ...op, state: "uncertain" }] });
    const ro = readonly.document.createElement("div"); readonly.app.renderContextOperationVerification(ro, { id: "job", runs: [] }, { id: "stage" });
    await ro.children[0].onclick();
    assert(!walk(ro).some(node => node.textContent === "记录未执行，允许重试"), "non-admin must not resolve operations");
  }
  {
    const b = browser(); const panel = b.document.createElement("div");
    b.app.renderContextOperationVerification(panel, { id: "job", report_hierarchy: { generation: 2, groups: [{ id: "group" }] }, inference_budget: { calls: 3, input_tokens: 10, output_tokens: 20, unknown_cost: true, estimated: true, opaque: true } }, { id: "stage" });
    assert(panel.textContent.includes("分层报告索引：版本 2"));
    assert(panel.textContent.includes("成本不完整"));
    assert(panel.textContent.includes("不可观测"));
  }
  {
    const b = browser();
    const { app, get } = b;
    app.multiAgentConfig = {
      agents: [],
      bindings: [],
      tool_budget_scanning_max: 45,
      tool_budget_metadata_max: 80,
      tool_budget_collaboration_max: 20,
      max_evidence_per_job: 2000,
    };
    app.renderMultiAgentConfig();
    assert.equal(get("ma-tool-scanning-max").value, "45");
    assert.equal(get("ma-tool-metadata-max").value, "80");
    assert.equal(get("ma-tool-collab-max").value, "20");
    assert.equal(get("ma-max-evidence").value, "2000");

    // Modify values and capture
    get("ma-tool-scanning-max").value = "60";
    get("ma-tool-metadata-max").value = "90";
    get("ma-tool-collab-max").value = "25";
    get("ma-max-evidence").value = "3000";
    app.captureMultiAgentPolicy();
    assert.equal(app.multiAgentConfig.tool_budget_scanning_max, 60);
    assert.equal(app.multiAgentConfig.tool_budget_metadata_max, 90);
    assert.equal(app.multiAgentConfig.tool_budget_collaboration_max, 25);
    assert.equal(app.multiAgentConfig.max_evidence_per_job, 3000);
  }

  // Issue start time & Plan A two-macro-mode mental model tests
  {
    const instance = browser();
    const app = instance.app;
    const get = instance.get;

    // 1. Verify index.html top switcher contains report and workbench, with console hidden for Plan A
    const indexHtml = fs.readFileSync(path.join(__dirname, "../../internal/web/static/index.html"), "utf8");
    assert(indexHtml.includes('id="btn-ma-view-report"'), "must include report view button");
    assert(indexHtml.includes('id="btn-ma-view-board"'), "must include collaborative workbench button");
    assert(indexHtml.includes('🧭 协同工作台'), "board button must be titled 🧭 协同工作台");
    assert(indexHtml.includes('id="btn-ma-view-console"'), "must include console button for backward compatibility");
    assert(indexHtml.includes('id="btn-ma-view-console"') && indexHtml.includes('display: none;'), "console button must be visually hidden in Plan A");

    // 2. Test Issue Card renders start time when issue has started
    const jobWithTimes = {
      id: "job-times-test",
      kind: "squad",
      squad: { id: "squad-storage", name: "存储排障专家小队" },
      status: "in_progress",
      config: { agents: [{ id: "storage-agent", name: "存储专家" }, { id: "squad-leader", name: "小队长" }] },
      issues: [
        { id: "stage-1", kind: "component", agent_id: "storage-agent", title: "分析存储节点坏道", status: "in_progress", started_at: "2026-11-05T10:15:30Z" },
        { id: "stage-2", kind: "squad_leader", agent_id: "squad-leader", title: "复核并汇总交付成果", status: "todo", dependencies: ["stage-1"] }
      ],
      runs: [
        { id: "run-s1", issue_id: "stage-1", status: "running", started_at: "2026-11-05T10:15:30Z" }
      ]
    };
    app.multiAgentJob = jobWithTimes;
    app.renderMultiAgentJob();

    const issuesContainer = get("ma-issues");
    assert(issuesContainer.children.length >= 2, "Issues container must render issue cards");
    const card1 = issuesContainer.children[0];
    const card2 = issuesContainer.children[1];
    assert(card1.textContent.includes("始于"), "Active stage card must display start time prefix '始于'");
    assert(card2.textContent.includes("待开始"), "Todo stage card must display '待开始'");
  }
  console.log("Multi-agent admin: experts, skills, reviewed draft application, sharing preservation, mental model layout, DAG stage title, squad UI refactor, and modal/checkbox tests passed");
}
run().catch(error => { console.error(error); process.exitCode = 1; });
