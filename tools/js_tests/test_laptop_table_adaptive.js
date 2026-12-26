require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const cssPath = path.join(__dirname, '../../internal/web/static/css/style.css');
  const html = fs.readFileSync(htmlPath, 'utf8');
  const css = fs.readFileSync(cssPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构与自适应表头看护
  // ========================================================
  console.log('[Test 1] 验证静态 HTML 归档列表表头自适应收敛结构...');

  // (1) 仪表盘最近上传表格 (7 列)
  assert.ok(html.includes('id="table-recent-archives" class="table-adaptive"'), 'table-recent-archives must have class table-adaptive');
  const recentTableBlock = html.substring(html.indexOf('id="table-recent-archives"'), html.indexOf('</table>', html.indexOf('id="table-recent-archives"')));
  const recentThMatches = recentTableBlock.match(/<th>/g);
  assert.ok(recentThMatches && recentThMatches.length >= 6, 'recent archives table must have compacted columns');
  assert.ok(recentTableBlock.includes('<th>标签</th>'), 'recent table must have 标签');
  assert.ok(recentTableBlock.includes('数据规模'), 'recent table must have 数据规模');
  assert.ok(recentTableBlock.includes('上传信息'), 'recent table must have 上传信息');

  // (2) 归档包全量管理列表 (8 列)
  assert.ok(html.includes('id="table-all-archives" class="table-adaptive"'), 'table-all-archives must have class table-adaptive');
  const allTableBlock = html.substring(html.indexOf('id="table-all-archives"'), html.indexOf('</table>', html.indexOf('id="table-all-archives"')));
  assert.ok(allTableBlock.includes('sort-icon-filename'), 'sort-icon-filename must exist');
  assert.ok(allTableBlock.includes('sort-icon-category'), 'sort-icon-category must exist');
  assert.ok(allTableBlock.includes('sort-icon-size'), 'sort-icon-size must exist');
  assert.ok(allTableBlock.includes('sort-icon-created_at'), 'sort-icon-created_at must exist');
  assert.ok(allTableBlock.includes('sort-icon-status'), 'sort-icon-status must exist');
  assert.ok(allTableBlock.includes('标签与备注'), 'all table must have 标签与备注');
  assert.ok(allTableBlock.includes('存放位置'), 'all table must have 存放位置');
  console.log('✔ 测试用例 1 通过！HTML 复合列头与排序标记完整性校验通过。');

  // ========================================================
  // 2. CSS 自适应与多端响应式规则看护
  // ========================================================
  console.log('[Test 2] 验证 CSS 自适应与笔记本响应式规则...');
  assert.ok(css.includes('.table-adaptive'), 'style.css must define .table-adaptive');
  assert.ok(css.includes('.archive-scale-cell'), 'style.css must define .archive-scale-cell');
  assert.ok(css.includes('.archive-upload-cell'), 'style.css must define .archive-upload-cell');
  assert.ok(css.includes('.archive-name-cell'), 'style.css must define .archive-name-cell');
  assert.ok(css.includes('.archive-action-desktop'), 'style.css must define .archive-action-desktop');
  assert.ok(css.includes('.archive-dropdown-desktop-item'), 'style.css must define .archive-dropdown-desktop-item');
  assert.ok(css.includes('@media (max-width: 1536px)'), 'style.css must include 1536px laptop breakpoint');
  assert.ok(css.includes('archive-action-desktop {\n    display: none !important;'), '1536px breakpoint must collapse desktop action buttons into dropdown');
  console.log('✔ 测试用例 2 通过！CSS 响应式流式布局规则校验通过。');

  // ========================================================
  // 3. JS 动态渲染 12 项字段 100% 全保真断言 (Node.js 模拟 DOM)
  // ========================================================
  console.log('[Test 3] 验证 archives.js 动态渲染下 12 项字段 100% 完整保留...');

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.innerHTML = '';
      this.textContent = '';
      this.className = '';
    }
    appendChild(child) {
      this.children.push(child);
    }
  }

  const recentTbody = new Element('tbody');
  const allTbody = new Element('tbody');

  const app = {};
  const context = {
    app: app,
    window: {
      app: app,
      addEventListener: () => {}
    },
    document: {
      querySelector: (selector) => {
        if (selector === '#table-recent-archives tbody') return recentTbody;
        if (selector === '#table-all-archives tbody') return allTbody;
        return null;
      },
      querySelectorAll: () => [],
      getElementById: () => null,
      createElement: (tag) => new Element(tag),
      addEventListener: () => {}
    },
    console: { log: () => {}, warn: () => {}, error: () => {} },
    Date: Date,
    localStorage: { getItem: () => null, setItem: () => {} }
  };
  context.window.window = context.window;
  context.window.document = context.document;

  const archivesCode = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/archives.js'), 'utf8');
  vm.createContext(context);
  vm.runInContext(archivesCode, context);
  // app is now populated from archives.js

  // 基础辅助函数 Mock
  app.escape = String;
  app.formatBytes = (bytes) => `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  app.currentUser = { username: 'admin', role: 'admin' };
  app.categoryDisplayNames = { ceph_storage: 'Ceph 存储集群' };

  // 构造涵盖全量 12 项字段的复杂测试用例
  const mockArchive = {
    id: 'arch-ceph-20261105-001',
    filename: 'ceph_cluster_osd3_failure.tar.gz',
    format: 'tar.gz',
    category: 'ceph_storage',
    username: 'sre_admin',
    size: 47448064, // ~45.2 MB
    file_count: 18,
    total_lines: 1245890,
    storage_node_name: 'node-storage-01',
    extract_path: '/data/archives/extracted/ceph_osd3',
    status: 'ready',
    pinned: true,
    applied_extract_script_name: 'ceph_osd_v2',
    tags: ['p0', 'osd_down', 'critical'],
    remark: 'OSD.3 坏道导致心跳超时与次生慢请求',
    upload_time: '2026-11-05T07:15:00Z'
  };

  app.archives = [mockArchive];
  app.renderArchives();

  // (1) 校验仪表盘 recentTbody 渲染 (7 列)
  assert.equal(recentTbody.children.length, 1, 'recentTbody must have 1 row');
  const recentRowHtml = recentTbody.children[0].innerHTML;
  const recentCellCount = (recentRowHtml.match(/<td/g) || []).length;
  assert.equal(recentCellCount, 7, `recent row must have exactly 7 cells, got ${recentCellCount}`);
  const recentFirstCell = recentRowHtml.split('</td>')[0];
  const recentFirstCellText = recentFirstCell.replace(/<[^>]+>/g, ' ');
  assert.ok(recentFirstCellText.includes('p0') && recentFirstCellText.includes('osd_down') && recentFirstCellText.includes('critical'),
    'recent row must display tag names when archive has tags');
  assert.ok(!recentFirstCellText.includes('ceph_cluster_osd3_failure.tar.gz'),
    'recent row must not display archive filename when archive has tags');
  assert.ok(recentFirstCell.includes('badge-tag'), 'recent row tags should use badge-tag');

  // (2) 校验归档全量管理 allTbody 渲染 (8 列)
  assert.equal(allTbody.children.length, 1, 'allTbody must have 1 row');
  const allRowHtml = allTbody.children[0].innerHTML;
  const allCellCount = (allRowHtml.match(/<td/g) || []).length;
  assert.equal(allCellCount, 8, `all archives row must have exactly 8 cells, got ${allCellCount}`);

  // (3) 核心断言：12 项字段必须 100% 存在于渲染的 HTML 字符串中（零信息丢失）
  assert.ok(allRowHtml.includes('ceph_cluster_osd3_failure.tar.gz'), '字段1: 文件名必须完整呈现');
  assert.ok(allRowHtml.includes('🔒 已保护'), '字段2: 锁定保护状态必须完整呈现');
  assert.ok(allRowHtml.includes('脚本: ceph_osd_v2'), '字段3: 定制解压脚本名必须完整呈现');
  assert.ok(allRowHtml.includes('ceph_storage'), '字段4: 匹配分类必须完整呈现');
  assert.ok(allRowHtml.includes('p0') && allRowHtml.includes('osd_down'), '字段5: 业务标签必须完整呈现');
  assert.ok(allRowHtml.includes('OSD.3 坏道导致心跳超时'), '字段6: 运维备注必须完整呈现');
  assert.ok(allRowHtml.includes('.tar.gz'), '字段7: 压缩包格式必须完整呈现');
  assert.ok(allRowHtml.includes('45.25 MB'), '字段8: 文件大小必须完整呈现');
  assert.ok(allRowHtml.includes('18 文件'), '字段9: 解压文件总数必须完整呈现');
  assert.ok(allRowHtml.includes('1,245,890 行'), '字段10: 日志总行数必须完整呈现');
  assert.ok(allRowHtml.includes('node-storage-01'), '字段11: 存放节点名称必须完整呈现');
  assert.ok(allRowHtml.includes('sre_admin'), '字段12: 上传用户名必须完整呈现');

  // (4) 动作完整性断言
  assert.ok(!allRowHtml.includes('openArchiveCopilot'), '已移除的 Copilot 按钮不得再出现');
  assert.ok(allRowHtml.includes('openArchiveChartsGallery'), '图表全景入口必须存在');
  assert.ok(allRowHtml.includes('viewFiles'), '文件浏览入口必须存在');
  assert.ok(allRowHtml.includes('archive-dropdown'), '下拉收敛菜单必须存在');
  assert.ok(allRowHtml.includes('archive-dropdown-desktop-item'), '收敛项自适应展开类必须存在');

  console.log('✔ 测试用例 3 通过！12 项属性 100% 全保真呈现，动作全量完备，零信息丢失！');
  console.log('🎉 笔记本自适应与全保真表格渲染看护测试全部通过！');
}

run().catch(err => {
  console.error("❌ test_laptop_table_adaptive 运行失败:", err);
  process.exit(1);
});
