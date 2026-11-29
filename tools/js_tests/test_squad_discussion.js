require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const roots = new Map();
  const document = {activeElement: null};
  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.className = '';
      this.hidden = false;
      this.disabled = false;
      this.parent = null;
      this._classes = new Set();
      this.classList = {
        toggle: (c, force) => {
          const next = force === undefined ? !this._classes.has(c) : Boolean(force);
          if (next) this._classes.add(c); else this._classes.delete(c);
          return next;
        },
        remove: (...cls) => cls.forEach(c => this._classes.delete(c)),
        add: (...cls) => cls.forEach(c => this._classes.add(c)),
        contains: c => this._classes.has(c)
      };
    }
    setAttribute() {}
    append(...nodes) { nodes.forEach(node => { node.parent = this; this.children.push(node); }); }
    replaceChildren(...nodes) { this.children.forEach(node => {node.parent = null;}); this.children = []; nodes.forEach(node => { node.parent = this; this.children.push(node); }); }
    focus() { document.activeElement = this; }
    setSelectionRange(start, end) { this.selectionStart = start; this.selectionEnd = end; }
    scrollIntoView() { this.scrolled = true; }
    querySelectorAll() { return []; }
    addEventListener() {}
  }
  const find = (node, id) => node.id === id ? node : node.children.map(child => find(child, id)).find(Boolean);
  document.getElementById = id => [...roots.values()].map(root => find(root, id)).find(Boolean) || null;
  document.createElement = tag => new Element(tag);
  document.querySelectorAll = () => [];
  document.querySelector = () => null;
  document.addEventListener = () => {};
  [
    'ma-detail', 'ma-selected-issue-title', 'ma-selected-issue-badges',
    'ma-tab-count-thread', 'ma-tab-count-evidence', 'ma-tab-count-audit', 'ma-tab-count-terminal',
    'ma-guidance-input', 'ma-guidance-card', 'ma-issues', 'ma-view', 'ma-cancel', 'btn-ma-delete-job',
    'ma-squad-unified-composer', 'ma-squad-composer-input', 'ma-squad-composer-submit', 'ma-squad-composer-hint',
    'btn-composer-mode-discuss', 'btn-composer-mode-directive', 'btn-composer-mode-inject',
    'wb-ma-squad-command-cockpit', 'wb-ma-squad-cockpit-body'
  ].forEach(id => {
    const node = new Element(); node.id = id; roots.set(id, node);
  });
  get('wb-ma-squad-cockpit-body').hidden = true;
  function get(id) { return document.getElementById(id); }
  const context = vm.createContext({window:{app:{}}, document, console, setTimeout, clearTimeout, requestAnimationFrame: callback => callback()});
  for (const name of ['multi_agent', 'squads']) vm.runInContext(fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'), context);
  const app = context.window.app;
  app.escape = value => String(value);
  app.getAgentAvatar = () => '🤖';
  for (const name of ['setMultiAgentWorkbenchMode', 'updateMultiAgentCurrentJobBar', 'setMultiAgentMessage', 'renderMultiAgentSquadRibbon', 'renderMultiAgentMetricsRibbon', 'renderMultiAgentDAGRibbon', 'renderMultiAgentLogData']) app[name] = () => {};
  app.updateMultiAgentDAGRibbonActive = () => {};
  app.updateMultiAgentLiveProgress = () => {};
  app.showNotification = () => {};
  app.multiAgentJob = {id:'squad-job', kind:'squad', config:{agents:[]}, messages:[], evidence:[],
    issues:[{id:'stage-a', title:'阶段 A', kind:'task', status:'in_progress'}, {id:'stage-b', title:'阶段 B', kind:'task', status:'in_progress'}],
    runs:[{id:'run-a', issue_id:'stage-a', status:'running', started_at:new Date().toISOString()}]};
  app.multiAgentDetailID = 'stage-a';
  return {app, document, get:id => document.getElementById(id)};
}

async function run() {
  const {app, document, get} = fixture();
  app.switchMultiAgentInspectorTab('thread');
  assert.equal(get('ma-squad-discussion-input'), null, 'duplicate discussion textarea inside #ma-detail must be removed');
  assert.equal(get('ma-squad-composer-input').dataset.draftKey, 'squad-job:stage-a', 'explicit discussion tab must bind unified composer to stage-a');
  app.renderMultiAgentDetail(true);
  assert.equal(app.multiAgentInspectorTab, 'thread', 'polling must retain the user-selected discussion tab');
  const a = get('ma-squad-composer-input');
  a.value = '阶段 A 草稿'; app.onSquadComposerInput(); a.focus(); a.setSelectionRange(3, 5);
  app.renderMultiAgentDetail(true);
  assert.equal(get('ma-squad-composer-input').value, '阶段 A 草稿');
  assert.equal(document.activeElement, get('ma-squad-composer-input'));
  assert.equal(document.activeElement.selectionStart, 3);

  app.renderMultiAgentJob();
  assert.equal(get('ma-cancel').style.display, 'none', 'viewers cannot stop tasks in the shared workbench');
  assert.equal(get('btn-ma-delete-job').hidden, true, 'viewers cannot delete tasks in the shared workbench');
  app.multiAgentJob.owner = 'creator';
  for (const currentUser of [{username:'creator', role:'user'}, {username:'admin', role:'admin'}]) {
    app.currentUser = currentUser;
    app.renderMultiAgentJob();
    assert.equal(get('ma-cancel').disabled, false, 'creator and administrator can stop active tasks');
    assert.equal(get('btn-ma-delete-job').hidden, false);
    assert.equal(get('btn-ma-delete-job').disabled, false);
  }
  const descendants = node => [node, ...node.children.flatMap(descendants)];
  const stageButtons = descendants(get('ma-issues')).filter(node => node.textContent === '💬 补充讨论');
  assert.equal(stageButtons.length, 2);
  let stopped = false;
  stageButtons[1].onclick({stopPropagation() { stopped = true; }});
  assert.ok(stopped, 'discussion button must not trigger the parent card handler');
  assert.equal(app.multiAgentDetailID, 'stage-b');
  assert.equal(get('ma-squad-composer-input').value, '[针对任务 #stage-b · 阶段 B] 补充讨论: ');
  assert.equal(document.activeElement, get('ma-squad-composer-input'));
  assert.equal(get('ma-squad-composer-input').scrolled, true);
  app.openSquadDiscussion('stage-b', '[针对任务 #stage-b · 阶段 B] 补充讨论: ');
  assert.equal(get('ma-squad-composer-input').value, '[针对任务 #stage-b · 阶段 B] 补充讨论: ', 'repeat clicks must not duplicate context');
  app.openSquadDiscussion('stage-a');
  assert.equal(get('ma-squad-composer-input').value, '阶段 A 草稿', 'switching stages must preserve separate drafts');
  app.injectContextualGuidance('[阶段 A] ');
  assert.equal(get('ma-squad-composer-input').value, '[阶段 A] 阶段 A 草稿');
  assert.equal(get('ma-guidance-input').value, '', 'squad buttons must not write into the legacy guidance input');

  const calls = [];
  app.multiAgentRequest = async (...args) => { calls.push(args); };
  app.selectMultiAgentJob = async () => { app.renderMultiAgentDetail(true); };
  await app.submitUnifiedSquadComposer();
  assert.equal(calls.length, 1);
  assert.equal(calls[0][0], 'jobs/squad-job/human-guidance');
  assert.equal(calls[0][2].issue_id, 'stage-a');
  assert.equal(calls[0][2].content, '[阶段 A] 阶段 A 草稿');
  assert.equal(get('ma-squad-composer-input').value, '', 'sent text must not reappear after refresh');

  const failed = get('ma-squad-composer-input'); failed.value = '发送失败后保留'; app.onSquadComposerInput();
  app.multiAgentRequest = async () => { throw new Error('offline'); };
  await app.submitUnifiedSquadComposer();
  assert.equal(get('ma-squad-composer-input').value, '发送失败后保留');
  console.log('squad discussion interaction contracts passed');
}
run().catch(error => {console.error(error); process.exitCode = 1;});
