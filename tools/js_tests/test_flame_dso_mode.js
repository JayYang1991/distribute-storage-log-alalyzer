require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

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
    this.value = '';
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

const dsoFlameData = {
  total_samples: 1000,
  symbol_mode: 'dso_only',
  symbol_notice: '跨环境无符号安全模式：仅按手机设备 SO / 二进制聚合，避免宿主机符号错乱。',
  processes: ['cameraserver', 'surfaceflinger'],
  top_modules: [
    {
      module: 'libcamx.so',
      full_path: '/vendor/lib64/libcamx.so',
      category: 'so',
      self_samples: 500,
      self_percent: 50.0,
      total_samples: 700,
      total_percent: 70.0,
      top_processes: ['cameraserver'],
    },
    {
      module: 'surfaceflinger',
      full_path: '/system/bin/surfaceflinger',
      category: 'binary',
      self_samples: 100,
      self_percent: 10.0,
      total_samples: 900,
      total_percent: 90.0,
      top_processes: ['surfaceflinger'],
    },
    {
      module: '[kernel]',
      full_path: '[kernel.kallsyms]',
      category: 'kernel',
      self_samples: 400,
      self_percent: 40.0,
      total_samples: 400,
      total_percent: 40.0,
      top_processes: ['cameraserver'],
    },
  ],
  top_functions: [
    { name: 'libcamx.so', module: '/vendor/lib64/libcamx.so', self_samples: 500, self_percent: 50.0, total_samples: 700, total_percent: 70.0 },
  ],
  root: {
    name: 'all',
    value: 1000,
    self: 0,
    percent: 100,
    self_percent: 0,
    children: [
      {
        name: 'cameraserver',
        module: 'process',
        value: 700,
        self: 0,
        percent: 70,
        self_percent: 0,
        children: [
          {
            name: 'libcamx.so',
            module: '/vendor/lib64/libcamx.so',
            value: 700,
            self: 500,
            percent: 70,
            self_percent: 50,
            children: [
              {
                name: '[kernel]',
                module: '[kernel.kallsyms]',
                value: 200,
                self: 200,
                percent: 20,
                self_percent: 20,
                children: [],
              },
            ],
          },
        ],
      },
      {
        name: 'surfaceflinger',
        module: '/system/bin/surfaceflinger',
        value: 300,
        self: 100,
        percent: 30,
        self_percent: 10,
        children: [
          {
            name: '[kernel]',
            module: '[kernel.kallsyms]',
            value: 200,
            self: 200,
            percent: 20,
            self_percent: 20,
            children: [],
          },
        ],
      },
    ],
  },
};

console.log('🚀 开始验证无符号 DSO 模式火焰图展示与模块定位交互...');

app.renderFlameGraph(dsoFlameData);

// 1. 验证跨环境无符号安全模式提示条与默认模块 Tab
const banner = getOrCreateElement('chart-flame-symbol-banner');
assert.equal(banner.style.display, 'flex', 'dso_only 模式下应展示无符号安全模式提示条');
assert(banner.innerHTML.includes('无符号安全模式'), '提示条应说明无符号安全模式');
assert.equal(app.activeFlamegraph.drawerTab, 'modules', 'dso_only 模式默认优先切到 SO/二进制占用排行 Tab');
assert.equal(getOrCreateElement('chart-flame-hotmodules-table-wrap').style.display, 'block');
assert.equal(getOrCreateElement('chart-flame-hotfuncs-table-wrap').style.display, 'none');

// 2. 验证 Top .so/二进制 速览条按 Self 排序
const modStrip = getOrCreateElement('chart-flame-top-modules-strip');
const modList = getOrCreateElement('chart-flame-top-modules-list');
assert.equal(modStrip.style.display, 'flex', 'Top 模块速览条应展示');
assert.equal(modList.children.length, 3, '应渲染 3 个模块胶囊');
assert.equal(modList.children[0].getAttribute('data-module-path'), '/vendor/lib64/libcamx.so', '按 Self 排序第一位应为 libcamx.so (50%)');

// 3. 验证点击模块胶囊一键高亮定位与非命中淡化
modList.children[0].listeners['click'][0]();
assert.equal(app.activeFlamegraph.selectedModule, '/vendor/lib64/libcamx.so');
assert.equal(getOrCreateElement('btn-flame-clear-mod-filter').style.display, 'inline-flex', '激活模块筛选后应展示取消过滤按钮');

const viewport = getOrCreateElement('chart-flamegraph-viewport');
const blocks = viewport.querySelectorAll('.flame-block');
const camxBlock = blocks.find(b => b._flameNode && b._flameNode.module === '/vendor/lib64/libcamx.so');
const sfBlock = blocks.find(b => b._flameNode && b._flameNode.module === '/system/bin/surfaceflinger');
assert(camxBlock && sfBlock);
assert.equal(camxBlock.classList.contains('highlight'), true, '选中模块对应的色块应高亮');
assert.equal(camxBlock.classList.contains('dimmed'), false);
assert.equal(sfBlock.classList.contains('dimmed'), true, '非选中模块色块应淡化以突出瓶颈 .so');
assert(getOrCreateElement('chart-flame-search-badge').innerText.includes('50%'), '徽章应显示聚焦模块的自身与调用链占比');

// 4. 取消模块过滤
app.clearFlameModuleFilter();
assert.equal(app.activeFlamegraph.selectedModule, '');
assert.equal(camxBlock.classList.contains('highlight'), false);
assert.equal(sfBlock.classList.contains('dimmed'), false);
assert.equal(getOrCreateElement('btn-flame-clear-mod-filter').style.display, 'none');

// 5. 验证按 Total 排序切换：surfaceflinger Total 90% 跃居首位
app.setFlameModuleSort('total');
assert.equal(modList.children[0].getAttribute('data-module-path'), '/system/bin/surfaceflinger', '切换 Total 排序后第一位应为 surfaceflinger (90%)');

// 6. 验证按完整模块路径关键字搜索
app.onFlameSearchInput({ target: { value: '/vendor/lib64/' } });
assert.equal(camxBlock.classList.contains('highlight'), true, '搜索完整设备路径 /vendor/lib64/ 应命中 libcamx.so');
assert.equal(sfBlock.classList.contains('dimmed'), true, '未命中路径的色块应淡化');
app.clearFlameSearch();

// 7. 验证同模块不同路径或同模块稳定着色
const c1 = app.getFlameColor('funcA', '/vendor/lib64/libcamx.so');
const c2 = app.getFlameColor('funcB', '/vendor/lib64/libcamx.so');
const cKernel = app.getFlameColor('[kernel]', '[kernel.kallsyms]');
assert.equal(c1, c2, '同一 .so 模块下的栈帧应使用一致颜色便于一眼识别占用面积');
assert.notEqual(c1, cKernel, '业务 .so 与内核模块颜色应具备明显视觉区分');

console.log('🎉 无符号 DSO 模式火焰图交互与模块占用定位看护测试全部通过！');
