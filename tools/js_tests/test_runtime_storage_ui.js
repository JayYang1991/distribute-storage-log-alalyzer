require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

async function run() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 静态 HTML 结构看护
  // ========================================================
  // (1) 表格表头增加“磁盘与任务空间”列
  assert.ok(html.includes('<th>磁盘与任务空间</th>'), 'runtimes table header must include 磁盘与任务空间 column');

  // (2) 存储与任务空间管理模态框
  assert.ok(html.includes('id="modal-runtime-storage"'), 'modal-runtime-storage must exist');
  assert.ok(html.includes('id="runtime-storage-node-badge"'), 'runtime-storage-node-badge must exist');
  assert.ok(html.includes('id="runtime-storage-mount"'), 'runtime-storage-mount must exist');
  assert.ok(html.includes('id="runtime-storage-bar"'), 'runtime-storage-bar must exist');
  assert.ok(html.includes('id="runtime-storage-used"'), 'runtime-storage-used must exist');
  assert.ok(html.includes('id="runtime-storage-total"'), 'runtime-storage-total must exist');
  assert.ok(html.includes('id="runtime-storage-free"'), 'runtime-storage-free must exist');
  assert.ok(html.includes('id="runtime-storage-percent"'), 'runtime-storage-percent must exist');
  assert.ok(html.includes('id="runtime-storage-task-bytes"'), 'runtime-storage-task-bytes must exist');
  assert.ok(html.includes('id="runtime-storage-task-count"'), 'runtime-storage-task-count must exist');
  assert.ok(html.includes('id="runtime-storage-task-files"'), 'runtime-storage-task-files must exist');

  // (3) 清理控制表单项
  assert.ok(html.includes('id="runtime-clean-older-than"'), 'runtime-clean-older-than select must exist');
  assert.ok(html.includes('id="runtime-clean-job-key"'), 'runtime-clean-job-key input must exist');
  assert.ok(html.includes('id="runtime-clean-dry-run"'), 'runtime-clean-dry-run checkbox must exist');
  assert.ok(html.includes('id="btn-runtime-trigger-clean"'), 'btn-runtime-trigger-clean button must exist');
  assert.ok(html.includes('id="runtime-clean-status"'), 'runtime-clean-status must exist');

  // (4) 任务明细列表
  assert.ok(html.includes('id="runtime-storage-tasks-tbody"'), 'runtime-storage-tasks-tbody must exist');

  // ========================================================
  // 2. 前端 JS 逻辑与渲染行为看护 (Node.js 模拟 DOM)
  // ========================================================
  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.children = [];
      this.style = {};
      this.dataset = {};
      this.attributes = {};
      this._textContent = '';
      this.classes = new Set();
    }
    get textContent() {
      if (this.children.length > 0) {
        return this.children.map(c => (typeof c === 'string' ? c : (c.textContent || ''))).join(' ');
      }
      return this._textContent || '';
    }
    set textContent(v) {
      this._textContent = String(v ?? '');
    }
    get className() {
      return [...this.classes].join(' ');
    }
    set className(v) {
      this.classes = new Set(String(v || '').split(/\s+/).filter(Boolean));
    }
    appendChild(node) {
      this.children.push(node);
      return node;
    }
    append(...nodes) {
      this.children.push(...nodes);
    }
    replaceChildren(...nodes) {
      this.children = [...nodes];
      this._textContent = '';
    }
    setAttribute(name, value) {
      this.attributes[name] = value;
    }
  }

  const elements = new Map();
  for (const match of html.matchAll(/<(\w+)[^>]*\bid="([^"]+)"[^>]*>/g)) {
    const element = new Element(match[1]);
    element.id = match[2];
    elements.set(match[2], element);
  }

  const get = id => elements.get(id) || null;
  const context = {
    window: { app: {}, location: { origin: 'https://manager.test' } },
    localStorage: { getItem: () => null, setItem: () => {} },
    document: {
      addEventListener() {},
      getElementById: get,
      createElement: tag => new Element(tag),
    },
    console,
    setTimeout: callback => callback,
    clearTimeout: () => {},
  };

  vm.createContext(context);
  for (const mod of ['core', 'rules', 'multi_agent', 'squads']) {
    const code = fs.readFileSync(path.join(__dirname, `../../internal/web/static/js/modules/${mod}.js`), 'utf8');
    vm.runInContext(code, context);
  }

  const app = context.window.app;
  assert.ok(typeof app.renderRuntimeStorageData === 'function', 'renderRuntimeStorageData must be a function');

  // 测试用例 1: 真实 Go 后端序列化结构 (size_bytes, issue_key, path, residual)
  const testPayload = {
    storage: {
      disk_mount_point: '/data/disk1',
      disk_total_bytes: 100 * 1024 * 1024 * 1024,
      disk_used_bytes: 40 * 1024 * 1024 * 1024,
      disk_free_bytes: 60 * 1024 * 1024 * 1024,
      disk_used_percent: 40.0,
      task_bytes: 5 * 1024 * 1024,
      task_count: 3,
      task_files: 17,
      other_state_bytes: 1024 * 1024,
      updated_at: '2026-11-05T01:00:00Z',
      tasks: [
        {
          job_key: 'job-cluster-timeout',
          issue_key: 'issue-osd-down',
          instance_id: 'inst-active-001',
          path: 'rt1/job-cluster-timeout/issue-osd-down/inst-active-001',
          size_bytes: 3 * 1024 * 1024,
          file_count: 12,
          mod_time: '2026-11-05T01:00:00Z',
          is_active: true,
          residual: false,
        },
        {
          job_key: 'job-orphan-residual',
          issue_key: 'residual',
          instance_id: 'inst-aborted-002',
          path: 'job-orphan-residual/inst-aborted-002',
          size_bytes: 2 * 1024 * 1024,
          file_count: 5,
          mod_time: '2026-11-04T12:00:00Z',
          is_active: false,
          residual: true,
        },
        {
          job_key: 'job-legacy-compatible',
          issue_id: 'issue-compat-999',
          instance_id: 'inst-compat-003',
          bytes: 1024 * 1024, // 仅含 bytes 字段
          file_count: 1,
          mod_time: '2026-11-03T10:00:00Z',
          is_active: false,
        },
      ],
    },
  };

  app.renderRuntimeStorageData(testPayload);

  // 验证概览数据
  assert.equal(get('runtime-storage-mount').textContent, '/data/disk1');
  assert.ok(get('runtime-storage-task-bytes').textContent.includes('5.00 MB'), 'total task bytes must be formatted');
  assert.equal(get('runtime-storage-task-count').textContent, '3');
  assert.equal(get('runtime-storage-task-files').textContent, '17');
  assert.ok(get('runtime-storage-updated').textContent.includes('其他状态缓存'), 'other state cache must be reported');

  // 验证表格行数据
  const tbody = get('runtime-storage-tasks-tbody');
  assert.equal(tbody.children.length, 3, 'tbody must render exactly 3 task rows');

  // Row 1: Active task
  const row1Text = tbody.children[0].textContent;
  assert.ok(row1Text.includes('job-cluster-timeout'), 'row 1 must have job key');
  assert.ok(row1Text.includes('issue-osd-down'), 'row 1 must display issue_key (not omitted)');
  assert.ok(row1Text.includes('📁 rt1/job-cluster-timeout/issue-osd-down/inst-active-001'), 'row 1 must display relative path');
  assert.ok(row1Text.includes('3.00 MB'), 'row 1 size must be 3.00 MB, NOT 0 B');
  assert.ok(!row1Text.includes('0 B'), 'row 1 size must not be 0 B');
  assert.ok(row1Text.includes('🟢 执行中 (受保护)'), 'row 1 must have active badge');

  // Row 2: Residual task
  const row2Text = tbody.children[1].textContent;
  assert.ok(row2Text.includes('job-orphan-residual'), 'row 2 must have job key');
  assert.ok(row2Text.includes('📁 job-orphan-residual/inst-aborted-002'), 'row 2 must display residual path');
  assert.ok(row2Text.includes('2.00 MB'), 'row 2 size must be 2.00 MB, NOT 0 B');
  assert.ok(row2Text.includes('⚠ 残留目录 (可清理)'), 'row 2 must display residual badge');

  // Row 3: Legacy bytes compatibility
  const row3Text = tbody.children[2].textContent;
  assert.ok(row3Text.includes('job-legacy-compatible'), 'row 3 must have job key');
  assert.ok(row3Text.includes('issue-compat-999'), 'row 3 must fallback to issue_id');
  assert.ok(row3Text.includes('1.00 MB'), 'row 3 size must read bytes and be 1.00 MB');

  console.log('✔ 客户端任务空间与磁盘容量 Web 界面静态结构与前端函数看护全部通过！');
}

run().catch(err => {
  console.error('❌ 测试运行失败:', err);
  process.exit(1);
});
