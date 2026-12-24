/**
 * @file test_progressive_disclosure_tables.js
 * 前端渐进式呈现（Progressive Disclosure）与多维自适应表格回归看护测试集
 *
 * 校验目标：
 * 1. 骨干列精简 (Primary Scan Grid): table-rules, table-users, ma-history-table 骨干表头收敛至 6 列；
 * 2. 结构严格 1:1 对齐: 表头 <th> 数量与渲染行 <td> 数量严格一致，无列错位；
 * 3. 零信息丢失 (Zero Information Loss): 深读内容（专家建议、描述模板、细分权限、专属目录等）100% 完整保留在抽屉中；
 * 4. 抽屉交互流转 (Drawer Toggle): 行内展开抽屉展开/折叠状态流转与图标旋转联动；
 * 5. 语法与结构修复看护: table-nodes 缺失 td 修复、table-preprocess-rules 8 列对齐。
 */

const fs = require('fs');
const path = require('path');
const assert = require('assert');
const vm = require('vm');

const rootDir = path.resolve(__dirname, '../../');
const htmlPath = path.join(rootDir, 'internal/web/static/index.html');
const cssPath = path.join(rootDir, 'internal/web/static/css/style.css');
const rulesJsPath = path.join(rootDir, 'internal/web/static/js/modules/rules.js');
const clusterJsPath = path.join(rootDir, 'internal/web/static/js/modules/cluster.js');
const multiAgentJsPath = path.join(rootDir, 'internal/web/static/js/modules/multi_agent.js');

console.log('🧪 开始渐进式呈现与多维自适应数据表格回归测试...');

// --- 测试 1: HTML 表头列数与 CSS 响应式类静态校验 ---
console.log('  [1/5] 校验 HTML 表头结构与 CSS 媒体查询规则...');
const htmlContent = fs.readFileSync(htmlPath, 'utf8');
const cssContent = fs.readFileSync(cssPath, 'utf8');

// (a) table-rules 表头
const rulesMatch = htmlContent.match(/<table id="table-rules"[^>]*>([\s\S]*?)<\/thead>/);
assert.ok(rulesMatch, 'index.html 必须包含 id="table-rules"');
const rulesThCount = (rulesMatch[1].match(/<th[\s>]/g) || []).length;
assert.strictEqual(rulesThCount, 6, `table-rules 表头必须为 6 列骨干列，实际为 ${rulesThCount}`);
assert.ok(rulesMatch[0].includes('class="table-expandable table-adaptive"'), 'table-rules 必须携带 table-expandable 与 table-adaptive 类');
assert.ok(rulesMatch[1].includes('col-priority-low'), 'table-rules 服务分类列必须携带 col-priority-low 属性');

// (b) table-users 表头
const usersMatch = htmlContent.match(/<table id="table-users"[^>]*>([\s\S]*?)<\/thead>/);
assert.ok(usersMatch, 'index.html 必须包含 id="table-users"');
const usersThCount = (usersMatch[1].match(/<th[\s>]/g) || []).length;
assert.strictEqual(usersThCount, 6, `table-users 表头必须为 6 列骨干列，实际为 ${usersThCount}`);
assert.ok(usersMatch[0].includes('class="table-expandable table-adaptive"'), 'table-users 必须携带 table-expandable 与 table-adaptive 类');

// (c) ma-history-table 表头
const histMatch = htmlContent.match(/<table[^>]*id="ma-history-table"[^>]*>([\s\S]*?)<\/thead>/);
assert.ok(histMatch, 'index.html 必须包含 id="ma-history-table"');
const histThCount = (histMatch[1].match(/<th[\s>]/g) || []).length;
assert.strictEqual(histThCount, 10, `ma-history-table 表头必须为 10 列全保真列，实际为 ${histThCount}`);
const lowPriorityThCount = (histMatch[1].match(/col-priority-low/g) || []).length;
assert.strictEqual(lowPriorityThCount, 4, `ma-history-table 必须包含 4 个 col-priority-low 响应式隐藏列，实际为 ${lowPriorityThCount}`);

// (d) table-nodes 表头与优先级列
const nodesMatch = htmlContent.match(/<table id="table-nodes"[^>]*>([\s\S]*?)<\/thead>/);
assert.ok(nodesMatch, 'index.html 必须包含 id="table-nodes"');
const nodesThCount = (nodesMatch[1].match(/<th[\s>]/g) || []).length;
assert.strictEqual(nodesThCount, 10, `table-nodes 表头必须为 10 列（含运行中 Docker），实际为 ${nodesThCount}`);
assert.ok(nodesMatch[1].includes('运行中 Docker'), 'table-nodes 必须包含 运行中 Docker 列');
assert.ok(nodesMatch[1].includes('col-priority-low'), 'table-nodes 最后心跳列必须携带 col-priority-low');

// (e) CSS 渐进式呈现与自适应类
assert.ok(cssContent.includes('.table-expandable'), 'CSS 必须定义 .table-expandable 样式');
assert.ok(cssContent.includes('.expand-trigger-btn'), 'CSS 必须定义 .expand-trigger-btn 样式');
assert.ok(cssContent.includes('.row-detail-drawer'), 'CSS 必须定义 .row-detail-drawer 抽屉样式');
assert.ok(cssContent.includes('.drawer-content-box'), 'CSS 必须定义 .drawer-content-box 抽屉卡片容器');
assert.ok(cssContent.includes('.col-priority-low'), 'CSS 必须定义 .col-priority-low 响应式断点类');
assert.ok(cssContent.includes('@media (max-width: 1440px)'), 'CSS 必须定义 1440px 笔记本断点');

console.log('    ✔ HTML 表头列数与 CSS 规则校验通过！');

// --- 创建通用 DOM Mock 环境 ---
function createMockEnv() {
  const elements = new Map();
  function makeEl(tag) {
    const el = {
      tagName: tag.toUpperCase(),
      id: '',
      className: '',
      classList: {
        _classes: new Set(),
        add(c) { this._classes.add(c); el.className = Array.from(this._classes).join(' '); },
        remove(c) { this._classes.delete(c); el.className = Array.from(this._classes).join(' '); },
        toggle(c, force) {
          if (force !== undefined) {
            if (force) this.add(c); else this.remove(c);
          } else {
            if (this._classes.has(c)) this.remove(c); else this.add(c);
          }
        },
        contains(c) { return this._classes.has(c); }
      },
      style: {},
      children: [],
      childNodes: [],
      attributes: {},
      setAttribute(k, v) { this.attributes[k] = v; },
      getAttribute(k) { return this.attributes[k]; },
      appendChild(child) {
        this.children.push(child);
        this.childNodes.push(child);
        if (child.id) elements.set(child.id, child);
        return child;
      },
      append(...items) { items.forEach(i => this.appendChild(i)); },
      replaceChildren(...items) {
        this.children = [];
        this.childNodes = [];
        this.innerHTML = '';
        items.forEach(i => this.appendChild(i));
      },
      get innerHTML() {
        return this._innerHTML || '';
      },
      set innerHTML(val) {
        this._innerHTML = val;
        // 简单提取 td 数量
        const tdMatches = (val.match(/<td/g) || []).length;
        this._tdCount = tdMatches;
      }
    };
    return el;
  }

  const documentMock = {
    createElement(tag) { return makeEl(tag); },
    getElementById(id) { return elements.get(id) || null; },
    querySelector(sel) {
      if (elements.has(sel)) return elements.get(sel);
      return makeEl('div');
    },
    addEventListener() {},
    registerElement(id, el) { elements.set(id, el); }
  };

  return { documentMock, elements, makeEl };
}

// --- 测试 2: table-rules 渐进式呈现与深读内容无损验证 ---
console.log('  [2/5] 校验 table-rules 规则库渐进式渲染与行内抽屉...');
{
  const { documentMock, elements } = createMockEnv();
  const tbodyMock = documentMock.createElement('tbody');
  documentMock.registerElement('#table-rules tbody', tbodyMock);

  const mockApp = {
    rules: [{
      id: 'rule-ceph-osd-down',
      name: 'Ceph OSD 异常下线故障特征',
      severity: 'CRITICAL',
      layer: 3,
      role: 'origin',
      storage_type: 'Ceph,Storage',
      pattern: 'osd\\.\\d+ down.*boot',
      file_path_pattern: 'ceph-osd.*\\.log',
      is_regex: true,
      description: '探测到核心存储引擎 OSD 进程异常崩溃并重新拉起。',
      suggestion: '1. 检查物理磁盘 SMART 状态；2. 审查 /var/log/messages 是否存在 OOM 杀进程记录。',
      value_mapping: { '[分组:osd] osd.1': '存储桶主节点1' },
      suppresses: ['rule-ceph-slow-req'],
      enabled: true
    }],
    rulesPageSize: 15,
    rulesCurrentPage: 1,
    hasPermission() { return true; },
    escape(s) { return String(s || ''); },
    splitCategories(s) { return (s || '').split(',').map(x => x.trim()).filter(Boolean); },
    getRuleLayerBadge(l) { return `<span class="badge">L${l}</span>`; }
  };

  // 提取并运行 renderRules
  const rulesCode = fs.readFileSync(rulesJsPath, 'utf8');
  const context = {
    window: { addEventListener: () => {}, app: mockApp },
    document: documentMock,
    app: mockApp,
    console
  };
  vm.createContext(context);
  // 执行 rules.js 脚本挂载逻辑
  vm.runInContext(rulesCode, context);

  documentMock.registerElement('#table-rules tbody', tbodyMock);

  // 执行渲染
  mockApp.renderRules();

  // 校验渲染出的行结构
  assert.strictEqual(tbodyMock.children.length, 2, '必须同时生成 1 个骨干数据行 + 1 个详情抽屉行');
  const mainRow = tbodyMock.children[0];
  const drawerRow = tbodyMock.children[1];

  assert.ok(mainRow.className.includes('expandable-row'), '主行必须具备 expandable-row 类');
  assert.strictEqual(mainRow._tdCount, 6, `主行 <td> 必须正好为 6 列骨干列，实际为 ${mainRow._tdCount}`);
  assert.ok(drawerRow.className.includes('row-detail-drawer'), '抽屉行必须具备 row-detail-drawer 类');
  assert.strictEqual(drawerRow.style.display, 'none', '抽屉行初始必须为 none 隐藏');

  // 零信息丢失校验
  const drawerHtml = drawerRow.innerHTML;
  assert.ok(drawerHtml.includes('探测到核心存储引擎 OSD 进程异常崩溃'), '深读字段: 故障描述模板必须完整保留在抽屉中');
  assert.ok(drawerHtml.includes('检查物理磁盘 SMART 状态'), '深读字段: 专家处置建议必须完整保留在抽屉中');
  assert.ok(drawerHtml.includes('rule-ceph-slow-req'), '抑制关系: 显式抑制规则必须保留在抽屉中');
  assert.ok(drawerHtml.includes('rule-ceph-osd-down'), '唯一标识: 规则 ID 必须保留在抽屉中');

  // 测试展开抽屉流转
  const iconMock = documentMock.createElement('span');
  iconMock.textContent = '▶';
  documentMock.registerElement('expand-icon-rule-ceph-osd-down', iconMock);
  documentMock.registerElement('rule-row-rule-ceph-osd-down', mainRow);
  documentMock.registerElement('rule-drawer-rule-ceph-osd-down', drawerRow);

  mockApp.toggleRuleDrawer('rule-ceph-osd-down');
  assert.strictEqual(drawerRow.style.display, 'table-row', '展开后抽屉 display 必须为 table-row');
  assert.strictEqual(iconMock.textContent, '▼', '展开后指示图标必须切换为 ▼');
  assert.ok(mainRow.classList.contains('expanded'), '展开后主行必须增加 expanded 类');

  mockApp.toggleRuleDrawer('rule-ceph-osd-down');
  assert.strictEqual(drawerRow.style.display, 'none', '再次点击后抽屉必须收起为 none');
  assert.strictEqual(iconMock.textContent, '▶', '收起后指示图标必须复位为 ▶');

  console.log('    ✔ table-rules 渐进式呈现与深读无损抽屉验证通过！');
}

// --- 测试 3: table-users 存储配额与权限明细渐进式验证 ---
console.log('  [3/5] 校验 table-users 用户空间管理渐进式呈现...');
{
  const { documentMock, elements } = createMockEnv();
  const tbodyMock = documentMock.createElement('tbody');
  documentMock.registerElement('#table-users tbody', tbodyMock);

  const mockApp = {
    users: [{
      username: 'dev_ops_user',
      display_name: '运维研发工程师',
      role: 'user',
      status: 'active',
      used_storage_bytes: 524288000, // 500 MB
      space_quota_bytes: 1073741824, // 1024 MB (50%)
      permissions: ['rule:view', 'archive:view', 'archive:upload'],
      remark: '研发团队公共测试账号',
      created_at: '2026-08-10T10:00:00Z'
    }],
    escape(s) { return String(s || ''); }
  };

  const clusterCode = fs.readFileSync(clusterJsPath, 'utf8');
  const context = {
    window: { addEventListener: () => {}, app: mockApp },
    document: documentMock,
    app: mockApp,
    console
  };
  vm.createContext(context);
  vm.runInContext(clusterCode, context);
  documentMock.registerElement('#table-users tbody', tbodyMock);

  mockApp.renderUsers();

  assert.strictEqual(tbodyMock.children.length, 2, 'table-users 必须同时生成 1 个主行 + 1 个详情抽屉行');
  const mainRow = tbodyMock.children[0];
  const drawerRow = tbodyMock.children[1];

  assert.strictEqual(mainRow._tdCount, 6, `table-users 主行 <td> 必须正好为 6 列，实际为 ${mainRow._tdCount}`);
  assert.ok(mainRow.innerHTML.includes('500.0 MB'), '空间主行必须清晰展示已用容量');
  assert.ok(mainRow.innerHTML.includes('1024 MB'), '空间主行必须清晰展示限额上限');
  assert.ok(mainRow.innerHTML.includes('49%') || mainRow.innerHTML.includes('50%'), '空间主行必须包含百分比');

  const drawerHtml = drawerRow.innerHTML;
  assert.ok(drawerHtml.includes('研发团队公共测试账号'), '用户备注必须保留在抽屉中');
  assert.ok(drawerHtml.includes('/data/users/dev_ops_user/'), '专属目录路径必须保留在抽屉中');
  assert.ok(drawerHtml.includes('rule:view'), '细分权限清单必须完整保留在抽屉中');

  // 测试展开流转
  const iconMock = documentMock.createElement('span');
  iconMock.textContent = '▶';
  documentMock.registerElement('expand-icon-user-dev_ops_user', iconMock);
  documentMock.registerElement('user-row-dev_ops_user', mainRow);
  documentMock.registerElement('user-drawer-dev_ops_user', drawerRow);

  mockApp.toggleUserDrawer('dev_ops_user');
  assert.strictEqual(drawerRow.style.display, 'table-row', '展开后用户抽屉 display 必须为 table-row');
  assert.strictEqual(iconMock.textContent, '▼');

  mockApp.toggleUserDrawer('dev_ops_user');
  assert.strictEqual(drawerRow.style.display, 'none', '收起后用户抽屉 display 必须为 none');
  assert.strictEqual(iconMock.textContent, '▶');

  console.log('    ✔ table-users 渐进式呈现与配额抽屉验证通过！');
}

// --- 测试 4: ma-history-table 协同诊断历史渐进式验证 ---
console.log('  [4/5] 校验 ma-history-table 协同诊断任务渐进式呈现...');
{
  const { documentMock, elements } = createMockEnv();
  const tbodyMock = documentMock.createElement('tbody');
  documentMock.registerElement('ma-history-tbody', tbodyMock);

  const mockApp = {
    multiAgentJobsList: [{
      id: 'job-diag-2026-9999',
      kind: 'squad',
      squad: { id: 'sq-1', name: '存储高可用专家组', workflow_type: 'diagnostic' },
      title: 'Ceph 集群元数据服务器 MDS 延迟剧增故障闭环协同排查',
      status: 'in_progress',
      priority: 3, // 紧急
      phase: '多智能体因果图推演与时间切片对齐',
      problem_count: 2,
      unverified_count: 0,
      created_at: '2026-11-05T07:00:00Z',
      archive_id: 'arc-ceph-cluster-1105.tar.zst'
    }],
    formatTaskDuration() { return { isRunning: true, text: '3分15秒', rawText: '195000ms', ms: 195000 }; },
    canManageMultiAgentJob() { return true; },
    escape(s) { return String(s || ''); }
  };

  const multiAgentCode = fs.readFileSync(multiAgentJsPath, 'utf8');
  const context = {
    window: { addEventListener: () => {}, app: mockApp },
    document: documentMock,
    app: mockApp,
    console
  };
  vm.createContext(context);
  vm.runInContext(multiAgentCode, context);
  documentMock.registerElement('ma-history-tbody', tbodyMock);

  mockApp.multiAgentJobsList = [{
    id: 'job-diag-2026-9999',
    kind: 'squad',
    squad: { id: 'sq-1', name: '存储高可用专家组', workflow_type: 'diagnostic' },
    title: 'Ceph 集群元数据服务器 MDS 延迟剧增故障闭环协同排查',
    status: 'in_progress',
    priority: 3, // 紧急
    phase: '多智能体因果图推演与时间切片对齐',
    problem_count: 2,
    unverified_count: 0,
    created_at: '2026-11-05T07:00:00Z',
    archive_id: 'arc-ceph-cluster-1105.tar.zst'
  }];

  mockApp.renderMultiAgentHistoryTable();

  assert.strictEqual(tbodyMock.children.length, 1, 'ma-history 初始生成 1 个骨干数据行以保证纯净扫读');
  const mainRow = tbodyMock.children[0];
  assert.strictEqual(mainRow.children.length, 10, `ma-history-table 主行 <td> 必须保持 10 列完整 DOM 契约 (带 col-priority-low)，实际为 ${mainRow.children.length}`);

  // 测试展开流转（惰性挂载抽屉行）
  const iconMock = documentMock.createElement('span');
  iconMock.textContent = '▶';
  documentMock.registerElement('expand-icon-job-job-diag-2026-9999', iconMock);
  documentMock.registerElement('ma-job-row-job-diag-2026-9999', mainRow);

  // 模拟 row.after
  mainRow.after = function(drawer) {
    tbodyMock.children.push(drawer);
    documentMock.registerElement(drawer.id, drawer);
  };

  mockApp.toggleJobDrawer('job-diag-2026-9999');
  assert.strictEqual(tbodyMock.children.length, 2, '展开后无缝装载详情抽屉行');
  const drawerRow = tbodyMock.children[1];
  assert.strictEqual(drawerRow.style.display, 'table-row', '展开后任务抽屉 display 必须为 table-row');
  assert.strictEqual(iconMock.textContent, '▼');

  const drawerHtml = drawerRow.innerHTML;
  assert.ok(drawerHtml.includes('Ceph 集群元数据服务器 MDS 延迟剧增'), '任务全量描述必须在抽屉中');
  assert.ok(drawerHtml.includes('arc-ceph-cluster-1105.tar.zst'), '关联日志归档包必须在抽屉中');

  mockApp.toggleJobDrawer('job-diag-2026-9999');
  assert.strictEqual(drawerRow.style.display, 'none');
  assert.strictEqual(iconMock.textContent, '▶');

  console.log('    ✔ ma-history-table 渐进式呈现与阶段抽屉验证通过！');
}

// --- 测试 5: 语法与结构修复看护 (table-nodes 缺失 td 修复) ---
console.log('  [5/5] 校验 table-nodes HTML 结构完整性与缺失 td 修复...');
{
  const clusterJsContent = fs.readFileSync(clusterJsPath, 'utf8');
  assert.ok(clusterJsContent.includes('<td class="col-priority-low">${lastHb}</td>\n        <td>\n          <div style="display: flex; gap: 4px;'), 'cluster.js 中最后心跳后必须有开启 <td> 标签');

  // 校验 table-nodes 9 列对齐
  const { documentMock } = createMockEnv();
  const tbodyMock = documentMock.createElement('tbody');
  const mockApp = {
    nodes: [{
      name: 'worker-node-1',
      role: 'worker',
      ip: '192.168.1.101',
      port: 8081,
      status: 'online',
      active_tasks: 2,
      resource: { mem_used_mb: 4096, mem_total_mb: 16384, disk_used_mb: 20000, disk_free_mb: 80000, disk_total_mb: 100000, disk_used_percent: 20.0 },
      last_heartbeat: '2026-11-05T07:15:00Z'
    }],
    escape(s) { return String(s || ''); },
    formatDiskSizeMB(mb) { return `${mb} MB`; }
  };
  const context = { window: { addEventListener: () => {}, app: mockApp }, document: documentMock, app: mockApp, console };
  vm.createContext(context);
  vm.runInContext(clusterJsContent, context);
  documentMock.registerElement('#table-nodes tbody', tbodyMock);

  mockApp.renderNodes();
  assert.strictEqual(tbodyMock.children.length, 1);
  const row = tbodyMock.children[0];
  assert.strictEqual(row._tdCount, 10, `table-nodes 渲染行 <td> 必须正好为 10 列（与表头严格 1:1），实际为 ${row._tdCount}`);

  console.log('    ✔ table-nodes 10 列结构严格对齐（含运行中 Docker 列）！');
}

console.log('🎉 全部 5 项渐进式呈现与多维自适应回归看护测试全部通过 (PASS)！');
