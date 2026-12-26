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
  escape(s) { return String(s || ''); },
  formatSize(n) { return `${n || 0} B`; },
  renderCategoryBadge(cat) { return cat || 'Generic'; },
  archives: [
    { id: 'arc_1', filename: 'oldest-1.tar.gz', upload_time: '2026-11-01T00:00:00Z', status: 'ready' },
    { id: 'arc_2', filename: 'old-2.tar.gz', upload_time: '2026-11-02T00:00:00Z', status: 'ready' },
    { id: 'arc_3', filename: 'mid-3.tar.gz', upload_time: '2026-11-03T00:00:00Z', status: 'ready' },
    { id: 'arc_4', filename: 'recent-4.tar.gz', upload_time: '2026-11-04T00:00:00Z', status: 'ready' },
    { id: 'arc_5', filename: 'recent-5.tar.gz', upload_time: '2026-11-05T00:00:00Z', status: 'ready' },
    { id: 'arc_6', filename: 'recent-6.tar.gz', upload_time: '2026-11-06T00:00:00Z', status: 'ready' },
    { id: 'arc_7', filename: 'newest-7.tar.gz', upload_time: '2026-11-07T00:00:00Z', status: 'ready' }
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

app.renderArchives();

assert.strictEqual(recentTbody.rows.length, 5, 'recent archives table should render 5 rows');
assert.ok(recentTbody.rows[0].innerHTML.includes('newest-7.tar.gz'), 'first row in recent archives must be newest-7.tar.gz');
assert.ok(recentTbody.rows[4].innerHTML.includes('mid-3.tar.gz'), 'fifth row in recent archives must be mid-3.tar.gz');
assert.ok(!recentTbody.rows.some((r) => r.innerHTML.includes('oldest-1.tar.gz')), 'oldest-1.tar.gz must not appear in recent 5');

// Verify tagged archives show tag name(s) instead of package filename, while untagged archives fall back to filename.
app.archives = [
  { id: 'arc_tag', filename: 'internal-pkg-99.tar.gz', tags: ['prod-osd-timeout'], upload_time: '2026-11-08T00:00:00Z', status: 'ready' },
  { id: 'arc_notag', filename: 'untagged-pkg-100.tar.gz', tags: [], upload_time: '2026-11-07T00:00:00Z', status: 'ready' }
];
app.renderArchives();
const taggedFirstCell = recentTbody.rows[0].innerHTML.split('</td>')[0];
const taggedText = taggedFirstCell.replace(/<[^>]+>/g, ' ');
assert.ok(taggedText.includes('prod-osd-timeout'), 'tagged recent archive must display tag name');
assert.ok(!taggedText.includes('internal-pkg-99.tar.gz'), 'tagged recent archive must not display package filename');
const untaggedFirstCell = recentTbody.rows[1].innerHTML.split('</td>')[0];
assert.ok(untaggedFirstCell.replace(/<[^>]+>/g, ' ').includes('untagged-pkg-100.tar.gz'), 'untagged recent archive must fall back to filename');

console.log('PASS: test_recent_archives_order.js');
