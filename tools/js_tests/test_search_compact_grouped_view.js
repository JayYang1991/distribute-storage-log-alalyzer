const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const searchJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/search.js');
const indexHtmlPath = path.resolve(__dirname, '../../internal/web/static/index.html');
const styleCssPath = path.resolve(__dirname, '../../internal/web/static/css/style.css');

const searchCode = fs.readFileSync(searchJsPath, 'utf8');
const indexHtml = fs.readFileSync(indexHtmlPath, 'utf8');
const styleCss = fs.readFileSync(styleCssPath, 'utf8');

// 1. 验证 index.html 与 style.css 默认紧凑模式与禁用上下文展开
assert.ok(indexHtml.includes('id="search-compact-mode" checked'), 'search-compact-mode must be checked by default');
assert.ok(indexHtml.includes('id="search-context-lines"'), 'search-context-lines must exist');
assert.match(indexHtml, /id="search-context-lines"[^>]*disabled/, 'search-context-lines must be disabled by default in compact mode');
assert.ok(indexHtml.includes('<option value="0" selected>无</option>'), 'default context option must be 0 (无)');
assert.ok(styleCss.includes('.search-file-group'), 'CSS must define .search-file-group');
assert.ok(styleCss.includes('.search-hit-row.compact'), 'CSS must define .search-hit-row.compact');
assert.ok(styleCss.includes('.search-hit-row.with-context'), 'CSS must define .search-hit-row.with-context');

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
    style: { display: initial.display || 'none' },
    children: [],
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    appendChild(child) {
      if (child && Array.isArray(child.children)) {
        this.children.push(...child.children);
      } else if (child) {
        this.children.push(child);
      }
    },
    querySelectorAll(sel) {
      if (sel === '.search-file-group') {
        return this.children.filter(c => c.className === 'search-file-group');
      }
      return [];
    },
    querySelector(sel) {
      if (sel === '.search-file-group-body') {
        if (!this._bodyEl) {
          this._bodyEl = {
            appended: [],
            insertAdjacentHTML(_pos, html) { this.appended.push(html); },
          };
        }
        return this._bodyEl;
      }
      if (sel === '.search-file-group-count') {
        if (!this._countEl) {
          const countAttrs = new Map([['data-count', '2']]);
          this._countEl = {
            innerText: '2 条',
            getAttribute(k) { return countAttrs.get(k) || null; },
            setAttribute(k, v) { countAttrs.set(k, String(v)); },
          };
        }
        return this._countEl;
      }
      return null;
    },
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
  'search-trace-chips': makeElement(),
  'search-trace-list': makeElement(),
};

const apiCalls = [];
const app = {
  archives: [],
  currentViewingArchiveID: 'arc_1',
  escape(s) { return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;'); },
  escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
  toastError(msg) { throw new Error(`unexpected toastError: ${msg}`); },
  toastInfo() {},
  saveRecentSearch() {},
  async api(url, method, payload) {
    apiCalls.push({ url, method, payload });
    return {
      ok: true,
      async json() {
        return {
          total_hits: 3,
          cost_ms: 8,
          hits: [
            {
              file_path: 'node1/osd.log',
              line_number: 10,
              content: 'ERROR timeout on osd.1',
              level: 'ERROR',
              timestamp: '2026-11-26 19:00:00',
              context_before: payload.context_lines > 0 ? ['prev line'] : [],
              context_after: payload.context_lines > 0 ? ['next line'] : [],
            },
            {
              file_path: 'node1/osd.log',
              line_number: 25,
              content: 'WARN timeout retry on osd.1',
              level: 'WARN',
              timestamp: '2026-11-26 19:00:01',
              context_before: [],
              context_after: [],
            },
            {
              file_path: 'node2/mon.log',
              line_number: 88,
              content: 'ERROR mon heartbeat timeout',
              level: 'ERROR',
              timestamp: '2026-11-26 19:00:02',
              context_before: [],
              context_after: [],
            },
          ],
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
    getElementById(id) { return elements[id] || null; },
    createDocumentFragment() { return { children: [], appendChild(c) { this.children.push(c); } }; },
    createElement() { return makeElement(); },
  },
  requestAnimationFrame(fn) { fn(); },
  console,
};

vm.createContext(sandbox);
vm.runInContext(searchCode, sandbox);

(async () => {
  // 2. 紧凑模式下，即使外部把 select value 改为 5，doSearch 也必须强制 context_lines: 0 并禁用下拉框
  elements['search-context-lines'].value = '5';
  await app.doSearch(1, false);
  assert.strictEqual(apiCalls[0].payload.context_lines, 0, 'compact mode must force context_lines: 0');
  assert.strictEqual(elements['search-context-lines'].value, '0', 'select value must be forced back to 0');
  assert.strictEqual(elements['search-context-lines'].disabled, true, 'select must remain disabled in compact mode');

  // 验证按文件分组：3 条命中来自 2 个文件 -> 仅 2 个 .search-file-group，且为紧凑单行
  const container = elements['search-hits-container'];
  assert.strictEqual(container.children.length, 2, '3 hits from 2 files should render 2 file groups');
  assert.ok(container.children[0].innerHTML.includes('search-hit-row compact'), 'compact hits must use .search-hit-row.compact');
  assert.ok(!container.children[0].innerHTML.includes('search-hit-row with-context'), 'no context lines in compact mode');

  // 3. 切换至非紧凑模式：允许选择上下文行数并自动重新检索，自适应渲染上下文块
  app.onSearchCompactModeChange(false);
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.strictEqual(elements['search-context-lines'].disabled, false, 'non-compact mode must enable context select');
  assert.strictEqual(elements['search-context-lines'].value, '2', 'switching out of compact mode restores 2 lines');
  assert.strictEqual(apiCalls[1].payload.context_lines, 2, 'non-compact search sends context_lines: 2');
  assert.ok(container.children[0].innerHTML.includes('search-hit-row with-context'), 'hits with context must render .with-context block');
  assert.ok(container.children[0].innerHTML.includes('search-hit-row compact'), 'hits without context inside group stay compact');

  // 4. 无限滚动 append=true 时，同文件命中合并进已有分组并累加计数
  app.renderSearchHits([
    {
      file_path: 'node1/osd.log',
      line_number: 99,
      content: 'ERROR second page timeout',
      level: 'ERROR',
      timestamp: '2026-11-26 19:01:00',
      context_before: [],
      context_after: [],
    },
  ], 'timeout', false, false, false, true);
  assert.strictEqual(container.children.length, 2, 'append hit for existing file must merge into existing file group');
  assert.strictEqual(container.children[0]._bodyEl.appended.length, 1, 'existing group body must receive appended row');
  assert.strictEqual(container.children[0]._countEl.innerText, '3 条', 'file group count must increment from 2 to 3');

  // 5. 切回紧凑模式：强制置为无 (0) 并禁用下拉框
  app.onSearchCompactModeChange(true);
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.strictEqual(elements['search-context-lines'].value, '0');
  assert.strictEqual(elements['search-context-lines'].disabled, true);
  assert.strictEqual(apiCalls[2].payload.context_lines, 0);

  console.log('✔ test_search_compact_grouped_view.js passed');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
