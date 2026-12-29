"use strict";

const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const root = path.resolve(__dirname, "..", "..");
const coreSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/core.js"), "utf8");
const maSrc = fs.readFileSync(path.join(root, "internal/web/static/js/modules/multi_agent.js"), "utf8");

function makeElement(tag, id = "") {
  const classes = new Set();
  const children = [];
  return {
    tagName: tag.toUpperCase(),
    id,
    textContent: "",
    innerText: "",
    innerHTML: "",
    title: "",
    hidden: false,
    style: {},
    options: children,
    _value: "",
    get value() {
      return this._value;
    },
    set value(v) {
      // Mimic real HTMLSelectElement behavior: setting a value without a matching <option> leaves value unchanged ("")
      if (this.tagName === "SELECT") {
        const match = this.options.some(o => o.value === v);
        this._value = match ? v : "";
      } else {
        this._value = v;
      }
    },
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c);
          else classes.add(c);
        } else if (force) classes.add(c);
        else classes.delete(c);
      },
    },
    append(child) {
      children.push(child);
    },
    replaceChildren(...items) {
      children.length = 0;
      children.push(...items);
    },
    get childElementCount() {
      return children.length;
    },
  };
}

// 1. Test core.js checkShareLinkOnStartup for standalone solo job share link (incognito mode).
async function testStandaloneShareStartup() {
  const modal = makeElement("div", "modal-diagnosis");
  const icon = makeElement("span", "icon-diag-maximize");
  const rulesBtn = makeElement("button", "diag-tab-btn-rules");
  const banner = makeElement("div", "share-view-banner");
  const nameEl = makeElement("span", "share-banner-archive-name");
  const fileEl = makeElement("span", "share-banner-file-info");
  const byId = {
    "modal-diagnosis": modal,
    "icon-diag-maximize": icon,
    "diag-tab-btn-rules": rulesBtn,
    "share-view-banner": banner,
    "share-banner-archive-name": nameEl,
    "share-banner-file-info": fileEl,
  };

  let viewDiagCalled = false;
  let openedJob = null;
  let openedModal = null;

  const sandbox = {
    window: {
      location: { search: "?job_id=solo-123&share=sh_guest_1", hash: "" },
      app: {},
    },
    document: {
      getElementById(id) { return byId[id] || null; },
      querySelectorAll() { return []; },
    },
    localStorage: { getItem() { return null; }, removeItem() {} },
    URLSearchParams,
    console,
    fetch: async () => ({
      ok: true,
      json: async () => ({ id: "sh_guest_1", job_id: "solo-123", archive_id: "" }),
    }),
  };
  vm.runInNewContext(coreSrc, sandbox);
  const app = sandbox.window.app;
  app.token = "";
  app.escape = s => String(s);
  app.openModal = id => { openedModal = id; };
  app.viewDiagnosis = async () => { viewDiagCalled = true; };
  app.openJobInWorkbench = async id => { openedJob = id; };

  await app.checkShareLinkOnStartup();

  assert.strictEqual(app.shareToken, "sh_guest_1", "shareToken must be set");
  assert.strictEqual(viewDiagCalled, false, "standalone job share link must not call viewDiagnosis('', false)");
  assert.strictEqual(app.squadWorkbench, true, "standalone job share link must set squadWorkbench=true");
  assert.strictEqual(rulesBtn.hidden, true, "rules tab button must be hidden for standalone job share link");
  assert.strictEqual(openedModal, "modal-diagnosis", "diagnosis modal must be opened");
  assert.strictEqual(modal.classList.contains("maximized"), true, "diagnosis modal must be maximized");
  assert.strictEqual(openedJob, "solo-123", "openJobInWorkbench must be called with target job id");
  console.log("✔ checkShareLinkOnStartup standalone solo share link OK");
}

// 2. Test multi_agent.js selectMultiAgentJob when #ma-job-select lacks matching option (guest mode) + stale epoch guard.
async function testSelectMultiAgentJobWithoutOptionAndEpochGuard() {
  const select = makeElement("select", "ma-job-select");
  const emptyOpt = makeElement("option");
  emptyOpt.value = "";
  emptyOpt.textContent = "暂无任务记录";
  select.append(emptyOpt);

  const byId = {
    "ma-job-select": select,
    "ma-issues": makeElement("div", "ma-issues"),
  };
  const sandbox = {
    window: { app: {}, addEventListener() {} },
    document: {
      getElementById(id) { return byId[id] || null; },
      createElement(tag) { return makeElement(tag); },
      querySelectorAll() { return []; },
      addEventListener() {},
    },
    localStorage: { getItem() { return null; } },
    console,
    setTimeout,
    clearTimeout,
  };
  vm.runInNewContext(maSrc, sandbox);
  const app = sandbox.window.app;

  let formToggled = null;
  let renderedJob = null;
  const mockJob = {
    id: "solo-123",
    kind: "solo",
    execution_mode: "direct",
    title: "OSD 延迟排查",
    status: "done",
    revision: 2,
    issues: [{ id: "i1", status: "done" }],
    runs: [],
    problems: [],
  };
  app.currentUser = null;
  app.shareToken = "sh_guest_1";
  app.squadWorkbench = true;
  app.currentDiagnosisArchiveID = "";
  app.currentArchiveId = "";
  app.updateMultiAgentJobControls = () => {};
  app.setMultiAgentMessage = () => {};
  app.toggleNewDiagnosisForm = val => { formToggled = val; };
  app.renderMultiAgentJob = () => { renderedJob = app.multiAgentJob; };
  app.isMultiAgentCenterVisible = () => false;
  app.multiAgentRequest = async p => {
    assert.strictEqual(p, "jobs/solo-123");
    return mockJob;
  };

  await app.selectMultiAgentJob("solo-123", false);

  assert.strictEqual(app.multiAgentJob?.id, "solo-123", "job must not be discarded when select lacked option");
  assert.strictEqual(renderedJob?.id, "solo-123", "renderMultiAgentJob must run with loaded job");
  assert.strictEqual(select.value, "solo-123", "missing option must be appended and selected");
  assert.strictEqual(formToggled, false, "new diagnosis form must be hidden for standalone/share view");

  // Verify stale epoch response is ignored.
  let resolveSlow;
  app.multiAgentRequest = async p => {
    if (p === "jobs/job-slow") {
      return new Promise(r => { resolveSlow = r; });
    }
    return {
      id: "job-fast",
      kind: "solo",
      title: "Fast",
      status: "done",
      revision: 1,
      issues: [{ id: "i2", status: "done" }],
      runs: [],
      problems: [],
    };
  };
  const slowPromise = app.selectMultiAgentJob("job-slow", false);
  await app.selectMultiAgentJob("job-fast", false);
  resolveSlow({
    id: "job-slow",
    kind: "solo",
    title: "Slow",
    status: "done",
    revision: 1,
    issues: [{ id: "i3", status: "done" }],
    runs: [],
    problems: [],
  });
  await slowPromise;
  assert.strictEqual(app.multiAgentJob?.id, "job-fast", "stale response must not overwrite newer selection");
  console.log("✔ selectMultiAgentJob missing-option + epoch guard OK");
}

(async () => {
  await testStandaloneShareStartup();
  await testSelectMultiAgentJobWithoutOptionAndEpochGuard();
})().catch(err => {
  console.error(err);
  process.exit(1);
});
