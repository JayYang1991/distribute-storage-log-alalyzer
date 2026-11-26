const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const searchCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/search.js'), 'utf8');
const viewerCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/viewer.js'), 'utf8');

function makeElement(initial = {}) {
  const attrs = new Map();
  return {
    value: initial.value !== undefined ? initial.value : '',
    checked: initial.checked !== undefined ? initial.checked : false,
    disabled: initial.disabled !== undefined ? initial.disabled : false,
    _innerHTML: '',
    get innerHTML() { return this._innerHTML; },
    set innerHTML(v) {
      this._innerHTML = v;
      if (v === '') this.children = [];
    },
    innerText: '',
    title: '',
    className: '',
    dataset: {},
    style: { display: initial.display || 'none' },
    children: [],
    classList: {
      add() {},
      remove() {},
      toggle() {},
      contains() { return false; },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    appendChild(child) {
      if (child && Array.isArray(child.children)) {
        this.children.push(...child.children);
      } else if (child) {
        this.children.push(child);
      }
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    focus() {},
    select() {},
    scrollIntoView() {},
    addEventListener() {},
  };
}

const elements = {
  'search-archive-select': makeElement({ value: 'arc_A' }),
  'search-keyword': makeElement({ value: 'panic' }),
  'search-level': makeElement({ value: 'ALL' }),
  'search-filepath': makeElement({ value: '' }),
  'search-is-regex': makeElement({ checked: false }),
  'search-case-sensitive': makeElement({ checked: false }),
  'search-whole-word': makeElement({ checked: false }),
  'search-compact-mode': makeElement({ checked: true }),
  'search-context-lines': makeElement({ value: '0', disabled: true }),
  'btn-exec-search': makeElement(),
  'search-results-card': makeElement({ display: 'none' }),
  'search-hits-container': makeElement(),
  'search-scroll-sentinel': makeElement(),
  'search-cost-badge': makeElement(),
  'search-result-title': makeElement(),
  'search-pagination': makeElement(),
  'search-histogram-card': makeElement(),
  'search-histogram-chart': makeElement(),
  'search-histogram-filter-bar': makeElement(),
  'search-histogram-filter-text': makeElement(),
  'search-trace-chips': makeElement(),
  'search-trace-list': makeElement(),
  'file-browser-title': makeElement(),
  'viewer-filepath': makeElement(),
  'viewer-content': makeElement(),
  'viewer-meta': makeElement(),
  'btn-download-current-file': makeElement(),
  'btn-share-current-file': makeElement(),
  'btn-single-file-ai': makeElement(),
  'viewer-scroll-status': makeElement(),
  'btn-toggle-csv-view': makeElement(),
  'csv-viewer-wrapper': makeElement(),
  'viewer-search-bar': makeElement(),
  'viewer-search-view': makeElement(),
  'browser-tree-filter': makeElement(),
  'browser-file-count': makeElement(),
  'file-tree-container': makeElement(),
  'viewer-tabs-scroll': makeElement(),
  'viewer-tabs-bar': makeElement(),
  'btn-return-diagnosis': makeElement(),
  'btn-return-single-ai': makeElement(),
  'modal-file-browser': makeElement(),
};

const app = {
  archives: [
    { id: 'arc_A', filename: 'cluster-A.tar.gz', category: 'Ceph' },
    { id: 'arc_B', filename: 'cluster-B.tar.gz', category: 'Ceph' },
  ],
  escape(s) { return String(s || ''); },
  escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
  isInternalIndexFile() { return false; },
  openModal() {},
  updateTabScrollButtons() {},
  renderFileTree() {},
  toastError(msg) { throw new Error(`unexpected toastError: ${msg}`); },
  toastInfo() {},
  saveRecentSearch() {},
  async api(url, method, payload) {
    if (url.endsWith('/files')) {
      return {
        ok: true,
        async json() { return [{ relative_path: 'var/log/osd.log', is_directory: false, size: 100 }]; },
        async text() { return ''; },
      };
    }
    if (url === '/api/search') {
      return {
        ok: true,
        async json() {
          return {
            total_hits: 1,
            cost_ms: 5,
            hits: [
              {
                archive_id: payload.archive_id,
                file_path: 'var/log/osd.log',
                line_number: 12,
                content: 'FATAL panic on arc_A',
                level: 'FATAL',
                timestamp: '2026-11-26 20:00:00',
                context_before: [],
                context_after: [],
              },
            ],
            histogram: [{ time_bucket: '2026-11-26 20:00', count: 1, levels: { FATAL: 1 } }],
            extracted_traces: ['trace-aaa'],
          };
        },
        async text() { return ''; },
      };
    }
    return { ok: false, async text() { return 'not found'; } };
  },
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) { return elements[id] || null; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    createDocumentFragment() { return { children: [], appendChild(c) { this.children.push(c); } }; },
    createElement() { return makeElement(); },
  },
  localStorage: { getItem() { return null; } },
  requestAnimationFrame(fn) { fn(); },
  setTimeout(fn) { fn(); return 0; },
  alert(msg) { throw new Error(`alert: ${msg}`); },
  console,
};

vm.createContext(sandbox);
vm.runInContext(searchCode, sandbox);
vm.runInContext(viewerCode, sandbox);

(async () => {
  // 1. 打开日志包 A 并执行全包检索
  await app.viewFiles('arc_A');
  elements['search-keyword'].value = 'panic';
  await app.doSearch(1, false);

  assert.strictEqual(elements['search-results-card'].style.display, 'block', 'results card must be visible after search on arc_A');
  assert.strictEqual(elements['search-hits-container'].children.length, 1, 'hits container must have arc_A results');
  assert.strictEqual(app.searchState.archiveID, 'arc_A');
  assert.strictEqual(app.searchState.totalHits, 1);

  // 2. 切换到日志包 B 的“文件浏览”：不能残留上一次 arc_A 的检索结果、直方图或关键词
  await app.viewFiles('arc_B');

  assert.strictEqual(elements['search-results-card'].style.display, 'none', 'results card must be hidden when opening another archive');
  assert.strictEqual(elements['search-hits-container'].children.length, 0, 'stale hits from arc_A must be cleared');
  assert.strictEqual(elements['search-histogram-card'].style.display, 'none', 'stale histogram must be hidden');
  assert.strictEqual(elements['search-trace-chips'].style.display, 'none', 'stale trace chips must be hidden');
  assert.strictEqual(elements['search-keyword'].value, '', 'stale keyword input must be cleared');
  assert.strictEqual(app.searchState.archiveID, 'arc_B', 'searchState.archiveID must update to arc_B');
  assert.strictEqual(app.searchState.totalHits, 0, 'searchState.totalHits must reset to 0');
  assert.strictEqual(app.activeFormSnapshot, null, 'activeFormSnapshot must reset');

  console.log('✔ test_search_reset_on_archive_switch.js passed');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
