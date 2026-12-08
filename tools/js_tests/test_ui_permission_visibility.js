require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function createBrowserEnv() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.hidden = false;
      this.disabled = false;
      this._value = '';
      this.selected = false;
      this.attributes = {};
      this._textContent = '';
      this._innerHTML = '';
      this.classes = new Set();
      this.classList = {
        toggle: (name, enabled) => {
          if (enabled) this.classes.add(name); else this.classes.delete(name);
        },
        contains: name => this.classes.has(name),
        add: name => this.classes.add(name),
        remove: name => this.classes.delete(name)
      };
    }

    get innerHTML() {
      return this._innerHTML;
    }
    set innerHTML(val) {
      this._innerHTML = String(val || '');
      this.children = [];
    }

    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === 'string' ? c : (c.textContent || ''))).join(' ');
      }
      return this._textContent || this._innerHTML.replace(/<[^>]+>/g, ' ') || '';
    }
    set textContent(v) {
      this._textContent = String(v ?? '');
    }

    get value() {
      if (this.tag === 'select' && this.children.length) {
        return this.children.find(option => option.selected)?.value || this.children[0]?.value || '';
      }
      return this._value;
    }
    set value(v) {
      this._value = String(v ?? '');
      if (this.tag === 'select') {
        this.children.forEach(option => { option.selected = option.value === String(v); });
      }
    }

    get selectedOptions() { return this.children.filter(o => o.selected); }
    get options() { return this.children; }
    append(...nodes) { this.children.push(...nodes); }
    appendChild(node) { this.children.push(node); }
    replaceChildren(...nodes) { this.children = [...nodes]; this._textContent = ''; }
    setAttribute(name, value) { this.attributes[name] = value; }
    removeAttribute(name) { delete this.attributes[name]; }
    scrollIntoView() {}
    focus() {}

    matches(selector) {
      if (selector === 'form') return this.tag === 'form';
      if (selector === 'button') return this.tag === 'button';
      if (selector.includes('data-config-permission')) return Boolean(this.dataset.configPermission);
      return false;
    }

    querySelectorAll(selector) {
      const results = [];
      const traverse = node => {
        for (const child of node.children || []) {
          if (child && typeof child === 'object') {
            if (selector.includes('button') && child.tag === 'button') results.push(child);
            else if (selector.includes('input') && child.tag === 'input') results.push(child);
            else if (selector.includes('data-config-permission') && child.dataset?.configPermission) results.push(child);
            traverse(child);
          }
        }
      };
      traverse(this);
      return results;
    }

    querySelector(selector) {
      return this.querySelectorAll(selector)[0] || null;
    }
  }

  const elements = new Map();
  for (const match of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const el = new Element(match[1]);
    el.id = match[2];
    const permMatch = match[0].match(/data-config-permission="([^"]+)"/);
    if (permMatch) el.dataset.configPermission = permMatch[1];
    (match[0].match(/class="([^"]+)"/)?.[1] || '').split(/\s+/).forEach(name => el.classes.add(name));
    elements.set(match[2], el);
  }

  const allConfigNodes = [];
  for (const match of html.matchAll(/<(\w+)[^>]*\bdata-config-permission="([^"]+)"[^>]*>/g)) {
    const el = new Element(match[1]);
    el.dataset.configPermission = match[2];
    const idMatch = match[0].match(/id="([^"]+)"/);
    if (idMatch) {
      el.id = idMatch[1];
      if (elements.has(idMatch[1])) {
        allConfigNodes.push(elements.get(idMatch[1]));
        continue;
      }
    }
    allConfigNodes.push(el);
  }

  const get = id => elements.get(id) || null;
  const context = {
    window: { app: {}, location: { origin: 'https://manager.test' } },
    localStorage: { getItem: () => null },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
      querySelector: sel => {
        if (sel === '#table-tools tbody') return new Element('tbody');
        if (sel === '#table-extract-scripts tbody') return new Element('tbody');
        if (sel === '#table-preprocess-rules tbody') return new Element('tbody');
        return new Element('div');
      },
      querySelectorAll: sel => {
        if (sel.includes('data-config-permission')) return allConfigNodes;
        return [];
      },
      body: new Element('body')
    },
    console,
    setTimeout: cb => cb,
    clearTimeout: () => {},
    MutationObserver: class { constructor() {} observe() {} }
  };

  vm.createContext(context);
  for (const mod of ['core', 'permissions', 'rules', 'charts', 'ai', 'multi_agent', 'squads']) {
    const code = fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), 'utf8');
    vm.runInContext(code, context);
  }

  const app = context.window.app;
  app.api = async () => ({ ok: true, json: async () => ({}) });
  app.showNotification = () => {};
  return { app, get, allConfigNodes };
}

async function run() {
  // Test 1: Ordinary user without admin or special configuration grants
  {
    const { app, get, allConfigNodes } = createBrowserEnv();
    app.currentUser = { role: 'user', username: 'analyst', permissions: ['rule:view'] };

    // Apply permissions
    app.initConfigurationPermissions();
    app.updateUserUI();

    // Verify retention settings button is hidden for ordinary user
    const btnRetention = get('btn-retention-settings');
    assert.ok(btnRetention, 'btn-retention-settings must exist in index.html');
    assert.equal(btnRetention.hidden, true, 'btn-retention-settings must be hidden for ordinary user');
    assert.equal(btnRetention.style.display, 'none', 'btn-retention-settings display must be none for ordinary user');

    // Verify admin config buttons are hidden
    const adminNodes = allConfigNodes.filter(n => n.dataset.configPermission === 'admin');
    assert.ok(adminNodes.length > 0, 'admin config nodes must exist');
    for (const node of adminNodes) {
      assert.equal(node.hidden, true, `admin node ${node.id || node.tag} must be hidden for non-admin`);
      assert.equal(node.disabled, true, `admin node ${node.id || node.tag} must be disabled`);
    }

    // Verify AI config modal scope toggle for ordinary user
    app.openAIConfigModal();
    const scopeToggle = get('ai-cfg-admin-scope-toggle');
    assert.ok(scopeToggle, 'ai-cfg-admin-scope-toggle must exist');
    assert.equal(scopeToggle.style.display, 'none', 'system scope toggle must be hidden for ordinary user without ai:manage');
    assert.equal(app._currentAIScope, 'user', 'ordinary user must be strictly locked to user scope');

    // Verify solo and squad task creation controls remain visible and enabled for ordinary user
    for (const id of ['btn-open-create-solo-task', 'btn-open-create-squad-task', 'ma-solo-task-submit', 'ma-squad-task-submit']) {
      const btn = get(id);
      assert.ok(btn, `${id} must exist in index.html`);
      assert.equal(btn.hidden, false, `${id} must be visible for ordinary user`);
      assert.equal(btn.disabled, false, `${id} must be enabled for ordinary user`);
    }

    // Verify squad card rendering hides edit and remove buttons for non-manager
    app.multiAgentConfig = {
      agents: [{ id: 'sre', name: 'SRE专家' }],
      squads: [{ id: 'sq1', name: '排障组', workflow_type: 'diagnostic', leader_agent_id: 'sre', member_ids: ['sre'] }]
    };
    app.renderAgentSquads();
    const squadList = get('ma-squad-list');
    assert.ok(squadList.children.length > 0);
    const cardText = squadList.children[0].textContent;
    assert.ok(cardText.includes('🚀 派发任务'), 'regular user can dispatch task');
    assert.ok(!cardText.includes('🗑️ 移除'), 'regular user must not see squad remove button');
    assert.ok(!cardText.includes('✏️ 编辑'), 'regular user must not see squad edit button');
  }

  // Test 2: Admin user has full visibility and active controls
  {
    const { app, get, allConfigNodes } = createBrowserEnv();
    app.currentUser = { role: 'admin', username: 'admin', permissions: ['*'] };

    app.initConfigurationPermissions();
    app.updateUserUI();

    // Verify retention settings button is visible for admin
    const btnRetention = get('btn-retention-settings');
    assert.equal(btnRetention.hidden, false, 'btn-retention-settings must be visible for admin');
    assert.equal(btnRetention.style.display, 'inline-block', 'btn-retention-settings display must be inline-block for admin');

    // Verify admin config buttons are visible
    const adminNodes = allConfigNodes.filter(n => n.dataset.configPermission === 'admin');
    for (const node of adminNodes) {
      assert.equal(node.hidden, false, `admin node ${node.id || node.tag} must be visible for admin`);
    }

    // Verify AI config modal scope toggle for admin
    app.openAIConfigModal();
    const scopeToggle = get('ai-cfg-admin-scope-toggle');
    assert.equal(scopeToggle.style.display, 'flex', 'system scope toggle must be visible for admin');

    // Verify squad card rendering shows edit and remove buttons for admin
    app.multiAgentConfig = {
      agents: [{ id: 'sre', name: 'SRE专家' }],
      squads: [{ id: 'sq1', name: '排障组', workflow_type: 'diagnostic', leader_agent_id: 'sre', member_ids: ['sre'] }]
    };
    app.renderAgentSquads();
    const squadList = get('ma-squad-list');
    const cardText = squadList.children[0].textContent;
    assert.ok(cardText.includes('🚀 派发任务'));
    assert.ok(cardText.includes('✏️ 编辑'), 'admin must see squad edit button');
    assert.ok(cardText.includes('🗑️ 移除'), 'admin must see squad remove button');
  }

  console.log('UI permission visibility tests passed 100%');
}

run().catch(err => {
  console.error(err);
  process.exitCode = 1;
});
