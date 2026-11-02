require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  console.log('--- 开始测试: Agent 执行环境卡片布局防溢出遮挡看护 ---');

  // ========================================================
  // 1. CSS 样式防溢出与弹性收缩规则静态看护
  // ========================================================
  const cssPath = path.join(__dirname, '../../internal/web/static/css/style.css');
  const css = fs.readFileSync(cssPath, 'utf8');

  // (1) 网格容器宽度自适应与水平截断保护
  assert.ok(
    css.includes('.ma-checkbox-grid'),
    '.ma-checkbox-grid 规则必须存在'
  );
  assert.ok(
    css.includes('repeat(auto-fill, minmax(min(240px, 100%), 1fr))'),
    '.ma-checkbox-grid 必须支持 repeat(auto-fill, minmax(min(240px, 100%), 1fr)) 响应式网格列定义'
  );

  // (2) 卡片本身 min-width: 0 与 overflow: hidden 保护，消除 grid item min-content 撑大
  assert.ok(
    css.includes('.ma-checkbox-card') && css.includes('min-width: 0') && css.includes('max-width: 100%'),
    '.ma-checkbox-card 必须显式声明 min-width: 0 和 max-width: 100% 防止 Grid 子元素撑破卡片宽度'
  );

  // (3) Label 与文本容器的单行省略号截断与弹性折行
  assert.ok(
    css.includes('.ma-checkbox-card .ma-cb-label'),
    '.ma-checkbox-card .ma-cb-label 样式必须存在'
  );
  assert.ok(
    css.includes('.ma-checkbox-card .ma-cb-name') || css.includes('.ma-cb-name'),
    '.ma-cb-name 省略截断样式必须存在'
  );
  assert.ok(
    css.includes('.ma-checkbox-card .ma-cb-meta'),
    '.ma-checkbox-card .ma-cb-meta 徽章容器样式必须存在'
  );
  assert.ok(
    css.includes('.ma-cb-group-badge') && css.includes('.ma-cb-tag-badge'),
    '.ma-cb-group-badge 与 .ma-cb-tag-badge 截断样式必须存在'
  );

  console.log('✔ 1. CSS 静态规则防溢出看护通过！');

  // ========================================================
  // 2. JS 行为与超长内容渲染保护测试 (Node VM)
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  // 构造模拟 DOM 树
  function makeMockElement(tag, id = '') {
    let _className = '';
    const el = {
      tagName: tag.toUpperCase(),
      id,
      value: '',
      textContent: '',
      innerHTML: '',
      title: '',
      type: '',
      checked: false,
      style: {},
      dataset: {},
      children: [],
      get className() { return _className; },
      set className(v) {
        _className = v || '';
        this.classList._classes = new Set(_className.split(/\s+/).filter(Boolean));
      },
      classList: {
        _classes: new Set(),
        add(...cls) {
          cls.forEach(c => this._classes.add(c));
          _className = Array.from(this._classes).join(' ');
        },
        contains(c) { return this._classes.has(c); },
        remove(c) {
          this._classes.delete(c);
          _className = Array.from(this._classes).join(' ');
        }
      },
      setAttribute(k, v) { this[k] = v; },
      getAttribute(k) { return this[k] || null; },
      replaceChildren() {
        this.children = [];
        this.innerHTML = '';
        this.textContent = '';
      },
      append(...items) {
        for (const item of items) {
          if (typeof item === 'string') {
            this.textContent += item;
          } else if (item) {
            this.children.push(item);
          }
        }
      },
      appendChild(child) {
        this.children.push(child);
        return child;
      },
      querySelectorAll(selector) {
        const res = [];
        function traverse(node) {
          if (!node || !node.children) return;
          for (const child of node.children) {
            if (selector.startsWith('.') && child.classList && child.classList.contains(selector.slice(1))) {
              res.push(child);
            } else if (selector.startsWith('#') && child.id === selector.slice(1)) {
              res.push(child);
            } else if (child.tagName === selector.toUpperCase()) {
              res.push(child);
            }
            traverse(child);
          }
        }
        traverse(this);
        return res;
      },
      querySelector(selector) {
        const all = this.querySelectorAll(selector);
        return all.length > 0 ? all[0] : null;
      }
    };
    return el;
  }

  const domElements = new Map();
  function getOrCreateElement(id) {
    if (!domElements.has(id)) {
      domElements.set(id, makeMockElement('div', id));
    }
    return domElements.get(id);
  }

  // 准备包含超长节点名称、超长分组、超长标签的 Runtimes 数据
  const ultraLongName = 'Ultra-Long-Cluster-Node-Hostname-With-Extremely-Detailed-Location-Info-East-China-DC-Rack-42-Slot-12-Worker-Primary';
  const sampleRuntimes = [
    {
      id: 'rt-ultra-long',
      name: ultraLongName,
      group: '超长核心生产金融级容灾物理高可用集群分组',
      groups: ['超长核心生产金融级容灾物理高可用集群分组', '跨区域多地多活备用计算资源池分组-华东二区专用'],
      tags: ['超长标签-GPU高算力加速卡集群', '超长标签-全链路端到端审计日志通道', '高性能'],
      approved: true,
      online: true,
      platform: 'linux/amd64',
      client_version: 'v1.2.0',
      agents: [{ id: 'opencode', name: 'OpenCode', kind: 'opencode', available: true }]
    },
    {
      id: 'rt-normal',
      name: 'Worker-02',
      group: '测试集群',
      tags: ['轻量'],
      approved: true,
      online: false,
      platform: 'linux/arm64',
      client_version: 'v1.2.0',
      agents: []
    }
  ];

  const windowMock = {
    document: {
      getElementById(id) {
        return getOrCreateElement(id);
      },
      createElement(tag) {
        return makeMockElement(tag);
      }
    },
    app: {
      currentUser: { role: 'admin' },
      token: 'admin-token',
      multiAgentConfig: { agents: [] },
      hasPermission: () => true,
      runtimes: sampleRuntimes,
      multiAgentRuntimes: sampleRuntimes,
      escapeHtml(str) {
        if (!str) return '';
        return String(str)
          .replace(/&/g, '&amp;')
          .replace(/</g, '&lt;')
          .replace(/>/g, '&gt;')
          .replace(/"/g, '&quot;')
          .replace(/'/g, '&#39;');
      }
    }
  };

  const sandbox = {
    window: windowMock,
    document: windowMock.document,
    console
  };

  vm.createContext(sandbox);
  vm.runInContext(multiAgentJs, sandbox);

  // 在 IIFE 执行后注入测试使用的 runtimes
  windowMock.app.multiAgentRuntimes = sampleRuntimes;
  windowMock.app.runtimes = sampleRuntimes;

  // 执行渲染超长环境选择卡片
  windowMock.app.renderMultiAgentRuntimeChoices(['rt-ultra-long']);

  const container = getOrCreateElement('ma-agent-runtimes-checkboxes');
  assert.equal(container.children.length, 2, '容器应渲染两个 runtime 卡片');

  // 验证第 1 个超长卡片
  const ultraCard = container.children[0];
  assert.ok(ultraCard.classList.contains('ma-checkbox-card'), '卡片根节点必须带有 ma-checkbox-card 类');
  
  // (a) 卡片根节点必须具备详尽的 title 提示属性（包含完整未截断名称、ID、状态、分组、标签）
  assert.ok(ultraCard.title, '卡片必须设置 title 提示');
  assert.ok(ultraCard.title.includes(ultraLongName), 'title 必须包含完整的超长节点名称');
  assert.ok(ultraCard.title.includes('rt-ultra-long'), 'title 必须包含完整 ID');
  assert.ok(ultraCard.title.includes('已批准'), 'title 必须包含批准状态');
  assert.ok(ultraCard.title.includes('超长核心生产金融级容灾物理高可用集群分组'), 'title 必须包含完整分组');
  assert.ok(ultraCard.title.includes('超长标签-GPU高算力加速卡集群'), 'title 必须包含完整标签');

  // (b) 复选框勾选状态与值
  const checkbox = ultraCard.querySelector('input');
  assert.ok(checkbox, '卡片中必须包含 input[type=checkbox]');
  assert.equal(checkbox.value, 'rt-ultra-long', '复选框 value 必须是 runtime ID');
  assert.equal(checkbox.checked, true, '被选中的 runtime 复选框 checked 属性必须为 true');

  // (c) 层次结构验证：ma-cb-label -> ma-cb-name & ma-cb-meta
  const labelWrapper = ultraCard.querySelector('.ma-cb-label');
  assert.ok(labelWrapper, '卡片中必须包含 .ma-cb-label 容器包裹文本和徽章');

  const nameSpan = labelWrapper.querySelector('.ma-cb-name');
  assert.ok(nameSpan, 'labelWrapper 中必须包含 .ma-cb-name 单独容器防止换行和撑开');
  assert.equal(nameSpan.textContent, ultraLongName, '.ma-cb-name 内容必须为完整名称');
  assert.equal(nameSpan.title, ultraLongName, '.ma-cb-name 必须设置 title 悬浮属性');

  const metaContainer = labelWrapper.querySelector('.ma-cb-meta');
  assert.ok(metaContainer, 'labelWrapper 中必须包含 .ma-cb-meta 容器');

  // (d) 分组徽章与标签徽章结构验证
  const groupBadges = metaContainer.querySelectorAll('.ma-cb-group-badge');
  assert.equal(groupBadges.length, 2, '应渲染 2 个分组徽章');
  assert.ok(groupBadges[0].textContent.includes('超长核心生产金融级容灾物理高可用集群分组'), '分组徽章 1 应包含文字');
  assert.equal(groupBadges[0].title, '分组: 超长核心生产金融级容灾物理高可用集群分组', '分组徽章 1 title 必须为完整文字');

  const tagBadges = metaContainer.querySelectorAll('.ma-cb-tag-badge');
  assert.equal(tagBadges.length, 3, '应渲染 3 个标签徽章');
  assert.ok(tagBadges[0].textContent.includes('超长标签-GPU高算力加速卡集群'), '标签徽章 1 应包含文字');
  assert.equal(tagBadges[0].title, '标签: 超长标签-GPU高算力加速卡集群', '标签徽章 1 title 必须为完整文字');

  // 验证第 2 个普通卡片
  const normalCard = container.children[1];
  assert.ok(normalCard.classList.contains('ma-checkbox-card'));
  const normalCheckbox = normalCard.querySelector('input');
  assert.equal(normalCheckbox.checked, false, '未被选中的 runtime 复选框 checked 属性必须为 false');
  const normalNameSpan = normalCard.querySelector('.ma-cb-name');
  assert.equal(normalNameSpan.textContent, 'Worker-02');

  console.log('✔ 2. JS 行为与超长内容渲染保护测试 100% 通过！');
  console.log('✔ test_runtime_card_overflow_protection.js: 全部断言验证通过！');
}

run().catch((err) => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
