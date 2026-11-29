require('../../internal/web/static/js/console_timestamp.js');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function fixture(initialMode = 'report') {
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
        display: '',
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
      this.scrollTop = 0;
      this.scrollHeight = 2000;
      this.clientHeight = 600;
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
    getBoundingClientRect() {
      // Simulate vertical layout coordinates
      const y = this._mockY || 100;
      return { top: y, bottom: y + 50, left: 0, right: 300, width: 300, height: 50 };
    }
    scrollTo(options) {
      this.scrolledTo = options;
      if (options && typeof options.top === 'number') {
        this.scrollTop = options.top;
      }
    }
    scrollIntoView(options) {
      this.scrolledIntoView = options || true;
    }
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

  // Build report DOM
  const modal = register('modal-diagnosis', new Element('div'));
  const panel = register('ma-final-diagnosis-panel', new Element('section'));
  const wrapper = new Element('div');
  wrapper.className = 'ma-report-workbench-wrapper';
  const tocAside = register('ma-report-toc-container', new Element('aside'));
  tocAside.className = 'ma-report-toc-aside';
  const scrollContainer = register('ma-report-scroll-container', new Element('div'));
  scrollContainer.className = 'ma-report-scroll-container';
  scrollContainer._mockY = 50; // container top at 50px

  const body = register('ma-final-diagnosis-body', new Element('div'));
  body.className = 'card-body ma-report-main-content';
  scrollContainer.append(body);
  wrapper.append(tocAside, scrollContainer);
  panel.append(wrapper);

  register('ma-final-verdict-badge', new Element('span'));
  register('icon-diag-maximize', new Element('span'));
  register('btn-toggle-report-mode', new Element('button'));
  register('btn-report-font-decrease', new Element('button'));
  register('btn-report-font-increase', new Element('button'));
  register('btn-toggle-report-toc', new Element('button'));

  register('ma-dag-ribbon', new Element('div'));
  register('ma-squad-ribbon', new Element('div'));
  register('ma-squad-members', new Element('div'));
  register('ma-metrics-ribbon', new Element('div'));
  register('ma-issues-panel', new Element('section'));
  register('ma-inspector-panel', new Element('section'));
  register('ma-blackboard-card', new Element('div'));
  register('ma-acceptance-card', new Element('section'));
  register('ma-guidance-card', new Element('section'));
  register('ma-issues', new Element('div'));
  register('ma-detail', new Element('div'));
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
    multiAgentWorkbenchView: initialMode,
    reportFontSize: 13.5,
    reportTOCOpen: true,
    escape: (s) => String(s || ''),
    formatMarkdown: (md) => `<div>${md}</div>`,
    copyToClipboard: async () => true,
    showNotification: () => {},
    setMultiAgentMessage: () => {},
    setMultiAgentWorkbenchMode: () => {},
    renderMultiAgentLogData: () => {},
    getAgentAvatar: () => '🤖'
  };

  const context = {
    window: { localStorage: mockLocalStorage, app },
    document,
    localStorage: mockLocalStorage,
    app,
    el: (id) => document.getElementById(id),
    text: (tag, txt) => {
      const e = new Element(tag);
      e.textContent = txt;
      return e;
    },
    console,
    clearTimeout: () => {},
    setTimeout: (fn) => fn(),
    parseInt,
    parseFloat,
    Math,
    Date
  };

  const code = fs.readFileSync(path.join(__dirname, '../../internal/web/static/js/modules/multi_agent.js'), 'utf8');
  vm.runInNewContext(code, context);
  app.multiAgentWorkbenchView = initialMode;

  return { app, document, get: id => document.getElementById(id), scrollContainer, modal, panel };
}

// 1. CSS 样式防阻断断言
function testCSSScrollAndStretchRules() {
  const css = fs.readFileSync(path.join(__dirname, '../../internal/web/static/css/style.css'), 'utf8');

  // 报告工作台双栏容器必须 align-items: stretch，严禁 flex-start
  assert.ok(
    css.includes('#modal-diagnosis.ma-modal-report-mode .ma-report-workbench-wrapper'),
    'style.css must define #modal-diagnosis.ma-modal-report-mode .ma-report-workbench-wrapper'
  );
  assert.ok(
    css.includes('align-items: stretch !important;'),
    'style.css must enforce align-items: stretch !important for report workbench wrapper'
  );

  // 基础类默认 stretch 且 sticky TOC 设置 align-self: flex-start
  assert.ok(
    css.includes('.ma-report-workbench-wrapper {\n  display: flex;\n  gap: 20px;\n  align-items: stretch;'),
    '.ma-report-workbench-wrapper must default to align-items: stretch'
  );
  assert.ok(
    css.includes('align-self: flex-start;'),
    '.ma-report-toc-aside in normal view must set align-self: flex-start'
  );

  // 右侧报告正文滚动容器核心约束
  assert.ok(
    css.includes('#modal-diagnosis.ma-modal-report-mode .ma-report-scroll-container'),
    'style.css must define .ma-report-scroll-container in report mode'
  );
  assert.ok(
    css.includes('flex: 1 1 0 !important;'),
    '.ma-report-scroll-container must have flex: 1 1 0 !important'
  );
  assert.ok(
    css.includes('-webkit-overflow-scrolling: touch;'),
    '.ma-report-scroll-container must support smooth touch scrolling'
  );

  console.log('✔ testCSSScrollAndStretchRules passed successfully!');
}

// 2. HTML 结构自适应对齐防硬编码断言
function testHTMLReaderStretchAttributes() {
  const html = fs.readFileSync(path.join(__dirname, '../../internal/web/static/index.html'), 'utf8');

  assert.ok(
    !html.includes('class="ma-report-workbench-wrapper" style="display: flex; gap: 16px; align-items: flex-start;'),
    'index.html must not contain leftover align-items: flex-start on .ma-report-workbench-wrapper'
  );
  assert.ok(
    html.includes('class="ma-report-workbench-wrapper" style="display: flex; gap: 16px; align-items: stretch;'),
    'index.html must set align-items: stretch on .ma-report-workbench-wrapper'
  );

  console.log('✔ testHTMLReaderStretchAttributes passed successfully!');
}

// 3. 报告模式下 TOC 点击直接精准驱动独立滚动容器 scrollTo
function testTOCContainerDirectScroll() {
  const { app, document, get, scrollContainer } = fixture('report');

  const container = get('ma-final-diagnosis-body');
  container.replaceChildren();

  const sec1 = document.createElement('div');
  sec1.id = 'report-sec-summary';
  sec1.className = 'ma-final-summary-callout';
  sec1._mockY = 120; // 120 - 50 = 70px offset
  container.append(sec1);

  const sec2 = document.createElement('h3');
  sec2.id = 'report-sec-head-0';
  sec2.textContent = '1. 根因推演与排查';
  sec2._mockY = 650; // 650 - 50 = 600px offset
  container.append(sec2);

  const tocAside = get('ma-report-toc-container');
  app.buildReportTOC(container, tocAside);

  const items = tocAside.querySelectorAll('.ma-report-toc-item');
  assert.ok(items.length >= 2, 'TOC items must be generated');

  // Trigger click on second heading item in report mode
  items[1].onclick({ stopPropagation: () => {} });

  assert.ok(scrollContainer.scrolledTo, 'scrollContainer.scrollTo must be called in report mode');
  // top = 650 - 50 + 0 - 8 = 592
  assert.equal(scrollContainer.scrolledTo.top, 592, 'scrollContainer must scroll directly to target heading offset');
  assert.equal(scrollContainer.scrolledTo.behavior, 'smooth', 'scrollContainer must scroll smoothly');
  assert.ok(items[1].classList.contains('active'), 'Clicked TOC item must be active');

  console.log('✔ testTOCContainerDirectScroll passed successfully!');
}

// 4. 看板模式下 TOC 点击回退至全局平滑 scrollIntoView
function testTOCBoardModeFallbackScroll() {
  const { app, document, get } = fixture('board');

  const container = get('ma-final-diagnosis-body');
  container.replaceChildren();

  const sec1 = document.createElement('h3');
  sec1.id = 'report-sec-head-0';
  sec1.textContent = '1. 阶段进展概述';
  container.append(sec1);

  const tocAside = get('ma-report-toc-container');
  app.buildReportTOC(container, tocAside);

  const items = tocAside.querySelectorAll('.ma-report-toc-item');
  assert.ok(items.length >= 1, 'TOC items must be generated in board mode');

  items[0].onclick({ stopPropagation: () => {} });
  assert.ok(sec1.scrolledIntoView, 'In board mode, TOC click must fallback to target.scrollIntoView');

  console.log('✔ testTOCBoardModeFallbackScroll passed successfully!');
}

// 5. 报告模式下 renderMultiAgentJob 保持辅助 Ribbon 隐藏，防止挤占工作区
function testReportModeRibbonsSuppression() {
  const { app, get } = fixture('report');

  const mockJob = {
    id: 'job-report-test',
    status: 'done',
    kind: 'squad',
    squad: { name: '存储故障排障小队' },
    config: { agents: [{ id: 'sre-1', name: 'SRE专家' }] },
    issues: [
      { id: 'i1', title: '根因推演', status: 'done', kind: 'synthesis', result: { summary: '根因确证', report: '## 详细诊断报告' } }
    ]
  };

  app.multiAgentJob = mockJob;
  app.renderMultiAgentJob();

  // In report mode, ribbons must NOT be set to block/flex by post-render callbacks
  const dagRibbon = get('ma-dag-ribbon');
  const squadRibbon = get('ma-squad-ribbon');
  const metricsRibbon = get('ma-metrics-ribbon');

  assert.equal(dagRibbon.style.display, 'none', 'DAG ribbon must stay hidden in report mode');
  assert.equal(squadRibbon.style.display, 'none', 'Squad ribbon must stay hidden in report mode');
  assert.equal(metricsRibbon.style.display, 'none', 'Metrics ribbon must stay hidden in report mode');

  // Switch to board mode: squad & metrics ribbons are restored; DAG ribbon stays collapsed by default until expanded
  app.switchMultiAgentWorkbenchView('board');
  app.renderMultiAgentJob();

  assert.equal(dagRibbon.style.display, 'none', 'DAG ribbon stays collapsed by default for squad jobs in board mode');
  assert.notEqual(squadRibbon.style.display, 'none', 'Squad ribbon must be displayed in board mode');
  assert.notEqual(metricsRibbon.style.display, 'none', 'Metrics ribbon must be displayed in board mode');

  app.squadDagRibbonExpanded = true;
  app.renderMultiAgentJob();
  assert.notEqual(dagRibbon.style.display, 'none', 'DAG ribbon must be displayed once expanded in board mode');

  console.log('✔ testReportModeRibbonsSuppression passed successfully!');
}

function runAll() {
  testCSSScrollAndStretchRules();
  testHTMLReaderStretchAttributes();
  testTOCContainerDirectScroll();
  testTOCBoardModeFallbackScroll();
  testReportModeRibbonsSuppression();
  console.log('🎉 All report scroll and TOC navigation regression tests passed successfully!');
}

runAll();
