const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const filePath = path.resolve(__dirname, '../../internal/web/static/js/modules/viewer.js');
const code = fs.readFileSync(filePath, 'utf8');

function makeElement(initial = {}) {
  return {
    value: initial.value || '',
    innerHTML: '',
    innerText: '',
    title: '',
    className: '',
    dataset: {},
    style: { display: 'none' },
    classList: {
      add() {},
      remove() {},
      toggle() {},
      contains() { return false; },
    },
    focus() {},
    select() {},
    scrollIntoView() {},
    querySelector() { return null; },
    appendChild() {},
    addEventListener() {},
  };
}

const elements = {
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
  'search-keyword': makeElement(),
};

const loadCalls = [];
const openedModals = [];
const archiveFiles = [
  { relative_path: 'var/log/messages', is_directory: false, size: 1024 },
  { relative_path: 'var/log/osd.log', is_directory: false, size: 2048 },
];

const app = {
  archives: [{ id: 'arc_1', filename: 'cluster.tar.gz', category: 'Ceph' }],
  escape(s) { return String(s || ''); },
  isInternalIndexFile() { return false; },
  openModal(id) { openedModals.push(id); },
  updateTabScrollButtons() {},
  renderFileTree() {},
  ensureParentDirsExpanded() {
    throw new Error('ensureParentDirsExpanded should not be called when no target file is specified');
  },
  async api(url) {
    assert.strictEqual(url, '/api/archives/arc_1/files');
    return {
      ok: true,
      async json() { return archiveFiles; },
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
    querySelector() {
      return null;
    },
    querySelectorAll() {
      return [];
    },
    createElement() {
      return makeElement();
    },
  },
  localStorage: {
    getItem() { return null; },
  },
  alert(msg) {
    throw new Error(`alert: ${msg}`);
  },
  setTimeout(fn) {
    fn();
    return 0;
  },
  console,
};

vm.createContext(sandbox);
vm.runInContext(code, sandbox);

app.loadFileContent = async (...args) => {
  loadCalls.push(args);
};

(async () => {
  // 1. 默认打开浏览日志（不传 targetFilePath）：不打开任何文件，仅展示全局搜索界面
  await app.viewFiles('arc_1');
  assert.strictEqual(loadCalls.length, 0, 'viewFiles without targetFilePath must not open any file');
  assert.strictEqual(app.openedTabs.length, 0, 'openedTabs must remain empty on initial entry');
  assert.strictEqual(app.isArchiveSearchTabActive, true, 'global search tab must be active on initial entry');
  assert.strictEqual(elements['viewer-search-view'].style.display, 'block', 'viewer-search-view must be visible');
  assert.strictEqual(elements['viewer-content'].style.display, 'none', 'viewer-content must be hidden');
  assert.strictEqual(elements['viewer-search-bar'].style.display, 'none', 'single-file search bar must be hidden');
  assert.ok(openedModals.includes('modal-file-browser'), 'file browser modal should open');

  // 2. 指定具体文件路径打开（如从检索结果/AI 证据跳转）：应正常打开目标文件
  app.ensureParentDirsExpanded = () => {};
  app.api = async (url) => {
    if (url === '/api/archives/arc_1/files') {
      return { ok: true, async json() { return archiveFiles; }, async text() { return ''; } };
    }
    return {
      ok: true,
      async json() { return { lines: ['line 1'], total_lines: 1, start_line: 1 }; },
      async text() { return ''; },
    };
  };
  await app.viewFiles('arc_1', 'var/log/osd.log', 10);
  assert.strictEqual(loadCalls.length, 1, 'viewFiles with targetFilePath must open the requested file');
  assert.strictEqual(loadCalls[0][1], 'var/log/osd.log');
  assert.strictEqual(app.isArchiveSearchTabActive, false, 'search tab must be inactive when opening a specific file');

  console.log('PASS: test_viewer_default_search_view.js');
})().catch(err => {
  console.error(err);
  process.exit(1);
});
