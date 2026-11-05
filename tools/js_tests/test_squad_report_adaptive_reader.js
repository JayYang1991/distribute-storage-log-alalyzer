require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture() {
  const roots = new Map();
  const document = { activeElement: null };

  const localStorageData = {};
  const mockLocalStorage = {
    getItem(k) { return localStorageData[k] || null; },
    setItem(k, v) { localStorageData[k] = String(v); },
    removeItem(k) { delete localStorageData[k]; }
  };

  class Element {
    constructor(tag = 'div') {
      this.tag = tag;
      this.tagName = tag.toUpperCase();
      this.children = [];
      this.style = {
        _props: {},
        setProperty(k, v) { this._props[k] = String(v); },
        getPropertyValue(k) { return this._props[k] || ''; }
      };
      this.dataset = {};
      this.value = '';
      this.textContent = '';
      this.innerHTML = '';
      this._className = '';
      this.hidden = false;
      this.parent = null;
      this.classList = {
        _set: new Set(),
        toggle(cls, val) {
          if (val === undefined) {
            if (this._set.has(cls)) this._set.delete(cls);
            else this._set.add(cls);
          } else if (val) {
            this._set.add(cls);
          } else {
            this._set.delete(cls);
          }
        },
        remove(cls) { this._set.delete(cls); },
        add(cls) { this._set.add(cls); },
        contains(cls) { return this._set.has(cls); }
      };
    }
    set className(val) {
      this._className = val || '';
      this.classList._set.clear();
      (val || '').split(/\s+/).filter(Boolean).forEach(c => this.classList._set.add(c));
    }
    get className() {
      return this._className || '';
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
      const traverse = (n) => {
        if (!n) return;
        if (selector.startsWith('#')) {
          if (n.id === selector.slice(1)) match.push(n);
        } else if (selector.startsWith('.')) {
          if (n.className && n.className.split(/\s+/).includes(selector.slice(1))) match.push(n);
        } else if (selector.includes(',')) {
          const parts = selector.split(',').map(s => s.trim());
          if (parts.some(p => p.toUpperCase() === n.tagName || (p.startsWith('.') && n.className && n.className.split(/\s+/).includes(p.slice(1))))) {
            match.push(n);
          }
        } else if (n.tagName === selector.toUpperCase()) {
          match.push(n);
        }
        (n.children || []).forEach(traverse);
      };
      traverse(this);
      return match;
    }
    querySelector(selector) {
      const res = this.querySelectorAll(selector);
      return res[0] || null;
    }
  }

  const find = (node, id) => {
    if (!node) return null;
    if (node.id === id) return node;
    for (const child of node.children || []) {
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
  document.querySelectorAll = selector => {
    const list = [];
    roots.forEach(root => list.push(...root.querySelectorAll(selector)));
    return list;
  };
  document.querySelector = selector => document.querySelectorAll(selector)[0] || null;

  const register = (id, el) => {
    el.id = id;
    roots.set(id, el);
    return el;
  };

  // Base mock elements
  const panel = register('ma-final-diagnosis-panel', new Element('section'));
  const wrapper = new Element('div');
  wrapper.className = 'ma-report-workbench-wrapper';
  const tocAside = register('ma-report-toc-container', new Element('aside'));
  tocAside.className = 'ma-report-toc-aside';
  const scrollContainer = register('ma-report-scroll-container', new Element('div'));
  scrollContainer.className = 'ma-report-scroll-container';
  const body = register('ma-final-diagnosis-body', new Element('div'));
  body.className = 'card-body ma-report-main-content';
  scrollContainer.append(body);
  wrapper.append(tocAside, scrollContainer);
  panel.append(wrapper);

  register('ma-final-verdict-badge', new Element('span'));
  register('modal-diagnosis', new Element('div'));
  register('icon-diag-maximize', new Element('span'));
  register('btn-toggle-report-mode', new Element('button'));
  register('btn-report-font-decrease', new Element('button'));
  register('btn-report-font-increase', new Element('button'));
  register('btn-toggle-report-toc', new Element('button'));

  register('ma-squad-task-detail', new Element('div'));
  register('ma-squad-task-detail-title', new Element('h4'));
  register('ma-squad-task-status', new Element('p'));
  register('ma-squad-task-result-box', new Element('div'));
  register('ma-squad-task-result-content', new Element('div'));
  register('ma-squad-task-result', new Element('pre'));
  register('ma-squad-task-result-mask', new Element('div'));
  register('btn-toggle-squad-task-expand', new Element('button'));
  register('btn-squad-detail-full', new Element('button'));
  register('ma-squad-task-stages', new Element('div'));
  register('ma-squad-task-cancel', new Element('button'));
  register('ma-squad-task-retry', new Element('button'));
  register('ma-squad-resume', new Element('div'));

  register('ma-dag-ribbon', new Element('div'));
  register('ma-squad-ribbon', new Element('div'));
  register('ma-metrics-ribbon', new Element('div'));
  register('ma-issues-panel', new Element('section'));
  register('ma-inspector-panel', new Element('section'));
  register('ma-blackboard-card', new Element('div'));
  register('ma-acceptance-card', new Element('section'));
  register('ma-guidance-card', new Element('section'));
  const logDataEl = register('ma-log-data-process', new Element('details'));
  logDataEl.hidden = true;
  register('ma-log-data-records', new Element('div'));
  register('btn-ma-view-report', new Element('button'));
  register('btn-ma-view-board', new Element('button'));
  register('btn-ma-view-console', new Element('button'));

  const canvasGrid = register('ma-canvas-grid-root', new Element('div'));
  canvasGrid.className = 'ma-canvas-grid';

  const app = {
    multiAgentJob: null,
    multiAgentWorkbenchView: 'report',
    reportFontSize: 13.5,
    reportTOCOpen: true,
    squadTaskID: null,
    formatTaskDuration: () => ({ text: '12s', ms: 12000, rawText: '12s', isRunning: false }),
    canManageSquadTask: () => true,
    escape: (s) => String(s || ''),
    formatMarkdown: (md) => `<div>${md}</div>`,
    copyToClipboard: async () => true,
    showNotification: () => {}
  };

  const context = {
    window: { localStorage: mockLocalStorage, app },
    document,
    localStorage: mockLocalStorage,
    app,
    console,
    clearTimeout: () => {},
    setTimeout: (fn) => fn(),
    parseInt,
    parseFloat,
    Math,
    Date
  };

  const loadModule = (file) => {
    const code = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules', file), 'utf8');
    vm.runInNewContext(code, context);
  };

  loadModule('multi_agent.js');
  loadModule('squads.js');

  return { app, document, get: id => document.getElementById(id), localStorage: mockLocalStorage };
}

// 1. CSS 静态自适应与响应式规则看护
function testCSSResponsiveRules() {
  const cssPath = path.join(__dirname, '../../internal/web/static/css/style.css');
  const css = fs.readFileSync(cssPath, 'utf8');

  // 自适应主容器与 TOC
  assert.ok(css.includes('.ma-report-workbench-wrapper'), 'style.css must define .ma-report-workbench-wrapper');
  assert.ok(css.includes('.ma-report-toc-aside'), 'style.css must define .ma-report-toc-aside');
  assert.ok(css.includes('position: sticky;'), '.ma-report-toc-aside must be sticky');

  // 残留视宽类彻底清除看护
  assert.ok(!css.includes('.ma-report-width-narrow'), 'style.css must not define .ma-report-width-narrow');
  assert.ok(!css.includes('.ma-report-width-wide'), 'style.css must not define .ma-report-width-wide');
  assert.ok(!css.includes('.ma-report-width-full'), 'style.css must not define .ma-report-width-full');

  // 模态框全屏铺满与防止矮框坍塌
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode .modal-workbench-xl'), 'style.css must define fullscreen rule for ma-modal-report-mode');
  assert.ok(!css.includes('ma-modal-report-mode .modal-workbench-xl {\n  height: auto'), 'style.css must not define height: auto for ma-modal-report-mode');
  assert.ok(css.includes('height: 100vh !important;'), 'style.css must define height 100vh for report mode');
  assert.ok(css.includes('width: 100vw !important;'), 'style.css must define width 100vw for report mode');
  assert.ok(css.includes('.ma-squad-task-markdown'), 'style.css must define .ma-squad-task-markdown');

  // 报告模式下首屏释放空间与消除卡片嵌套
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode .sre-workbench-subtabs-bar'), 'style.css must hide .sre-workbench-subtabs-bar in report mode');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode #ma-final-diagnosis-panel'), 'style.css must style seamless report panel in report mode');

  // 右侧报告正文专属独立滚动条与双栏容器看护
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode .ma-report-scroll-container'), 'style.css must style .ma-report-scroll-container');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode .ma-report-workbench-wrapper'), 'style.css must style .ma-report-workbench-wrapper');
  assert.ok(css.includes('#modal-diagnosis.ma-modal-report-mode .ma-report-toc-aside'), 'style.css must style .ma-report-toc-aside');

  // 字号变量体系与防溢出横向滚动
  assert.ok(css.includes('--report-font-size:'), 'style.css must define --report-font-size variable');
  assert.ok(css.includes('.ma-final-report-markdown pre'), 'style.css must style pre blocks in markdown');
  assert.ok(css.includes('overflow-x: auto;'), 'pre blocks must have overflow-x: auto');

  // 小屏/高缩放媒体查询
  assert.ok(css.includes('@media (max-width: 1100px)'), 'style.css must have @media (max-width: 1100px) for TOC drawer');
  assert.ok(css.includes('flex-direction: column !important;'), 'wrapper in <=1100px must switch to column direction');

  // 矮屏笔记本媒体查询
  assert.ok(css.includes('@media (max-height: 800px)'), 'style.css must have @media (max-height: 800px)');

  // 打印导出优化
  assert.ok(css.includes('@media print'), 'style.css must define @media print styles');

  console.log('✔ testCSSResponsiveRules passed successfully!');
}

// 2. HTML 核心模板结构防截断看护
function testHTMLReaderStructure() {
  const htmlPath = path.join(__dirname, '../../internal/web/static/index.html');
  const html = fs.readFileSync(htmlPath, 'utf8');

  // 阅读器工具条：字号与目录保留，宽屏/满屏残留按钮彻底删除
  assert.ok(html.includes('id="btn-report-font-decrease"'), 'index.html must have btn-report-font-decrease');
  assert.ok(html.includes('id="btn-report-font-increase"'), 'index.html must have btn-report-font-increase');
  assert.ok(!html.includes('id="btn-report-width-narrow"'), 'index.html must not contain leftover btn-report-width-narrow');
  assert.ok(!html.includes('id="btn-report-width-wide"'), 'index.html must not contain leftover btn-report-width-wide');
  assert.ok(!html.includes('id="btn-report-width-full"'), 'index.html must not contain leftover btn-report-width-full');
  assert.ok(html.includes('id="btn-toggle-report-toc"'), 'index.html must have btn-toggle-report-toc');
  assert.ok(html.includes('class="ma-report-scroll-container"'), 'index.html must contain ma-report-scroll-container class');
  assert.ok(html.includes('id="ma-report-scroll-container"'), 'index.html must contain ma-report-scroll-container id');

  // 小队列表页详情自适应展开与沉浸查看按钮
  assert.ok(html.includes('id="btn-squad-detail-full"'), 'index.html must have btn-squad-detail-full');
  assert.ok(html.includes('id="ma-squad-task-result-box"'), 'index.html must have ma-squad-task-result-box');
  assert.ok(html.includes('id="ma-squad-task-result-content"'), 'index.html must have ma-squad-task-result-content');
  assert.ok(html.includes('id="ma-squad-task-result-mask"'), 'index.html must have ma-squad-task-result-mask');
  assert.ok(html.includes('id="btn-toggle-squad-task-expand"'), 'index.html must have btn-toggle-squad-task-expand');

  console.log('✔ testHTMLReaderStructure passed successfully!');
}

// 3. 阅读器字号调节与大纲开关逻辑测试
function testReaderControlsAndPersistence() {
  const { app, get, localStorage } = fixture();

  // (1) 视宽切换方法已彻底移除
  assert.equal(typeof app.setReportWidth, 'undefined', 'setReportWidth must be removed');
  assert.equal(typeof app.getReportWidth, 'undefined', 'getReportWidth must be removed');

  // (2) 字号缩放
  app.adjustReportFontSize(1); // 13.5 + 1.5 = 15
  assert.equal(app.reportFontSize, 15, 'Font size should increase to 15px');
  assert.equal(localStorage.getItem('diag_report_font_size'), '15', 'localStorage should persist 15px font size');

  app.adjustReportFontSize(-1); // 15 - 1.5 = 13.5
  assert.equal(app.reportFontSize, 13.5, 'Font size should decrease to 13.5px');

  // (3) TOC 目录展开/收起
  app.toggleReportTOC(false);
  assert.equal(app.reportTOCOpen, false, 'TOC should be closed');
  assert.equal(get('ma-report-toc-container').style.display, 'none', 'TOC container must be hidden');
  assert.equal(localStorage.getItem('diag_report_toc_open'), 'false', 'localStorage should persist false');

  app.toggleReportTOC(true);
  assert.equal(app.reportTOCOpen, true, 'TOC should be open');
  assert.equal(get('ma-report-toc-container').style.display, 'block', 'TOC container must be visible');
  assert.equal(localStorage.getItem('diag_report_toc_open'), 'true', 'localStorage should persist true');

  console.log('✔ testReaderControlsAndPersistence passed successfully!');
}

// 4. 大纲目录树提取与平滑跳转测试
function testTOCExtractionAndHeadingNavigation() {
  const { app, document, get } = fixture();

  const container = get('ma-final-diagnosis-body');
  container.replaceChildren();

  const summary = document.createElement('div');
  summary.className = 'ma-final-summary-callout';
  container.append(summary);

  const h3 = document.createElement('h3');
  h3.textContent = '1. 根因推演与时序排查';
  container.append(h3);

  const h4 = document.createElement('h4');
  h4.textContent = '1.1 磁盘 IO 延时突增分析';
  container.append(h4);

  const actions = document.createElement('div');
  actions.className = 'ma-report-actions-card';
  container.append(actions);

  const checks = document.createElement('div');
  checks.className = 'ma-report-checks-card';
  container.append(checks);

  const evidence = document.createElement('div');
  evidence.className = 'ma-report-evidence-card';
  container.append(evidence);

  const tocAside = document.createElement('aside');
  app.buildReportTOC(container, tocAside);

  const items = tocAside.querySelectorAll('.ma-report-toc-item');
  assert.ok(items.length >= 6, `TOC items length must be >= 6, got ${items.length}`);
  assert.ok(items[0].textContent.includes('核心根因与结论'), 'First TOC item should be summary');
  assert.ok(items[1].textContent.includes('根因推演与时序排查'), 'Second TOC item should be h3');
  assert.ok(items[2].textContent.includes('磁盘 IO 延时突增分析'), 'Third TOC item should be h4');
  assert.ok(items.some(i => i.textContent.includes('专家建议排障动作')), 'TOC must include actions');
  assert.ok(items.some(i => i.textContent.includes('验收准则核验记录')), 'TOC must include checks');
  assert.ok(items.some(i => i.textContent.includes('权威日志证据固化')), 'TOC must include evidence');

  // Simulate clicking TOC item
  let scrolled = false;
  h3.scrollIntoView = () => { scrolled = true; };
  items[1].onclick({ stopPropagation: () => {} });
  assert.ok(scrolled, 'Clicking TOC item must trigger scrollIntoView on target heading');
  assert.ok(items[1].classList.contains('active'), 'Clicked TOC item must have active class');

  // When logDataPanel is visible, TOC should include it
  const logDataEl = get('ma-log-data-process');
  logDataEl.hidden = false;
  const tocAsideWithLog = document.createElement('aside');
  app.buildReportTOC(container, tocAsideWithLog);
  const itemsWithLog = tocAsideWithLog.querySelectorAll('.ma-report-toc-item');
  assert.ok(itemsWithLog.some(i => i.textContent.includes('大文件数据与分析过程')), 'TOC must include log data appendix when visible');

  console.log('✔ testTOCExtractionAndHeadingNavigation passed successfully!');
}

// 5. 完整诊断报告自适应渲染与嵌套滚动消除测试
function testFinalDiagnosisAdaptiveRender() {
  const { app, get } = fixture();

  const mockJob = {
    id: 'squad-job-adaptive',
    kind: 'squad',
    status: 'done',
    config: { agents: [{ id: 'leader-1', name: '架构师队长' }] },
    issues: [
      {
        id: 'issue-final',
        kind: 'squad_leader',
        title: '综合终审与交付',
        agent_id: 'leader-1',
        status: 'done',
        result: {
          verdict: 'root_cause_found',
          root_cause_component: 'dsware_osd',
          summary: 'OSD 线程池耗尽致写超时。',
          report: '### 交付报告\n\n- 问题已定位。\n- 修复方案已验证。',
          suggested_actions: [
            { title: '调优队列深度', description: '修改配置并重启', risk_level: 'medium', command: 'echo 512 > /sys/block/sda/queue/nr_requests' }
          ],
          acceptance_checks: [
            { criterion_id: 'A1', status: 'passed', reason: 'IO 延时恢复正常' }
          ]
        }
      }
    ],
    evidence: [
      { id: 'ev-test-1', file: 'osd.log' }
    ]
  };

  app.multiAgentJob = mockJob;
  app.multiAgentWorkbenchView = 'report';
  app.renderMultiAgentFinalDiagnosis(mockJob);

  const body = get('ma-final-diagnosis-body');
  assert.ok(body, 'ma-final-diagnosis-body must exist');
  assert.ok(body.classList.contains('ma-report-main-content'), 'Body must have .ma-report-main-content class');

  // Verify responsive wrapper & TOC
  const panel = get('ma-final-diagnosis-panel');
  const wrapper = panel.querySelector('.ma-report-workbench-wrapper');
  assert.ok(wrapper, 'Panel must contain .ma-report-workbench-wrapper');
  const tocAside = wrapper.querySelector('#ma-report-toc-container');
  assert.ok(tocAside, 'Wrapper must contain #ma-report-toc-container');

  // Verify markdown report has NO fixed max-height: 560px lock
  const reportWrap = body.querySelector('.ma-final-report-markdown');
  assert.ok(reportWrap, 'body must contain .ma-final-report-markdown');
  assert.ok(!reportWrap.style.cssText?.includes('max-height: 560px'), 'Markdown report must NOT lock max-height: 560px in report mode');

  // Verify view mode hides ribbons in report mode
  app.applyWorkbenchViewMode();
  assert.equal(get('ma-squad-ribbon').style.display, 'none', 'Squad ribbon must be hidden in report mode');
  assert.equal(get('ma-metrics-ribbon').style.display, 'none', 'Metrics ribbon must be hidden in report mode');
  assert.equal(get('ma-dag-ribbon').style.display, 'none', 'DAG ribbon must be hidden in report mode');

  console.log('✔ testFinalDiagnosisAdaptiveRender passed successfully!');
}

// 6. 小队任务详情卡片自适应展开与沉浸式入口测试
function testSquadTaskDetailCollapsible() {
  const { app, get } = fixture();

  const jobWithLongReport = {
    id: 'squad-task-long',
    status: 'done',
    squad: { name: '存储攻坚小队' },
    symptom: '写入超时',
    config: { revision: 1, agents: [] },
    issues: [
      {
        kind: 'root',
        status: 'done',
        result: {
          report: 'A'.repeat(500) // > 300 chars, triggers collapsible
        }
      }
    ]
  };

  app.squadTaskID = 'squad-task-long';
  app.renderSquadTask(jobWithLongReport);

  const contentEl = get('ma-squad-task-result-content');
  const maskEl = get('ma-squad-task-result-mask');
  const toggleBtn = get('btn-toggle-squad-task-expand');

  // 默认基于实际内容自适应完全展开，不截断为 280px，保证一次完整展示
  assert.ok(!contentEl.classList.contains('collapsed'), 'Long report must initially NOT be collapsed (auto height)');
  assert.equal(contentEl.style.maxHeight, 'none', 'maxHeight should initially be none to show complete content');
  assert.equal(maskEl.style.display, 'none', 'Mask should initially be hidden');
  assert.equal(toggleBtn.style.display, 'inline-block', 'Toggle button must be visible');
  assert.equal(toggleBtn.textContent, '折叠收起 ▴', 'Button text should be 折叠收起 ▴');

  // 用户主动点击折叠
  app.toggleSquadTaskResultExpand();
  assert.ok(contentEl.classList.contains('collapsed'), 'After toggle, collapsed class should be added');
  assert.equal(contentEl.style.maxHeight, '280px', 'maxHeight should be 280px when collapsed');
  assert.equal(maskEl.style.display, 'block', 'Mask should be shown when collapsed');
  assert.equal(toggleBtn.textContent, '展开完整报告 ▾', 'Button text should be 展开完整报告 ▾');

  // 用户再次点击展开
  app.toggleSquadTaskResultExpand();
  assert.ok(!contentEl.classList.contains('collapsed'), 'After second toggle, collapsed class should be removed');
  assert.equal(contentEl.style.maxHeight, 'none', 'maxHeight should be restored to none');
  assert.equal(maskEl.style.display, 'none', 'Mask should be hidden again');

  // Test full window reader button
  let openedMode = null;
  let openedID = null;
  app.openSquadWorkbench = (id, mode) => {
    openedID = id;
    openedMode = mode;
  };
  app.openSquadWorkbenchFromDetail();
  assert.equal(openedID, 'squad-task-long', 'openSquadWorkbenchFromDetail must pass current squadTaskID');
  assert.equal(openedMode, 'report', 'openSquadWorkbenchFromDetail must request report mode');

  console.log('✔ testSquadTaskDetailCollapsible passed successfully!');
}

// 7. 诊断中心模态框报告模式全屏铺满与高度链条看护
function testReportModalAdaptiveHeight() {
  const { app, get } = fixture();
  const modal = get('modal-diagnosis');
  const icon = get('icon-diag-maximize');

  app.multiAgentJob = {
    log_analyses: [{ result: {} }]
  };
  app.multiAgentWorkbenchView = 'report';
  app.applyWorkbenchViewMode();
  assert.ok(modal.classList.contains('ma-modal-report-mode'), 'modal-diagnosis must contain ma-modal-report-mode in report view');
  assert.ok(modal.classList.contains('maximized'), 'modal-diagnosis must be maximized in report view');
  assert.equal(icon.textContent, '🗗', 'icon-diag-maximize must show restore icon in report view');
  assert.equal(get('ma-guidance-card').style.display, 'none', 'guidance-card should be hidden in report mode');
  assert.equal(get('ma-log-data-process').hidden, false, 'log-data-process should be shown at bottom in report mode');

  app.multiAgentWorkbenchView = 'board';
  app.applyWorkbenchViewMode();
  assert.ok(!modal.classList.contains('ma-modal-report-mode'), 'modal-diagnosis must remove ma-modal-report-mode in board view');
  assert.equal(get('ma-guidance-card').style.display, '', 'guidance-card should be restored in board view');

  console.log('✔ testReportModalAdaptiveHeight passed successfully!');
}

async function run() {
  testCSSResponsiveRules();
  testHTMLReaderStructure();
  testReaderControlsAndPersistence();
  testTOCExtractionAndHeadingNavigation();
  testFinalDiagnosisAdaptiveRender();
  testSquadTaskDetailCollapsible();
  testReportModalAdaptiveHeight();
  console.log('🎉 All squad report adaptive reader tests passed successfully!');
}

run().catch(err => {
  console.error('❌ Test failed:', err);
  process.exit(1);
});
