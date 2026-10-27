require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// 构造模拟 DOM 节点与容器
class MockClassList {
  constructor() {
    this._set = new Set();
  }
  add(cls) { this._set.add(cls); }
  remove(cls) { this._set.delete(cls); }
  contains(cls) { return this._set.has(cls); }
}

class MockElement {
  constructor(tagName) {
    this.tagName = (tagName || 'div').toUpperCase();
    this.children = [];
    this.style = {};
    this.classList = new MockClassList();
    this.dataset = {};
    this.attributes = {};
    this.listeners = {};
    this._innerHTML = '';
    this.innerText = '';
    this.title = '';
    this.scrollHeight = 500;
    this.clientHeight = 300;
    this.scrollTop = 0;
  }

  get innerHTML() {
    return this._innerHTML;
  }

  set innerHTML(val) {
    this._innerHTML = val;
    if (val === '') {
      this.children = [];
    }
  }

  setAttribute(name, val) {
    this.attributes[name] = String(val);
    if (name.startsWith('data-')) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      this.dataset[key] = String(val);
    }
  }

  getAttribute(name) {
    return this.attributes[name] || null;
  }

  appendChild(child) {
    if (child._isFragment) {
      for (const c of child.children) {
        this.children.push(c);
      }
      child.children = [];
      return child;
    }
    this.children.push(child);
    return child;
  }

  addEventListener(event, fn) {
    if (!this.listeners[event]) this.listeners[event] = [];
    this.listeners[event].push(fn);
  }

  closest(selector) {
    if (selector === '.flame-block' && this.className && this.className.includes('flame-block')) {
      return this;
    }
    return null;
  }

  querySelectorAll(selector) {
    const results = [];
    function walk(el) {
      for (const ch of el.children) {
        if (selector === '.flame-row' && ch.className && ch.className.includes('flame-row')) {
          results.push(ch);
        } else if (selector === '.flame-block' && ch.className && ch.className.includes('flame-block')) {
          results.push(ch);
        }
        walk(ch);
      }
    }
    walk(this);
    return results;
  }

  scrollTo(opt) {
    if (opt && typeof opt.top === 'number') {
      this.scrollTop = opt.top;
    }
  }
}

class MockDocumentFragment {
  constructor() {
    this._isFragment = true;
    this.children = [];
  }
  appendChild(child) {
    this.children.push(child);
    return child;
  }
}

const elementsById = {};
function getOrCreateElement(id) {
  if (!elementsById[id]) {
    elementsById[id] = new MockElement('div');
  }
  return elementsById[id];
}

const mockDocument = {
  getElementById: (id) => getOrCreateElement(id),
  createElement: (tag) => new MockElement(tag),
  createDocumentFragment: () => new MockDocumentFragment(),
};

const context = {
  window: {
    app: {
      escape: (s) => String(s || ''),
    },
    innerWidth: 1920,
    innerHeight: 1080,
  },
  document: mockDocument,
  console: console,
};

vm.createContext(context);
const chartsJsPath = path.join(__dirname, '../../internal/web/static/js/modules/charts.js');
vm.runInContext(fs.readFileSync(chartsJsPath, 'utf8'), context);

const app = context.window.app;

// 构造调用栈测试树
const sampleFlameData = {
  total_samples: 1000,
  root: {
    name: 'all',
    value: 1000,
    self: 0,
    percent: 100,
    self_percent: 0,
    children: [
      {
        name: 'sys_write',
        module: 'kernel',
        value: 600,
        self: 50,
        percent: 60,
        self_percent: 5,
        children: [
          {
            name: 'vfs_write',
            module: 'kernel',
            value: 550,
            self: 100,
            percent: 55,
            self_percent: 10,
            children: [
              {
                name: 'ext4_file_write',
                module: 'ext4',
                value: 450,
                self: 450,
                percent: 45,
                self_percent: 45,
                children: [],
              },
            ],
          },
        ],
      },
      {
        name: 'sys_read',
        module: 'kernel',
        value: 400,
        self: 400,
        percent: 40,
        self_percent: 40,
        children: [],
      },
    ],
  },
  top_functions: [
    { name: 'ext4_file_write', module: 'ext4', self_samples: 450, self_percent: 45, total_samples: 450, total_percent: 45 },
    { name: 'sys_read', module: 'kernel', self_samples: 400, self_percent: 40, total_samples: 400, total_percent: 40 },
  ],
};

console.log('🚀 开始性能火焰图模式切换与无卡顿架构验证...');

// 1. 测试初次全量渲染
app.renderFlameGraph(sampleFlameData);
const viewport = getOrCreateElement('chart-flamegraph-viewport');
const toggleBtn = getOrCreateElement('btn-flame-toggle-view');

assert.equal(app.activeFlamegraph.isIcicle, false, '初次加载应为底向上火焰图模式');
assert.equal(toggleBtn.innerText, '❄️ 切换冰柱模式', '控制按钮文案应提示可切换为冰柱模式');

const initialRows = viewport.querySelectorAll('.flame-row');
assert.equal(initialRows.length, 4, '层级深度应为 4 (all -> sys_write -> vfs_write -> ext4_file_write)');

// 记录所有行和块的引用
const firstRowRef = initialRows[0];
const lastRowRef = initialRows[3];

// 火焰图模式 (底向上)：根节点 d=0 应该在最底部，最高层叶子在最顶部
const maxDepth = 4;
assert.equal(firstRowRef.style.top, `${(maxDepth - 1 - 0) * 21 + 12}px`, '火焰图模式下根节点 row 0 应该处于底部');
assert.equal(lastRowRef.style.top, `${(maxDepth - 1 - 3) * 21 + 12}px`, '火焰图模式下叶子节点 row 3 应该处于顶部');

console.log('✔ 初次火焰图模式渲染与层级反转定位检查通过');

// 2. 测试切换为冰柱模式
app.toggleFlameViewDirection();
assert.equal(app.activeFlamegraph.isIcicle, true, '切换后状态应为冰柱模式');
assert.equal(toggleBtn.innerText, '🔥 切换火焰模式', '控制按钮文案应更新为切换火焰模式');

const icicleRows = viewport.querySelectorAll('.flame-row');
assert.equal(icicleRows.length, 4, '行数量保持不变');
assert.strictEqual(icicleRows[0], firstRowRef, '行 DOM 元素应原地复用，绝不全量销毁重建！');
assert.strictEqual(icicleRows[3], lastRowRef, '行 DOM 元素引用严格一致');

// 冰柱模式 (顶向下)：根节点 d=0 应该在最顶部 (0px + 12px)
assert.equal(firstRowRef.style.top, `${0 * 21 + 12}px`, '冰柱模式下根节点 row 0 应该处于顶部');
assert.equal(lastRowRef.style.top, `${3 * 21 + 12}px`, '冰柱模式下叶子节点 row 3 应该处于底部');
assert.equal(viewport.classList.contains('flame-animated'), true, '应启用 CSS 硬件加速过渡类');

console.log('✔ 切换冰柱模式零 DOM 重建验证通过，行垂直坐标就地平滑位移');

// 3. 测试再次切回火焰模式
app.toggleFlameViewDirection();
assert.equal(app.activeFlamegraph.isIcicle, false, '再次切换应回到火焰图模式');
assert.equal(toggleBtn.innerText, '❄️ 切换冰柱模式');
assert.equal(firstRowRef.style.top, `${(maxDepth - 1 - 0) * 21 + 12}px`, '回切后 row 0 回到底部');
assert.equal(lastRowRef.style.top, `${(maxDepth - 1 - 3) * 21 + 12}px`, '回切后 row 3 回到顶部');

console.log('✔ 往复多次模式切换验证通过，状态与样式一致');

// 4. 测试搜索高亮
app.onFlameSearchInput({ target: { value: 'vfs_write' } });
const allBlocks = viewport.querySelectorAll('.flame-block');
const vfsBlock = allBlocks.find(b => b._flameNode && b._flameNode.name === 'vfs_write');
const readBlock = allBlocks.find(b => b._flameNode && b._flameNode.name === 'sys_read');

assert(vfsBlock, '应存在 vfs_write 块');
assert.equal(vfsBlock.classList.contains('highlight'), true, '命中的块应添加 highlight 类');
assert.equal(readBlock.classList.contains('highlight'), false, '未命中的块不应有 highlight 类');

// 清空搜索
app.clearFlameSearch();
assert.equal(vfsBlock.classList.contains('highlight'), false, '清空搜索后 highlight 类应被移除');

console.log('✔ 搜索原地精准高亮验证通过，未触发多余全量重绘');

// 5. 测试事件委托
assert.equal(viewport.listeners['click'].length, 1, '视口上应挂载且仅挂载 1 个委托单击事件');
assert.equal(viewport.listeners['mouseover'].length, 1, '视口上应挂载且仅挂载 1 个悬浮提示事件');

console.log('🎉 性能火焰图/冰柱模式切换防卡顿与事件委托看护测试全部通过！');
