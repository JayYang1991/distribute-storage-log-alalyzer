const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const filePath = path.resolve(__dirname, '../../internal/web/static/js/modules/search.js');
const code = fs.readFileSync(filePath, 'utf8');

function makeElement(initial = {}) {
  return {
    value: initial.value !== undefined ? initial.value : '',
    checked: initial.checked !== undefined ? initial.checked : false,
    innerHTML: '',
    innerText: '',
    disabled: false,
    style: { display: 'none' },
    appendChild() {},
    scrollTo() {},
  };
}

const elements = {
  'search-archive-select': makeElement({ value: 'arc_1' }),
  'search-keyword': makeElement({ value: 'timeout' }),
  'search-level': makeElement({ value: 'ALL' }),
  'search-filepath': makeElement({ value: '' }),
  'search-is-regex': makeElement({ checked: false }),
  'search-case-sensitive': makeElement({ checked: false }),
  'search-whole-word': makeElement({ checked: false }),
  'search-context-lines': makeElement({ value: '0' }),
  'btn-exec-search': makeElement(),
  'search-results-card': makeElement(),
  'search-hits-container': makeElement(),
  'search-scroll-sentinel': makeElement(),
  'search-cost-badge': makeElement(),
  'search-result-title': makeElement(),
  'search-pagination': makeElement(),
  'search-histogram-card': makeElement(),
  'search-histogram-chart': makeElement(),
  'search-trace-chips': makeElement(),
  'search-trace-list': makeElement(),
  'viewer-search-view': { scrollTop: 900, clientHeight: 400, scrollHeight: 1000 },
};

const apiCalls = [];
const app = {
  archives: [],
  currentViewingArchiveID: 'arc_1',
  escape(s) { return String(s || ''); },
  escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
  toastError(msg) { throw new Error(`unexpected toastError: ${msg}`); },
  toastInfo() {},
  saveRecentSearch() {},
  async api(url, method, payload) {
    apiCalls.push({ url, method, payload });
    const hits = Array.from({ length: 50 }, (_, idx) => ({
      file_path: 'var/log/test.log',
      line_number: (payload.page - 1) * 50 + idx + 1,
      content: `timeout error at line ${idx + 1}`,
      level: 'ERROR',
      timestamp: '2026-11-26 15:00:00',
      context_before: [],
      context_after: [],
    }));
    return {
      ok: true,
      async json() {
        return {
          total_hits: 120,
          cost_ms: 12,
          hits,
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
  document: {
    getElementById(id) {
      return elements[id] || null;
    },
    createDocumentFragment() {
      return { children: [], appendChild(c) { this.children.push(c); } };
    },
    createElement(tag) {
      return { tag, className: '', innerHTML: '' };
    },
  },
  requestAnimationFrame(fn) { fn(); },
  console,
};

vm.createContext(sandbox);
vm.runInContext(code, sandbox);

(async () => {
  // 1. 首次检索：上下文展开选择 "无" (value="0")
  const ok1 = await app.doSearch(1, false);
  assert.strictEqual(ok1, true, 'initial search should succeed');
  assert.strictEqual(apiCalls.length, 1);
  assert.strictEqual(apiCalls[0].payload.context_lines, 0, 'page 1 must send context_lines: 0');
  assert.strictEqual(app.searchState.contextLines, 0, 'searchState.contextLines must preserve 0');

  // 2. 向下滚动触发自动翻页：第 2 页必须继续保持 context_lines: 0，不能回退成 2
  app.handleSearchScroll();
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.strictEqual(apiCalls.length, 2, 'scroll near bottom should trigger page 2 request');
  assert.strictEqual(apiCalls[1].payload.page, 2);
  assert.strictEqual(apiCalls[1].payload.context_lines, 0, 'page 2 auto-pagination must preserve context_lines: 0');

  // 3. 即使控件暂不可见（ctxElem 缺失），zoomHistogram / clearSearchTimeFilter 也应沿用 searchState.contextLines === 0
  const savedCtxElem = elements['search-context-lines'];
  delete elements['search-context-lines'];
  app.zoomHistogram('2026-11-26 15:00:00', '2026-11-26 15:05:00');
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.strictEqual(apiCalls.length, 3);
  assert.strictEqual(apiCalls[2].payload.context_lines, 0, 'zoomHistogram fallback must preserve context_lines: 0');

  app.clearSearchTimeFilter();
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.strictEqual(apiCalls.length, 4);
  assert.strictEqual(apiCalls[3].payload.context_lines, 0, 'clearSearchTimeFilter fallback must preserve context_lines: 0');
  elements['search-context-lines'] = savedCtxElem;

  console.log('PASS: test_search_context_lines_pagination.js');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
