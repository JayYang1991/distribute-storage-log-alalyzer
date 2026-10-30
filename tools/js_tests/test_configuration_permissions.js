require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  class Element {
    constructor(tag = 'button', permission = '') { this.tag = tag; this.dataset = {configPermission: permission}; this.disabled = false; this.style = {}; this.children = []; this.attributes = {}; this.classList = {toggle() {}}; }
    matches(selector) { return selector === 'form' ? this.tag === 'form' : Boolean(this.dataset.configPermission); }
    querySelectorAll() { return this.children; }
    setAttribute(key, value) { this.attributes[key] = value; }
  }
  const write = new Element('button', 'category:manage');
  const pending = new Element('button', 'runtime:manage'); pending.disabled = true;
  const upgrade = new Element('button', 'admin');
  const form = new Element('form', 'diff:manage'); form.children = [new Element('input'), new Element('button')];
  const nodes = [write, pending, upgrade, form];
  const ids = new Map(['page-title', 'page-desc'].map(id => [id, new Element('div')]));
  let observed, fetches = [];
  const document = {body: {}, getElementById: id => ids.get(id), querySelectorAll: selector => selector === '[data-config-permission]' ? nodes : []};
  const context = vm.createContext({window: {}, document, localStorage: {getItem: () => null}, console, setTimeout, clearTimeout, FormData: class {}, MutationObserver: class {constructor(callback) {observed = callback;} observe() {}}, fetch: async (...args) => {fetches.push(args); return {ok: true, json: async () => [{key: 'category:manage', label: '管理服务分类', group: '配置变更', description: 'test'}, {key: 'rule:view', label: '查询规则', group: '规则管理', description: 'default view'}]};}});
  for (const module of ['core', 'permissions', 'cluster']) vm.runInContext(fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/' + module + '.js'), 'utf8'), context);
  const app = context.window.app;
  app.currentUser = {role: 'user', username: 'reader', permissions: []};
  for (const permission of ['rule:view', 'noise:view']) assert.ok(app.hasPermission(permission));
  assert.equal(app.hasPermission('category:manage'), false);
  assert.equal(app.hasPermission('audit:view'), false, 'audit must not be granted by default');
  app.initConfigurationPermissions();
  assert.equal(write.disabled, true); assert.equal(upgrade.disabled, true);
  assert.equal(write.hidden, true, 'unauthorized action buttons must be hidden');
  assert.equal(upgrade.hidden, true, 'unauthorized upgrade button must be hidden');
  assert.ok(form.children.every(node => node.disabled));
  assert.equal(form.attributes['aria-disabled'], 'false', 'read-only forms must not semantically disable Cancel or Close descendants');
  const dynamic = new Element('button', 'category:manage'); dynamic.nodeType = 1;
  observed([{addedNodes: [dynamic]}]); assert.equal(dynamic.disabled, true, 'newly rendered controls must remain read-only');
  assert.equal(dynamic.hidden, true, 'newly rendered unauthorized action button must be hidden');
  await assert.rejects(app.api('/api/categories', 'POST', {name: 'blocked'}), /变更权限/);
  assert.equal(fetches.length, 0);
  for (const [url, body, permission] of [
    ['/api/categories', {}, 'category:manage'], ['/api/diff/config-profiles/test', {}, ''],
    ['/api/diagnosis/config', {}, 'diagnosis:manage'], ['/api/diagnosis/runtimes/upgrade', {}, 'admin'],
    ['/api/diagnosis/client-packages/config-template', {}, 'runtime:manage'], ['/api/ai/config?scope=system', {}, 'ai:manage'],
    ['/api/ai/config/switch', {scope: 'system'}, 'ai:manage'], ['/api/ai/config', {}, ''],
    ['/api/archives/upload', {}, ''], ['/api/diagnosis/jobs/task/cancel', {}, '']
  ]) assert.equal(app.configurationWritePermission(url, 'POST', body), permission, url);
  app.currentUser.permissions = ['category:manage', 'runtime:manage']; app.applyConfigurationPermissions();
  assert.equal(write.disabled, false); assert.equal(pending.disabled, true, 'authorization must preserve a business-disabled control');
  assert.equal(write.hidden, false, 'authorized action button must be visible');
  assert.equal(upgrade.disabled, true);
  assert.equal(upgrade.hidden, true, 'upgrade stays hidden for ordinary users');
  await app.api('/api/categories', 'POST', {name: 'allowed'}); assert.equal(fetches.length, 1);
  app.currentUser.permissions = ['*']; app.applyConfigurationPermissions(); assert.equal(upgrade.disabled, true, 'configuration grants never authorize upgrades');
  for (const method of ['loadNodes', 'loadArchives', 'fetchAlarmSummary', 'loadRules', 'loadNoiseRules', 'loadPreprocessRules', 'loadChartScripts', 'loadExtractScripts', 'loadTools', 'loadAuditModules', 'switchAuditSubTab', 'switchRulesSubTab', 'switchAICenterSubTab', 'loadGlobalSquadTasks', 'fetchAlarms']) app[method] = () => {};
  app.currentUser.permissions = [];
  for (const tab of ['dashboard', 'rules', 'ai-center', 'squad-tasks']) { app.switchTab(tab); assert.equal(app.activeTab, tab); }
  for (const tab of ['nodes', 'users', 'alarms', 'audit']) { app.switchTab(tab); assert.equal(app.activeTab, 'archives'); }
  app.currentUser.permissions = ['*', 'audit:view'];
  for (const tab of ['alarms', 'audit']) { app.switchTab(tab); assert.equal(app.activeTab, 'archives', 'alarm/audit pages stay hidden for ordinary users with explicit grants'); }
  app.currentUser = {role: 'admin'};
  for (const tab of ['alarms', 'audit']) { app.switchTab(tab); assert.equal(app.activeTab, tab); }
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');
  for (const tab of ['alarms', 'audit']) assert.match(html, new RegExp('data-tab="' + tab + '"[^>]*data-role="admin"'));
  app.currentUser = {role: 'user', permissions: []};
  await app.loadPermissionDefinitions();
  assert.ok(app.permissionDefs.some(item => item.key === 'category:manage'), 'new grants must be available in the user editor');
  const wrapper = new Element('div'); ids.set('user-perms-wrapper', wrapper);
  app.escape = value => value;
  app.renderPermissionCheckboxes('user', []);
  assert.ok(wrapper.innerHTML.includes('category:manage'));
  assert.ok(wrapper.innerHTML.includes('data-default-view="true"'), 'default views must be shown as fixed grants for human users');
  app.currentUser = {role: 'token', permissions: []}; assert.equal(app.hasPermission('audit:view'), false, 'tokens do not inherit default human access');
  console.log('default configuration browsing and explicit write permissions passed');
}
run().catch(error => {console.error(error); process.exitCode = 1;});
