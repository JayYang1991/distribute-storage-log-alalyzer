const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/index.html'), 'utf8');
const styleCss = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/css/style.css'), 'utf8');
const viewerCode = fs.readFileSync(path.resolve(__dirname, '../../internal/web/static/js/modules/viewer.js'), 'utf8');

// 1. 验证单文件搜索栏具备内联开关与帮助说明气泡
assert.ok(indexHtml.includes('class="viewer-search-keyword-box"'), 'viewer-search-keyword-box must exist');
assert.ok(indexHtml.includes('单文件全文件检索说明'), 'viewer search bar must include help popover');
assert.ok(indexHtml.includes('id="viewer-search-case"'), 'viewer-search-case checkbox must exist');
assert.ok(indexHtml.includes('id="viewer-search-whole-word"'), 'viewer-search-whole-word checkbox must exist');
assert.ok(indexHtml.includes('id="viewer-search-regex"'), 'viewer-search-regex checkbox must exist');
assert.ok(styleCss.includes('.viewer-search-keyword-box'), 'CSS must define .viewer-search-keyword-box');

function makeElement(initial = {}) {
  return {
    value: initial.value || '',
    checked: !!initial.checked,
    innerHTML: '',
    innerText: '',
    dataset: {},
    style: { display: 'none' },
    classList: {
      add() {},
      remove() {},
      toggle() {},
      contains() { return false; },
    },
    querySelector(sel) {
      if (sel === '.v-line-text') return this._textSpan || null;
      return null;
    },
  };
}

const lineTextSpan = { innerHTML: '' };
const lineEl = makeElement();
lineEl.dataset = { line: '10' };
lineEl._textSpan = lineTextSpan;

const elements = {
  'viewer-search-kw': makeElement({ value: 'osd.12 && timeout' }),
  'viewer-filter-kw': makeElement({ value: 'ERROR && osd.12' }),
  'viewer-search-case': makeElement({ checked: false }),
  'viewer-search-regex': makeElement({ checked: false }),
  'viewer-search-whole-word': makeElement({ checked: false }),
  'viewer-search-counter': makeElement(),
};

const app = {
  escape(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  },
  escapeRegex(s) {
    return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  },
  viewerStream: {
    baseStartLine: 10,
    loadedLines: ['2026-11-27 ERROR osd.12 heartbeat timeout detected'],
  },
  viewerFileAllHits: [
    { line_number: 10, content: '2026-11-27 ERROR osd.12 heartbeat timeout detected' },
    { line_number: 11, content: '2026-11-27 ERROR osd.12 heartbeat ok' },
    { line_number: 12, content: '2026-11-27 WARN client reset connection' },
  ],
  viewerSearchTotalHits: 3,
  viewerFilterStream: { renderedStartIdx: 0, renderedEndIdx: 3 },
  clearViewerDOMHighlights() {},
  renderFilteredWindow() {},
  jumpToFilteredIndex() {},
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) { return elements[id] || null; },
    querySelectorAll(sel) {
      if (sel === '#v-lines-container .v-line') return [lineEl];
      return [];
    },
    createElement() { return makeElement(); },
    addEventListener() {},
  },
  console,
};

vm.createContext(sandbox);
vm.runInContext(viewerCode, sandbox);

// 2. 验证表达式解析（AND / OR / REGEX）
assert.deepStrictEqual(
  Array.from(app.parseSearchQueryExpression('osd.12 && timeout', false).terms),
  ['osd.12', 'timeout']
);
assert.strictEqual(app.parseSearchQueryExpression('osd.12 && timeout', false).mode, 'AND');
assert.strictEqual(app.parseSearchQueryExpression('timeout | reset', false).mode, 'OR');
assert.strictEqual(app.parseSearchQueryExpression('osd\\.\\d+&&timeout', true).mode, 'REGEX');

// 3. 验证单文件正文多词高亮（osd.12 && timeout 必须同时高亮）
app.applyViewerSearchHighlights('osd.12 && timeout', false, false, false);
assert.ok(lineTextSpan.innerHTML.includes('<mark class="v-match">osd.12</mark>'), 'must highlight first && term in viewer line');
assert.ok(lineTextSpan.innerHTML.includes('<mark class="v-match">timeout</mark>'), 'must highlight second && term in viewer line');

// 4. 验证过滤模式下二次检索支持 && 级联与 | 或匹配
app.applyInFilterSearch('osd.12 && timeout', false, false, false);
assert.deepStrictEqual(Array.from(app.viewerFilterSearchMatches), [0], 'AND cascade in filter mode must match only line 0');

app.applyInFilterSearch('timeout | reset', false, false, false);
assert.deepStrictEqual(Array.from(app.viewerFilterSearchMatches), [0, 2], 'OR match in filter mode must match lines 0 and 2');

// 5. 验证过滤框与搜索框正则构造支持多词高亮
const { filterReg, searchReg } = app.getFilterAndSearchRegexes();
assert.ok(filterReg && 'ERROR osd.12'.replace(filterReg, '[$1]') === '[ERROR] [osd.12]');
assert.ok(searchReg && 'osd.12 timeout'.replace(searchReg, '[$1]') === '[osd.12] [timeout]');

console.log('PASS: test_viewer_single_file_cascade_search.js');
