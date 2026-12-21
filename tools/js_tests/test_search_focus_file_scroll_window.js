const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const searchJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/search.js');
const styleCssPath = path.resolve(__dirname, '../../internal/web/static/css/style.css');
const searchCode = fs.readFileSync(searchJsPath, 'utf8');
const styleCss = fs.readFileSync(styleCssPath, 'utf8');

// CSS 规则守卫：确保防滚动锚定抖动的 spacer 样式存在
assert.ok(styleCss.includes('.search-rows-spacer'), 'CSS must define .search-rows-spacer');
assert.ok(styleCss.includes('overflow-anchor: none'), 'CSS must disable scroll anchoring on windowed rows/spacers');

class MockClassList {
  constructor(initial = []) {
    this._set = new Set(initial);
  }
  add(...cls) { cls.forEach(c => this._set.add(c)); }
  remove(...cls) { cls.forEach(c => this._set.delete(c)); }
  contains(c) { return this._set.has(c); }
  toggle(c) {
    if (this._set.has(c)) { this._set.delete(c); return false; }
    this._set.add(c);
    return true;
  }
}

function parseRowElements(html, defaultHeight = 28) {
  const matches = Array.from(String(html || '').matchAll(/<div class="search-hit-row[^"]*"[\s\S]*?<span class="hit-lineno-link"[^>]*>(?:<code>第\s*)?:?(\d+)/g));
  return matches.map(m => ({
    tagName: 'DIV',
    lineNumber: parseInt(m[1], 10),
    offsetHeight: defaultHeight,
    _height: defaultHeight,
    _top: 0,
    getBoundingClientRect() {
      return { top: this._top, height: this._height };
    },
  }));
}

function makeSpacer(initialHeight = 0) {
  return {
    style: { height: `${initialHeight}px` },
    _top: 0,
    getBoundingClientRect() {
      return { top: this._top, height: parsePx(this.style.height) };
    },
  };
}

function parsePx(v) {
  const n = parseFloat(String(v || '0'));
  return Number.isFinite(n) ? n : 0;
}

function makeRowsContainer(getRowHeight, onLayout) {
  const rows = {
    children: [],
    offsetHeight: 0,
    get firstChild() { return this.children[0] || null; },
    get firstElementChild() { return this.children[0] || null; },
    get lastChild() { return this.children[this.children.length - 1] || null; },
    get lastElementChild() { return this.children[this.children.length - 1] || null; },
    get innerHTML() {
      return this.children.map(c => `:${c.lineNumber}`).join(',');
    },
    set innerHTML(html) {
      this.children = parseRowElements(html, getRowHeight());
      if (onLayout) onLayout();
    },
    insertAdjacentHTML(pos, html) {
      const parsed = parseRowElements(html, getRowHeight());
      if (pos === 'afterbegin') {
        this.children.unshift(...parsed);
      } else {
        this.children.push(...parsed);
      }
      if (onLayout) onLayout();
    },
    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) this.children.splice(idx, 1);
      if (onLayout) onLayout();
    },
    getBoundingClientRect() {
      return { top: this._top || 0, height: this.offsetHeight };
    },
  };
  return rows;
}

function makeGroupElement(getRowHeight, getViewScrollTop) {
  const attrs = new Map();
  let topSpacer = makeSpacer(0);
  let bottomSpacer = makeSpacer(0);
  let footerHtml = '';
  const countAttrs = new Map();
  const countEl = {
    innerText: '',
    getAttribute(k) { return countAttrs.get(k) || null; },
    setAttribute(k, v) { countAttrs.set(k, String(v)); },
  };
  let rowsEl = null;

  const relayout = () => {
    if (!rowsEl) return;
    const baseTop = -(getViewScrollTop() || 0);
    const topH = parsePx(topSpacer.style.height);
    topSpacer._top = baseTop;
    let curTop = baseTop + topH;
    rowsEl._top = curTop;
    let totalRowsH = 0;
    for (const child of rowsEl.children) {
      child._height = getRowHeight();
      child._top = curTop;
      curTop += child._height;
      totalRowsH += child._height;
    }
    rowsEl.offsetHeight = totalRowsH;
    bottomSpacer._top = curTop;
  };

  rowsEl = makeRowsContainer(getRowHeight, relayout);

  const origTopStyle = topSpacer.style;
  let _topH = '0px';
  Object.defineProperty(origTopStyle, 'height', {
    get() { return _topH; },
    set(v) { _topH = String(v || '0px'); relayout(); },
  });

  const origBottomStyle = bottomSpacer.style;
  let _bottomH = '0px';
  Object.defineProperty(origBottomStyle, 'height', {
    get() { return _bottomH; },
    set(v) { _bottomH = String(v || '0px'); relayout(); },
  });

  const footerProxy = {
    get outerHTML() { return footerHtml; },
    set outerHTML(v) { footerHtml = String(v || ''); },
    remove() { footerHtml = ''; },
  };

  const bodyEl = {
    insertAdjacentHTML(_pos, html) { footerHtml = String(html || ''); },
    querySelector(sel) {
      if (sel === '.search-file-group-rows') return rowsEl;
      if (sel === '.search-rows-top-spacer') return topSpacer;
      if (sel === '.search-rows-bottom-spacer') return bottomSpacer;
      if (sel === '.search-file-group-footer') return footerHtml ? footerProxy : null;
      return null;
    },
  };

  const el = {
    className: 'search-file-group',
    classList: new MockClassList(['search-file-group']),
    style: { display: 'block' },
    _rowsEl: rowsEl,
    _topSpacer: topSpacer,
    _bottomSpacer: bottomSpacer,
    _countEl: countEl,
    getFooterHtml() { return footerHtml; },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    querySelector(sel) {
      if (sel === '.search-file-group-body') return bodyEl;
      if (sel === '.search-file-group-rows') return rowsEl;
      if (sel === '.search-rows-top-spacer') return topSpacer;
      if (sel === '.search-rows-bottom-spacer') return bottomSpacer;
      if (sel === '.search-file-group-count') return countEl;
      return null;
    },
    relayout,
  };

  Object.defineProperty(el, 'innerHTML', {
    get() { return ''; },
    set(html) {
      const mRows = String(html || '').match(/<div class="search-file-group-rows">([\s\S]*?)<\/div>\s*<div class="search-rows-spacer search-rows-bottom-spacer"/);
      const mBottom = String(html || '').match(/search-rows-bottom-spacer" style="height:\s*([^"]+);"/);
      const mFooter = String(html || '').match(/(<div class="search-file-group-footer">[\s\S]*)$/);
      _topH = '0px';
      _bottomH = mBottom ? mBottom[1] : '0px';
      footerHtml = mFooter ? mFooter[1] : '';
      rowsEl.innerHTML = mRows ? mRows[1] : '';
      relayout();
    },
  });

  return el;
}

function makeSimpleElement(initial = {}) {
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
    scrollTop: initial.scrollTop || 0,
    clientHeight: initial.clientHeight || 600,
    _scrollHeight: initial.scrollHeight || 0,
    get scrollHeight() { return this._scrollHeight; },
    set scrollHeight(v) { this._scrollHeight = v; },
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
    scrollTo({ top }) { this.scrollTop = top; },
    getBoundingClientRect() { return { top: 0, height: this.clientHeight }; },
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

function makeHits(fp, startLine, count, withContext = false) {
  return Array.from({ length: count }, (_, i) => ({
    archive_id: 'arc_focus',
    file_path: fp,
    line_number: startLine + i,
    content: `ERROR timeout event #${startLine + i}`,
    level: 'ERROR',
    timestamp: '2026-12-21 10:00:00',
    context_before: withContext ? [`ctx-before-${startLine + i}`] : [],
    context_after: withContext ? [`ctx-after-${startLine + i}`] : [],
  }));
}

function createHarness(options = {}) {
  const rowHeightRef = { value: options.rowHeight || 28 };
  const totalInBigFile = options.totalInBigFile || 1000;
  const view = makeSimpleElement({ display: 'block', clientHeight: 600 });
  const hitsContainer = makeSimpleElement({ display: 'block' });

  const syncViewHeight = () => {
    const g = hitsContainer.children[0];
    if (g && g._rowsEl) {
      g.relayout();
      view._scrollHeight = parsePx(g._topSpacer.style.height) + g._rowsEl.offsetHeight + parsePx(g._bottomSpacer.style.height);
    } else {
      view._scrollHeight = 800;
    }
  };
  Object.defineProperty(view, 'scrollHeight', {
    get() {
      syncViewHeight();
      return this._scrollHeight;
    },
    set(v) { this._scrollHeight = v; },
  });

  const elements = {
    'search-archive-select': makeSimpleElement({ value: 'arc_focus' }),
    'search-keyword': makeSimpleElement({ value: 'timeout' }),
    'search-level': makeSimpleElement({ value: 'ALL' }),
    'search-filepath': makeSimpleElement({ value: '' }),
    'search-is-regex': makeSimpleElement({ checked: false }),
    'search-case-sensitive': makeSimpleElement({ checked: false }),
    'search-whole-word': makeSimpleElement({ checked: false }),
    'search-compact-mode': makeSimpleElement({ checked: !options.withContext }),
    'search-context-lines': makeSimpleElement({ value: options.withContext ? '2' : '0', disabled: !options.withContext }),
    'btn-exec-search': makeSimpleElement(),
    'search-empty-state': makeSimpleElement({ display: 'flex' }),
    'search-results-card': makeSimpleElement({ display: 'none' }),
    'search-group-toolbar': makeSimpleElement({ display: 'none' }),
    'search-file-sort': makeSimpleElement({ value: 'severity' }),
    'search-files-nav': makeSimpleElement({ display: 'none' }),
    'search-file-focus-banner': makeSimpleElement({ display: 'none' }),
    'search-files-nav-title': makeSimpleElement(),
    'search-files-nav-filter': makeSimpleElement(),
    'search-files-nav-list': makeSimpleElement(),
    'search-hits-container': hitsContainer,
    'search-scroll-sentinel': makeSimpleElement(),
    'search-cost-badge': makeSimpleElement(),
    'search-result-title': makeSimpleElement(),
    'search-pagination': makeSimpleElement(),
    'search-histogram-card': makeSimpleElement(),
    'search-histogram-chart': makeSimpleElement(),
    'search-trace-chips': makeSimpleElement(),
    'search-trace-list': makeSimpleElement(),
    'search-results-region': view,
    'search-floating-nav': makeSimpleElement(),
    'btn-search-float-top': makeSimpleElement(),
    'btn-search-float-bottom': makeSimpleElement(),
  };

  const apiCalls = [];
  const toasts = [];
  let customLoadMoreHandler = null;
  let forceNextLoadMoreError = false;

  const app = {
    archives: [],
    currentViewingArchiveID: 'arc_focus',
    escape(s) { return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); },
    escapeRegex(s) { return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&'); },
    toastError(msg) { toasts.push(msg); },
    toastInfo() {},
    saveRecentSearch() {},
    async api(url, method, payload, reqOpts = {}) {
      apiCalls.push({ url, method, payload, signal: reqOpts.signal || null });
      if (payload.group_by_file === false && payload.exact_file_paths && payload.file_paths?.[0] === 'node1/big.log') {
        if (customLoadMoreHandler) {
          return customLoadMoreHandler(payload, reqOpts);
        }
        if (forceNextLoadMoreError) {
          forceNextLoadMoreError = false;
          return { ok: false, async text() { return 'mock timeout'; } };
        }
        const offset = payload.offset || 0;
        const count = Math.min(payload.page_size || 50, Math.max(0, totalInBigFile - offset));
        return {
          ok: true,
          async json() {
            return {
              total_hits: totalInBigFile,
              truncated: false,
              cost_ms: 2,
              hits: makeHits('node1/big.log', offset + 1, count, !!payload.context_lines),
            };
          },
          async text() { return ''; },
        };
      }
      if (payload.exact_file_paths && payload.file_paths?.[0] === 'node1/big.log') {
        const preview = Math.min(payload.per_file_preview || 50, totalInBigFile);
        return {
          ok: true,
          async json() {
            return {
              total_hits: totalInBigFile,
              total_files: 1,
              file_page: 1,
              file_page_size: 20,
              file_sort: payload.file_sort || 'severity',
              cost_ms: 4,
              file_summaries: [{ file_path: 'node1/big.log', total_hits: totalInBigFile, max_level: 'ERROR' }],
              file_groups: [{
                file_path: 'node1/big.log',
                total_hits: totalInBigFile,
                max_level: 'ERROR',
                hits: makeHits('node1/big.log', 1, preview, !!payload.context_lines),
                has_more: preview < totalInBigFile,
              }],
              hits: [],
              histogram: [],
              extracted_traces: [],
            };
          },
          async text() { return ''; },
        };
      }
      if (payload.file_page === 2) {
        return {
          ok: true,
          async json() {
            return {
              total_hits: totalInBigFile + 15,
              total_files: 2,
              file_page: 2,
              file_page_size: 1,
              file_sort: payload.file_sort || 'severity',
              cost_ms: 2,
              file_summaries: [
                { file_path: 'node1/big.log', total_hits: totalInBigFile, max_level: 'ERROR' },
                { file_path: 'node2/small.log', total_hits: 15, max_level: 'WARN' },
              ],
              file_groups: [{
                file_path: 'node2/small.log',
                total_hits: 15,
                max_level: 'WARN',
                hits: makeHits('node2/small.log', 1, 10, false),
                has_more: true,
              }],
              hits: [],
              histogram: [],
              extracted_traces: [],
            };
          },
          async text() { return ''; },
        };
      }
      return {
        ok: true,
        async json() {
          return {
            total_hits: totalInBigFile + 15,
            total_files: 2,
            file_page: 1,
            file_page_size: 1,
            file_sort: payload.file_sort || 'severity',
            cost_ms: 5,
            file_summaries: [
              { file_path: 'node1/big.log', total_hits: totalInBigFile, max_level: 'ERROR' },
              { file_path: 'node2/small.log', total_hits: 15, max_level: 'WARN' },
            ],
            file_groups: [{
              file_path: 'node1/big.log',
              total_hits: totalInBigFile,
              max_level: 'ERROR',
              hits: makeHits('node1/big.log', 1, 10, false),
              has_more: true,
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
      createElement() { return makeGroupElement(() => rowHeightRef.value, () => view.scrollTop); },
      addEventListener() {},
    },
    requestAnimationFrame(fn) { fn(); },
    setTimeout,
    clearTimeout,
    console,
  };
  vm.createContext(sandbox);
  vm.runInContext(searchCode, sandbox);

  return {
    app,
    elements,
    view,
    hitsContainer,
    apiCalls,
    toasts,
    rowHeightRef,
    setCustomLoadMoreHandler(fn) { customLoadMoreHandler = fn; },
    failNextLoadMore() { forceNextLoadMoreError = true; },
  };
}

async function flush() {
  await new Promise(r => setTimeout(r, 15));
}

async function runTests() {
  // 1. 多文件命中后点击“只看此文件” -> 触发聚焦、scrollTop 归零、hasMore=true、哨兵提示自动加载
  const h = createHarness({ totalInBigFile: 1000, rowHeight: 28 });
  await h.app.doSearch(1, false);
  assert.equal(h.app.searchState.totalFiles, 2);
  h.view.scrollTop = 777;

  h.app.focusSearchFile('node1/big.log');
  await flush();

  assert.equal(h.app.searchState.focusedFilePath, 'node1/big.log');
  assert.equal(h.view.scrollTop, 0, 'focusSearchFile must reset scrollTop to 0');
  assert.equal(h.app.searchState.hasMore, true, 'focused file with 50/1000 hits must keep hasMore=true');
  assert.ok(h.elements['search-scroll-sentinel'].innerHTML.includes('向下滚动自动加载后续内容'), 'sentinel must advertise auto-load');
  assert.ok(h.elements['search-result-title'].innerText.includes('单文件聚焦结果'), 'title should reflect focused file mode');
  assert.ok(h.elements['search-pagination'].innerHTML.includes('DOM 驻留'), 'pagination should display DOM window info');

  const groupEl = h.hitsContainer.children[0];
  const entry = h.app.searchState.fileGroupsMap.get('node1/big.log');
  assert.equal(entry.loadedCount, 50);
  assert.equal(groupEl._rowsEl.children.length, 50);

  // 2. 连续向下滚动 7 批（共加载至 400 条），验证 offset 递增且 DOM 节点严格封顶 <= 200
  const loadOffsets = [];
  for (let i = 0; i < 7; i++) {
    const prevCalls = h.apiCalls.length;
    h.view.scrollTop = Math.max(0, h.view.scrollHeight - h.view.clientHeight);
    h.app.handleSearchScroll();
    await flush();
    const lastCall = h.apiCalls[h.apiCalls.length - 1];
    assert.ok(h.apiCalls.length > prevCalls, `scroll batch ${i + 1} should fetch next page`);
    loadOffsets.push(lastCall.payload.offset);
    assert.ok(groupEl._rowsEl.children.length <= 200, `DOM row count must stay <= 200, got ${groupEl._rowsEl.children.length}`);
  }
  assert.deepEqual(loadOffsets, [50, 100, 150, 200, 250, 300, 350], 'offsets must progress sequentially');
  assert.equal(entry.loadedCount, 400);
  assert.equal(entry.renderedStartIdx, 200);
  assert.equal(entry.renderedEndIdx, 400);
  assert.equal(groupEl._rowsEl.children.length, 200);
  assert.equal(groupEl._rowsEl.children[0].lineNumber, 201, 'window start should slide to line 201');
  assert.equal(groupEl._rowsEl.children[199].lineNumber, 400, 'window end should be line 400');
  assert.ok(parsePx(groupEl._topSpacer.style.height) > 0, 'top spacer height must grow after pruning top rows');
  assert.equal(parsePx(groupEl._bottomSpacer.style.height), 0, 'bottom spacer should be 0 at tail');

  // 3. 向上回滚：从内存缓存恢复前序行，0 额外 API 请求，topSpacer 收缩，bottomSpacer 增长，DOM 严格 <= 200
  const callsBeforeUp = h.apiCalls.length;
  const topSpacerBefore = parsePx(groupEl._topSpacer.style.height);
  h.view.scrollTop = topSpacerBefore + 100; // 进入顶部 350px 缓冲带
  h.app.handleSearchScroll();
  await flush();

  assert.equal(h.apiCalls.length, callsBeforeUp, 'scrolling up into cached range must make 0 API calls');
  assert.equal(entry.renderedStartIdx, 150);
  assert.equal(entry.renderedEndIdx, 350);
  assert.equal(groupEl._rowsEl.children.length, 200);
  assert.equal(groupEl._rowsEl.children[0].lineNumber, 151);
  assert.equal(groupEl._rowsEl.children[199].lineNumber, 350);
  assert.ok(parsePx(groupEl._topSpacer.style.height) < topSpacerBefore, 'top spacer must shrink after sliding up');
  assert.ok(parsePx(groupEl._bottomSpacer.style.height) > 0, 'bottom spacer must grow after pruning bottom rows');

  // 4. 一键回到顶部：重绘 [0..200) 窗口，0 API 请求，topSpacer=0px
  h.app.scrollSearchResultsTo('top');
  assert.equal(h.apiCalls.length, callsBeforeUp, 'jump to top must make 0 API calls');
  assert.equal(entry.renderedStartIdx, 0);
  assert.equal(entry.renderedEndIdx, 200);
  assert.equal(groupEl._rowsEl.children.length, 200);
  assert.equal(groupEl._rowsEl.children[0].lineNumber, 1);
  assert.equal(parsePx(groupEl._topSpacer.style.height), 0);
  assert.ok(parsePx(groupEl._bottomSpacer.style.height) > 0);

  // 5. 从顶部重新向下滚过缓存区：滑动复用缓存，不发重复 API 请求；到达 400 后继续拉取 offset=400
  for (let i = 0; i < 4; i++) {
    const renderedBottom = parsePx(groupEl._topSpacer.style.height) + groupEl._rowsEl.offsetHeight;
    h.view.scrollTop = Math.max(0, renderedBottom - h.view.clientHeight - 100);
    h.app.handleSearchScroll();
    await flush();
  }
  assert.equal(h.apiCalls.length, callsBeforeUp, 'sliding back down through cached hits must not re-fetch');
  assert.equal(entry.renderedStartIdx, 200);
  assert.equal(entry.renderedEndIdx, 400);

  // 6. 并发竞态保护：拉取 offset=400 在途时用户跳回顶部，返回数据只写入缓存与 bottomSpacer，绝不破坏顶部 DOM
  let resolveInflight = null;
  h.setCustomLoadMoreHandler(() => new Promise(resolve => { resolveInflight = resolve; }));
  h.view.scrollTop = Math.max(0, h.view.scrollHeight - h.view.clientHeight);
  h.app.handleSearchScroll();
  assert.equal(entry.loading, true);
  assert.equal(h.apiCalls[h.apiCalls.length - 1].payload.offset, 400);

  // 用户在请求未完成时回到顶部
  h.app.scrollSearchResultsTo('top');
  assert.equal(entry.renderedStartIdx, 0);
  assert.equal(entry.renderedEndIdx, 200);
  assert.equal(groupEl._rowsEl.children[0].lineNumber, 1);

  resolveInflight({
    ok: true,
    async json() {
      return { total_hits: 1000, truncated: false, cost_ms: 2, hits: makeHits('node1/big.log', 401, 50, false) };
    },
    async text() { return ''; },
  });
  await flush();
  h.setCustomLoadMoreHandler(null);

  assert.equal(entry.loadedCount, 450, 'cached loadedCount must include in-flight fetched hits');
  assert.equal(entry.renderedStartIdx, 0, 'in-flight response must not corrupt top window');
  assert.equal(entry.renderedEndIdx, 200, 'in-flight response must not append out-of-order rows to top window');
  assert.equal(groupEl._rowsEl.children[0].lineNumber, 1);
  assert.equal(groupEl._rowsEl.children[199].lineNumber, 200);
  assert.ok(parsePx(groupEl._bottomSpacer.style.height) >= 250 * 28, 'bottom spacer must include cached rows 201..450');

  // 7. 报错暂停自动加载防抖：失败后 scroll 不反复刷接口；点击 loadNextSearchPage() 可恢复
  h.app.scrollSearchResultsTo('bottom');
  assert.equal(entry.renderedStartIdx, 250);
  assert.equal(entry.renderedEndIdx, 450);

  h.failNextLoadMore();
  h.view.scrollTop = Math.max(0, h.view.scrollHeight - h.view.clientHeight);
  h.app.handleSearchScroll();
  await flush();
  assert.equal(entry.autoLoadPaused, true, 'error must pause auto-load to prevent scroll jitter spam');
  assert.ok(h.elements['search-scroll-sentinel'].innerHTML.includes('自动加载已暂停'), 'sentinel must show retry hint');

  const callsWhilePaused = h.apiCalls.length;
  h.app.handleSearchScroll();
  await flush();
  assert.equal(h.apiCalls.length, callsWhilePaused, 'paused auto-load must not retry on scroll jitter');

  h.app.loadNextSearchPage();
  await flush();
  assert.equal(entry.autoLoadPaused, false, 'manual retry must clear pause flag');
  assert.equal(entry.loadedCount, 500, 'manual retry must fetch offset=450 batch');
  assert.equal(groupEl._rowsEl.children.length, 200, 'DOM must stay capped at 200 after recovery');

  // 8. 返回全部文件恢复多文件分组翻页
  h.app.clearSearchFileFocus();
  await flush();
  assert.equal(h.app.searchState.focusedFilePath, '');
  assert.equal(h.app.searchState.totalFiles, 2);
  h.app.loadNextSearchPage();
  await flush();
  assert.equal(h.apiCalls[h.apiCalls.length - 1].payload.file_page, 2, 'multi-file mode must restore file_page pagination');

  // 9. 上下文展开模式（较高行高）同样保持 DOM 严格封顶 <= 200
  const hc = createHarness({ totalInBigFile: 400, rowHeight: 112, withContext: true });
  await hc.app.doSearch(1, false);
  hc.app.focusSearchFile('node1/big.log');
  await flush();
  const ctxGroup = hc.hitsContainer.children[0];
  for (let i = 0; i < 6; i++) {
    hc.view.scrollTop = Math.max(0, hc.view.scrollHeight - hc.view.clientHeight);
    hc.app.handleSearchScroll();
    await flush();
    assert.ok(ctxGroup._rowsEl.children.length <= 200, 'context mode DOM row count must stay <= 200');
  }
  const ctxEntry = hc.app.searchState.fileGroupsMap.get('node1/big.log');
  assert.equal(ctxEntry.loadedCount, 350);
  assert.equal(ctxGroup._rowsEl.children.length, 200);
  assert.ok(parsePx(ctxGroup._topSpacer.style.height) >= 150 * 112, 'context mode top spacer must reflect measured row height');

  console.log('🎉 test_search_focus_file_scroll_window.js passed');
}

runTests().catch(err => {
  console.error(err);
  process.exit(1);
});
