const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const searchJsPath = path.resolve(__dirname, '../../internal/web/static/js/modules/search.js');
const indexHtmlPath = path.resolve(__dirname, '../../internal/web/static/index.html');
const styleCssPath = path.resolve(__dirname, '../../internal/web/static/css/style.css');

const searchCode = fs.readFileSync(searchJsPath, 'utf8');
const indexHtml = fs.readFileSync(indexHtmlPath, 'utf8');
const styleCss = fs.readFileSync(styleCssPath, 'utf8');

// 1. 验证 index.html 与 style.css 包含关键词旁边的悬停帮助图标及详细说明
assert.ok(indexHtml.includes('🔍 关键词或正则表达式'), 'index.html must contain keyword label');
assert.ok(indexHtml.includes('class="search-help-tooltip-wrap"'), 'index.html must contain search-help-tooltip-wrap');
assert.ok(indexHtml.includes('class="search-help-icon"'), 'index.html must contain search-help-icon');
assert.ok(indexHtml.includes('class="search-help-popover"'), 'index.html must contain search-help-popover');
assert.ok(indexHtml.includes('&amp;&amp;'), 'popover must explain && cascading filter syntax');
assert.ok(styleCss.includes('.search-help-tooltip-wrap:hover .search-help-popover'), 'CSS must show popover on hover');

// 2. 验证 search.js 对多关键词级联 (a && b) 与或匹配 (a | b) 的高亮拆分逻辑
const hitsContainer = {
  children: [],
  _innerHTML: '',
  set innerHTML(v) {
    this._innerHTML = v;
    if (v === '') this.children = [];
  },
  get innerHTML() {
    return this._innerHTML;
  },
  appendChild(frag) {
    if (frag && Array.isArray(frag.children)) {
      this.children.push(...frag.children);
    }
  },
};

const app = {
  escape(s) {
    return String(s || '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  },
  escapeRegex(s) {
    return String(s || '').replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  },
};

const sandbox = {
  window: { app },
  document: {
    getElementById(id) {
      if (id === 'search-hits-container') return hitsContainer;
      if (id === 'search-archive-select') return { value: 'arc_1' };
      return null;
    },
    createDocumentFragment() {
      return { children: [], appendChild(c) { this.children.push(c); } };
    },
    createElement(tag) {
      return { tag, className: '', innerHTML: '' };
    },
  },
  console,
};

vm.createContext(sandbox);
vm.runInContext(searchCode, sandbox);

assert.deepStrictEqual(
  Array.from(app._extractSearchHighlightTerms('osd.12 && timeout', false)),
  ['osd.12', 'timeout'],
  'cascading && terms should split into trimmed non-empty terms'
);
assert.deepStrictEqual(
  Array.from(app._extractSearchHighlightTerms('osd.12 && timeout', true)),
  ['osd.12 && timeout'],
  'regex mode must not split &&'
);

app.renderSearchHits([
  {
    file_path: 'var/log/osd.log',
    line_number: 42,
    content: '2026-11-26 ERROR osd.12 heartbeat timeout detected',
    level: 'ERROR',
    timestamp: '2026-11-26 17:00:00',
    context_before: [],
    context_after: [],
  },
], 'osd.12 && timeout', false, false, false, false);

assert.strictEqual(hitsContainer.children.length, 1);
const renderedHtml = hitsContainer.children[0].innerHTML;
assert.ok(renderedHtml.includes('<span class="highlight">osd.12</span>'), 'must highlight first cascading keyword');
assert.ok(renderedHtml.includes('<span class="highlight">timeout</span>'), 'must highlight second cascading keyword');

console.log('PASS: test_search_cascade_and_tooltip.js');
