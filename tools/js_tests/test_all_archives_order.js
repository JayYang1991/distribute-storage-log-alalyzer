const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

const filePath = path.resolve(__dirname, '../../internal/web/static/js/modules/archives.js');
const code = fs.readFileSync(filePath, 'utf8');

function makeTbody() {
  return {
    rows: [],
    _innerHTML: '',
    set innerHTML(v) {
      this._innerHTML = v;
      if (v === '') this.rows = [];
    },
    get innerHTML() {
      return this._innerHTML;
    },
    appendChild(tr) {
      this.rows.push(tr);
    }
  };
}

const recentTbody = makeTbody();
const allTbody = makeTbody();

const app = {
  currentUser: { username: 'admin', role: 'admin' },
  archiveSortCol: 'created_at',
  archiveSortDir: 'desc',
  escape(s) { return String(s || ''); },
  formatSize(n) { return `${n || 0} B`; },
  renderCategoryBadge(cat) { return cat || 'Generic'; },
  archives: [
    { id: 'arc_1', filename: 'oldest-1.tar.gz', upload_time: '2026-11-25T17:00:00+08:00', status: 'ready' }, // 09:00:00Z
    { id: 'arc_2', filename: 'mid-2.tar.gz', upload_time: '2026-11-25T10:00:00Z', status: 'ready' },       // 10:00:00Z
    { id: 'arc_3', filename: 'newest-3.tar.gz', upload_time: '2026-11-25T10:00:00.500Z', status: 'ready' } // 10:00:00.500Z
  ]
};

const sandbox = {
  window: { app, addEventListener() {} },
  document: {
    querySelector(sel) {
      if (sel === '#table-recent-archives tbody') return recentTbody;
      if (sel === '#table-all-archives tbody') return allTbody;
      return null;
    },
    createElement(tag) {
      return { tag, innerHTML: '' };
    },
    addEventListener() {}
  },
  console
};
vm.createContext(sandbox);
vm.runInContext(code, sandbox);

// 1. 默认按上传时间降序（archiveSortCol = 'created_at', archiveSortDir = 'desc'）
app.renderArchives();
assert.strictEqual(allTbody.rows.length, 3, 'all archives table should render 3 rows');
assert.ok(allTbody.rows[0].innerHTML.includes('newest-3.tar.gz'), 'first row must be newest-3.tar.gz');
assert.ok(allTbody.rows[1].innerHTML.includes('mid-2.tar.gz'), 'second row must be mid-2.tar.gz');
assert.ok(allTbody.rows[2].innerHTML.includes('oldest-1.tar.gz'), 'third row must be oldest-1.tar.gz');

// 2. 未指定排序列时同样默认按上传时间降序
app.archiveSortCol = '';
app.renderArchives();
assert.ok(allTbody.rows[0].innerHTML.includes('newest-3.tar.gz'), 'default unset sort must still put newest first');
assert.ok(allTbody.rows[2].innerHTML.includes('oldest-1.tar.gz'), 'default unset sort must still put oldest last');

// 3. 切换为升序时按上传时间升序
app.archiveSortCol = 'created_at';
app.archiveSortDir = 'asc';
app.renderArchives();
assert.ok(allTbody.rows[0].innerHTML.includes('oldest-1.tar.gz'), 'asc sort must put oldest first');
assert.ok(allTbody.rows[2].innerHTML.includes('newest-3.tar.gz'), 'asc sort must put newest last');

// 4. 按文件名排序时，同名包按上传时间降序兜底
app.archives = [
  { id: 'arc_a_old', filename: 'same.tar.gz', upload_time: '2026-11-25T08:00:00Z', status: 'ready' },
  { id: 'arc_b', filename: 'beta.tar.gz', upload_time: '2026-11-25T07:00:00Z', status: 'ready' },
  { id: 'arc_a_new', filename: 'same.tar.gz', upload_time: '2026-11-25T09:00:00Z', status: 'ready' }
];
app.archiveSortCol = 'filename';
app.archiveSortDir = 'asc';
app.renderArchives();
assert.ok(allTbody.rows[0].innerHTML.includes('beta.tar.gz'), 'filename asc must put beta first');
assert.ok(allTbody.rows[1].innerHTML.includes('arc_a_new'), 'filename tie must put newer upload first');
assert.ok(allTbody.rows[2].innerHTML.includes('arc_a_old'), 'filename tie must put older upload after newer');

console.log('PASS: test_all_archives_order.js');
