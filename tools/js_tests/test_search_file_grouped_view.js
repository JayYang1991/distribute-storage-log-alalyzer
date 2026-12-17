const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const searchJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/search.js');
const searchCode = fs.readFileSync(searchJsPath, 'utf8');

class MockClassList {
  constructor(initial = []) {
    this._set = new Set(initial);
  }
  add(c) { this._set.add(c); }
  remove(c) { this._set.delete(c); }
  contains(c) { return this._set.has(c); }
  toggle(c) {
    if (this._set.has(c)) { this._set.delete(c); return false; }
    this._set.add(c);
    return true;
  }
}

function makeElement(initial = {}) {
  const attrs = new Map();
  const el = {
    value: initial.value !== undefined ? initial.value : '',
    checked: initial.checked !== undefined ? initial.checked : false,
    disabled: initial.disabled !== undefined ? initial.disabled : false,
    _innerHTML: '',
    innerText: '',
    className: initial.className || '',
    classList: new MockClassList(),
    style: { display: initial.display || 'none' },
    children: [],
    scrolledIntoView: false,
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    scrollIntoView() { this.scrolledIntoView = true; },
    scrollTo() {},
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
      if (!el._bodyEl) {
        el._bodyEl = {
          _footerOuterHTML: null,
          _rowsEl: {
            appended: [],
            insertAdjacentHTML(_pos, html) { this.appended.push(html); },
          },
          insertAdjacentHTML(_pos, html) { this._rowsEl.appended.push(html); },
          querySelector(sub) {
            if (sub === '.search-file-group-rows') return el._bodyEl._rowsEl;
            if (sub === '.search-file-group-footer') {
              return {
                set outerHTML(v) { el._bodyEl._footerOuterHTML = v; },
                remove() { el._bodyEl._footerOuterHTML = ''; },
              };
            }
            return null;
          },
        };
      }
      if (sel === '.search-file-group-body') {
        return el._bodyEl;
      }
      if (sel === '.search-file-group-rows') {
        return el._bodyEl._rowsEl;
      }
      if (sel === '.search-file-group-count') {
        if (!el._countEl) {
          const ca = new Map([['data-count', '10']]);
          el._countEl = {
            innerText: '',
            getAttribute(k) { return ca.get(k) || null; },
            setAttribute(k, v) { ca.set(k, String(v)); },
          };
        }
        return el._countEl;
      }
      return null;
    },
  };
  Object.defineProperty(el, 'innerHTML', {
    get() { return el._innerHTML; },
    set(v) {
      el._innerHTML = String(v || '');
      if (el._innerHTML === '') el.children = [];
    },
  });
  return el;
}

const elements = {
  'search-archive-select': makeElement({ value: 'arc_big' }),
  'search-keyword': makeElement({ value: 'timeout' }),
  'search-level': makeElement({ value: 'ALL' }),
  'search-filepath': makeElement({ value: '' }),
  'search-is-regex': makeElement({ checked: false }),
  'search-case-sensitive': makeElement({ checked: false }),
  'search-whole-word': makeElement({ checked: false }),
  'search-compact-mode': makeElement({ checked: true }),
  'search-context-lines': makeElement({ value: '0', disabled: true }),
  'btn-exec-search': makeElement(),
  'search-empty-state': makeElement({ display: 'flex' }),
  'search-results-card': makeElement({ display: 'none' }),
  'search-group-toolbar': makeElement({ display: 'none' }),
  'search-file-sort': makeElement({ value: 'severity' }),
  'search-files-nav': makeElement({ display: 'none' }),
  'search-file-focus-banner': makeElement({ display: 'none' }),
  'search-files-nav-title': makeElement(),
  'search-files-nav-filter': makeElement(),
  'search-files-nav-list': makeElement(),
  'search-hits-container': makeElement(),
  'search-scroll-sentinel': makeElement(),
  'search-cost-badge': makeElement(),
  'search-result-title': makeElement(),
  'search-pagination': makeElement(),
  'search-histogram-card': makeElement(),
  'search-histogram-chart': makeElement(),
  'search-trace-chips': makeElement(),
  'search-trace-list': makeElement(),
  'search-results-region': makeElement(),
  'search-floating-nav': makeElement(),
};

function makeHits(fp, startLine, count, level = 'WARN') {
  return Array.from({ length: count }, (_, i) => ({
    file_path: fp,
    line_number: startLine + i,
    content: `${level} timeout seq=${startLine + i}`,
    level,
    timestamp: '2026-12-17 12:00:00',
    context_before: [],
    context_after: [],
  }));
}

const apiCalls = [];
const app = {
  archives: [],
  currentViewingArchiveID: 'arc_big',
  escape(s) { return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); },
  escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
  toastError(msg) { throw new Error(`unexpected toastError: ${msg}`); },
  toastInfo() {},
  saveRecentSearch() {},
  async api(url, method, payload) {
    apiCalls.push({ url, method, payload });
    // 1. 单文件内展开更多 (offset=10, exact_file_paths=true, group_by_file=false)
    if (payload.group_by_file === false && payload.exact_file_paths && payload.file_paths?.[0] === 'node1/a_noisy.log') {
      return {
        ok: true,
        async json() {
          return {
            total_hits: 3200,
            cost_ms: 2,
            hits: makeHits('node1/a_noisy.log', payload.offset + 1, 50, 'WARN'),
          };
        },
        async text() { return ''; },
      };
    }
    // 2. 单文件聚焦
    if (payload.exact_file_paths && payload.file_paths?.[0] === 'node3/c_tail.log') {
      return {
        ok: true,
        async json() {
          return {
            total_hits: 25,
            total_files: 1,
            file_page: 1,
            file_page_size: 20,
            file_sort: payload.file_sort || 'severity',
            cost_ms: 3,
            file_summaries: [{ file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO' }],
            file_groups: [{ file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO', hits: makeHits('node3/c_tail.log', 1, 25, 'INFO'), has_more: false }],
            hits: [],
            histogram: [],
            extracted_traces: [],
          };
        },
        async text() { return ''; },
      };
    }
    // 3. 文件分页 page 2
    if (payload.file_page === 2) {
      return {
        ok: true,
        async json() {
          return {
            total_hits: 3240,
            total_files: 3,
            file_page: 2,
            file_page_size: 2,
            file_sort: payload.file_sort || 'severity',
            cost_ms: 2,
            file_summaries: [
              { file_path: 'node2/b_critical.log', total_hits: 15, max_level: 'ERROR' },
              { file_path: 'node1/a_noisy.log', total_hits: 3200, max_level: 'WARN' },
              { file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO' },
            ],
            file_groups: [
              { file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO', hits: makeHits('node3/c_tail.log', 1, 10, 'INFO'), has_more: true },
            ],
            hits: [],
            histogram: [],
            extracted_traces: [],
          };
        },
        async text() { return ''; },
      };
    }
    // 4. 默认第 1 页全包分组返回
    return {
      ok: true,
      async json() {
        const summaries = payload.file_sort === 'hits'
          ? [
              { file_path: 'node1/a_noisy.log', total_hits: 3200, max_level: 'WARN' },
              { file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO' },
              { file_path: 'node2/b_critical.log', total_hits: 15, max_level: 'ERROR' },
            ]
          : [
              { file_path: 'node2/b_critical.log', total_hits: 15, max_level: 'ERROR' },
              { file_path: 'node1/a_noisy.log', total_hits: 3200, max_level: 'WARN' },
              { file_path: 'node3/c_tail.log', total_hits: 25, max_level: 'INFO' },
            ];
        return {
          total_hits: 3240,
          total_files: 3,
          file_page: 1,
          file_page_size: 2,
          file_sort: payload.file_sort || 'severity',
          cost_ms: 9,
          file_summaries: summaries,
          file_groups: summaries.slice(0, 2).map(s => ({
            file_path: s.file_path,
            total_hits: s.total_hits,
            max_level: s.max_level,
            hits: makeHits(s.file_path, 1, 10, s.max_level),
            has_more: s.total_hits > 10,
          })),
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
  document: {
    getElementById(id) { return elements[id] || null; },
    createDocumentFragment() { return { children: [], appendChild(c) { this.children.push(c); } }; },
    createElement() { return makeElement(); },
    addEventListener() {},
  },
  requestAnimationFrame(fn) { fn(); },
  setTimeout,
  clearTimeout,
  console,
};

vm.createContext(sandbox);
vm.runInContext(searchCode, sandbox);

(async () => {
  console.log('🚀 开始全包检索两级文件分组与文件内独立翻页测试...');

  await app.doSearch(1, false);
  assert.equal(apiCalls[0].payload.group_by_file, true, '默认检索应开启 group_by_file');
  assert.equal(apiCalls[0].payload.per_file_preview, 10, '默认每文件首屏预览 10 条');
  assert.equal(app.searchState.groupedMode, true);
  assert.equal(app.searchState.totalFiles, 3);
  assert.equal(elements['search-group-toolbar'].style.display, 'flex', '分组操作栏应展示');
  assert.equal(elements['search-files-nav'].style.display, 'flex', '命中文件导航栏应展示');

  // 1. 即使 a_noisy.log 命中 3,200 条，首屏同时呈现全部 3 个文件导航与前 2 个文件分组
  assert(elements['search-files-nav-list'].innerHTML.includes('node3/c_tail.log'), '命中文件导航必须立刻可见所有 3 个命中文件');
  const hitsContainer = elements['search-hits-container'];
  assert.equal(hitsContainer.children.length, 2, '第 1 页文件分组应渲染 b_critical.log 与 a_noisy.log');
  assert.equal(hitsContainer.children[0].getAttribute('data-file-path'), 'node2/b_critical.log', '严重度优先排序应将 ERROR 文件置顶');
  assert.equal(hitsContainer.children[1].getAttribute('data-file-path'), 'node1/a_noisy.log');

  // 2. 一键折叠/展开所有分组
  app.setAllSearchGroupsCollapsed(true);
  assert.equal(hitsContainer.children[0].classList.contains('collapsed'), true);
  assert.equal(hitsContainer.children[1].classList.contains('collapsed'), true);
  app.setAllSearchGroupsCollapsed(false);
  assert.equal(hitsContainer.children[0].classList.contains('collapsed'), false);

  // 3. 在 a_noisy.log 内独立点击加载更多：应传 offset=10, page_size=50, exact_file_paths=true
  await app.loadMoreInSearchFile('node1/a_noisy.log');
  const moreCall = apiCalls[apiCalls.length - 1];
  assert.equal(moreCall.payload.group_by_file, false);
  assert.equal(moreCall.payload.exact_file_paths, true);
  assert.deepEqual(Array.from(moreCall.payload.file_paths), ['node1/a_noisy.log']);
  assert.equal(moreCall.payload.offset, 10, '必须从已展示的 10 条之后续拉第 11..60 条');
  assert.equal(moreCall.payload.page_size, 50);
  const noisyEntry = app.searchState.fileGroupsMap.get('node1/a_noisy.log');
  assert.equal(noisyEntry.loadedCount, 60, '加载后该文件已展示条数应更新为 60');
  assert(hitsContainer.children[1]._bodyEl._rowsEl.appended.length === 1, '新增行应追加至该文件行容器');
  assert(hitsContainer.children[1]._countEl.innerText.includes('60 / 3,200'), '计数标签应更新为 60 / 3,200');

  // 4. 点击未在当前页渲染的导航文件 node3/c_tail.log：自动聚焦单文件，且导航条仍保留全部 3 个文件并展示返回横幅
  app.jumpOrFocusSearchFile('node3/c_tail.log');
  await new Promise(r => setTimeout(r, 10));
  assert.equal(app.searchState.focusedFilePath, 'node3/c_tail.log');
  assert.equal(elements['search-file-focus-banner'].style.display, 'flex');
  assert(elements['search-files-nav-list'].innerHTML.includes('node2/b_critical.log'), '单文件聚焦期间导航仍应保留全部文件以便一键切换');

  // 5. 返回全部文件并加载第 2 批文件
  app.clearSearchFileFocus();
  await new Promise(r => setTimeout(r, 10));
  assert.equal(app.searchState.focusedFilePath, '');
  app.loadNextSearchPage();
  await new Promise(r => setTimeout(r, 10));
  const page2Call = apiCalls[apiCalls.length - 1];
  assert.equal(page2Call.payload.file_page, 2, '加载下一批应请求 file_page: 2');
  assert.equal(hitsContainer.children.length, 3, '追加第 2 批文件后应展示全部 3 个文件分组');

  // 6. 切换排序策略为 hits (命中数降序)
  app.onSearchFileSortChange('hits');
  await new Promise(r => setTimeout(r, 10));
  assert.equal(hitsContainer.children[0].getAttribute('data-file-path'), 'node1/a_noisy.log', '按命中数降序时 3200 命中的 a_noisy.log 应排第一');

  console.log('🎉 全包检索两级文件分组与文件内独立翻页测试全部通过！');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
