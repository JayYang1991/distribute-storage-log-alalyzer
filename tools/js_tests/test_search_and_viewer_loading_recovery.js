const fs = require('fs');
const path = require('path');
const vm = require('vm');
const assert = require('assert');

const searchJsPath = path.join(__dirname, '..', '..', 'internal', 'web', 'static', 'js', 'modules', 'search.js');
const viewerJsPath = path.join(__dirname, '..', '..', 'internal', 'web', 'static', 'js', 'modules', 'viewer.js');
const searchCode = fs.readFileSync(searchJsPath, 'utf8');
const viewerCode = fs.readFileSync(viewerJsPath, 'utf8');

function makeClassList(el) {
  const set = new Set();
  return {
    add(...cls) { cls.forEach(c => set.add(c)); if (el) el.className = Array.from(set).join(' '); },
    remove(...cls) { cls.forEach(c => set.delete(c)); if (el) el.className = Array.from(set).join(' '); },
    contains(c) { return set.has(c); },
    toggle(c, force) {
      if (force === true) set.add(c);
      else if (force === false) set.delete(c);
      else if (set.has(c)) set.delete(c);
      else set.add(c);
      if (el) el.className = Array.from(set).join(' ');
    },
  };
}

function makeEl(id = '') {
  const el = {
    id,
    value: '',
    checked: false,
    disabled: false,
    innerText: '',
    style: {},
    dataset: {},
    children: [],
    scrollTop: 0,
    scrollHeight: 0,
    clientHeight: 600,
    attributes: new Map(),
    listeners: new Map(),
    _innerHTML: '',
    className: '',
    setAttribute(k, v) { this.attributes.set(k, String(v)); },
    getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; },
    appendChild(child) {
      if (child && Array.isArray(child.children) && child.id === undefined) {
        this.children.push(...child.children);
      } else {
        this.children.push(child);
      }
      return child;
    },
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    },
    trigger(type, evt = {}) {
      const list = this.listeners.get(type) || [];
      for (const fn of list) fn(evt);
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    scrollIntoView() {},
    focus() {},
    select() {},
  };
  el.classList = makeClassList(el);
  Object.defineProperty(el, 'innerHTML', {
    configurable: true,
    get() { return this._innerHTML; },
    set(v) { this._innerHTML = String(v || ''); },
  });
  return el;
}

// =========================================================================
// Part 1: search.js loadMoreInSearchFile 截断复用、异常恢复与 epoch 隔离验证
// =========================================================================
async function testSearchLoadMoreRecovery() {
  const toasts = [];
  const hitsContainer = makeEl('search-hits-container');
  const elements = {
    'search-archive-select': Object.assign(makeEl('search-archive-select'), { value: 'arc_rec' }),
    'search-keyword': Object.assign(makeEl('search-keyword'), { value: 'timeout' }),
    'search-level': Object.assign(makeEl('search-level'), { value: 'ALL' }),
    'search-filepath': makeEl('search-filepath'),
    'search-is-regex': makeEl('search-is-regex'),
    'search-case-sensitive': makeEl('search-case-sensitive'),
    'search-whole-word': makeEl('search-whole-word'),
    'search-compact-mode': Object.assign(makeEl('search-compact-mode'), { checked: true }),
    'search-context-lines': Object.assign(makeEl('search-context-lines'), { value: '0' }),
    'search-file-sort': Object.assign(makeEl('search-file-sort'), { value: 'hits' }),
    'search-hits-container': hitsContainer,
    'search-results-card': makeEl('search-results-card'),
    'search-empty-state': makeEl('search-empty-state'),
    'search-scroll-sentinel': makeEl('search-scroll-sentinel'),
    'search-pagination': makeEl('search-pagination'),
    'search-result-title': makeEl('search-result-title'),
    'search-cost-badge': makeEl('search-cost-badge'),
    'search-group-toolbar': makeEl('search-group-toolbar'),
    'search-files-nav': makeEl('search-files-nav'),
    'search-files-nav-list': makeEl('search-files-nav-list'),
    'search-files-nav-title': makeEl('search-files-nav-title'),
    'search-file-focus-banner': makeEl('search-file-focus-banner'),
    'search-files-nav-filter': makeEl('search-files-nav-filter'),
    'btn-exec-search': makeEl('btn-exec-search'),
  };

  function makeGroupMock(fp) {
    const countEl = makeEl();
    const rowsEl = {
      appended: [],
      insertAdjacentHTML(pos, html) { this.appended.push({ pos, html }); },
    };
    const footerEl = {
      html: '<button>initial</button>',
      removed: false,
      set outerHTML(h) { this.html = h; },
      get outerHTML() { return this.html; },
      remove() { this.removed = true; this.html = ''; },
    };
    const bodyEl = {
      _rowsEl: rowsEl,
      _footerEl: footerEl,
      querySelector(sel) {
        if (sel === '.search-file-group-rows') return this._rowsEl;
        if (sel === '.search-file-group-footer') return this._footerEl.removed ? null : this._footerEl;
        return null;
      },
      insertAdjacentHTML(pos, html) {
        this._footerEl.removed = false;
        this._footerEl.html = html;
      },
    };
    const groupEl = makeEl();
    groupEl.setAttribute('data-file-path', fp);
    groupEl._countEl = countEl;
    groupEl._bodyEl = bodyEl;
    groupEl.querySelector = (sel) => {
      if (sel === '.search-file-group-body') return bodyEl;
      if (sel === '.search-file-group-rows') return rowsEl;
      if (sel === '.search-file-group-count') return countEl;
      return null;
    };
    groupEl.querySelectorAll = () => [];
    return groupEl;
  }

  hitsContainer.querySelectorAll = (sel) => (sel === '.search-file-group' ? hitsContainer.children : []);

  let mode = 'truncated_success';
  let slowDeferred = null;
  const app = {
    archives: [],
    currentViewingArchiveID: 'arc_rec',
    escape(s) { return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); },
    escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
    toastError(msg) { toasts.push(msg); },
    toastInfo() {},
    saveRecentSearch() {},
    async api(url, method, payload, options = {}) {
      if (payload.group_by_file === false) {
        if (mode === 'truncated_success') {
          const hits = Array.from({ length: 50 }, (_, i) => ({
            archive_id: 'arc_rec',
            file_path: 'node1/flood.log',
            line_number: payload.offset + i + 1,
            content: `2026-12-17 12:00:00 [ERROR] timeout #${payload.offset + i + 1}`,
            level: 'ERROR',
          }));
          return {
            ok: true,
            async json() { return { total_hits: 10000, truncated: true, cost_ms: 2, hits }; },
            async text() { return ''; },
          };
        }
        if (mode === 'http_error') {
          return { ok: false, async text() { return 'Worker 检索超时 (504)'; } };
        }
        if (mode === 'superseded_slow') {
          return new Promise((resolve) => { slowDeferred = resolve; });
        }
      }
      return {
        ok: true,
        async json() {
          return {
            total_hits: 10000,
            total_files: 1,
            file_page: 1,
            file_page_size: 20,
            file_sort: 'hits',
            cost_ms: 5,
            file_summaries: [{ file_path: 'node1/flood.log', total_hits: 10000, max_level: 'ERROR', truncated: true }],
            file_groups: [{
              file_path: 'node1/flood.log',
              total_hits: 10000,
              max_level: 'ERROR',
              truncated: true,
              has_more: true,
              hits: Array.from({ length: 10 }, (_, i) => ({
                archive_id: 'arc_rec',
                file_path: 'node1/flood.log',
                line_number: i + 1,
                content: `2026-12-17 12:00:00 [ERROR] timeout #${i + 1}`,
                level: 'ERROR',
              })),
            }],
            hits: [],
            histogram: [],
            extracted_traces: [],
          };
        },
        async text() { return ''; },
      };
    },
  };

  const sandbox = {
    window: { app },
    AbortController,
    document: {
      getElementById(id) { return elements[id] || null; },
      createDocumentFragment() { return { children: [], appendChild(c) { this.children.push(c); } }; },
      createElement() { return makeGroupMock('__tmp__'); },
      addEventListener() {},
    },
    requestAnimationFrame(fn) { fn(); },
    setTimeout,
    clearTimeout,
    console,
  };
  vm.createContext(sandbox);
  vm.runInContext(searchCode, sandbox);

  // Override createElement after load so renderSearchFileGroups builds tracked mock groups
  sandbox.document.createElement = () => makeGroupMock('node1/flood.log');

  await app.doSearch(1, false);
  const groupEl = hitsContainer.children[0];
  assert(groupEl, 'should render flood.log group');

  // Case 1: Truncated parent cache success preserves truncated=true and updates count to 60 / 10,000+
  await app.loadMoreInSearchFile('node1/flood.log');
  const entry = app.searchState.fileGroupsMap.get('node1/flood.log');
  assert.strictEqual(entry.loadedCount, 60, 'loadedCount should become 60');
  assert.strictEqual(entry.truncated, true, 'truncated flag must remain true');
  assert.strictEqual(entry.loading, false, 'loading lock must reset');
  assert(!groupEl._bodyEl._footerEl.html.includes('正在加载'), 'footer must NOT remain stuck on loading');
  assert(groupEl._bodyEl._footerEl.html.includes('剩余 9,940 条'), 'footer should offer next batch (+50 / 9,940)');

  // Case 2: Error response recovers footer button cleanly (never stuck disabled on "⏳ 正在加载...")
  mode = 'http_error';
  await app.loadMoreInSearchFile('node1/flood.log');
  assert.strictEqual(entry.loading, false, 'loading lock must reset on HTTP error');
  assert(toasts.length === 1 && toasts[0].includes('Worker 检索超时'), 'should notify user of load failure');
  assert(!groupEl._bodyEl._footerEl.html.includes('正在加载'), 'footer must NOT stay stuck on 正在加载 after error');
  assert(groupEl._bodyEl._footerEl.html.includes('加载本文件更多'), 'footer retry button must stay clickable');

  // Case 3: Stale loadMore response after search reset / new search is safely ignored
  mode = 'superseded_slow';
  const inflight = app.loadMoreInSearchFile('node1/flood.log');
  assert.strictEqual(entry.loading, true);
  mode = 'truncated_success';
  app.resetArchiveSearchState('arc_rec');
  slowDeferred({
    ok: true,
    async json() { return { total_hits: 99, hits: [{ file_path: 'node1/flood.log', line_number: 61, content: 'stale' }] }; },
  });
  await inflight;
  assert.strictEqual(app.searchState.fileGroupsMap.size, 0, 'stale loadMore response must not pollute reset state');

  console.log('✔ testSearchLoadMoreRecovery passed');
}

// =========================================================================
// Part 2: viewer.js loadFileContent 异常/超时重试、竞态防串行、点文件树路径保留
// =========================================================================
async function testViewerLoadRecoveryAndDotfiles() {
  let bottomSentinelEl = null;
  let topSentinelEl = null;
  let linesContainerEl = null;

  const els = {
    'viewer-content': makeEl('viewer-content'),
    'viewer-panes-container': makeEl('viewer-panes-container'),
    'csv-viewer-wrapper': makeEl('csv-viewer-wrapper'),
    'btn-toggle-csv-view': makeEl('btn-toggle-csv-view'),
    'viewer-search-bar': makeEl('viewer-search-bar'),
    'file-viewer-header': makeEl('file-viewer-header'),
    'viewer-search-view': makeEl('viewer-search-view'),
    'viewer-floating-nav': makeEl('viewer-floating-nav'),
    'btn-viewer-split': makeEl('btn-viewer-split'),
    'viewer-filepath': makeEl('viewer-filepath'),
    'viewer-meta': makeEl('viewer-meta'),
    'viewer-scroll-status': makeEl('viewer-scroll-status'),
    'btn-download-current-file': makeEl('btn-download-current-file'),
    'btn-share-current-file': makeEl('btn-share-current-file'),
    'btn-single-file-ai': makeEl('btn-single-file-ai'),
    'viewer-search-kw': makeEl('viewer-search-kw'),
    'btn-viewer-nav-return': makeEl('btn-viewer-nav-return'),
    'btn-viewer-nav-top': makeEl('btn-viewer-nav-top'),
    'btn-viewer-nav-bottom': makeEl('btn-viewer-nav-bottom'),
    'viewer-search-counter': makeEl('viewer-search-counter'),
    'viewer-filter-input-wrap': makeEl('viewer-filter-input-wrap'),
    'viewer-filter-badge': makeEl('viewer-filter-badge'),
    'viewer-filter-kw': makeEl('viewer-filter-kw'),
    'viewer-search-filter-mode': makeEl('viewer-search-filter-mode'),
    'file-tree-container': makeEl('file-tree-container'),
  };

  Object.defineProperty(els['viewer-content'], 'innerHTML', {
    get() { return ''; },
    set() {
      topSentinelEl = makeEl('v-top-sentinel');
      linesContainerEl = makeEl('v-lines-container');
      bottomSentinelEl = makeEl('v-bottom-sentinel');
      bottomSentinelEl._innerHTML = '正在读取日志文件内容...';
    },
  });

  const apiBehaviors = new Map();
  const recordedLoads = [];
  const abortedSignals = [];

  const app = {
    isInternalIndexFile: () => false,
    escape: (s) => String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    escapeRegex: (s) => String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'),
    csvState: { active: false, rows: [] },
    browserFiles: [],
    chartScripts: [],
    renderViewerTabs() {},
    scrollFileTreeToPath() {},
    checkFileChartRule() {},
    async api(url, method = 'GET', body = null, options = {}) {
      recordedLoads.push({ url, signal: options.signal || null });
      if (options.signal && typeof options.signal.addEventListener === 'function') {
        options.signal.addEventListener('abort', () => abortedSignals.push(url));
      }
      const u = new URL(url, 'http://localhost');
      const p = u.searchParams.get('path');
      const fn = apiBehaviors.get(p);
      if (!fn) {
        return { ok: true, async json() { return { start_line: 1, total_lines: 1, has_more: false, lines: [`line from ${p}`] }; } };
      }
      return fn(options.signal);
    },
  };

  const sandbox = {
    window: { app },
    Intl,
    URL,
    AbortController,
    document: {
      getElementById(id) {
        if (id === 'v-top-sentinel') return topSentinelEl;
        if (id === 'v-lines-container') return linesContainerEl;
        if (id === 'v-bottom-sentinel') return bottomSentinelEl;
        return els[id] || null;
      },
      querySelectorAll() { return []; },
      createDocumentFragment() {
        return {
          children: [],
          appendChild(c) { this.children.push(c); },
        };
      },
      createElement() { return makeEl(); },
      addEventListener() {},
    },
    requestAnimationFrame(fn) { fn(); },
    setTimeout,
    clearTimeout,
    console,
  };
  vm.createContext(sandbox);
  vm.runInContext(viewerCode, sandbox);

  // Case 1: 同步前序逻辑（如 checkFileChartRule）抛错或接口报错时，绝不能卡在“正在读取日志文件内容...”，且可一键重试
  app.checkFileChartRule = () => { throw new Error('boom in chart rule'); };
  await app.loadFileContent('a1', 'node1/sync_err.log', 1024);
  assert(!bottomSentinelEl.innerHTML.includes('正在读取日志文件内容'), 'sync throw must clear loading spinner');
  assert(bottomSentinelEl.innerHTML.includes('读取异常') && bottomSentinelEl.innerHTML.includes('retryLastFileLoad'), 'must render error + retry button');

  app.checkFileChartRule = () => {};
  await app.retryLastFileLoad();
  assert.strictEqual(linesContainerEl.children.length, 1, 'retryLastFileLoad must recover and render file lines');
  assert(bottomSentinelEl.innerHTML.includes('已到达文件尾部'), 'sentinel should transition cleanly after retry');

  // Case 2: 快速从慢文件 A 切到快文件 B，必须中止 A 请求且忽略 A 的延迟返回
  let resolveSlowA = null;
  apiBehaviors.set('node1/slow_a.log', () => new Promise((resolve) => { resolveSlowA = resolve; }));
  const loadA = app.loadFileContent('a1', 'node1/slow_a.log', 2048);
  await new Promise(r => setTimeout(r, 5));
  const loadB = app.loadFileContent('a1', 'node1/fast_b.log', 1024);
  await loadB;
  assert(abortedSignals.some(u => u.includes('slow_a.log')), 'switching files must abort prior in-flight file-content request');
  assert.strictEqual(app.currentViewingFile.relPath, 'node1/fast_b.log');

  resolveSlowA({
    ok: true,
    async json() { return { start_line: 1, total_lines: 3, has_more: false, lines: ['A1', 'A2', 'A3'] }; },
  });
  await loadA;
  assert.strictEqual(app.currentViewingFile.relPath, 'node1/fast_b.log', 'late response from File A must not overwrite File B');
  assert.strictEqual(linesContainerEl.children.length, 1, 'File B lines must remain intact');

  // Case 3: 点文件（如 .env）在目录树中不得丢失前导点，且点击树节点传入原始 file.relative_path
  const files = [
    { relative_path: '.env', size: 120, is_directory: false },
    { relative_path: 'logs/app.log', size: 500, is_directory: false },
  ];
  const root = app.buildFileTree(files);
  assert(root.children['.env'], 'dotfile .env must preserve leading dot in tree');
  assert.strictEqual(root.children['.env'].path, '.env');

  let clickedLoad = null;
  const origLoad = app.loadFileContent.bind(app);
  app.loadFileContent = (arch, relPath, sz) => { clickedLoad = { arch, relPath, sz }; };
  const treeEl = els['file-tree-container'];
  const spacerEl = makeEl();
  const viewportEl = makeEl();
  viewportEl.querySelectorAll = () => [];
  treeEl.querySelector = (sel) => (sel === '.file-tree-virtual-spacer' ? spacerEl : sel === '.file-tree-virtual-viewport' ? viewportEl : null);
  app.expandedDirs = new Set(['logs']);
  app.renderFileTree('a1', files, '');
  const dotRowIdx = app._fileTreeVirtualState.rows.findIndex(r => !r.node.isDirectory && r.node.path === '.env');
  assert(dotRowIdx >= 0, 'dotfile should appear in virtual tree rows');
  const fakeRowEl = makeEl();
  fakeRowEl.setAttribute('data-row-idx', String(dotRowIdx));
  treeEl.trigger('click', {
    target: {
      closest(sel) {
        if (sel === '.btn-tree-download') return null;
        if (sel === '.file-tree-item') return fakeRowEl;
        return null;
      },
    },
    stopPropagation() {},
  });
  assert.deepStrictEqual(clickedLoad, { arch: 'a1', relPath: '.env', sz: 120 }, 'clicking tree item must preserve exact .env relative_path');
  app.loadFileContent = origLoad;

  console.log('✔ testViewerLoadRecoveryAndDotfiles passed');
}

(async () => {
  await testSearchLoadMoreRecovery();
  await testViewerLoadRecoveryAndDotfiles();
  console.log('🎉 All search/viewer loading recovery regression tests passed!');
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
