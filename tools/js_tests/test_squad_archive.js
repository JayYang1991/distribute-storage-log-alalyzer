require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  assert.ok(html.includes('id="ma-squad-task-archive"'));
  const nodes = new Map();
  const element = () => ({children: [], value: '', textContent: '', dataset: {}, append(...items) {this.children.push(...items);}, replaceChildren(...items) {this.children = items; this.value = items[0]?.value || '';}});
  for (const id of ['ma-squad-task-archive', 'ma-squad-task-message', 'ma-squad-task-squad', 'ma-squad-task-title', 'ma-squad-task-description', 'ma-squad-task-submit']) nodes.set(id, element());
  const context = vm.createContext({window:{app:{}}, document:{getElementById:id => nodes.get(id), createElement:element}, console, setTimeout, clearTimeout});
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/squads.js'), 'utf8'), context);
  const app = context.window.app;
  app.currentUser = {username:'admin'};
  app.api = async () => ({ok:true,json:async () => ({list:[{id:'arc-a',filename:'A.tar',status:'ready'},{id:'extracting',status:'extracting'},{id:'arc-b',status:'ready'}]})});
  const picker = nodes.get('ma-squad-task-archive');
  await app.populateSquadTaskArchives();
  assert.equal(picker.value, '', 'archive association must require an explicit choice');
  assert.deepEqual(picker.children.map(item => item.value), ['', 'arc-a', 'arc-b']);
  picker.value = 'arc-b'; await app.populateSquadTaskArchives(); assert.equal(picker.value, 'arc-b');
  picker.value = 'removed'; await app.populateSquadTaskArchives(); assert.equal(picker.value, 'removed', 'refresh must not silently remove archive association');
  app.api = async () => ({ok:false}); await app.populateSquadTaskArchives(); assert.equal(picker.value, 'removed');

  let request;
  app.multiAgentRequest = async (...args) => { request = args; return {id:'task-new'}; };
  app.loadSquadTasks = async () => {};
  app.openSquadWorkbench = async () => {};
  nodes.get('ma-squad-task-squad').value = 'squad';
  nodes.get('ma-squad-task-title').value = 'Inspect logs';
  nodes.get('ma-squad-task-description').value = 'Read authorized components';
  picker.value = 'arc-a';
  await app.createSquadTask();
  assert.equal(request[0], 'squad-tasks'); assert.equal(request[2].archive_id, 'arc-a');
  assert.equal(request[2].squad_id, 'squad');
  assert.equal(nodes.get('ma-squad-task-submit').disabled, false);

  let release;
  app.api = () => new Promise(resolve => {release = resolve;});
  const pending = app.populateSquadTaskArchives();
  app.currentUser = {username:'another-user'};
  release({ok:true,json:async () => [{id:'private',status:'ready'}]});
  await pending;
  assert.equal(picker.value, 'arc-a', 'late response must not replace another user selection');
  console.log('squad archive selection contracts passed');
}
run().catch(error => {console.error(error);process.exitCode=1;});
