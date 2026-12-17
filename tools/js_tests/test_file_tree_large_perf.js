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
  toggle(cls) {
    if (this._set.has(cls)) { this._set.delete(cls); return false; }
    this._set.add(cls);
    return true;
  }
}

class MockElement {
  constructor(tagName = 'div') {
    this.tagName = tagName.toUpperCase();
    this.className = '';
    this.children = [];
    this.style = {};
    this.classList = new MockClassList();
    this.dataset = {};
    this.attributes = {};
    this.listeners = {};
    this._innerHTML = '';
    this.innerText = '';
    this.value = '';
    this.selectedIndex = 0;
    this.scrollTop = 0;
    this.clientHeight = 560; // 20 visible rows * 28px
  }

  get innerHTML() {
    return this._innerHTML;
  }

  set innerHTML(val) {
    this._innerHTML = String(val || '');
    if (this._innerHTML === '') {
      this.children = [];
    }
  }

  appendChild(child) {
    this.children.push(child);
    return child;
  }

  addEventListener(evt, fn) {
    if (!this.listeners[evt]) this.listeners[evt] = [];
    this.listeners[evt].push(fn);
  }

  querySelector(selector) {
    const cls = selector.startsWith('.') ? selector.slice(1) : selector;
    for (const ch of this.children) {
      if (ch.className && ch.className.split(/\s+/).includes(cls)) return ch;
      const found = ch.querySelector ? ch.querySelector(selector) : null;
      if (found) return found;
    }
    return null;
  }

  querySelectorAll(selector) {
    const results = [];
    const cls = selector.startsWith('.') ? selector.slice(1) : selector;
    const walk = (el) => {
      for (const ch of el.children) {
        if (ch.className && ch.className.split(/\s+/).includes(cls)) {
          results.push(ch);
        }
        walk(ch);
      }
    };
    walk(this);
    return results;
  }
}

const elements = {};
function getEl(id) {
  if (!elements[id]) {
    elements[id] = new MockElement('div');
  }
  return elements[id];
}

const context = {
  window: {
    app: {
      escape: (s) => String(s || '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;'),
      escapeRegex: (s) => String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'),
      isInternalIndexFile: (p) => Boolean(p && (p.endsWith('.lidx') || p.endsWith('.bloom') || p.endsWith('.idx'))),
      chartScripts: [],
      archives: [],
    },
    addEventListener: () => {},
  },
  document: {
    getElementById: (id) => getEl(id),
    querySelector: () => null,
    querySelectorAll: () => [],
    createElement: (tag) => new MockElement(tag),
    addEventListener: () => {},
  },
  Intl,
  setTimeout,
  clearTimeout,
  console,
  performance,
};
context.app = context.window.app;

// 注入 20 条启用的图表规则，模拟真实环境（此前每次按键会导致 30,000 * 20 = 60w 次 new RegExp）
for (let i = 0; i < 20; i++) {
  context.window.app.chartScripts.push({
    id: `rule_${i}`,
    name: i === 0 ? 'perf火焰图' : `图表规则_${i}`,
    interpreter: i === 0 ? 'native:perf' : '/usr/bin/python3',
    enabled: true,
    file_pattern: `.*service_${i}.*\\.log$`,
  });
}

vm.createContext(context);
const viewerJs = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/viewer.js'), 'utf8');
const diagnosisJs = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/diagnosis.js'), 'utf8');
vm.runInContext(viewerJs, context);
vm.runInContext(diagnosisJs, context);

const app = context.window.app;

console.log('🚀 开始 30,000 文件/目录规模文件名搜索与虚拟滚动性能回归测试...');

// 构造 30,000 个文件分布在 1,500 个嵌套目录中 (150 节点 * 10 子服务 * 20 日志)
const files = [];
for (let n = 0; n < 150; n++) {
  const nodeName = `node${String(n).padStart(3, '0')}`;
  for (let s = 0; s < 10; s++) {
    const svcName = `service_${s}`;
    for (let f = 0; f < 20; f++) {
      const isErr = (n === 5 && s === 3 && f === 7);
      const fname = isErr ? `error_critical_${f}.log` : `runtime_trace_${f}.log`;
      files.push({
        relative_path: `cluster/${nodeName}/${svcName}/${fname}`,
        size: 4096 + f * 128,
        is_directory: false,
      });
    }
  }
}
assert.equal(files.length, 30000, '测试夹具应包含 30,000 个文件');

app.currentViewingArchiveID = 'arc-30k';
app.browserFiles = files;
app.expandedDirs = new Set(['cluster', 'cluster/node000']);
app.currentTreeFilter = '';

const tBuildStart = performance.now();
app.fileTreeRoot = app.buildFileTree(files);
app.renderFileTree('arc-30k', files, '');
const tBuildMs = performance.now() - tBuildStart;
console.log(`✔ 30,000 文件建树与首屏虚拟渲染耗时: ${tBuildMs.toFixed(1)} ms`);
assert.equal(app.fileTreeRoot.totalFiles, 30000, '根节点 totalFiles 必须为 30,000');

const container = getEl('file-tree-container');
const viewport = container.querySelector('.file-tree-virtual-viewport');
assert(viewport, '应创建虚拟视口容器 .file-tree-virtual-viewport');

function countRenderedItems(html) {
  return (html.match(/class="file-tree-item /g) || []).length;
}

const initialDomRows = countRenderedItems(viewport.innerHTML);
assert(initialDomRows > 0 && initialDomRows <= 60, `首屏真实 DOM 行数应严格受虚拟窗口限制 (实际: ${initialDomRows})`);

// 1. 极端最坏情况：输入单字符 'l'（命中全部 30,000 个文件与 1,651 个目录）
const tBroadStart = performance.now();
app.filterFileTreeNow('l');
const tBroadMs = performance.now() - tBroadStart;
console.log(`✔ 30,000 文件全命中单字符搜索 'l' 耗时: ${tBroadMs.toFixed(1)} ms`);
assert(tBroadMs < 500, `全命中单字符搜索耗时应 < 500ms (实际 ${tBroadMs.toFixed(1)}ms)`);

const broadDomRows = countRenderedItems(viewport.innerHTML);
assert(broadDomRows > 0 && broadDomRows <= 60, `全命中 30,000 文件时真实渲染 DOM 行数仍必须 <= 60 (实际: ${broadDomRows})`);
assert.equal(app.expandedDirs.size, 2, '搜索过程绝不能污染 this.expandedDirs');
assert(getEl('browser-tree-filter-status').innerText.includes('30,000'), '过滤状态栏应展示总命中文件数');

// 2. 虚拟滚动偏移验证：滚动到第 500 行
const stateBeforeScroll = app._fileTreeVirtualState;
assert(stateBeforeScroll.rows.length > 30000, '全命中扁平可见行数应包含目录与文件 (>30,000)');
container.scrollTop = 500 * 28;
app.renderFileTreeVirtualWindow(false);
assert(viewport.style.transform.startsWith('translateY('), '滚动后视口应通过 translateY 偏移定位');
assert.notEqual(viewport.style.transform, 'translateY(0px)', '滚动到 500 行后偏移不应再是 0px');
const scrolledRows = countRenderedItems(viewport.innerHTML);
assert(scrolledRows > 0 && scrolledRows <= 60, `滚动后渲染 DOM 行数仍必须 <= 60 (实际: ${scrolledRows})`);

// 3. 精准多词 AND 搜索 + 高亮 + 搜索态局部折叠不污染常规状态
app.filterFileTreeNow('node005 error');
const narrowState = app._fileTreeVirtualState;
assert.equal(narrowState.rows.length, 4, '应精确展开 cluster -> node005 -> service_3 -> error_critical_7.log 共 4 行');
assert(viewport.innerHTML.includes('<mark class="v-match">node005</mark>'), '应高亮目录匹配词 node005');
assert(viewport.innerHTML.includes('<mark class="v-match">error</mark>'), '应高亮文件匹配词 error');

// 在搜索态下折叠 service_3，不应写入 expandedDirs
app.toggleDir('arc-30k', 'cluster/node005/service_3');
assert.equal(app._fileTreeVirtualState.rows.length, 3, '搜索态下折叠 service_3 后应隐藏其子文件');
assert.equal(app.expandedDirs.size, 2, '搜索态折叠/展开绝不能修改 expandedDirs');

// 4. 清空过滤后，完整恢复原始展开状态
app.clearFileTreeFilter();
assert.equal(app.currentTreeFilter, '');
assert.equal(app.expandedDirs.size, 2, '清空过滤后应保持原 expandedDirs');
assert.equal(getEl('browser-tree-filter-status').style.display, 'none', '清空过滤后应隐藏状态条');

// 5. 验证 diagnosis.js 大文件列表下拉保护与搜索性能
app.diffTimerangeFiles = files.slice(0, 25000).map(f => ({
  ...f,
  _pathLower: f.relative_path.toLowerCase(),
}));
let probeCalls = 0;
app.onDiffTimerangeFileChange = () => { probeCalls++; };

const tDiagStart = performance.now();
app.filterDiffTimerangeFilesNow('l');
const tDiagMs = performance.now() - tDiagStart;
const selEl = getEl('diff-timerange-file');
const optCount = (selEl.innerHTML.match(/<option /g) || []).length;
console.log(`✔ diagnosis.js 25,000 文件宽泛搜索耗时: ${tDiagMs.toFixed(1)} ms, <option> 数: ${optCount}`);
assert(tDiagMs < 200, `diagnosis.js 文件过滤耗时应 < 200ms (实际 ${tDiagMs.toFixed(1)}ms)`);
assert(optCount <= 202, `<select> 渲染 option 数量必须有上限保护 <= 202 (实际 ${optCount})`);
assert.equal(probeCalls, 0, '宽泛命中 >200 个文件时不应自动触发时间跨度探测接口请求');

console.log('🎉 30,000 文件规模文件名搜索与虚拟滚动性能回归测试全部通过！');
