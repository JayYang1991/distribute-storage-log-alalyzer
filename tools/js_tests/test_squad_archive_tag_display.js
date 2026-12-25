require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const roots = new Map();
  const document = { activeElement: null };

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this.className = '';
      this.hidden = false;
      this.parent = null;
      this.title = '';
      this.classList = {
        _set: new Set(),
        add(cls) { this._set.add(cls); },
        remove(cls) { this._set.delete(cls); },
        contains(cls) { return this._set.has(cls); }
      };
    }
    append(...nodes) {
      nodes.forEach(node => {
        if (typeof node === 'string') {
          const t = new Element('#text');
          t.textContent = node;
          t.parent = this;
          this.children.push(t);
        } else if (node) {
          node.parent = this;
          this.children.push(node);
        }
      });
    }
    replaceChildren(...nodes) {
      this.children.forEach(c => { if (c) c.parent = null; });
      this.children = [];
      this.append(...nodes);
    }
    scrollIntoView() { this.scrolled = true; }
    querySelectorAll(selector) {
      const match = [];
      const traverse = n => {
        if (selector.startsWith('.') && n.className && n.className.includes(selector.slice(1))) match.push(n);
        if (selector.startsWith('#') && n.id === selector.slice(1)) match.push(n);
        if (n.tag === selector) match.push(n);
        n.children.forEach(traverse);
      };
      traverse(this);
      return match;
    }
  }

  const find = (root, id) => {
    if (root.id === id) return root;
    for (const child of root.children) {
      const res = find(child, id);
      if (res) return res;
    }
    return null;
  };

  document.getElementById = id => {
    for (const root of roots.values()) {
      const res = find(root, id);
      if (res) return res;
    }
    return null;
  };
  document.createElement = tag => new Element(tag);
  document.createTextNode = text => {
    const el = new Element('#text');
    el.textContent = text;
    return el;
  };

  [
    'ma-squad-tasks', 'ma-squad-tasks-tbody', 'ma-squad-tasks-empty', 'ma-squad-tasks-table',
    'ma-squad-task-archive', 'ma-squad-task-squad', 'ma-squad-task-title',
    'ma-squad-task-description', 'ma-squad-task-message', 'ma-squad-task-submit',
    'ma-squad-task-detail', 'ma-squad-task-detail-title', 'ma-squad-task-status',
    'ma-squad-task-result', 'ma-squad-task-result-content', 'ma-squad-task-result-mask',
    'btn-toggle-squad-task-expand', 'ma-squad-task-cancel', 'ma-squad-task-retry',
    'ma-squad-resume', 'ma-squad-task-stages', 'ma-squad-tasks-pagination',
    'ma-squad-tasks-count', 'ma-squad-tasks-page-info', 'ma-squad-tasks-prev',
    'ma-squad-tasks-next', 'ma-squad-tasks-search', 'ma-squad-tasks-filter-status',
    'ma-current-job-desc', 'ma-current-job-time', 'ma-current-job-status-pill',
    'ma-job-desc', 'ma-job-time', 'ma-job-status-pill', 'ma-squad-ribbon'
  ].forEach(id => {
    const node = new Element();
    node.id = id;
    roots.set(id, node);
  });

  const context = vm.createContext({
    window: { app: {} },
    document,
    console,
    setTimeout,
    clearTimeout,
    localStorage: { getItem: () => '', setItem: () => {} }
  });

  for (const name of ['core', 'multi_agent', 'squads']) {
    vm.runInContext(
      fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${name}.js`), 'utf8'),
      context
    );
  }

  const app = context.window.app;
  app.escape = val => String(val || '');
  return { app, document, get: id => document.getElementById(id) };
}

async function testArchiveTagResolutionAndDisplay() {
  const { app, get } = fixture();

  app.archives = [
    {
      id: 'arc_ceph_prod',
      filename: 'ceph-prod-20261109.tar.gz',
      tags: ['上海生产-OSD故障', '核心存储'],
      status: 'ready'
    },
    {
      id: 'arc_no_tag',
      filename: 'plain-node2.tar.gz',
      tags: [],
      status: 'ready'
    }
  ];

  // 1. 测试 getArchiveDisplayMeta 解析带标签归档
  const metaWithTag = app.getArchiveDisplayMeta('arc_ceph_prod');
  assert.equal(metaWithTag.isGeneric, false);
  assert.equal(metaWithTag.primaryTag, '上海生产-OSD故障');
  assert.equal(metaWithTag.label, '🏷️ 上海生产-OSD故障');
  assert.match(metaWithTag.title, /标签: 上海生产-OSD故障, 核心存储/);
  assert.match(metaWithTag.title, /包名: ceph-prod-20261109\.tar\.gz/);
  assert.match(metaWithTag.title, /ID: arc_ceph_prod/);

  // 2. 测试无标签归档回退为包名
  const metaNoTag = app.getArchiveDisplayMeta('arc_no_tag');
  assert.equal(metaNoTag.isGeneric, false);
  assert.equal(metaNoTag.primaryTag, '');
  assert.equal(metaNoTag.label, '📦 plain-node2.tar.gz');
  assert.match(metaNoTag.title, /包名: plain-node2\.tar\.gz/);

  // 3. 测试孤儿归档ID（未在 archives 缓存但 job 带有后端富集的 archive_tag）
  const jobEnriched = {
    archive_id: 'arc_remote_01',
    archive_tag: '北京云原生-Pod挂起',
    archive_tags: ['北京云原生-Pod挂起'],
    archive_name: 'k8s-logs.tar.gz'
  };
  const metaEnriched = app.getArchiveDisplayMeta('arc_remote_01', jobEnriched);
  assert.equal(metaEnriched.primaryTag, '北京云原生-Pod挂起');
  assert.equal(metaEnriched.label, '🏷️ 北京云原生-Pod挂起');
  assert.match(metaEnriched.title, /包名: k8s-logs\.tar\.gz/);

  // 4. 测试通用任务（无归档）
  const metaGeneric = app.getArchiveDisplayMeta('');
  assert.equal(metaGeneric.isGeneric, true);
  assert.equal(metaGeneric.label, '🌐 通用任务');

  // 5. 测试小队任务创建下拉框 populateSquadTaskArchives
  app.currentUser = { username: 'admin', role: 'admin' };
  app.api = async () => ({
    ok: true,
    json: async () => app.archives
  });
  await app.populateSquadTaskArchives();
  const selectEl = get('ma-squad-task-archive');
  assert.ok(selectEl.children.length >= 3, 'Select should contain empty option + 2 archives');
  const optionTag = selectEl.children.find(c => c.value === 'arc_ceph_prod');
  assert.ok(optionTag, 'Should find arc_ceph_prod option');
  assert.match(optionTag.textContent, /🏷️ \[上海生产-OSD故障, 核心存储\]/);
  assert.match(optionTag.textContent, /ceph-prod-20261109\.tar\.gz/);

  // 6. 测试小队任务列表渲染 renderSquadTasksTable 表格归档列
  const squadJobs = [
    {
      id: 'task_001',
      archive_id: 'arc_ceph_prod',
      title: '排查OSD故障',
      status: 'in_progress',
      squad: { name: '存储保障队' },
      issues: [{ status: 'in_progress', phase: 'analysis' }]
    },
    {
      id: 'task_002',
      archive_id: '',
      title: '编写发布清单',
      status: 'done',
      squad: { name: '运维协调队' },
      issues: [{ status: 'done', phase: 'done' }]
    }
  ];
  app.renderSquadTasksTable(squadJobs);
  const tbody = get('ma-squad-tasks');
  assert.equal(tbody.children.length, 2);

  // 校验第一行表格第4列 (归档列)
  const tr1 = tbody.children[0];
  const tdArchive1 = tr1.children[3];
  const arcSpan1 = tdArchive1.children[0];
  assert.equal(arcSpan1.textContent, '🏷️ 上海生产-OSD故障');
  assert.match(arcSpan1.title, /上海生产-OSD故障/);
  assert.equal(arcSpan1.style.color, '#38bdf8');

  // 校验第二行表格第4列 (通用任务)
  const tr2 = tbody.children[1];
  const tdArchive2 = tr2.children[3];
  const arcSpan2 = tdArchive2.children[0];
  assert.equal(arcSpan2.textContent, '🌐 通用任务');

  // 7. 测试关键词搜索过滤 filterSquadTasksTable 支持按标签过滤
  app.allSquadJobs = [
    { id: 'task_1', title: '任务1', squad: { name: '队1' }, archive_id: 'arc_ceph_prod', archive_tag: '上海生产-OSD故障' },
    { id: 'task_2', title: '任务2', squad: { name: '队2' }, archive_id: 'arc_no_tag', archive_name: 'plain.tar.gz' }
  ];
  get('ma-squad-tasks-search').value = '上海生产';
  app.filterSquadTasksTable();
  assert.equal(app._filteredSquadJobs.length, 1);
  assert.equal(app._filteredSquadJobs[0].id, 'task_1');

  // 8. 测试小队任务详情状态栏 renderSquadTask
  app.renderSquadTask({
    id: 'task_001',
    archive_id: 'arc_ceph_prod',
    symptom: 'OSD延迟高',
    squad: { name: '存储队' },
    config: { revision: 1, agents: [] },
    issues: [{ status: 'in_progress' }]
  });
  const statusEl = get('ma-squad-task-status');
  assert.match(statusEl.textContent, /关联日志 🏷️ 上海生产-OSD故障/);

  // 9. 测试 Multi-Agent 工作台顶部状态栏 updateMultiAgentCurrentJobBar
  app.updateMultiAgentCurrentJobBar({
    id: 'task_001',
    archive_id: 'arc_ceph_prod',
    kind: 'squad',
    squad: { name: '存储保障队', workflow_type: 'diagnostic' },
    issues: [{ status: 'in_progress' }]
  });
  const timeEl = get('ma-current-job-time');
  assert.match(timeEl.textContent, /📦 关联归档: 🏷️ 上海生产-OSD故障/);
  assert.match(timeEl.title, /标签: 上海生产-OSD故障/);

  // 10. 测试归档备注（remark）优先于标签和压缩包名显示（上传界面除外）
  app.archives.push({
    id: 'arc_with_remark',
    filename: 'cluster03-raw-dump.tar.gz',
    tags: ['集群03-宕机'],
    remark: '2026-12 集群03节点异常宕机排查日志',
    status: 'ready'
  });
  const metaWithRemark = app.getArchiveDisplayMeta('arc_with_remark');
  assert.equal(metaWithRemark.remark, '2026-12 集群03节点异常宕机排查日志');
  assert.equal(metaWithRemark.label, '📝 2026-12 集群03节点异常宕机排查日志');
  assert.match(metaWithRemark.title, /备注: 2026-12 集群03节点异常宕机排查日志/);
  assert.match(metaWithRemark.title, /标签: 集群03-宕机/);
  assert.match(metaWithRemark.title, /包名: cluster03-raw-dump\.tar\.gz/);

  const metaJobRemark = app.getArchiveDisplayMeta('arc_remote_remark', {
    archive_id: 'arc_remote_remark',
    archive_remark: '远端归档备注说明',
    archive_tag: '远端标签',
    archive_name: 'remote.tar.gz'
  });
  assert.equal(metaJobRemark.label, '📝 远端归档备注说明');
  assert.match(metaJobRemark.title, /包名: remote\.tar\.gz/);

  app.updateMultiAgentCurrentJobBar({
    id: 'task_remark',
    archive_id: 'arc_with_remark',
    kind: 'squad',
    squad: { name: '存储保障队', workflow_type: 'diagnostic' },
    issues: [{ status: 'in_progress' }]
  });
  assert.match(get('ma-current-job-time').textContent, /📦 关联归档: 📝 2026-12 集群03节点异常宕机排查日志/);

  await app.populateSquadTaskArchives();
  const remarkOption = get('ma-squad-task-archive').children.find(c => c.value === 'arc_with_remark');
  assert.ok(remarkOption, 'Should find arc_with_remark option');
  assert.match(remarkOption.textContent, /📝 2026-12 集群03节点异常宕机排查日志/);
  assert.match(remarkOption.title, /包名: cluster03-raw-dump\.tar\.gz/);

  console.log('✔ 所有 AI 小队任务与 AI 诊断“备注/标签优先显示”前端行为看护测试 100% 通过！');
}

testArchiveTagResolutionAndDisplay().catch(err => {
  console.error('❌ 前端看护测试失败:', err);
  process.exit(1);
});
