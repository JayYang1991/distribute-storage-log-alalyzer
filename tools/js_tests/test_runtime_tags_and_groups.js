require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构看护
  // ========================================================
  // (1) 表格表头增加“分组与标签”列
  assert.ok(html.includes('<th>分组与标签</th>'), 'runtimes table header must include 分组与标签 column');
  
  // (2) 筛选控制工具栏
  assert.ok(html.includes('id="ma-runtime-filter-toolbar"'), 'ma-runtime-filter-toolbar must exist');
  assert.ok(html.includes('id="ma-runtime-filter-group"'), 'ma-runtime-filter-group select must exist');
  assert.ok(html.includes('id="ma-runtime-filter-tag"'), 'ma-runtime-filter-tag select must exist');
  assert.ok(html.includes('id="ma-runtime-filter-search"'), 'ma-runtime-filter-search input must exist');
  assert.ok(html.includes('id="ma-runtime-filter-count"'), 'ma-runtime-filter-count must exist');

  // (3) 编辑分组与标签模态框
  assert.ok(html.includes('id="modal-runtime-tags"'), 'modal-runtime-tags must exist');
  assert.ok(html.includes('id="modal-rt-group"'), 'modal-rt-group input must exist');
  assert.ok(html.includes('id="modal-rt-group-list"'), 'modal-rt-group-list datalist must exist');
  assert.ok(html.includes('id="modal-rt-groups-preview"'), 'modal-rt-groups-preview container must exist');
  assert.ok(html.includes('id="modal-rt-group-suggestions"'), 'modal-rt-group-suggestions container must exist');
  assert.ok(html.includes('id="modal-rt-tags"'), 'modal-rt-tags input must exist');
  assert.ok(html.includes('id="modal-rt-tags-preview"'), 'modal-rt-tags-preview container must exist');
  assert.ok(html.includes('id="modal-rt-tag-quick-add"'), 'modal-rt-tag-quick-add container must exist');
  assert.ok(html.includes('id="btn-modal-rt-save"'), 'btn-modal-rt-save button must exist');

  // ========================================================
  // 2. JS 行为与多维分类交互测试 (Node VM)
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  const sampleRuntimes = [
    {
      id: 'rt-prod-1',
      name: 'Prod-Worker-01',
      group: '生产集群',
      groups: ['生产集群', '跨区容灾池'],
      tags: ['GPU加速', '高性能', '华东机房'],
      approved: true,
      online: true,
      platform: 'linux/amd64',
      client_version: 'v1.2.0',
      agents: [{ id: 'opencode', name: 'OpenCode', kind: 'opencode', available: true }]
    },
    {
      id: 'rt-test-1',
      name: 'Test-Worker-01',
      group: '测试环境',
      tags: ['ARM64', '轻量环境'],
      approved: true,
      online: true,
      platform: 'linux/arm64',
      client_version: 'v1.2.0',
      agents: [{ id: 'claude', name: 'Claude', kind: 'claude', available: true }]
    },
    {
      id: 'rt-unassigned',
      name: 'New-Node-Pending',
      group: '',
      tags: [],
      approved: false,
      online: false,
      platform: 'windows/amd64',
      client_version: 'v1.1.0',
      agents: []
    }
  ];

  const domElements = new Map();
  function makeMockElement(tag, id = '') {
    const el = {
      tagName: tag.toUpperCase(),
      id,
      value: '',
      textContent: '',
      innerHTML: '',
      className: '',
      style: {},
      dataset: {},
      disabled: false,
      children: [],
      options: [],
      selectedOptions: [],
      setAttribute(k, v) { this[k] = v; },
      replaceChildren() {
        this.children = [];
        this.options = [];
        this.selectedOptions = [];
        this.innerHTML = '';
        this.textContent = '';
      },
      appendChild(child) {
        this.children.push(child);
        if (child.tagName === 'OPTION') {
          this.options.push(child);
          if (child.selected) this.selectedOptions.push(child);
        }
        return child;
      },
      append(...items) {
        for (const item of items) {
          if (typeof item === 'string') {
            this.textContent += item;
          } else if (item) {
            this.children.push(item);
            if (this.options) {
              this.options.push(item);
              if (item.selected && this.selectedOptions) this.selectedOptions.push(item);
            }
          }
        }
      }
    };
    return el;
  }

  function getOrCreateElement(id) {
    if (!domElements.has(id)) {
      domElements.set(id, makeMockElement('div', id));
    }
    return domElements.get(id);
  }

  // 初始化 DOM 节点
  const requiredIDs = [
    'ma-runtimes',
    'ma-runtime-filter-group',
    'ma-runtime-filter-tag',
    'ma-runtime-filter-search',
    'ma-runtime-filter-count',
    'ma-upgrade-all',
    'ma-upgrade-selected',
    'ma-upgrade-toolbar',
    'ma-executor-options',
    'ma-agent-local-executor',
    'ma-agent-runtimes',
    'ma-agent-runtimes-checkboxes',
    'modal-runtime-tags',
    'modal-rt-name',
    'modal-rt-id',
    'modal-rt-meta',
    'modal-rt-group',
    'modal-rt-group-list',
    'modal-rt-groups-preview',
    'modal-rt-group-suggestions',
    'modal-rt-tags',
    'modal-rt-tags-preview',
    'btn-modal-rt-save',
    'modal-rt-error'
  ];
  requiredIDs.forEach(id => getOrCreateElement(id));

  let lastPutPath = '';
  let lastPutBody = null;

  const windowMock = {
    app: {
      currentUser: { role: 'admin' },
      token: 'admin-token',
      multiAgentConfig: { agents: [] },
      hasPermission: () => true,
      openModal: (modalId) => {
        getOrCreateElement(modalId).style.display = 'flex';
      },
      closeModal: (modalId) => {
        getOrCreateElement(modalId).style.display = 'none';
      },
      showNotification: (msg, type) => {
        console.log(`[Notification ${type}] ${msg}`);
      },
      api: async (url, method = 'GET', body = null) => {
        if (url.includes('/api/diagnosis/runtimes/') && method === 'PUT') {
          lastPutPath = url.replace('/api/diagnosis/', '');
          lastPutBody = body ? (typeof body === 'string' ? JSON.parse(body) : body) : null;
          return { ok: true, json: async () => ({ ok: true }) };
        }
        if (url.includes('/api/diagnosis/runtimes')) {
          return { ok: true, json: async () => JSON.parse(JSON.stringify(sampleRuntimes)) };
        }
        return { ok: true, json: async () => ({}) };
      },
      clientUpgradeEligible: () => false,
      clientUpgradeDescription: (rt) => rt.client_version || '未知版本',
      renderMultiAgentExpertList: () => {}
    }
  };

  const documentMock = {
    createElement(tag) {
      return makeMockElement(tag);
    },
    getElementById(id) {
      return getOrCreateElement(id);
    }
  };

  const ctx = vm.createContext({
    window: windowMock,
    document: documentMock,
    console,
    clearTimeout,
    setTimeout,
    el: (id) => getOrCreateElement(id),
    text: (tag, txt) => {
      const e = makeMockElement(tag);
      e.textContent = txt;
      return e;
    },
    button: (label, onClick) => {
      const b = makeMockElement('button');
      b.textContent = label;
      b.onclick = onClick;
      return b;
    }
  });

  vm.runInContext(multiAgentJs, ctx);

  // 1. 测试加载执行环境与分类控件填充
  await windowMock.app.loadMultiAgentRuntimes();

  const groupFilter = getOrCreateElement('ma-runtime-filter-group');
  assert.equal(groupFilter.options.length, 5, 'Group filter should have 全部 + 未分配 + 测试环境 + 生产集群 + 跨区容灾池');
  assert.equal(groupFilter.options[2].value, '测试环境');
  assert.equal(groupFilter.options[3].value, '生产集群');
  assert.equal(groupFilter.options[4].value, '跨区容灾池');

  const tagFilter = getOrCreateElement('ma-runtime-filter-tag');
  assert.ok(tagFilter.options.length >= 4, 'Tag filter should have 全部 + tags');

  const countEl = getOrCreateElement('ma-runtime-filter-count');
  assert.ok(countEl.textContent.includes('共 3 个执行环境 (当前显示 3)'), 'Initial count should show all 3');

  const tableBody = getOrCreateElement('ma-runtimes');
  assert.equal(tableBody.children.length, 3, 'Should render 3 rows in table');

  // 验证第一行具有多分组徽章（生产集群 + 跨区容灾池）
  const firstRowStr = JSON.stringify(tableBody.children[0]);
  assert.ok(firstRowStr.includes('生产集群'), 'First row must show group 生产集群');
  assert.ok(firstRowStr.includes('跨区容灾池'), 'First row must show group 跨区容灾池');
  assert.ok(firstRowStr.includes('GPU加速'), 'First row must show tag GPU加速');
  assert.ok(firstRowStr.includes('🏷️ 分组/标签'), 'Actions must include 分组/标签 button');

  // 2. 测试分类筛选：按“生产集群”筛选
  groupFilter.value = '生产集群';
  windowMock.app.filterMultiAgentRuntimes();
  assert.equal(tableBody.children.length, 1, 'Filtered by 生产集群 should yield 1 row');
  assert.ok(countEl.textContent.includes('当前显示 1'), 'Count indicator should update');

  // 2.1 测试多分组筛选：按“跨区容灾池”筛选同样命中 rt-prod-1
  groupFilter.value = '跨区容灾池';
  windowMock.app.filterMultiAgentRuntimes();
  assert.equal(tableBody.children.length, 1, 'Filtered by 跨区容灾池 should yield 1 row');
  assert.ok(JSON.stringify(tableBody.children[0]).includes('Prod-Worker-01'), 'Must match rt-prod-1');

  // 3. 测试未分配分组筛选
  groupFilter.value = '__none__';
  windowMock.app.filterMultiAgentRuntimes();
  assert.equal(tableBody.children.length, 1, 'Filtered by __none__ should yield unassigned row');
  assert.ok(JSON.stringify(tableBody.children[0]).includes('New-Node-Pending'), 'Should match rt-unassigned');

  // 4. 重置筛选
  windowMock.app.resetRuntimeFilters();
  assert.equal(groupFilter.value, '', 'Group filter reset to empty');
  assert.equal(tableBody.children.length, 3, 'Table body reset to 3 rows');

  // 5. 测试模态框打开与多分组及标签预览
  windowMock.app.openRuntimeGroupModal('rt-unassigned');
  assert.equal(getOrCreateElement('modal-rt-id').textContent, 'rt-unassigned', 'Modal should bind rt-unassigned');
  assert.equal(getOrCreateElement('modal-rt-group').value, '', 'Unassigned should have empty group');

  // 模拟快捷追加多个分组与标签
  windowMock.app.appendRuntimeGroup('华南容灾集群');
  windowMock.app.appendRuntimeGroup('离线分析池');
  assert.ok(getOrCreateElement('modal-rt-group').value.includes('华南容灾集群'), 'Groups input should include 华南容灾集群');
  assert.ok(getOrCreateElement('modal-rt-group').value.includes('离线分析池'), 'Groups input should include 离线分析池');

  windowMock.app.appendRuntimeTag('高可用');
  assert.ok(getOrCreateElement('modal-rt-tags').value.includes('高可用'), 'Tags input should include 高可用');

  // 6. 保存修改，验证多分组 payload
  await windowMock.app.saveRuntimeGroupAndTags();
  assert.equal(lastPutPath, 'runtimes/rt-unassigned', 'Should call PUT runtimes/rt-unassigned');
  assert.equal(lastPutBody.group, '华南容灾集群', 'Payload primary group must match');
  assert.equal(lastPutBody.groups.length, 2, 'Payload groups length must be 2');
  assert.equal(lastPutBody.groups[0], '华南容灾集群');
  assert.equal(lastPutBody.groups[1], '离线分析池');
  assert.ok(lastPutBody.tags.includes('高可用'), 'Payload tags must include 高可用');

  // 7. 测试 Agent 配置界面中执行环境选择展示多分组徽章与标签
  windowMock.app.renderMultiAgentRuntimeChoices(['rt-prod-1']);
  const agentCbContainer = getOrCreateElement('ma-agent-runtimes-checkboxes');
  const agentCbStr = JSON.stringify(agentCbContainer.children);
  assert.ok(agentCbStr.includes('生产集群'), 'Agent runtime checkbox card must display primary group badge');
  assert.ok(agentCbStr.includes('跨区容灾池'), 'Agent runtime checkbox card must display secondary group badge');
  assert.ok(agentCbStr.includes('GPU加速'), 'Agent runtime checkbox card must display tag pill');

  console.log('✔ test_runtime_tags_and_groups.js: 全部执行环境标签与分组交互用例验证通过！');
}

run().catch((err) => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
