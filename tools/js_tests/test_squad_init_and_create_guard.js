require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const nodes = new Map();
  const element = (tag = 'div') => {
    const el = {
      tag,
      children: [],
      value: '',
      textContent: '',
      style: {},
      hidden: false,
      disabled: false,
      dataset: {},
      selectedOptions: [],
      options: [],
      classList: {
        items: new Set(),
        add(c) { this.items.add(c); },
        remove(c) { this.items.delete(c); },
        contains(c) { return this.items.has(c); },
        has(c) { return this.items.has(c); },
        toggle(c, force) {
          if (force === undefined) {
            if (this.items.has(c)) this.items.delete(c);
            else this.items.add(c);
          } else if (force) {
            this.items.add(c);
          } else {
            this.items.delete(c);
          }
        }
      },
      append(...items) {
        for (const item of items) {
          if (item) {
            this.children.push(item);
            if (tag === 'select' && item.tag === 'option') {
              this.options.push(item);
              if (item.selected || this.options.length === 1) {
                if (!this.value) this.value = item.value;
              }
            }
          }
        }
      },
      replaceChildren(...items) {
        this.children = items.filter(Boolean);
        if (tag === 'select') {
          this.options = this.children.filter(c => c.tag === 'option');
          this.value = this.options[0]?.value || '';
        }
      },
      setAttribute(k, v) { this[k] = v; },
      getAttribute(k) { return this[k]; },
      querySelectorAll(selector) {
        if (selector === 'option') return this.options || [];
        return [];
      },
      focus() {}
    };
    return el;
  };

  const ids = [
    'pane-squad-tasks', 'ma-panel-squads', 'ma-squad-kpi-ribbon',
    'ma-kpi-squads-count', 'ma-squad-count-badge', 'ma-squad-list',
    'ma-kpi-tasks-running', 'ma-kpi-tasks-done', 'ma-squad-tasks-badge',
    'ma-squad-task-table', 'ma-squad-tasks', 'ma-squad-tasks-empty',
    'ma-squad-tasks-search', 'ma-squad-tasks-filter-status',
    'ma-squad-tasks-prev', 'ma-squad-tasks-next', 'ma-squad-tasks-page', 'ma-squad-tasks-page-size',
    'ma-squad-tasks-pagination', 'ma-squad-task-message',
    'ma-squad-task-detail', 'ma-squad-task-detail-title', 'ma-squad-task-status', 'ma-squad-task-result',
    'ma-squad-task-stages', 'ma-squad-resume', 'ma-squad-resume-guidance',
    'ma-squad-task-squad', 'ma-squad-task-archive', 'ma-squad-task-title', 'ma-squad-task-description', 'ma-squad-task-submit',
    'modal-create-squad-task', 'modal-squad-editor', 'ma-squad-editor', 'ma-squad-editor-title',
    'ma-squad-name', 'ma-squad-description', 'ma-squad-workflow-type', 'ma-squad-instructions', 'ma-squad-editor-message',
    'ma-squad-leader', 'ma-squad-member-picker', 'ma-squad-members-checkboxes',
    'ma-sre-agent', 'ma-general-agent', 'ma-queue-timeout', 'ma-admin-message', 'ma-config-fields',
    'ma-publish-config', 'btn-save-governance-policy', 'btn-save-sre-policy', 'btn-banner-sync-config',
    'ma-agent-editor',
    'ma-agent-count', 'ma-agent-empty', 'ma-agent-table', 'ma-agent-list',
    'ma-skill-list', 'ma-bindings', 'ma-bindings-empty', 'ma-binding-agent', 'ma-binding-fallback',
    'ma-kpi-binding-count', 'ma-binding-count-badge', 'ma-kpi-sre-agent', 'ma-kpi-fallback-agent', 'ma-kpi-governance-summary',
    'page-title', 'page-desc'
  ];
  for (const id of ids) nodes.set(id, element(id.includes('select') || id.includes('picker') || id.includes('agent') || id.includes('squad-task-squad') || id.includes('leader') ? 'select' : 'div'));
  nodes.get('ma-agent-editor').hidden = true;
  nodes.get('pane-squad-tasks').style.display = 'block';

  let timerCount = 0;
  const mockModals = new Map();
  const context = vm.createContext({
    window: { app: {} },
    document: {
      getElementById: id => nodes.get(id),
      createElement: tag => element(tag),
      querySelectorAll: selector => {
        if (selector === '.nav-item') return [];
        if (selector === '.tab-pane') return [nodes.get('pane-squad-tasks')];
        return [];
      }
    },
    localStorage: {
      getItem: () => '',
      setItem: () => {},
      removeItem: () => {}
    },
    console,
    confirm: () => true,
    setTimeout: (fn, ms) => {
      if (typeof ms === 'number' && ms <= 100) {
        fn();
      }
      return ++timerCount;
    },
    clearTimeout: () => {}
  });

  // Load modules in browser order: core.js first, then feature modules
  const basePath = path.join(__dirname, '../../internal/web/static/js/modules');
  vm.runInContext(fs.readFileSync(path.join(basePath, 'core.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(basePath, 'multi_agent.js'), 'utf8'), context);
  vm.runInContext(fs.readFileSync(path.join(basePath, 'squads.js'), 'utf8'), context);

  const app = context.window.app;
  app.currentUser = { username: 'admin', role: 'admin' };
  app.hasPermission = () => true;
  app.openModal = id => {
    const m = nodes.get(id) || element('div');
    m.classList.add('active');
    mockModals.set(id, true);
  };
  app.closeModal = id => {
    const m = nodes.get(id);
    if (m) m.classList.remove('active');
    mockModals.set(id, false);
  };
  app.showNotification = () => {};

  const serverConfig = {
    revision: 1,
    agents: [
      { id: 'agent-sre', name: 'SRE 主管专家' },
      { id: 'agent-storage', name: '存储引擎专家' },
      { id: 'agent-net', name: '网络诊断专家' }
    ],
    sre_agent_id: 'agent-sre',
    general_agent_id: 'agent-storage',
    queue_timeout_sec: 600,
    squads: [
      {
        id: 'squad-1',
        name: '存储核心诊断小队',
        workflow_type: 'diagnostic',
        description: '负责分布式存储节点核心问题推演',
        leader_agent_id: 'agent-sre',
        member_ids: ['agent-sre', 'agent-storage']
      },
      {
        id: 'squad-2',
        name: '网络协同小队',
        workflow_type: 'generic',
        description: '跨机房网络延迟与抖动排查',
        leader_agent_id: 'agent-net',
        member_ids: ['agent-net']
      }
    ],
    skills: [],
    bindings: []
  };

  app.multiAgentRequest = async (path, method = 'GET', body = null) => {
    if (path === 'config') {
      if (method === 'PUT') {
        Object.assign(serverConfig, body);
        serverConfig.revision++;
        return JSON.parse(JSON.stringify(serverConfig));
      }
      return JSON.parse(JSON.stringify(serverConfig));
    }
    if (path === 'squad-tasks') return [];
    if (path === 'runtimes') return [];
    return {};
  };
  app.api = async (path) => ({ ok: true, json: async () => [] });

  // ========================================================
  // Test 1: Initial state where multiAgentConfig is null
  // Calling renderAgentSquads() must NOT throw Cannot read properties of null (reading 'squads')
  // ========================================================
  app.multiAgentConfig = null;
  assert.equal(app.multiAgentConfig, null, 'multiAgentConfig should initially be null');

  assert.doesNotThrow(() => {
    app.renderAgentSquads();
  }, 'renderAgentSquads() must not throw error when multiAgentConfig is null');

  // Immediately renders safe empty state
  assert.equal(nodes.get('ma-kpi-squads-count').textContent, '0');
  assert.equal(nodes.get('ma-squad-count-badge').textContent, '0 支小队');
  assert.ok(nodes.get('ma-squad-list').children.length > 0, 'empty placeholder should be mounted in ma-squad-list');

  // Await background config load triggered by renderAgentSquads
  await app.ensureMultiAgentConfig();
  app.renderAgentSquads();

  // Once loaded, squads should be rendered properly
  assert.equal(nodes.get('ma-kpi-squads-count').textContent, '2', 'KPI count must display 2 squads');
  assert.equal(nodes.get('ma-squad-count-badge').textContent, '2 支小队', 'Badge must display 2 支小队');
  assert.equal(nodes.get('ma-squad-list').children.length, 2, 'Two squad cards should be rendered');

  const squadSelect = nodes.get('ma-squad-task-squad');
  assert.equal(squadSelect.options.length, 2, 'ma-squad-task-squad select must be populated with 2 squads');

  // ========================================================
  // Test 2: Clicking "＋ 创建小队" when multiAgentConfig is null
  // Must NOT throw: Uncaught TypeError: Cannot read properties of null (reading 'squads')
  // ========================================================
  app.multiAgentConfig = null; // simulate uninitialized state
  assert.equal(app.multiAgentConfig, null);

  let createError = null;
  try {
    await app.editAgentSquad('');
  } catch (err) {
    createError = err;
  }
  assert.equal(createError, null, 'app.editAgentSquad("") must not throw when multiAgentConfig is null');

  // Modal must be open
  assert.ok(nodes.get('modal-squad-editor').classList.has('active'), 'modal-squad-editor must be opened');
  assert.equal(nodes.get('ma-squad-editor-title').textContent, '创建专家小队');
  assert.equal(nodes.get('ma-squad-name').value, '');

  // Leader select must be populated from fetched agents
  const leaderSelect = nodes.get('ma-squad-leader');
  assert.equal(leaderSelect.options.length, 3, 'leader select must have 3 agent options');
  assert.equal(leaderSelect.value, 'agent-sre', 'leader select default should be first agent');

  // Checkboxes for squad members must be populated
  const memberCheckboxes = nodes.get('ma-squad-members-checkboxes');
  assert.equal(memberCheckboxes.children.length, 3, '3 member checkbox cards must be rendered');

  app.closeAgentSquadEditor();
  assert.equal(nodes.get('modal-squad-editor').classList.has('active'), false);

  // ========================================================
  // Test 3: Editing an existing squad with app.editAgentSquad('squad-1')
  // ========================================================
  await app.editAgentSquad('squad-1');
  assert.equal(nodes.get('modal-squad-editor').classList.has('active'), true);
  assert.equal(nodes.get('ma-squad-editor-title').textContent, '编辑专家小队：存储核心诊断小队');
  assert.equal(nodes.get('ma-squad-name').value, '存储核心诊断小队');
  assert.equal(nodes.get('ma-squad-leader').value, 'agent-sre');
  assert.equal(nodes.get('ma-squad-workflow-type').value, 'diagnostic');

  app.closeAgentSquadEditor();

  // ========================================================
  // Test 4: openCreateSquadTaskModal when multiAgentConfig is null
  // Must load config and populate options
  // ========================================================
  app.multiAgentConfig = null;
  await app.openCreateSquadTaskModal('squad-2');
  assert.ok(nodes.get('modal-create-squad-task').classList.has('active'));
  assert.equal(nodes.get('ma-squad-task-squad').value, 'squad-2');
  app.closeCreateSquadTaskModal();

  // ========================================================
  // Test 5: saveAgentSquad preserves SRE policy and publishes cleanly
  // ========================================================
  nodes.get('ma-squad-name').value = '新协同战队';
  nodes.get('ma-squad-leader').value = 'agent-sre';
  nodes.get('ma-squad-description').value = '说明描述';
  nodes.get('ma-squad-instructions').value = '阶段指示';
  nodes.get('ma-squad-workflow-type').value = 'generic';

  const picker = nodes.get('ma-squad-member-picker');
  picker.selectedOptions = [{ value: 'agent-sre' }, { value: 'agent-storage' }];

  // Ensure ma-sre-agent in unrendered AI center does not overwrite cfg.sre_agent_id
  const sreEl = nodes.get('ma-sre-agent');
  sreEl.options = [];
  sreEl.children = [];
  sreEl.value = '';

  await app.saveAgentSquad();
  assert.equal(app.multiAgentConfigDirty, false, 'config should be saved and clean');
  assert.equal(app.multiAgentConfig.squads.length, 3, 'squads list should now have 3 squads');
  assert.equal(app.multiAgentConfig.sre_agent_id, 'agent-sre', 'sre_agent_id must be preserved');

  // ========================================================
  // Test 6: switchTab('squad-tasks') triggers loadSquadTasksTab
  // ========================================================
  app.multiAgentConfig = null; // start fresh
  app.switchTab('squad-tasks');

  // Wait a microtick for ensureMultiAgentConfig resolution
  await new Promise(resolve => setTimeout(resolve, 10));

  assert.equal(nodes.get('ma-kpi-squads-count').textContent, '3', 'KPI must update to 3 squads after switchTab');
  assert.equal(nodes.get('ma-squad-count-badge').textContent, '3 支小队');
  assert.equal(nodes.get('ma-squad-list').children.length, 3, '3 squads must be rendered in grid');

  console.log('✔ Squad initialization and create squad guards tested 100% successfully!');
}

run().catch(err => {
  console.error('Test failed:', err);
  process.exit(1);
});
