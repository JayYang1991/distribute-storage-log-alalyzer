const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/index.html'), 'utf8');
const styleCss = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/css/style.css'), 'utf8');
const viewerCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/viewer.js'), 'utf8');
const searchCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/search.js'), 'utf8');

// 1. HTML & CSS 结构验证：单行紧凑命令栏 + 独立滚动区 + 引导空态 + 扁平结果区
assert.ok(indexHtml.includes('id="file-viewer-header"'), 'file-viewer-header id must exist');
assert.ok(indexHtml.includes('class="viewer-search-layout"'), 'viewer-search-layout must exist');
assert.ok(indexHtml.includes('class="viewer-search-command-row"'), 'viewer-search-command-row must exist');
assert.ok(indexHtml.includes('id="search-results-region"'), 'search-results-region must exist');
assert.ok(indexHtml.includes('id="search-empty-state"'), 'search-empty-state must exist');
assert.ok(indexHtml.includes('id="btn-toggle-search-histogram"'), 'histogram toggle button must exist');
assert.ok(indexHtml.includes('id="search-options-popover"'), 'search options popover must exist');
assert.ok(indexHtml.includes('id="btn-search-quick-presets"'), 'quick presets button must exist');
assert.ok(indexHtml.includes('id="search-quick-popover"'), 'quick presets popover must exist');
assert.ok(indexHtml.includes('id="btn-clear-search-keyword"'), 'clear keyword button must exist');
assert.ok(indexHtml.includes('id="search-empty-presets"'), 'search-empty-presets must exist');
assert.ok(indexHtml.includes('id="search-floating-nav"'), 'search-floating-nav must exist');
assert.ok(styleCss.includes('.viewer-search-layout'), 'CSS must define .viewer-search-layout');
assert.ok(styleCss.includes('.search-results-region'), 'CSS must define .search-results-region');

function makeElement(initial = {}) {
  const attrs = new Map();
  return {
    value: initial.value !== undefined ? initial.value : '',
    checked: initial.checked !== undefined ? initial.checked : false,
    disabled: initial.disabled !== undefined ? initial.disabled : false,
    innerHTML: '',
    innerText: '',
    title: '',
    className: '',
    dataset: {},
    style: { display: initial.display || 'none' },
    scrollTop: initial.scrollTop || 0,
    clientHeight: initial.clientHeight || 400,
    scrollHeight: initial.scrollHeight || 1000,
    classList: {
      add() {},
      remove() {},
      toggle() { return false; },
      contains() { return false; },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    appendChild() {},
    querySelectorAll() { return []; },
    querySelector() { return null; },
    focus() {},
    select() {},
    scrollIntoView() {},
    addEventListener() {},
  };
}

const elements = {
  'file-viewer-header': makeElement({ display: 'flex' }),
  'viewer-panes-container': makeElement({ display: 'flex' }),
  'viewer-search-view': makeElement({ display: 'none' }),
  'viewer-content': makeElement({ display: 'flex' }),
  'csv-viewer-wrapper': makeElement({ display: 'none' }),
  'viewer-search-bar': makeElement({ display: 'flex' }),
  'viewer-filepath': makeElement(),
  'viewer-meta': makeElement(),
  'btn-toggle-csv-view': makeElement(),
  'btn-view-file-chart': makeElement(),
  'btn-download-current-file': makeElement(),
  'viewer-scroll-status': makeElement(),
  'btn-share-current-file': makeElement(),
  'btn-single-file-ai': makeElement(),
  'viewer-floating-nav': makeElement(),
  'btn-viewer-split': makeElement(),
  'viewer-filter-status-banner': makeElement(),
  'viewer-tabs-scroll': makeElement(),
  'viewer-tabs-bar': makeElement(),
  'search-archive-select': makeElement({ value: 'arc_1' }),
  'search-keyword': makeElement({ value: 'ERROR' }),
  'search-filepath': makeElement({ value: '' }),
  'search-level': makeElement({ value: 'ALL' }),
  'search-is-regex': makeElement({ checked: false }),
  'search-case-sensitive': makeElement({ checked: false }),
  'search-whole-word': makeElement({ checked: false }),
  'search-compact-mode': makeElement({ checked: true }),
  'search-context-lines': makeElement({ value: '0', disabled: true }),
  'btn-exec-search': makeElement(),
  'search-empty-state': makeElement({ display: 'flex' }),
  'search-empty-presets': makeElement(),
  'search-quick-popover': makeElement({ display: 'none' }),
  'btn-clear-search-keyword': makeElement({ display: 'none' }),
  'search-results-card': makeElement({ display: 'none' }),
  'search-results-region': makeElement({ scrollTop: 700, clientHeight: 400, scrollHeight: 1000 }),
  'search-floating-nav': makeElement({ display: 'none' }),
  'btn-search-float-top': makeElement(),
  'btn-search-float-bottom': makeElement(),
  'search-options-popover': makeElement({ display: 'none' }),
  'search-hits-container': makeElement(),
  'search-scroll-sentinel': makeElement(),
  'search-cost-badge': makeElement(),
  'search-result-title': makeElement(),
  'search-pagination': makeElement(),
  'search-histogram-card': makeElement({ display: 'none' }),
  'btn-toggle-search-histogram': makeElement({ display: 'none' }),
  'search-histogram-chart': makeElement(),
  'search-histogram-filter-bar': makeElement(),
  'search-histogram-filter-text': makeElement(),
  'search-trace-chips': makeElement(),
  'search-trace-list': makeElement(),
};

const storage = new Map();
const app = {
  archives: [{ id: 'arc_1', filename: 'cluster.tar.gz' }],
  openedTabs: [{ archiveID: 'arc_1', relPath: 'var/log/osd.log', size: 1024 }],
  currentViewingArchiveID: 'arc_1',
  currentViewingFile: { archiveID: 'arc_1', relPath: 'var/log/osd.log' },
  escape(s) { return String(s || ''); },
  escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
  updateTabScrollButtons() {},
  saveRecentSearch() {},
  toastError(msg) { throw new Error(`unexpected toastError: ${msg}`); },
  async api(url) {
    if (url === '/api/search') {
      return {
        ok: true,
        async json() {
          return {
            cost_ms: 12,
            total_hits: 80,
            hits: [
              { file_path: 'var/log/osd.log', line_number: 10, content: 'ERROR osd.1 down', level: 'ERROR' },
            ],
            histogram: [
              { timestamp: '2026-11-27 09:00:00', total_count: 10, fatal_count: 0, error_count: 10, warn_count: 0, info_count: 0 },
            ],
            extracted_traces: [],
          };
        },
        async text() { return ''; },
      };
    }
    throw new Error(`unexpected api url: ${url}`);
  },
};

const sandbox = {
  window: { app, addEventListener() {}, dispatchEvent() {} },
  document: {
    getElementById(id) { return elements[id] || null; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    createDocumentFragment() { return { appendChild() {} }; },
    createElement() { return makeElement(); },
    addEventListener() {},
  },
  localStorage: {
    getItem(k) { return storage.has(k) ? storage.get(k) : null; },
    setItem(k, v) { storage.set(k, String(v)); },
  },
  setTimeout(fn) { fn(); return 0; },
  requestAnimationFrame(fn) { fn(); },
  Event: function Event(name) { this.type = name; },
  console,
};

vm.createContext(sandbox);
vm.runInContext(viewerCode, sandbox);
vm.runInContext(searchCode, sandbox);

(async () => {
  // 2. 切换至全包检索 Tab 时隐藏冗余 file-viewer-header 与空的 viewer-panes-container，切回文件 Tab 时恢复
  app.switchToArchiveSearchTab();
  assert.strictEqual(elements['file-viewer-header'].style.display, 'none', 'file-viewer-header must be hidden in archive search tab');
  assert.strictEqual(elements['viewer-panes-container'].style.display, 'none', 'viewer-panes-container must be hidden in archive search tab to avoid blank space above search');
  assert.strictEqual(elements['viewer-search-view'].style.display, 'block', 'viewer-search-view must be block');

  app.switchToTab(0);
  assert.strictEqual(elements['file-viewer-header'].style.display, 'flex', 'file-viewer-header must be restored when switching back to file tab');
  assert.strictEqual(elements['viewer-panes-container'].style.display, 'flex', 'viewer-panes-container must be restored when switching back to file tab');

  // 3. 执行全包检索：隐藏引导空态、展示结果与可折叠直方图
  app.switchToArchiveSearchTab();
  const ok = await app.doSearch(1, false);
  assert.strictEqual(ok, true);
  assert.strictEqual(elements['search-empty-state'].style.display, 'none', 'empty state must hide after search');
  assert.strictEqual(elements['search-results-card'].style.display, 'block', 'results card must show after search');
  assert.strictEqual(elements['search-histogram-card'].style.display, 'block', 'histogram should be visible by default');
  assert.strictEqual(elements['btn-toggle-search-histogram'].style.display, 'inline-flex', 'histogram toggle button must be visible');

  // 4. 折叠直方图应持久化状态
  app.toggleSearchHistogram();
  assert.strictEqual(elements['search-histogram-card'].style.display, 'none', 'histogram should collapse on toggle');
  assert.strictEqual(storage.get('searchHistogramCollapsed'), '1', 'collapsed state should persist');

  // 5. 独立滚动区域触底加载下一页
  let nextPageCalled = false;
  app.loadNextSearchPage = () => { nextPageCalled = true; };
  app.handleSearchScroll();
  assert.strictEqual(nextPageCalled, true, 'handleSearchScroll must trigger pagination from #search-results-region');

  // 6. 重置检索状态应恢复引导空态
  app.resetArchiveSearchState('arc_1');
  assert.strictEqual(elements['search-empty-state'].style.display, 'flex', 'empty state must restore on reset');
  assert.strictEqual(elements['search-results-card'].style.display, 'none', 'results card must hide on reset');

  // 7. 预设浮层、清空按钮与零结果兜底联动
  app.recentSearches = ['osd down'];
  app.toggleSearchQuickPopover();
  assert.strictEqual(elements['search-quick-popover'].style.display, 'flex', 'quick popover must open');
  assert.ok(elements['search-quick-popover'].innerHTML.includes('ERROR | FATAL'), 'quick popover must render presets');
  assert.ok(elements['search-quick-popover'].innerHTML.includes('osd down'), 'quick popover must render recent searches');

  app.onSearchKeywordInput('timeout');
  assert.strictEqual(elements['btn-clear-search-keyword'].style.display, 'inline-flex', 'clear button must show when keyword non-empty');
  app.clearAndResetArchiveSearch();
  assert.strictEqual(elements['btn-clear-search-keyword'].style.display, 'none', 'clear button must hide after reset');
  assert.strictEqual(elements['search-empty-state'].style.display, 'flex', 'empty state must restore after clearAndResetArchiveSearch');

  app.renderSearchHits([], 'notfound', false, false, false, false);
  assert.ok(elements['search-hits-container'].innerHTML.includes('search-preset-chip'), 'zero-hits view must offer quick presets');

  // 8. 定位原文跳转回归看护：即使 #search-archive-select 为空，也必须从 searchState/currentViewingArchiveID 兜底注入 jumpAttrs，且 loadFileContent 必须取消 isArchiveSearchTabActive
  elements['search-archive-select'].value = '';
  app.searchState = { archiveID: 'arc_1' };
  app.currentViewingArchiveID = 'arc_1';
  let renderedGroupEl = null;
  const origCreateElement = sandbox.document.createElement;
  sandbox.document.createElement = (tag) => {
    const el = origCreateElement(tag);
    el.querySelector = () => null;
    return el;
  };
  elements['search-hits-container'].appendChild = (frag) => {
    if (frag && frag._children && frag._children[0]) renderedGroupEl = frag._children[0];
  };
  sandbox.document.createDocumentFragment = () => {
    const frag = { _children: [], appendChild(c) { this._children.push(c); } };
    return frag;
  };
  app.renderSearchHits(
    [{ file_path: 'var/log/osd.log', line_number: 42, content: 'ERROR osd.1 down', level: 'ERROR' }],
    'ERROR', false, false, false, false
  );
  assert.ok(renderedGroupEl && renderedGroupEl.innerHTML.includes('data-arch="arc_1"'), 'jumpAttrs must include data-arch fallback');
  assert.ok(renderedGroupEl.innerHTML.includes('openViewerAndJump'), 'jumpAttrs must bind openViewerAndJump');

  app.isArchiveSearchTabActive = true;
  app.csvState = { active: false };
  app.checkFileChartRule = () => {};
  app.updateViewerStatusUI = () => {};
  app.applyViewerSearchHighlights = () => {};
  app.jumpToMatchLine = () => {};
  app.api = async () => ({
    ok: true,
    async json() { return { lines: ['ERROR osd.1 down'], total_lines: 1, start_line: 1 }; },
    async text() { return ''; },
  });
  await app.loadFileContent('arc_1', 'var/log/osd.log', 100, 42, 'ERROR');
  assert.strictEqual(app.isArchiveSearchTabActive, false, 'loadFileContent must deactivate search tab so target file tab activates');

  // 9. 智能悬浮导航胶囊显隐与顶部/底部禁用状态
  elements['search-results-card'].style.display = 'block';
  elements['search-results-region'].scrollHeight = 1200;
  elements['search-results-region'].clientHeight = 400;
  elements['search-results-region'].scrollTop = 0;
  app.updateSearchFloatingNav();
  assert.strictEqual(elements['search-floating-nav'].style.display, 'inline-flex', 'floating nav must show when results overflow');
  assert.strictEqual(elements['btn-search-float-top'].disabled, true, 'top button disabled at top');
  assert.strictEqual(elements['btn-search-float-bottom'].disabled, false, 'bottom button enabled at top');

  elements['search-results-region'].scrollTop = 400;
  app.updateSearchFloatingNav();
  assert.strictEqual(elements['btn-search-float-top'].disabled, false, 'top button enabled in middle');
  assert.strictEqual(elements['btn-search-float-bottom'].disabled, false, 'bottom button enabled in middle');

  elements['search-results-region'].scrollTop = 780;
  app.updateSearchFloatingNav();
  assert.strictEqual(elements['btn-search-float-bottom'].disabled, true, 'bottom button disabled near bottom');

  console.log('PASS: test_search_compact_layout_mental_model.js');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
