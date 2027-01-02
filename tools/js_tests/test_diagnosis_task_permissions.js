require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const nodes = new Map();
  const element = () => ({ children: [], style: {}, value: '', textContent: '', append(...items) { this.children.push(...items); }, replaceChildren(...items) { this.children = items; } });
  for (const id of ['ma-history-tbody', 'ma-cancel', 'btn-ma-delete-job', 'ma-job-select', 'ma-issues']) nodes.set(id, element());
  let confirmations = 0;
  const context = vm.createContext({window: {app: {}}, document: {getElementById: id => nodes.get(id), createElement: element}, console, confirm: () => { confirmations++; return true; }, clearTimeout, setTimeout});
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8'), context);
  const app = context.window.app;
  app.formatTaskDuration = () => ({ text: '-', rawText: '-', isRunning: false, ms: 0 });
  const creator = {username: 'creator', role: 'user'};
  const viewer = {username: 'viewer', role: 'user'};
  const admin = {username: 'admin', role: 'admin'};
  const jobs = ['squad', 'diagnosis'].flatMap(kind => ['creator', 'other'].map(owner => ({id: kind + '-' + owner, kind, owner, status: 'done', title: 'History', issues: [{status: 'in_progress'}], revision: 1})));
  app.multiAgentAllJobsList = jobs; app.multiAgentJobsList = jobs;
  for (const user of [creator, viewer, admin]) {
    app.currentUser = user;
    app.renderMultiAgentHistoryTable();
    nodes.get('ma-history-tbody').children.forEach((row, index) => {
      const allowed = user === admin || jobs[index].owner === user.username;
      assert.equal(row.children.at(-1).children[0].children.length, allowed ? 2 : 1, 'history deletion must follow ownership for both task kinds');
    });
    for (const job of jobs) {
      const allowed = user === admin || job.owner === user.username;
      app.updateMultiAgentJobControls(job);
      assert.equal(nodes.get('btn-ma-delete-job').hidden, !allowed);
      assert.equal(nodes.get('ma-cancel').disabled, !allowed);
    }
  }
  app.currentUser = creator;
  app.updateMultiAgentJobControls({...jobs[0], issues: [{status: 'done'}]});
  assert.equal(nodes.get('ma-cancel').disabled, true, 'finished tasks cannot be stopped');
  assert.equal(nodes.get('btn-ma-delete-job').disabled, false, 'creator can delete history');
  app.updateMultiAgentJobControls(null);
  assert.equal(nodes.get('btn-ma-delete-job').disabled, true, 'unknown task permissions fail closed');

  let calls = [];
  app.multiAgentRequest = async (...args) => {calls.push(args); return jobs[0];};
  app.showNotification = () => {}; app.showToast = () => {}; app.setMultiAgentMessage = () => {};
  app.loadArchiveMultiAgentHistory = async () => {};
  app.renderMultiAgentJob = () => app.updateMultiAgentJobControls(app.multiAgentJob);
  app.currentUser = viewer; app.multiAgentJob = jobs[0];
  await app.deleteCurrentMultiAgentJob(); await app.deleteMultiAgentJobByID(jobs[2].id); await app.cancelMultiAgentJob();
  assert.equal(calls.length, 0, 'directly invoking unauthorized actions must not send requests');
  assert.equal(confirmations, 0);
  app.currentUser = creator;
  await app.deleteMultiAgentJobByID(jobs[2].id);
  assert.equal(calls[0][0], 'jobs/' + jobs[2].id); assert.equal(calls[0][1], 'DELETE');

  // The same selected job can use the incremental render path after polling.
  nodes.get('ma-issues').childElementCount = 1;
  app.multiAgentJob = jobs[0];
  app.updateMultiAgentLiveProgress = () => {}; app.isMultiAgentCenterVisible = () => false;
  calls = []; await app.selectMultiAgentJob(jobs[0].id);
  assert.equal(nodes.get('btn-ma-delete-job').disabled, false, 'polling must restore authorized controls even without a full render');
  const select = app.selectMultiAgentJob;
  app.selectMultiAgentJob = async () => {};
  await app.cancelMultiAgentJob(); assert.equal(calls.at(-1)[0], 'jobs/' + jobs[0].id + '/cancel');
  app.selectMultiAgentJob = select;

  let release;
  app.multiAgentRequest = () => new Promise(resolve => {release = resolve;});
  const pending = app.selectMultiAgentJob(jobs[0].id);
  assert.equal(nodes.get('btn-ma-delete-job').disabled, true, 'loading another task must disable deletion immediately');
  app.currentUser = viewer;
  release(jobs[0]); await pending;
  assert.equal(nodes.get('btn-ma-delete-job').hidden, true, 'a stale request cannot restore another session permissions');

  // Regression test: polling active job must NOT flash ma-cancel display to 'none'
  app.currentUser = creator;
  app.updateMultiAgentJobControls(jobs[0]);
  assert.equal(nodes.get('ma-cancel').style.display, 'inline-block');
  let pollRelease;
  app.multiAgentRequest = () => new Promise(resolve => {pollRelease = resolve;});
  const pollPending = app.selectMultiAgentJob(jobs[0].id, true);
  assert.equal(nodes.get('ma-cancel').style.display, 'inline-block', 'polling active job must not hide stop button during in-flight request');
  pollRelease(jobs[0]);
  await pollPending;
  assert.equal(nodes.get('ma-cancel').style.display, 'inline-block', 'stop button remains visible after poll completes');

  console.log('archive diagnosis current/history task permissions passed');
}
run().catch(error => {console.error(error); process.exitCode = 1;});
