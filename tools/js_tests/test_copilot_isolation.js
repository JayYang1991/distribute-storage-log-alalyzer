require('../../internal/web/static/js/console_timestamp.js');
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}
const tick = () => new Promise(resolve => setImmediate(resolve));
const response = data => ({ ok: true, json: async () => data });
function setup() {
  const nodes = new Map();
  const document = { addEventListener() {}, getElementById(id) {
    if (!nodes.has(id)) nodes.set(id, { innerHTML: "", innerText: "", value: "", style: {}, dataset: {}, children: [],
      classList: { add() {}, remove() {} }, focus() {}, addEventListener() {} });
    return nodes.get(id);
  }};
  const streams = [];
  class EventSource {
    constructor() { this.handlers = {}; streams.push(this); }
    addEventListener(name, callback) { this.handlers[name] = callback; }
    close() { this.closed = true; }
    emit(name, data) { this.handlers[name]?.({ data: JSON.stringify(data) }); }
  }
  const app = {};
  const ctx = { window: { app }, document, console, Set, Map, EventSource, AbortController,
    localStorage: { getItem: () => "test-token" } };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/ai.js"), "utf8"), ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "../../internal/web/static/js/modules/diagnosis.js"), "utf8"), ctx);
  app.loadEffectiveAIConfig = async () => ({ configured: true });
  app.renderCopilotStarterChips = () => {};
  app.initCopilotResizer = () => {};
  app.escape = String;
  app.formatMarkdown = String;
  app.toastError = message => { throw new Error(message); };
  app.appendCopilotUserMessage = text => { document.getElementById("copilot-stream-messages").innerHTML += text; };
  app.appendCopilotAssistantMessage = text => { document.getElementById("copilot-stream-messages").innerHTML += text; };
  app.createCopilotAssistantBubble = () => ({ querySelector: () => ({ innerHTML: "" }) });
  app.scrollCopilotToBottom = () => {};
  return { app, document, streams, messages: () => document.getElementById("copilot-stream-messages").innerHTML };
}

(async () => {
  // Each entry point uses a separate API and its own DOM, even for one archive.
  {
    const {app, document, messages} = setup();
    const urls = [];
    app.api = async url => {
      urls.push(url);
      const scope = url.startsWith("/api/copilot/history") ? "archive" : "diagnosis";
      return response({history:[{role:"user",content:scope+"-"+new URL("http://test"+url).searchParams.get("archive_id")} ]});
    };
    await app.openArchiveCopilot("A");
    app.currentDiagnosisArchiveID="A"; app.bindDiagnosisCopilot("A");
    await app.loadCopilotHistory("A");
    assert.strictEqual(messages(),"archive-A");
    assert.ok(document.getElementById("diagnosis-copilot-messages-list").innerHTML.includes("diagnosis-A"));
    assert.ok(urls[0].startsWith("/api/copilot/history?"));
    assert.ok(urls[1].startsWith("/api/reports/ai-copilot/history?"));
  }
  // A late diagnosis history cannot replace B or the reopened A session.
  {
    const {app, document} = setup(); const pending=[];
    app.api=() => { const d=deferred(); pending.push(d); return d.promise; };
    app.currentDiagnosisArchiveID="A"; app.bindDiagnosisCopilot("A");
    const first=app.loadCopilotHistory("A");
    app.currentDiagnosisArchiveID="B"; app.bindDiagnosisCopilot("B");
    const second=app.loadCopilotHistory("B");
    pending[1].resolve(response({history:[{role:"user",content:"diagnosis-B"}]})); await second;
    pending[0].resolve(response({history:[{role:"user",content:"diagnosis-A-stale"}]})); await first;
    assert.ok(document.getElementById("diagnosis-copilot-messages-list").innerHTML.includes("diagnosis-B"));
    assert.ok(!document.getElementById("diagnosis-copilot-messages-list").innerHTML.includes("diagnosis-A-stale"));
  }
  // A stale report must not change the current archive or trigger its Copilot.
  {
    const {app}=setup(); const pending=[]; const rendered=[];
    app.api=() => { const d=deferred(); pending.push(d); return d.promise; };
    app.renderDiagnosisReport=rep => { rendered.push(rep.archive_id); app.currentDiagnosisArchiveID=rep.archive_id; };
    app.currentDiagnosisArchiveID="A"; const first=app.loadRulesDiagnosisReport("A");
    app.currentDiagnosisArchiveID="B"; const second=app.loadRulesDiagnosisReport("B");
    pending[1].resolve(response({archive_id:"B"})); await second;
    pending[0].resolve(response({archive_id:"A"})); await first;
    assert.deepStrictEqual(rendered,["B"]);
    assert.strictEqual(app.currentDiagnosisArchiveID,"B");
  }
  // Slow history from A must not overwrite B, including A -> B -> A.
  {
    const {app, messages, document} = setup();
    const pending = [];
    app.api = async url => {
      const d = deferred(); pending.push({url, ...d}); return d.promise;
    };
    const first = app.openArchiveCopilot("A"); await tick();
    const second = app.openArchiveCopilot("B"); await tick();
    pending[1].resolve(response({history:[{role:"user", content:"B history"}]})); await second;
    assert.strictEqual(messages(), "B history");
    const third = app.openArchiveCopilot("A"); await tick();
    pending[2].resolve(response({history:[{role:"user", content:"A latest"}]})); await third;
    pending[0].resolve(response({history:[{role:"user", content:"A stale"}]})); await first;
    assert.strictEqual(messages(), "A latest");
    assert.ok(document.getElementById("copilot-archive-title").innerText.endsWith("A"));
  }
  // Configuration loads cannot restore the title or start history for a stale open.
  {
    const {app, messages, document} = setup();
    const slow = deferred(); let count = 0;
    app.loadEffectiveAIConfig = () => ++count === 1 ? slow.promise : Promise.resolve({configured:true});
    app.api = async () => response({history:[{role:"user",content:"B only"}]});
    const first = app.openArchiveCopilot("A");
    await app.openArchiveCopilot("B");
    slow.resolve({configured:true}); await first;
    assert.strictEqual(messages(), "B only");
    assert.ok(document.getElementById("copilot-archive-title").innerText.endsWith("B"));
  }
  // Switching clears immediately, without waiting for an old cancellation.
  {
    const {app, messages} = setup();
    const cancel = deferred(); const history = deferred();
    app.copilotWorkbenchState.archiveID = "A";
    app.copilotWorkbenchState.activeRunID = "run-A";
    app.appendCopilotUserMessage("A old question");
    app.api = url => url.includes("cancel") ? cancel.promise : history.promise;
    const open = app.openArchiveCopilot("B");
    assert.strictEqual(messages(), "");
    assert.strictEqual(app.copilotWorkbenchState.archiveID, "B");
    await tick(); history.resolve(response({history:[{role:"user",content:"B history"}]})); await open;
    cancel.resolve(response({})); await tick();
    assert.strictEqual(messages(), "B history", "old cancellation leaked into B");
  }
  // Already queued SSE events and errors must not execute actions or finish B.
  {
    const {app, streams, messages} = setup(); let actions = 0;
    app.api = async url => response(url === "/api/copilot/runs" ? {run_id:"run-A"} : {history:[]});
    await app.openArchiveCopilot("A");
    await app.submitCurrentCopilotRun("A question");
    const old = streams[0];
    await app.openArchiveCopilot("B");
    app.copilotWorkbenchState.activeRunID = "run-B";
    app.renderCopilotActionCard = () => actions++;
    old.emit("action.proposed", {type:"open_file_viewer",params:{archive_id:"A"}});
    old.emit("run.completed", {}); old.onerror();
    assert.strictEqual(actions, 0);
    assert.strictEqual(app.copilotWorkbenchState.activeRunID,"run-B");
    assert.strictEqual(messages(), "");
  }
  // An old pending POST must be cancelled without touching a newer run.
  {
    const {app, streams} = setup(); const post = deferred(); let posts = 0;
    app.api = async url => {
      if (url === "/api/copilot/runs") return ++posts === 1 ? post.promise : response({run_id:"run-B"});
      return response({history:[]});
    };
    await app.openArchiveCopilot("A");
    const first = app.submitCurrentCopilotRun("A question");
    await app.openArchiveCopilot("B");
    await app.submitCurrentCopilotRun("B question");
    const current = streams[0];
    post.resolve(response({run_id:"late-A"})); await first;
    assert.strictEqual(app.copilotWorkbenchState.activeRunID,"run-B");
    assert.strictEqual(app.copilotWorkbenchState.eventSource,current);
    assert.ok(!current.closed);
  }
  console.log("PASS Copilot archive isolation: history, configuration, cancellation, SSE and pending POST races");
})().catch(error => { console.error(error); process.exitCode = 1; });
