require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

async function run() {
  const cssPath = path.join(__dirname, '../../internal/web/static/css/style.css');
  const css = fs.readFileSync(cssPath, 'utf8');

  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // ========================================================
  // 1. 全局布局弹性与防挤压截断规则断言 (CSS 静态规则看护)
  // ========================================================

  // (1) 侧边栏底部容器 (.sidebar-footer)
  assert.ok(css.includes('.sidebar-footer {'), 'style.css must define .sidebar-footer');
  assert.ok(css.includes('flex-direction: column;'), '.sidebar-footer must use column direction to prevent horizontal squishing');
  assert.ok(css.includes('.sidebar-footer-actions {'), 'style.css must define .sidebar-footer-actions container');
  assert.ok(css.includes('flex-wrap: wrap;'), '.sidebar-footer-actions must allow wrapping');

  // (2) 顶栏操作区 (.top-actions) 基础弹性与折行规则
  const topActionsMatch = css.match(/\.top-actions\s*\{([^}]+)\}/);
  assert.ok(topActionsMatch, 'style.css must define base .top-actions');
  const topActionsRules = topActionsMatch[1];
  assert.ok(topActionsRules.includes('flex-wrap: wrap'), '.top-actions must allow wrapping');
  assert.ok(topActionsRules.includes('display: flex'), '.top-actions must be flex display');

  // (3) 全局卡片头部 (.card-header) 基础折行
  const cardHeaderMatch = css.match(/\.card-header\s*\{([^}]+)\}/);
  assert.ok(cardHeaderMatch, 'style.css must define .card-header');
  const cardHeaderRules = cardHeaderMatch[1];
  assert.ok(cardHeaderRules.includes('flex-wrap: wrap;'), '.card-header must have flex-wrap: wrap');
  assert.ok(cardHeaderRules.includes('gap: 10px;'), '.card-header must define gap');

  // (4) 模态框底部按钮栏 (.modal-footer) 折行保护
  const modalFooterMatch = css.match(/\.modal-footer\s*\{([^}]+)\}/);
  assert.ok(modalFooterMatch, 'style.css must define .modal-footer');
  const modalFooterRules = modalFooterMatch[1];
  assert.ok(modalFooterRules.includes('flex-wrap: wrap;'), '.modal-footer must have flex-wrap: wrap to prevent button clipping');

  // (5) 高缩放与小视口媒体查询 (@media (max-width: 768px))
  const media768Index = css.indexOf('@media (max-width: 768px)');
  assert.ok(media768Index > 0, 'style.css must contain @media (max-width: 768px)');
  const media768Section = css.slice(media768Index, media768Index + 1600);

  // 普通弹窗不能强制全屏与硬写 padding
  assert.ok(!media768Section.includes('height: 94vh !important;\n    padding: 12px !important;'),
    'media query <=768px must not violently force height: 94vh and padding: 12px on all .modal-content');
  assert.ok(media768Section.includes('height: auto;'), 'modal-content in <=768px should allow auto height for small modals');
  assert.ok(media768Section.includes('max-height: 94vh !important;'), 'modal-content in <=768px should constrain max-height');

  // 表单多列内联 Grid 在窄屏/缩放下自动降维为单列
  assert.ok(media768Section.includes('grid-template-columns: 1fr !important;'),
    'media query <=768px must override multi-column grids to 1fr !important to prevent form field truncation');
  assert.ok(media768Section.includes('[style*="grid-template-columns: 1fr 1fr"]'),
    'media query <=768px must cover 1fr 1fr inline grids');
  assert.ok(media768Section.includes('#ma-blackboard-layout'),
    'media query <=768px must cover blackboard layout');

  // Copilot 抽屉窄屏自适应满宽
  assert.ok(media768Section.includes('.copilot-workbench-panel'),
    'media query <=768px must adjust copilot drawer');
  assert.ok(media768Section.includes('width: 100vw !important;'),
    'copilot drawer must expand to 100vw on narrow/zoomed screens');

  // ========================================================
  // 2. HTML 核心模态框与组件结构防截断看护
  // ========================================================

  // (1) 侧边栏 footer 双层结构
  assert.ok(html.includes('class="sidebar-footer-top"'), 'index.html sidebar must have sidebar-footer-top');
  assert.ok(html.includes('class="sidebar-footer-actions"'), 'index.html sidebar must have sidebar-footer-actions');

  // (2) 时序图表工作台 (#modal-chart-view) 解除 overflow: hidden 锁定
  const chartModalIdx = html.indexOf('id="modal-chart-view"');
  assert.ok(chartModalIdx > 0, 'modal-chart-view must exist in index.html');
  const chartModalBodyIdx = html.indexOf('<div class="modal-body"', chartModalIdx);
  assert.ok(chartModalBodyIdx > chartModalIdx, 'modal-chart-view must have modal-body');
  const chartModalBodyTag = html.slice(chartModalBodyIdx, chartModalBodyIdx + 300);
  assert.ok(chartModalBodyTag.includes('overflow-y: auto;'),
    'modal-chart-view modal-body must have overflow-y: auto for smooth scrolling under browser zoom');
  assert.ok(!chartModalBodyTag.includes('overflow: hidden;'),
    'modal-chart-view modal-body must not lock overflow: hidden');

  // (3) Top 20 热点函数抽屉横向防截断与 table-responsive
  const hotfuncsDrawerIdx = html.indexOf('id="chart-flame-hotfuncs-drawer"');
  assert.ok(hotfuncsDrawerIdx > 0, 'chart-flame-hotfuncs-drawer must exist');
  const hotfuncsSection = html.slice(hotfuncsDrawerIdx, hotfuncsDrawerIdx + 1500);
  assert.ok(hotfuncsSection.includes('overflow-x: auto;'),
    'chart-flame-hotfuncs-drawer must support horizontal scrolling');
  assert.ok(hotfuncsSection.includes('table-responsive'),
    'hotfuncs table must be encapsulated in .table-responsive');

  // (4) 单文件 AI 模态框 (#modal-single-file-ai) 解除内联 overflow: hidden
  const singleAiIdx = html.indexOf('id="modal-single-file-ai"');
  assert.ok(singleAiIdx > 0, 'modal-single-file-ai must exist');
  const singleAiBodyIdx = html.indexOf('<div class="modal-body', singleAiIdx);
  assert.ok(singleAiBodyIdx > singleAiIdx, 'modal-single-file-ai must have modal-body');
  const singleAiBodyTag = html.slice(singleAiBodyIdx, singleAiBodyIdx + 300);
  assert.ok(singleAiBodyTag.includes('overflow-y: auto;'),
    'single-file-ai modal-body must allow overflow-y: auto');
  assert.ok(!singleAiBodyTag.includes('overflow: hidden;'),
    'single-file-ai modal-body must not have inline overflow: hidden override');

  // (5) 日志查看器顶栏操作按钮组折行支持 (#modal-file-browser)
  const viewerHeaderIdx = html.indexOf('class="file-viewer-header"');
  assert.ok(viewerHeaderIdx > 0, 'file-viewer-header must exist');
  const viewerHeaderSection = html.slice(viewerHeaderIdx, viewerHeaderIdx + 1200);
  assert.ok(viewerHeaderSection.includes('flex-wrap: wrap;'),
    'file-viewer-header actions container must allow flex-wrap: wrap');

  // (6) 节点日志终端弹性高度适应
  const nodeLogIdx = html.indexOf('id="node-log-terminal"');
  assert.ok(nodeLogIdx > 0, 'node-log-terminal must exist');
  const nodeLogTag = html.slice(nodeLogIdx - 50, nodeLogIdx + 120);
  assert.ok(nodeLogTag.includes('clamp('),
    'node-log-terminal must use clamp() responsive height instead of fixed 460px');

  console.log('✔ test_zoom_responsive_layout.js: all assertions passed!');
}

run().catch(err => {
  console.error('❌ test_zoom_responsive_layout.js failed:', err);
  process.exit(1);
});
