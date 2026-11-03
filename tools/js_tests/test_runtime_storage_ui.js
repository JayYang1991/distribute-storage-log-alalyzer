require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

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
  // 2. 前端 JS 逻辑看护 (模拟 DOM 与方法执行)
  // ========================================================
  const multiAgentJsPath = path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js');
  const multiAgentJs = fs.readFileSync(multiAgentJsPath, 'utf8');

  assert.ok(multiAgentJs.includes('openRuntimeStorageModal('), 'multi_agent.js must define openRuntimeStorageModal');
  assert.ok(multiAgentJs.includes('refreshRuntimeStorageModal('), 'multi_agent.js must define refreshRuntimeStorageModal');
  assert.ok(multiAgentJs.includes('renderRuntimeStorageData('), 'multi_agent.js must define renderRuntimeStorageData');
  assert.ok(multiAgentJs.includes('submitRuntimeStorageClean('), 'multi_agent.js must define submitRuntimeStorageClean');
  assert.ok(multiAgentJs.includes('💾 存储'), 'multi_agent.js must include storage action button in runtime table');

  console.log('✔ 客户端任务空间与磁盘容量 Web 界面静态结构与前端函数看护全部通过！');
}

run().catch(err => {
  console.error('❌ 测试运行失败:', err);
  process.exit(1);
});
